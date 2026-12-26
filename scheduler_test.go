package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Substitute both the controller and nft. No request or command reaches the host.
type schedulerCore struct {
	selected string
	calls    []string
	failed   map[string]bool
	flushes  int
	deleted  []string
}

func (m *schedulerCore) RoundTrip(req *http.Request) (*http.Response, error) {
	body := "{}"
	status := 200
	switch {
	case strings.HasSuffix(req.URL.Path, "/delay"):
		id := strings.Split(req.URL.Path, "/")[2]
		m.calls = append(m.calls, id)
		if m.failed[id] {
			status = 504
		} else {
			body = `{"delay":5}`
		}
	case req.Method == "PUT":
		var v struct{ Name string }
		if err := json.NewDecoder(req.Body).Decode(&v); err != nil {
			return nil, err
		}
		m.selected = v.Name
	case req.Method == "GET" && req.URL.Path == "/connections":
		body = `{"connections":[{"id":"biz","metadata":{"type":"Tun","network":"udp","destinationPort":"443"}},{"id":"dns","metadata":{"type":"Tun","network":"udp","destinationPort":"53"}},{"id":"tcp","metadata":{"type":"Tun","network":"tcp","destinationPort":"443"}},{"id":"check","metadata":{"type":"Socks5","network":"udp","destinationPort":"443"}}]}`
	case req.Method == "GET":
		body = fmt.Sprintf(`{"now":%q}`, m.selected)
	case req.Method == "DELETE":
		m.flushes++
		m.deleted = append(m.deleted, req.URL.Path)
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}
func schedulerGateway(t *testing.T) (*gateway, *schedulerCore) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("ADMIN_PASSWORD", "test-only-password")
	t.Setenv("WG_HOST", "")
	t.Setenv("WG_PORT", "51820")
	g, err := openGateway(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "nft"), []byte("#!/bin/sh\n/bin/cat >> \""+filepath.Join(dir, "nft.log")+"\"\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	m := &schedulerCore{selected: "a", failed: map[string]bool{}}
	old := coreHTTP
	coreHTTP = &http.Client{Transport: m}
	t.Cleanup(func() { coreHTTP = old; g.db.Close() })
	g.cfg.Settings.Probes = []string{"https://probe.example/"}
	g.cfg.Feeds = []Feed{{ID: "f", Name: "test", Nodes: []Node{
		{ID: "a", Name: "A", Proxy: map[string]any{"udp": true}},
		{ID: "b", Name: "B", Proxy: map[string]any{"udp": true}},
		{ID: "c", Name: "C", Proxy: map[string]any{"udp": true}},
		{ID: "d", Name: "D", Proxy: map[string]any{"udp": true}},
	}}}
	g.cfg.Order = []string{"a", "b", "c", "d"}
	g.active = "a"
	g.running = true
	g.cfg.Last = "a"
	return g, m
}

func nftLog(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0], "nft.log"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

type inspectLog struct {
	calls []string
	next  map[string][]Observation
}

func stubExitChecks(t *testing.T, log *inspectLog) {
	t.Helper()
	oldInspect, oldRegion := inspectExit, regionCode
	regionCode = func(_ *gateway, ip string) string {
		switch ip {
		case "203.0.113.10", "203.0.113.20", "203.0.113.30":
			return "CN"
		case "198.51.100.10", "198.51.100.20":
			return "US"
		default:
			return ""
		}
	}
	inspectExit = func(g *gateway, id string, k int, rev uint64) error {
		log.calls = append(log.calls, id+"/"+kinds[k])
		g.mu.Lock()
		r := g.cfg.Results[id]
		key := id + "/" + kinds[k]
		if q := log.next[key]; len(q) > 0 {
			next := q[0]
			log.next[key] = q[1:]
			if next.IP == "" && next.Error != "" {
				o := r[k]
				o.Attempt, o.Error = next.Attempt, next.Error
				r[k] = o
			} else {
				r[k] = next
			}
		} else {
			o := r[k]
			o.Attempt = now()
			o.Error = "timeout"
			r[k] = o
		}
		c := g.cfg.clone()
		c.Results[id] = r
		if err := g.save(c); err != nil {
			g.mu.Unlock()
			return err
		}
		g.enforce()
		g.mu.Unlock()
		return nil
	}
	t.Cleanup(func() { inspectExit, regionCode = oldInspect, oldRegion })
}

func cn(ip string) Observation {
	at := now()
	return Observation{IP: ip, Success: at, Attempt: at}
}

func expired(ip string, lifetime int64) Observation {
	at := now() - lifetime
	return Observation{IP: ip, Success: at, Attempt: at}
}

func mainlandReady(t *testing.T) (*gateway, *schedulerCore, *inspectLog) {
	t.Helper()
	g, m := schedulerGateway(t)
	log := &inspectLog{next: map[string][]Observation{}}
	stubExitChecks(t, log)
	g.cfg.Settings.Mainland = true
	g.cfg.Settings.Monitor = false
	g.cfg.Settings.Failover = false
	g.cfg.Settings.Restore = false
	g.cfg.Settings.Bulk = false
	g.cfg.Settings.OnUse = true
	g.cfg.Settings.OnUseUDP = true
	g.cfg.Settings.OnUseQUIC = false
	g.cfg.Settings.UDPMode = "prefer"
	g.cfg.Settings.UDPRetry = 1
	g.cfg.Settings.UDPRetryEvery = 30
	g.cfg.Settings.Plans[tcpCheck].Lifetime = 60
	g.cfg.Settings.Plans[udpCheck].Lifetime = 60
	g.cfg.Settings.Plans[quicCheck].Lifetime = 60
	g.cfg.Order = []string{"a", "b"}
	g.cfg.Last = "a"
	g.active = "a"
	g.cfg.Results = map[string]Results{
		"a": {cn("203.0.113.10"), expired("203.0.113.10", 60), {}},
		"b": {cn("203.0.113.20"), cn("203.0.113.20"), {}},
	}
	return g, m, log
}

func freezeClock(t *testing.T) *time.Time {
	t.Helper()
	at := time.Unix(1730000000, 0)
	oldClock := clock
	clock = func() time.Time { return at }
	t.Cleanup(func() { clock = oldClock })
	return &at
}

func TestSettingsMissingAndSavedZeros(t *testing.T) {
	d := defaults()
	if d.Mainland || !d.OnUse || !d.OnUseUDP || d.OnUseQUIC || d.UDPRetry != 1 || d.UDPRetryEvery != 30 {
		t.Fatalf("defaults: %+v", d)
	}
	for _, p := range d.Plans {
		if p.Enabled || p.Lifetime != 0 {
			t.Fatalf("plan defaults: %+v", p)
		}
	}
	dir := t.TempDir()
	t.Setenv("ADMIN_PASSWORD", "test-only-password")
	path := filepath.Join(dir, "state.db")
	g, err := openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	c := g.cfg.clone()
	c.Settings.OnUse = false
	c.Settings.OnUseUDP = false
	c.Settings.OnUseQUIC = false
	c.Settings.UDPRetry = 0
	c.Settings.UDPRetryEvery = 0
	if err = g.save(c); err != nil {
		t.Fatal(err)
	}
	g.db.Close()
	g, err = openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	if g.cfg.Settings.OnUse || g.cfg.Settings.OnUseUDP || g.cfg.Settings.OnUseQUIC || g.cfg.Settings.UDPRetry != 0 || g.cfg.Settings.UDPRetryEvery != 0 {
		t.Fatalf("saved zeros lost: %+v", g.cfg.Settings)
	}
	g.db.Close()

	raw := []byte(`{"Settings":{"OnUse":false,"Mainland":false}}`)
	g, err = openGateway(filepath.Join(dir, "missing.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = g.db.Exec("INSERT OR REPLACE INTO config(id,data) VALUES (1,?)", raw); err != nil {
		t.Fatal(err)
	}
	g.db.Close()
	g, err = openGateway(filepath.Join(dir, "missing.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer g.db.Close()
	s := g.cfg.Settings
	if s.OnUse || !s.OnUseUDP || s.OnUseQUIC || s.UDPRetry != 1 || s.UDPRetryEvery != 30 {
		t.Fatalf("missing keys: %+v", s)
	}
	if err := validateAutomation(Settings{Interval: 30, RestoreEvery: 300, BulkEvery: 21600, GeoEvery: 2592000, UDPMode: "block", Plans: d.Plans, UDPRetry: 0, UDPRetryEvery: 0}); err != nil {
		t.Fatal(err)
	}
	if err := validateAutomation(Settings{Interval: 30, RestoreEvery: 300, BulkEvery: 21600, GeoEvery: 2592000, UDPMode: "prefer", Mainland: true, OnUseUDP: true, Plans: d.Plans, UDPRetry: 2, UDPRetryEvery: 0}); err == nil {
		t.Fatal("retry interval required")
	}
}

func TestHealthUnknownKeepsHistory(t *testing.T) {
	g, m := schedulerGateway(t)
	g.recordDelay("a", Health{}.sample(35, true))
	if h := g.health["a"]; !h.Known || h.Delay != 35 || h.LastDelay != 35 {
		t.Fatal(h)
	}
	m.failed["a"] = false
	old := coreHTTP
	coreHTTP = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/delay") {
			return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		}
		return old.Transport.RoundTrip(req)
	})}
	t.Cleanup(func() { coreHTTP = old })
	if err := g.measure([]string{"a"}, g.revision); err == nil {
		t.Fatal("unknown measure should report")
	}
	h := g.health["a"]
	if h.Known || h.Delay != 0 || h.LastDelay != 35 || h.Error == "" || h.Checked == 0 || h.LastChecked == 0 {
		t.Fatalf("unknown overwrite: %+v", h)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestUnknownDoesNotAuthorizeOrRecover(t *testing.T) {
	down := Health{}.sample(0, true).sample(0, true)
	unknown := down.sample(0, false)
	if unknown.Success != 0 || unknown.Fail != 0 || unknown.State != "unknown" || unknown.LastDelay != 0 {
		t.Fatal(unknown)
	}
	c := Config{Settings: defaults(), Order: []string{"a", "b"}}
	c.Settings.AllowDirect = true
	if outageConfirmed(c, map[string]Health{"a": down, "b": unknown}) {
		t.Fatal("unknown authorized direct")
	}
	g, _ := schedulerGateway(t)
	g.cfg.Settings.Restore = true
	g.active = "b"
	g.recovered = map[string]int{"a": 1}
	g.health["a"] = Health{LastDelay: 35, LastChecked: 1, Delay: 0, Known: false, Checked: 2, State: "unknown"}
	g.checkRecovery([]string{"a"}, "b", g.revision, g.cfg.Settings, map[string]Health{"a": g.health["a"]}, false)
	if g.active != "b" || g.recovered["a"] != 0 {
		t.Fatal(g.recovered, g.active)
	}
}

func TestRestoreLastAfterReload(t *testing.T) {
	for _, strict := range []bool{false, true} {
		g, m, _ := mainlandReady(t)
		g.cfg.Settings.Mainland = strict
		g.cfg.Last = "b"
		g.cfg.Settings.Monitor = true
		g.cfg.Settings.Interval = 1
		g.active = reject
		g.lastProbe = time.Time{}
		g.resetStreaks()
		m.failed["b"] = true
		g.round(false)
		if g.active != reject {
			t.Fatal("first failure should keep reject", g.active, m.calls)
		}
		g.round(false)
		if g.active != reject || !slices.Equal(m.calls, []string{"b"}) {
			t.Fatal("idle cycle lost last choice", g.active, m.calls)
		}
		g.lastProbe = clock().Add(-2 * time.Second)
		m.failed["b"] = false
		g.round(false)
		if g.active != "b" || !slices.Equal(m.calls, []string{"b", "b"}) {
			t.Fatal("recovered last selection lost", g.active, m.calls)
		}
	}
}

func TestFailoverAndRestoreRules(t *testing.T) {
	g, m := schedulerGateway(t)
	g.cfg.Order = []string{"a", "b", "c"}
	g.cfg.Settings.Monitor = true
	g.cfg.Settings.Failover = true
	g.cfg.Settings.Restore = false
	g.cfg.Settings.Bulk = false
	m.failed["a"] = true
	g.round(false)
	if g.active != "a" {
		t.Fatal(g.active)
	}
	g.lastProbe = clock().Add(-time.Duration(g.cfg.Settings.Interval+1) * time.Second)
	g.round(false)
	if g.active != "b" {
		t.Fatal(g.active, m.calls)
	}
	m.failed["a"] = false
	g.cfg.Settings.Bulk = true
	g.lastBulk = time.Time{}
	g.round(true)
	waitForScheduledChecks(t, g)
	if g.active != "b" {
		t.Fatal("bulk restored", g.active)
	}

	g, m = schedulerGateway(t)
	g.cfg.Order = []string{"a", "b", "c"}
	g.active = "b"
	g.cfg.Last = "b"
	g.cfg.Settings.Monitor = true
	g.cfg.Settings.Restore = true
	g.cfg.Settings.Failover = false
	g.cfg.Settings.Bulk = false
	m.failed["a"], m.failed["b"] = true, true
	g.lastRestore = clock()
	g.round(false)
	if g.active != "b" {
		t.Fatal("failover off moved away", g.active)
	}
	m.failed["a"] = false
	g.lastRestore = time.Time{}
	g.checkRecovery([]string{"a"}, "b", g.revision, g.cfg.Settings, nil, false)
	if g.active != "b" {
		t.Fatal("first recovery switched", g.active)
	}
	g.checkRecovery([]string{"a"}, "b", g.revision, g.cfg.Settings, nil, false)
	if g.active != "a" {
		t.Fatal(g.active)
	}
}

func TestLastDoesNotBypassPolicy(t *testing.T) {
	g, _ := schedulerGateway(t)
	g.cfg.Last = "b"
	g.active = "b"
	g.cfg.Order = []string{"a", "c"}
	g.enforce()
	if g.active != reject {
		t.Fatal(g.active)
	}
	g.round(true)
	if g.active == "b" {
		t.Fatal("removed last reused")
	}
}

func TestUDPExpiryConfirmAndRetry(t *testing.T) {
	at := freezeClock(t)
	g, _, log := mainlandReady(t)
	g.cfg.Results["a"] = Results{cn("203.0.113.10"), cn("203.0.113.10"), {}}
	g.cfg.Settings.Plans[udpCheck].Enabled = true
	timeout := g.cfg.Results["a"][udpCheck]
	timeout.Attempt = now()
	timeout.Error = "timeout"
	log.next["a/udp"] = []Observation{timeout}
	_ = inspectExit(g, "a", udpCheck, g.revision)
	if g.active != "a" || g.cfg.Results["a"][udpCheck].Success != timeout.Success || len(log.calls) != 1 {
		t.Fatal(g.active, g.cfg.Results["a"][udpCheck], log.calls)
	}
	g.cfg.Results["a"] = Results{cn("203.0.113.10"), {IP: "192.0.2.10", Success: now(), Attempt: now()}, {}}
	if g.country("a", udpCheck) == "CN" || g.udpOK("a") && g.cfg.Settings.UDPMode != "allow" {
		t.Fatal("unknown new IP reused old CN", g.country("a", udpCheck), g.udpOK("a"))
	}

	g, _, log = mainlandReady(t)
	log.next["a/udp"] = []Observation{cn("203.0.113.10")}
	g.round(true)
	if g.active != "a" || g.udpBlocked || len(log.calls) != 1 || log.calls[0] != "a/udp" {
		t.Fatal(g.active, g.udpBlocked, log.calls, nftLog(t))
	}
	if !strings.Contains(nftLog(t), "udp_if") {
		t.Fatal(nftLog(t))
	}

	for _, retry := range []int{0, 1} {
		g, _, log = mainlandReady(t)
		g.cfg.Settings.UDPRetry = retry
		g.round(true)
		if len(log.calls) != 1 || g.active != "b" {
			t.Fatal(retry, log.calls, g.active)
		}
	}

	g, _, log = mainlandReady(t)
	g.cfg.Settings.UDPRetry = 2
	g.cfg.Settings.UDPRetryEvery = 30
	log.next["a/udp"] = []Observation{{Attempt: now(), Error: "timeout"}, cn("203.0.113.10")}
	g.round(true)
	if g.active != "a" || len(log.calls) != 1 || !g.udpBlocked {
		t.Fatal("waited state", g.active, log.calls, g.udpBlocked)
	}
	g.cfg.Results["b"] = Results{cn("203.0.113.20"), cn("203.0.113.20"), {}}
	g.round(true)
	if g.active != "a" || len(log.calls) != 1 {
		t.Fatal("switched during wait", g.active, log.calls)
	}
	*at = at.Add(30 * time.Second)
	g.round(true)
	if g.active != "a" || g.udpBlocked || len(log.calls) != 2 {
		t.Fatal(g.active, g.udpBlocked, log.calls)
	}

	g, _, log = mainlandReady(t)
	g.cfg.Settings.UDPRetry = 2
	g.cfg.Results["b"] = Results{}
	g.round(true)
	*at = at.Add(30 * time.Second)
	g.round(true)
	if len(log.calls) != 2 || g.active != "a" || !g.udpBlocked {
		t.Fatal(log.calls, g.active, g.udpBlocked)
	}
	g.round(true)
	g.round(true)
	if len(log.calls) != 2 {
		t.Fatal("maintenance restarted", log.calls)
	}
	g.cfg.Results["b"] = Results{cn("203.0.113.20"), {}, {}}
	g.round(true)
	if g.active != "a" {
		t.Fatal("tcp-only backup selected", g.active)
	}
	g.cfg.Results["b"] = Results{cn("203.0.113.20"), cn("203.0.113.20"), {}}
	g.round(true)
	if g.active != "b" || len(log.calls) != 2 {
		t.Fatal(g.active, log.calls)
	}
}

func TestUDPPolicySwitchClearAndManual(t *testing.T) {
	freezeClock(t)
	g, _, log := mainlandReady(t)
	g.cfg.Settings.UDPRetry = 2
	g.round(true)
	if err := g.use("b"); err != nil {
		t.Fatal(err)
	}
	g.round(true)
	if g.active != "b" {
		t.Fatal("old retry overrode manual", g.active, log.calls)
	}
	g, _, log = mainlandReady(t)
	g.cfg.Settings.UDPRetry = 2
	g.round(true)
	before := len(log.calls)
	g.cfg.Settings.OnUseUDP = false
	g.bumpConfirm()
	g.round(true)
	if g.active != "b" || len(log.calls) != before {
		t.Fatal("closed retest still drove retries", g.active, log.calls)
	}

	g, _, log = mainlandReady(t)
	g.cfg.Results["a"] = Results{cn("203.0.113.10"), cn("198.51.100.10"), {}}
	g.round(true)
	if g.active != "b" {
		t.Fatal("overseas udp kept", g.active)
	}
	g, _, _ = mainlandReady(t)
	g.cfg.Settings.UDPMode = "allow"
	g.cfg.Results["a"] = Results{cn("203.0.113.10"), cn("203.0.113.10"), cn("198.51.100.20")}
	g.round(true)
	if g.active != "a" || !g.udpBlocked {
		t.Fatal(g.active, g.udpBlocked)
	}
	g, _, _ = mainlandReady(t)
	g.cfg.Results["a"] = Results{{IP: "198.51.100.10", Success: now(), Attempt: now()}, cn("203.0.113.10"), {}}
	g.round(true)
	if g.active == "a" || g.active == direct {
		t.Fatal(g.active)
	}

	for _, mode := range []string{"block", "prefer", "allow"} {
		g, _, log = mainlandReady(t)
		g.cfg.Settings.OnUseUDP = false
		g.cfg.Settings.UDPMode = mode
		g.cfg.Results["a"] = Results{cn("203.0.113.10"), {}, {}}
		g.round(true)
		if len(log.calls) != 0 {
			t.Fatal(mode, log.calls)
		}
		switch mode {
		case "block":
			if g.active != "a" || !g.udpBlocked {
				t.Fatal(g.active, g.udpBlocked)
			}
		case "prefer":
			if g.active != "b" {
				t.Fatal(g.active)
			}
		case "allow":
			if g.active != "a" || g.udpBlocked {
				t.Fatal(g.active, g.udpBlocked)
			}
		}
	}

	g, _, log = mainlandReady(t)
	g.cfg.Order = []string{"a", "c", "b"}
	g.cfg.Results["a"] = Results{expired("203.0.113.10", 60), cn("203.0.113.10"), {}}
	g.cfg.Results["c"] = Results{}
	log.next["a/tcp"] = []Observation{cn("203.0.113.10")}
	g.round(true)
	if g.active != "a" || slices.Contains(log.calls, "c/tcp") {
		t.Fatal(g.active, log.calls)
	}
	g, _, log = mainlandReady(t)
	g.cfg.Order = []string{"a", "c", "b"}
	g.cfg.Results["a"] = Results{expired("203.0.113.10", 60), cn("203.0.113.10"), {}}
	g.round(true)
	if g.active != "b" || slices.Contains(log.calls, "c/tcp") || !slices.Contains(log.calls, "a/tcp") {
		t.Fatal(g.active, log.calls)
	}
	g, _, log = mainlandReady(t)
	g.cfg.Settings.OnUse = false
	g.cfg.Order = []string{"a", "c", "b"}
	g.cfg.Results["a"] = Results{expired("203.0.113.10", 60), cn("203.0.113.10"), {}}
	g.round(true)
	if slices.Contains(log.calls, "a/tcp") || g.active != "b" {
		t.Fatal(g.active, log.calls)
	}
	g.cfg.Settings.Mainland = false
	g.cfg.Results["a"] = Results{expired("203.0.113.10", 60), {}, {}}
	g.active = "a"
	g.round(true)
	if g.active != "a" {
		t.Fatal("mainland off still enforced", g.active)
	}

	g, _, log = mainlandReady(t)
	g.cfg.Settings.OnUseQUIC = true
	g.cfg.Results["a"] = Results{cn("203.0.113.10"), cn("203.0.113.10"), {}}
	log.next["a/quic"] = []Observation{{Attempt: now(), Error: "timeout"}}
	g.round(true)
	if !slices.Equal(log.calls, []string{"a/quic"}) || g.active != "a" || g.udpBlocked {
		t.Fatal(log.calls, g.active, g.udpBlocked)
	}
	g, _, log = mainlandReady(t)
	g.cfg.Results["a"] = Results{cn("203.0.113.10"), {}, cn("203.0.113.10")}
	g.cfg.Settings.OnUseUDP = false
	g.round(true)
	if g.udpOK("a") || len(log.calls) != 0 {
		t.Fatal("quic cn replaced udp", g.udpOK("a"), log.calls)
	}

	g, _, log = mainlandReady(t)
	g.cfg.Results["b"] = Results{{}, cn("203.0.113.20"), {}}
	if err := g.use("b"); err == nil || g.active != "a" {
		t.Fatal(err, g.active, log.calls)
	}
	g, _, log = mainlandReady(t)
	g.cfg.Settings.UDPRetry = 2
	g.cfg.Results["b"] = Results{cn("203.0.113.20"), {}, {}}
	g.cfg.Results["c"] = Results{cn("203.0.113.30"), cn("203.0.113.30"), {}}
	g.cfg.Order = []string{"a", "b", "c"}
	if err := g.use("b"); err != nil {
		t.Fatal(err, log.calls)
	}
	if g.active != "b" {
		t.Fatal(g.active)
	}
	if err := g.use("c"); err != nil || g.active != "c" {
		t.Fatal(err, g.active)
	}
}

func TestHealthRestartUnknown(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ADMIN_PASSWORD", "test-only-password")
	path := filepath.Join(dir, "state.db")
	g, err := openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	g.recordDelay("a", Health{}.sample(35, true).sample(0, false))
	g.db.Close()
	g, err = openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	defer g.db.Close()
	h := g.health["a"]
	if h.Known || h.Delay != 0 || h.LastDelay != 35 || h.Error == "" {
		t.Fatalf("%+v", h)
	}
}

func TestManualMeasureSkipsStreaks(t *testing.T) {
	g, _ := schedulerGateway(t)
	g.health["a"] = Health{State: "up", Success: 1, Known: true, Delay: 5, LastDelay: 5, Checked: 1, LastChecked: 1}
	if err := g.measure([]string{"a"}, g.revision); err != nil {
		t.Fatal(err)
	}
	h := g.health["a"]
	if h.Success != 1 || !h.Known || h.Delay <= 0 {
		t.Fatal(h)
	}
}
func TestScheduledFailover(t *testing.T) {
	g, m := schedulerGateway(t)
	g.health["b"] = Health{State: "up", Delay: 4}
	m.failed["a"], m.failed["b"] = true, true
	g.round(false)
	if g.active != "a" || !slices.Equal(m.calls, []string{"a"}) {
		t.Fatal(g.active, m.calls)
	}
	g.lastProbe = time.Time{}
	g.round(false)
	if g.active != "c" || !slices.Equal(m.calls, []string{"a", "a", "b", "c"}) {
		t.Fatal(g.active, m.calls)
	}
	g.cfg.Settings.Restore = false
	g.round(true)
	if len(m.calls) != 4 || g.active != "c" {
		t.Fatal(m.calls)
	}
	if !strings.Contains(g.events[0].Message, "连续两轮失败") {
		t.Fatal(g.events)
	}
	m.failed["a"] = false
	g.cfg.Settings.Restore = true
	for _, want := range []string{"c", "a"} {
		g.checkRecovery(g.cfg.Order[:2], "c", g.revision, g.cfg.Settings, nil, false)
		if g.active != want {
			t.Fatal(g.active, m.calls)
		}
	}
	if !strings.Contains(g.events[0].Message, "连续两轮恢复") {
		t.Fatal(g.events)
	}
}
func TestManualUseAndRevocation(t *testing.T) {
	g, m := schedulerGateway(t)
	g.cfg.Settings.Monitor = false
	g.cfg.Settings.Restore = false
	for _, id := range []string{"b", "c"} {
		if err := g.change("select", Action{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if m.flushes != 0 || g.cfg.Last != "c" {
		t.Fatal("ordinary switches should retain authorized connections")
	}
	g.cfg.Order = g.cfg.Order[1:]
	g.enforce()
	if m.flushes != 1 || len(g.retained) != 0 {
		t.Fatal("revoked earlier route survived")
	}
	g.active = reject
	g.round(true)
	if g.active != "c" || len(m.calls) != 0 {
		t.Fatal(g.active, m.calls)
	}
	g.cfg.Settings.Mainland = true
	g.cfg.Settings.OnUse = false
	if g.use("b") == nil || g.active != "c" {
		t.Fatal("missing authorization accepted")
	}
}
func TestEmergencyEvidence(t *testing.T) {
	c := Config{Settings: defaults(), Order: []string{"a", "b"}}
	down := Health{}.sample(0, true).sample(0, true)
	h := map[string]Health{"a": down}
	c.Settings.AllowDirect = true
	if outageConfirmed(c, h) {
		t.Fatal("incomplete round")
	}
	h["b"] = down
	if !outageConfirmed(c, h) {
		t.Fatal("complete failures")
	}
	for _, x := range []Health{down.sample(0, false), down.sample(8, true), Health{}.sample(0, true)} {
		h["b"] = x
		if outageConfirmed(c, h) {
			t.Fatal(x)
		}
	}
	h["b"] = down
	c.Settings.Mainland = true
	if outageConfirmed(c, h) {
		t.Fatal("strict mode")
	}
	c.Settings.Mainland = false
	c.Settings.Monitor = false
	c.Settings.Bulk = true
	c.Settings.Interval = 86400
	if !stale(time.Now().Add(-time.Minute), c) {
		t.Fatal("bulk period extended emergency access")
	}
	c.Order = nil
	if outageConfirmed(c, h) {
		t.Fatal("empty order")
	}
}
func TestScheduleCadence(t *testing.T) {
	start := time.Unix(10, 0)
	last := start
	if takeDue(&last, 30, start.Add(29*time.Second)) || !takeDue(&last, 30, start.Add(31*time.Second)) || !takeDue(&last, 30, start.Add(60*time.Second)) {
		t.Fatal(last)
	}
}

func TestCloseBusinessUDP(t *testing.T) {
	_, m := schedulerGateway(t)
	if err := closeBusinessUDP(); err != nil || !slices.Equal(m.deleted, []string{"/connections/biz"}) {
		t.Fatal(err, m.deleted)
	}
}

func waitForScheduledChecks(t *testing.T, g *gateway) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		g.mu.Lock()
		done := !g.bulkRunning && !g.restoring
		g.mu.Unlock()
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("scheduled check did not finish")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestExpiryBlocksBeforeRemoteQuery(t *testing.T) {
	freezeClock(t)
	for _, k := range []int{tcpCheck, udpCheck} {
		g, m, log := mainlandReady(t)
		if k == tcpCheck {
			g.cfg.Results["a"] = Results{expired("203.0.113.10", 60), cn("203.0.113.10"), {}}
		}
		log.next["a/"+kinds[k]] = []Observation{cn("203.0.113.10")}
		old := inspectExit
		inspectExit = func(g *gateway, id string, k int, rev uint64) error {
			if k == tcpCheck && (g.active != reject || m.selected != reject) {
				t.Fatalf("TCP still open while confirming: %s / %s", g.active, m.selected)
			}
			if k == udpCheck && (!g.udpBlocked || g.active != "a" || !slices.Contains(m.deleted, "/connections/biz")) {
				t.Fatalf("UDP not revoked before check: %s / %v / %v", g.active, g.udpBlocked, m.deleted)
			}
			return old(g, id, k, rev)
		}
		g.round(false)
		if g.active != "a" || g.udpBlocked || len(log.calls) != 1 {
			t.Fatal("renewal did not restore current node", g.active, g.udpBlocked, log.calls)
		}
		rules := nftLog(t)
		g.round(false)
		if nftLog(t) != rules {
			t.Fatal("unchanged evidence rewrote firewall")
		}
	}
}

func TestUDPPreferDuringMonitor(t *testing.T) {
	freezeClock(t)
	g, m, log := mainlandReady(t)
	g.cfg.Settings.Monitor = true
	g.round(false)
	if g.active != "b" || !slices.Equal(m.calls, []string{"a", "b"}) || len(log.calls) != 1 {
		t.Fatal(g.active, m.calls, log.calls)
	}
}

func TestUDPAttemptBudgetTracksLiveSettings(t *testing.T) {
	at := freezeClock(t)
	for _, adjust := range []string{"count", "interval", "clear", "unknown"} {
		g, _, log := mainlandReady(t)
		g.cfg.Settings.UDPRetry = 3
		log.next["a/udp"] = []Observation{cn("192.0.2.1"), cn("192.0.2.2"), cn("192.0.2.3")}
		g.round(false)
		g.round(false)
		if len(log.calls) != 1 || g.active != "a" {
			t.Fatal("unknown IP reset retry window", adjust, log.calls, g.active)
		}
		*at = at.Add(3 * time.Second)
		s := g.cfg.Settings
		switch adjust {
		case "count":
			s.UDPRetry = 1
		case "interval":
			s.UDPRetryEvery = 2
		case "clear":
			if err := g.clearResults([]string{"a"}, []string{"udp"}); err != nil {
				t.Fatal(err)
			}
		case "unknown":
			g.cfg.Results["b"] = Results{}
			s.UDPRetryEvery = 1
		}
		if err := g.change("policy", Action{Settings: s}); err != nil {
			t.Fatal(err)
		}
		g.round(false)
		if adjust == "count" {
			if g.active != "b" || len(log.calls) != 1 {
				t.Fatal("old limit used", log.calls, g.active)
			}
		} else if len(log.calls) != 2 || g.active != "a" {
			t.Fatal(adjust, log.calls, g.active)
		}
		if adjust == "unknown" {
			for range 5 {
				*at = at.Add(2 * time.Second)
				g.round(false)
			}
			if len(log.calls) != 3 || !g.udpBlocked {
				t.Fatal("unconfirmed result restarted attempts", log.calls, g.udpBlocked)
			}
		}
	}
}

func TestStrictNoImplicitBatchOrBusyRetries(t *testing.T) {
	freezeClock(t)
	g, _, log := mainlandReady(t)
	g.active = reject
	g.cfg.Last = ""
	g.cfg.Results = map[string]Results{}
	for range 4 {
		g.round(false)
	}
	if !slices.Equal(log.calls, []string{"a/tcp"}) || g.active != reject {
		t.Fatal(g.active, log.calls)
	}
	for _, enabled := range []bool{false, true} {
		s := g.cfg.Settings
		s.OnUse = enabled
		if err := g.change("policy", Action{Settings: s}); err != nil {
			t.Fatal(err)
		}
		g.round(false)
	}
	if !slices.Equal(log.calls, []string{"a/tcp", "a/tcp"}) {
		t.Fatal(log.calls)
	}
}
