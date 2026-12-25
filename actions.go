package main

import (
	"errors"
	"slices"
	"strings"
	"time"
)

type Action struct {
	ID, Name, URL, Password, Old string
	Hours                        int
	Settings                     Settings
	Order                        []string
	Filter                       NodeFilter
}

func (g *gateway) install(c Config) error {
	if !g.wgOK {
		return errors.New("WireGuard 尚未就绪")
	}
	if err := loadCore(c); err != nil {
		if oldErr := loadCore(g.cfg); oldErr != nil {
			g.offline(oldErr)
		} else {
			g.active = reject
			g.schedule()
		}
		return errors.New("代理内核未能应用配置，请检查网关状态")
	}
	if err := g.save(c); err != nil {
		g.offline(err)
		return err
	}
	g.revision++
	g.active = reject
	g.health = map[string]Health{}
	g.running = true
	g.fault = ""
	g.lastResult = time.Time{}
	g.lastProbe = time.Time{}
	g.schedule()
	return nil
}

// Merge the requested IDs into the current order under the gateway lock.
// A bulk edit must not replace candidates outside the user's selection.
func candidateOrder(c Config, op string, ids []string) ([]string, error) {
	all := c.nodes()
	requested := make(map[string]bool, len(ids))
	for _, id := range ids {
		if _, ok := all[id]; !ok || requested[id] {
			return nil, errors.New("节点已变化，请刷新后重试")
		}
		requested[id] = true
	}
	switch op {
	case "add-candidates":
		for _, id := range c.Order {
			delete(requested, id)
		}
		order := slices.Clone(c.Order)
		for _, id := range ids {
			if requested[id] {
				order = append(order, id)
			}
		}
		return order, nil
	case "remove-candidates":
		return slices.DeleteFunc(slices.Clone(c.Order), func(id string) bool { return requested[id] }), nil
	default:
		if len(ids) != len(c.Order) || slices.ContainsFunc(c.Order, func(id string) bool { return !requested[id] }) {
			return nil, errors.New("候选列表已变化，请按最新列表重新排序")
		}
		return ids, nil
	}
}

