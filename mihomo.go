package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sync"
	"time"
)

type object = map[string]any

const group = "CNLink"
const control = "http://127.0.0.1:9090"

var coreHTTP = &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 10}}
var secret string

func coreConfig(c Config) ([]byte, error) {
	proxies := []object{}
	names := []string{reject}
	checks := []string{reject}
	servers := []string{}
	for _, d := range c.Settings.DNS {
		servers = append(servers, d+"#"+group)
	}
	for _, f := range c.Feeds {
		for _, n := range f.Nodes {
			proxies = append(proxies, n.Proxy)
			checks = append(checks, n.ID)
			if slices.Contains(c.Order, n.ID) {
				names = append(names, n.ID)
			}
		}
	}
	if c.Settings.AllowDirect && !c.Settings.Mainland {
		proxies = append(proxies, object{"name": direct, "type": "direct", "routing-mark": 7102, "ip-version": "ipv4"})
		names = append(names, direct)
	}
	return json.Marshal(object{
		"mixed-port": 7890, "allow-lan": false, "ipv6": false, "mode": "rule", "log-level": "silent",
		"external-controller": "127.0.0.1:9090", "secret": c.Secret, "profile": object{"store-selected": false},
		"listeners": []object{{"name": "local-check", "type": "mixed", "listen": "127.0.0.1", "port": 7891, "udp": true, "proxy": diagGroup}},
		"tun":       object{"enable": true, "disable-icmp-forwarding": true, "device": "cn-tun", "stack": "gvisor", "auto-route": false, "auto-detect-interface": false, "mtu": 1380, "dns-hijack": []string{"any:53", "tcp://any:53"}},
		"dns": object{"enable": true, "ipv6": false, "enhanced-mode": "redir-host",
			"nameserver":              servers,
			"proxy-server-nameserver": []string{"https://1.1.1.1/dns-query", "https://223.5.5.5/dns-query"}},
		"proxies": proxies, "proxy-groups": []object{{"name": group, "type": "select", "proxies": names, "empty-fallback": reject}, {"name": diagGroup, "type": "select", "proxies": checks, "empty-fallback": reject}},
		"rules": []string{"MATCH," + group, "MATCH,REJECT"},
	})
}

// Only a reject-only configuration lives on disk in the core container. A
// restarted core must not restore a temporary direct route or revoked nodes.
func bootstrap(c Config) error {
	secret = c.Secret
	b, err := json.Marshal(object{"mode": "rule", "log-level": "silent", "external-controller": "127.0.0.1:9090", "secret": c.Secret, "rules": []string{"MATCH,REJECT"}})
	if err != nil {
		return err
	}
	if err = os.WriteFile("core/config.tmp", b, 0600); err != nil {
		return err
	}
	return os.Rename("core/config.tmp", "core/config.yaml")
}

type controllerStatus int

func (s controllerStatus) Error() string { return fmt.Sprintf("Mihomo 返回 %d", int(s)) }

func core(method, path string, body, result any) error {
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequest(method, control+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := coreHTTP.Do(req)
	if err != nil {
		return errors.New("Mihomo 控制器不可用")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return controllerStatus(resp.StatusCode)
	}
	if result != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(result)
	}
	return nil
}
func current() (string, error) {
	var info struct{ Now string }
	err := core("GET", "/proxies/"+group, nil, &info)
	return info.Now, err
}
func loadCore(c Config) error {
	if err := gate(reject); err != nil {
		return err
	}
	b, err := coreConfig(c)
	if err != nil {
		return err
	}
	if err = core("PUT", "/configs?force=true", object{"payload": string(b)}, nil); err != nil {
		return err
	}
	if err = routes(); err != nil {
		return err
	}
	return selectNode(reject, true)
}
func selectNode(target string, closeOld bool) error {
	if err := core("PUT", "/proxies/"+group, object{"name": target}, nil); err != nil {
		return err
	}
	actual, err := current()
	if err != nil || actual != target {
		return errors.New("出口未生效")
	}
	if closeOld {
		if err = core("DELETE", "/connections", nil, nil); err != nil {
			return err
		}
		if err = core("POST", "/cache/dns/flush", nil, nil); err != nil {
			return err
		}
	}
	return nil
}
func (g *gateway) offline(err error) {
	if e := gate(reject); e != nil {
		log.Print("网络保护规则异常，停止隧道")
		_ = ip("link", "set", "wg0", "down")
		g.wgOK = false
	}
	if g.fault == "" {
		g.event("网关未就绪，已暂停转发")
	}
	log.Printf("gateway: %v", err)
	g.beginCheckReload()
	g.running = false
	g.pauseExit()
	g.setActive(reject)
	g.fault = "网关未就绪，正在重试"
	g.revision++
}

