package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/metacubex/mihomo/common/convert"
	"github.com/metacubex/mihomo/common/yaml"
	mihomolog "github.com/metacubex/mihomo/log"
)

func publicIP(a netip.Addr) bool {
	a = a.Unmap()
	if !a.Is4() || !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, s := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "198.18.0.0/15", "240.0.0.0/4"} {
		if netip.MustParsePrefix(s).Contains(a) {
			return false
		}
	}
	return true
}
func publicURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.EqualFold(u.Hostname(), "localhost") {
		return nil, errors.New("请使用公网 HTTPS 地址")
	}
	if ip, e := netip.ParseAddr(u.Hostname()); e == nil && !publicIP(ip) {
		return nil, errors.New("不支持内网地址")
	}
	return u, nil
}
func publicDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
	if err != nil {
		return nil, err
	}
	for _, a := range ips {
		if !publicIP(a) {
			continue
		}
		conn, e := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp4", net.JoinHostPort(a.String(), port))
		if e == nil {
			return conn, nil
		}
	}
	return nil, errors.New("无可访问的公网地址")
}

var downloader = http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{DialContext: publicDial, MaxResponseHeaderBytes: 64 << 10},
	CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 4 {
			return errors.New("重定向次数过多")
		}
		_, err := publicURL(r.URL.String())
		return err
	},
}

const feedLimit = 8 << 20

func init() {
	// Mihomo may include an entire credential-bearing URI in a conversion warning.
	mihomolog.SetLevel(mihomolog.SILENT)
}

func fetchSubscription(ctx context.Context, raw string, limit int) ([]byte, http.Header, error) {
	if _, err := publicURL(raw); err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, nil, errors.New("订阅地址无效")
	}
	req.Header.Set("User-Agent", "mihomo/1.19.36")
	resp, err := downloader.Do(req)
	if err != nil {
		return nil, nil, errors.New("下载失败，请检查地址、证书和网络")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("订阅服务返回 HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil || len(b) > limit {
		return nil, nil, errors.New("订阅未完整下载或总量超过 8 MiB")
	}
	return b, resp.Header, nil
}

func readFeed(f Feed, content []byte) (Feed, int, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var headers http.Header
	if !f.local() {
		var err error
		content, headers, err = fetchSubscription(ctx, f.URL, feedLimit)
		if err != nil {
			return f, 0, 0, err
		}
	}
	nodes, skipped, renamed, err := parseNodesDetailed(ctx, f.ID, content)
	if err != nil {
		return f, 0, 0, err
	}
	f.Nodes = nodes
	f.Error = ""
	f.Attempt = now()
	f.Updated = f.Attempt
	f.Remaining, f.Expires = parseUserinfo(headers.Get("Subscription-Userinfo"))
	return f, skipped, renamed, nil
}

func parseUserinfoNumber(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, n >= 0
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f >= float64(math.MaxInt64) {
		return 0, false
	}
	return int64(f), true
}

func parseUserinfo(header string) (remaining, expires int64) {
	usage := map[string]int64{}
	for _, part := range strings.Split(header, ";") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		if n, valid := parseUserinfoNumber(v); valid {
			usage[strings.ToLower(strings.TrimSpace(k))] = n
		}
	}
	remaining = -1
	expires = usage["expire"]
	if total, ok := usage["total"]; ok && total > 0 {
		used := usage["upload"]
		if used >= total {
			remaining = 0
		} else {
			rem := total - used
			if dl := usage["download"]; dl >= rem {
				remaining = 0
			} else {
				remaining = rem - dl
			}
		}
	}
	return remaining, expires
}

// Only read proxy data. Never execute a remote config, its scripts or file paths.
type subscription struct {
	Proxies   []map[string]any `yaml:"proxies"`
	Providers map[string]struct {
		Type    string           `yaml:"type"`
		URL     string           `yaml:"url"`
		Payload []map[string]any `yaml:"payload"`
	} `yaml:"proxy-providers"`
}

