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
	ID, Name, Query, Exclude, Feed, Membership, Result, Protocol, Region, UDP, Status, Provider string
	Max                                                                                         int
	Paused                                                                                      bool
}

// Commas separate alternatives. Spaces within one alternative require
// all terms, e.g. "上海 电信、广州 电信". Exclusions always veto this rule.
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
	if r.Protocol != "" && r.Protocol != n.Proxy["type"] {
		return false
	}
	if r.Provider != "" && r.Provider != n.Provider {
		return false
	}
	text := strings.ToLower(n.Name + " " + n.Alias)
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

func (r NodeFilter) needsDelay() bool { return r.Max > 0 || r.Result == "ok" || r.Result == "failed" }
func (r NodeFilter) matchesSample(m sample) bool {
	return r.matchesHealth(Health{Checked: 1, Delay: m.delay, Known: m.known})
}
func (r NodeFilter) matchesHealth(h Health) bool {
	if h.Checked == 0 || !h.Known {
		return false
	}
	if r.Result == "failed" {
		return h.Delay == 0
	}
	return h.Delay > 0 && (r.Max == 0 || h.Delay <= r.Max)
}

// A new node may already match "untested" or advertise no UDP support.
// Missing evidence keeps the rule pending without implicitly starting a probe.
func (r NodeFilter) evaluate(n Node, h Health, tcp, udp Detail) (match, wait bool) {
	if r.Result == "untested" && h.Checked != 0 {
		return false, false
	}
	if r.needsDelay() {
		if h.Checked == 0 || !h.Known {
			wait = true
		} else if !r.matchesHealth(h) {
			return false, false
		}
	}
	if r.Status != "" && r.Status != tcp.Status {
		if tcp.Attempt == 0 || (tcp.IP == "" && r.Status == "valid") {
			wait = true
		} else {
			return false, false
		}
	}
	if r.Region != "" {
		if !tcp.Valid || tcp.Code == "" {
			wait = true
		} else if !strings.Contains(strings.ToLower(tcp.Code+" "+tcp.Region), strings.ToLower(r.Region)) {
			return false, false
		}
	}
	if r.UDP != "" && r.UDP != udpStatus(n, udp) {
		if r.UDP == "yes" && udpStatus(n, udp) == "unknown" {
			wait = true
		} else {
			return false, false
		}
	}
	return !wait, wait
}

func (g *gateway) editFilter(c Config, op string, a Action) error {
	switch op {
	case "save-filter":
		r := a.Filter
		r.Name = strings.TrimSpace(r.Name)
		r.Region = strings.TrimSpace(r.Region)
		r.Provider = strings.TrimSpace(r.Provider)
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
		if !slices.Contains([]string{"", "in", "out"}, r.Membership) || !slices.Contains([]string{"", "ok", "failed", "untested"}, r.Result) ||
			!slices.Contains([]string{"", "yes", "no", "unknown"}, r.UDP) ||
			!slices.Contains([]string{"", "valid", "failed", "untested", "expired"}, r.Status) || r.Max < 0 {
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
	case "reorder-filters":
		if len(a.Order) != len(c.Filters) {
			return errors.New("筛选列表已变化，请刷新后重试")
		}
		byID := make(map[string]NodeFilter, len(c.Filters))
		for _, r := range c.Filters {
			byID[r.ID] = r
		}
		next := make([]NodeFilter, 0, len(a.Order))
		seen := make(map[string]bool, len(a.Order))
		for _, id := range a.Order {
			r, ok := byID[id]
			if !ok || seen[id] {
				return errors.New("筛选列表已变化，请刷新后重试")
			}
			seen[id] = true
			next = append(next, r)
		}
		c.Filters = next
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
			match, wait := r.evaluate(n, Health{}, Detail{Status: "untested"}, Detail{})
			if match {
				add = append(add, n.ID)
				tests = nil
				break
			}
			if wait {
				tests = append(tests, r.ID)
			}
		}
		if len(tests) > 0 {
			pending = append(pending, pendingNode{ID: n.ID, Rules: tests})
		}
	}
	return
}

