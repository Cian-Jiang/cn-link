package main

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

const (
	tcpCheck = iota
	udpCheck
	quicCheck
)

type Plan struct {
	Enabled         bool
	Every, Lifetime int64
	Scope           string
}
type Observation struct {
	IP               string
	Success, Attempt int64
	Error            string
}
type Results [3]Observation
type Detail struct {
	Observation
	Place
	Status string
	Valid  bool
}

var regionCode = func(g *gateway, ip string) string {
	return g.geo.lookup(ip).Code
}
var inspectExit = func(g *gateway, id string, k int, rev uint64) error {
	return g.inspect(id, k, rev)
}

func (o Observation) valid(p Plan, at int64) bool {
	return o.IP != "" && o.Success > 0 && (p.Lifetime == 0 || at-o.Success < p.Lifetime)
}
func (g *gateway) details(id string) [3]Detail {
	return g.detailsFor(g.cfg, id)
}
func (g *gateway) detailsFor(c Config, id string) [3]Detail {
	var out [3]Detail
	for k, o := range c.Results[id] {
		d := Detail{Observation: o, Place: g.geo.lookup(o.IP), Valid: o.valid(c.Settings.Plans[k], now())}
		if o.IP != "" && d.Code == "" && o.Error == "" {
			d.Error = "DB-IP 未收录该 IP 的地区"
			if g.geo.city == nil {
				d.Error = "DB-IP 数据库不可用"
			}
		}
		switch {
		case o.IP == "" && o.Attempt == 0:
			d.Status = "untested"
		case o.IP != "" && !d.Valid:
			d.Status = "expired"
		case d.Code == "":
			d.Status = "failed"
		default:
			d.Status = "valid"
		}
		out[k] = d
	}
	return out
}
func (g *gateway) country(id string, k int) string {
	o := g.cfg.Results[id][k]
	if !o.valid(g.cfg.Settings.Plans[k], now()) {
		return ""
	}
	return regionCode(g, o.IP)
}
func (g *gateway) observed(id string, k int) string {
	return regionCode(g, g.cfg.Results[id][k].IP)
}
func (g *gateway) overseas(id string, k int) bool {
	code := g.observed(id, k)
	return code != "" && code != "CN"
}
func (g *gateway) permitted(id string) bool {
	if id == reject {
		return true
	}
	if id == direct {
		return g.cfg.Settings.AllowDirect && !g.cfg.Settings.Mainland
	}
	return slices.Contains(g.cfg.Order, id) && (!g.cfg.Settings.Mainland || g.country(id, tcpCheck) == "CN")
}
func (g *gateway) udpOK(id string) bool {
	s := g.cfg.Settings
	if !s.Mainland || id == reject {
		return true
	}
	// Explicit overseas evidence stays in force after expiry or a later timeout.
	for _, k := range []int{udpCheck, quicCheck} {
		if g.overseas(id, k) {
			return false
		}
	}
	return s.UDPMode == "allow" || g.country(id, udpCheck) == "CN"
}
func (g *gateway) bumpConfirm() {
	g.confirm = confirmState{}
}

// Only the affected node and protocol lose their on-use attempt history.
func (g *gateway) resetConfirm(id string, k int) {
	c := &g.confirm
	if (k == tcpCheck || k < 0) && c.tcpID == id {
		c.tcpID = ""
	}
	if (k == quicCheck || k < 0) && c.quicID == id {
		c.quicID = ""
	}
	if (k == udpCheck || k < 0) && c.udpID == id {
		c.udpID, c.udpAttempts, c.udpLast = "", 0, time.Time{}
	}
}