// Follow Mihomo's adapter/provider.NewProxiesParser decode path, before it
// constructs live outbound connections. This lets us enforce gateway policy.
func decodeSubscription(b []byte) (subscription, error) {
	b = bytes.TrimSpace(bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf}))
	if len(b) == 0 {
		return subscription{}, errors.New("订阅返回空内容，原配置未变")
	}
	if strings.HasPrefix(http.DetectContentType(b), "text/html") {
		return subscription{}, errors.New("订阅返回了网页，请检查链接是否需要登录或已过期")
	}
	var doc subscription
	if err := yaml.Unmarshal(b, &doc); err != nil {
		nodes, err := convert.ConvertsV2Ray(b)
		if err != nil {
			return subscription{}, errors.New("Mihomo 未识别出节点，请检查是否为 Clash YAML、节点 URI 列表或 Base64 订阅")
		}
		return subscription{Proxies: nodes}, nil
	}
	if len(doc.Proxies) == 0 && len(doc.Providers) == 0 {
		return subscription{}, errors.New("订阅中没有节点或代理集合，原配置未变")
	}
	return doc, nil
}

func parseNodes(ctx context.Context, feed string, b []byte) ([]Node, error) {
	nodes, _, _, err := parseNodesDetailed(ctx, feed, b)
	return nodes, err
}

func parseNodesDetailed(ctx context.Context, feed string, b []byte) ([]Node, int, int, error) {
	doc, err := decodeSubscription(b)
	if err != nil {
		return nil, 0, 0, err
	}
	var all []Node
	var totalSkipped, totalRenamed int
	if len(doc.Proxies) > 0 {
		nodes, skipped, renamed := importNodes(feed, doc.Proxies)
		all = append(all, nodes...)
		totalSkipped += skipped
		totalRenamed += renamed
	}
	// Merge direct proxies and one level of public HTTPS/inline proxy-providers
	// using the same network restrictions and total byte budget.
	remaining := feedLimit - len(b)
	for _, name := range slices.Sorted(maps.Keys(doc.Providers)) {
		provider := doc.Providers[name]
		raw := provider.Payload
		switch provider.Type {
		case "inline":
		case "http":
			data, _, err := fetchSubscription(ctx, provider.URL, remaining)
			if err != nil {
				return nil, 0, 0, fmt.Errorf("代理集合下载失败，%w", err)
			}
			remaining -= len(data)
			child, err := decodeSubscription(data)
			if err != nil {
				return nil, 0, 0, fmt.Errorf("代理集合读取失败，%w", err)
			}
			if len(child.Proxies) == 0 {
				return nil, 0, 0, errors.New("不支持多层代理集合，请直接使用节点订阅地址")
			}
			raw = child.Proxies
		default:
			return nil, 0, 0, errors.New("仅支持使用 HTTPS 的远程代理集合与内嵌代理集合，不能读取本地文件")
		}
		nodes, skipped, renamed := importNodes(feed+"-"+urlSafeName(name), raw)
		totalSkipped += skipped
		totalRenamed += renamed
		for i := range nodes {
			nodes[i].Provider = name
		}
		all = append(all, nodes...)
	}
	if len(all) == 0 {
		return nil, 0, 0, errors.New("没有支持的公网代理节点，原配置未变")
	}
	return all, totalSkipped, totalRenamed, nil
}

