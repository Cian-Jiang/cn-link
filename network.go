package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

func command(input, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(input)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w %s", name, err, out)
	}
	return nil
}
func ip(args ...string) error { return command("", "ip", args...) }
func nft(script string) error { return command(script+"\n", "nft", "-f", "-") }

// This table lives in the container namespace. Install it as one transaction,
// before bringing up WireGuard. Membership expires even if the manager dies.
func firewall() string {
	return `
add table inet cnlink
delete table inet cnlink
table inet cnlink {
 set gateway4 { type ipv4_addr; }
 set udp_if { type ifname; flags timeout; }
 set open_if { type ifname; flags timeout; }
 set permitted { type mark; flags timeout; }
 set private4 { type ipv4_addr; flags interval; elements = { 0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.0.0.0/24, 192.168.0.0/16, 198.18.0.0/15, 224.0.0.0/3 } }
 chain input {
  type filter hook input priority -10; policy accept;
  iifname "wg0" ip daddr @gateway4 meta l4proto icmp icmp type echo-request accept
  iifname "wg0" drop
 }
 chain forward {
  type filter hook forward priority -10; policy drop;
  meta nfproto ipv6 drop
  iifname "wg0" oifname "cn-tun" iifname @open_if ip daddr 198.18.0.2 meta l4proto { udp, tcp } th dport 53 accept
  iifname "wg0" ip daddr @private4 drop
  iifname "wg0" oifname "cn-tun" iifname @open_if meta l4proto tcp accept
  iifname "wg0" oifname "cn-tun" iifname @open_if udp dport 53 accept
  iifname "wg0" oifname "cn-tun" iifname @udp_if meta l4proto udp accept
  iifname "cn-tun" oifname "wg0" oifname @open_if udp sport 53 accept
  iifname "cn-tun" oifname "wg0" oifname @udp_if meta l4proto udp accept
  iifname "cn-tun" oifname "wg0" oifname @open_if meta l4proto tcp accept
 }
 chain output {
  type filter hook output priority -10; policy accept;
  meta mark { 7101, 7102 } ip daddr @private4 drop
  meta mark { 7101, 7102 } meta nfproto ipv6 drop
  meta mark 7102 meta mark != @permitted drop
 }
}
`
}

