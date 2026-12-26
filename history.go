package main

import (
	"database/sql"
	"log"
)

const historySchema = `
 CREATE TABLE IF NOT EXISTS rollback_copy(id INTEGER PRIMARY KEY, data BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS exit_results(id TEXT PRIMARY KEY, data BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS samples(id TEXT NOT NULL, at INTEGER NOT NULL, success INTEGER NOT NULL, outage INTEGER NOT NULL);
 CREATE INDEX IF NOT EXISTS sample_time ON samples(at);
 CREATE TABLE IF NOT EXISTS usage(id TEXT NOT NULL, start INTEGER NOT NULL, end INTEGER NOT NULL);
 CREATE INDEX IF NOT EXISTS usage_end ON usage(end);
 CREATE TABLE IF NOT EXISTS last_switch(id INTEGER PRIMARY KEY, at INTEGER NOT NULL, message TEXT NOT NULL);
`
const day = 86400

type Statistics struct{ Samples, Successes, Failures, Seconds int64 }
type nodeStats map[string]Statistics

func (g *gateway) recordSample(id string, h Health) {
	if !h.judged() {
		return
	}
	// Unknown attempts and a single good round do not end an outage.
	if g.outages == nil {
		g.outages = map[string]bool{}
	}
	outage := h.State == "down" && !g.outages[id]
	if outage {
		g.outages[id] = true
	} else if h.State == "up" && h.ok() {
		delete(g.outages, id)
	}
	if _, err := g.db.Exec("INSERT INTO samples VALUES(?,?,?,?)", id, h.Checked, h.ok(), outage); err != nil {
		log.Print("记录连通性统计失败")
	}
}
func (g *gateway) switchEvent(msg string) {
	g.event(msg)
	g.lastSwitch = g.events[0]
	if _, err := g.db.Exec("INSERT OR REPLACE INTO last_switch VALUES(1,?,?)", g.lastSwitch.At, msg); err != nil {
		log.Print("记录最近切换失败")
	}
}
func (g *gateway) setActive(id string) {
	if g.active == id {
		return
	}
	at := now()
	g.saveUsage(at)
	g.active = id
	g.activeSince = 0
	if id != "" && id != direct && id != reject {
		g.activeSince = at
	}
}

func (g *gateway) saveUsage(at int64) {
	if g.activeSince == 0 || at <= g.activeSince {
		return
	}
	if _, err := g.db.Exec("INSERT INTO usage VALUES(?,?,?)", g.active, g.activeSince, at); err != nil {
		log.Print("记录出口时长失败")
		return
	}
	g.activeSince = at
}

// Checkpoint only observed uptime. A restart must never charge downtime to
// the last selected node, even when no further switches were recorded.
func (g *gateway) checkpointUsage() {
	at := now()
	if at-g.activeSince >= 60 {
		g.saveUsage(at)
	}
	if at-g.lastPrune < day {
		return
	}
	g.lastPrune = at
	for _, q := range []string{"DELETE FROM samples WHERE at<?", "DELETE FROM usage WHERE end<?"} {
		if _, err := g.db.Exec(q, at-30*day); err != nil {
			log.Print("清理统计失败")
		}
	}
}

var windows = [...]struct {
	key     string
	seconds int64
}{{"24h", day}, {"7d", 7 * day}, {"30d", 30 * day}}

func emptyStats() nodeStats { return nodeStats{"24h": {}, "7d": {}, "30d": {}} }

func statistics(tx *sql.Tx, at int64, active string, since int64) (map[string]nodeStats, error) {
	defer tx.Rollback()
	result := map[string]nodeStats{}
	get := func(id string) nodeStats {
		if result[id] == nil {
			result[id] = emptyStats()
		}
		return result[id]
	}
	// Each sample belongs to one age band. Older windows include newer bands.
	rows, err := tx.Query(`SELECT id, CASE WHEN at>=? THEN 0 WHEN at>=? THEN 1 ELSE 2 END AS band,
 count(*),sum(success),sum(outage) FROM samples WHERE at BETWEEN ? AND ? GROUP BY id,band`,
		at-day, at-7*day, at-30*day, at)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var band int
		var n, ok, down int64
		if err = rows.Scan(&id, &band, &n, &ok, &down); err != nil {
			return nil, err
		}
		stats := get(id)
		for _, w := range windows[band:] {
			s := stats[w.key]
			s.Samples += n
			s.Successes += ok
			s.Failures += down
			stats[w.key] = s
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	usage, err := tx.Query(`SELECT id,
 sum(max(0,min(end,?1)-max(start,?2))),
 sum(max(0,min(end,?1)-max(start,?3))),
 sum(max(0,min(end,?1)-max(start,?4)))
 FROM usage WHERE end>?4 AND start<?1 GROUP BY id`, at, at-day, at-7*day, at-30*day)
	if err != nil {
		return nil, err
	}
	defer usage.Close()
	for usage.Next() {
		var id string
		var seconds [3]int64
		if err = usage.Scan(&id, &seconds[0], &seconds[1], &seconds[2]); err != nil {
			return nil, err
		}
		stats := get(id)
		for k, w := range windows {
			s := stats[w.key]
			s.Seconds = seconds[k]
			stats[w.key] = s
		}
	}
	if since > 0 {
		stats := get(active)
		for _, w := range windows {
			s := stats[w.key]
			s.Seconds += max(0, at-max(since, at-w.seconds))
			stats[w.key] = s
		}
	}
	return result, usage.Err()
}