func importNodes(feed string, proxies []map[string]any) ([]Node, int, int) {
	seen := map[string]bool{}
	var nodes []Node
	var skipped, renamed int
	for _, p := range proxies {
		typ, _ := p["type"].(string)
		if !slices.Contains([]string{"ss", "ssr", "vmess", "vless", "trojan", "hysteria", "hysteria2", "tuic", "socks5", "http", "anytls", "snell"}, typ) {
			skipped++
			continue
		}
		name, _ := p["name"].(string)
		name = strings.TrimSpace(name)
		host, _ := p["server"].(string)
		host = strings.TrimSpace(host)
		if name == "" && host != "" {
			name = fmt.Sprintf("%s:%v", host, p["port"])
		}
		// Skip info placeholders, private IPs, IPv6 literals, and malformed entries
		// instead of rejecting an entire subscription.
		if name == "" || host == "" || strings.ContainsAny(host, "/\\: \n\r\t@") || len(name) > 256 {
			skipped++
			continue
		}
		if a, e := netip.ParseAddr(host); e == nil && !publicIP(a) {
			skipped++
			continue
		}
		if plugin, _ := p["plugin"].(string); plugin != "" && !slices.Contains([]string{"obfs", "v2ray-plugin", "shadow-tls", "restls"}, plugin) {
			skipped++
			continue
		}
		original := name
		if seen[name] {
			base := name
			for n := 2; ; n++ {
				candidate := fmt.Sprintf("%s #%d", base, n)
				if !seen[candidate] {
					name = candidate
					renamed++
					break
				}
			}
		}
		seen[name] = true
		clean := object{}
		for _, field := range strings.Fields("type server port ports uuid password username cipher alterId udp udp-over-tcp plugin plugin-opts network ws-opts grpc-opts http-opts h2-opts xhttp-opts reality-opts tls servername sni alpn client-fingerprint fingerprint skip-cert-verify flow encryption obfs obfs-password obfs-param protocol protocol-param up down auth-str auth token congestion-controller udp-relay-mode reduce-rtt fast-open version psk packet-encoding packet-addr xudp disable-sni") {
			if v, ok := p[field]; ok {
				clean[field] = v
			}
		}
		if typ == "hysteria" && clean["auth-str"] == nil && p["auth_str"] != nil {
			clean["auth-str"] = p["auth_str"]
		}
		id := feed + "-" + urlSafeName(name)
		clean["name"] = id
		clean["routing-mark"] = 7101
		clean["ip-version"] = "ipv4"
		nodes = append(nodes, Node{ID: id, Name: name, OriginalName: original, Proxy: clean})
	}
	return nodes, skipped, renamed
}
func urlSafeName(name string) string { return fmt.Sprintf("%x", name) }

// YAML integers become float64 in JSON-backed snapshots after a restart.
// Compare the actual core wire representation to avoid restarting healthy flows.
func sameConnection(a, b Node) bool {
	if a.ID != b.ID {
		return false
	}
	left, e1 := json.Marshal(a.Proxy)
	right, e2 := json.Marshal(b.Proxy)
	return e1 == nil && e2 == nil && bytes.Equal(left, right)
}
func sameNodes(a, b []Node) bool {
	left, e1 := json.Marshal(a)
	right, e2 := json.Marshal(b)
	return e1 == nil && e2 == nil && bytes.Equal(left, right)
}

// File sources persist their imported nodes, never the uploaded document.
func (f Feed) local() bool { return f.URL == "" }
func (f Feed) nextUpdate() int64 {
	if f.local() || f.Hours == 0 {
		return 0
	}
	return f.Attempt + int64(f.Hours)*3600
}

func (g *gateway) checkFeeds() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, f := range g.cfg.Feeds {
		if f.nextUpdate() == 0 || g.fetching[f.ID] || now() < f.nextUpdate() {
			continue
		}
		go g.refreshFrom(Feed{ID: f.ID}, nil, true)
	}
}

func (g *gateway) refresh(input Feed, content []byte) error {
	return g.refreshFrom(input, content, false)
}

