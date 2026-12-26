package main

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEncryptedArchiveAndRollback(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "local-test-password")
	t.Setenv("WG_HOST", "")
	t.Setenv("WG_PORT", "51820")
	path := filepath.Join(t.TempDir(), "backup.db")
	g, err := openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	defer g.db.Close()
	const feed = "0123abcd4567ef89"
	const pass = "independent-test-passphrase"
	nodes, _, _ := importNodes(feed, []object{{"type": "http", "name": "上海", "server": "public.example", "port": 443, "password": "proxy-secret"}})
	id := nodes[0].ID
	c := g.cfg.clone()
	c.Feeds = []Feed{{ID: feed, URL: "https://example.invalid/private", Nodes: nodes}}
	c.Order = []string{id}
	c.Results[id] = Results{{IP: "203.0.113.1", Success: now()}}
	peerKey, _ := key()
	c.Peers = []Peer{{ID: "client", Name: "手机", Key: peerKey, Address: 2, Enabled: true}}
	if err = g.save(c); err != nil {
		t.Fatal(err)
	}
	g.recordDelay(id, Health{}.sample(23, true))
	g.switchEvent("手动切换")
	g.setActive(id)
	g.activeSince -= 4
	snapshot, err := g.snapshotBackup()
	if err != nil {
		t.Fatal(err)
	}
	data, err := encryptBackup(snapshot, pass)
	if err != nil || bytes.Contains(data, []byte("proxy-secret")) {
		t.Fatal("unencrypted archive", err)
	}
	for _, input := range []struct {
		raw      []byte
		password string
	}{{data, "wrong"}, {data[:len(data)-1], pass}} {
		if _, err := decryptBackup(bytes.NewReader(input.raw), input.password); err == nil {
			t.Fatal("invalid archive accepted")
		}
	}
	a, err := decryptBackup(bytes.NewReader(data), pass)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Samples) != 1 || len(a.Usage) != 1 || a.Config.Secret != "" || a.Config.Peers[0].Key != peerKey || a.Config.Results[id] != c.Results[id] {
		t.Fatal("lost backup fields")
	}
	bad := a
	bad.Config.Order = []string{direct}
	if bad.valid() {
		t.Fatal("direct injected as candidate")
	}
	bad = a
	bad.Config.Settings.DNS = []string{"file:///tmp/invalid"}
	if bad.valid() {
		t.Fatal("invalid DNS accepted")
	}
	old := g.cfg.clone()
	old.Settings.Host = "original.example"
	old.Secret = token(32)
	if err = g.save(old); err != nil {
		t.Fatal(err)
	}
	var calls []string
	if err = g.restoreArchive(a, pass, func(c Config) error {
		calls = append(calls, c.Settings.Host)
		if len(calls) == 1 {
			return errors.New("simulated failure")
		}
		return nil
	}); err == nil || len(calls) != 2 || calls[1] != old.Settings.Host || g.cfg.Settings.Host != old.Settings.Host {
		t.Fatal("rollback failed", err, calls)
	}
	if err = g.restoreArchive(a, pass, func(c Config) error {
		if c.Secret != old.Secret {
			t.Fatal("controller secret changed")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var rollback []byte
	if err = g.db.QueryRow("SELECT data FROM rollback_copy WHERE id=1").Scan(&rollback); err != nil {
		t.Fatal(err)
	}
	copy, err := decryptBackup(bytes.NewReader(rollback), pass)
	if err != nil || copy.Config.Settings.Host != old.Settings.Host {
		t.Fatal("missing pre-restore copy", err)
	}
	g.db.Close()
	restarted, err := openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.db.Close()
	if restarted.cfg.Settings.Host != "" || restarted.cfg.Secret != old.Secret || restarted.cfg.Results[id] != c.Results[id] || restarted.health[id].Delay != 23 || restarted.lastSwitch.Message != "手动切换" {
		t.Fatal("restart lost restored fields")
	}
	restored, err := restarted.snapshotBackup()
	if err != nil || len(restored.Samples) != 1 || len(restored.Usage) != 1 {
		t.Fatal("statistics lost", err)
	}
}

func TestRestorePreviewSession(t *testing.T) {
	g, _ := schedulerGateway(t)
	s := server{g: g, preview: &restorePreview{id: "once", cookie: "previous", expires: time.Now().Add(time.Minute)}}
	r := httptest.NewRequest("POST", "/api/restore", nil)
	r.AddCookie(&http.Cookie{Name: "cnlink", Value: "new"})
	if err := s.backupAPI(httptest.NewRecorder(), r, "restore", Action{ID: "once"}); err == nil {
		t.Fatal("preview transferred across sessions")
	}
}

func TestQueuedRefreshRechecksRestoredSchedule(t *testing.T) {
	g, _ := schedulerGateway(t)
	for _, hours := range []int{0, 6} {
		// An invalid URL makes any accidental attempt fail locally, before dialing.
		current := Feed{ID: "source", URL: "http://unused.invalid", Hours: hours, Attempt: now(), Error: "original"}
		g.cfg.Feeds = []Feed{current}
		if err := g.refreshFrom(Feed{ID: current.ID}, nil, true); err != nil {
			t.Fatal(err)
		}
		if g.cfg.Feeds[0].Error != current.Error || len(g.fetching) != 0 {
			t.Fatal("queued download modified restored subscription")
		}
	}
}

func TestUnauthenticatedRestoreDoesNotWait(t *testing.T) {
	g, _ := schedulerGateway(t)
	h := handler(g)
	body, slow := io.Pipe()
	reading := make(chan struct{})
	login := httptest.NewRequest("POST", "/api/login", io.MultiReader(readerFunc(func([]byte) (int, error) {
		close(reading)
		return 0, io.EOF
	}), body))
	login.Header.Set("X-CN-Link", "1")
	login.Header.Set("Content-Type", "application/json")
	loginDone := make(chan struct{})
	go func() {
		defer close(loginDone)
		h.ServeHTTP(httptest.NewRecorder(), login)
	}()
	defer func() {
		slow.Close()
		<-loginDone
	}()
	<-reading
	done := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/api/restore", strings.NewReader("{}")))
		done <- w.Code
	}()
	select {
	case code := <-done:
		if code != http.StatusUnauthorized {
			t.Fatal(code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("unauthenticated restore waited for a slow login")
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func TestBackupAfterClockStepsBack(t *testing.T) {
	at := freezeClock(t)
	t.Setenv("ADMIN_PASSWORD", "local-test-password")
	t.Setenv("WG_HOST", "")
	t.Setenv("WG_PORT", "51820")
	g, err := openGateway(filepath.Join(t.TempDir(), "backup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer g.db.Close()
	start := now()
	if _, err = g.db.Exec("INSERT INTO samples VALUES('a',?,1,0),('a',?,1,0);INSERT INTO usage VALUES('a',?,?),('a',?,?)", start-10, start, start-20, start-10, start-10, start); err != nil {
		t.Fatal(err)
	}
	*at = at.Add(-2 * time.Second)
	snapshot, err := g.snapshotBackup()
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Samples) != 1 || len(snapshot.Usage) != 1 {
		t.Fatal("unexpected statistics", snapshot.Samples, snapshot.Usage)
	}
	data, err := encryptBackup(snapshot, "independent-test-passphrase")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = decryptBackup(bytes.NewReader(data), "independent-test-passphrase"); err != nil {
		t.Fatal(err)
	}
}
