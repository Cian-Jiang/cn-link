package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	mmdb "github.com/oschwald/maxminddb-golang/v2"
)

func TestProviderIdentityAliasAndDirectImport(t *testing.T) {
	const raw = `proxies:
  - {type: ss, name: "东京 · 01", server: 1.1.1.1, port: 8388, cipher: aes-128-gcm, password: p}
proxy-providers:
  home:
    type: inline
    payload:
      - {type: ss, name: "东京 01", server: 8.8.8.8, port: 8388, cipher: aes-128-gcm, password: p1}
  work:
    type: inline
    payload:
      - {type: ss, name: "东京 01", server: 9.9.9.9, port: 8388, cipher: aes-128-gcm, password: p2}
`
	nodes, err := parseNodes(t.Context(), "feed", []byte(raw))
	if err != nil || len(nodes) != 3 {
		t.Fatalf("parse: %v %d", err, len(nodes))
	}
	if nodes[0].Name != "东京 · 01" || nodes[0].Provider != "" {
		t.Fatalf("direct name split: %+v", nodes[0])
	}
	if nodes[1].Name != "东京 01" || nodes[2].Name != "东京 01" || nodes[1].Provider == nodes[2].Provider || nodes[1].ID == nodes[2].ID {
		t.Fatalf("provider identity: %+v %+v", nodes[1], nodes[2])
	}
	renamed := nodes[1]
	renamed.Alias = "客厅"
	renamed.Provider = "other"
	if !sameConnection(nodes[1], renamed) {
		t.Fatal("alias or provider treated as connection change")
	}

	t.Setenv("ADMIN_PASSWORD", "temporary-admin")
	t.Setenv("WG_HOST", "")
	t.Setenv("WG_PORT", "51820")
	path := filepath.Join(t.TempDir(), "alias.db")
	g, err := openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	feed := Feed{ID: "feed", Name: "上海来源", Nodes: nodes}
	feed.Nodes[1].Alias = "客厅"
	c := g.cfg.clone()
	c.Feeds = []Feed{feed}
	c.Order = []string{feed.Nodes[1].ID, feed.Nodes[0].ID}
	c.Results = map[string]Results{feed.Nodes[1].ID: {tcpCheck: {IP: "203.0.113.10", Success: 9, Attempt: 9}}}
	if err = g.save(c); err != nil {
		t.Fatal(err)
	}
	if err = g.refreshFrom(Feed{ID: "feed"}, []byte(raw), true); err != nil {
		t.Fatal(err)
	}
	got := g.cfg.nodes()
	home := got[feed.Nodes[1].ID]
	if home.Alias != "客厅" || home.Name != "东京 01" || home.Provider != feed.Nodes[1].Provider {
		t.Fatalf("refresh lost alias or original name: %+v", home)
	}
	if g.cfg.Results[feed.Nodes[1].ID][tcpCheck].IP != "203.0.113.10" {
		t.Fatal("same node refresh lost history")
	}
	if _, ok := got[feed.Nodes[0].ID]; !ok || got[feed.Nodes[0].ID].Provider != "" {
		t.Fatal("direct import missing after refresh")
	}
	if err = g.db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSavedProviderFilterReloadAndAppend(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "temporary-admin")
	t.Setenv("WG_HOST", "")
	t.Setenv("WG_PORT", "51820")
	path := filepath.Join(t.TempDir(), "provider-filter.db")
	g, err := openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	oldYAML := []byte(`proxy-providers:
  上海专线:
    type: inline
    payload:
      - {type: ss, name: "东京 01", server: 1.1.1.1, port: 8388, cipher: aes-128-gcm, password: p}
  广州备用:
    type: inline
    payload:
      - {type: ss, name: "大阪 01", server: 8.8.8.8, port: 8388, cipher: aes-128-gcm, password: p}
`)
	oldNodes, err := parseNodes(t.Context(), "src", oldYAML)
	if err != nil {
		t.Fatal(err)
	}
	c := g.cfg.clone()
	c.Feeds = []Feed{{ID: "src", Name: "上海来源", Nodes: oldNodes}}
	c.Order = []string{oldNodes[0].ID}
	if err = g.save(c); err != nil {
		t.Fatal(err)
	}
	if err = g.change("save-filter", Action{Filter: NodeFilter{Name: "专线", Provider: " 上海专线 ", Feed: "src", Protocol: "ss"}}); err != nil {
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
	if len(g.cfg.Filters) != 1 || g.cfg.Filters[0].Provider != "上海专线" || g.cfg.Filters[0].Feed != "src" || g.cfg.Filters[0].Protocol != "ss" {
		t.Fatalf("provider filter not restored: %+v", g.cfg.Filters)
	}
	edited := g.cfg.Filters[0]
	edited.Name = "专线改"
	if err = g.change("save-filter", Action{Filter: edited}); err != nil || g.cfg.Filters[0].Name != "专线改" || g.cfg.Filters[0].Provider != "上海专线" {
		t.Fatal("provider filter edit failed")
	}
	nextYAML := []byte(`proxy-providers:
  上海专线:
    type: inline
    payload:
      - {type: ss, name: "东京 01", server: 1.1.1.1, port: 8388, cipher: aes-128-gcm, password: p}
      - {type: ss, name: "东京 02", server: 1.0.0.1, port: 8388, cipher: aes-128-gcm, password: p}
  广州备用:
    type: inline
    payload:
      - {type: ss, name: "大阪 01", server: 8.8.8.8, port: 8388, cipher: aes-128-gcm, password: p}
      - {type: ss, name: "大阪 02", server: 9.9.9.9, port: 8388, cipher: aes-128-gcm, password: p}
`)
	nextNodes, err := parseNodes(t.Context(), "src", nextYAML)
	if err != nil {
		t.Fatal(err)
	}
	added, waiting := additions(g.cfg.Feeds[0], Feed{ID: "src", Nodes: nextNodes}, g.cfg.Filters)
	if len(waiting) != 0 || len(added) != 1 {
		t.Fatalf("append set: %v %v", added, waiting)
	}
	var matched Node
	for _, n := range nextNodes {
		if n.ID == added[0] {
			matched = n
		}
	}
	if matched.Name != "东京 02" || matched.Provider != "上海专线" {
		t.Fatalf("wrong node appended: %+v", matched)
	}
	order := append(slices.Clone(g.cfg.Order), added...)
	if !slices.Equal(order, []string{oldNodes[0].ID, added[0]}) {
		t.Fatalf("candidate order changed: %v", order)
	}

	status, err := g.status("nodes")
	if err != nil {
		t.Fatal(err)
	}
	feeds := status["Feeds"].([]object)
	found := false
	for _, n := range feeds[0]["Nodes"].([]object) {
		if n["Original"] == "东京 01" && n["Provider"] == "上海专线" {
			found = true
		}
		if n["Provider"] == nil {
			t.Fatal("status omitted Provider")
		}
	}
	if !found {
		t.Fatalf("status provider: %v", feeds[0]["Nodes"])
	}
}

func TestProviderFilterRefreshAppend(t *testing.T) {
	g, _ := schedulerGateway(t)
	g.wgOK = true
	oldYAML := []byte(`proxy-providers:
  上海专线:
    type: inline
    payload:
      - {type: ss, name: "东京 01", server: 1.1.1.1, port: 8388, cipher: aes-128-gcm, password: p}
  广州备用:
    type: inline
    payload:
      - {type: ss, name: "大阪 01", server: 8.8.8.8, port: 8388, cipher: aes-128-gcm, password: p}
`)
	oldNodes, err := parseNodes(t.Context(), "src", oldYAML)
	if err != nil {
		t.Fatal(err)
	}
	c := g.cfg.clone()
	c.Feeds = []Feed{{ID: "src", Name: "上海来源", Nodes: oldNodes}}
	c.Order = []string{oldNodes[0].ID}
	c.Filters = []NodeFilter{{ID: "p", Provider: "上海专线", Feed: "src", Protocol: "ss"}}
	if err = g.save(c); err != nil {
		t.Fatal(err)
	}
	nextYAML := []byte(`proxy-providers:
  上海专线:
    type: inline
    payload:
      - {type: ss, name: "东京 01", server: 1.1.1.1, port: 8388, cipher: aes-128-gcm, password: p}
      - {type: ss, name: "东京 02", server: 1.0.0.1, port: 8388, cipher: aes-128-gcm, password: p}
  广州备用:
    type: inline
    payload:
      - {type: ss, name: "大阪 01", server: 8.8.8.8, port: 8388, cipher: aes-128-gcm, password: p}
      - {type: ss, name: "大阪 02", server: 9.9.9.9, port: 8388, cipher: aes-128-gcm, password: p}
`)
	if err = g.refreshFrom(Feed{ID: "src"}, nextYAML, true); err != nil {
		if strings.Contains(err.Error(), "内核") {
			t.Skip("refresh install needs the gateway tun device: " + err.Error())
		}
		t.Fatal(err)
	}
	if len(g.cfg.Order) != 2 || g.cfg.Order[0] != oldNodes[0].ID {
		t.Fatalf("refresh changed original order: %v", g.cfg.Order)
	}
	added := g.cfg.nodes()[g.cfg.Order[1]]
	if added.Name != "东京 02" || added.Provider != "上海专线" {
		t.Fatalf("refresh appended wrong node: %+v order=%v", added, g.cfg.Order)
	}
}

func TestExitChangeEvents(t *testing.T) {
	g, _ := schedulerGateway(t)
	old := regionCode
	regionCode = func(_ *gateway, ip string) string {
		switch ip {
		case ipCN, ipCNB:
			return "CN"
		case ipUS, ipUSB:
			return "US"
		default:
			return ""
		}
	}
	t.Cleanup(func() { regionCode = old })
	at := now()
	g.cfg.Results = map[string]Results{
		"a": {tcpCheck: {IP: ipCN, Success: at, Attempt: at}, udpCheck: {IP: ipUS, Success: at, Attempt: at}},
		"b": {tcpCheck: {IP: ipCNB, Success: at, Attempt: at}, udpCheck: {IP: ipCNB, Success: at, Attempt: at}},
	}
	g.cfg.Settings.Mainland = true
	g.cfg.Settings.AllowDirect = false
	g.mu.Lock()
	if err := g.applyExit("b", "出口切换"); err != nil {
		g.mu.Unlock()
		t.Fatal(err)
	}
	g.mu.Unlock()
	if g.active != "b" {
		t.Fatalf("switch failed: %s", g.active)
	}
	if !eventHas(g, "出口切换") {
		t.Fatalf("missing switch event: %v", g.events)
	}
	g.cfg.Settings.AllowDirect = true
	g.cfg.Settings.Mainland = false
	g.lastResult = clock()
	g.mu.Lock()
	if err := g.applyExit(direct, "出口切换"); err != nil {
		g.mu.Unlock()
		t.Fatal(err)
	}
	g.mu.Unlock()
	if !eventHas(g, "VPS 直连") {
		t.Fatalf("missing emergency enter: %v", g.events)
	}
	g.mu.Lock()
	if err := g.applyExit("b", "出口切换"); err != nil {
		g.mu.Unlock()
		t.Fatal(err)
	}
	g.mu.Unlock()
	exited := false
	for _, e := range g.events {
		if strings.Contains(e.Message, "VPS 直连") && strings.Contains(e.Message, "→") && !strings.HasSuffix(e.Message, "VPS 直连") {
			exited = true
		}
	}
	if g.active != "b" || !exited {
		t.Fatalf("missing emergency exit: active=%s events=%v", g.active, g.events)
	}

	g2, _ := schedulerGateway(t)
	regionCode = func(_ *gateway, ip string) string {
		switch ip {
		case ipCN, ipCNB:
			return "CN"
		case ipUS, ipUSB:
			return "US"
		default:
			return ""
		}
	}
	g2.cfg.Settings.Mainland = true
	g2.cfg.Results = map[string]Results{
		"a": {tcpCheck: {IP: ipCN, Success: at, Attempt: at}, udpCheck: {IP: ipUS, Success: at, Attempt: at}},
	}
	g2.active = "a"
	g2.mu.Lock()
	if err := g2.apply("a"); err != nil {
		g2.mu.Unlock()
		t.Fatal(err)
	}
	g2.mu.Unlock()
	if !g2.udpBlocked || !eventHas(g2, "业务 UDP 已阻断") {
		t.Fatalf("missing UDP block: blocked=%v events=%v", g2.udpBlocked, g2.events)
	}
	g2.cfg.Results["a"] = Results{tcpCheck: {IP: ipCN, Success: at, Attempt: at}, udpCheck: {IP: ipCN, Success: at, Attempt: at}}
	g2.mu.Lock()
	if err := g2.apply("a"); err != nil {
		g2.mu.Unlock()
		t.Fatal(err)
	}
	g2.mu.Unlock()
	if g2.udpBlocked || !eventHas(g2, "已恢复业务 UDP") {
		t.Fatalf("missing UDP restore: blocked=%v events=%v", g2.udpBlocked, g2.events)
	}
	for _, e := range append(g.events, g2.events...) {
		if strings.Contains(e.Message, "https://") || strings.Contains(e.Message, "password") {
			t.Fatalf("event leaked secret: %s", e.Message)
		}
	}
}

func eventHas(g *gateway, part string) bool {
	for _, e := range g.events {
		if strings.Contains(e.Message, part) {
			return true
		}
	}
	return false
}

func TestAutoRefreshEventsAndSchedule(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "temporary-admin")
	t.Setenv("WG_HOST", "")
	t.Setenv("WG_PORT", "51820")
	g, err := openGateway(filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer g.db.Close()
	content := []byte("proxies:\n  - {name: home, type: http, server: example.org, port: 80}\n")
	nodes, err := parseNodes(t.Context(), "local", content)
	if err != nil {
		t.Fatal(err)
	}
	c := g.cfg.clone()
	c.Feeds = []Feed{{ID: "local", Name: "home.yaml", Nodes: nodes, Updated: 10, Attempt: 10}}
	if err = g.save(c); err != nil {
		t.Fatal(err)
	}
	count := func(part string) int {
		n := 0
		for _, e := range g.events {
			if strings.Contains(e.Message, part) {
				n++
			}
			if strings.Contains(e.Message, "https://") || strings.Contains(e.Message, "password") || strings.Contains(e.Message, "token") {
				t.Fatalf("event leaked secret or URL: %s", e.Message)
			}
		}
		return n
	}
	if err = g.refreshFrom(Feed{ID: "local"}, content, true); err != nil {
		t.Fatal(err)
	}
	firstAttempt := g.cfg.Feeds[0].Attempt
	firstUpdated := g.cfg.Feeds[0].Updated
	if firstAttempt == 10 || firstUpdated == 10 || g.cfg.Feeds[0].Error != "" {
		t.Fatalf("auto success did not update times: %+v", g.cfg.Feeds[0])
	}
	if err = g.refreshFrom(Feed{ID: "local"}, content, true); err != nil {
		t.Fatal(err)
	}
	if g.cfg.Feeds[0].Attempt < firstAttempt || g.cfg.Feeds[0].Updated < firstUpdated {
		t.Fatal("second auto success skipped schedule times")
	}
	if count("文件已导入") != 0 {
		t.Fatalf("unchanged auto success recorded: %v", g.events)
	}
	if err = g.refresh(Feed{ID: "local"}, content); err != nil {
		t.Fatal(err)
	}
	if count("文件已导入") != 1 {
		t.Fatalf("manual refresh missing event: %v", g.events)
	}
	bad := []byte("proxies: []\n")
	if err = g.refreshFrom(Feed{ID: "local"}, bad, true); err == nil {
		t.Fatal("expected auto failure")
	}
	failAttempt := g.cfg.Feeds[0].Attempt
	if g.cfg.Feeds[0].Error == "" || failAttempt == 0 {
		t.Fatal("auto failure did not record attempt")
	}
	if count("订阅更新失败") != 1 {
		t.Fatalf("first failure missing: %v", g.events)
	}
	if err = g.refreshFrom(Feed{ID: "local"}, bad, true); err == nil {
		t.Fatal("expected repeated auto failure")
	}
	if count("订阅更新失败") != 1 {
		t.Fatalf("repeated auto error recorded again: %v", g.events)
	}
	if g.cfg.Feeds[0].Attempt < failAttempt {
		t.Fatal("repeated auto failure skipped attempt time")
	}
	if err = g.refreshFrom(Feed{ID: "local"}, content, true); err != nil {
		t.Fatal(err)
	}
	if count("文件已导入") != 2 {
		t.Fatalf("recovery missing event: %v", g.events)
	}
}

func TestLocalRegionRejudgeEvents(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "temporary-admin")
	t.Setenv("WG_HOST", "")
	t.Setenv("WG_PORT", "51820")
	g, err := openGateway(filepath.Join(t.TempDir(), "rejudge.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer g.db.Close()
	g.cfg.Feeds = []Feed{{ID: "feed", Name: "feed", Nodes: []Node{
		{ID: "a", Name: "A", Proxy: object{"type": "ss"}},
		{ID: "b", Name: "B", Proxy: object{"type": "ss"}},
	}}}
	g.cfg.Order = []string{"a", "b"}
	g.cfg.Results = map[string]Results{
		"a": {tcpCheck: {IP: ipCN, Success: 1, Attempt: 1}},
		"b": {tcpCheck: {IP: ipCNB, Success: 1, Attempt: 1}},
	}
	g.cfg.Settings.Mainland = true
	g.active = "a"
	attachTestGeo(t, g)
	queried := 0
	oldQuery := queryExit
	queryExit[0] = func() (string, error) { queried++; return "", errNoIP }
	queryExit[1] = func() (string, error) { queried++; return "", errNoIP }
	queryExit[2] = func() (string, error) { queried++; return "", errNoIP }
	t.Cleanup(func() { queryExit = oldQuery })

	g.mu.Lock()
	before := g.regionSnapshot()
	g.mu.Unlock()
	buf := buildTestCityDB(map[string]string{ipCN: "CN", ipCNB: "US", ipUS: "US", ipUSB: "US"})
	r, err := mmdb.OpenBytes(buf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	g.mu.Lock()
	g.geo.city = r
	g.noteRegionChanges(before)
	g.mu.Unlock()
	if queried != 0 {
		t.Fatal("local rejudge issued an external query")
	}
	if g.active != "a" {
		t.Fatal("backup exclusion switched exit")
	}
	found := 0
	for _, e := range g.events {
		if strings.Contains(e.Message, "地区排除") && strings.Contains(e.Message, "B") && strings.Contains(e.Message, "tcp") {
			found++
		}
		if strings.Contains(e.Message, "https://") || strings.Contains(e.Message, ipCNB) {
			t.Fatalf("event leaked address: %s", e.Message)
		}
	}
	if found != 1 {
		t.Fatalf("missing backup exclusion: %v", g.events)
	}
	g.mu.Lock()
	g.noteRegionChanges(g.regionSnapshot())
	g.mu.Unlock()
	again := 0
	for _, e := range g.events {
		if strings.Contains(e.Message, "地区排除") {
			again++
		}
	}
	if again != 1 {
		t.Fatalf("same exclusion repeated: %v", g.events)
	}

	g2, err := openGateway(filepath.Join(t.TempDir(), "rejudge-off.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer g2.db.Close()
	g2.cfg.Feeds = g.cfg.Feeds
	g2.cfg.Results = g.cfg.Results
	g2.cfg.Settings.Mainland = false
	attachTestGeo(t, g2)
	g2.mu.Lock()
	beforeOff := g2.regionSnapshot()
	g2.geo.city = r
	g2.noteRegionChanges(beforeOff)
	g2.mu.Unlock()
	for _, e := range g2.events {
		if strings.Contains(e.Message, "地区排除") || strings.Contains(e.Message, "已排除") {
			t.Fatalf("mainland off recorded exclusion: %s", e.Message)
		}
	}
}

func TestParseUserinfo(t *testing.T) {
	rem, exp := parseUserinfo(" Upload = 100 ; Download = 250 ; Total = 1000 ; Expire = 1799999999 ")
	if rem != 650 || exp != 1799999999 {
		t.Fatalf("basic userinfo: got rem=%d exp=%d", rem, exp)
	}
	rem, exp = parseUserinfo("upload=-50; download=100; total=500; expire=-1")
	if rem != 400 || exp != 0 {
		t.Fatalf("negative values should be ignored: got rem=%d exp=%d", rem, exp)
	}
	rem, exp = parseUserinfo("upload=9223372036854775800; download=9223372036854775800; total=1000")
	if rem != 0 || exp != 0 {
		t.Fatalf("underflow guard failed: got rem=%d exp=%d", rem, exp)
	}
	rem, exp = parseUserinfo("upload=1e2; download=2.5e2; total=1.0e3; expire=1735689600.0")
	if rem != 650 || exp != 1735689600 {
		t.Fatalf("float/scientific userinfo: got rem=%d exp=%d", rem, exp)
	}
}
