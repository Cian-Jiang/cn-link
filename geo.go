package main

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	mmdb "github.com/oschwald/maxminddb-golang/v2"
)

type Place struct {
	Code, Region, Network string
	ASN                   uint
}
type geoStore struct {
	city, asn        *mmdb.Reader
	version          string
	updated, checked int64
	busy             bool
}

func (s *geoStore) info() object {
	return object{"Version": s.version, "Updated": s.updated, "Busy": s.busy}
}
func (s *geoStore) close() {
	if s.city != nil {
		s.city.Close()
	}
	if s.asn != nil {
		s.asn.Close()
	}
}

func readGeo(dir string) (geoStore, error) {
	var s geoStore
	raw, err := os.ReadFile(filepath.Join(dir, "version"))
	if err != nil {
		return s, err
	}
	s.version = strings.TrimSpace(string(raw))
	if _, err := time.Parse("2006-01", s.version); err != nil {
		return s, err
	}
	if s.city, err = mmdb.Open(filepath.Join(dir, "city.mmdb")); err != nil {
		return s, err
	}
	if s.asn, err = mmdb.Open(filepath.Join(dir, "asn.mmdb")); err != nil {
		s.close()
		return geoStore{}, err
	}
	if !strings.Contains(strings.ToLower(s.city.Metadata.DatabaseType), "city") || !strings.Contains(strings.ToLower(s.asn.Metadata.DatabaseType), "asn") {
		s.close()
		return geoStore{}, errors.New("数据库类型错误")
	}
	if fi, err := os.Stat(filepath.Join(dir, "version")); err == nil {
		s.updated = fi.ModTime().Unix()
	}
	return s, nil
}

func (s *geoStore) open() {
	if local, err := readGeo("data/geo"); err == nil {
		*s = local
		return
	}
	if initial, err := readGeo("/usr/share/cn-link/geo"); err == nil {
		*s = initial
	}
}

type location struct {
	Names map[string]string `maxminddb:"names"`
	Code  string            `maxminddb:"iso_code"`
}

func (l location) name() string {
	if n := l.Names["zh-CN"]; n != "" {
		return n
	}
	return l.Names["en"]
}
func (s *geoStore) lookup(ip string) Place {
	var p Place
	if ip == "" || s.city == nil {
		return p
	}
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return p
	}
	var city struct {
		Country location   `maxminddb:"country"`
		City    location   `maxminddb:"city"`
		Areas   []location `maxminddb:"subdivisions"`
	}
	if err := s.city.Lookup(a).Decode(&city); err == nil {
		p.Code = city.Country.Code
		p.Region = city.Country.name()
		if p.Code == "CN" {
			p.Region = "中国大陆"
		}
		for _, area := range append(city.Areas, city.City) {
			if name := area.name(); name != "" && !strings.Contains(p.Region, name) {
				if p.Region != "" {
					p.Region += " · "
				}
				p.Region += name
			}
		}
	}
	var asn struct {
		Number uint   `maxminddb:"autonomous_system_number"`
		Owner  string `maxminddb:"autonomous_system_organization"`
	}
	if s.asn != nil && s.asn.Lookup(a).Decode(&asn) == nil {
		p.ASN = asn.Number
		p.Network = asn.Owner
	}
	return p
}

var geoHTTP = &http.Client{
	Timeout: 4 * time.Minute,
	Transport: &http.Transport{
		DialContext:            publicDial,
		TLSHandshakeTimeout:    10 * time.Second,
		IdleConnTimeout:        90 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
	},
	CheckRedirect: downloader.CheckRedirect,
}

