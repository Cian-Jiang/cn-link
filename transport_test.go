package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/pion/stun/v3"
	"github.com/quic-go/quic-go/http3"
)

func TestDoHGetMatchesMihomo(t *testing.T) {
	var query dns.Msg
	query.SetQuestion("www.baidu.com.", dns.TypeA)
	if query.Id == 0 {
		query.Id = 42
	}
	wire, err := query.Pack()
	if err != nil {
		t.Fatal(err)
	}

	var sawGET, sawPOST atomic.Bool
	var decoded []byte
	var accept, userAgent, method string
	var bodyLen int64
	doh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		accept = r.Header.Get("Accept")
		userAgent = r.Header.Get("User-Agent")
		body, _ := io.ReadAll(r.Body)
		bodyLen = int64(len(body))
		if r.Method == http.MethodPost {
			sawPOST.Store(true)
			http.Error(w, "post rejected", http.StatusMethodNotAllowed)
			return
		}
		if r.Method != http.MethodGet || r.URL.Query().Get("dns") == "" || len(body) != 0 {
			http.Error(w, "want GET dns=", http.StatusBadRequest)
			return
		}
		raw, err := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("dns"))
		if err != nil {
			http.Error(w, "bad dns", http.StatusBadRequest)
			return
		}
		decoded = raw
		var incoming dns.Msg
		if incoming.Unpack(raw) != nil || incoming.Id != 0 || incoming.Question[0].Name != query.Question[0].Name {
			http.Error(w, "query mismatch", http.StatusBadRequest)
			return
		}
		sawGET.Store(true)
		answer := incoming
		answer.Response = true
		answer.Rcode = dns.RcodeSuccess
		answer.Answer = []dns.RR{&dns.A{
			Hdr: dns.RR_Header{Name: query.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
			A:   net.ParseIP("1.1.1.1").To4(),
		}}
		packed, err := answer.Pack()
		if err != nil {
			http.Error(w, "pack", 500)
			return
		}
		w.Header().Set("Content-Type", "application/dns-message")
		w.Write(packed)
	}))
	defer doh.Close()

	proxyAddr, connects := startCONNECTProxy(t)
	restore := stubCheckEnv(t, proxyAddr, "", nil)
	defer restore()
	dohTLSConfig = &tls.Config{InsecureSkipVerify: true}

	u, err := url.Parse(doh.URL + "/dns-query")
	if err != nil {
		t.Fatal(err)
	}
	if u.RawQuery != "" {
		t.Fatal("stored DoH URL must stay free of query strings")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	data, err := exchangeDNS(ctx, u, wire)
	if err != nil {
		t.Fatal(err)
	}
	var answer dns.Msg
	if answer.Unpack(data) != nil || answer.Id != query.Id || !answer.Response || answer.Rcode != dns.RcodeSuccess || len(answer.Answer) == 0 {
		t.Fatalf("invalid restored answer: %+v", answer)
	}
	if !sawGET.Load() || sawPOST.Load() || method != http.MethodGet || bodyLen != 0 {
		t.Fatalf("DoH request was not GET: method=%s body=%d post=%v", method, bodyLen, sawPOST.Load())
	}
	if accept != "application/dns-message" {
		t.Fatalf("Accept = %q", accept)
	}
	if userAgent != "" {
		t.Fatalf("User-Agent = %q", userAgent)
	}
	if connects.Load() == 0 {
		t.Fatal("DoH request did not use the selected proxy")
	}
	var sent dns.Msg
	if sent.Unpack(decoded) != nil || sent.Id != 0 {
		t.Fatal("decoded dns param is not the ID 0 query")
	}
	if _, err := dnsEndpoint("https://dns.example.org/dns-query?dns=abc"); err == nil {
		t.Fatal("user DoH URL query string was accepted")
	}
	if _, err := dnsEndpoint("https://dns.example.org/dns-query#x"); err == nil {
		t.Fatal("user DoH URL fragment was accepted")
	}
}

