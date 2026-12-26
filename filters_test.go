package main

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestFilterNewNodesOnly(t *testing.T) {
	makeNode := func(id string) Node { return Node{ID: id, Name: id, Proxy: object{"type": "ss"}} }
	old := Feed{ID: "one", Nodes: []Node{makeNode("上海1"), makeNode("上海2"), makeNode("手动移除")}}
	next := Feed{ID: "one", Name: "回国", Nodes: []Node{makeNode("上海3"), makeNode("上海2"), makeNode("手动移除"), makeNode("广州1"), makeNode("上海4"), makeNode("上海1"), makeNode("北京")}}
	rules := []NodeFilter{
		{ID: "verified", Query: "上海", Result: "ok"},
		{Query: "回国 SS 上海", Feed: "one", Membership: "out"},
		{Query: "上海"},
		{Query: "手动移除"},
		{Query: "北京", Paused: true},
		{Query: "北京", Feed: "two"},
		{ID: "fast", Query: "广州", Max: 120},
	}
	added, waiting := additions(old, next, rules)
	order := append([]string{"上海2", "上海1"}, added...)
	if !slices.Equal(order, []string{"上海2", "上海1", "上海3", "上海4"}) || len(waiting) != 1 || waiting[0].ID != "广州1" || !slices.Equal(waiting[0].Rules, []string{"fast"}) {
		t.Fatalf("order %v waiting %v", order, waiting)
	}
	if again, tests := additions(next, next, rules); len(again)+len(tests) != 0 {
		t.Fatal("unchanged nodes were processed again")
	}
	fast := rules[len(rules)-1]
	if !fast.matchesSample(sample{120, true}) || fast.matchesSample(sample{121, true}) || fast.matchesSample(sample{0, true}) || fast.matchesSample(sample{0, false}) {
		t.Fatal("latency match error")
	}
}
func TestSavedFilterPersists(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "temporary-admin")
	t.Setenv("WG_HOST", "")
	t.Setenv("WG_PORT", "51820")
	path := filepath.Join(t.TempDir(), "filters.db")
	g, err := openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	c := g.cfg.clone()
	c.Feeds = []Feed{{ID: "one", Nodes: []Node{{ID: "a"}, {ID: "b"}}}}
	c.Order = []string{"b", "a"}
	if err = g.save(c); err != nil {
		t.Fatal(err)
	}
	if err = g.change("save-filter", Action{Filter: NodeFilter{Query: " 上海  ss 、 广州, 深圳 ", Exclude: " 测试，维护 ", Max: 150, Feed: "one"}}); err != nil {
		t.Fatal(err)
	}
	if err = g.db.Close(); err != nil {
		t.Fatal(err)
	}
	g, err = openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	defer g.db.Close()
	r := g.cfg.Filters[0]
	if r.Query != "上海 ss、广州、深圳" || r.Exclude != "测试、维护" || r.Max != 150 || r.Feed != "one" || r.Paused {
		t.Fatal("filter not restored")
	}
	for _, op := range []string{"pause-filter", "resume-filter", "delete-filter"} {
		if err = g.change(op, Action{ID: r.ID}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(g.cfg.Order, c.Order) {
			t.Fatal("changed existing candidates")
		}
		if op != "delete-filter" && g.cfg.Filters[0].Paused != (op == "pause-filter") {
			t.Fatal("pause state not saved")
		}
	}
	if len(g.cfg.Filters) != 0 {
		t.Fatal("rule not deleted")
	}
}