func gate(target string) error { return forwardGate(target, false) }
func forwardGate(target string, blocked bool) error {
	s := "flush set inet cnlink open_if\nflush set inet cnlink permitted\nflush set inet cnlink udp_if\n"
	if target != "" && target != reject {
		s += "add element inet cnlink open_if { \"wg0\" timeout 15s }\n"
		if !blocked {
			s += "add element inet cnlink udp_if { \"wg0\" timeout 15s }\n"
		}
		if target == direct {
			s += "add element inet cnlink permitted { 7102 timeout 15s }\n"
		}
	}
	return nft(s)
}
func routes() error {
	if _, err := net.InterfaceByName("cn-tun"); err != nil {
		return err
	}
	return ip("-4", "route", "replace", "default", "dev", "cn-tun", "table", "177")
}
func initNetwork() error {
	if err := nft(firewall()); err != nil {
		return err
	}
	if _, err := net.InterfaceByName("wg0"); err != nil {
		if err = ip("link", "add", "wg0", "type", "wireguard"); err != nil {
			return err
		}
	}
	if err := ip("link", "set", "wg0", "mtu", "1380", "up"); err != nil {
		return err
	}
	for _, priority := range []string{"177", "178"} {
		_ = ip("-4", "rule", "del", "pref", priority)
	}
	if err := ip("-4", "rule", "add", "iif", "wg0", "pref", "178", "prohibit"); err != nil {
		return err
	}
	return ip("-4", "rule", "add", "iif", "wg0", "pref", "177", "lookup", "177")
}
func addr(subnet string, suffix int) string {
	return subnet[:strings.LastIndex(subnet, ".")+1] + strconv.Itoa(suffix)
}
func validateSettings(s Settings) error {
	if s.Host != "" && (strings.ContainsAny(s.Host, "\r\n/: \t#") || len(s.Host) > 253) {
		return errors.New("请填写公网 IPv4 或域名，不含协议或端口")
	}
	prefix, err := netip.ParsePrefix(s.Subnet)
	if err != nil || !prefix.Addr().Is4() || !prefix.Addr().IsPrivate() || prefix.Bits() != 24 || prefix.Masked() != prefix {
		return errors.New("隧道网段需为私有 IPv4 /24 网络，例如 10.77.0.0/24")
	}
	if s.Port < 1 || s.Port > 65535 {
		return errors.New("UDP 端口应为 1–65535")
	}
	if s.Interval < 1 {
		return errors.New("请填写正数检测间隔")
	}
	if len(s.Probes) == 0 {
		return errors.New("请至少保留一个 HTTPS 检测网址")
	}
	for i, target := range s.Probes {
		if _, err := publicURL(target); err != nil {
			return fmt.Errorf("第 %d 个检测目标需为公网 HTTPS 地址", i+1)
		}
	}
	return nil
}
func syncDevice(c Config) error {
	cl, err := wgctrl.New()
	if err != nil {
		return err
	}
	defer cl.Close()
	dev, err := cl.Device("wg0")
	if err != nil {
		return err
	}
	iface, err := net.InterfaceByName("wg0")
	if err != nil {
		return err
	}
	current, err := iface.Addrs()
	if err != nil {
		return err
	}
	if err := nft("flush set inet cnlink gateway4\nadd element inet cnlink gateway4 { " + addr(c.Settings.Subnet, 1) + " }"); err != nil {
		return err
	}
	want := addr(c.Settings.Subnet, 1) + "/24"
	for _, a := range current {
		if a.String() == want || !strings.Contains(a.String(), ".") {
			continue
		}
		if err = ip("-4", "addr", "del", a.String(), "dev", "wg0"); err != nil {
			return err
		}
	}
	if !slices.ContainsFunc(current, func(a net.Addr) bool { return a.String() == want }) {
		if err = ip("-4", "addr", "add", want, "dev", "wg0"); err != nil {
			return err
		}
	}
	cfg, desired, err := wireguardConfig(c)
	if err != nil {
		return err
	}
	for _, p := range dev.Peers {
		if _, ok := desired[p.PublicKey]; !ok {
			cfg.Peers = append(cfg.Peers, wgtypes.PeerConfig{PublicKey: p.PublicKey, Remove: true})
		}
	}
	for pub, a := range desired {
		_, n, _ := net.ParseCIDR(a + "/32")
		cfg.Peers = append(cfg.Peers, wgtypes.PeerConfig{PublicKey: pub, PresharedKey: &wgtypes.Key{}, ReplaceAllowedIPs: true, AllowedIPs: []net.IPNet{*n}})
	}
	if err = cl.ConfigureDevice("wg0", cfg); err != nil {
		return err
	}
	_, err = checkWireguard(c)
	return err
}

func wireguardConfig(c Config) (wgtypes.Config, map[wgtypes.Key]string, error) {
	k, err := wgtypes.ParseKey(c.ServerKey)
	if err != nil {
		return wgtypes.Config{}, nil, err
	}
	port := 51820
	cfg := wgtypes.Config{PrivateKey: &k, ListenPort: &port}
	desired := map[wgtypes.Key]string{}
	for _, p := range c.Peers {
		if !p.Enabled {
			continue
		}
		pk, err := wgtypes.ParseKey(p.Key)
		if err != nil {
			return wgtypes.Config{}, nil, err
		}
		desired[pk.PublicKey()] = addr(c.Settings.Subnet, p.Address)
	}
	return cfg, desired, nil
}

var checkWireguard = readWireguard

