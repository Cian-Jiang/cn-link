package main

import (
	"database/sql"
	"errors"
	"maps"
	"slices"
	"time"
)

// Caller holds g.mu, including while reading the on-disk history.
func (g *gateway) snapshotBackup() (archive, error) {
	a := archive{Format: backupFormat, Created: now(), Config: g.cfg, Health: maps.Clone(g.health), Outages: maps.Clone(g.outages), Results: maps.Clone(g.cfg.Results), LastSwitch: g.lastSwitch}
	a.Config.Secret = ""
	a.Config.Results = nil
	rows, err := g.db.Query("SELECT at,message FROM events ORDER BY rowid DESC LIMIT 200")
	if err != nil {
		return a, err
	}
	defer rows.Close()
	for rows.Next() {
		var e Event
		if err = rows.Scan(&e.At, &e.Message); err != nil {
			return a, err
		}
		a.Events = append(a.Events, e)
	}
	if err = rows.Err(); err != nil {
		return a, err
	}
	// Validation rejects statistics from the future, left by a clock set back.
	samples, err := g.db.Query("SELECT id,at,success,outage FROM samples WHERE at>=? AND at<=?", a.Created-30*day, a.Created)
	if err != nil {
		return a, err
	}
	defer samples.Close()
	for samples.Next() {
		var x sampleRow
		if err = samples.Scan(&x.ID, &x.At, &x.Success, &x.Outage); err != nil {
			return a, err
		}
		a.Samples = append(a.Samples, x)
	}
	if err = samples.Err(); err != nil {
		return a, err
	}
	usage, err := g.db.Query("SELECT id,start,end FROM usage WHERE end>=? AND end<=?", a.Created-30*day, a.Created)
	if err != nil {
		return a, err
	}
	defer usage.Close()
	for usage.Next() {
		var u usageRow
		if err = usage.Scan(&u.ID, &u.Start, &u.End); err != nil {
			return a, err
		}
		a.Usage = append(a.Usage, u)
	}
	if g.activeSince > 0 && g.activeSince < a.Created {
		a.Usage = append(a.Usage, usageRow{g.active, g.activeSince, a.Created})
	}
	return a, usage.Err()
}

func (a archive) replace(tx *sql.Tx, rollback []byte) error {
	if _, err := tx.Exec("INSERT OR REPLACE INTO rollback_copy VALUES (1,?)", rollback); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM timing;DELETE FROM exit_results;DELETE FROM events;DELETE FROM samples;DELETE FROM usage;DELETE FROM last_switch"); err != nil {
		return err
	}
	if err := writeConfig(tx, a.Config); err != nil {
		return err
	}
	for id, r := range a.Results {
		if err := writeExit(tx, id, r); err != nil {
			return err
		}
	}
	for id, h := range a.Health {
		if _, err := tx.Exec("INSERT INTO timing(id,checked,delay,known,error,last_delay,last_checked) VALUES(?,?,?,?,?,?,?)", id, h.Checked, h.Delay, h.Known, h.Error, h.LastDelay, h.LastChecked); err != nil {
			return err
		}
	}
	for _, e := range slices.Backward(a.Events) {
		if _, err := tx.Exec("INSERT INTO events VALUES (?,?)", e.At, e.Message); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("INSERT INTO last_switch VALUES(1,?,?)", a.LastSwitch.At, a.LastSwitch.Message); err != nil {
		return err
	}
	samples, err := tx.Prepare("INSERT INTO samples VALUES(?,?,?,?)")
	if err != nil {
		return err
	}
	defer samples.Close()
	for _, x := range a.Samples {
		if _, err = samples.Exec(x.ID, x.At, x.Success, x.Outage); err != nil {
			return err
		}
	}
	usage, err := tx.Prepare("INSERT INTO usage VALUES(?,?,?)")
	if err != nil {
		return err
	}
	defer usage.Close()
	for _, u := range a.Usage {
		if _, err = usage.Exec(u.ID, u.Start, u.End); err != nil {
			return err
		}
	}
	return nil
}

func applyArchive(c Config) error {
	if err := gate(reject); err != nil {
		return err
	}
	if err := syncDevice(c); err != nil {
		return err
	}
	if _, err := checkWireguard(c); err != nil {
		return err
	}
	return loadCore(c)
}

func (g *gateway) restoreArchive(a archive, password string, apply func(Config) error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.fetching) > 0 {
		return errors.New("订阅正在更新，请结束后再确认恢复")
	}
	if a.Config.Settings.Subnet != g.cfg.Settings.Subnet {
		if err := checkSubnet(a.Config.Settings.Subnet); err != nil {
			return errors.New("备份网段与当前网络冲突或无法检查，请核对网络")
		}
	}
	previous, err := g.snapshotBackup()
	if err != nil {
		return errors.New("读取原数据失败，未执行恢复")
	}
	rollback, err := encryptBackup(previous, password)
	if err != nil {
		return errors.New("无法加密保存原数据，未执行恢复")
	}
	a.Config.Secret = g.cfg.Secret
	tx, err := g.db.Begin()
	if err != nil {
		return errors.New("无法打开数据库，未执行恢复")
	}
	defer tx.Rollback()
	if err = a.replace(tx, rollback); err != nil {
		return errors.New("备份写入失败，原数据未变")
	}
	g.revision++
	g.beginCheckReload()
	defer g.endCheckReload()
	if err = apply(a.Config); err == nil {
		err = tx.Commit()
	}
	if err != nil {
		tx.Rollback()
		if rollbackErr := apply(g.cfg); rollbackErr != nil {
			g.wgOK = false
			g.offline(rollbackErr)
			return errors.New("恢复失败，已保留原数据。网关未能重新应用原配置，已暂停转发并将重试")
		}
		g.pauseExit()
		g.setActive(reject)
		g.retained = nil
		g.schedule()
		return errors.New("恢复失败，已重新应用原配置")
	}
	g.diagnostic.restoredPath = g.diagnostic.path
	for id := range g.cfg.nodes() {
		g.bumpGeneration(id, -1)
	}
	g.active, g.activeSince = reject, 0
	g.cfg, g.health, g.outages = a.Config, a.Health, a.Outages
	g.events, g.lastSwitch = a.Events[:min(len(a.Events), 60)], a.LastSwitch
	g.running, g.wgOK, g.fault = true, true, ""
	g.undo, g.retained, g.queue, g.recovered = nil, nil, nil, nil
	g.pending, g.confirm, g.udpBlocked = "", confirmState{}, false
	g.lastProbe, g.lastResult, g.lastRestore = time.Time{}, time.Time{}, time.Time{}
	g.lastPlans, g.lastBulk = [3]time.Time{}, clock()
	g.event("已从加密备份恢复数据")
	g.schedule()
	return nil
}
