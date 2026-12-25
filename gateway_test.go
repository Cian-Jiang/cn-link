package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPriorityAndRecovery(t *testing.T) {
	c := Config{Order: []string{"a", "b"}}
	h := map[string]Health{}
	check := func(want string) {
		t.Helper()
		if got := choose(c, h); got != want {
			t.Fatalf("want %s, got %s", want, got)
		}
	}
	check(reject)
	h["a"] = Health{}.sample(100, true)
	h["b"] = Health{}.sample(5, true)
	check("a")
	h["a"] = h["a"].sample(0, true)
	check("a")
	h["a"] = h["a"].sample(0, true)
	check("b")
	h["a"] = h["a"].sample(20, true)
	check("b")
	h["a"] = h["a"].sample(0, false)
	h["a"] = h["a"].sample(22, true)
	check("b")
	h["a"] = h["a"].sample(23, true)
	check("a")
	c.Order = []string{"b", "a"}
	check("b")
	for _, id := range c.Order {
		h[id] = h[id].sample(0, true).sample(0, true)
	}
	check(reject)
	c.Settings.AllowDirect = true
	check(direct)
	h["a"] = h["a"].sample(0, false)
	check(reject)
	c.Order = nil
	check(reject)
}
func TestSubscriptionIsolation(t *testing.T) {
	raw := []byte(`rules: ["MATCH,DIRECT"]
external-controller: "0.0.0.0:1234"
proxies:
 - {name: bypass, type: direct}
 - {name: 临时, type: http, server: example.org, port: 443, dialer-proxy: DIRECT, routing-mark: 7102}
 - {name: backup, type: socks5, server: example.net, port: 443}
`)
	nodes, err := parseNodes(t.Context(), "one", raw)
	if err != nil || len(nodes) != 2 {
		t.Fatal(err)
	}
	others, _ := parseNodes(t.Context(), "two", raw)
	if nodes[0].ID == others[0].ID {
		t.Fatal("names must be scoped to a provider")
	}
	c := Config{Feeds: []Feed{{Nodes: nodes}}, Order: []string{nodes[1].ID}}
	b, err := coreConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, unsafe := range []string{"DIRECT", "0.0.0.0:1234", "7102", "dialer-proxy", direct} {
		if strings.Contains(string(b), unsafe) {
			t.Fatalf("unexpected %s in config", unsafe)
		}
	}
	var cfg struct {
		Groups []struct {
			Proxies []string
			Empty   string `json:"empty-fallback"`
		} `json:"proxy-groups"`
		Rules []string
	}
	if err = json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	g := cfg.Groups[0]
	if len(g.Proxies) != 2 || g.Proxies[0] != reject || g.Proxies[1] != nodes[1].ID || g.Empty != reject || cfg.Rules[len(cfg.Rules)-1] != "MATCH,REJECT" {
		t.Fatal("unsafe group or UDP fallback")
	}
	for _, bad := range []string{"proxies: []", "proxies: [{type: direct}]", "proxies: [{type: http, name: bad, server: 169.254.169.254}]"} {
		if _, err = parseNodes(t.Context(), "bad", []byte(bad)); err == nil {
			t.Error("invalid feed accepted")
		}
	}
}
func TestAdminAndPersistence(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "test-secret-123")
	t.Setenv("WG_HOST", "vpn.example.org")
	t.Setenv("WG_PORT", "51999")
	path := filepath.Join(t.TempDir(), "test.db")
	g, err := openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	c := g.cfg.clone()
	c.Feeds = []Feed{{ID: "one", Name: "test", URL: "https://example.org/private-token"}}
	if err = g.save(c); err != nil {
		t.Fatal(err)
	}
	g.db.Close()
	g, err = openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	defer g.db.Close()
	if g.cfg.Settings.Port != 51999 || g.cfg.ServerKey != c.ServerKey || g.cfg.Feeds[0].URL != c.Feeds[0].URL {
		t.Fatal("restart lost config")
	}
	h := handler(g)
	call := func(method, path string, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CN-Link", "1")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if call("GET", "/api/state", "", nil).Code != 401 {
		t.Fatal("missing auth")
	}
	w := call("POST", "/api/login", `{"Password":"test-secret-123"}`, nil)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	cookie := w.Result().Cookies()[0]
	res := call("GET", "/api/state", "", cookie).Result()
	data, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatal(res.StatusCode)
	}
	for _, s := range []string{"private-token", c.ServerKey, c.Secret, "test-secret-123"} {
		if strings.Contains(string(data), s) {
			t.Fatal("state leaked credentials")
		}
	}
	call("POST", "/api/logout", "{}", cookie)
	if call("GET", "/api/state", "", cookie).Code != 401 {
		t.Fatal("logout failed")
	}
}