// Apply revocations before starting any potentially slow network operation.
// This also runs during an outstanding check, without queuing another round.
func (g *gateway) restrictLocked() {
	if !g.running || g.active == "" || g.active == reject {
		return
	}
	if !g.permitted(g.active) {
		if g.cfg.Settings.Mainland && slices.Contains(g.cfg.Order, g.active) && !g.overseas(g.active, tcpCheck) {
			g.pending = g.active
		} else {
			g.event("当前出口不再符合策略 · " + g.cfg.label(g.active))
			g.pending = ""
		}
		if err := g.apply(reject); err != nil {
			g.offline(err)
		}
		return
	}
	g.pending = ""
	if all, udp := g.revoked(); all || udp || g.udpBlocked == g.udpOK(g.active) {
		if err := g.apply(g.active); err != nil {
			g.offline(err)
		}
	}
}

func (g *gateway) enforce() {
	s := g.cfg.Settings
	if !s.Mainland {
		g.bumpConfirm()
		g.pending = ""
	} else {
		// Re-enabling a check allows a fresh attempt. Retaining a known result
		// must not prevent a new confirmation when it expires later.
		if !s.OnUse || g.permitted(g.confirm.tcpID) {
			g.confirm.tcpID = ""
		}
		if !s.OnUseQUIC || g.country(g.confirm.quicID, quicCheck) == "CN" {
			g.confirm.quicID = ""
		}
		if !s.OnUseUDP || g.country(g.confirm.udpID, udpCheck) == "CN" {
			g.resetConfirm(g.confirm.udpID, udpCheck)
		}
	}
	g.restrictLocked()
	if g.running && (g.active == reject || s.Mainland) {
		g.schedule()
	}
}
func (g *gateway) recordDelay(id string, h Health) {
	g.health[id] = h
	known := 0
	if h.Known {
		known = 1
	}
	if _, err := g.db.Exec("INSERT OR REPLACE INTO timing(id,checked,delay,known,error,last_delay,last_checked) VALUES (?,?,?,?,?,?,?)", id, h.Checked, h.Delay, known, h.Error, h.LastDelay, h.LastChecked); err != nil {
		g.event("测速结果写入失败")
	}
}
func (g *gateway) remember(id string) error {
	if id == reject || id == direct || g.cfg.Last == id {
		return nil
	}
	c := g.cfg.clone()
	c.Last = id
	return g.save(c)
}
func (g *gateway) prepare(id string, rev uint64) bool {
	g.mu.Lock()
	if rev != g.revision || !g.running {
		g.mu.Unlock()
		return false
	}
	s := g.cfg.Settings
	needTCP := s.Mainland && s.OnUse && g.country(id, tcpCheck) == "" && !g.overseas(id, tcpCheck)
	g.mu.Unlock()
	if needTCP {
		_ = inspectExit(g, id, tcpCheck, rev)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.running || rev != g.revision {
		return false
	}
	if !g.cfg.Settings.Mainland {
		return slices.Contains(g.cfg.Order, id)
	}
	return g.permitted(id)
}

func validateAutomation(s Settings) error {
	for _, v := range []int64{int64(s.Interval), s.RestoreEvery, s.BulkEvery, s.GeoEvery} {
		if v < 1 || v > int64((1<<63-1)/time.Second) {
			return errors.New("请填写有效的检测周期")
		}
	}
	for _, p := range s.Plans {
		if p.Lifetime < 0 || p.Every < 1 || p.Every > int64((1<<63-1)/time.Second) || !slices.Contains([]string{"active", "all", "missing"}, p.Scope) {
			return errors.New("出口检测周期或范围无效")
		}
	}
	if !slices.Contains([]string{"block", "allow", "prefer"}, s.UDPMode) {
		return errors.New("UDP 策略无效")
	}
	return validateExitRetry(s)
}

// Keep the planned cadence even when the timer wakes a little late.
func takeDue(last *time.Time, seconds int64, at time.Time) bool {
	period := time.Duration(seconds) * time.Second
	if last.IsZero() {
		*last = at
		return true
	}
	if at.Sub(*last) < period {
		return false
	}
	*last = last.Add(at.Sub(*last) / period * period)
	return true
}

// The foreground job owns failure streaks. Concurrent background jobs can
// share its network request, but cannot cast an extra vote for a failure.
func (g *gateway) scheduledCheck(id string, rev uint64, targets []string, foreground bool) Health {
	g.mu.Lock()
	ready := g.running && rev == g.revision
	generation := g.delayGeneration(id)
	g.mu.Unlock()
	if !ready {
		return Health{State: "unknown"}
	}
	result := g.checkDelay(id, rev, targets)
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.running || rev != g.revision || generation != g.delayGeneration(id) {
		return Health{State: "unknown"}
	}
	h := g.health[id]
	if foreground {
		h = h.sample(result.delay, result.known)
	} else {
		h = h.attempt(result.delay, result.known)
		if !result.known {
			h.State = "unknown"
		}
	}
	g.recordDelay(id, h)
	return h
}

func (g *gateway) liveLocked(start string, rev uint64) bool {
	return g.running && g.active == start && g.revision == rev
}

func (g *gateway) round(force bool) {
	g.mu.Lock()
	g.restrictLocked()
	c := g.cfg
	s := c.Settings
	if !g.running || len(c.Order) == 0 {
		g.mu.Unlock()
		return
	}
	if g.probing || g.selecting > 0 {
		g.wake = g.wake || force
		g.mu.Unlock()
		return
	}
	rev, start := g.revision, g.active
	pos := slices.Index(c.Order, start)
	at := clock()
	current := s.Monitor && takeDue(&g.lastProbe, int64(s.Interval), at)
	bulk := s.Bulk && !g.bulkRunning && takeDue(&g.lastBulk, s.BulkEvery, at)
	restore := s.Restore && !g.restoring && pos > 0 && takeDue(&g.lastRestore, s.RestoreEvery, at)
	needRegion := s.Mainland
	if !force && !current && !bulk && !restore && !needRegion {
		g.mu.Unlock()
		return
	}
	g.probing = true
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.probing = false
		if g.wake {
			g.wake = false
			g.schedule()
		}
		g.mu.Unlock()
	}()
	checked := make(map[string]Health)
	check := func(id string) Health {
		if h, ok := checked[id]; ok {
			return h
		}
		h := g.scheduledCheck(id, rev, s.Probes, true)
		checked[id] = h
		return h
	}
	target := start
	reason := "出口切换"
	monitor := current || bulk
	if pos >= 0 && monitor {
		h := check(start)
		if h.Fail >= 2 && s.Failover {
			reason = "当前节点连续两轮失败"
			target = reject
		}
	}
	if start == direct && monitor {
		target = reject
	}
	if s.Mainland {
		failedOver := target == reject && start != reject && start != direct
		target = g.settle(target, start, rev, monitor, check, failedOver)
	} else if target == reject && (monitor || force) {
		order := c.Order
		if start == reject && slices.Contains(order, c.Last) && c.Last != direct {
			order = append([]string{c.Last}, slices.DeleteFunc(slices.Clone(order), func(id string) bool { return id == c.Last })...)
		}
		for _, id := range order {
			if monitor || s.Monitor {
				h := check(id)
				if !h.ok() || h.State != "up" {
					if !s.Failover {
						break
					}
					continue
				}
			}
			if g.prepare(id, rev) {
				target = id
				break
			}
		}
		if target == reject && monitor && outageConfirmed(c, checked) {
			g.mu.Lock()
			authorized := g.liveLocked(start, rev)
			g.mu.Unlock()
			if authorized && reachableFromVPS(s.Probes) {
				target = direct
			}
		}
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.liveLocked(start, rev) {
		return
	}
	if monitor && target == direct {
		g.lastResult = clock()
	}
	if !g.permitted(target) {
		target = reject
	}
	if target != start {
		if err := g.applyExit(target, reason); err != nil {
			g.offline(err)
			return
		}
	} else {
		g.restrictLocked()
	}
	skip := map[string]bool{}
	for id := range checked {
		skip[id] = true
	}
	if restore && start == target {
		g.restoring = true
		for _, id := range c.Order[:pos] {
			skip[id] = true
		}
		go g.checkRecovery(c.Order[:pos], start, rev, s, checked, bulk)
	}
	if bulk {
		g.bulkRunning = true
		go func() {
			defer func() { g.mu.Lock(); g.bulkRunning = false; g.mu.Unlock() }()
			for _, id := range c.Order {
				if !skip[id] {
					g.scheduledCheck(id, rev, s.Probes, false)
				}
			}
		}()
	}
}

func (g *gateway) checkRecovery(ids []string, start string, rev uint64, s Settings, checked map[string]Health, bulk bool) {
	defer func() { g.mu.Lock(); g.restoring = false; g.mu.Unlock() }()
	for _, id := range ids {
		h, ok := checked[id]
		if !ok {
			h = g.scheduledCheck(id, rev, s.Probes, false)
		}
		g.mu.Lock()
		if rev != g.revision || !g.running {
			g.mu.Unlock()
			return
		}
		if start != g.active {
			g.mu.Unlock()
			if bulk {
				continue
			}
			return
		}
		if g.recovered == nil {
			g.recovered = map[string]int{}
		}
		if h.ok() {
			g.recovered[id]++
		} else {
			g.recovered[id] = 0
		}
		ready := g.recovered[id] >= 2
		g.mu.Unlock()
		if !ready || !g.prepare(id, rev) {
			continue
		}
		g.mu.Lock()
		if rev == g.revision && g.running && g.active == start && g.permitted(id) && (s.UDPMode != "prefer" || g.udpOK(id)) {
			if err := g.applyExit(id, "优先节点连续两轮恢复"); err != nil {
				g.offline(err)
			}
			g.mu.Unlock()
			if bulk {
				continue
			}
			return
		}
		g.mu.Unlock()
	}
}

func (g *gateway) checkDelay(id string, rev uint64, targets []string) sample {
	g.mu.Lock()
	generation := g.delayGeneration(id)
	g.mu.Unlock()
	v, _, _ := g.checks.Do(fmt.Sprintf("delay/%d/%d/%s", rev, generation, id), func() (any, error) {
		return probeTargets(id, targets, probe), nil
	})
	return v.(sample)
}

// Only ordinary connectivity failover checks further candidates on demand.
// Region expiry confirms the current target, then uses existing evidence only.
func (g *gateway) settle(target, start string, rev uint64, monitor bool, check func(string) Health, failover bool) string {
	g.mu.Lock()
	if !g.liveLocked(start, rev) {
		g.mu.Unlock()
		return reject
	}
	s, order := g.cfg.Settings, g.cfg.Order
	if target == reject && !failover {
		target = g.pending
		if !slices.Contains(order, target) {
			target = g.cfg.Last
		}
		if !slices.Contains(order, target) {
			target = order[0]
		}
	}
	g.mu.Unlock()

	if failover {
		for _, id := range order {
			if check(id).ok() && g.prepare(id, rev) {
				target = id
				break
			}
		}
		if target == reject {
			return reject
		}
	} else if start == reject && s.Monitor {
		// Do not restore a failed line on the next maintenance tick merely
		// because it still has valid region evidence.
		g.mu.Lock()
		h := g.health[target]
		pending := g.pending != ""
		g.mu.Unlock()
		if !pending {
			if monitor {
				h = check(target)
			}
			if h.Fail > 0 || h.State == "down" || h.State == "recovering" || h.State == "unknown" {
				if !monitor || !s.Failover || h.Fail < 2 && h.State != "down" {
					return reject
				}
				return g.settle(reject, start, rev, monitor, check, true)
			}
		}
	}

	g.mu.Lock()
	if !g.liveLocked(start, rev) {
		g.mu.Unlock()
		return reject
	}
	if !g.permitted(target) {
		if s.OnUse && !g.overseas(target, tcpCheck) && g.confirm.tcpID != target {
			g.confirm.tcpID = target
			g.mu.Unlock()
			_ = inspectExit(g, target, tcpCheck, rev)
			g.mu.Lock()
			if !g.liveLocked(start, rev) {
				g.mu.Unlock()
				return reject
			}
		}
		if !g.permitted(target) {
			target = reject
			for _, id := range order {
				if g.permitted(id) {
					target = id
					break
				}
			}
			if target == reject {
				g.mu.Unlock()
				return reject
			}
		}
	}
	g.resetConfirm(target, tcpCheck)
	g.pending = ""
	if s.OnUseQUIC && g.country(target, quicCheck) == "" && !g.overseas(target, quicCheck) && !g.overseas(target, udpCheck) {
		if g.confirm.quicID != target {
			g.confirm.quicID = target
			g.mu.Unlock()
			_ = inspectExit(g, target, quicCheck, rev)
			g.mu.Lock()
			if !g.liveLocked(start, rev) || !g.permitted(target) {
				g.mu.Unlock()
				return reject
			}
		}
	} else {
		g.resetConfirm(target, quicCheck)
	}
	g.mu.Unlock()
	return g.settleUDP(target, start, rev, monitor, check)
}

// round already wakes once per second. Retain only the completed attempts
// and their time, so a settings edit takes effect without stale timers.
func (g *gateway) settleUDP(target, start string, rev uint64, monitor bool, check func(string) Health) string {
	g.mu.Lock()
	if !g.liveLocked(start, rev) || !g.permitted(target) {
		g.mu.Unlock()
		return reject
	}
	s, c := g.cfg.Settings, &g.confirm
	foreign := g.overseas(target, udpCheck) || g.overseas(target, quicCheck)
	if foreign || !s.OnUseUDP || g.country(target, udpCheck) == "CN" {
		g.resetConfirm(target, udpCheck)
	} else {
		if c.udpID != target {
			c.udpID, c.udpAttempts, c.udpLast = target, 0, time.Time{}
		}
		limit := 1
		if s.UDPMode == "prefer" {
			limit = max(1, s.UDPRetry)
		}
		if c.udpAttempts < limit {
			if c.udpAttempts > 0 && clock().Sub(c.udpLast) < time.Duration(s.UDPRetryEvery)*time.Second {
				g.mu.Unlock()
				return target
			}
			g.mu.Unlock()
			_ = inspectExit(g, target, udpCheck, rev)
			g.mu.Lock()
			if !g.liveLocked(start, rev) || !g.permitted(target) {
				g.mu.Unlock()
				return reject
			}
			foreign = g.overseas(target, udpCheck) || g.overseas(target, quicCheck)
			if foreign || g.country(target, udpCheck) == "CN" {
				g.resetConfirm(target, udpCheck)
			} else if c.udpID != target {
				// A clear or node replacement occurred while checking.
				g.mu.Unlock()
				return target
			} else {
				c.udpAttempts++
				c.udpLast = clock()
				if c.udpAttempts < limit {
					g.mu.Unlock()
					return target
				}
			}
		}
	}
	if s.UDPMode != "prefer" || g.udpOK(target) {
		g.mu.Unlock()
		return target
	}
	order := g.cfg.Order
	g.mu.Unlock()

	for _, id := range order {
		g.mu.Lock()
		allowed := id != target && g.permitted(id) && g.udpOK(id)
		g.mu.Unlock()
		// scheduledCheck takes the gateway lock itself.
		if !allowed || monitor && !check(id).ok() {
			continue
		}
		g.mu.Lock()
		ok := g.liveLocked(start, rev) && g.permitted(id) && g.udpOK(id) && !g.udpOK(target)
		g.mu.Unlock()
		if ok {
			return id
		}
	}
	return target
}
