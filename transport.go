package main

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	M "github.com/metacubex/sing/common/metadata"
	N "github.com/metacubex/sing/common/network"
	"github.com/metacubex/sing/protocol/socks"
	"github.com/miekg/dns"
	"github.com/pion/stun/v3"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

const diagGroup = "CNLinkCheck"

// Tests replace these to use a local proxy and controlled HTTP/3 targets.
var diagAddress = "127.0.0.1:7891"
var stunServers = []string{"stun.cloudflare.com:3478", "global.stun.twilio.com:3478", "stun.miwifi.com:3478"}
var quicEndpoints = []string{"https://4.ident.me/", "https://ipv4.icanhazip.com/"}
var quicTimeout = 6 * time.Second
var lookupCheckIPv4 = lookupPublicIPv4
var quicTLSConfig *tls.Config
var dohTLSConfig *tls.Config

func selectCheck(id string) error {
	if err := core("PUT", "/proxies/"+diagGroup, object{"name": id}, nil); err != nil {
		return err
	}
	var status struct{ Now string }
	if err := core("GET", "/proxies/"+diagGroup, nil, &status); err != nil || status.Now != id {
		return errors.New("检测节点未生效")
	}
	return nil
}

func tcpIP() (string, error) {
	failure := errNoIP
	proxy, _ := url.Parse("http://" + diagAddress)
	tr := &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}
	for _, endpoint := range []string{"https://api.ipify.org", "https://4.ident.me"} {
		req, _ := http.NewRequest("GET", endpoint, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		ip, err := readIP(tr, req.WithContext(ctx))
		cancel()
		if err == nil {
			return ip, nil
		}
		if err == errService {
			failure = err
		}
	}
	return "", failure
}
func readIP(tr http.RoundTripper, req *http.Request) (string, error) {
	res, err := tr.RoundTrip(req)
	if err != nil {
		return "", errNoIP
	}
	defer res.Body.Close()
	return parseIPResponse(res)
}

func parseIPResponse(res *http.Response) (string, error) {
	if res.StatusCode != http.StatusOK {
		return "", errService
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 80))
	if err != nil {
		return "", errService
	}
	raw := strings.TrimSpace(string(b))
	ip, err := netip.ParseAddr(raw)
	if err != nil || !publicIP(ip) {
		return "", errService
	}
	return ip.Unmap().String(), nil
}

// Only the local SOCKS relay may carry the UDP payload. The gateway resolves
// fixed diagnostic host names, never client DNS questions, for this socket.
func relay(ctx context.Context, server string) (net.Conn, error) {
	client := socks.NewClient(N.SystemDialer, M.ParseSocksaddr(diagAddress), socks.Version5, "", "")
	c, err := client.DialContext(ctx, "udp", M.ParseSocksaddr(server))
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	c.SetDeadline(deadline)
	return c, nil
}
func stunIP() string {
	for _, server := range stunServers {
		ip := stunBinding(server)
		if ip != "" {
			return ip
		}
	}
	return ""
}
func stunBinding(server string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	host, port, err := net.SplitHostPort(server)
	if err != nil {
		return ""
	}
	hostIP, err := lookupCheckIPv4(ctx, host)
	if err != nil {
		return ""
	}
	c, err := relay(ctx, net.JoinHostPort(hostIP.String(), port))
	if err != nil {
		return ""
	}
	defer c.Close()
	msg, err := stun.Build(stun.TransactionID, stun.BindingRequest)
	if err != nil {
		return ""
	}
	if _, err = c.Write(msg.Raw); err != nil {
		return ""
	}
	b := make([]byte, 2048)
	n, err := c.Read(b)
	if err != nil {
		return ""
	}
	var response stun.Message
	if stun.Decode(b[:n], &response) != nil || response.TransactionID != msg.TransactionID || response.Type != stun.BindingSuccess {
		return ""
	}
	var rawIP net.IP
	var mapped stun.XORMappedAddress
	if mapped.GetFrom(&response) == nil {
		rawIP = mapped.IP
	} else {
		var legacy stun.MappedAddress
		if legacy.GetFrom(&response) != nil {
			return ""
		}
		rawIP = legacy.IP
	}
	ip, ok := netip.AddrFromSlice(rawIP)
	if !ok || !publicIP(ip) {
		return ""
	}
	return ip.Unmap().String()
}
func lookupPublicIPv4(ctx context.Context, host string) (netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if publicIP(ip) {
			return ip, nil
		}
		return netip.Addr{}, errNoIP
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
	if err != nil {
		return netip.Addr{}, errNoIP
	}
	for _, ip := range ips {
		ip = ip.Unmap()
		if publicIP(ip) {
			return ip, nil
		}
	}
	return netip.Addr{}, errNoIP
}