func TestSubscriptionNativeFormats(t *testing.T) {
	const uris = "trojan://example-password@proxy.example.com:443?sni=example.com#Shanghai\r\nsocks5://proxy.example.org:1080#Guangzhou"
	first := ""
	for _, raw := range []string{uris, base64.StdEncoding.EncodeToString([]byte(uris)) + "\n", base64.RawStdEncoding.EncodeToString([]byte(uris))} {
		nodes, err := parseNodes(t.Context(), "feed", []byte(raw))
		if err != nil || len(nodes) != 2 {
			t.Fatalf("native import: %v (%d nodes)", err, len(nodes))
		}
		n := nodes[0]
		if n.Name != "Shanghai" || n.Proxy["password"] != "example-password" || n.Proxy["sni"] != "example.com" || n.Proxy["routing-mark"] != 7101 || nodes[1].Proxy["type"] != "socks5" {
			t.Fatal("incorrect converted fields")
		}
		if first != "" && first != n.ID {
			t.Fatal("a format change must preserve the same node's priority")
		}
		first = n.ID
	}
}
func TestSubscriptionProviders(t *testing.T) {
	const profile = `proxy-providers:
  home:
    type: inline
    payload:
      - {type: http, name: A, server: example.net, port: 80}
  work:
    type: inline
    payload:
      - {type: socks5, name: A, server: example.org, port: 1080}
rules: ["MATCH,DIRECT"]`
	nodes, err := parseNodes(t.Context(), "feed", []byte(profile))
	if err != nil || len(nodes) != 2 || nodes[0].ID == nodes[1].ID {
		t.Fatalf("provider isolation: %v", err)
	}
	for _, bad := range []string{
		"<html><body>login</body></html>",
		"proxy-providers: {a: {type: file, path: /private}}",
		"proxy-providers: {a: {type: http, url: 'https://127.0.0.1/private'}}",
		"this is not a subscription",
	} {
		if _, err = parseNodes(t.Context(), "feed", []byte(bad)); err == nil || strings.Contains(err.Error(), "private") {
			t.Error("expected a safe import error")
		}
	}
}