func TestDoHFailuresStayOnProxy(t *testing.T) {
	before := defaultDNS()
	var query dns.Msg
	query.SetQuestion("www.baidu.com.", dns.TypeA)
	wire, err := query.Pack()
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"status", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "no", http.StatusServiceUnavailable)
		}},
		{"mismatch", func(w http.ResponseWriter, r *http.Request) {
			raw, _ := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("dns"))
			var incoming dns.Msg
			_ = incoming.Unpack(raw)
			incoming.Response = true
			incoming.Rcode = dns.RcodeSuccess
			incoming.Id = 9
			packed, _ := incoming.Pack()
			w.Write(packed)
		}},
		{"empty", func(w http.ResponseWriter, r *http.Request) {
			raw, _ := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("dns"))
			var incoming dns.Msg
			_ = incoming.Unpack(raw)
			incoming.Response = true
			incoming.Rcode = dns.RcodeSuccess
			packed, _ := incoming.Pack()
			w.Write(packed)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int64
			doh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if r.Method != http.MethodGet {
					t.Errorf("unexpected method %s", r.Method)
				}
				tc.handler(w, r)
			}))
			defer doh.Close()
			proxyAddr, connects := startCONNECTProxy(t)
			restore := stubCheckEnv(t, proxyAddr, "", nil)
			defer restore()
			dohTLSConfig = &tls.Config{InsecureSkipVerify: true}
			u, _ := url.Parse(doh.URL + "/dns-query")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			data, err := exchangeDNS(ctx, u, wire)
			if dnsTestOK(query, data, err) {
				t.Fatal("bad DoH response was treated as success")
			}
			if hits.Load() == 0 || connects.Load() == 0 {
				t.Fatal("failure path skipped the selected proxy")
			}
		})
	}

	t.Run("proxy down", func(t *testing.T) {
		var hits atomic.Int64
		doh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(200)
		}))
		defer doh.Close()
		restore := stubCheckEnv(t, "127.0.0.1:1", "", nil)
		defer restore()
		dohTLSConfig = &tls.Config{InsecureSkipVerify: true}
		u, _ := url.Parse(doh.URL + "/dns-query")
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if _, err := exchangeDNS(ctx, u, wire); err == nil {
			t.Fatal("direct DoH succeeded after proxy failure")
		}
		if hits.Load() != 0 {
			t.Fatal("DoH fell back to a direct connection")
		}
	})

	after := defaultDNS()
	if len(before) != len(after) || before[0] != after[0] || before[1] != after[1] {
		t.Fatalf("business DNS defaults changed: %v -> %v", before, after)
	}
}

func TestQUICPrimaryBackup(t *testing.T) {
	relay := startSOCKSUDPRelay(t)
	restore := stubCheckEnv(t, "", relay.addr, func(ctx context.Context, host string) (netip.Addr, error) {
		ip, err := netip.ParseAddr(host)
		if err != nil {
			return lookupPublicIPv4(ctx, host)
		}
		return ip.Unmap(), nil
	})
	defer restore()
	quicTLSConfig = &tls.Config{InsecureSkipVerify: true}
	quicTimeout = 2 * time.Second

	t.Run("primary success skips backup", func(t *testing.T) {
		primary := startH3IP(t, "1.1.1.1\n", 200, 0)
		backup := startH3IP(t, "8.8.8.8\n", 200, 0)
		quicEndpoints = []string{primary.URL, backup.URL}
		ip, err := quicIP()
		if err != nil || ip != "1.1.1.1" {
			t.Fatalf("primary: %q %v", ip, err)
		}
		if primary.hits.Load() != 1 || backup.hits.Load() != 0 {
			t.Fatalf("hits primary=%d backup=%d", primary.hits.Load(), backup.hits.Load())
		}
		if relay.packets.Load() == 0 {
			t.Fatal("HTTP/3 query did not use the SOCKS UDP relay")
		}
	})

	t.Run("backup after primary failure", func(t *testing.T) {
		primary := startH3IP(t, "nope", 503, 0)
		backup := startH3IP(t, "8.8.8.8\n", 200, 0)
		quicEndpoints = []string{primary.URL, backup.URL}
		ip, err := quicIP()
		if err != nil || ip != "8.8.8.8" {
			t.Fatalf("backup: %q %v", ip, err)
		}
		if primary.hits.Load() == 0 || backup.hits.Load() != 1 {
			t.Fatalf("hits primary=%d backup=%d", primary.hits.Load(), backup.hits.Load())
		}
	})

	t.Run("both fail keep history", func(t *testing.T) {
		primary := startH3IP(t, "nope", 503, 0)
		backup := startH3IP(t, "127.0.0.1", 200, 0)
		quicEndpoints = []string{primary.URL, backup.URL}
		ip, err := quicIP()
		if err == nil || ip != "" {
			t.Fatalf("expected failure, got %q %v", ip, err)
		}
		if err != errNoIP && err != errService {
			t.Fatalf("failure classified as %v", err)
		}
		prior := Observation{IP: "9.9.9.9", Success: 50, Attempt: 50}
		got := prior.attempted(ip, err, 80)
		if got.IP != prior.IP || got.Success != prior.Success || got.Error == "" {
			t.Fatalf("history changed: %+v", got)
		}
		if primary.hits.Load() == 0 || backup.hits.Load() == 0 {
			t.Fatal("both endpoints should be tried once")
		}
	})

	t.Run("unknown region keeps first public IP", func(t *testing.T) {
		primary := startH3IP(t, "1.0.0.1\n", 200, 0)
		backup := startH3IP(t, "8.8.8.8\n", 200, 0)
		quicEndpoints = []string{primary.URL, backup.URL}
		ip, err := quicIP()
		if err != nil || ip != "1.0.0.1" {
			t.Fatalf("got %q %v", ip, err)
		}
		if backup.hits.Load() != 0 {
			t.Fatal("switched services after a valid public IP")
		}
		got := Observation{}.attempted(ip, err, 90)
		if got.IP != "1.0.0.1" || got.Success != 90 {
			t.Fatalf("did not keep the observed IP: %+v", got)
		}
	})
}