func quicIP() (string, error) {
	failure := errNoIP
	for _, endpoint := range quicEndpoints {
		ip, _, err := quicQuery(endpoint)
		if err == nil {
			return ip, nil
		}
		if err == errService {
			failure = err
		}
	}
	return "", failure
}

func quicQuery(endpoint string) (string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), quicTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return "", "", errNoIP
	}
	hostIP, err := lookupCheckIPv4(ctx, req.URL.Hostname())
	if err != nil {
		return "", "", errNoIP
	}
	port := uint16(443)
	if p := req.URL.Port(); p != "" {
		n, convErr := strconv.ParseUint(p, 10, 16)
		if convErr != nil || n == 0 {
			return "", "", errNoIP
		}
		port = uint16(n)
	}
	addr := net.UDPAddrFromAddrPort(netip.AddrPortFrom(hostIP, port))
	conn, err := relay(ctx, addr.String())
	if err != nil {
		return "", "", errNoIP
	}
	defer conn.Close()
	packetConn, ok := conn.(net.PacketConn)
	if !ok {
		return "", "", errNoIP
	}
	tr := &http3.Transport{
		TLSClientConfig: quicTLSConfig,
		Dial: func(ctx context.Context, _ string, tc *tls.Config, qc *quic.Config) (*quic.Conn, error) {
			qc.DisablePathMTUDiscovery = true
			return quic.DialEarly(ctx, packetConn, addr, tc, qc)
		},
	}
	defer tr.Close()
	return readQUICIP(tr, req)
}

func readQUICIP(tr http.RoundTripper, req *http.Request) (string, string, error) {
	res, err := tr.RoundTrip(req)
	if err != nil {
		return "", "", errNoIP
	}
	defer res.Body.Close()
	if res.ProtoMajor != 3 {
		return "", res.Proto, errService
	}
	ip, err := parseIPResponse(res)
	return ip, res.Proto, err
}

func defaultDNS() []string {
	return []string{"https://dns.alidns.com/dns-query", "https://doh.pub/dns-query"}
}

var dnsHost = regexp.MustCompile(`(?i)^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?\.?$`)

