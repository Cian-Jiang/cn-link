package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func nodeGateway(t *testing.T) (*gateway, *int) {
	t.Helper()
	g, _ := schedulerGateway(t)
	g.wgOK = true
	calls := 0
	old := installCore
	installCore = func(Config) error { calls++; return nil }
	t.Cleanup(func() { installCore = old })
	return g, &calls
}

func TestDuplicateRefreshAndChanges(t *testing.T) {
	g, calls := nodeGateway(t)
	const first = "  - {name: HK, type: http, server: a.example, port: 80, password: secret-a}\n"
	const second = "  - {name: HK, type: http, server: b.example, port: 80, password: secret-b}\n"
	const third = "  - {name: HK, type: http, server: c.example, port: 80, password: secret-c}\n"
	nodes, err := parseNodes(t.Context(), "f", []byte("proxies:\n"+first+second))
	if err != nil {
		t.Fatal(err)
	}
	a, b := nodes[0].ID, nodes[1].ID
	for i := range nodes {
		nodes[i].OriginalName = ""
	} // Existing installs only stored the display name.
	nodes[1].Alias = "客厅"
	g.cfg.Feeds = []Feed{{ID: "f", Name: "本地", Nodes: nodes}}
	g.cfg.Order = []string{b, a}
	g.active = b
	g.cfg.Last = b
	if err := g.change("node-meta", Action{ID: b, Note: "家用", Favorite: true}); err != nil {
		t.Fatal(err)
	}
	g.cfg.Results[b] = Results{tcpCheck: {IP: "203.0.113.10", Success: 10}}
	g.health[b] = Health{Checked: 10}
	update := func(raw string) {
		t.Helper()
		if err := g.refresh(Feed{ID: "f"}, []byte("proxies:\n"+raw)); err != nil {
			t.Fatal(err)
		}
	}
	update(second + first)
	n := g.cfg.Feeds[0].Nodes[0]
	if *calls != 0 || n.ID != b || n.Proxy["name"] != b || n.Alias != "客厅" || !n.Favorite || n.Note != "家用" || g.active != b || g.cfg.Results[b][tcpCheck].IP == "" {
		t.Fatal("reorder changed the running node")
	}
	update(strings.Replace(second, "secret-b", "new-secret", 1) + first)
	changes := g.cfg.Feeds[0].Changes
	if *calls != 1 || g.cfg.Last != b || !slices.Equal(g.cfg.Order, []string{b, a}) || !slices.Equal(changes.Changed, []string{"客厅"}) || changes.ActiveImpact == "" || g.health[b].Checked != 0 || g.cfg.Results[b][tcpCheck].IP != "" {
		t.Fatalf("changed credentials: %+v", changes)
	}
	g.cfg.Filters = []NodeFilter{{ID: "all", Protocol: "http"}}
	g.active = b
	update(third + first)
	changes = g.cfg.Feeds[0].Changes
	if *calls != 2 || !slices.Equal(changes.Lost, []string{"客厅"}) || !slices.Equal(changes.Removed, changes.Lost) || len(changes.Joined) != 1 || len(changes.Added) != 1 || slices.Contains(g.cfg.Order, b) || changes.ActiveImpact == "" {
		t.Fatalf("replacement: %+v", changes)
	}
	if err := g.refresh(Feed{ID: "f"}, []byte("proxies: []")); err == nil || g.cfg.Feeds[0].Changes != changes {
		t.Fatal("failed refresh lost last successful changes")
	}
	raw, _ := json.Marshal(changes)
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), ".example") {
		t.Fatal("connection details in summary")
	}
}

func TestUndoManualCandidates(t *testing.T) {
	g, calls := nodeGateway(t)
	change := func(op string, ids ...string) {
		t.Helper()
		if err := g.change(op, Action{Order: ids}); err != nil {
			t.Fatal(err)
		}
	}
	g.cfg.Order = []string{"a", "b"}
	change("order", "b", "a")
	g.cfg.Order = append(g.cfg.Order, "c")
	change("undo-candidates")
	if *calls != 0 || !slices.Equal(g.cfg.Order, []string{"a", "b", "c"}) || g.undo != nil {
		t.Fatal(g.cfg.Order)
	}
	change("remove-candidates", "a", "b")
	if *calls != 1 || g.active != reject {
		t.Fatal("batch did not revoke once")
	}
	g.cfg.Feeds[0].Nodes = g.cfg.Feeds[0].Nodes[1:]
	g.cfg.Order = append(g.cfg.Order, "d")
	change("undo-candidates")
	if *calls != 2 || !slices.Equal(g.cfg.Order, []string{"b", "c", "d"}) {
		t.Fatal(g.cfg.Order)
	}
	change("remove-candidates", "b", "c")
	change("add-candidates", "b", "c", "d")
	g.active = "b"
	change("undo-candidates")
	if *calls != 5 || !slices.Equal(g.cfg.Order, []string{"d"}) || g.active != reject {
		t.Fatal(g.cfg.Order)
	}
}

func TestNewDuplicateDoesNotReuseRemovedID(t *testing.T) {
	g, _ := nodeGateway(t)
	const first = "  - {name: HK, type: http, server: a.example, port: 80}\n"
	const second = "  - {name: HK, type: http, server: b.example, port: 80}\n"
	const third = "  - {name: HK, type: http, server: c.example, port: 80}\n"
	g.cfg.Feeds, g.cfg.Order = nil, nil
	id := ""
	update := func(raw string) []Node {
		t.Helper()
		if err := g.refresh(Feed{ID: id}, []byte("proxies:\n"+raw)); err != nil {
			t.Fatal(err)
		}
		id = g.cfg.Feeds[0].ID
		return g.cfg.Feeds[0].Nodes
	}
	nodes := update(first + second)
	a, b := nodes[0].ID, nodes[1].ID
	update(first)
	nodes = update(first + third)
	if nodes[0].ID != a || nodes[1].ID == b || nodes[1].Proxy["name"] != nodes[1].ID {
		t.Fatal("new endpoint took the removed line's history", nodes)
	}
	c := nodes[1].ID
	if nodes = update(third + first); nodes[0].ID != c || nodes[1].ID != a {
		t.Fatal("identity changed on reorder", nodes)
	}
}

func TestLegacyLiteralNumberedName(t *testing.T) {
	g, _ := nodeGateway(t)
	old, _, _ := importNodes("f", []object{{"name": "HK #2", "server": "old.example", "port": 80, "type": "http"}})
	old[0].OriginalName = ""
	old[0].Alias = "客厅"
	g.cfg.Feeds = []Feed{{ID: "f", Nodes: old}}
	g.cfg.Order = []string{old[0].ID}
	if err := g.refresh(Feed{ID: "f"}, []byte("proxies: [{name: HK, server: new.example, port: 80, type: http}]")); err != nil {
		t.Fatal(err)
	}
	if n := g.cfg.Feeds[0].Nodes[0]; len(g.cfg.Order) != 0 || n.ID == old[0].ID || n.Alias != "" {
		t.Fatal("literal name was treated as a generated number", g.cfg.Order, n)
	}
}
