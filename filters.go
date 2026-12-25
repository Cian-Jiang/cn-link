package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Saved filters use the same criteria as the node list. Sort order is a view
// preference only, never an instruction to reprioritize existing candidates.
type NodeFilter struct {
	ID, Name, Query, Exclude, Feed, Membership, Result string
	Max                                                int
	Paused                                             bool
}

// Commas separate alternatives. Spaces within one alternative require
// all terms, e.g. "上海 ss、广州 ss". Exclusions always veto this rule.
func alternatives(raw string) []string {
	return strings.FieldsFunc(raw, func(c rune) bool { return strings.ContainsRune("、,，;；", c) })
}

func normalizedKeywords(raw string, exclude bool) string {
	var groups []string
	for _, group := range alternatives(raw) {
		words := strings.Fields(group)
		if len(words) == 0 {
			continue
		}
		if exclude {
			groups = append(groups, words...)
		} else {
			groups = append(groups, strings.Join(words, " "))
		}
	}
	return strings.Join(groups, "、")
}

func (r NodeFilter) matchesSource(f Feed, n Node) bool {
	if r.Paused || r.Membership == "in" || (r.Feed != "" && r.Feed != f.ID) {
		return false
	}
	text := strings.ToLower(n.Name + " " + f.Name + " " + fmt.Sprint(n.Proxy["type"]))
	for _, group := range alternatives(strings.ToLower(r.Exclude)) {
		for _, word := range strings.Fields(group) {
			if strings.Contains(text, word) {
				return false
			}
		}
	}
	anyGroup := false
	for _, group := range alternatives(strings.ToLower(r.Query)) {
		words := strings.Fields(group)
		if len(words) == 0 {
			continue
		}
		anyGroup = true
		if !slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(text, word) }) {
			return true
		}
	}
	return !anyGroup
}

func (r NodeFilter) needsProbe() bool { return r.Max > 0 || r.Result == "ok" || r.Result == "failed" }
func (r NodeFilter) matchesSample(m sample) bool {
	if !m.known {
		return false
	}
	if r.Result == "failed" {
		return m.delay == 0
	}
	return m.delay > 0 && (r.Max == 0 || m.delay <= r.Max)
}

func (g *gateway) editFilter(c Config, op string, a Action) error {
	switch op {
	case "save-filter":
		r := a.Filter
		r.Name = strings.TrimSpace(r.Name)
		index := -1
		if r.ID != "" {
			index = slices.IndexFunc(c.Filters, func(old NodeFilter) bool { return old.ID == r.ID })
			if index < 0 {
				return errors.New("这组筛选已被删除，无法保存修改")
			}
		}
		r.Paused = r.Membership == "in" || (index >= 0 && c.Filters[index].Paused)
		r.Query = normalizedKeywords(r.Query, false)
		r.Exclude = normalizedKeywords(r.Exclude, true)
		if r.Feed != "" && !slices.ContainsFunc(c.Feeds, func(f Feed) bool { return f.ID == r.Feed }) {
			return errors.New("订阅来源已删除，请重新选择")
		}
		if !slices.Contains([]string{"", "in", "out"}, r.Membership) || !slices.Contains([]string{"", "ok", "failed", "untested"}, r.Result) || r.Max < 0 {
			return errors.New("筛选条件无效")
		}
		if r.Max > 0 && (r.Result == "untested" || r.Result == "failed") {
			return errors.New("延迟上限只能用于有成功测速结果的节点")
		}
		for i, existing := range c.Filters {
			if i == index {
				continue
			}
			// Name and pause status don't change what a rule matches.
			existing.ID, existing.Name, existing.Paused = r.ID, r.Name, r.Paused
			if existing == r {
				return errors.New("这组条件已保存，可直接编辑已有筛选")
			}
		}
		if index >= 0 {
			c.Filters[index] = r
		} else {
			r.ID = token(8)
			c.Filters = append(c.Filters, r)
		}
	case "pause-filter", "resume-filter", "delete-filter":
		i := slices.IndexFunc(c.Filters, func(r NodeFilter) bool { return r.ID == a.ID })
		if i < 0 {
			return errors.New("这组筛选条件已删除")
		}
		if op == "delete-filter" {
			c.Filters = slices.Delete(c.Filters, i, i+1)
		} else {
			if op == "resume-filter" && c.Filters[i].Membership == "in" {
				return errors.New("新节点尚未加入候选，不能匹配此条件")
			}
			c.Filters[i].Paused = op == "pause-filter"
		}
	}
	return g.save(c)
}

