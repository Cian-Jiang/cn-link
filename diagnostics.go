package main

import (
	"errors"
	"fmt"
	"slices"
	"sync"
)

var kinds = []string{"tcp", "udp", "quic"}

var errService = errors.New("出口检测服务返回异常，未取得公网 IPv4")
var errNoIP = errors.New("未取得出口 IP，检测服务或代理线路可能不可用")
var errNoRegion = errors.New("已取得出口 IP，DB-IP 未能确认地区")
var errCoreCheck = errors.New("代理内核无法切换或确认检测节点")
var errInspectStale = errors.New("检测取消，节点或结果已变化")
var errInspectInterrupted = errors.New("代理已中断或重新加载，请重试检测")
var errInspectStopped = errors.New("网关未就绪，请稍后重试检测")

const (
	srcAdd uint8 = 1 << iota
	srcChange
	srcPlan
	srcManual
)

var queryExit = [3]func() (string, error){
	tcpIP,
	func() (string, error) {
		ip := stunIP()
		if ip == "" {
			return "", errNoIP
		}
		return ip, nil
	},
	quicIP,
}

// Index zero is latency, followed by TCP, UDP and QUIC. The gateway lock
// protects generations and queued sources. Entries are local to one gateway.
type checkBook struct {
	path, restoredPath uint64
	cleared            map[string][4]uint64
	paused             string // exit closed by a reload, until the next switch
}

type inspectTicket struct {
	node             Node
	path, generation uint64
}

func (g *gateway) beginCheckReload() { g.diagnostic.path++ }
func (g *gateway) endCheckReload()   { g.diagnostic.path++ }

func (g *gateway) delayGeneration(id string) uint64 {
	return g.diagnostic.cleared[id][0]
}

func (g *gateway) bumpNodeCheck(id string) {
	g.resetConfirm(id, -1)
	delete(g.queue, id)
	g.bumpGeneration(id, -1)
}

func (g *gateway) bumpGeneration(id string, item int) {
	if g.diagnostic.cleared == nil {
		g.diagnostic.cleared = make(map[string][4]uint64)
	}
	gen := g.diagnostic.cleared[id]
	for i := range gen {
		if item == -1 || i == item {
			gen[i]++
		}
	}
	g.diagnostic.cleared[id] = gen
}

func (g *gateway) enqueue(id string, item int, sources uint8) {
	if g.queue == nil {
		g.queue = make(map[string][4]uint8)
	}
	job := g.queue[id]
	job[item] |= sources
	g.queue[id] = job
}

func (g *gateway) applicableLocked(id string, item int, sources uint8) uint8 {
	s := g.cfg.Settings
	if !s.OnAdd[item] {
		sources &^= srcAdd
	}
	if !s.OnChange[item] {
		sources &^= srcChange
	}
	if item > 0 && sources&srcPlan != 0 {
		p := s.Plans[item-1]
		// Right after a reload the exit is closed until the last choice resumes.
		inUse := g.active
		if inUse == reject {
			inUse = g.cfg.Last
		}
		if !p.Enabled || !slices.Contains(g.cfg.Order, id) ||
			p.Scope == "active" && id != inUse ||
			p.Scope == "missing" && g.cfg.Results[id][item-1].valid(p, now()) {
			sources &^= srcPlan
		}
	}
	return sources
}

func (g *gateway) pruneCheckQueue() {
	for id, job := range g.queue {
		for item, bits := range job {
			job[item] = g.applicableLocked(id, item, bits)
		}
		if job == ([4]uint8{}) {
			delete(g.queue, id)
		} else {
			g.queue[id] = job
		}
	}
}

func (o Observation) attempted(ip string, err error, at int64) Observation {
	o.Attempt = at
	if err != nil {
		o.Error = err.Error()
	} else {
		o.IP, o.Success, o.Error = ip, at, ""
	}
	return o
}

func (g *gateway) inspectStillValid(id string, k int, ticket inspectTicket) error {
	if !g.running {
		return errInspectStopped
	}
	if g.diagnostic.cleared[id][k+1] != ticket.generation {
		return errInspectStale
	}
	if g.diagnostic.path != ticket.path {
		return errInspectInterrupted
	}
	n, ok := g.cfg.nodes()[id]
	if !ok || !sameConnection(ticket.node, n) {
		return errInspectStale
	}
	return nil
}

func (g *gateway) inspect(id string, k int, rev uint64) error {
	g.mu.Lock()
	// Check the caller's snapshot only at dispatch. Once started, an alias
	// edit or another manual selection does not invalidate the measured path.
	if rev != g.revision {
		g.mu.Unlock()
		return errInspectInterrupted
	}
	gen, path := g.diagnostic.cleared[id][k+1], g.diagnostic.path
	g.mu.Unlock()
	return g.inspectItem(id, k, srcManual, gen, path)
}

