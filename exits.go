package main

import (
	"database/sql"
	"encoding/json"
)

// The old configuration embedded all exit observations. Move them and remove
// the embedded copy in the same transaction, so a failed start can be retried.
func (g *gateway) loadConfig(raw []byte) error {
	old := struct {
		*Config
		Results json.RawMessage
	}{Config: &g.cfg}
	if err := json.Unmarshal(raw, &old); err != nil {
		return err
	}
	if old.Results == nil {
		return nil
	}
	var results map[string]Results
	if err := json.Unmarshal(old.Results, &results); err != nil {
		return err
	}
	tx, err := g.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Rows left from before a downgrade are older than the embedded results,
	// even when those are empty or null.
	if _, err = tx.Exec("DELETE FROM exit_results"); err != nil {
		return err
	}
	for id, r := range results {
		if err = writeExit(tx, id, r); err != nil {
			return err
		}
	}
	if err = writeConfig(tx, g.cfg); err != nil {
		return err
	}
	return tx.Commit()
}

func (g *gateway) loadExits() error {
	rows, err := g.db.Query("SELECT id,data FROM exit_results")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var b []byte
		var r Results
		if err = rows.Scan(&id, &b); err != nil {
			return err
		}
		if err = json.Unmarshal(b, &r); err != nil {
			return err
		}
		g.cfg.Results[id] = r
	}
	return rows.Err()
}

type sqlWriter interface {
	Exec(string, ...any) (sql.Result, error)
}

func writeExit(db sqlWriter, id string, r Results) error {
	if r == (Results{}) {
		_, err := db.Exec("DELETE FROM exit_results WHERE id=?", id)
		return err
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = db.Exec("INSERT OR REPLACE INTO exit_results(id,data) VALUES (?,?)", id, b)
	return err
}
