package main

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	mmdb "github.com/oschwald/maxminddb-golang/v2"
)

func TestExitHistoryAndExpiry(t *testing.T) {
	plan := Plan{Lifetime: 60}
	o := Observation{}.attempted("1.1.1.1", nil, 100)
	failed := o.attempted("", errNoIP, 150)
	if failed.Attempt != 150 || failed.Success != 100 || failed.IP != o.IP || failed.Error == "" || !failed.valid(plan, 159) || failed.valid(plan, 160) || !failed.valid(Plan{}, 999999) {
		t.Fatalf("failure changed history: %+v", failed)
	}
	current := failed.attempted("8.8.8.8", nil, 180)
	if current.IP != "8.8.8.8" || current.Error != "" || current.Success != 180 {
		t.Fatalf("new IP not adopted: %+v", current)
	}
	g := gateway{cfg: Config{Results: map[string]Results{"a": {current, failed}}}}
	d := g.details("a")
	if d[0].IP != current.IP || d[0].Code != "" || !strings.Contains(d[0].Error, "DB-IP") || d[1].Error != failed.Error || d[2].Status != "untested" {
		t.Fatalf("mixed evidence: %+v", d)
	}
}

func TestExitDetectionOnChanges(t *testing.T) {
	original := Node{ID: "a", Name: "A", Proxy: object{"port": 443}}
	before := map[string]Node{"a": original}
	newNode := Node{ID: "b", Name: "B"}
	g := gateway{cfg: Config{Settings: defaults()}}
	g.queueChanged(before, []Node{newNode})
	if len(g.queue) != 0 {
		t.Fatal("default settings started detection")
	}
	g.cfg.Settings.OnAdd = [4]bool{false, true}
	g.cfg.Settings.OnChange = [4]bool{true, false, true}
	alias := Node{ID: "a", Name: "A", Alias: "B", Proxy: object{"port": float64(443)}}
	g.queueChanged(before, []Node{alias, newNode})
	if len(g.queue) != 1 || g.queue["b"] != ([4]uint8{0, srcAdd}) {
		t.Fatalf("unexpected add queue: %v", g.queue)
	}
	alias.Proxy["port"] = 8443
	g.queueChanged(before, []Node{alias})
	if g.queue["a"] != ([4]uint8{srcChange, 0, srcChange}) {
		t.Fatalf("unexpected change queue: %v", g.queue)
	}
}

