package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/sync/singleflight"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

func defaultProbes() []string {
	return []string{"https://www.baidu.com/", "https://www.qq.com/"}
}

type Settings struct {
	Host, Subnet                                  string
	Probes                                        []string
	Port, Interval                                int
	AllowDirect, Monitor, Failover, Restore, Bulk bool
	RestoreEvery, BulkEvery, GeoEvery             int64
	GeoAuto, Mainland, OnUse, CloseOld            bool
	OnUseUDP, OnUseQUIC                           bool
	UDPRetry                                      int
	UDPRetryEvery                                 int64
	UDPMode                                       string
	DNS                                           []string
	Plans                                         [3]Plan
	OnAdd, OnChange                               [4]bool
}

func defaults() Settings {
	s := Settings{Subnet: "10.77.0.0/24", Port: 51820, Interval: 30, Probes: defaultProbes(), Monitor: true, Failover: true, Restore: true, RestoreEvery: 300, BulkEvery: 21600, GeoEvery: 2592000, OnUse: true, OnUseUDP: true, UDPRetry: 1, UDPRetryEvery: 30, UDPMode: "block", DNS: defaultDNS()}
	for i := range s.Plans {
		s.Plans[i] = Plan{Every: 86400, Scope: "active"}
	}
	return s
}

type Peer struct {
	ID, Name, Key string
	Address       int
	Enabled       bool
}

type Node struct {
	OriginalName                    string `json:",omitempty"`
	ID, Name, Alias, Provider, Note string
	Favorite                        bool
	Proxy                           map[string]any
}

func (n Node) display() string {
	if n.Alias != "" {
		return n.Alias
	}
	return n.Name
}

type candidateUndo struct{ Order, Added []string }
type FeedChanges struct {
	Added, Removed, Changed, Joined, Lost []string
	ActiveImpact                          string
}
type Feed struct {
	Changes                              *FeedChanges
	ID, Name, URL, Error                 string
	Hours                                int
	EditSchedule                         bool `json:"-"`
	Updated, Attempt, Expires, Remaining int64
	Nodes                                []Node
	Pending                              []pendingNode
}

type Config struct {
	Settings          Settings
	Results           map[string]Results `json:"-"`
	Last              string
	ServerKey, Secret string
	Password          []byte
	Peers             []Peer
	Feeds             []Feed
	Order             []string
	Filters           []NodeFilter
}
type Event struct {
	At      int64
	Message string
}

type gateway struct {
	mu                     sync.Mutex
	geoReaders             sync.WaitGroup
	undo                   *candidateUndo
	activeSince, lastPrune int64
	lastSwitch             Event
	outages                map[string]bool
	db                     *sql.DB
	cfg                    Config
	events                 []Event
	health                 map[string]Health
	fetching               map[string]bool
	running, probing, wgOK bool
	queue                  map[string][4]uint8
	diagnostic             checkBook
	selecting              int
	wake                   bool
	restoring, bulkRunning bool
	checks                 singleflight.Group
	recovered              map[string]int
	retained               map[string]bool
	udpBlocked, inspecting bool
	lastRestore, lastBulk  time.Time
	lastPlans              [3]time.Time
	inspectMu              sync.Mutex
	geo                    geoStore
	active, fault          string
	revision               uint64
	lastProbe, lastResult  time.Time
	trigger                chan struct{}
	pending                string
	confirm                confirmState
}

type confirmState struct {
	tcpID, quicID, udpID string
	udpAttempts          int
	udpLast              time.Time
}

var clock = time.Now

