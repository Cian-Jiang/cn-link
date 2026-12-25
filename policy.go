package main

import "time"

const direct = "VPS-EMERGENCY"
const reject = "REJECT"

type Health struct {
	State                string
	Checked              int64
	Delay, Success, Fail int
}

// Only scheduled rounds update the streaks. Clicking test repeatedly must not
// manufacture two consecutive successful rounds or authorize direct traffic.
func (h Health) sample(delay int, known bool) Health {
	h.Checked = now()
	h.Delay = delay
	switch {
	case !known:
		h.Fail = 0
		h.Success = 0
		h.State = "unknown"
	case delay > 0:
		h.Success++
		h.Fail = 0
		if h.State == "down" || h.State == "recovering" || h.State == "unknown" {
			h.State = "recovering"
			if h.Success >= 2 {
				h.State = "up"
			}
		} else {
			h.State = "up"
		}
	default:
		h.Fail++
		h.Success = 0
		if h.Fail >= 2 || h.State == "recovering" {
			h.State = "down"
		}
	}
	return h
}

func choose(c Config, health map[string]Health) string {
	allDown := len(c.Order) > 0
	for _, id := range c.Order {
		h := health[id]
		if h.State == "up" {
			return id
		}
		if h.State != "down" {
			allDown = false
		}
	}
	if allDown && c.Settings.AllowDirect {
		return direct
	}
	return reject
}
// Scale the staleness window with batch count so a large failing candidate list
// does not flap emergency direct access while a healthy round is still running.
func staleWindow(c Config) time.Duration {
	batches := (max(len(c.Order), 1) + 7) / 8
	probes := max(len(c.Settings.Probes), 1)
	roundBudget := batches * probes * 6
	return time.Duration(max(c.Settings.Interval, roundBudget)+25) * time.Second
}
func stale(last time.Time, c Config) bool {
	return time.Since(last) > staleWindow(c)
}

// Manual reordering and intermediate batches are not proof of a full outage.
func (g *gateway) batchTarget(complete bool) string {
	target := choose(g.cfg, g.health)
	if target == direct && !complete && (g.active != direct || stale(g.lastResult, g.cfg)) {
		return reject
	}
	return target
}