func (g *gateway) change(op string, a Action) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	c := g.cfg.clone()
	switch op {
	case "save-filter", "pause-filter", "resume-filter", "delete-filter":
		return g.editFilter(c, op, a)
	case "order", "add-candidates", "remove-candidates":
		next, err := candidateOrder(c, op, a.Order)
		if err != nil {
			return err
		}
		if slices.Equal(c.Order, next) {
			return nil
		}
		c.Order = next
		if op == "add-candidates" {
			// If the user takes ownership of a pending node, a later manual removal wins.
			for i, f := range c.Feeds {
				if len(f.Pending) > 0 {
					c.Feeds[i].Pending = slices.DeleteFunc(slices.Clone(f.Pending), func(p pendingNode) bool { return slices.Contains(next, p.ID) })
				}
			}
		}
		if op == "order" {
			if err := g.save(c); err != nil {
				return err
			}
			g.revision++
			if g.running && !stale(g.lastResult, c) {
				if err := g.apply(g.batchTarget(false)); err != nil {
					g.offline(err)
					return err
				}
			}
			g.schedule()
		} else {
			// A membership edit reloads the core. Retain displayed timings, but
			// require fresh automatic checks before authorizing any traffic.
			previous := g.health
			if err := g.install(c); err != nil {
				return err
			}
			for id, h := range previous {
				g.health[id] = Health{Delay: h.Delay, Checked: h.Checked}
			}
		}
		g.event("已更新候选顺序")
		return nil
	case "remove-feed":
		i := slices.IndexFunc(c.Feeds, func(f Feed) bool { return f.ID == a.ID })
		if i < 0 {
			return errors.New("订阅不存在")
		}
		name := c.Feeds[i].Name
		c.Feeds = slices.Delete(c.Feeds, i, i+1)
		c.Filters = slices.DeleteFunc(c.Filters, func(r NodeFilter) bool { return r.Feed == a.ID })
		c.Order = slices.DeleteFunc(c.Order, func(id string) bool { return strings.HasPrefix(id, a.ID+"-") })
		if err := g.install(c); err != nil {
			return err
		}
		g.event("已删除订阅 · " + name)
		return nil
	case "vpn-settings", "policy":
		// A stale VPN edit must never overwrite a newer decision about direct access.
		if op == "vpn-settings" {
			c.Settings.Host = strings.TrimSpace(a.Settings.Host)
			c.Settings.Subnet = a.Settings.Subnet
			c.Settings.Port = a.Settings.Port
		} else {
			c.Settings.Probes = nil
			for _, raw := range a.Settings.Probes {
				target := strings.TrimSpace(raw)
				if target != "" && !slices.Contains(c.Settings.Probes, target) {
					c.Settings.Probes = append(c.Settings.Probes, target)
				}
			}
			c.Settings.Interval = a.Settings.Interval
			c.Settings.AllowDirect = a.Settings.AllowDirect
			c.Settings.AllowICMP = a.Settings.AllowICMP
		}
		if err := validateSettings(c.Settings); err != nil {
			return err
		}
		if c.Settings.Subnet != g.cfg.Settings.Subnet {
			if err := checkSubnet(c.Settings.Subnet); err != nil {
				return err
			}
			if err := syncDevice(c); err != nil {
				g.wgOK = false
				g.offline(err)
				return errors.New("应用网段失败")
			}
		}
		if c.Settings.AllowICMP != g.cfg.Settings.AllowICMP && g.wgOK {
			if err := applyFirewall(c.Settings.AllowICMP); err != nil {
				g.wgOK = false
				g.offline(err)
				return errors.New("应用 ICMP 防火墙规则失败")
			}
			if err := gate(g.active); err != nil {
				g.wgOK = false
				g.offline(err)
				return errors.New("恢复转发规则失败")
			}
		}
		if c.Settings.AllowDirect != g.cfg.Settings.AllowDirect || !slices.Equal(c.Settings.Probes, g.cfg.Settings.Probes) {
			if g.cfg.Settings.AllowDirect && !c.Settings.AllowDirect {
				// Persist revocation before retrying a failed controller. Never restore
				// the old policy just because the core was down during the edit.
				if err := gate(reject); err != nil {
					g.offline(err)
				}
				if err := g.save(c); err != nil {
					g.offline(err)
					return err
				}
				g.running = false
				g.revision++
				g.active = reject
				g.schedule()
				if !g.wgOK {
					return errors.New("已保存断网策略，等待网关恢复")
				}
			}
			if err := g.install(c); err != nil {
				return err
			}
		} else if err := g.save(c); err != nil {
			g.wgOK = false
			g.offline(err)
			return err
		}
		g.event("已更新网关设置")
		return nil
	}
	i := slices.IndexFunc(c.Peers, func(p Peer) bool { return p.ID == a.ID })
	if op != "new-peer" && i < 0 {
		return errors.New("客户端不存在")
	}
	name := strings.TrimSpace(a.Name)
	if (op == "new-peer" || op == "rename") && (name == "" || len(name) > 160) {
		return errors.New("请填写客户端名称")
	}
	switch op {
	case "new-peer":
		suffix := 2
		for ; suffix <= 254; suffix++ {
			if !slices.ContainsFunc(c.Peers, func(p Peer) bool { return p.Address == suffix }) {
				break
			}
		}
		if suffix > 254 {
			return errors.New("隧道地址已用完")
		}
		k, err := key()
		if err != nil {
			return err
		}
		c.Peers = append(c.Peers, Peer{token(8), name, k, suffix, true})
	case "rename":
		c.Peers[i].Name = name
	case "enable", "disable":
		c.Peers[i].Enabled = op == "enable"
	case "rotate":
		k, err := key()
		if err != nil {
			return err
		}
		c.Peers[i].Key = k
	case "remove-peer":
		c.Peers = slices.Delete(c.Peers, i, i+1)
	default:
		return errors.New("操作不存在")
	}
	if err := syncDevice(c); err != nil {
		g.wgOK = false
		g.offline(err)
		return errors.New("客户端变更未生效")
	}
	if err := g.save(c); err != nil {
		g.wgOK = false
		g.offline(err)
		return err
	}
	g.wgOK = true
	g.event("已更新 WireGuard 客户端")
	return nil
}
