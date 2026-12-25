package main

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type webPlan struct {
	IP          string
	Port        int
	Fingerprint string
	Renew       bool
}

type updateStatus struct {
	WebSupported, WebChanging, WebFailed, WebAutoRenew                                      bool
	WebMessage                                                                              string
	WebPlan                                                                                 *webPlan
	Online, Busy, Failed, AppUpdating                                                       bool
	Message, Latest, AppLatest, AppCurrent, KernelPackage, KernelInstalled, KernelCandidate string
	Checked                                                                                 int64
}

func updateState() updateStatus {
	var s updateStatus
	const file = "/updates/status/state.json"
	data, err := os.ReadFile(file)
	if err != nil || json.Unmarshal(data, &s) != nil {
		return updateStatus{}
	}
	info, err := os.Stat(file)
	s.Online = err == nil && time.Since(info.ModTime()) < 20*time.Second
	entries, err := os.ReadDir("/updates/requests")
	s.Busy = s.Busy || len(entries) > 0
	s.Online = s.Online && err == nil
	return s
}

func mihomoVersion() string {
	var v struct{ Version string }
	if core("GET", "/version", nil, &v) != nil || v.Version == "" {
		return ""
	}
	return "v" + strings.TrimPrefix(v.Version, "v")
}

func components() object {
	read := func(path string) string { b, _ := os.ReadFile(path); return strings.TrimSpace(string(b)) }
	packages := []string{}
	for _, block := range strings.Split(read("/lib/apk/db/installed"), "\n\n") {
		var name, version string
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "P:") {
				name = line[2:]
			}
			if strings.HasPrefix(line, "V:") {
				version = line[2:]
			}
		}
		if name == "nftables" || name == "iproute2" || name == "ca-certificates" {
			packages = append(packages, name+" "+version)
		}
	}
	return object{"AppVersion": os.Getenv("CN_LINK_VERSION"), "Update": updateState(), "Mihomo": mihomoVersion(), "Linux": read("/proc/sys/kernel/osrelease"), "WireGuard": read("/sys/module/wireguard/version"), "Alpine": read("/etc/alpine-release"), "Packages": packages}
}

var updateMu sync.Mutex

func queueUpdate(action, target string) error {
	updateMu.Lock()
	defer updateMu.Unlock()
	s := updateState()
	if !s.Online {
		return errors.New("宿主机更新助手未连接")
	}
	if s.Busy {
		return errors.New("已有更新任务正在执行")
	}
	switch action {
	case "check", "packages":
	case "cn-link":
		if target == "" || target != s.AppLatest || s.AppCurrent == "" || s.AppCurrent != os.Getenv("CN_LINK_VERSION") || s.AppCurrent == target {
			return errors.New("请重新检查 CN-Link 版本")
		}
	case "mihomo":
		if target == "" || target != s.Latest {
			return errors.New("请重新检查 Mihomo 版本")
		}
	case "kernel":
		if s.KernelPackage == "" || target == "" || target != s.KernelCandidate || target == s.KernelInstalled {
			return errors.New("请先检查可用内核更新")
		}
	default:
		return errors.New("不支持此更新操作")
	}
	if err := os.Mkdir("/updates/requests/"+action, 0700); err != nil {
		return errors.New("无法提交任务，请检查更新助手")
	}
	return nil
}

func certInfo() (int64, string) {
	if os.Getenv("WEB_PUBLIC_IP") == "" {
		return 0, ""
	}
	raw, err := os.ReadFile("/run/cn-link-tls/server.crt")
	if err != nil {
		return 0, ""
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return 0, ""
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return 0, ""
	}
	sum := sha256.Sum256(cert.Raw)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return cert.NotAfter.Unix(), strings.Join(parts, ":")
}