func (g *gateway) inspectItem(id string, k int, sources uint8, gen, path uint64) error {
	g.mu.Lock()
	n, ok := g.cfg.nodes()[id]
	ticket := inspectTicket{node: n, path: path, generation: gen}
	g.mu.Unlock()
	if !ok {
		return errInspectStale
	}
	// Changes to aliases, order and unrelated settings do not change this key.
	key := fmt.Sprintf("exit/%s/%d/%d/%d", id, k, ticket.path, gen)
	_, err, _ := g.checks.Do(key, func() (any, error) {
		return nil, g.inspectOnce(id, k, ticket, sources)
	})
	return err
}

func (g *gateway) inspectOnce(id string, k int, ticket inspectTicket, sources uint8) error {
	g.inspectMu.Lock()
	defer g.inspectMu.Unlock()
	g.mu.Lock()
	g.restrictLocked()
	err := g.inspectStillValid(id, k, ticket)
	if err == nil && g.applicableLocked(id, k+1, sources) == 0 {
		err = errInspectStale
	}
	g.mu.Unlock()
	if err != nil {
		return err
	}
	var ip string
	err = selectCheck(id)
	if err == nil {
		ip, err = queryExit[k]()
		if ip == "" && err == nil {
			err = errNoIP
		}
	} else {
		err = errCoreCheck
	}
	resetErr := selectCheck(reject)
	g.mu.Lock()
	defer g.mu.Unlock()
	if stale := g.inspectStillValid(id, k, ticket); stale != nil {
		return stale
	}
	before := g.observed(id, k)
	results := g.cfg.Results[id]
	prior := results[k].Error
	o := results[k].attempted(ip, err, now())
	results[k] = o
	if saveErr := writeExit(g.db, id, results); saveErr != nil {
		g.offline(saveErr)
		return saveErr
	}
	g.cfg.Results[id] = results
	if prior != o.Error && o.Error != "" {
		g.event(g.cfg.label(id) + " · " + kinds[k] + " · " + o.Error)
	}
	g.noteRegionChange(id, k, before)
	g.enforce()
	if g.cfg.Settings.Mainland {
		g.schedule()
	}
	if resetErr != nil {
		return errCoreCheck
	}
	if err == nil && regionCode(g, ip) == "" {
		return errNoRegion
	}
	return err
}

