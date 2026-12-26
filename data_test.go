package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"maps"
	"path/filepath"
	"testing"
	"time"
)

func TestExitMigrationAtomic(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "test-only-password")
	t.Setenv("WG_HOST", "")
	t.Setenv("WG_PORT", "51820")
	path := filepath.Join(t.TempDir(), "state.db")
	g, err := openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	c := g.cfg
	c.Feeds = []Feed{{ID: "feed", URL: "https://example.invalid/private", Nodes: []Node{{ID: "a"}}}}
	r := Results{{IP: "192.0.2.1", Attempt: 33, Success: 33}}
	raw, err := json.Marshal(struct {
		Config
		Results map[string]Results
	}{c, map[string]Results{"a": r}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = g.db.Exec("UPDATE config SET data=?", raw); err != nil {
		t.Fatal(err)
	}
	if _, err = g.db.Exec("CREATE TRIGGER stop BEFORE INSERT ON config BEGIN SELECT RAISE(ABORT,'stop'); END"); err != nil {
		t.Fatal(err)
	}
	g.db.Close()
	if bad, err := openGateway(path); err == nil {
		bad.db.Close()
		t.Fatal("partial migration accepted")
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	var saved []byte
	var count int
	if err = db.QueryRow("SELECT data,(SELECT count(*) FROM exit_results) FROM config").Scan(&saved, &count); err != nil || count != 0 || !bytes.Equal(saved, raw) {
		t.Fatal("failed migration changed original data", err)
	}
	if _, err = db.Exec("DROP TRIGGER stop"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	g, err = openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	defer g.db.Close()
	if g.cfg.Results["a"] != r || g.cfg.ServerKey != c.ServerKey || g.cfg.Feeds[0].URL != c.Feeds[0].URL {
		t.Fatal("configuration lost")
	}
	if err = g.db.QueryRow("SELECT data FROM config").Scan(&saved); err != nil || bytes.Contains(saved, []byte(`"Results"`)) {
		t.Fatal("embedded results remain", err)
	}
	if _, err = g.db.Exec("CREATE TRIGGER stop BEFORE INSERT ON config BEGIN SELECT RAISE(ABORT,'stop'); END"); err != nil {
		t.Fatal(err)
	}
	if err = g.clearResults([]string{"a"}, []string{"tcp"}); err != nil {
		t.Fatal(err)
	}
	if err = g.db.QueryRow("SELECT count(*) FROM exit_results").Scan(&count); err != nil || count != 0 {
		t.Fatal("clear did not persist", err)
	}
}

func TestPageStatsAndGrouping(t *testing.T) {
	at := freezeClock(t)
	g, _ := schedulerGateway(t)
	g.cfg.Filters = []NodeFilter{{Query: "A", Paused: true}, {Query: "A"}}
	g.cfg.Order = []string{"a"}
	g.active = reject
	g.setActive("a")
	start := *at
	for _, days := range []int{31, 10, 2, 0} {
		*at = start.Add(-time.Duration(days) * 24 * time.Hour)
		g.recordDelay("a", Health{}.attempt(42, true))
	}
	g.recordDelay("a", Health{}.attempt(0, false))
	g.recordDelay("a", Health{State: "down"}.attempt(0, true))
	g.recordDelay("a", Health{State: "down"}.attempt(0, true))
	*at = start.Add(80 * time.Second)
	g.checkpointUsage()
	*at = at.Add(10 * time.Second)
	for _, page := range []string{"overview", "nodes", "vpn", "settings"} {
		s, err := g.status(page)
		if err != nil {
			t.Fatal(err)
		}
		if page == "vpn" {
			if s["Feeds"] != nil || s["Order"] != nil || s["Peers"] == nil {
				t.Fatal("wrong client snapshot")
			}
			continue
		}
		nodes := s["Feeds"].([]object)[0]["Nodes"].([]object)
		if page == "overview" {
			if len(nodes) != 1 || s["Events"] == nil {
				t.Fatal("not candidate summary")
			}
			continue
		}
		if len(nodes) != 4 {
			t.Fatal("missing nodes")
		}
		if page == "settings" {
			if nodes[0]["Checks"] != nil || nodes[0]["Health"] != nil {
				t.Fatal("extra checks")
			}
			continue
		}
		if nodes[0]["Group"] != 1 || nodes[1]["Group"] != 2 {
			t.Fatal("group differs from active rule")
		}
		stats := nodes[0]["Stats"].(nodeStats)
		for i, w := range windows {
			if stats[w.key] != (Statistics{int64(3 + i), int64(1 + i), 1, 90}) {
				t.Fatal(stats)
			}
		}
	}
}

func TestOutageUntilConfirmedRecovery(t *testing.T) {
	g, _ := schedulerGateway(t)
	h := Health{}
	for _, delay := range []int{0, 0, 38, 0, -1, 0, 0, 25, 25, 0, 0} {
		h = h.sample(delay, delay >= 0)
		g.recordDelay("a", h)
	}
	var n int
	if err := g.db.QueryRow("SELECT sum(outage) FROM samples WHERE id='a'").Scan(&n); err != nil || n != 2 {
		t.Fatalf("outages %d: %v", n, err)
	}
}

// A downgrade writes embedded results again but leaves exit_results behind.
func TestReupgradeReplacesExitResults(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "test-only-password")
	t.Setenv("WG_HOST", "")
	t.Setenv("WG_PORT", "51820")
	stale := Results{{IP: "192.0.2.1", Attempt: 33, Success: 33}}
	kept := Results{{IP: "192.0.2.2", Attempt: 44, Success: 44}}
	for name, test := range map[string]struct {
		embedded any
		present  bool
		want     map[string]Results
	}{
		"replaced": {map[string]Results{"b": kept}, true, map[string]Results{"b": kept}},
		"empty":    {map[string]Results{}, true, map[string]Results{}},
		"null":     {nil, true, map[string]Results{}},
		"absent":   {nil, false, map[string]Results{"a": stale}},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.db")
			g, err := openGateway(path)
			if err != nil {
				t.Fatal(err)
			}
			c := g.cfg.clone()
			c.Results["a"] = stale
			if err = g.save(c); err != nil {
				t.Fatal(err)
			}
			if test.present {
				raw, err := json.Marshal(struct {
					Config
					Results any
				}{c, test.embedded})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = g.db.Exec("UPDATE config SET data=?", raw); err != nil {
					t.Fatal(err)
				}
			}
			g.db.Close()
			// The second start reads the migrated format.
			for range 2 {
				if g, err = openGateway(path); err != nil {
					t.Fatal(err)
				}
				g.db.Close()
				if !maps.Equal(g.cfg.Results, test.want) {
					t.Fatal(g.cfg.Results)
				}
			}
		})
	}
}
