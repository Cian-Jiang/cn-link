package main

import (
	"encoding/json"
	"errors"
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
}

type updateStatus struct {
	WebSupported, WebChanging, WebFailed                                                    bool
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

func webAccess() object {
	u := updateState()
	port, _ := strconv.Atoi(os.Getenv("WEB_PORT"))
	if port == 0 {
		port = 8080
	}
	return object{"IP": os.Getenv("WEB_PUBLIC_IP"), "Port": port, "Available": u.Online && u.WebSupported,
		"Busy": u.Busy, "Changing": u.WebChanging, "Plan": u.WebPlan, "Message": u.WebMessage, "Failed": u.WebFailed}
}

func requestWebAccess(op string, settings Settings) error {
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
	if ip == os.Getenv("WEB_PUBLIC_IP") && port == os.Getenv("WEB_PORT") {
		return errors.New("管理入口未改变")
	}
	if op == "web-apply" && (s.WebPlan == nil || s.WebPlan.IP != ip || s.WebPlan.Port != settings.Port) {
		return errors.New("请重新预览管理入口")
	}
	if err := os.Mkdir("/updates/requests/"+op+"-"+ip+"-"+port, 0700); err != nil {
		return errors.New("无法提交入口设置，请检查助手")
	}
	return nil
}

// Only a successful login served by the requested TLS listener proves that
// the new public endpoint can be reached.
func confirmPublicLogin() {
	s := updateState()
	if s.WebChanging && s.WebPlan != nil && s.WebPlan.IP != "" && s.WebPlan.IP == os.Getenv("WEB_PUBLIC_IP") && strconv.Itoa(s.WebPlan.Port) == os.Getenv("WEB_PORT") {
		_ = os.Mkdir("/updates/requests/web-login", 0700)
	}
}
