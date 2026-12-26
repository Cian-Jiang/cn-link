package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/bcrypt"
)

//go:embed web/dist
var assets embed.FS

type attemptBucket struct {
	count  int
	window time.Time
}

type server struct {
	g        *gateway
	auth     sync.Mutex
	sessions map[string]time.Time
	attempts map[string]attemptBucket
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

func (s *server) valid(r *http.Request) bool {
	s.auth.Lock()
	defer s.auth.Unlock()
	cookie, err := r.Cookie("cnlink")
	return err == nil && time.Now().Before(s.sessions[cookie.Value])
}
func (s *server) account(w http.ResponseWriter, r *http.Request, op string, a Action) error {
	secure := r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
	if op == "logout" {
		s.auth.Lock()
		defer s.auth.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "cnlink", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: secure})
		if c, err := r.Cookie("cnlink"); err == nil {
			delete(s.sessions, c.Value)
		}
		return nil
	}
	ip := clientIP(r)
	s.auth.Lock()
	if s.attempts == nil {
		s.attempts = map[string]attemptBucket{}
	}
	b := s.attempts[ip]
	if time.Since(b.window) > time.Minute {
		b = attemptBucket{window: time.Now()}
	}
	if b.count >= 10 {
		s.auth.Unlock()
		return errors.New("尝试过多，请稍后重试")
	}
	s.auth.Unlock()

	g := s.g
	g.mu.Lock()
	hash := g.cfg.Password
	g.mu.Unlock()
	password := a.Password
	if op == "password" {
		password = a.Old
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(password)) != nil {
		s.auth.Lock()
		if len(s.attempts) >= 4096 {
			for k, v := range s.attempts {
				if time.Since(v.window) > time.Minute {
					delete(s.attempts, k)
				}
			}
		}
		cur := s.attempts[ip]
		if time.Since(cur.window) > time.Minute {
			cur = attemptBucket{window: time.Now()}
		}
		cur.count++
		if len(s.attempts) < 4096 || cur.count > 1 {
			s.attempts[ip] = cur
		}
		s.auth.Unlock()
		return errors.New("管理员密码不正确")
	}
	if op == "password" {
		if len(a.Password) < 10 || len(a.Password) > 72 {
			return errors.New("新密码需为 10–72 字节")
		}
		newHash, err := bcrypt.GenerateFromPassword([]byte(a.Password), bcrypt.DefaultCost)
		if err != nil {
			return err
		}
		g.mu.Lock()
		c := g.cfg.clone()
		c.Password = newHash
		err = g.save(c)
		g.mu.Unlock()
		if err != nil {
			return err
		}
	}
	s.auth.Lock()
	defer s.auth.Unlock()
	delete(s.attempts, ip)
	if op == "password" {
		clear(s.sessions)
	}
	for k, t := range s.sessions {
		if time.Now().After(t) {
			delete(s.sessions, k)
		}
	}
	id := token(32)
	s.sessions[id] = time.Now().Add(12 * time.Hour)
	http.SetCookie(w, &http.Cookie{Name: "cnlink", Value: id, Path: "/", MaxAge: 43200, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: secure})
	return nil
}

func (g *gateway) status() object {
	g.mu.Lock()
	defer g.mu.Unlock()
	c := g.cfg
	ps, ok := peers(c)
	feeds := []object{}
	for _, f := range c.Feeds {
		nodes := []object{}
		for _, n := range f.Nodes {
			nodes = append(nodes, object{
				"ID": n.ID, "Name": n.display(), "Original": n.Name, "Provider": n.Provider,
				"Type": n.Proxy["type"], "UDP": n.Proxy["udp"],
				"Health": g.health[n.ID], "Checks": g.details(n.ID),
			})
		}
		feeds = append(feeds, object{
			"ID": f.ID, "Name": f.Name, "Local": f.local(), "Nodes": nodes,
			"Updated": f.Updated, "Next": f.nextUpdate(), "Hours": f.Hours,
			"Remaining": f.Remaining, "Expires": f.Expires, "Pending": len(f.Pending),
			"Error": f.Error, "Fetching": g.fetching[f.ID],
		})
	}
	return object{
		"Geo": g.geo.info(), "UDPBlocked": g.udpBlocked,
		"DefaultDNS": defaultDNS(), "DefaultProbes": defaultProbes(), "WebAccess": webAccess(),
		"Settings": c.Settings, "Peers": ps, "Feeds": feeds,
		"Filters":   append([]NodeFilter{}, c.Filters...),
		"Order":     append([]string{}, c.Order...),
		"Events":    append([]Event{}, g.events...),
		"WireGuard": ok && g.wgOK, "Running": g.running, "Active": g.active, "Fault": g.fault,
		"Probing": g.probing || g.bulkRunning || g.restoring,
	}
}

