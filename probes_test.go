package main

import (
	"path/filepath"
	"slices"
	"testing"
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