// A pending rule only consumes evidence already collected by the user or by an enabled job.
func (g *gateway) resolvePending() error {
	c := g.cfg.clone()
	changed := false
	var added []string
	nodes := c.nodes()
	for i, f := range c.Feeds {
		var waiting []pendingNode
		for _, p := range f.Pending {
			n, ok := nodes[p.ID]
			if !ok || slices.Contains(c.Order, p.ID) {
				changed = true
				continue
			}
			var remaining []string
			add := false
			d := g.detailsFor(c, n.ID)
			for _, r := range c.Filters {
				if !slices.Contains(p.Rules, r.ID) || !r.matchesSource(f, n) {
					continue
				}
				match, wait := r.evaluate(n, g.health[n.ID], d[tcpCheck], d[udpCheck])
				if match {
					add = true
					break
				}
				if wait {
					remaining = append(remaining, r.ID)
				}
			}
			if add {
				added = append(added, n.ID)
				changed = true
			} else if len(remaining) > 0 {
				if len(remaining) != len(p.Rules) {
					changed = true
				}
				waiting = append(waiting, pendingNode{ID: p.ID, Rules: remaining})
			} else {
				changed = true
			}
		}
		c.Feeds[i].Pending = waiting
	}
	if !changed {
		return nil
	}
	if len(added) > 0 {
		c.Order = g.insertCandidates(c, c.Order, added)
	}
	if count := len(c.Order) - len(g.cfg.Order); count > 0 {
		if err := g.install(c); err != nil {
			return err
		}
		g.event(fmt.Sprintf("检测匹配 · 已追加 %d 个候选", count))
		return nil
	}
	return g.save(c)
}

// filterGroupOf returns the 0-based index of the highest-priority active filter
// matching node id, or len(c.Filters) when the node matches no active group.
// Pass 1 picks the first confirmed match; Pass 2 falls back to an active filter
// whose static source criteria match and is only waiting for check results.
func filterGroupOf(c Config, id string, h Health, d [3]Detail) int {
	ungrouped := len(c.Filters)
	if ungrouped == 0 {
		return 0
	}
	var feed Feed
	var node Node
	found := false
	for _, f := range c.Feeds {
		for _, n := range f.Nodes {
			if n.ID == id {
				feed, node, found = f, n, true
				break
			}
		}
		if found {
			break
		}
	}
	if !found {
		return ungrouped
	}
	waiting := ungrouped
	for i, r := range c.Filters {
		if !r.matchesSource(feed, node) {
			continue
		}
		match, wait := r.evaluate(node, h, d[tcpCheck], d[udpCheck])
		if match {
			return i
		}
		if wait && waiting == ungrouped {
			waiting = i
		}
	}
	return waiting
}

func insertCandidatesByGroup(order, ids []string, ungrouped int, groupOf func(string) int) []string {
	next := slices.Clone(order)
	for _, id := range ids {
		if slices.Contains(next, id) {
			continue
		}
		g := groupOf(id)
		if g >= ungrouped {
			next = append(next, id)
			continue
		}
		lastSame := -1
		lastHigher := -1
		firstLower := -1
		for i, existing := range next {
			eg := groupOf(existing)
			if eg == g {
				lastSame = i
			} else if eg < g {
				lastHigher = i
			} else if firstLower < 0 {
				firstLower = i
			}
		}
		pos := len(next)
		switch {
		case lastSame >= 0:
			pos = lastSame + 1
		case firstLower >= 0:
			if lastHigher >= 0 && lastHigher+1 > firstLower {
				pos = lastHigher + 1
			} else {
				pos = firstLower
			}
		}
		next = slices.Insert(next, pos, id)
	}
	return next
}

func (g *gateway) insertCandidates(c Config, order, ids []string) []string {
	if len(ids) == 0 {
		return slices.Clone(order)
	}
	if len(c.Filters) == 0 {
		next := slices.Clone(order)
		for _, id := range ids {
			if !slices.Contains(next, id) {
				next = append(next, id)
			}
		}
		return next
	}
	cache := make(map[string]int, len(order)+len(ids))
	groupOf := func(id string) int {
		if idx, ok := cache[id]; ok {
			return idx
		}
		idx := filterGroupOf(c, id, g.health[id], g.detailsFor(c, id))
		cache[id] = idx
		return idx
	}
	return insertCandidatesByGroup(order, ids, len(c.Filters), groupOf)
}

func udpStatus(n Node, d Detail) string {
	if n.Proxy["type"] == "http" || n.Proxy["udp"] == false {
		return "no"
	}
	if d.Valid {
		return "yes"
	}
	return "unknown"
}
