package main

import (
	"fmt"
	"time"
)

type Diagnosis struct {
	Key, Status, Title, Message string
}

func elapsed(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d 秒", max(0, int(d/time.Second)))
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d 小时", int(d/time.Hour))
	}
	return fmt.Sprintf("%d 天", int(d/(24*time.Hour)))
}

func (g *gateway) diagnose() object {
	g.mu.Lock()
	c, id, rev, path := g.cfg, g.active, g.revision, g.diagnostic.path
	ready := g.running && id != reject && id != direct && id != "" && g.permitted(id)
	g.mu.Unlock()
	checks := []Diagnosis{
		{"wireguard", "error", "WireGuard 接口", "接口不可用或配置不符，请检查网关服务"},
		{"handshake", "unknown", "客户端握手", "未读取到客户端状态"},
		{"proxy", "error", "代理内核", "控制器不可用或实际出口不符"},
		{"connectivity", "unknown", "HTTPS 连通性", "需要一个正在使用的代理节点"},
		{"exit", "unknown", "TCP 出口", "需要一个正在使用的代理节点"},
		{"dns", "unknown", "业务 DNS", "需要一个正在使用的代理节点"},
	}
	report := object{"Checks": checks}
	dev, err := checkWireguard(c)
	if err == nil {
		checks[0].Status, checks[0].Message = "ok", "接口、地址、端口、公钥和客户端配置一致"
		last := time.Time{}
		for _, p := range dev.Peers {
			if p.LastHandshakeTime.After(last) {
				last = p.LastHandshakeTime
			}
		}
		switch {
		case len(dev.Peers) == 0:
			checks[1].Message = "还没有启用的客户端"
		case last.IsZero():
			checks[1].Status, checks[1].Message = "warning", "尚未握手，请检查客户端和公网 UDP 端口"
		default:
			checks[1].Status, checks[1].Message = "ok", "最近一次握手在 "+elapsed(time.Since(last))+"前"
			if time.Since(last) > 3*time.Minute {
				checks[1].Status = "warning"
			}
		}
	}
	actual, err := current()
	if err != nil || actual != id {
		return report
	}
	checks[2].Status, checks[2].Message = "ok", "当前出口与代理内核一致 · "+c.label(id)
	if !ready {
		return report
	}
	result := g.checkDelay(id, rev, path, c.Settings.Probes)
	switch {
	case !result.known:
		checks[3].Message = unknownHealth
	case result.delay == 0:
		checks[3].Status, checks[3].Message = "error", "检测网址均未通过，请检查节点或检测网址"
	default:
		checks[3].Status, checks[3].Message = "ok", fmt.Sprintf("代理访问检测网址成功，延迟 %d ms", result.delay)
	}
	// Use the ordinary exit check so newly discovered overseas addresses
	// immediately lose permission. Never select an alternative here.
	g.mu.Lock()
	valid := g.liveLocked(id, rev) && g.permitted(id)
	g.mu.Unlock()
	if valid {
		err = g.inspect(id, tcpCheck, rev)
		g.mu.Lock()
		d := g.details(id)[tcpCheck]
		valid = g.liveLocked(id, rev) && g.permitted(id)
		g.mu.Unlock()
		if err != nil {
			checks[4].Status, checks[4].Message = "warning", err.Error()
		} else {
			checks[4].Status, checks[4].Message = "ok", d.IP+" · "+d.Region
		}
	}
	if valid {
		var response struct {
			Status *int
			Answer []struct{ Type int }
		}
		checks[5].Status, checks[5].Message = "error", "代理内核未能解析 www.baidu.com，请检查业务 DNS"
		if core("GET", "/dns/query?name=www.baidu.com&type=A", nil, &response) == nil && response.Status != nil && *response.Status == 0 {
			for _, answer := range response.Answer {
				if answer.Type == 1 {
					checks[5].Status, checks[5].Message = "ok", "代理内核可解析 www.baidu.com，结果可能来自缓存"
					break
				}
			}
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.liveLocked(id, rev) || !g.permitted(id) {
		for i := 2; i < len(checks); i++ {
			checks[i].Status, checks[i].Message = "unknown", "诊断期间出口或配置已变化，请重试"
		}
	}
	return report
}