type pendingNode struct {
	ID    string
	Rules []string
}

// Only compare with the last successfully applied subscription. A manual
// removal does not make an existing node new again.
func additions(old, updated Feed, rules []NodeFilter) (add []string, pending []pendingNode) {
	if len(rules) == 0 {
		return
	}
	known := make(map[string]bool, len(old.Nodes))
	for _, n := range old.Nodes {
		known[n.ID] = true
	}
	for _, n := range updated.Nodes {
		if known[n.ID] {
			continue
		}
		var tests []string
		for _, r := range rules {
			if !r.matchesSource(updated, n) {
				continue
			}
			if !r.needsProbe() {
				add = append(add, n.ID)
				tests = nil
				break
			}
			tests = append(tests, r.ID)
		}
		if len(tests) > 0 {
			pending = append(pending, pendingNode{ID: n.ID, Rules: tests})
		}
	}
	return
}

// Pending IDs are stored with the new subscription, so a restart during a
// measurement cannot silently lose a matching addition.
func (g *gateway) checkPending() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.running || g.checkingFilters {
		return
	}
	for _, f := range g.cfg.Feeds {
		if len(f.Pending) == 0 {
			continue
		}
		g.checkingFilters = true
		ids := make([]string, 0, len(f.Pending))
		for _, p := range f.Pending {
			ids = append(ids, p.ID)
		}
		go g.measurePending(f.ID, ids, g.cfg.Settings.Probes, g.revision)
		return
	}
}

func (g *gateway) measurePending(feed string, ids []string, targets []string, revision uint64) {
	results := testNodes(ids, targets)
	g.mu.Lock()
	defer g.mu.Unlock()
	defer func() { g.checkingFilters = false }()
	if g.revision != revision || !g.running {
		return
	}
	c := g.cfg.clone()
	i := slices.IndexFunc(c.Feeds, func(f Feed) bool { return f.ID == feed })
	if i < 0 {
		return
	}
	f := &c.Feeds[i]
	nodes := c.nodes()
	var add []string
	var retry []pendingNode
	for _, p := range f.Pending {
		id := p.ID
		n, exists := nodes[id]
		if !exists || slices.Contains(c.Order, id) {
			continue
		}
		m, measured := results[id]
		if !measured {
			retry = append(retry, p)
			continue
		}
		for _, r := range c.Filters {
			if !slices.Contains(p.Rules, r.ID) || !r.matchesSource(*f, n) || !r.needsProbe() {
				continue
			}
			if !m.known {
				retry = append(retry, p)
				break
			}
			if r.matchesSample(m) {
				add = append(add, id)
				break
			}
		}
	}
	if len(retry) == len(f.Pending) {
		return
	}
	f.Pending = retry
	if len(add) > 0 {
		c.Order = append(c.Order, add...)
		if err := g.install(c); err != nil {
			g.event("自动加入未生效，稍后重试")
			return
		}
		g.event(fmt.Sprintf("测速匹配 · %s · 已追加 %d 个候选", f.Name, len(add)))
	} else if err := g.save(c); err != nil {
		return
	}
	for id, r := range results {
		if !r.known {
			continue
		}
		h := g.health[id]
		h.Delay = r.delay
		h.Checked = now()
		g.health[id] = h
	}
}