func TestFilterIncludeAndExclude(t *testing.T) {
	f := Feed{ID: "one", Name: "回国"}
	for _, name := range []string{"上海01", "上海测试", "广州02", "深圳03", "深圳维护", "北京", "广州VIP"} {
		f.Nodes = append(f.Nodes, Node{ID: name, Name: name, Proxy: object{"type": "ss"}})
	}
	r := NodeFilter{ID: "cities", Query: "上海、 广州，深圳, ,", Exclude: "测试、维护 vip"}
	added, waiting := additions(Feed{}, f, []NodeFilter{r})
	if !slices.Equal(added, []string{"上海01", "广州02", "深圳03"}) || len(waiting) > 0 {
		t.Fatalf("unexpected matches %v %v", added, waiting)
	}
	r.Max = 200
	added, waiting = additions(Feed{}, f, []NodeFilter{r})
	if len(added) != 0 || len(waiting) != 3 || waiting[0].ID != "上海01" || waiting[1].ID != "广州02" || waiting[2].ID != "深圳03" {
		t.Fatalf("wrong nodes queued for latency: %v", waiting)
	}
	r.Query = ""
	if !r.matchesSource(f, f.Nodes[5]) || r.matchesSource(f, f.Nodes[1]) {
		t.Fatal("exclude-only filter")
	}
	r.Query = "回国、ss"
	if r.matchesSource(f, f.Nodes[0]) {
		t.Fatal("matched feed or protocol as a name")
	}
	f.Nodes[2].Alias = "家庭 备用"
	r.Protocol = "ss"
	r.Query = "上海 HTTP、广州 备用"
	if r.matchesSource(f, f.Nodes[0]) || !r.matchesSource(f, f.Nodes[2]) {
		t.Fatal("whitespace should require all words in a group")
	}
}

func TestEditSavedFilter(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "temporary-admin")
	t.Setenv("WG_HOST", "")
	t.Setenv("WG_PORT", "51820")
	path := filepath.Join(t.TempDir(), "edit.db")
	g, err := openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	c := g.cfg.clone()
	c.Order = []string{"b", "a"}
	c.Filters = []NodeFilter{{ID: "original", Query: "上海", Paused: true}, {ID: "other", Name: "北京", Query: "北京"}}
	if err := g.save(c); err != nil {
		t.Fatal(err)
	}
	r := NodeFilter{ID: "original", Name: " 华南线路 ", Query: "广州,深圳", Exclude: "测试", Max: 150}
	if err := g.change("save-filter", Action{Filter: r}); err != nil {
		t.Fatal(err)
	}
	g.db.Close()
	g, err = openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	defer g.db.Close()
	if len(g.cfg.Filters) != 2 || g.cfg.Filters[1] != c.Filters[1] || !slices.Equal(c.Order, g.cfg.Order) {
		t.Fatal("edit changed another rule or candidate order")
	}
	got := g.cfg.Filters[0]
	if got.ID != r.ID || got.Name != "华南线路" || got.Query != "广州、深圳" || got.Exclude != "测试" || got.Max != 150 || !got.Paused {
		t.Fatalf("edit not persisted: %v", got)
	}
	if err := g.change("resume-filter", Action{ID: r.ID}); err != nil {
		t.Fatal(err)
	}
	got.Name = "家庭线路"
	if err := g.change("save-filter", Action{Filter: got}); err != nil || g.cfg.Filters[0].Paused || g.cfg.Filters[0].Name != "家庭线路" {
		t.Fatal("rename overwrote enabled state")
	}
	r.ID = "deleted"
	if err := g.change("save-filter", Action{Filter: r}); err == nil {
		t.Fatal("recreated deleted rule")
	}
}

func TestFilterWaitsOnlyForRequiredEvidence(t *testing.T) {
	n := Node{ID: "new", Name: "东京", Proxy: object{"type": "ss"}}
	f := Feed{ID: "source", Name: "上海", Nodes: []Node{n}}
	for _, r := range []NodeFilter{{Status: "untested"}, {UDP: "unknown"}, {Result: "untested"}} {
		add, pending := additions(Feed{}, f, []NodeFilter{r})
		if !slices.Equal(add, []string{n.ID}) || len(pending) != 0 {
			t.Fatalf("known initial state: %v %v", add, pending)
		}
	}
	rule := NodeFilter{ID: "cn", Region: "cn", UDP: "yes", Max: 100}
	add, pending := additions(Feed{}, f, []NodeFilter{rule, {Query: "上海"}, {Protocol: "http"}})
	if len(add) != 0 || len(pending) != 1 || !slices.Equal(pending[0].Rules, []string{"cn"}) {
		t.Fatalf("unexpected pending: %v %v", add, pending)
	}
	tcp := Detail{Valid: true, Place: Place{Code: "CN"}}
	health := Health{Checked: 1, Delay: 100, Known: true}
	if match, wait := rule.evaluate(n, health, tcp, Detail{}); match || !wait {
		t.Fatal("missing UDP evidence treated as final")
	}
	if match, wait := rule.evaluate(n, health, tcp, Detail{Valid: true}); !match || wait {
		t.Fatal("did not consume available evidence")
	}
	if match, wait := rule.evaluate(n, Health{Checked: 1, Delay: 101, Known: true}, tcp, Detail{}); match || wait {
		t.Fatal("waited for evidence despite failed delay condition")
	}
	n.Proxy["udp"] = false
	if match, wait := rule.evaluate(n, health, tcp, Detail{}); match || wait {
		t.Fatal("waited for unsupported UDP")
	}
}

