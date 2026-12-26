package main

import (
	"net/http"
	"time"
)

const direct = "VPS-EMERGENCY"
const reject = "REJECT"

type Health struct {
	State         string
	Checked       int64 // last attempt, seconds
	Delay         int   // last attempt delay; >0 only when this attempt is known and succeeded
	Known         bool  // whether the last attempt could be judged
	Error         string
	LastDelay     int   // last judged delay; 0 after a judged failure
	LastChecked   int64 // last judged result time, seconds
	Success, Fail int
}

const unknownHealth = "代理内核无法确认连通性"

func (h Health) judged() bool { return h.Known && h.Checked != 0 }
func (h Health) ok() bool     { return h.judged() && h.Delay > 0 }

func (h Health) ready() bool { return h.ok() && h.State == "up" }
func (h Health) blocked() bool {
	return h.Fail > 0 || h.State == "down" || h.State == "recovering" || h.State == "unknown"
}

func (h Health) attempt(delay int, known bool) Health {
	h.Checked = now()
	h.Known = known
	if !known {
		h.Delay = 0
		h.Error = unknownHealth
		return h
	}
	h.Error = ""
	h.Delay = delay
	h.LastDelay = delay
	h.LastChecked = h.Checked
	return h
}

// Only scheduled rounds update the streaks. Clicking test repeatedly must not
// manufacture two consecutive successful rounds or authorize direct traffic.
func (h Health) sample(delay int, known bool) Health {
	h = h.attempt(delay, known)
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

func outageConfirmed(c Config, checked map[string]Health) bool {
	s := c.Settings
	if !s.AllowDirect || s.Mainland || !s.Failover || (!s.Monitor && !s.Bulk) || len(c.Order) == 0 {
		return false
	}
	for _, id := range c.Order {
		if h := checked[id]; !h.Known || h.State != "down" || h.Fail < 2 || h.Delay != 0 {
			return false
		}
	}
	return true
}

// A simultaneous outage of the configured probe services must not grant
// emergency access. Only run this control check after an explicit opt-in.
func reachableFromVPS(targets []string) bool {
	client := http.Client{
		Timeout:       5 * time.Second,
		Transport:     &http.Transport{DialContext: publicDial, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	for _, target := range targets {
		if _, err := publicURL(target); err != nil {
			continue
		}
		resp, err := client.Head(target)
		if err != nil {
			continue
		}
		resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 400 {
			return true
		}
	}
	return false
}

// Emergency access expires even if a control check stalls.
func staleWindow(c Config) time.Duration {
	checks := int64(len(c.Order)) + 1
	probes := int64(max(len(c.Settings.Probes), 1))
	roundBudget := checks * probes * 6
	interval := int64(c.Settings.Interval)
	if !c.Settings.Monitor {
		// A six-hour bulk period is not a six-hour lease on direct access.
		return 55 * time.Second
	}
	return time.Duration(min(max(interval, roundBudget), int64((1<<63-1)/time.Second)-25)+25) * time.Second
}
func stale(last time.Time, c Config) bool {
	return time.Since(last) > staleWindow(c)
}