func geoURL(kind, version string) string {
	return "https://download.db-ip.com/free/dbip-" + kind + "-lite-" + version + ".mmdb.gz"
}
func availableGeo() (string, error) {
	t := time.Now().UTC()
	for i := 0; i < 2; i++ {
		version := time.Date(t.Year(), t.Month()-time.Month(i), 1, 0, 0, 0, 0, time.UTC).Format("2006-01")
		missing := false
		for _, kind := range []string{"city", "asn"} {
			res, err := downloader.Head(geoURL(kind, version))
			if err != nil {
				return "", err
			}
			res.Body.Close()
			if res.StatusCode == 404 {
				missing = true
				break
			}
			if res.StatusCode != 200 {
				return "", fmt.Errorf("DB-IP 返回 HTTP %d", res.StatusCode)
			}
		}
		if !missing {
			return version, nil
		}
	}
	return "", errors.New("未找到当月或上月的数据库")
}
func fetchGeo(dir, version, kind string) error {
	resp, err := geoHTTP.Get(geoURL(kind, version))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("数据库下载返回 %d", resp.StatusCode)
	}
	z, err := gzip.NewReader(resp.Body)
	if err != nil {
		return err
	}
	defer z.Close()
	file, err := os.Create(filepath.Join(dir, kind+".mmdb"))
	if err != nil {
		return err
	}
	n, err := io.Copy(file, io.LimitReader(z, 512<<20))
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if n >= 512<<20 {
		return errors.New("数据库文件过大")
	}
	return closeErr
}
func downloadGeo(version string) (geoStore, error) {
	dir, err := os.MkdirTemp("data", "geo-")
	if err != nil {
		return geoStore{}, err
	}
	defer os.RemoveAll(dir)
	for _, kind := range []string{"city", "asn"} {
		if err := fetchGeo(dir, version, kind); err != nil {
			return geoStore{}, err
		}
	}
	if err = os.WriteFile(filepath.Join(dir, "version"), []byte(version), 0600); err != nil {
		return geoStore{}, err
	}
	db, err := readGeo(dir)
	if err != nil {
		return geoStore{}, err
	}
	if err := os.Rename(dir, dir+"-ready"); err != nil {
		db.close()
		return geoStore{}, err
	}
	next := dir + "-ready"
	link := dir + "-link"
	if err = os.Symlink(filepath.Base(next), link); err == nil {
		err = os.Rename(link, "data/geo")
	}
	if err != nil {
		db.close()
		os.Remove(link)
		os.RemoveAll(next)
		return geoStore{}, err
	}
	return db, nil
}
func (g *gateway) geoAction(update bool) (string, error) {
	g.mu.Lock()
	if g.geo.busy {
		g.mu.Unlock()
		return "", errors.New("数据库任务进行中")
	}
	g.geo.busy = true
	g.geo.checked = now()
	old := g.geo.version
	g.mu.Unlock()
	version, err := availableGeo()
	var next geoStore
	previous, _ := os.Readlink("data/geo")
	if err == nil && update && version > old {
		next, err = downloadGeo(version)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.geo.busy = false
	if err != nil {
		g.event("DB-IP 访问失败，保留原数据库")
		return "", errors.New("无法获取 DB-IP 数据库，已保留原版本")
	}
	if version <= old {
		return "数据库已是最新版本 " + old, nil
	}
	if !update {
		return "可更新至 " + version, nil
	}
	before := g.regionSnapshot()
	g.geoReaders.Wait()
	g.geo.close()
	g.geo = next
	g.geo.checked = now()
	if filepath.Base(previous) == previous && strings.HasPrefix(previous, "geo-") && strings.HasSuffix(previous, "-ready") {
		os.RemoveAll(filepath.Join("data", previous))
	}
	g.noteRegionChanges(before)
	g.revision++
	g.enforce()
	g.schedule()
	if err := g.resolvePending(); err != nil {
		g.event("DB-IP 已更新，未能应用待追加的筛选结果")
		return "", errors.New("数据库已更新，未能应用待追加的筛选结果")
	}
	g.event("已更新 DB-IP · " + version)
	return "已更新至 " + version, nil
}

// Only database replacement needs a snapshot of all stored observations.
// Individual probes compare just the affected node and protocol under g.mu.
func (g *gateway) regionSnapshot() map[string][3]string {
	before := make(map[string][3]string)
	if g.cfg.Settings.Mainland {
		for id, results := range g.cfg.Results {
			var codes [3]string
			for k, o := range results {
				if o.IP != "" {
					codes[k] = g.observed(id, k)
				}
			}
			before[id] = codes
		}
	}
	return before
}

func (g *gateway) noteRegionChanges(before map[string][3]string) {
	for id, codes := range before {
		for k, code := range codes {
			g.noteRegionChange(id, k, code)
		}
	}
}

func (g *gateway) noteRegionChange(id string, k int, before string) {
	if !g.cfg.Settings.Mainland {
		return
	}
	if after := g.observed(id, k); after != "" && after != "CN" && after != before {
		g.event("地区排除 · " + g.cfg.label(id) + " · " + kinds[k] + " · " + after)
	}
}