func TestFilterUnknownHealthWaits(t *testing.T) {
	n := Node{ID: "new", Name: "东京", Proxy: object{"type": "ss"}}
	unknown := Health{Checked: 2, Known: false, Delay: 0, LastDelay: 35, LastChecked: 1}
	if unknown.Checked == 0 || unknown.Known || unknown.LastDelay == 0 {
		t.Fatal("fixture")
	}
	for _, r := range []NodeFilter{{Result: "ok"}, {Result: "failed"}, {Max: 100}, {Result: "ok", Max: 100}} {
		match, wait := r.evaluate(n, unknown, Detail{Status: "untested"}, Detail{})
		if match || !wait {
			t.Fatalf("unknown matched or settled: %+v match=%v wait=%v", r, match, wait)
		}
		if r.matchesHealth(unknown) || r.matchesSample(sample{unknown.LastDelay, true}) && r.Result == "failed" {
			t.Fatalf("unknown used history: %+v", r)
		}
		if r.matchesHealth(unknown) {
			t.Fatalf("unknown treated as judged: %+v", r)
		}
	}
	ok := NodeFilter{Result: "ok", Max: 100}
	if match, wait := ok.evaluate(n, Health{Checked: 3, Known: true, Delay: 35, LastDelay: 35}, Detail{}, Detail{}); !match || wait {
		t.Fatal("known success should match")
	}
	if match, wait := ok.evaluate(n, Health{Checked: 3, Known: true, Delay: 0, LastDelay: 35}, Detail{}, Detail{}); match || wait {
		t.Fatal("known failure should not match success or delay cap")
	}
	failed := NodeFilter{Result: "failed"}
	if match, wait := failed.evaluate(n, Health{Checked: 3, Known: true, Delay: 0}, Detail{}, Detail{}); !match || wait {
		t.Fatal("known failure should match")
	}
	if match, wait := failed.evaluate(n, Health{Checked: 3, Known: true, Delay: 35}, Detail{}, Detail{}); match || wait {
		t.Fatal("known success should not match failure")
	}
	if match, wait := (NodeFilter{Result: "untested"}).evaluate(n, unknown, Detail{}, Detail{}); match || wait {
		t.Fatal("unknown counted as untested")
	}
}

func TestProviderFilterIndependentOfName(t *testing.T) {
	feed := Feed{ID: "src", Name: "上海来源"}
	n := Node{ID: "n1", Name: "东京 01", Alias: "客厅", Provider: "上海专线", Proxy: object{"type": "ss"}}
	plain := Node{ID: "n2", Name: "东京 01", Proxy: object{"type": "http"}}
	feed.Nodes = []Node{n, plain}
	nameShanghai := NodeFilter{Query: "上海"}
	if nameShanghai.matchesSource(feed, n) {
		t.Fatal("name search hit feed or provider text")
	}
	if (NodeFilter{Exclude: "上海"}).matchesSource(feed, n) == false {
		t.Fatal("exclude shanghai removed tokyo node")
	}
	if !(NodeFilter{Query: "东京"}).matchesSource(feed, n) || !(NodeFilter{Query: "客厅"}).matchesSource(feed, n) {
		t.Fatal("original name or alias missed")
	}
	byProvider := NodeFilter{Provider: "上海专线"}
	if !byProvider.matchesSource(feed, n) || byProvider.matchesSource(feed, plain) {
		t.Fatal("provider filter mismatch")
	}
	combo := NodeFilter{Provider: "上海专线", Feed: "src", Protocol: "ss"}
	if !combo.matchesSource(feed, n) {
		t.Fatal("provider did not intersect with feed and protocol")
	}
	combo.Protocol = "http"
	if combo.matchesSource(feed, n) {
		t.Fatal("protocol intersection ignored")
	}
	if !(NodeFilter{}).matchesSource(feed, plain) {
		t.Fatal("direct import without provider should match empty provider filter")
	}
}
