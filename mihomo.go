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
	for _, f := range c.Feeds {
		for _, n := range f.Nodes {
			proxies = append(proxies, n.Proxy)
			if slices.Contains(c.Order, n.ID) {
				names = append(names, n.ID)
			}
		}
	}
	if c.Settings.AllowDirect {
		proxies = append(proxies, object{"name": direct, "type": "direct", "routing-mark": 7102, "ip-version": "ipv4"})
		names = append(names, direct)
	}
	return json.Marshal(object{
		"mixed-port": 7890, "allow-lan": false, "ipv6": false, "mode": "rule", "log-level": "silent",
		"external-controller": "127.0.0.1:9090", "secret": c.Secret, "profile": object{"store-selected": false},
		"tun": object{"enable": true, "device": "cn-tun", "stack": "gvisor", "auto-route": false, "auto-detect-interface": false, "mtu": 1380, "dns-hijack": []string{"any:53", "tcp://any:53"}},
		"dns": object{"enable": true, "ipv6": false, "enhanced-mode": "redir-host",
			"nameserver":              []string{"https://1.1.1.1/dns-query#" + group, "https://223.5.5.5/dns-query#" + group},
			"proxy-server-nameserver": []string{"https://1.1.1.1/dns-query", "https://223.5.5.5/dns-query"}},
		"proxies": proxies, "proxy-groups": []object{{"name": group, "type": "select", "proxies": names, "empty-fallback": reject}},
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
	g.running = false
	g.active = reject
	g.fault = "网关未就绪，正在重试"
	g.revision++
}
func (g *gateway) apply(target string) error {
	prev := g.active
	if target != prev {
		if err := gate(reject); err != nil {
			return err
		}
		if err := selectNode(target, target == reject || target == direct || prev == direct); err != nil {
			return err
		}
	}
	if err := gate(target); err != nil {
		return err
	}
	if target != prev {
		g.event("出口切换 · " + g.cfg.label(prev) + " → " + g.cfg.label(target))
		g.active = target
	}
	return nil
}
func (g *gateway) reconcile() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.wgOK {
		if err := initNetwork(g.cfg.Settings.AllowICMP); err != nil {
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
		if err := loadCore(g.cfg); err != nil {
			g.offline(err)
			return
		}
		g.running = true
		g.active = reject
		g.fault = ""
		g.health = map[string]Health{}
		g.lastProbe = time.Time{}
		g.lastResult = time.Time{}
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
		target := g.active
		if stale(g.lastResult, g.cfg) {
			target = reject
		}
		if err = g.apply(target); err != nil {
			g.offline(err)
			return
		}
	}
}
func probe(id, target string) (int, bool) {
	var result struct{ Delay int }
	path := "/proxies/" + url.PathEscape(id) + "/delay?timeout=5000&url=" + url.QueryEscape(target) + "&expected=200-399"
	err := core("GET", path, nil, &result)
	if err != nil {
		// A broken control channel must never count as a dead upstream.
		return 0, err == controllerStatus(http.StatusGatewayTimeout) || err == controllerStatus(http.StatusServiceUnavailable)
	}
	return max(result.Delay, 1), true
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

func testNodes(ids []string, targets []string) map[string]sample {
	results := map[string]sample{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for _, id := range ids {
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			result := probeTargets(id, targets, probe)
			mu.Lock()
			results[id] = result
			mu.Unlock()
		}()
	}
	wg.Wait()
	return results
}
func (g *gateway) round(force bool) {
	g.mu.Lock()
	if !g.running || g.probing || len(g.cfg.Order) == 0 || (!force && time.Since(g.lastProbe) < time.Duration(g.cfg.Settings.Interval)*time.Second) {
		g.mu.Unlock()
		return
	}
	g.probing = true
	g.lastProbe = time.Now()
	rev, ids, targets := g.revision, slices.Clone(g.cfg.Order), g.cfg.Settings.Probes
	g.mu.Unlock()
	// Do not wait for hundreds of slower backups to finish before bringing
	// the first healthy proxy online. Direct access requires a complete round.
	for start := 0; start < len(ids); start += 8 {
		end := min(start+8, len(ids))
		results := testNodes(ids[start:end], targets)
		g.mu.Lock()
		if rev != g.revision {
			g.probing = false
			g.mu.Unlock()
			g.schedule()
			return
		}
		for id, r := range results {
			g.health[id] = g.health[id].sample(r.delay, r.known)
		}
		complete := end == len(ids)
		next := g.batchTarget(complete)
		// Partial results must never extend an emergency direct authorization.
		if complete || (next != direct && next != reject) {
			g.lastResult = time.Now()
		}
		if next != g.active {
			if err := g.apply(next); err != nil {
				g.offline(err)
				g.probing = false
				g.mu.Unlock()
				return
			}
		}
		if complete {
			g.probing = false
		}
		g.mu.Unlock()
	}
}
func (g *gateway) run() {
	tick := time.NewTicker(4 * time.Second)
	defer tick.Stop()
	for {
		g.reconcile()
		go g.round(false)
		g.checkFeeds()
		g.checkPending()
		select {
		case <-tick.C:
		case <-g.trigger:
			go g.round(true)
		}
	}
}
