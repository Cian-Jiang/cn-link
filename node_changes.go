package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type sourceName struct{ provider, name string }

func nodeSource(n Node) sourceName {
	name := n.OriginalName
	if name == "" {
		name = n.Name
	}
	return sourceName{n.Provider, name}
}

// Older imports only stored the numbered display name. A literal name in
// the incoming source takes precedence over interpreting that suffix, and a
// number was only ever generated next to a stored node with the base name.
func previousSource(n Node, stored map[sourceName]bool, incoming map[sourceName]int) sourceName {
	k := nodeSource(n)
	if n.OriginalName == "" && incoming[k] == 0 {
		if i := strings.LastIndex(k.name, " #"); i > 0 {
			number, err := strconv.Atoi(k.name[i+2:])
			base := sourceName{k.provider, k.name[:i]}
			if err == nil && number >= 2 && stored[base] && incoming[base] > 0 {
				return base
			}
		}
	}
	return k
}

type nodeIdentity struct {
	sourceName
	host, port, protocol string
}

// Match within a single feed. Only duplicate names need endpoint details.
// The proxy name is also the selector key in Mihomo.
func reconcileNodes(feed string, old, next []Node) {
	incoming := make(map[sourceName]int)
	previous := make(map[sourceName]int)
	stored := make(map[sourceName]bool)
	reserved := make(map[string]bool)
	for _, n := range next {
		incoming[nodeSource(n)]++
	}
	for _, n := range old {
		stored[nodeSource(n)] = true
	}
	for _, n := range old {
		previous[previousSource(n, stored, incoming)]++
		reserved[n.ID] = true
	}
	identity := func(k sourceName, n Node) nodeIdentity {
		key := nodeIdentity{sourceName: k}
		if incoming[k] > 1 || previous[k] > 1 {
			key.host = strings.ToLower(strings.TrimSpace(fmt.Sprint(n.Proxy["server"])))
			key.port = fmt.Sprint(n.Proxy["port"])
			key.protocol = fmt.Sprint(n.Proxy["type"])
		}
		return key
	}
	matches := make(map[nodeIdentity][]Node)
	for _, n := range old {
		key := identity(previousSource(n, stored, incoming), n)
		matches[key] = append(matches[key], n)
	}
	for i, n := range next {
		k := nodeSource(n)
		key := identity(k, n)
		if prior := matches[key]; len(prior) > 0 {
			prev := prior[0]
			matches[key] = prior[1:]
			n.ID, n.Alias, n.Note, n.Favorite = prev.ID, prev.Alias, prev.Note, prev.Favorite
		} else if reserved[n.ID] || incoming[k] > 1 {
			// A newly numbered line must not inherit another endpoint's selection,
			// nor the statistics of one removed earlier.
			n.ID = feed + "-" + token(8)
		}
		n.Proxy["name"] = n.ID
		next[i] = n
	}
}

func feedChanges(before, after []Node, order, added []string, active string) *FeedChanges {
	changes := &FeedChanges{}
	old := make(map[string]Node, len(before))
	next := make(map[string]bool, len(after))
	candidates := make(map[string]bool, len(order))
	for _, id := range order {
		candidates[id] = true
	}
	for _, n := range before {
		old[n.ID] = n
	}
	joined := make(map[string]bool, len(added))
	for _, id := range added {
		joined[id] = true
	}
	for _, n := range after {
		next[n.ID] = true
		if prev, ok := old[n.ID]; !ok {
			changes.Added = append(changes.Added, n.display())
		} else if !sameConnection(prev, n) {
			changes.Changed = append(changes.Changed, n.display())
			if n.ID == active {
				changes.ActiveImpact = "当前出口参数已变化 · " + n.display()
			}
		}
		if joined[n.ID] {
			changes.Joined = append(changes.Joined, n.display())
		}
	}
	for _, n := range before {
		if !next[n.ID] {
			changes.Removed = append(changes.Removed, n.display())
			if candidates[n.ID] {
				changes.Lost = append(changes.Lost, n.display())
			}
			if n.ID == active {
				changes.ActiveImpact = "当前出口已移除 · " + n.display()
			}
		}
	}
	return changes
}

func (g *gateway) undoOrder(c Config) []string {
	nodes := c.nodes()
	prior := make(map[string]bool)
	var order, extra []string
	for _, id := range g.undo.Order {
		if _, ok := nodes[id]; ok {
			order = append(order, id)
			prior[id] = true
		}
	}
	for _, id := range g.undo.Added {
		prior[id] = true
	}
	for _, id := range c.Order {
		if !prior[id] {
			extra = append(extra, id)
		}
	}
	return g.insertCandidates(c, order, extra)
}

func sameMembers(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]bool, len(a))
	for _, id := range a {
		set[id] = true
	}
	return !slices.ContainsFunc(b, func(id string) bool { return !set[id] })
}
