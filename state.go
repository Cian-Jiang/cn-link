package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"golang.org/x/crypto/bcrypt"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

func defaultProbes() []string {
	return []string{"https://www.baidu.com/", "https://www.qq.com/"}
}

type Settings struct {
	Host, Subnet           string
	Probes                 []string
	Port, Interval         int
	AllowDirect, AllowICMP bool
}

type Peer struct {
	ID, Name, Key string
	Address       int
	Enabled       bool
}

type Node struct {
	ID, Name string
	Proxy    map[string]any
}

type Feed struct {
	ID, Name, URL, Error                 string
	Hours                                int
	Updated, Attempt, Expires, Remaining int64
	Nodes                                []Node
	Pending                              []pendingNode
}

type Config struct {
	Settings          Settings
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
	db                     *sql.DB
	cfg                    Config
	events                 []Event
	health                 map[string]Health
	fetching               map[string]bool
	running, probing, wgOK bool
	checkingFilters        bool
	active, fault          string
	revision               uint64
	lastProbe, lastResult  time.Time
	trigger                chan struct{}
}

func token(n int) string { b := make([]byte, n); rand.Read(b); return hex.EncodeToString(b) }
func now() int64         { return time.Now().Unix() }
func key() (string, error) {
	k, err := wgtypes.GeneratePrivateKey()
	return k.String(), err
}
func (c Config) clone() Config {
	// Nested subscription snapshots are immutable. Replace whole slices on refresh.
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
	db.SetMaxOpenConns(1)
	g := &gateway{db: db, health: map[string]Health{}, fetching: map[string]bool{}, trigger: make(chan struct{}, 1)}
	if _, err = db.Exec("CREATE TABLE IF NOT EXISTS config (id INTEGER PRIMARY KEY, data BLOB NOT NULL); CREATE TABLE IF NOT EXISTS events (at INTEGER, message TEXT)"); err != nil {
		return nil, err
	}
	g.cfg.Settings.Probes = defaultProbes()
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
		c := Config{Settings: Settings{Host: os.Getenv("WG_HOST"), Subnet: "10.77.0.0/24", Port: port, Interval: 30, Probes: defaultProbes()}, ServerKey: k, Secret: token(32), Password: pass}
		if err = validateSettings(c.Settings); err != nil {
			return nil, err
		}
		if err = g.save(c); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else if err = json.Unmarshal(b, &g.cfg); err != nil {
		return nil, err
	}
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
	return g, rows.Err()
}
func (g *gateway) save(c Config) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if _, err = g.db.Exec("INSERT OR REPLACE INTO config(id,data) VALUES (1,?)", b); err != nil {
		return err
	}
	g.cfg = c
	return nil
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
				return fmt.Sprintf("%s · %s", f.Name, n.Name)
			}
		}
	}
	return "已移除的节点"
}
