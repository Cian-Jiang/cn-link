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
	Note                         string
	Favorite                     bool
	Settings                     Settings
	Order                        []string
	Filter                       NodeFilter
	Items                        []string
	EditSchedule                 bool
}

var installCore = loadCore

func (g *gateway) install(c Config) error {
	if !g.wgOK {
		return errors.New("WireGuard 尚未就绪")
	}
	g.pauseExit()
	before, after := g.cfg.nodes(), c.nodes()
	var invalid []string
	for id, old := range before {
		n, ok := after[id]
		if !ok || !sameConnection(old, n) {
			delete(c.Results, id)
			invalid = append(invalid, id)
		}
	}
	if !slices.Contains(c.Order, c.Last) {
		c.Last = ""
	}
	g.beginCheckReload()
	if err := installCore(c); err != nil {
		if oldErr := installCore(g.cfg); oldErr != nil {
			g.endCheckReload()
			g.offline(oldErr)
		} else {
			g.endCheckReload()
			g.setActive(reject)
			g.revision++
			g.resetStreaks()
			g.retained = nil
			g.schedule()
		}
		return errors.New("代理内核未能应用配置，请检查网关状态")
	}
	g.endCheckReload()
	if err := g.saveInstalled(c, invalid); err != nil {
		g.offline(err)
		return err
	}
	g.revision++
	g.setActive(reject)
	if g.undo != nil {
		missing := func(id string) bool { _, ok := after[id]; return !ok }
		g.undo.Order = slices.DeleteFunc(g.undo.Order, missing)
		g.undo.Added = slices.DeleteFunc(g.undo.Added, missing)
	}
	for _, id := range invalid {
		g.bumpNodeCheck(id)
		delete(g.health, id)
		delete(g.queue, id)
	}
	g.resetStreaks()
	g.retained = nil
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
	return candidateOrderWith(c, op, ids, nil)
}

func candidateOrderWith(c Config, op string, ids []string, insert func(order, added []string) []string) ([]string, error) {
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
		var toAdd []string
		for _, id := range ids {
			if requested[id] {
				toAdd = append(toAdd, id)
			}
		}
		if insert != nil {
			return insert(c.Order, toAdd), nil
		}
		return append(slices.Clone(c.Order), toAdd...), nil
	case "remove-candidates":
		return slices.DeleteFunc(slices.Clone(c.Order), func(id string) bool { return requested[id] }), nil
	default:
		if len(ids) != len(c.Order) || slices.ContainsFunc(c.Order, func(id string) bool { return !requested[id] }) {
			return nil, errors.New("候选列表已变化，请按最新列表重新排序")
		}
		return ids, nil
	}
}

// A reload closes the exit without judging it, so the line in use may resume
// afterwards. Two failures with failover on mean a round is about to drop it.
func (g *gateway) pauseExit() {
	if g.active == "" || g.active == reject {
		return
	}
	g.diagnostic.paused = g.active
	h, ok := g.health[g.active]
	if !ok || g.cfg.Settings.Failover && h.Fail >= 2 {
		return
	}
	h.State, h.Success, h.Fail = "up", 0, 0
	g.health[g.active] = h
}

func (g *gateway) resetStreaks() {
	g.recovered = nil
	for id, h := range g.health {
		h.Success, h.Fail = 0, 0
		if (g.cfg.Settings.Monitor || g.cfg.Settings.Bulk) && (h.State == "down" || h.State == "recovering") {
			h.State = "down"
		} else if h.Checked != 0 && !h.Known {
			// "up" survives an inconclusive result here, also across a second reload.
			if h.State != "up" {
				h.State = "unknown"
			}
		} else {
			h.State = ""
		}
		g.health[id] = h
	}
}

// Selecting an exit does not require a latency test. Region authorization
// still applies, and an unsuccessful selection leaves the old route intact.
func (g *gateway) use(id string) error {
	g.mu.Lock()
	if !slices.Contains(g.cfg.Order, id) {
		g.mu.Unlock()
		return errors.New("请先加入候选")
	}
	if !g.running {
		g.mu.Unlock()
		return errors.New("网关尚未就绪")
	}
	g.revision++
	rev := g.revision
	g.selecting++
	g.mu.Unlock()
	ok := g.prepare(id, rev)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.selecting--
	if g.wake {
		g.wake = false
		g.schedule()
	}
	if g.revision != rev || !g.running {
		return errors.New("网关或配置已变化，请重试")
	}
	if !ok || !g.permitted(id) {
		return errors.New("该节点没有有效的中国大陆出口，请先检测")
	}
	if err := g.applyExit(id, "手动选择出口"); err != nil {
		g.offline(err)
		return err
	}
	g.bumpConfirm()
	g.lastProbe = clock()
	g.lastRestore = g.lastProbe
	g.recovered = nil
	g.enforce()
	g.schedule()
	return nil
}