func readWireguard(c Config) (*wgtypes.Device, error) {
	iface, err := net.InterfaceByName("wg0")
	if err != nil {
		return nil, err
	}
	addresses, err := iface.Addrs()
	if err != nil {
		return nil, err
	}
	cl, err := wgctrl.New()
	if err != nil {
		return nil, err
	}
	defer cl.Close()
	dev, err := cl.Device("wg0")
	if err != nil {
		return nil, err
	}
	return dev, validateWireguard(c, iface, addresses, dev)
}

func validateWireguard(c Config, iface *net.Interface, addresses []net.Addr, dev *wgtypes.Device) error {
	if iface.Flags&net.FlagUp == 0 || iface.MTU != 1380 {
		return errors.New("WireGuard 接口状态或 MTU 不一致")
	}
	want := addr(c.Settings.Subnet, 1) + "/24"
	found := false
	for _, a := range addresses {
		if prefix, err := netip.ParsePrefix(a.String()); err == nil && prefix.Addr().Is4() {
			if a.String() != want {
				return errors.New("WireGuard 地址不一致")
			}
			found = true
		}
	}
	if !found {
		return errors.New("缺少 WireGuard 地址")
	}
	cfg, desired, err := wireguardConfig(c)
	if err != nil {
		return err
	}
	if dev.PublicKey != cfg.PrivateKey.PublicKey() || dev.ListenPort != *cfg.ListenPort {
		return errors.New("WireGuard 公钥或监听端口不一致")
	}
	if len(dev.Peers) != len(desired) {
		return errors.New("WireGuard 客户端数量不一致")
	}
	for _, p := range dev.Peers {
		if len(p.AllowedIPs) != 1 || p.AllowedIPs[0].String() != desired[p.PublicKey]+"/32" || p.PresharedKey != (wgtypes.Key{}) {
			return errors.New("WireGuard 客户端密钥或地址不一致")
		}
	}
	return nil
}
func exportPeer(c Config, p Peer) (string, error) {
	if c.Settings.Host == "" {
		return "", errors.New("请先在 VPN 页面设置 VPS 公网地址")
	}
	k, err := wgtypes.ParseKey(c.ServerKey)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`[Interface]
PrivateKey = %s
Address = %s/32
DNS = 198.18.0.2
MTU = 1380

[Peer]
PublicKey = %s
Endpoint = %s:%d
AllowedIPs = 0.0.0.0/0
PersistentKeepalive = 25
`, p.Key, addr(c.Settings.Subnet, p.Address), k.PublicKey(), c.Settings.Host, c.Settings.Port), nil
}

type PeerView struct {
	ID, Name, IP      string
	Enabled           bool
	Handshake, RX, TX int64
}

func peers(c Config) ([]PeerView, bool) {
	stats := map[string]wgtypes.Peer{}
	ok := false
	dev, err := checkWireguard(c)
	if dev != nil {
		ok = err == nil
		for _, p := range dev.Peers {
			stats[p.PublicKey.String()] = p
		}
	}
	out := []PeerView{}
	for _, p := range c.Peers {
		k, _ := wgtypes.ParseKey(p.Key)
		s := stats[k.PublicKey().String()]
		out = append(out, PeerView{p.ID, p.Name, addr(c.Settings.Subnet, p.Address), p.Enabled, max(0, s.LastHandshakeTime.Unix()), s.ReceiveBytes, s.TransmitBytes})
	}
	return out, ok
}

func checkSubnet(subnet string) error {
	prefix, err := netip.ParsePrefix(subnet)
	if err != nil {
		return err
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return err
	}
	for _, i := range ifaces {
		if i.Name == "wg0" {
			continue
		}
		as, err := i.Addrs()
		if err != nil {
			return err
		}
		for _, a := range as {
			if p, e := netip.ParsePrefix(a.String()); e == nil && prefix.Overlaps(p) {
				return errors.New("隧道网段与容器网络重叠")
			}
		}
	}
	return nil
}