func token(n int) string { b := make([]byte, n); rand.Read(b); return hex.EncodeToString(b) }
func now() int64         { return clock().Unix() }
func key() (string, error) {
	k, err := wgtypes.GeneratePrivateKey()
	return k.String(), err
}
func (c Config) clone() Config {
	// Nested subscription snapshots are immutable. Replace whole slices on refresh.
	c.Results = maps.Clone(c.Results)
	c.Peers = slices.Clone(c.Peers)
	c.Feeds = slices.Clone(c.Feeds)
	c.Order = slices.Clone(c.Order)
	c.Filters = slices.Clone(c.Filters)
	return c
}
func (c Config) nodes() map[string]Node {
	all := map[string]Node{}
	for _, f := range c.Feeds {
		for _, n := range f.Nodes {
			all[n.ID] = n
		}
	}
	return all
}
func openGateway(path string) (*gateway, error) {
	db, err := sql.Open("sqlite3", path+"?_busy_timeout=3000&_secure_delete=on")
	if err != nil {
		return nil, err
	}
	opened := false
	defer func() {
		if !opened {
			db.Close()
		}
	}()
	db.SetMaxOpenConns(1)
	g := &gateway{lastBulk: time.Now(), db: db, health: map[string]Health{}, fetching: map[string]bool{}, trigger: make(chan struct{}, 1)}
	if _, err = db.Exec("CREATE TABLE IF NOT EXISTS timing(id TEXT PRIMARY KEY, checked INTEGER, delay INTEGER); CREATE TABLE IF NOT EXISTS config (id INTEGER PRIMARY KEY, data BLOB NOT NULL); CREATE TABLE IF NOT EXISTS events (at INTEGER, message TEXT)"); err != nil {
		return nil, err
	}
	if err = ensureTiming(db); err != nil {
		return nil, err
	}
	if _, err = db.Exec(historySchema); err != nil {
		return nil, err
	}
	g.cfg.Settings = defaults()
	g.cfg.Results = map[string]Results{}
	var b []byte
	err = db.QueryRow("SELECT data FROM config WHERE id=1").Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		password := os.Getenv("ADMIN_PASSWORD")
		if len(password) < 10 || len(password) > 72 {
			return nil, errors.New("首次启动需设置 ADMIN_PASSWORD，长度为 10–72 字节")
		}
		pass, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
		if err != nil {
			return nil, err
		}
		k, err := key()
		if err != nil {
			return nil, err
		}
		port := 51820
		if v := os.Getenv("WG_PORT"); v != "" {
			port, err = strconv.Atoi(v)
			if err != nil {
				return nil, errors.New("WG_PORT 应为端口号")
			}
		}
		c := g.cfg
		c.Settings.Host = os.Getenv("WG_HOST")
		c.Settings.Port = port
		c.ServerKey, c.Secret, c.Password = k, token(32), pass
		if err = validateSettings(c.Settings); err != nil {
			return nil, err
		}
		if err = g.save(c); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else if err = g.loadConfig(b); err != nil {
		return nil, err
	}
	if err = g.loadExits(); err != nil {
		return nil, err
	}
	if err = db.QueryRow("SELECT at,message FROM last_switch WHERE id=1").Scan(&g.lastSwitch.At, &g.lastSwitch.Message); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err = g.loadTiming(); err != nil {
		return nil, err
	}
	g.geo.open()
	rows, err := db.Query("SELECT at,message FROM events ORDER BY rowid DESC LIMIT 60")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var e Event
		if err = rows.Scan(&e.At, &e.Message); err != nil {
			return nil, err
		}
		g.events = append(g.events, e)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	opened = true
	return g, nil
}
func (g *gateway) save(c Config) error { return g.saveInstalled(c, nil) }
func (g *gateway) saveInstalled(c Config, invalid []string) error {
	tx, err := g.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = writeConfig(tx, c); err != nil {
		return err
	}
	for id := range g.cfg.Results {
		if _, ok := c.Results[id]; !ok {
			if err = writeExit(tx, id, Results{}); err != nil {
				return err
			}
		}
	}
	for id, r := range c.Results {
		if r != g.cfg.Results[id] {
			if err = writeExit(tx, id, r); err != nil {
				return err
			}
		}
	}
	for _, id := range invalid {
		if _, err = tx.Exec("DELETE FROM timing WHERE id=?", id); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	for _, id := range invalid {
		delete(g.outages, id)
	}
	g.cfg = c
	return nil
}
func writeConfig(tx *sql.Tx, c Config) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT OR REPLACE INTO config(id,data) VALUES (1,?)", b)
	return err
}
func (g *gateway) event(msg string) {
	e := Event{now(), msg}
	g.events = append([]Event{e}, g.events...)
	if len(g.events) > 60 {
		g.events = g.events[:60]
	}
	if _, err := g.db.Exec("INSERT INTO events VALUES (?,?)", e.At, msg); err != nil {
		log.Print("记录事件失败")
		return
	}
	if _, err := g.db.Exec("DELETE FROM events WHERE rowid <= (SELECT max(rowid)-200 FROM events)"); err != nil {
		log.Print("清理事件失败")
	}
}
func (g *gateway) schedule() {
	select {
	case g.trigger <- struct{}{}:
	default:
	}
}
func ensureTiming(db *sql.DB) error {
	rows, err := db.Query("PRAGMA table_info(timing)")
	if err != nil {
		return err
	}
	cols := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		cols[name] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, col := range []struct{ name, decl string }{
		{"known", "INTEGER"},
		{"error", "TEXT"},
		{"last_delay", "INTEGER"},
		{"last_checked", "INTEGER"},
	} {
		if !cols[col.name] {
			if _, err := db.Exec("ALTER TABLE timing ADD COLUMN " + col.name + " " + col.decl); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *gateway) loadTiming() error {
	rows, err := g.db.Query("SELECT id,checked,delay,known,error,last_delay,last_checked FROM timing")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var h Health
		var known, lastDelay, lastChecked sql.NullInt64
		var reason sql.NullString
		if err := rows.Scan(&id, &h.Checked, &h.Delay, &known, &reason, &lastDelay, &lastChecked); err != nil {
			return err
		}
		g.health[id] = restoreHealth(h, known, reason, lastDelay, lastChecked)
	}
	return rows.Err()
}

func restoreHealth(h Health, known sql.NullInt64, reason sql.NullString, lastDelay, lastChecked sql.NullInt64) Health {
	if known.Valid {
		h.Known = known.Int64 != 0
		h.Error = reason.String
		h.LastDelay = int(lastDelay.Int64)
		h.LastChecked = lastChecked.Int64
		if !h.Known {
			h.Delay = 0
			if h.State == "" {
				h.State = "unknown"
			}
		}
		return h
	}
	// Old rows stored only judged attempts.
	if h.Checked != 0 {
		h.Known = true
		h.LastDelay = h.Delay
		h.LastChecked = h.Checked
	}
	return h
}

func (c Config) label(id string) string {
	switch id {
	case "REJECT", "":
		return "已阻断"
	case direct:
		return "VPS 直连"
	}
	for _, f := range c.Feeds {
		for _, n := range f.Nodes {
			if n.ID == id {
				return fmt.Sprintf("%s · %s", f.Name, n.display())
			}
		}
	}
	return "已移除的节点"
}