func TestBusinessDNSInputs(t *testing.T) {
	for _, raw := range append(defaultDNS(), "1.1.1.1", "223.5.5.5:5353", "udp://dns.example.com:53", "tls://dns.example.com:853", "https://1.1.1.1:443/dns-query") {
		if _, err := dnsEndpoint(raw); err != nil {
			t.Errorf("valid %q: %v", raw, err)
		}
	}
	for _, raw := range []string{"", " ", "udp://", "system", "::1", "127.0.0.1", "10.1.2.3", "1.1.1.1:0", "1.1.1.1:65536", "1.1.1.1:", "999.1.1.1", "bad..name", "dns://dns.example.org", "tls://dns.example.org/path", "https://name@dns.example.org", "https://dns.example.org/dns-query?foo=bar", "1.1.1.1#DIRECT", "https://dns.example.org/dns-query#x&direct", "223.5.5.5|system"} {
		if err := validateDNS([]string{"1.1.1.1", raw}); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	if validateDNS(nil) == nil {
		t.Fatal("accepted empty DNS list")
	}
}

type exitResponse struct {
	body   string
	status int
}

func (r exitResponse) RoundTrip(*http.Request) (*http.Response, error) {
	if r.status == 0 {
		return nil, errors.New("connection failed")
	}
	return &http.Response{StatusCode: r.status, Body: io.NopCloser(strings.NewReader(r.body))}, nil
}
func TestExitQueryResponses(t *testing.T) {
	for _, tc := range []struct {
		response exitResponse
		ip       string
		err      error
	}{
		{exitResponse{"1.1.1.1\n", 200}, "1.1.1.1", nil},
		{exitResponse{"127.0.0.1", 200}, "", errService},
		{exitResponse{"error", 503}, "", errService},
		{exitResponse{}, "", errNoIP},
	} {
		req, _ := http.NewRequest("GET", "https://example.org", nil)
		if ip, err := readIP(tc.response, req); ip != tc.ip || err != tc.err {
			t.Errorf("%v: %q %v", tc, ip, err)
		}
	}
}

func TestFeedScheduleWithoutRefresh(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "temporary-admin")
	t.Setenv("WG_HOST", "")
	t.Setenv("WG_PORT", "51820")
	g, err := openGateway(filepath.Join(t.TempDir(), "schedule.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer g.db.Close()
	g.cfg.Feeds = []Feed{{ID: "a", URL: "https://feed.invalid/", Hours: 6, Updated: 42, Attempt: 43, Error: "上次下载失败"}}
	if err := g.refresh(Feed{ID: "a", EditSchedule: true, Hours: 0}, nil); err != nil {
		t.Fatal(err)
	}
	f := g.cfg.Feeds[0]
	if f.nextUpdate() != 0 || f.Updated != 42 || f.Attempt != 43 || f.Error != "上次下载失败" {
		t.Fatalf("unexpected refresh: %+v", f)
	}
}

const (
	ipCN  = "203.0.113.10"
	ipCNB = "198.51.100.10"
	ipUS  = "203.0.113.80"
	ipUSB = "198.51.100.80"
)

type inspectCore struct {
	mu       sync.Mutex
	business string
	check    string
	deleted  []string
	flushes  int
	puts     []string
}

func (m *inspectCore) RoundTrip(req *http.Request) (*http.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	body := "{}"
	status := 200
	path := req.URL.Path
	switch {
	case path == "/dns/query":
		body = `{"Status":0,"Answer":[{"type":1}]}`
	case strings.HasSuffix(path, "/delay"):
		body = `{"delay":5}`
	case req.Method == "PUT" && strings.HasPrefix(path, "/proxies/"):
		var v struct{ Name string }
		if err := json.NewDecoder(req.Body).Decode(&v); err != nil {
			return nil, err
		}
		groupName := strings.TrimPrefix(path, "/proxies/")
		m.puts = append(m.puts, groupName+"="+v.Name)
		if groupName == diagGroup {
			m.check = v.Name
		} else {
			m.business = v.Name
		}
	case req.Method == "PUT":
		body = "{}"
	case req.Method == "GET" && path == "/connections":
		body = `{"connections":[{"id":"biz","metadata":{"type":"Tun","network":"udp","destinationPort":"443"}},{"id":"dns","metadata":{"type":"Tun","network":"udp","destinationPort":"53"}},{"id":"tcp","metadata":{"type":"Tun","network":"tcp","destinationPort":"443"}},{"id":"check","metadata":{"type":"Socks5","network":"udp","destinationPort":"443"}}]}`
	case req.Method == "GET" && strings.HasPrefix(path, "/proxies/"):
		groupName := strings.TrimPrefix(path, "/proxies/")
		if groupName != group && groupName != diagGroup {
			body = probeHistory("https://probe.example/", true, 5, time.Now())
			break
		}
		now := m.business
		if groupName == diagGroup {
			now = m.check
		}
		body = fmt.Sprintf(`{"now":%q}`, now)
	case req.Method == "GET":
		body = fmt.Sprintf(`{"now":%q}`, m.business)
	case req.Method == "DELETE":
		m.flushes++
		m.deleted = append(m.deleted, path)
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (m *inspectCore) snapshot() (business, check string, deleted []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.business, m.check, slices.Clone(m.deleted)
}

type exitProbe struct {
	mu      sync.Mutex
	calls   []string
	hang    chan struct{}
	started chan struct{}
	ip      map[string]string
	err     map[string]error
	core    *inspectCore
	kind    string
}

func (p *exitProbe) query() (string, error) {
	p.core.mu.Lock()
	id := p.core.check
	p.core.mu.Unlock()
	p.mu.Lock()
	p.calls = append(p.calls, id+"/"+p.kind)
	hang, started := p.hang, p.started
	ip, err := p.ip[id], p.err[id]
	p.mu.Unlock()
	if started != nil {
		select {
		case <-started:
		default:
			close(started)
		}
	}
	if hang != nil {
		<-hang
	}
	if err != nil {
		return "", err
	}
	if ip == "" {
		return ipCN, nil
	}
	return ip, nil
}

func (p *exitProbe) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

func (p *exitProbe) list() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.calls)
}

func inspectNode(id, name string, port int) Node {
	return Node{ID: id, Name: name, Proxy: object{"name": id, "type": "ss", "port": port, "udp": true}}
}

func inspectGateway(t *testing.T, ids ...string) (*gateway, *inspectCore, *exitProbe, *exitProbe) {
	t.Helper()
	g, _ := schedulerGateway(t)
	core := &inspectCore{business: "a", check: reject}
	old := coreHTTP
	coreHTTP = &http.Client{Transport: core}
	t.Cleanup(func() { coreHTTP = old })
	if len(ids) == 0 {
		ids = []string{"a", "b", "c", "d"}
	}
	nodes := make([]Node, len(ids))
	for i, id := range ids {
		nodes[i] = inspectNode(id, strings.ToUpper(id), 443+i)
	}
	g.cfg.Feeds = []Feed{{ID: "feed", Name: "feed", Nodes: nodes}}
	g.cfg.Order = slices.Clone(ids)
	g.cfg.Results = map[string]Results{}
	g.cfg.Settings.Monitor = false
	g.cfg.Settings.Restore = false
	g.cfg.Settings.Bulk = false
	g.cfg.Settings.Failover = false
	g.active = ids[0]
	g.running = true
	g.wgOK = true
	tcp := &exitProbe{started: nil, ip: map[string]string{}, err: map[string]error{}, core: core, kind: "tcp"}
	udp := &exitProbe{ip: map[string]string{}, err: map[string]error{}, core: core, kind: "udp"}
	oldQuery, oldRegion := queryExit, regionCode
	queryExit[0] = tcp.query
	queryExit[1] = udp.query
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
	t.Cleanup(func() {
		queryExit = oldQuery
		regionCode = oldRegion
	})
	attachTestGeo(t, g)
	return g, core, tcp, udp
}

func attachTestGeo(t *testing.T, g *gateway) {
	t.Helper()
	buf := buildTestCityDB(map[string]string{ipCN: "CN", ipCNB: "CN", ipUS: "US", ipUSB: "US"})
	r, err := mmdb.OpenBytes(buf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	g.geo.city = r
}

func mmdbCtrl(typ, size int) []byte {
	var out []byte
	if typ < 8 {
		out = []byte{byte(typ << 5)}
	} else {
		out = []byte{0, byte(typ - 7)}
	}
	switch {
	case size < 29:
		out[0] |= byte(size)
	case size < 285:
		out[0] |= 29
		out = append(out, byte(size-29))
	default:
		panic("test MMDB value too long")
	}
	return out
}

func mmdbStr(s string) []byte { return append(mmdbCtrl(2, len(s)), s...) }

func mmdbUint(v uint32) []byte {
	switch {
	case v == 0:
		return mmdbCtrl(6, 0)
	case v < 256:
		return append(mmdbCtrl(6, 1), byte(v))
	case v < 65536:
		return append(mmdbCtrl(6, 2), byte(v>>8), byte(v))
	default:
		b := make([]byte, 4)
		binary.BigEndian.PutUint32(b, v)
		return append(mmdbCtrl(6, 4), b...)
	}
}

func mmdbMap(pairs ...[]byte) []byte {
	out := mmdbCtrl(7, len(pairs)/2)
	for _, p := range pairs {
		out = append(out, p...)
	}
	return out
}

func buildTestCityDB(records map[string]string) []byte {
	type node struct{ left, right int } // -1 empty, >=0 child, <=-2 data index encoded as -(idx+2)
	nodes := []node{{-1, -1}}
	data := [][]byte{}
	index := map[string]int{}
	for ip, code := range records {
		if _, ok := index[code]; !ok {
			index[code] = len(data)
			data = append(data, mmdbMap(mmdbStr("country"), mmdbMap(mmdbStr("iso_code"), mmdbStr(code))))
		}
		addr := netip.MustParseAddr(ip).As4()
		cur := 0
		for bit := 0; bit < 32; bit++ {
			one := (addr[bit/8]>>(7-bit%8))&1 == 1
			if bit == 31 {
				if one {
					nodes[cur].right = -(index[code] + 2)
				} else {
					nodes[cur].left = -(index[code] + 2)
				}
				break
			}
			next := nodes[cur].left
			if one {
				next = nodes[cur].right
			}
			if next < 0 {
				nodes = append(nodes, node{-1, -1})
				next = len(nodes) - 1
				if one {
					nodes[cur].right = next
				} else {
					nodes[cur].left = next
				}
			}
			cur = next
		}
	}
	nodeCount := len(nodes)
	var tree []byte
	dataOff := map[int]int{}
	var payload []byte
	for i, rec := range data {
		dataOff[i] = len(payload)
		payload = append(payload, rec...)
	}
	for _, n := range nodes {
		for _, rec := range []int{n.left, n.right} {
			val := uint32(nodeCount)
			if rec >= 0 {
				val = uint32(rec)
			} else if rec <= -2 {
				val = uint32(nodeCount + 16 + dataOff[-(rec+2)])
			}
			var b [4]byte
			binary.BigEndian.PutUint32(b[:], val)
			tree = append(tree, b[:]...)
		}
	}
	meta := mmdbMap(
		mmdbStr("binary_format_major_version"), mmdbUint(2),
		mmdbStr("binary_format_minor_version"), mmdbUint(0),
		mmdbStr("build_epoch"), mmdbUint(1),
		mmdbStr("database_type"), mmdbStr("GeoIP2-City"),
		mmdbStr("description"), mmdbMap(mmdbStr("en"), mmdbStr("test")),
		mmdbStr("ip_version"), mmdbUint(4),
		mmdbStr("languages"), append(mmdbCtrl(11, 1), mmdbStr("en")...),
		mmdbStr("node_count"), mmdbUint(uint32(nodeCount)),
		mmdbStr("record_size"), mmdbUint(32),
	)
	out := append(tree, make([]byte, 16)...)
	out = append(out, payload...)
	out = append(out, []byte("\xab\xcd\xefMaxMind.com")...)
	return append(out, meta...)
}

func saveCN(g *gateway, id string, tcp, udp bool) {
	r := g.cfg.Results[id]
	at := now()
	if tcp {
		r[tcpCheck] = Observation{IP: ipCN, Success: at, Attempt: at}
		if id == "b" {
			r[tcpCheck].IP = ipCNB
		}
	}
	if udp {
		r[udpCheck] = Observation{IP: ipCN, Success: at, Attempt: at}
		if id == "b" {
			r[udpCheck].IP = ipCNB
		}
	}
	g.cfg.Results[id] = r
}

func waitStarted(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("检测请求未发出")
	}
}

func waitInspectIdle(t *testing.T, g *gateway) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		g.mu.Lock()
		busy := g.inspecting
		queued := len(g.queue)
		g.mu.Unlock()
		if !busy && queued == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("后台检测未结束")
}

func TestInspectKeepsResultAfterReorder(t *testing.T) {
	g, core, tcp, _ := inspectGateway(t, "a", "b")
	g.cfg.Settings.Mainland = true
	saveCN(g, "a", true, true)
	saveCN(g, "b", true, true)
	started, release := make(chan struct{}), make(chan struct{})
	tcp.started, tcp.hang, tcp.ip["a"] = started, release, ipUS
	done := make(chan error, 1)
	go func() { done <- g.inspect("a", tcpCheck, g.revision) }()
	waitStarted(t, started)
	if err := g.change("order", Action{Order: []string{"b", "a"}}); err != nil {
		t.Fatal(err)
	}
	g.cfg.Settings.Plans[tcpCheck].Every = 120
	close(release)
	if err := <-done; err != nil && !errors.Is(err, errNoRegion) {
		t.Fatal(err)
	}
	if g.cfg.Results["a"][tcpCheck].IP != ipUS {
		t.Fatalf("reorder dropped result: %+v", g.cfg.Results["a"][tcpCheck])
	}
	if g.country("a", tcpCheck) == "CN" || g.permitted("a") {
		t.Fatal("overseas TCP still authorized")
	}
	if g.active != reject {
		t.Fatalf("current exit not revoked: %s", g.active)
	}
	business, check, deleted := core.snapshot()
	if business != reject || check != reject {
		t.Fatalf("groups business=%s check=%s", business, check)
	}
	if !slices.Contains(deleted, "/connections") {
		t.Fatalf("TCP revocation kept old route: %v", deleted)
	}
}

func TestInspectKeepsResultAfterManualSelect(t *testing.T) {
	g, core, tcp, _ := inspectGateway(t, "a", "b")
	g.cfg.Settings.Mainland = true
	g.cfg.Settings.OnUse = false
	g.cfg.Settings.CloseOld = false
	saveCN(g, "a", true, true)
	saveCN(g, "b", true, true)
	started, release := make(chan struct{}), make(chan struct{})
	tcp.started, tcp.hang, tcp.ip["a"] = started, release, ipUS
	done := make(chan error, 1)
	go func() { done <- g.inspect("a", tcpCheck, g.revision) }()
	waitStarted(t, started)
	if err := g.use("b"); err != nil {
		t.Fatal(err)
	}
	if g.active != "b" {
		t.Fatalf("manual select failed: %s", g.active)
	}
	close(release)
	if err := <-done; err != nil && !errors.Is(err, errNoRegion) {
		t.Fatal(err)
	}
	if g.cfg.Results["a"][tcpCheck].IP != ipUS {
		t.Fatalf("manual select dropped A result: %+v", g.cfg.Results["a"])
	}
	if g.active != "b" {
		t.Fatalf("old A result switched exit back: %s", g.active)
	}
	_, _, deleted := core.snapshot()
	if !slices.Contains(deleted, "/connections") {
		t.Fatalf("revoked A route kept: %v", deleted)
	}

	g2, core2, _, udp2 := inspectGateway(t, "a", "b")
	g2.cfg.Settings.Mainland = true
	g2.cfg.Settings.OnUse = false
	g2.cfg.Settings.CloseOld = false
	saveCN(g2, "a", true, true)
	saveCN(g2, "b", true, true)
	started2, release2 := make(chan struct{}), make(chan struct{})
	udp2.started, udp2.hang, udp2.ip["a"] = started2, release2, ipUS
	done2 := make(chan error, 1)
	go func() { done2 <- g2.inspect("a", udpCheck, g2.revision) }()
	waitStarted(t, started2)
	if err := g2.use("b"); err != nil {
		t.Fatal(err)
	}
	close(release2)
	if err := <-done2; err != nil && !errors.Is(err, errNoRegion) {
		t.Fatal(err)
	}
	if g2.active != "b" || g2.country("a", tcpCheck) != "CN" || g2.udpOK("a") {
		t.Fatalf("UDP revoke state active=%s tcp=%s udpOK=%v", g2.active, g2.country("a", tcpCheck), g2.udpOK("a"))
	}
	_, _, deleted2 := core2.snapshot()
	if slices.Contains(deleted2, "/connections") {
		t.Fatalf("UDP revoke closed TCP route: %v", deleted2)
	}
	if !slices.Contains(deleted2, "/connections/biz") {
		t.Fatalf("UDP revoke missed business UDP: %v", deleted2)
	}
}

func TestInspectRejectsStaleWrites(t *testing.T) {
	g, _, tcp, _ := inspectGateway(t, "a", "b")
	saveCN(g, "a", true, true)
	started, release := make(chan struct{}), make(chan struct{})
	tcp.started, tcp.hang, tcp.ip["a"] = started, release, ipUS
	done := make(chan error, 1)
	go func() { done <- g.inspect("a", tcpCheck, 0) }()
	waitStarted(t, started)
	g.mu.Lock()
	g.cfg.Feeds[0].Nodes[0].Proxy["port"] = 8443
	g.bumpNodeCheck("a")
	g.mu.Unlock()
	close(release)
	if err := <-done; !errors.Is(err, errInspectStale) {
		t.Fatalf("param change wrote back: %v %+v", err, g.cfg.Results["a"][tcpCheck])
	}
	if g.cfg.Results["a"][tcpCheck].IP != ipCN {
		t.Fatalf("old TCP result replaced: %+v", g.cfg.Results["a"][tcpCheck])
	}

	g2, _, tcp2, _ := inspectGateway(t, "a")
	saveCN(g2, "a", true, false)
	started2, release2 := make(chan struct{}), make(chan struct{})
	tcp2.started, tcp2.hang, tcp2.ip["a"] = started2, release2, ipUS
	done2 := make(chan error, 1)
	go func() { done2 <- g2.inspect("a", tcpCheck, 0) }()
	waitStarted(t, started2)
	g2.mu.Lock()
	g2.cfg.Feeds[0].Nodes = nil
	g2.bumpNodeCheck("a")
	g2.beginCheckReload()
	g2.endCheckReload()
	g2.cfg.Feeds[0].Nodes = []Node{inspectNode("a", "A", 443)}
	g2.mu.Unlock()
	close(release2)
	if err := <-done2; err == nil {
		t.Fatal("recreated node accepted old result")
	}
	if g2.cfg.Results["a"][tcpCheck].IP == ipUS {
		t.Fatal("recreated node stored stale IP")
	}

	g3, _, tcp3, udp3 := inspectGateway(t, "a")
	saveCN(g3, "a", true, true)
	started3, release3 := make(chan struct{}), make(chan struct{})
	tcp3.started, tcp3.hang, tcp3.ip["a"] = started3, release3, ipUS
	udpStarted, udpRelease := make(chan struct{}), make(chan struct{})
	udp3.started, udp3.hang = udpStarted, udpRelease
	doneTCP := make(chan error, 1)
	go func() { doneTCP <- g3.inspect("a", tcpCheck, 0) }()
	waitStarted(t, started3)
	if err := g3.clearResults([]string{"a"}, []string{"tcp"}); err != nil {
		t.Fatal(err)
	}
	close(release3)
	if err := <-doneTCP; !errors.Is(err, errInspectStale) {
		t.Fatalf("cleared TCP wrote back: %v", err)
	}
	if g3.cfg.Results["a"][tcpCheck].IP != "" {
		t.Fatalf("clear lost to old request: %+v", g3.cfg.Results["a"][tcpCheck])
	}
	if g3.cfg.Results["a"][udpCheck].IP != ipCN {
		t.Fatal("clear TCP removed UDP")
	}
	tcp3.hang, tcp3.started, tcp3.ip["a"] = nil, nil, ipCN
	if err := g3.inspect("a", tcpCheck, 0); err != nil && !errors.Is(err, errNoRegion) {
		t.Fatal(err)
	}
	if tcp3.count() != 2 {
		t.Fatalf("cleared request reused: %v", tcp3.list())
	}

	g4, _, tcp4, udp4 := inspectGateway(t, "a")
	saveCN(g4, "a", true, true)
	started4, release4 := make(chan struct{}), make(chan struct{})
	udp4.started, udp4.hang, udp4.ip["a"] = started4, release4, ipUS
	doneUDP := make(chan error, 1)
	go func() { doneUDP <- g4.inspect("a", udpCheck, 0) }()
	waitStarted(t, started4)
	if err := g4.clearResults([]string{"a"}, []string{"udp"}); err != nil {
		t.Fatal(err)
	}
	close(release4)
	if err := <-doneUDP; !errors.Is(err, errInspectStale) {
		t.Fatalf("cleared UDP wrote back: %v", err)
	}
	if g4.cfg.Results["a"][tcpCheck].IP != ipCN || g4.cfg.Results["a"][udpCheck].IP != "" {
		t.Fatalf("UDP clear mixed items: %+v", g4.cfg.Results["a"])
	}
	_ = tcp4
}

func TestInspectHistorySurvivesHarmlessChanges(t *testing.T) {
	g, _, _, _ := inspectGateway(t, "a", "b")
	saveCN(g, "a", true, true)
	if err := g.change("alias", Action{ID: "a", Name: "客厅"}); err != nil {
		t.Fatal(err)
	}
	if err := g.change("order", Action{Order: []string{"b", "a"}}); err != nil {
		t.Fatal(err)
	}
	if g.cfg.Results["a"][tcpCheck].IP != ipCN || g.cfg.Feeds[0].Nodes[0].Alias != "客厅" {
		t.Fatalf("alias or order cleared history: %+v", g.cfg.Results["a"])
	}
	g.cfg.Settings.Mainland = true
	g.cfg.Order = []string{"b"}
	g.enforce()
	if g.permitted("a") {
		t.Fatal("removed candidate still authorized")
	}
	if g.cfg.Results["a"][tcpCheck].IP != ipCN {
		t.Fatal("leaving candidates cleared history")
	}
	g.cfg.Order = []string{"b", "a"}
	before := g.cfg.nodes()
	same := inspectNode("a", "A", 443)
	same.Alias = "客厅"
	if !sameConnection(before["a"], same) {
		t.Fatal("refresh of same connection treated as change")
	}
	if g.cfg.Results["a"][udpCheck].IP != ipCN {
		t.Fatal("same node refresh lost UDP history")
	}
}

func TestQueueContinuesAfterReorder(t *testing.T) {
	g, _, tcp, udp := inspectGateway(t, "x", "y", "a", "b")
	g.cfg.Order = []string{"x", "y"}
	g.cfg.Settings.OnAdd = [4]bool{false, true, true}
	rule := NodeFilter{ID: "cn", Query: "A", Status: "valid"}
	g.cfg.Filters = []NodeFilter{rule}
	tcp.ip["a"], tcp.ip["b"], udp.ip["a"], udp.ip["b"] = ipCN, ipCNB, ipCN, ipCNB
	started, release := make(chan struct{}), make(chan struct{})
	tcp.started, tcp.hang = started, release
	before := map[string]Node{}
	g.queueChanged(before, []Node{inspectNode("a", "A", 443), inspectNode("b", "B", 444)})
	g.background()
	waitStarted(t, started)
	if err := g.change("order", Action{Order: []string{"y", "x"}}); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	g.queueChanged(g.cfg.nodes(), []Node{inspectNode("c", "C", 445)})
	cNode := inspectNode("c", "C", 445)
	g.cfg.Feeds[0].Nodes = append(g.cfg.Feeds[0].Nodes, cNode)
	g.mu.Unlock()
	close(release)
	waitInspectIdle(t, g)
	if tcp.count() < 3 || udp.count() < 3 {
		t.Fatalf("remaining work lost tcp=%v udp=%v", tcp.list(), udp.list())
	}
	if slices.Contains(tcp.list(), "a/tcp") && strings.Count(strings.Join(tcp.list(), ","), "a/tcp") != 1 {
		t.Fatalf("completed A TCP reran: %v", tcp.list())
	}
	if !slices.Contains(tcp.list(), "c/tcp") || !slices.Contains(udp.list(), "c/udp") {
		t.Fatalf("new C task dropped tcp=%v udp=%v", tcp.list(), udp.list())
	}
	if g.cfg.Results["a"][tcpCheck].IP != ipCN || g.cfg.Results["b"][tcpCheck].IP != ipCNB {
		t.Fatalf("results missing a=%+v b=%+v", g.cfg.Results["a"], g.cfg.Results["b"])
	}
	d := g.details("a")
	match, wait := rule.evaluate(g.cfg.nodes()["a"], Health{}, d[tcpCheck], d[udpCheck])
	if !match || wait {
		t.Fatalf("saved rule did not settle from evidence: match=%v wait=%v detail=%+v", match, wait, d[tcpCheck])
	}
}

func TestQueueCancelsOnlyMissingSources(t *testing.T) {
	g, _, tcp, udp := inspectGateway(t, "a", "b")
	g.cfg.Settings.OnAdd = [4]bool{false, true, true}
	g.queueChanged(map[string]Node{}, []Node{inspectNode("b", "B", 444)})
	g.mu.Lock()
	g.cfg.Feeds[0].Nodes = slices.DeleteFunc(slices.Clone(g.cfg.Feeds[0].Nodes), func(n Node) bool { return n.ID == "b" })
	delete(g.queue, "b")
	g.bumpNodeCheck("b")
	g.mu.Unlock()
	g.background()
	waitInspectIdle(t, g)
	if tcp.count() != 0 || udp.count() != 0 {
		t.Fatalf("deleted node still checked tcp=%v udp=%v", tcp.list(), udp.list())
	}

	g2, _, tcp2, _ := inspectGateway(t, "a")
	g2.cfg.Settings.OnAdd = [4]bool{false, true}
	g2.queueChanged(map[string]Node{}, []Node{inspectNode("a", "A", 443)})
	g2.cfg.Settings.OnAdd = [4]bool{}
	g2.background()
	waitInspectIdle(t, g2)
	if tcp2.count() != 0 {
		t.Fatalf("disabled unique source still ran: %v", tcp2.list())
	}

	g3, _, tcp3, udp3 := inspectGateway(t, "a")
	g3.cfg.Settings.OnAdd = [4]bool{false, false, true}
	g3.cfg.Settings.Plans[udpCheck] = Plan{Enabled: true, Every: 1, Scope: "all"}
	g3.queueChanged(map[string]Node{}, []Node{inspectNode("a", "A", 443)})
	g3.cfg.Settings.Plans[udpCheck].Enabled = false
	g3.background()
	waitInspectIdle(t, g3)
	if udp3.count() != 1 || tcp3.count() != 0 {
		t.Fatalf("overlap cancel tcp=%v udp=%v", tcp3.list(), udp3.list())
	}

	g4, _, tcp4, _ := inspectGateway(t, "a", "b")
	tcp4.ip["a"], tcp4.ip["b"] = ipCN, ipCNB
	if _, _, err := g4.diagnostics([]string{"a"}, []string{"tcp"}); err != nil && !errors.Is(err, errNoRegion) {
		t.Fatal(err)
	}
	if tcp4.count() != 1 {
		t.Fatalf("manual batch ran extra nodes: %v", tcp4.list())
	}
	g4.cfg.Settings.Plans[tcpCheck] = Plan{Enabled: true, Every: 1, Scope: "all"}
	g4.lastPlans[tcpCheck] = time.Time{}
	g4.background()
	waitInspectIdle(t, g4)
	if tcp4.count() < 2 {
		t.Fatalf("manual stop cancelled independent plan: %v", tcp4.list())
	}
}

func TestQueuePausesAfterThreeMisses(t *testing.T) {
	g, _, tcp, udp := inspectGateway(t, "a", "b", "c", "d")
	for _, id := range []string{"a", "b", "c", "d"} {
		tcp.err[id] = errNoIP
		udp.ip[id] = ipCN
	}
	if _, failed, err := g.diagnostics([]string{"a", "b", "c", "d"}, []string{"tcp", "udp"}); err != nil && !errors.Is(err, errNoRegion) {
		t.Fatal(err, failed)
	}
	if tcp.count() != 3 {
		t.Fatalf("manual batch ignored pause: %v", tcp.list())
	}
	if udp.count() != 4 {
		t.Fatalf("tcp pause stopped udp: %v", udp.list())
	}

	g2, _, tcp2, _ := inspectGateway(t, "a", "b", "c", "d")
	g2.cfg.Settings.OnAdd = [4]bool{false, true}
	for _, id := range []string{"a", "b", "c", "d"} {
		tcp2.err[id] = errService
	}
	g2.queueChanged(map[string]Node{}, []Node{
		inspectNode("a", "A", 443), inspectNode("b", "B", 444), inspectNode("c", "C", 445), inspectNode("d", "D", 446),
	})
	g2.background()
	waitInspectIdle(t, g2)
	if tcp2.count() != 3 {
		t.Fatalf("background pause bypassed: %v", tcp2.list())
	}

	g3, _, tcp3, _ := inspectGateway(t, "a", "b", "c")
	tcp3.ip["a"] = "192.0.2.10"
	tcp3.err["b"], tcp3.err["c"] = errNoIP, errNoIP
	if _, _, err := g3.diagnostics([]string{"a", "b", "c"}, []string{"tcp"}); err != nil && !errors.Is(err, errNoRegion) {
		t.Fatal(err)
	}
	if tcp3.count() != 3 {
		t.Fatalf("unknown region counted as miss: %v", tcp3.list())
	}
}

func TestUseAndClearDetectionEntries(t *testing.T) {
	g, _, tcp, _ := inspectGateway(t, "a", "b")
	saveCN(g, "a", true, false)
	started, release := make(chan struct{}), make(chan struct{})
	tcp.started, tcp.hang, tcp.ip["a"] = started, release, ipUS
	done := make(chan error, 1)
	go func() { done <- g.inspect("a", tcpCheck, 0) }()
	waitStarted(t, started)
	if err := g.clearResults([]string{"a"}, []string{"tcp"}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; !errors.Is(err, errInspectStale) {
		t.Fatalf("cleared in-flight wrote back: %v", err)
	}
	tcp.hang, tcp.started, tcp.ip["a"] = nil, nil, ipCN
	if err := g.inspect("a", tcpCheck, 0); err != nil && !errors.Is(err, errNoRegion) {
		t.Fatal(err)
	}
	if g.cfg.Results["a"][tcpCheck].IP != ipCN || tcp.count() != 2 {
		t.Fatalf("post-clear request failed: %+v %v", g.cfg.Results["a"][tcpCheck], tcp.list())
	}

	g2, _, tcp2, _ := inspectGateway(t, "a", "b")
	g2.cfg.Settings.Mainland = true
	g2.cfg.Settings.OnUse = false
	saveCN(g2, "a", true, true)
	saveCN(g2, "b", true, true)
	started2, release2 := make(chan struct{}), make(chan struct{})
	tcp2.started, tcp2.hang, tcp2.ip["a"] = started2, release2, ipCN
	done2 := make(chan error, 1)
	go func() { done2 <- g2.inspect("a", tcpCheck, 0) }()
	waitStarted(t, started2)
	if err := g2.use("b"); err != nil {
		t.Fatal(err)
	}
	close(release2)
	if err := <-done2; err != nil && !errors.Is(err, errNoRegion) {
		t.Fatal(err)
	}
	if g2.cfg.Results["a"][tcpCheck].IP != ipCN || g2.active != "b" {
		t.Fatalf("use dropped unrelated inspect or switched back: active=%s result=%+v", g2.active, g2.cfg.Results["a"][tcpCheck])
	}

	g3, _, tcp3, udp3 := inspectGateway(t, "a")
	g3.cfg.Settings.OnUse = false
	g3.cfg.Settings.OnUseUDP = false
	g3.cfg.Settings.Plans[tcpCheck] = Plan{Enabled: true, Every: 1, Scope: "all"}
	g3.background()
	waitInspectIdle(t, g3)
	if tcp3.count() != 1 {
		t.Fatalf("closing on-use cancelled plan: tcp=%v udp=%v", tcp3.list(), udp3.list())
	}
}

func TestInspectDropsResultAfterCoreReload(t *testing.T) {
	g, core, tcp, _ := inspectGateway(t, "a", "b")
	saveCN(g, "a", true, true)
	started, release := make(chan struct{}), make(chan struct{})
	tcp.started, tcp.hang, tcp.ip["a"] = started, release, ipUS
	done := make(chan error, 1)
	go func() { done <- g.inspect("a", tcpCheck, 0) }()
	waitStarted(t, started)
	g.mu.Lock()
	g.beginCheckReload()
	g.endCheckReload()
	g.mu.Unlock()
	close(release)
	if err := <-done; !errors.Is(err, errInspectInterrupted) {
		t.Fatalf("reload kept in-flight result: %v", err)
	}
	if g.cfg.Results["a"][tcpCheck].IP != ipCN {
		t.Fatalf("interrupted inspect wrote back: %+v", g.cfg.Results["a"][tcpCheck])
	}
	business, check, _ := core.snapshot()
	if business != "a" || check != reject {
		t.Fatalf("reload test changed exits business=%s check=%s", business, check)
	}
}

func TestUDPRetryValidation(t *testing.T) {
	s := defaults()
	s.UDPRetry = -1
	if validateExitRetry(s) == nil {
		t.Fatal("accepted negative retry count")
	}
	s = defaults()
	s.UDPRetry, s.UDPRetryEvery = 0, 0
	if err := validateExitRetry(s); err != nil {
		t.Fatal(err)
	}
	s.UDPRetry, s.UDPRetryEvery = 1, 30
	if err := validateExitRetry(s); err != nil {
		t.Fatal(err)
	}
	s.UDPRetry, s.UDPRetryEvery = 2, 0
	if err := validateExitRetry(s); err != nil {
		t.Fatal("disabled retry blocked save:", err)
	}
	s.Mainland, s.UDPMode, s.OnUseUDP = true, "prefer", true
	if validateExitRetry(s) == nil {
		t.Fatal("accepted extra retry without interval")
	}
	s.UDPRetryEvery = 30
	if err := validateExitRetry(s); err != nil {
		t.Fatal(err)
	}
	left := Node{ID: "a", Name: "东京", Alias: "客厅", Provider: "上海专线", Proxy: object{"port": 443}}
	right := left
	right.Provider = "广州备用"
	if !sameConnection(left, right) {
		t.Fatal("provider leaked into connection key")
	}
	g, _, _, _ := inspectGateway(t, "a")
	next := g.cfg.Settings
	next.OnUse, next.OnUseUDP, next.OnUseQUIC = false, false, false
	next.UDPRetry, next.UDPRetryEvery = 0, 30
	next.Plans = g.cfg.Settings.Plans
	next.Probes = g.cfg.Settings.Probes
	if err := g.change("policy", Action{Settings: next}); err != nil {
		t.Fatal(err)
	}
	if g.cfg.Settings.OnUse || g.cfg.Settings.OnUseUDP || g.cfg.Settings.UDPRetry != 0 || g.cfg.Settings.UDPRetryEvery != 30 {
		t.Fatalf("zero/false overwritten: %+v", g.cfg.Settings)
	}
}

func TestClearDelayWipesHealthHistory(t *testing.T) {
	g, _, _, _ := inspectGateway(t, "a")
	g.recordDelay("a", Health{}.sample(35, true).attempt(0, false))
	if h := g.health["a"]; h.LastDelay != 35 || h.Known {
		t.Fatalf("setup: %+v", h)
	}
	g.resetStreaks()
	if h := g.health["a"]; h.LastDelay != 35 || h.LastChecked == 0 || h.Known || h.Delay != 0 {
		t.Fatalf("reset dropped history: %+v", h)
	}
	if err := g.clearResults([]string{"a"}, []string{"delay"}); err != nil {
		t.Fatal(err)
	}
	if h := g.health["a"]; h != (Health{}) {
		t.Fatalf("clear left health: %+v", h)
	}
	var n int
	if err := g.db.QueryRow("SELECT count(*) FROM timing WHERE id=?", "a").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestInspectOverseasWritesExclusionOnce(t *testing.T) {
	g, _, tcp, _ := inspectGateway(t, "a", "b")
	g.cfg.Settings.Mainland = true
	saveCN(g, "a", true, true)
	saveCN(g, "b", true, true)
	tcp.ip["b"] = ipUSB
	if err := g.inspect("b", tcpCheck, 0); err != nil && !errors.Is(err, errNoRegion) {
		t.Fatal(err)
	}
	count := 0
	for _, e := range g.events {
		if strings.Contains(e.Message, "地区排除") && strings.Contains(e.Message, "tcp") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("exclusion events: %v", g.events)
	}
	if err := g.inspect("b", tcpCheck, 0); err != nil && !errors.Is(err, errNoRegion) {
		t.Fatal(err)
	}
	again := 0
	for _, e := range g.events {
		if strings.Contains(e.Message, "地区排除") && strings.Contains(e.Message, "tcp") {
			again++
		}
	}
	if again != 1 {
		t.Fatalf("duplicate exclusion: %v", g.events)
	}
	g.cfg.Settings.Mainland = false
	tcp.ip["b"] = ipUS
	if err := g.inspect("b", tcpCheck, 0); err != nil && !errors.Is(err, errNoRegion) {
		t.Fatal(err)
	}
	for _, e := range g.events {
		if strings.Contains(e.Message, "地区排除") && strings.Contains(e.Message, ipUS) {
			t.Fatalf("mainland off recorded exclusion: %v", g.events)
		}
	}
}

func TestOnUseCheckRetriesAfterReload(t *testing.T) {
	for _, k := range []int{tcpCheck, quicCheck} {
		g, _, tcp, _ := inspectGateway(t, "a", "b")
		stubInstall(t, g)
		probe := tcp
		if k == quicCheck {
			probe = &exitProbe{ip: map[string]string{}, err: map[string]error{}, core: tcp.core, kind: "quic"}
			queryExit[quicCheck] = probe.query
			saveCN(g, "a", true, true)
		}
		s := &g.cfg.Settings
		s.Mainland, s.OnUse, s.OnUseUDP, s.OnUseQUIC, s.UDPMode = true, true, false, k == quicCheck, "block"
		g.cfg.Order = []string{"a"}
		g.active, g.cfg.Last = reject, "a"
		started, release := make(chan struct{}), make(chan struct{})
		probe.started, probe.hang = started, release
		done := make(chan struct{})
		go func() { g.round(true); close(done) }()
		waitStarted(t, started)
		if err := g.change("add-candidates", Action{Order: []string{"b"}}); err != nil {
			t.Fatal(err)
		}
		close(release)
		<-done
		g.round(true)
		if g.active != "a" || probe.count() != 2 {
			t.Fatal(kinds[k], g.active, probe.list())
		}
	}
}

func TestActivePlanSurvivesReload(t *testing.T) {
	g, _, tcp, _ := inspectGateway(t, "a", "b")
	stubInstall(t, g)
	g.cfg.Order, g.cfg.Last = []string{"a"}, "a"
	g.cfg.Settings.Plans[tcpCheck] = Plan{Enabled: true, Every: 86400, Scope: "active"}
	started, release := make(chan struct{}), make(chan struct{})
	tcp.started, tcp.hang = started, release
	g.background()
	waitStarted(t, started)
	if err := g.change("add-candidates", Action{Order: []string{"b"}}); err != nil {
		t.Fatal(err)
	}
	close(release)
	waitInspectIdle(t, g)
	g.round(true)
	g.background()
	waitInspectIdle(t, g)
	if g.active != "a" || !slices.Equal(tcp.list(), []string{"a/tcp", "a/tcp"}) || g.cfg.Results["a"][tcpCheck].IP != ipCN {
		t.Fatal(g.active, tcp.list(), g.cfg.Results["a"])
	}
}

func TestDisabledDelaySourceStopsRestOfBatch(t *testing.T) {
	for _, src := range []uint8{srcAdd, srcManual} {
		g, core, _, _ := inspectGateway(t, "a", "b", "c", "d", "e", "f", "g", "h", "i")
		g.cfg.Settings.OnAdd[0] = true
		started, release := blockDelay(t, core)
		jobs := map[string]checkJob{}
		for _, id := range g.cfg.Order {
			jobs[id] = checkJob{sources: [4]uint8{src}}
		}
		done := make(chan error, 1)
		go func() { _, _, err := g.runChecks(g.cfg.Order, jobs, &[3]int{}); done <- err }()
		for range 8 {
			waitStarted(t, started)
		}
		s := g.cfg.Settings
		s.OnAdd[0] = false
		if err := g.change("policy", Action{Settings: s}); err != nil {
			t.Fatal(err)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		want := 8
		if src == srcManual {
			want = 9
		}
		if len(g.health) != want || len(started) != want-8 || len(g.queue) != 0 {
			t.Fatal(src, len(g.health), len(started), g.queue)
		}
	}
}
