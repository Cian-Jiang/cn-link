package main

import (
	"bytes"
	"compress/gzip"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"filippo.io/age"
	"golang.org/x/crypto/bcrypt"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

const backupLimit = 128 << 20
const expandedLimit = 256 << 20
const backupFormat = "CN-Link/1"

var errInvalidBackup = errors.New("备份密码错误、文件损坏或格式不受支持")

type sampleRow struct {
	ID              string
	At              int64
	Success, Outage bool
}
type usageRow struct {
	ID         string
	Start, End int64
}
type archive struct {
	Format     string
	Created    int64
	Config     Config
	Results    map[string]Results
	Health     map[string]Health
	Outages    map[string]bool
	Events     []Event
	LastSwitch Event
	Samples    []sampleRow
	Usage      []usageRow
}
type restorePreview struct {
	id, cookie, password string
	data                 archive
	expires              time.Time
}

func encryptBackup(a archive, password string) ([]byte, error) {
	recipient, err := age.NewScryptRecipient(password)
	if err != nil {
		return nil, errors.New("请填写独立的备份密码")
	}
	// Keep the passphrase operation within the memory budget of small gateways.
	recipient.SetWorkFactor(16)
	var encrypted bytes.Buffer
	w, err := age.Encrypt(&encrypted, recipient)
	if err != nil {
		return nil, err
	}
	z := gzip.NewWriter(w)
	raw, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	if len(raw) > expandedLimit {
		return nil, errors.New("备份数据超过 256 MiB，未生成文件")
	}
	if _, err = z.Write(raw); err != nil {
		return nil, err
	}
	if err = z.Close(); err != nil {
		return nil, err
	}
	if err = w.Close(); err != nil {
		return nil, err
	}
	if encrypted.Len() > backupLimit {
		return nil, errors.New("加密备份超过 128 MiB，未生成文件")
	}
	return encrypted.Bytes(), nil
}

func decryptBackup(r io.Reader, password string) (archive, error) {
	var a archive
	id, err := age.NewScryptIdentity(password)
	if err != nil {
		return a, errInvalidBackup
	}
	id.SetMaxWorkFactor(16)
	src, err := age.Decrypt(r, id)
	if err != nil {
		return a, errInvalidBackup
	}
	z, err := gzip.NewReader(src)
	if err != nil {
		return a, errInvalidBackup
	}
	defer z.Close()
	raw, err := io.ReadAll(io.LimitReader(z, expandedLimit+1))
	if err != nil || len(raw) > expandedLimit || json.Unmarshal(raw, &a) != nil || !a.valid() {
		return archive{}, errInvalidBackup
	}
	return a, nil
}

func (a *archive) valid() bool {
	c := &a.Config
	if a.Format != backupFormat || a.Created <= 0 || a.Results == nil || a.Health == nil || len(a.Events) > 200 {
		return false
	}
	if validateSettings(c.Settings) != nil || validateAutomation(c.Settings) != nil || validateDNS(c.Settings.DNS) != nil || c.Settings.Mainland && c.Settings.AllowDirect {
		return false
	}
	if cost, err := bcrypt.Cost(c.Password); err != nil || cost != bcrypt.DefaultCost || len(c.Password) != 60 {
		return false
	}
	server, err := wgtypes.ParseKey(c.ServerKey)
	if err != nil || server == (wgtypes.Key{}) {
		return false
	}
	keys := map[wgtypes.Key]bool{server.PublicKey(): true}
	peers := map[string]bool{}
	addresses := map[int]bool{}
	for _, p := range c.Peers {
		k, err := wgtypes.ParseKey(p.Key)
		if err != nil || k == (wgtypes.Key{}) || keys[k.PublicKey()] || p.ID == "" || peers[p.ID] || p.Address < 2 || p.Address > 254 || addresses[p.Address] {
			return false
		}
		peers[p.ID], keys[k.PublicKey()], addresses[p.Address] = true, true, true
	}
	feeds := map[string]bool{}
	nodes := map[string]bool{}
	for _, f := range c.Feeds {
		if _, err := hex.DecodeString(f.ID); err != nil || len(f.ID) != 16 || feeds[f.ID] || f.Hours < 0 || f.Hours > 720 {
			return false
		}
		feeds[f.ID] = true
		if !f.local() {
			if _, err := publicURL(f.URL); err != nil {
				return false
			}
		}
		for _, n := range f.Nodes {
			if !strings.HasPrefix(n.ID, f.ID+"-") || strings.Trim(n.ID, "0123456789abcdef-") != "" || nodes[n.ID] || n.Name == "" || n.Proxy["name"] != n.ID {
				return false
			}
			// Apply the same protocol, public host and proxy field restrictions as import.
			raw := maps.Clone(n.Proxy)
			raw["name"] = n.Name
			if n.OriginalName != "" {
				raw["name"] = n.OriginalName
			}
			clean, _, _ := importNodes(f.ID, []object{raw})
			if len(clean) != 1 {
				return false
			}
			clean[0].ID = n.ID
			clean[0].Proxy["name"] = n.ID
			if !sameConnection(n, clean[0]) {
				return false
			}
			nodes[n.ID] = true
		}
	}
	order := map[string]bool{}
	for _, id := range c.Order {
		if !nodes[id] || order[id] {
			return false
		}
		order[id] = true
	}
	for id, r := range a.Results {
		if !nodes[id] {
			return false
		}
		for _, o := range r {
			if o.IP != "" {
				if ip, err := netip.ParseAddr(o.IP); err != nil || !publicIP(ip) {
					return false
				}
			}
		}
	}
	for id := range a.Health {
		if !nodes[id] {
			return false
		}
	}
	for _, u := range a.Usage {
		if u.Start <= 0 || u.End <= u.Start || u.End > a.Created {
			return false
		}
	}
	for _, s := range a.Samples {
		if s.At <= 0 || s.At > a.Created {
			return false
		}
	}
	c.Results = a.Results
	c.Secret = ""
	return true
}

func (s *server) backupAPI(w http.ResponseWriter, r *http.Request, op string, a Action) error {
	if !s.backupMu.TryLock() {
		return errors.New("正在处理另一份备份，请稍后重试")
	}
	defer s.backupMu.Unlock()
	cookie, _ := r.Cookie("cnlink")
	g := s.g
	var data []byte
	var err error
	switch op {
	case "backup":
		g.mu.Lock()
		hash := g.cfg.Password
		g.mu.Unlock()
		if a.Password == "" || bcrypt.CompareHashAndPassword(hash, []byte(a.Password)) == nil {
			return errors.New("请使用与管理员密码不同的备份密码")
		}
		g.mu.Lock()
		copy, readErr := g.snapshotBackup()
		g.mu.Unlock()
		if readErr != nil {
			return errors.New("无法读取当前数据，未生成备份")
		}
		data, err = encryptBackup(copy, a.Password)
		if err != nil {
			return err
		}
	case "rollback":
		if err = g.db.QueryRow("SELECT data FROM rollback_copy WHERE id=1").Scan(&data); err != nil {
			return errors.New("没有可下载的恢复前副本")
		}
	case "restore-preview":
		r.Body = http.MaxBytesReader(w, r.Body, backupLimit+(64<<10))
		if err = r.ParseMultipartForm(backupLimit); err != nil {
			return errors.New("请选择不超过 128 MiB 的备份文件")
		}
		defer r.MultipartForm.RemoveAll()
		file, header, err := r.FormFile("File")
		if err != nil {
			return errInvalidBackup
		}
		defer file.Close()
		if header.Size > backupLimit {
			return errInvalidBackup
		}
		password := r.PostForm.Get("Password")
		snapshot, err := decryptBackup(file, password)
		if err != nil {
			return err
		}
		id := token(24)
		s.preview = &restorePreview{id, cookie.Value, password, snapshot, time.Now().Add(10 * time.Minute)}
		time.AfterFunc(10*time.Minute, func() {
			s.backupMu.Lock()
			defer s.backupMu.Unlock()
			if s.preview != nil && s.preview.id == id {
				s.preview = nil
			}
		})
		c := snapshot.Config
		return json.NewEncoder(w).Encode(object{"ID": id, "Created": snapshot.Created, "Peers": len(c.Peers), "Feeds": len(c.Feeds), "Nodes": len(c.nodes()), "Candidates": len(c.Order), "Subnet": c.Settings.Subnet, "Port": c.Settings.Port, "Host": c.Settings.Host, "Mainland": c.Settings.Mainland, "AllowDirect": c.Settings.AllowDirect})
	case "restore":
		p := s.preview
		if p == nil || p.id != a.ID || p.cookie != cookie.Value || !time.Now().Before(p.expires) {
			return errors.New("预览已过期，请重新选择文件并预览")
		}
		if err = g.restoreArchive(p.data, p.password, applyArchive); err != nil {
			return err
		}
		s.preview = nil
		s.auth.Lock()
		clear(s.sessions)
		s.auth.Unlock()
		return json.NewEncoder(w).Encode(object{"Value": "数据已恢复，请重新登录"})
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="cn-link-`+op+`.age"`)
	w.Write(data)
	return nil
}