func (g *gateway) clearResults(ids, items []string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	tx, err := g.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	updates := make(map[string]Results)
	clearDelay := slices.Contains(items, "delay")
	for _, id := range ids {
		if clearDelay {
			if _, err = tx.Exec("DELETE FROM timing WHERE id=?", id); err != nil {
				return err
			}
		}
		r := g.cfg.Results[id]
		for k, name := range kinds {
			if slices.Contains(items, name) {
				r[k] = Observation{}
			}
		}
		if r != g.cfg.Results[id] {
			if err = writeExit(tx, id, r); err != nil {
				return err
			}
			updates[id] = r
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	for _, id := range ids {
		if clearDelay {
			delete(g.health, id)
			g.bumpGeneration(id, 0)
		}
		for k, name := range kinds {
			if slices.Contains(items, name) {
				g.bumpGeneration(id, k+1)
				g.resetConfirm(id, k)
			}
		}
		if r, ok := updates[id]; ok {
			if r == (Results{}) {
				delete(g.cfg.Results, id)
			} else {
				g.cfg.Results[id] = r
			}
		}
	}
	g.enforce()
	g.schedule()
	return nil
}

func (g *gateway) diagnostics(ids, items []string) (string, []string, error) {
	if len(ids) == 0 {
		return "", nil, errors.New("请选择节点")
	}
	var flags [4]uint8
	if len(items) == 0 || slices.Contains(items, "delay") {
		flags[0] = srcManual
	}
	for k, name := range kinds {
		if slices.Contains(items, name) {
			flags[k+1] = srcManual
		}
	}
	if flags == ([4]uint8{}) {
		return "", nil, errors.New("请选择检测项目")
	}
	jobs := make(map[string]checkJob, len(ids))
	g.mu.Lock()
	nodes := g.cfg.nodes()
	for _, id := range ids {
		if _, ok := nodes[id]; !ok {
			g.mu.Unlock()
			return "", nil, errors.New("节点已变化，请刷新后重试")
		}
		jobs[id] = checkJob{flags, g.diagnostic.cleared[id], g.diagnostic.path}
	}
	g.mu.Unlock()
	var missed [3]int
	return g.runChecks(ids, jobs, &missed)
}

type checkJob struct {
	sources    [4]uint8
	generation [4]uint64
	path       uint64
}

// Each source is rechecked immediately before dispatch. Only an interrupted
// automatic item is returned to the queue, never a completed sibling item.
func (g *gateway) runChecks(ids []string, jobs map[string]checkJob, missed *[3]int) (string, []string, error) {
	var failed []string
	var message string
	var resultErr error
	for _, id := range ids {
		job := jobs[id]
		for k, name := range kinds {
			src := job.sources[k+1]
			if src == 0 || missed[k] >= 3 {
				continue
			}
			gen := job.generation[k+1]
			err := g.inspectItem(id, k, src, gen, job.path)
			switch err {
			case nil, errNoRegion:
				missed[k] = 0
				if err != nil {
					message = err.Error()
				}
			case errNoIP, errService:
				if !slices.Contains(failed, name) {
					failed = append(failed, name)
				}
				missed[k]++
				if missed[k] == 3 {
					g.mu.Lock()
					g.event(name + " 出口连续未确认，暂停本轮该项检测")
					g.mu.Unlock()
				}
			case errInspectStale:
				continue
			case errInspectInterrupted, errInspectStopped:
				if src == srcManual {
					resultErr = err
				} else {
					g.mu.Lock()
					if gen == g.diagnostic.cleared[id][k+1] {
						g.enqueue(id, k+1, src)
					}
					g.mu.Unlock()
				}
			default:
				resultErr = err
			}
		}
	}
	// A latency request may have waited for a number of other checks or a slot,
	// so recheck its source at dispatch. Do not retry a judged failure or a
	// controller error indefinitely.
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for _, id := range ids {
		job := jobs[id]
		if job.sources[0] == 0 {
			continue
		}
		slots <- struct{}{}
		g.mu.Lock()
		wanted := job.generation[0] == g.delayGeneration(id) && g.applicableLocked(id, 0, job.sources[0]) != 0
		rev := g.revision
		g.mu.Unlock()
		if !wanted {
			<-slots
			continue
		}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			err := g.measureJobs([]string{id}, rev, jobs)
			if err == nil {
				return
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			interrupted := errors.Is(err, errInspectInterrupted)
			if interrupted && job.sources[0] != srcManual && job.generation[0] == g.delayGeneration(id) {
				g.enqueue(id, 0, job.sources[0])
			}
			if interrupted || resultErr == nil {
				resultErr = err
			}
		}()
	}
	wg.Wait()
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.running {
		return "", failed, errInspectStopped
	}
	// A changed node can invalidate both its generation and its proxy path.
	// A manual batch must not report those skipped items as completed.
	for _, job := range jobs {
		if job.path < g.diagnostic.restoredPath && !slices.Contains(job.sources[:], srcManual) {
			// Old automatic work cannot resolve the restored subscriptions.
			return "", failed, nil
		}
		if job.path != g.diagnostic.path && slices.Contains(job.sources[:], srcManual) {
			return "", failed, errInspectInterrupted
		}
	}
	if err := g.resolvePending(); err != nil {
		return "", failed, err
	}
	if len(failed) > 0 {
		message = "部分检测未成功，详情见各节点"
	}
	return message, failed, resultErr
}

func (g *gateway) queueChanged(before map[string]Node, nodes []Node) {
	for _, n := range nodes {
		flags, src := g.cfg.Settings.OnAdd, srcAdd
		if prior, ok := before[n.ID]; ok {
			if sameConnection(prior, n) {
				continue
			}
			flags, src = g.cfg.Settings.OnChange, srcChange
		}
		// install already invalidated removed and changed nodes.
		for item, on := range flags {
			if on {
				g.enqueue(n.ID, item, src)
			}
		}
	}
}

func (g *gateway) background() {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.cfg.Settings
	if s.GeoAuto && !g.geo.busy && now()-max(g.geo.checked, g.geo.updated) >= s.GeoEvery {
		go g.geoAction(true)
	}
	if !g.running || g.inspecting {
		return
	}
	at := clock()
	for k, p := range s.Plans {
		if !p.Enabled || len(g.cfg.Order) == 0 || p.Scope == "active" && !slices.Contains(g.cfg.Order, g.active) || !takeDue(&g.lastPlans[k], p.Every, at) {
			continue
		}
		for _, id := range g.cfg.Order {
			if p.Scope == "active" && id != g.active || p.Scope == "missing" && g.cfg.Results[id][k].valid(p, now()) {
				continue
			}
			g.enqueue(id, k+1, srcPlan)
		}
	}
	g.pruneCheckQueue()
	if len(g.queue) == 0 {
		return
	}
	g.inspecting = true
	go func() {
		var missed [3]int
		g.mu.Lock()
		defer func() { g.inspecting = false; g.mu.Unlock() }()
		for g.running && len(g.queue) > 0 {
			var ids []string
			jobs := make(map[string]checkJob, len(g.queue))
			for _, f := range g.cfg.Feeds {
				for _, n := range f.Nodes {
					if src, ok := g.queue[n.ID]; ok {
						ids = append(ids, n.ID)
						jobs[n.ID] = checkJob{src, g.diagnostic.cleared[n.ID], g.diagnostic.path}
					}
				}
			}
			g.queue = nil
			g.mu.Unlock()
			_, _, err := g.runChecks(ids, jobs, &missed)
			g.mu.Lock()
			if err != nil && g.running {
				g.event("自动检测异常 · " + err.Error())
			}
		}
	}()
}