func (g *gateway) measure(ids []string, rev uint64) error {
	g.mu.Lock()
	if !g.running || g.revision != rev {
		g.mu.Unlock()
		return errInspectInterrupted
	}
	targets, path := g.cfg.Settings.Probes, g.diagnostic.path
	generations := make(map[string]uint64, len(ids))
	for _, id := range ids {
		generations[id] = g.delayGeneration(id)
	}
	g.mu.Unlock()
	results := g.testNodes(ids, targets, rev)
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.running || path != g.diagnostic.path || !slices.Equal(targets, g.cfg.Settings.Probes) {
		return errInspectInterrupted
	}
	unknown := false
	for id, r := range results {
		if generations[id] != g.delayGeneration(id) {
			continue
		}
		h := g.health[id].attempt(r.delay, r.known)
		g.recordDelay(id, h)
		if !r.known {
			unknown = true
		}
	}
	if unknown {
		return errors.New("代理内核无法确认部分节点的连通性")
	}
	return nil
}

// A diagnostic request targets exactly one URL through one imported node.
// It never changes policy, the active selector, or automatic health streaks.
func (g *gateway) testTarget(id, raw string) (string, error) {
	target := strings.TrimSpace(raw)
	if _, err := publicURL(target); err != nil {
		return "", errors.New("请填写公网 HTTPS 地址")
	}
	g.mu.Lock()
	_, exists := g.cfg.nodes()[id]
	ready, rev := g.running, g.revision
	g.mu.Unlock()
	if !exists {
		return "", errors.New("请选择已导入的节点")
	}
	if !ready {
		return "", errors.New("代理内核尚未就绪")
	}
	delay, known := probe(id, target)
	g.mu.Lock()
	defer g.mu.Unlock()
	if rev != g.revision {
		return "", errors.New("节点配置已变化，请重试")
	}
	if !known {
		return "", errors.New("无法确认检测结果，请检查代理内核")
	}
	if delay == 0 {
		return "", errors.New("连接失败或超时")
	}
	return fmt.Sprintf("%d ms", delay), nil
}

func (g *gateway) exitIP() (string, error) {
	g.mu.Lock()
	active, rev := g.active, g.revision
	g.mu.Unlock()
	if active == "" || active == reject {
		return "", errors.New("当前出口已阻断")
	}
	proxy, _ := url.Parse("http://127.0.0.1:7890")
	client := http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}}
	endpoints := []string{"https://4.ipw.cn", "https://api-ipv4.ip.sb/ip", "https://api.ipify.org"}
	var ip netip.Addr
	found := false
	for _, endpoint := range endpoints {
		resp, err := client.Get(endpoint)
		if err != nil {
			continue
		}
		b, readErr := io.ReadAll(io.LimitReader(resp.Body, 80))
		resp.Body.Close()
		if readErr != nil || resp.StatusCode != http.StatusOK {
			continue
		}
		if parsed, parseErr := netip.ParseAddr(strings.TrimSpace(string(b))); parseErr == nil {
			ip = parsed
			found = true
			break
		}
	}
	if !found {
		return "", errors.New("出口检测失败，请稍后重试")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if rev != g.revision || active != g.active {
		return "", errors.New("出口刚刚变化，请重试")
	}
	return ip.String(), nil
}
func (g *gateway) config(id string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, p := range g.cfg.Peers {
		if p.ID == id {
			return exportPeer(g.cfg, p)
		}
	}
	return "", errors.New("找不到客户端")
}
func (s *server) upload(w http.ResponseWriter, r *http.Request) error {
	// Bound the multipart envelope as well as the actual document. Keep files in
	// memory, so untrusted names are never used as paths on the gateway.
	const requestLimit = feedLimit + (64 << 10)
	r.Body = http.MaxBytesReader(w, r.Body, requestLimit)
	if err := r.ParseMultipartForm(requestLimit); err != nil {
		return errors.New("无法读取上传内容，请选择不超过 8 MiB 的订阅文件")
	}
	defer r.MultipartForm.RemoveAll()
	files := r.MultipartForm.File["File"]
	if len(files) != 1 {
		return errors.New("请选择一个订阅文件")
	}
	h := files[0]
	if h.Size == 0 {
		return errors.New("文件为空，请选择有节点的配置文件")
	}
	if h.Size > feedLimit {
		return errors.New("文件不能超过 8 MiB")
	}
	f, err := h.Open()
	if err != nil {
		return errors.New("无法打开上传文件")
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return errors.New("文件读取失败，原配置未变")
	}
	name := strings.TrimSpace(r.PostForm.Get("Name"))
	id := r.PostForm.Get("ID")
	if name == "" && id == "" {
		name = filepath.Base(strings.ReplaceAll(h.Filename, "\\", "/"))
	}
	return s.g.refresh(Feed{ID: id, Name: name}, data)
}