func (g *gateway) refreshFrom(input Feed, content []byte, auto bool) error {
	id := input.ID
	g.mu.Lock()
	f := Feed{ID: id}
	index := -1
	if id == "" {
		f.ID = token(8)
	} else {
		index = slices.IndexFunc(g.cfg.Feeds, func(x Feed) bool { return x.ID == id })
		if index < 0 {
			g.mu.Unlock()
			return errors.New("订阅已删除")
		}
		f = g.cfg.Feeds[index]
		// A queued download may outlive a schedule edit or a restore.
		if auto && content == nil && (f.nextUpdate() == 0 || now() < f.nextUpdate()) {
			g.mu.Unlock()
			return nil
		}
		if f.local() != (content != nil) {
			g.mu.Unlock()
			return errors.New("来源类型不匹配，请为文件重新上传，或为在线订阅更新链接")
		}
	}
	if g.fetching[f.ID] {
		g.mu.Unlock()
		return errors.New("订阅正在更新，请稍后重试")
	}
	if input.Name != "" {
		f.Name = input.Name
	}
	if content == nil {
		if input.URL != "" {
			f.URL = strings.TrimSpace(input.URL)
		}
		if input.Hours != 0 || input.EditSchedule {
			f.Hours = input.Hours
		}
		u, err := publicURL(f.URL)
		if err != nil || f.Hours < 0 || f.Hours > 720 {
			g.mu.Unlock()
			return errors.New("请填写 HTTPS 地址和 0–720 小时周期，0 表示手动更新")
		}
		if f.Name == "" {
			f.Name = u.Hostname()
		}
		if index >= 0 && input.EditSchedule && f.URL == g.cfg.Feeds[index].URL {
			defer g.mu.Unlock()
			c := g.cfg.clone()
			c.Feeds[index] = f
			return g.save(c)
		}
	}
	g.fetching[f.ID] = true
	g.mu.Unlock()
	updated, skipped, renamed, err := readFeed(f, content)
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.fetching, f.ID)
	c := g.cfg.clone()
	idx := slices.IndexFunc(c.Feeds, func(x Feed) bool { return x.ID == f.ID })
	if id != "" && idx < 0 {
		return errors.New("该来源已被删除，忽略导入结果")
	}
	prevErr := ""
	var prevNodes []Node
	if idx >= 0 {
		prevErr = g.cfg.Feeds[idx].Error
		prevNodes = g.cfg.Feeds[idx].Nodes
	}
	contentChanged := false
	if err == nil {
		var added []string
		if idx < 0 {
			idx = len(c.Feeds)
			c.Feeds = append(c.Feeds, updated)
		} else {
			reconcileNodes(f.ID, prevNodes, updated.Nodes)
			updated.Pending = c.Feeds[idx].Pending
			var pending []pendingNode
			added, pending = additions(c.Feeds[idx], updated, c.Filters)
			updated.Pending = append(slices.Clone(updated.Pending), pending...)
			c.Feeds[idx] = updated
		}
		changes := feedChanges(prevNodes, updated.Nodes, c.Order, added, g.active)
		c.Feeds[idx].Changes = changes
		contentChanged = len(changes.Added)+len(changes.Removed)+len(changes.Changed) > 0
		if !contentChanged {
			err = g.save(c)
		} else {
			available := c.nodes()
			c.Order = slices.DeleteFunc(c.Order, func(id string) bool { _, ok := available[id]; return !ok })
			c.Order = g.insertCandidates(c, c.Order, added)
			c.Feeds[idx].Pending = slices.DeleteFunc(updated.Pending, func(p pendingNode) bool { _, ok := available[p.ID]; return !ok })
			previous := g.cfg.nodes()
			err = g.install(c)
			if err == nil {
				g.queueChanged(previous, updated.Nodes)
				if len(added) > 0 {
					g.event(fmt.Sprintf("筛选匹配 · %s · 已追加 %d 个候选", f.Name, len(added)))
				}
				for _, name := range changes.Lost {
					g.event("候选已失效 · " + name)
				}
			}
		}
	}
	if err != nil {
		if idx >= 0 && idx < len(g.cfg.Feeds) {
			prev := g.cfg.clone()
			prev.Feeds[idx].Error = err.Error()
			prev.Feeds[idx].Attempt = now()
			if e := g.save(prev); e != nil {
				return e
			}
		}
		if !auto || prevErr != err.Error() {
			g.event("订阅更新失败 · " + f.Name)
		}
		return err
	}
	action := "订阅已更新"
	if f.local() {
		action = "文件已导入"
	}
	var notes []string
	if skipped > 0 {
		notes = append(notes, fmt.Sprintf("跳过 %d 条无效或内网节点", skipped))
	}
	if renamed > 0 {
		notes = append(notes, fmt.Sprintf("重名编号 %d 条", renamed))
	}
	summary := fmt.Sprintf("%s · %s · %d 个节点", action, f.Name, len(updated.Nodes))
	if len(notes) > 0 {
		summary += "（" + strings.Join(notes, "，") + "）"
	}
	if !auto || contentChanged || prevErr != "" {
		g.event(summary)
	}
	return nil
}