func dnsEndpoint(raw string) (*url.URL, error) {
	if !strings.Contains(raw, "://") {
		raw = "udp://" + raw
	}
	u, err := url.Parse(raw)
	bad := errors.New("请填写公网 DNS 地址，支持 IP、udp://、tls:// 或 https://，不含代理参数")
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "#|\r\n\t ") {
		return nil, bad
	}
	// Mihomo discards query strings and interprets fragments as routing
	// options. Test and save only addresses it will use unchanged.
	if u.RawQuery != "" || u.ForceQuery || strings.HasSuffix(u.Host, ":") {
		return nil, bad
	}
	if port := u.Port(); port != "" {
		p, err := strconv.ParseUint(port, 10, 16)
		if err != nil || p == 0 {
			return nil, bad
		}
	}
	host := u.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		if !ip.Is4() || !publicIP(ip) {
			return nil, bad
		}
	} else if len(host) > 254 || !dnsHost.MatchString(host) {
		return nil, bad
	}
	switch u.Scheme {
	case "udp", "tls":
		if u.Path != "" {
			return nil, bad
		}
	case "https":
	default:
		return nil, bad
	}
	return u, nil
}
func validateDNS(servers []string) error {
	if len(servers) == 0 {
		return errors.New("请至少保留一个 DNS")
	}
	for _, raw := range servers {
		if _, err := dnsEndpoint(raw); err != nil {
			return err
		}
	}
	return nil
}
func (g *gateway) testDNS(raw string) error {
	u, err := dnsEndpoint(raw)
	if err != nil {
		return err
	}
	g.inspectMu.Lock()
	defer g.inspectMu.Unlock()
	g.mu.Lock()
	id, rev, ready := g.active, g.revision, g.running && g.permitted(g.active)
	g.mu.Unlock()
	if !ready || id == "" || id == reject || id == direct {
		return errors.New("需要一个正在使用的代理节点")
	}
	defer selectCheck(reject)
	if err := selectCheck(id); err != nil {
		return errCoreCheck
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	var query dns.Msg
	query.SetQuestion("www.baidu.com.", dns.TypeA)
	wire, err := query.Pack()
	if err != nil {
		return err
	}
	data, err := exchangeDNS(ctx, u, wire)
	var answer dns.Msg
	if err != nil || answer.Unpack(data) != nil || answer.Id != query.Id || !answer.Response || answer.Rcode != dns.RcodeSuccess || len(answer.Answer) == 0 {
		return errors.New("通过当前节点解析失败，请检查地址和协议支持")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if id != g.active || rev != g.revision {
		return errors.New("出口已变化，请重试")
	}
	return nil
}
func exchangeDNS(ctx context.Context, u *url.URL, wire []byte) ([]byte, error) {
	if u.Scheme == "https" {
		var query dns.Msg
		if err := query.Unpack(wire); err != nil {
			return nil, err
		}
		id := query.Id
		query.Id = 0
		packed, err := query.Pack()
		if err != nil {
			return nil, err
		}
		requestURL := *u
		requestURL.RawQuery = "dns=" + base64.RawURLEncoding.EncodeToString(packed)
		proxy, _ := url.Parse("http://" + diagAddress)
		tr := &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true, TLSClientConfig: dohTLSConfig}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/dns-message")
		req.Header.Set("User-Agent", "")
		res, err := tr.RoundTrip(req)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return nil, errors.New("DoH 服务错误")
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, 65536))
		if err != nil {
			return nil, err
		}
		var answer dns.Msg
		if err := answer.Unpack(body); err != nil {
			return nil, err
		}
		if answer.Id != 0 || len(answer.Question) != 1 || len(query.Question) != 1 || answer.Question[0] != query.Question[0] {
			return nil, errors.New("DoH 服务错误")
		}
		answer.Id = id
		return answer.Pack()
	}
	port := u.Port()
	if port == "" {
		port = "53"
		if u.Scheme == "tls" {
			port = "853"
		}
	}
	target := net.JoinHostPort(u.Hostname(), port)
	if u.Scheme == "udp" {
		c, err := relay(ctx, target)
		if err != nil {
			return nil, err
		}
		defer c.Close()
		if _, err = c.Write(wire); err != nil {
			return nil, err
		}
		b := make([]byte, 65536)
		n, err := c.Read(b)
		if err != nil {
			return nil, err
		}
		return b[:n], nil
	}
	client := socks.NewClient(N.SystemDialer, M.ParseSocksaddr(diagAddress), socks.Version5, "", "")
	c, err := client.DialContext(ctx, "tcp", M.ParseSocksaddr(target))
	if err != nil {
		return nil, err
	}
	defer c.Close()
	deadline, _ := ctx.Deadline()
	c.SetDeadline(deadline)
	tc := tls.Client(c, &tls.Config{ServerName: u.Hostname()})
	if _, err = tc.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(wire))), wire...)); err != nil {
		return nil, err
	}
	var size uint16
	if err = binary.Read(tc, binary.BigEndian, &size); err != nil {
		return nil, err
	}
	b := make([]byte, size)
	_, err = io.ReadFull(tc, b)
	return b, err
}
