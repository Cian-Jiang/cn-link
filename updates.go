package main

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"time"
)

type updateStatus struct {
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