func validateExitRetry(s Settings) error {
	if s.UDPRetry < 0 {
		return errors.New("UDP 重试次数无效")
	}
	if s.UDPRetryEvery < 0 || s.UDPRetryEvery > int64((1<<63-1)/time.Second) {
		return errors.New("UDP 重试间隔无效")
	}
	if s.Mainland && s.UDPMode == "prefer" && s.OnUseUDP && s.UDPRetry >= 2 && s.UDPRetryEvery < 1 {
		return errors.New("追加 UDP 重试时请填写有效间隔")
	}
	return nil
}

func (g *gateway) change(op string, a Action) error {
	if op == "select" {
		return g.use(a.ID)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	c := g.cfg.clone()
	switch op {
	case "alias", "node-meta":
		for i, f := range c.Feeds {
			for j, n := range f.Nodes {
				if n.ID != a.ID {
					continue
				}
				c.Feeds[i].Nodes = slices.Clone(f.Nodes)
				node := &c.Feeds[i].Nodes[j]
				if op == "alias" {
					node.Alias = strings.TrimSpace(a.Name)
				} else {
					node.Note = strings.TrimSpace(a.Note)
					node.Favorite = a.Favorite
				}
				return g.save(c)
			}
		}
		return errors.New("节点已移除")
	case "save-filter", "reorder-filters", "pause-filter", "resume-filter", "delete-filter":
		return g.editFilter(c, op, a)
	case "order", "add-candidates", "remove-candidates", "undo-candidates":
		var next []string
		var undo *candidateUndo
		if op == "undo-candidates" {
			if g.undo == nil {
				return errors.New("没有可撤销的候选调整")
			}
			next = g.undoOrder(c)
		} else {
			undo = &candidateUndo{Order: c.Order}
			var err error
			next, err = candidateOrderWith(c, op, a.Order, func(order, added []string) []string {
				undo.Added = added
				return g.insertCandidates(c, order, added)
			})
			if err != nil {
				return err
			}
		}
		if slices.Equal(c.Order, next) {
			if op == "undo-candidates" {
				g.undo = nil
			}
			return nil
		}
		c.Order = next
		if op == "add-candidates" {
			// A later manual removal must win over an outstanding filter check.
			for i, f := range c.Feeds {
				if len(f.Pending) > 0 {
					c.Feeds[i].Pending = slices.DeleteFunc(slices.Clone(f.Pending), func(p pendingNode) bool { return slices.Contains(next, p.ID) })
				}
			}
		}
		if sameMembers(g.cfg.Order, next) {
			if err := g.save(c); err != nil {
				return err
			}
			g.revision++
			g.recovered = nil
			g.lastRestore = clock()
		} else if err := g.install(c); err != nil {
			return err
		}
		g.undo = undo
		if op == "undo-candidates" {
			g.event("已撤销上次候选调整")
		} else {
			g.event("已更新候选顺序")
		}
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
			a.Settings.Host, a.Settings.Port, a.Settings.Subnet = c.Settings.Host, c.Settings.Port, c.Settings.Subnet
			c.Settings = a.Settings
			if c.Settings.Mainland {
				c.Settings.AllowDirect = false
			}
			if err := validateAutomation(c.Settings); err != nil {
				return err
			}
			if err := validateDNS(c.Settings.DNS); err != nil {
				return err
			}
			c.Settings.Probes = nil
			for _, raw := range a.Settings.Probes {
				target := strings.TrimSpace(raw)
				if target != "" && !slices.Contains(c.Settings.Probes, target) {
					c.Settings.Probes = append(c.Settings.Probes, target)
				}
			}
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
		strict := c.Settings.Mainland && !g.cfg.Settings.Mainland
		reload := strict || c.Settings.AllowDirect != g.cfg.Settings.AllowDirect || !slices.Equal(c.Settings.DNS, g.cfg.Settings.DNS)
		if strict || (g.cfg.Settings.AllowDirect && !c.Settings.AllowDirect) {
			if err := gate(reject); err != nil {
				g.offline(err)
			}
			if err := g.save(c); err != nil {
				g.offline(err)
				return err
			}
			g.running = false
			g.pauseExit()
			g.setActive(reject)
			g.revision++
			g.schedule()
		}
		if reload {
			if err := g.install(c); err != nil {
				return err
			}
		} else {
			before := g.cfg.Settings
			if err := g.save(c); err != nil {
				g.offline(err)
				return err
			}
			if op == "policy" {
				g.revision++
				if before.Monitor != c.Settings.Monitor || before.Bulk != c.Settings.Bulk || before.Failover != c.Settings.Failover || !slices.Equal(before.Probes, c.Settings.Probes) {
					g.resetStreaks()
					if g.active == direct {
						if err := g.apply(reject); err != nil {
							g.offline(err)
							return err
						}
					}
				}
				if before.Restore != c.Settings.Restore {
					g.recovered = nil
					g.lastRestore = time.Now()
				}
				g.pruneCheckQueue()
				g.enforce()
				g.schedule()
			}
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