func TestSTUNPrimaryBackupAndIPv4Resolve(t *testing.T) {
	relay := startSOCKSUDPRelay(t)
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var req stun.Message
			if stun.Decode(buf[:n], &req) != nil {
				continue
			}
			resp, err := stun.Build(
				stun.NewTransactionIDSetter(req.TransactionID),
				stun.BindingSuccess,
				&stun.XORMappedAddress{IP: net.ParseIP("112.74.87.89"), Port: 12345},
			)
			if err == nil {
				_, _ = pc.WriteTo(resp.Raw, from)
			}
		}
	}()
	_, port, err := net.SplitHostPort(pc.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	restore := stubCheckEnv(t, "", relay.addr, func(ctx context.Context, host string) (netip.Addr, error) {
		if host == "backup.stun.test" {
			return netip.MustParseAddr("127.0.0.1"), nil
		}
		return netip.Addr{}, errNoIP
	})
	defer restore()
	stunServers = []string{"primary.stun.test:3478", "backup.stun.test:" + port}
	ip := stunIP()
	if ip != "112.74.87.89" {
		t.Fatalf("stunIP() = %q, want 112.74.87.89", ip)
	}
	if relay.packets.Load() == 0 {
		t.Fatal("STUN query did not use the SOCKS UDP relay")
	}
}

func TestQUICBackupLiveHTTP3(t *testing.T) {
	if os.Getenv("CN_LINK_LIVE_QUIC") != "1" {
		t.Skip("set CN_LINK_LIVE_QUIC=1 to contact the configured backup via a local SOCKS relay")
	}
	relay := startSOCKSUDPRelay(t)
	restore := stubCheckEnv(t, "", relay.addr, nil)
	defer restore()
	endpoint := quicEndpoints[1]
	ip, proto, err := quicQuery(endpoint)
	if err != nil || proto != "HTTP/3.0" || ip == "" || relay.packets.Load() == 0 {
		t.Fatalf("backup %s proto=%s packets=%d err=%v", endpoint, proto, relay.packets.Load(), err)
	}
	t.Logf("backup %s returned public IPv4 via %s, relay packets=%d", endpoint, proto, relay.packets.Load())
}

func dnsTestOK(query dns.Msg, data []byte, err error) bool {
	var answer dns.Msg
	return err == nil && answer.Unpack(data) == nil && answer.Id == query.Id && answer.Response && answer.Rcode == dns.RcodeSuccess && len(answer.Answer) > 0
}

func stubCheckEnv(t *testing.T, httpProxy, socksProxy string, lookup func(context.Context, string) (netip.Addr, error)) func() {
	t.Helper()
	oldAddr, oldStun, oldEndpoints, oldTimeout := diagAddress, append([]string(nil), stunServers...), append([]string(nil), quicEndpoints...), quicTimeout
	oldLookup, oldQUICTLS, oldDoHTLS := lookupCheckIPv4, quicTLSConfig, dohTLSConfig
	if httpProxy != "" {
		diagAddress = httpProxy
	}
	if socksProxy != "" {
		diagAddress = socksProxy
	}
	if lookup != nil {
		lookupCheckIPv4 = lookup
	}
	return func() {
		diagAddress = oldAddr
		stunServers = oldStun
		quicEndpoints = oldEndpoints
		quicTimeout = oldTimeout
		lookupCheckIPv4 = oldLookup
		quicTLSConfig = oldQUICTLS
		dohTLSConfig = oldDoHTLS
	}
}

func startCONNECTProxy(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	var connects atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "connect only", http.StatusMethodNotAllowed)
			return
		}
		connects.Add(1)
		dest, err := net.DialTimeout("tcp", r.Host, 3*time.Second)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			dest.Close()
			http.Error(w, "hijack", 500)
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			dest.Close()
			return
		}
		_, _ = conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() {
			_, _ = io.Copy(dest, buf)
			dest.Close()
		}()
		_, _ = io.Copy(conn, dest)
		conn.Close()
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	return u.Host, &connects
}

type h3IPServer struct {
	URL  string
	hits atomic.Int64
}

