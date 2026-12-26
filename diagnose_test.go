package main

import (
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

func TestWireguardDrift(t *testing.T) {
	server, _ := wgtypes.GeneratePrivateKey()
	client, _ := wgtypes.GeneratePrivateKey()
	c := Config{Settings: Settings{Subnet: "10.77.0.0/24", Port: 54321}, ServerKey: server.String(), Peers: []Peer{{Enabled: true, Key: client.String(), Address: 2}}}
	iface := &net.Interface{Flags: net.FlagUp, MTU: 1380}
	addresses := []net.Addr{&net.IPNet{IP: net.IPv4(10, 77, 0, 1), Mask: net.CIDRMask(24, 32)}}
	peer := wgtypes.Peer{PublicKey: client.PublicKey(), AllowedIPs: []net.IPNet{{IP: net.IPv4(10, 77, 0, 2), Mask: net.CIDRMask(32, 32)}}}
	dev := wgtypes.Device{PublicKey: server.PublicKey(), ListenPort: 51820, Peers: []wgtypes.Peer{peer}}
	if err := validateWireguard(c, iface, addresses, &dev); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"down", "address", "port", "server", "peer", "allowed"} {
		got, link, addrs := dev, *iface, addresses
		got.Peers = []wgtypes.Peer{peer}
		switch change {
		case "down":
			link.Flags = 0
		case "address":
			addrs = nil
		case "port":
			got.ListenPort = c.Settings.Port
		case "server":
			got.PublicKey = client.PublicKey()
		case "peer":
			got.Peers[0].PublicKey = server.PublicKey()
		case "allowed":
			got.Peers[0].AllowedIPs = nil
		}
		if validateWireguard(c, &link, addrs, &got) == nil {
			t.Fatal(change)
		}
	}
}

func TestOfflineRequeuesOnlyAutomaticChecks(t *testing.T) {
	for _, manual := range []bool{false, true} {
		g, _, tcp, _ := inspectGateway(t, "a")
		g.cfg.Settings.OnAdd = [4]bool{true, true}
		start, release := make(chan struct{}), make(chan struct{})
		tcp.started, tcp.hang, tcp.ip["a"] = start, release, ipUS
		done := make(chan error, 1)
		if manual {
			go func() { _, _, err := g.diagnostics([]string{"a"}, []string{"tcp", "delay"}); done <- err }()
		} else {
			jobs := map[string]checkJob{"a": {sources: [4]uint8{srcAdd, srcAdd}}}
			go func() { _, _, err := g.runChecks([]string{"a"}, jobs, &[3]int{}); done <- err }()
		}
		waitStarted(t, start)
		g.mu.Lock()
		g.offline(errors.New("simulated offline"))
		g.mu.Unlock()
		close(release)
		if manual {
			if err := <-done; err == nil || !strings.Contains(err.Error(), "重试") || len(g.queue) != 0 {
				t.Fatal(err, g.queue)
			}
		} else {
			<-done
			if g.queue["a"] != ([4]uint8{srcAdd, srcAdd}) {
				t.Fatal(g.queue)
			}
		}
		if g.cfg.Results["a"][tcpCheck].IP != "" || g.health["a"].Checked != 0 {
			t.Fatal("stale check survived")
		}
	}
}

func TestDiagnosePreservesSelectionAndSchedule(t *testing.T) {
	old := checkWireguard
	checkWireguard = func(Config) (*wgtypes.Device, error) {
		return &wgtypes.Device{Peers: []wgtypes.Peer{{LastHandshakeTime: time.Now()}}}, nil
	}
	t.Cleanup(func() { checkWireguard = old })
	g, m, tcp, _ := inspectGateway(t, "a")
	g.cfg.Settings.Mainland = true
	saveCN(g, "a", true, true)
	g.lastProbe = time.Now()
	prev := g.lastProbe
	rows := g.diagnose()["Checks"].([]Diagnosis)
	if len(rows) != 6 || rows[0].Status != "ok" || rows[1].Status != "ok" || rows[2].Status != "ok" || rows[3].Status != "ok" || rows[4].Status != "ok" || rows[5].Status != "ok" {
		t.Fatal(rows)
	}
	business, check, _ := m.snapshot()
	if business != "a" || check != reject || g.active != "a" || g.lastProbe != prev || g.health["a"].Checked != 0 || tcp.count() != 1 {
		t.Fatal(business, check, g.active, g.lastProbe, g.health, tcp.count())
	}
	tcp.ip["a"] = ipUS
	rows = g.diagnose()["Checks"].([]Diagnosis)
	if g.active != reject || rows[4].Status != "unknown" {
		t.Fatal(g.active, rows)
	}
	rows = g.diagnose()["Checks"].([]Diagnosis)
	if rows[3].Status != "unknown" || tcp.count() != 2 {
		t.Fatal(rows, tcp.count())
	}
}

func TestManualReloadAndReplacementReportsRetry(t *testing.T) {
	g, _, tcp, _ := inspectGateway(t, "a")
	started, release := make(chan struct{}), make(chan struct{})
	tcp.started, tcp.hang, tcp.ip["a"] = started, release, ipUS
	done := make(chan error, 1)
	go func() { _, _, err := g.diagnostics([]string{"a"}, []string{"tcp", "delay"}); done <- err }()
	waitStarted(t, started)
	g.mu.Lock()
	g.beginCheckReload()
	g.bumpNodeCheck("a")
	g.endCheckReload()
	g.mu.Unlock()
	close(release)
	if err := <-done; !errors.Is(err, errInspectInterrupted) || len(g.queue) != 0 || g.cfg.Results["a"][tcpCheck].IP != "" || g.health["a"].Checked != 0 {
		t.Fatal(err, g.queue, g.cfg.Results, g.health)
	}
}

func TestAutomaticBatchDoesNotResolveRestoredRules(t *testing.T) {
	for _, restore := range []bool{true, false} {
		g, _, tcp, _ := inspectGateway(t, "a", "b")
		g.cfg.Order = []string{"a"}
		g.cfg.Feeds[0].Pending = []pendingNode{{ID: "b", Rules: []string{"retired"}}}
		job := checkJob{sources: [4]uint8{srcAdd}}
		g.beginCheckReload()
		if restore {
			g.diagnostic.restoredPath = g.diagnostic.path
		}
		g.bumpGeneration("a", -1)
		g.endCheckReload()
		g.revision++
		if err := g.inspect("a", tcpCheck, g.revision-1); !errors.Is(err, errInspectInterrupted) || tcp.count() != 0 {
			t.Fatal(err, tcp.count())
		}
		if _, _, err := g.runChecks([]string{"a"}, map[string]checkJob{"a": job}, &[3]int{}); err != nil {
			t.Fatal(err)
		}
		if (len(g.cfg.Feeds[0].Pending) > 0) != restore {
			t.Fatal("pending rule unexpectedly changed", restore, g.cfg.Feeds[0].Pending)
		}
	}
}

func TestElapsedText(t *testing.T) {
	for d, want := range map[time.Duration]string{-time.Second: "0 秒", 12 * time.Second: "12 秒", 5 * time.Minute: "5 分钟", 26 * time.Hour: "1 天"} {
		if got := elapsed(d); got != want {
			t.Fatal(d, got)
		}
	}
}