func TestSubscriptionFileUpload(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "test-file-admin")
	t.Setenv("WG_HOST", "")
	t.Setenv("WG_PORT", "51820")
	g, err := openGateway(filepath.Join(t.TempDir(), "upload.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer g.db.Close()
	const content = "proxies:\n  - {name: home, type: http, server: example.org, port: 80}\n"
	original, _, _, err := readFeed(Feed{ID: "local", Name: "home.yaml"}, []byte(content))
	if err != nil {
		t.Fatal(err)
	}
	c := g.cfg.clone()
	c.Feeds = []Feed{original, {ID: "remote", URL: "https://example.org/sub", Hours: 6, Attempt: now()}}
	c.Order = []string{original.Nodes[0].ID}
	if err = g.save(c); err != nil {
		t.Fatal(err)
	}
	s := server{g: g, sessions: map[string]time.Time{"test": time.Now().Add(time.Minute)}}
	upload := func(id, raw string, authed bool) int {
		t.Helper()
		body := new(bytes.Buffer)
		form := multipart.NewWriter(body)
		if err := form.WriteField("ID", id); err != nil {
			t.Fatal(err)
		}
		if err := form.WriteField("Name", "新版"); err != nil {
			t.Fatal(err)
		}
		file, err := form.CreateFormFile("File", "home.yml")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(file, raw); err != nil {
			t.Fatal(err)
		}
		if err = form.Close(); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/api/upload", body)
		r.Header.Set("Content-Type", form.FormDataContentType())
		r.Header.Set("X-CN-Link", "1")
		if authed {
			r.AddCookie(&http.Cookie{Name: "cnlink", Value: "test"})
		}
		w := httptest.NewRecorder()
		s.api(w, r)
		return w.Code
	}
	if upload("local", content, false) != 401 || upload("remote", content, true) != 400 {
		t.Fatal("unexpected upload permission")
	}
	if upload("local", content, true) != 200 {
		t.Fatal("file update failed")
	}
	if upload("local", "proxies: []", true) != 400 || upload("local", strings.Repeat("a", feedLimit+1), true) != 400 {
		t.Fatal("invalid upload accepted")
	}
	f := g.cfg.Feeds[0]
	if !f.local() || f.nextUpdate() != 0 || f.Name != "新版" || !sameNodes(f.Nodes, original.Nodes) || len(g.cfg.Order) != 1 || g.cfg.Order[0] != f.Nodes[0].ID {
		t.Fatal("file update lost previous nodes, priority or source type")
	}
	if g.cfg.Feeds[1].local() || g.cfg.Feeds[1].nextUpdate() == 0 {
		t.Fatal("online feed was changed")
	}
}

func TestBulkCandidates(t *testing.T) {
	c := Config{Order: []string{"a", "c"}, Feeds: []Feed{{Nodes: []Node{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}}}}
	added, err := candidateOrder(c, "add-candidates", []string{"d", "a", "b"})
	if err != nil || !slices.Equal(added, []string{"a", "c", "d", "b"}) {
		t.Fatalf("append in display order: %v %v", added, err)
	}
	c.Order = added
	left, err := candidateOrder(c, "remove-candidates", []string{"b", "c"})
	if err != nil || !slices.Equal(left, []string{"a", "d"}) || !slices.Equal(c.Order, []string{"a", "c", "d", "b"}) {
		t.Fatalf("selection scope: %v %v", left, err)
	}
	if _, err = candidateOrder(c, "add-candidates", []string{"d", "missing"}); err == nil {
		t.Fatal("stale selection accepted")
	}
	if _, err = candidateOrder(c, "order", left); err == nil {
		t.Fatal("reorder removed unselected nodes")
	}
	c.Settings.AllowDirect = true
	g := gateway{cfg: c, active: reject, health: map[string]Health{}}
	for _, id := range c.Order {
		g.health[id] = Health{State: "down"}
	}
	if g.batchTarget(false) != reject || g.batchTarget(true) != direct {
		t.Fatal("direct requires a complete automatic round")
	}
	g.health["d"] = Health{State: "up"}
	if g.batchTarget(false) != "d" {
		t.Fatal("healthy candidate should be usable before remaining checks finish")
	}
}

func TestSubscriptionSkipDedupAndMergeProviders(t *testing.T) {
	const mixed = `proxies:
  - {type: http, name: "剩余流量 100G", server: 127.0.0.1, port: 80}
  - {type: http, name: "IPv6节点", server: "2001:db8::1", port: 443}
  - {type: ss, name: "上海", server: 1.1.1.1, port: 8388, cipher: aes-128-gcm, password: p1}
  - {type: ss, name: "上海", server: 8.8.8.8, port: 8388, cipher: aes-128-gcm, password: p2}
proxy-providers:
  backup:
    type: inline
    payload:
      - {type: http, name: "说明", server: 0.0.0.0, port: 80}
      - {type: socks5, name: "广州", server: example.org, port: 1080}
`
	nodes, skipped, renamed, err := parseNodesDetailed(t.Context(), "mix", []byte(mixed))
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 3 || skipped != 3 || renamed != 1 {
		t.Fatalf("got len=%d skipped=%d renamed=%d", len(nodes), skipped, renamed)
	}
	names := []string{nodes[0].Name, nodes[1].Name, nodes[2].Name}
	if !slices.Equal(names, []string{"上海", "上海 #2", "backup · 广州"}) {
		t.Fatalf("unexpected merged names: %v", names)
	}
}

func TestStaleWindowScaling(t *testing.T) {
	small := Config{
		Order:    []string{"1", "2", "3"},
		Settings: Settings{Interval: 30, Probes: []string{"https://a.example", "https://b.example"}},
	}
	if got := staleWindow(small); got != 55*time.Second {
		t.Fatalf("small window = %v, want 55s", got)
	}
	largeOrder := make([]string, 48)
	large := Config{
		Order:    largeOrder,
		Settings: Settings{Interval: 30, Probes: []string{"https://a.example", "https://b.example"}},
	}
	if got := staleWindow(large); got != 97*time.Second {
		t.Fatalf("large window = %v, want 97s", got)
	}
}

func TestPerIPLoginRateLimitAndJSONError(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "test-secret-123")
	t.Setenv("WG_HOST", "")
	t.Setenv("WG_PORT", "51820")
	g, err := openGateway(filepath.Join(t.TempDir(), "rate.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer g.db.Close()
	h := handler(g)
	post := func(ip, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/login", strings.NewReader(body))
		req.RemoteAddr = ip + ":12345"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CN-Link", "1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	for range 10 {
		if w := post("203.0.113.10", `{"Password":"wrong-password"}`); w.Code != 400 {
			t.Fatalf("expected 400, got %d", w.Code)
		}
	}
	blocked := post("203.0.113.10", `{"Password":"test-secret-123"}`)
	if blocked.Code != 400 || !strings.Contains(blocked.Body.String(), "尝试过多") {
		t.Fatalf("attacker IP not rate-limited: %d %s", blocked.Code, blocked.Body.String())
	}
	ok := post("198.51.100.5", `{"Password":"test-secret-123"}`)
	if ok.Code != 200 {
		t.Fatalf("other IP should not be locked out: %d %s", ok.Code, ok.Body.String())
	}
	badJSON := post("198.51.100.5", `{"Hours": 1.5}`)
	var payload map[string]string
	if badJSON.Code != 400 || json.Unmarshal(badJSON.Body.Bytes(), &payload) != nil || payload["Error"] == "" {
		t.Fatalf("expected JSON error body on 400: %d %s", badJSON.Code, badJSON.Body.String())
	}
}

func TestFirewallICMPModesAndPasswordLength(t *testing.T) {
	modeB := firewall(false)
	if !strings.Contains(modeB, `iifname "wg0" meta l4proto icmp icmp type echo-request accept`) {
		t.Fatal("default mode B must allow pinging gateway")
	}
	if strings.Contains(modeB, `iifname "wg0" oifname "cn-tun" iifname @open_if meta l4proto icmp`) {
		t.Fatal("default mode B must not forward ICMP to cn-tun")
	}
	modeC := firewall(true)
	if !strings.Contains(modeC, `iifname "wg0" oifname "cn-tun" iifname @open_if meta l4proto icmp icmp type { echo-request, destination-unreachable, time-exceeded } accept`) {
		t.Fatal("mode C must allow IPv4 ICMP forwarding to cn-tun")
	}
	t.Setenv("ADMIN_PASSWORD", strings.Repeat("a", 73))
	if _, err := openGateway(filepath.Join(t.TempDir(), "long.db")); err == nil || !strings.Contains(err.Error(), "10–72") {
		t.Fatalf("expected clean length error for >72 byte password, got %v", err)
	}
}