func webAccess() object {
	u := updateState()
	port, _ := strconv.Atoi(os.Getenv("WEB_PORT"))
	if port == 0 {
		port = 8080
	}
	expires, fp := certInfo()
	return object{"IP": os.Getenv("WEB_PUBLIC_IP"), "Port": port, "Available": u.Online && u.WebSupported,
		"Busy": u.Busy, "Changing": u.WebChanging, "Plan": u.WebPlan, "Message": u.WebMessage, "Failed": u.WebFailed,
		"CertExpires": expires, "CertFingerprint": fp, "AutoRenew": u.WebAutoRenew}
}

func requestWebAccess(op, mode string, settings Settings) error {
	updateMu.Lock()
	defer updateMu.Unlock()
	s := updateState()
	if !s.Online || !s.WebSupported {
		return errors.New("请先启用支持后台访问设置的宿主机助手")
	}
	if s.Busy {
		return errors.New("已有维护任务正在执行")
	}
	ip := strings.TrimSpace(settings.Host)
	if ip != "" {
		addr, err := netip.ParseAddr(ip)
		if err != nil || !addr.Is4() || !publicIP(addr) {
			return errors.New("请填写公网 IPv4 地址，不含协议和端口")
		}
	}
	if settings.Port < 1 || settings.Port > 65535 {
		return errors.New("管理端口应为 1–65535")
	}
	port := strconv.Itoa(settings.Port)
	currentPort := os.Getenv("WEB_PORT")
	if currentPort == "" {
		currentPort = "8080"
	}
	renew := mode == "renew"
	if renew {
		if ip == "" || ip != os.Getenv("WEB_PUBLIC_IP") || port != currentPort {
			return errors.New("仅可为当前公网 HTTPS 入口续签证书")
		}
		if op == "web-apply" && (s.WebPlan == nil || !s.WebPlan.Renew || s.WebPlan.IP != ip || s.WebPlan.Port != settings.Port) {
			return errors.New("请重新预览续签后的证书指纹")
		}
		action := "web-renew-prepare"
		if op == "web-apply" {
			action = "web-renew-apply"
		}
		if err := os.Mkdir("/updates/requests/"+action+"-"+ip+"-"+port, 0700); err != nil {
			return errors.New("无法提交续签请求，请检查助手")
		}
		return nil
	}
	if ip == os.Getenv("WEB_PUBLIC_IP") && port == currentPort {
		return errors.New("管理入口未改变")
	}
	if op == "web-apply" && (s.WebPlan == nil || s.WebPlan.Renew || s.WebPlan.IP != ip || s.WebPlan.Port != settings.Port) {
		return errors.New("请重新预览管理入口")
	}
	if err := os.Mkdir("/updates/requests/"+op+"-"+ip+"-"+port, 0700); err != nil {
		return errors.New("无法提交入口设置，请检查助手")
	}
	return nil
}

func requestWebAutoRenew(enabled bool) error {
	updateMu.Lock()
	defer updateMu.Unlock()
	s := updateState()
	if !s.Online || !s.WebSupported {
		return errors.New("请先启用支持后台访问设置的宿主机助手")
	}
	if s.Busy {
		return errors.New("已有维护任务正在执行")
	}
	flag := "0"
	if enabled {
		flag = "1"
	}
	if err := os.Mkdir("/updates/requests/web-autorenew-"+flag, 0700); err != nil {
		return errors.New("无法更新自动续签设置，请检查助手")
	}
	return nil
}

// Only a successful login served by the requested TLS listener proves that
// the new public endpoint can be reached.
func confirmPublicLogin() {
	s := updateState()
	currentPort := os.Getenv("WEB_PORT")
	if currentPort == "" {
		currentPort = "8080"
	}
	if s.WebChanging && s.WebPlan != nil && s.WebPlan.IP != "" && s.WebPlan.IP == os.Getenv("WEB_PUBLIC_IP") && strconv.Itoa(s.WebPlan.Port) == currentPort {
		_ = os.Mkdir("/updates/requests/web-login", 0700)
	}
}
