package main

import (
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestProbeTargets(t *testing.T) {
	for _, tc := range []struct {
		name    string
		results []sample
		want    sample
		calls   int
	}{
		{"first success", []sample{{17, true}, {24, true}}, sample{17, true}, 1},
		{"second success", []sample{{0, true}, {28, true}}, sample{28, true}, 2},
		{"third success", []sample{{0, true}, {0, true}, {13, true}}, sample{13, true}, 3},
		{"all fail", []sample{{0, true}, {0, true}}, sample{0, true}, 2},
		{"unknown", []sample{{0, false}, {0, true}}, sample{0, false}, 2},
		{"unknown then success", []sample{{0, false}, {25, true}}, sample{25, true}, 2},
		{"empty", nil, sample{0, false}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			urls := []string{"a", "b", "c"}[:len(tc.results)]
			got := probeTargets("node", urls, func(id, url string) (int, bool) {
				if id != "node" || url != urls[calls] {
					t.Fatal("wrong node or target order")
				}
				v := tc.results[calls]
				calls++
				return v.delay, v.known
			})
			if got != tc.want || calls != tc.calls {
				t.Fatalf("got %v, calls %d", got, calls)
			}
		})
	}
}
func TestProbeSettings(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "temporary-admin")
	t.Setenv("WG_HOST", "")
	t.Setenv("WG_PORT", "51820")
	path := filepath.Join(t.TempDir(), "targets.db")
	g, err := openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	c := g.cfg.clone()
	if !slices.Equal(c.Settings.Probes, []string{"https://www.baidu.com/", "https://www.qq.com/"}) {
		t.Fatal("defaults")
	}
	for _, urls := range [][]string{nil, {"http://example.com/"}, {"https://example.com/", "https://localhost/"}, {"https://169.254.169.254/"}} {
		bad := c.Settings
		bad.Probes = urls
		if validateSettings(bad) == nil {
			t.Fatal("accepted invalid targets")
		}
	}
	c.Settings.Probes = []string{"https://example.net/", "https://example.org/", "https://example.com/"}
	if err = g.save(c); err != nil {
		t.Fatal(err)
	}
	g.db.Close()
	g, err = openGateway(path)
	if err != nil {
		t.Fatal(err)
	}
	defer g.db.Close()
	if !slices.Equal(c.Settings.Probes, g.cfg.Settings.Probes) {
		t.Fatal("custom list not restored")
	}
}

func probeHistory(target string, alive bool, delay int, at time.Time) string {
	return fmt.Sprintf(`{"extra":{%q:{"alive":%t,"history":[{"time":%q,"delay":%d}]}}}`, target, alive, at.Format(time.RFC3339Nano), delay)
}

func TestProbeChecksURLSpecificHistory(t *testing.T) {
	old := coreHTTP
	t.Cleanup(func() { coreHTTP = old })
	const first, second = "https://a.example/", "https://b.example/"
	var target, body string
	coreHTTP = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		data := body
		if strings.HasSuffix(req.URL.Path, "/delay") {
			if req.URL.Query().Get("expected") != "200-399" {
				t.Fatal(req.URL)
			}
			target = req.URL.Query().Get("url")
			data = `{"delay":7}`
		} else if target == second {
			data = probeHistory(second, true, 7, time.Now())
		} else if body == "" {
			data = probeHistory(first, false, 0, time.Now())
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})}
	if got := probeTargets("a", []string{first}, probe); got != (sample{0, true}) {
		t.Fatal(got)
	}
	if got := probeTargets("a", []string{first, second}, probe); got != (sample{7, true}) || target != second {
		t.Fatal(got, target)
	}
	for _, body = range []string{"{}", probeHistory(second, true, 7, time.Now()), probeHistory(first, true, 7, time.Now().Add(-time.Minute))} {
		if got := probeTargets("a", []string{first}, probe); got.known {
			t.Fatal(got, body)
		}
	}
}

func TestDelayDispatchAcrossRestore(t *testing.T) {
	for _, restore := range []bool{true, false} {
		g, _ := schedulerGateway(t)
		ids := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}
		g.cfg.Settings.Probes = []string{"https://first.example/", "https://second.example/"}
		started, release := make(chan struct{}, 18), make(chan struct{})
		coreHTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			started <- struct{}{}
			<-release
			return &http.Response{StatusCode: 504, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})}
		done := make(chan error, 1)
		go func() { done <- g.measure(ids, 0) }()
		for range 8 {
			waitStarted(t, started)
		}
		g.mu.Lock()
		g.revision++
		if restore {
			g.beginCheckReload()
			g.diagnostic.restoredPath = g.diagnostic.path
			for _, id := range ids {
				g.bumpGeneration(id, -1)
			}
			g.endCheckReload()
		}
		g.mu.Unlock()
		close(release)
		err := <-done
		if restore {
			if err != errInspectInterrupted || len(started) != 0 || len(g.health) != 0 {
				t.Fatal("post-restore requests or writes", err, len(started), g.health)
			}
		} else if err != nil || len(started) != 10 || len(g.health) != len(ids) {
			t.Fatal("reordering interrupted batch", err, len(started), len(g.health))
		}
	}
}