func startH3IP(t *testing.T, body string, status int, delay time.Duration) *h3IPServer {
	t.Helper()
	target := &h3IPServer{}
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http3.Server{
		TLSConfig: http3.ConfigureTLSConfig(&tls.Config{Certificates: []tls.Certificate{loopbackCert(t)}}),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			target.hits.Add(1)
			if delay > 0 {
				time.Sleep(delay)
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}),
	}
	go srv.Serve(pc)
	t.Cleanup(func() {
		_ = srv.Close()
		_ = pc.Close()
	})
	target.URL = "https://" + pc.LocalAddr().String() + "/"
	return target
}

func loopbackCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

type socksRelay struct {
	addr    string
	packets atomic.Int64
}

func startSOCKSUDPRelay(t *testing.T) *socksRelay {
	t.Helper()
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	relay := &socksRelay{addr: tcp.Addr().String()}
	go func() {
		for {
			conn, err := tcp.Accept()
			if err != nil {
				return
			}
			go relay.serveSOCKS(conn)
		}
	}()
	t.Cleanup(func() { _ = tcp.Close() })
	return relay
}

func (s *socksRelay) serveSOCKS(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(conn, hdr); err != nil || hdr[0] != 5 {
		return
	}
	methods := make([]byte, int(hdr[1]))
	if _, err := io.ReadFull(conn, methods); err != nil {
		return
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		return
	}
	req := make([]byte, 4)
	if _, err := io.ReadFull(conn, req); err != nil || req[1] != 3 {
		return
	}
	if _, err := readSOCKSAddr(conn, req[3]); err != nil {
		return
	}
	udp, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		return
	}
	defer udp.Close()
	out, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return
	}
	defer out.Close()
	port := udp.LocalAddr().(*net.UDPAddr).Port
	reply := []byte{5, 0, 0, 1, 127, 0, 0, 1, byte(port >> 8), byte(port)}
	if _, err := conn.Write(reply); err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})

	done := make(chan struct{})
	go func() {
		buf := make([]byte, 1)
		_, _ = conn.Read(buf)
		close(done)
		_ = udp.Close()
		_ = out.Close()
	}()

	var client atomic.Pointer[net.UDPAddr]
	go func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := out.ReadFromUDP(buf)
			if err != nil {
				return
			}
			remote := client.Load()
			if remote == nil {
				continue
			}
			packet := append(socksUDPHeader(from), buf[:n]...)
			_, _ = udp.WriteToUDP(packet, remote)
		}
	}()

	buf := make([]byte, 65535)
	for {
		n, from, err := udp.ReadFromUDP(buf)
		if err != nil {
			return
		}
		client.Store(from)
		dest, payload, err := parseSOCKSUDP(buf[:n])
		if err != nil {
			continue
		}
		s.packets.Add(1)
		_, _ = out.WriteToUDP(payload, dest)
		select {
		case <-done:
			return
		default:
		}
	}
}

func readSOCKSAddr(r io.Reader, atyp byte) (string, error) {
	switch atyp {
	case 1:
		b := make([]byte, 6)
		_, err := io.ReadFull(r, b)
		return "", err
	case 3:
		l := make([]byte, 1)
		if _, err := io.ReadFull(r, l); err != nil {
			return "", err
		}
		b := make([]byte, int(l[0])+2)
		_, err := io.ReadFull(r, b)
		return "", err
	case 4:
		b := make([]byte, 18)
		_, err := io.ReadFull(r, b)
		return "", err
	default:
		return "", io.ErrUnexpectedEOF
	}
}

func parseSOCKSUDP(packet []byte) (*net.UDPAddr, []byte, error) {
	if len(packet) < 4 || packet[2] != 0 {
		return nil, nil, io.ErrUnexpectedEOF
	}
	switch packet[3] {
	case 1:
		if len(packet) < 10 {
			return nil, nil, io.ErrUnexpectedEOF
		}
		ip := net.IPv4(packet[4], packet[5], packet[6], packet[7])
		port := int(binary.BigEndian.Uint16(packet[8:10]))
		return &net.UDPAddr{IP: ip, Port: port}, packet[10:], nil
	case 4:
		if len(packet) < 22 {
			return nil, nil, io.ErrUnexpectedEOF
		}
		port := int(binary.BigEndian.Uint16(packet[20:22]))
		return &net.UDPAddr{IP: net.IP(packet[4:20]), Port: port}, packet[22:], nil
	default:
		return nil, nil, io.ErrUnexpectedEOF
	}
}

func socksUDPHeader(addr *net.UDPAddr) []byte {
	if ip := addr.IP.To4(); ip != nil {
		h := []byte{0, 0, 0, 1, ip[0], ip[1], ip[2], ip[3], 0, 0}
		binary.BigEndian.PutUint16(h[8:], uint16(addr.Port))
		return h
	}
	h := make([]byte, 22)
	h[3] = 4
	copy(h[4:20], addr.IP.To16())
	binary.BigEndian.PutUint16(h[20:], uint16(addr.Port))
	return h
}