// A route kept across earlier switches can lose its authorization later.
func (g *gateway) revoked() (all, udp bool) {
	for id, allowed := range g.retained {
		if !g.permitted(id) {
			return true, true
		}
		if allowed && !g.udpOK(id) {
			udp = true
		}
	}
	return false, udp
}

func closeBusinessUDP() error {
	var snapshot struct {
		Connections []struct {
			ID       string
			Metadata struct{ Network, Type, DestinationPort string }
		}
	}
	if err := core("GET", "/connections", nil, &snapshot); err != nil {
		return err
	}
	for _, conn := range snapshot.Connections {
		m := conn.Metadata
		if m.Type == "Tun" && m.Network == "udp" && m.DestinationPort != "53" {
			if err := core("DELETE", "/connections/"+url.PathEscape(conn.ID), nil, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *gateway) apply(target string) error { return g.applyExit(target, "出口切换") }
func (g *gateway) applyExit(target, reason string) error {
	prev := g.active
	blocked := !g.udpOK(target)
	if !g.permitted(target) || (target == direct && stale(g.lastResult, g.cfg)) {
		return errors.New("出口不符合当前策略")
	}
	closeOld, closeUDP := g.revoked()
	switching := target != prev
	closeOld = closeOld || switching && (g.cfg.Settings.CloseOld || target == reject || target == direct || prev == direct || !g.permitted(prev))
	closeUDP = closeUDP || (!g.udpBlocked && (blocked || !g.udpOK(prev)))
	if switching || closeOld || closeUDP {
		if err := gate(reject); err != nil {
			return err
		}
		if switching || closeOld {
			if err := selectNode(target, closeOld); err != nil {
				return err
			}
		}
		if closeOld {
			g.retained = nil
		} else {
			if switching && prev != reject {
				if g.retained == nil {
					g.retained = map[string]bool{}
				}
				g.retained[prev] = !g.udpBlocked
			}
			if closeUDP {
				if err := closeBusinessUDP(); err != nil {
					return err
				}
				for id := range g.retained {
					g.retained[id] = false
				}
			}
		}
		delete(g.retained, target)
	}
	if err := g.remember(target); err != nil {
		return err
	}
	if err := forwardGate(target, blocked); err != nil {
		return err
	}
	if target != prev {
		if prev == reject && target == g.diagnostic.paused && reason == "出口切换" {
			// Resuming the same exit must not hide why it was last chosen.
			g.event("重新加载后恢复出口 · " + g.cfg.label(target))
		} else {
			g.switchEvent(reason + " · " + g.cfg.label(prev) + " → " + g.cfg.label(target))
		}
		g.diagnostic.paused = ""
		g.setActive(target)
		if prev == direct {
			g.lastResult = time.Time{}
		}
		g.lastRestore = time.Now()
		g.recovered = nil
		if target != reject && target != direct {
			h := g.health[target]
			h.State, h.Fail, h.Success = "", 0, 0
			if h.ok() {
				h.State = "up"
			}
			g.health[target] = h
		}
	}
	if blocked != g.udpBlocked {
		g.udpBlocked = blocked
		if blocked {
			g.event("业务 UDP 已阻断，保留 TCP 和普通 DNS")
		} else if target != reject {
			g.event("已恢复业务 UDP")
		}
	}
	if switching && g.cfg.Settings.Mainland && target != reject {
		g.schedule()
	}
	return nil
}
func (g *gateway) gatewayReady() bool {
	g.mu.Lock()
	c, active, ready := g.cfg, g.active, g.running && g.wgOK
	g.mu.Unlock()
	if !ready || mihomoVersion() == "" {
		return false
	}
	if _, err := checkWireguard(c); err != nil {
		return false
	}
	actual, err := current()
	return err == nil && actual == active
}

func (g *gateway) reconcile() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checkpointUsage()
	if g.wgOK {
		if _, err := checkWireguard(g.cfg); err != nil {
			g.wgOK = false
			g.offline(err)
		}
	}
	if !g.wgOK {
		if err := initNetwork(); err != nil {
			g.offline(err)
			return
		}
		if err := checkSubnet(g.cfg.Settings.Subnet); err != nil {
			g.offline(err)
			return
		}
		if err := syncDevice(g.cfg); err != nil {
			g.offline(err)
			return
		}
		g.wgOK = true
	}
	if !g.running {
		g.beginCheckReload()
		err := loadCore(g.cfg)
		g.endCheckReload()
		if err != nil {
			g.offline(err)
			return
		}
		g.running = true
		g.retained = nil
		g.resetStreaks()
		g.setActive(reject)
		g.fault = ""
		g.schedule()
		g.lastProbe = time.Time{}
		g.lastResult = time.Time{}
		g.bumpConfirm()
		g.event("WireGuard 和 Mihomo 已就绪")
	} else {
		selected, err := current()
		if err != nil || selected != g.active {
			g.offline(errors.New("代理重启或出口状态不一致"))
			return
		}
		if err = routes(); err != nil {
			g.offline(err)
			return
		}
		target, reason := g.active, "出口切换"
		if target == direct && stale(g.lastResult, g.cfg) {
			target, reason = reject, "应急直连已到期"
		} else if !g.permitted(target) {
			reason = g.revokeReason(target)
			if target != reject && target != direct && !g.overseas(target, tcpCheck) && slices.Contains(g.cfg.Order, target) {
				g.pending = target
			}
			target = reject
			g.schedule()
		} else if g.cfg.Settings.Mainland {
			g.schedule()
		}
		if err = g.applyExit(target, reason); err != nil {
			g.offline(err)
			return
		}
	}
}
func probe(id, target string) (int, bool) {
	started := time.Now()
	var result struct{ Delay int }
	path := "/proxies/" + url.PathEscape(id) + "/delay?timeout=5000&url=" + url.QueryEscape(target) + "&expected=200-399"
	err := core("GET", path, nil, &result)
	if err != nil {
		// A broken control channel must never count as a dead upstream.
		return 0, err == controllerStatus(http.StatusGatewayTimeout) || err == controllerStatus(http.StatusServiceUnavailable)
	}
	// Mihomo reports a delay even for 4xx/5xx. Only the URL-specific
	// history applies the expected status range.
	var info struct {
		Extra map[string]struct {
			Alive   *bool
			History []struct {
				Time  time.Time
				Delay *int
			}
		}
	}
	if result.Delay <= 0 || core("GET", "/proxies/"+url.PathEscape(id), nil, &info) != nil {
		return 0, false
	}
	entry := info.Extra[target]
	if entry.Alive == nil || len(entry.History) == 0 {
		return 0, false
	}
	last := entry.History[len(entry.History)-1]
	if last.Time.Before(started) || last.Delay == nil {
		return 0, false
	}
	if !*entry.Alive && *last.Delay == 0 {
		return 0, true
	}
	if !*entry.Alive || *last.Delay != result.Delay {
		return 0, false
	}
	return result.Delay, true
}

type sample struct {
	delay int
	known bool
}

// One proxy gets one vote per round. Inconclusive controller responses
// must never turn a set of failed requests into permission to go direct.
func probeTargets(id string, targets []string, check func(string, string) (int, bool)) sample {
	known := len(targets) > 0
	for _, target := range targets {
		delay, ok := check(id, target)
		if ok && delay > 0 {
			return sample{delay, true}
		}
		known = known && ok
	}
	return sample{0, known}
}

func (g *gateway) testNodes(ids []string, targets []string, rev, path uint64) map[string]sample {
	results := map[string]sample{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for _, id := range ids {
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			result := g.checkDelay(id, rev, path, targets)
			mu.Lock()
			results[id] = result
			mu.Unlock()
		}()
	}
	wg.Wait()
	return results
}
func (g *gateway) run() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	maintenance := time.NewTicker(4 * time.Second)
	defer maintenance.Stop()
	g.reconcile()
	g.checkFeeds()
	g.background()
	for {
		select {
		case <-maintenance.C:
			g.reconcile()
			g.checkFeeds()
		case <-tick.C:
			g.background()
			go g.round(false)
		case <-g.trigger:
			g.mu.Lock()
			running := g.running
			g.mu.Unlock()
			if !running {
				g.reconcile()
			} else {
				go g.round(true)
			}
		}
	}
}