func (s *server) api(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	op := strings.TrimPrefix(r.URL.Path, "/api/")
	if op != "login" && !s.valid(r) {
		w.WriteHeader(401)
		return
	}
	if r.Method == "GET" && op == "state" {
		json.NewEncoder(w).Encode(s.g.status())
		return
	}
	if r.Method != "POST" || r.Header.Get("X-CN-Link") != "1" || (op != "upload" && r.Header.Get("Content-Type") != "application/json") {
		w.WriteHeader(http.StatusForbidden)
		json.NewEncoder(w).Encode(object{"Error": "请求被拒绝"})
		return
	}
	if op != "login" && op != "logout" && op != "components" && op != "config" {
		if u := updateState(); u.Online && u.AppUpdating {
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(object{"Error": "CN-Link 正在升级，请稍后再操作"})
			return
		}
	}
	var a Action
	if op != "upload" {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&a); err != nil {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(object{"Error": "请求格式无效，请检查填写内容"})
			return
		}
	}
	var err error
	var value string
	switch op {
	case "login", "logout", "password":
		err = s.account(w, r, op, a)
		if err == nil && op == "login" && r.TLS != nil {
			confirmPublicLogin()
		}
	case "web-prepare", "web-apply":
		err = requestWebAccess(op, a.ID, a.Settings)
	case "web-autorenew":
		err = requestWebAutoRenew(a.ID == "on")
	case "upload":
		err = s.upload(w, r)
	case "feed":
		err = s.g.refresh(Feed{ID: a.ID, Name: strings.TrimSpace(a.Name), URL: a.URL, Hours: a.Hours, EditSchedule: a.EditSchedule}, nil)
	case "config":
		value, err = s.g.config(a.ID)
	case "test-target":
		value, err = s.g.testTarget(a.ID, a.URL)
	case "test":
		var failed []string
		value, failed, err = s.g.diagnostics(a.Order, a.Items)
		if err == nil {
			json.NewEncoder(w).Encode(object{"Value": value, "FailedItems": failed})
			return
		}
	case "clear-results":
		err = s.g.clearResults(a.Order, a.Items)
	case "geo-check", "geo-update":
		value, err = s.g.geoAction(op == "geo-update")
	case "dns-test":
		err = s.g.testDNS(a.URL)
	case "dns-flush":
		err = core("POST", "/cache/dns/flush", nil, nil)
	case "exit":
		value, err = s.g.exitIP()
	case "components":
		json.NewEncoder(w).Encode(components())
		return
	case "maintenance":
		err = queueUpdate(a.ID, a.Name)
	case "retry":
		s.g.schedule()
	default:
		err = s.g.change(op, a)
	}
	if err != nil {
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(object{"Error": err.Error()})
		return
	}
	json.NewEncoder(w).Encode(object{"Value": value})
}
func handler(g *gateway) http.Handler {
	s := &server{g: g, sessions: map[string]time.Time{}, attempts: map[string]attemptBucket{}}
	content, _ := fs.Sub(assets, "web/dist")
	mux := http.NewServeMux()
	mux.HandleFunc("/api/", s.api)
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("gateway") == "1" {
			g.mu.Lock()
			ready := g.running && g.wgOK
			g.mu.Unlock()
			if !ready || mihomoVersion() == "" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if _, err := current(); err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		w.WriteHeader(200)
	})
	mux.Handle("/", http.FileServer(http.FS(content)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; object-src 'none'; base-uri 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" && strings.HasPrefix(r.URL.Path, "/api/") {
			w.WriteHeader(403)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
func main() {
	syscall.Umask(0077)
	for _, dir := range []string{"data", "core"} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			log.Fatal(err)
		}
	}
	g, err := openGateway("data/gateway.db")
	if err != nil {
		log.Fatal(err)
	}
	defer g.db.Close()
	if err = bootstrap(g.cfg); err != nil {
		log.Fatal(err)
	}
	go g.run()
	srv := http.Server{Addr: ":8080", Handler: handler(g), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	if host := os.Getenv("WEB_PUBLIC_IP"); host != "" {
		srv.Addr = "127.0.0.1:8080"
		go func() { log.Fatal(srv.ListenAndServe()) }()
		log.Fatal(publicHTTPS(host, os.Getenv("WEB_PORT"), srv.Handler))
	}
	log.Fatal(srv.ListenAndServe())
}
