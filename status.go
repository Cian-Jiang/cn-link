package main

import (
	"database/sql"
	"maps"
)

// Configuration slices are replaced on edit. Only the live maps need a copy.
// Keep the old DB-IP readers open until this snapshot has finished using them.
func (g *gateway) status(page string) (object, error) {
	g.mu.Lock()
	c := g.cfg
	active, since, at := g.active, g.activeSince, now()
	state := object{
		"Page": page, "UDPBlocked": g.udpBlocked, "WireGuard": g.wgOK, "Running": g.running,
		"Active": active, "Fault": g.fault, "Probing": g.probing || g.bulkRunning || g.restoring,
	}
	var selected map[string]bool
	var health map[string]Health
	var fetching map[string]bool
	var tx *sql.Tx
	if page == "nodes" || page == "overview" {
		fetching = maps.Clone(g.fetching)
		if page == "overview" {
			selected = map[string]bool{active: true}
			health = make(map[string]Health, len(c.Order))
			c.Results = make(map[string]Results, len(c.Order))
			for _, id := range c.Order {
				selected[id] = true
			}
			for id := range selected {
				health[id] = g.health[id]
				c.Results[id] = g.cfg.Results[id]
			}
			state["Events"] = append([]Event{}, g.events...)
			state["LastSwitch"] = g.lastSwitch
		} else {
			var err error
			tx, err = g.db.Begin()
			if err != nil {
				g.mu.Unlock()
				return nil, err
			}
			c.Results = maps.Clone(c.Results)
			health = maps.Clone(g.health)
			state["Filters"] = append([]NodeFilter{}, c.Filters...)
			state["CanUndo"] = g.undo != nil
		}
		g.geoReaders.Add(1)
		defer g.geoReaders.Done()
	}
	geo := g.geo
	wgOK := g.wgOK
	g.mu.Unlock()

	if page == "overview" || page == "vpn" {
		ps, ok := peers(c)
		state["Peers"] = ps
		state["WireGuard"] = wgOK && ok
	}
	if page == "vpn" {
		state["Settings"] = object{"Host": c.Settings.Host, "Port": c.Settings.Port, "Subnet": c.Settings.Subnet}
		return state, nil
	}
	state["Settings"] = c.Settings
	state["Order"] = append([]string{}, c.Order...)
	if page == "settings" || page == "nodes" {
		state["Geo"] = geo.info()
	}
	if page == "settings" {
		state["DefaultDNS"] = defaultDNS()
		state["DefaultProbes"] = defaultProbes()
		state["WebAccess"] = webAccess()
	}
	var stats map[string]nodeStats
	if tx != nil {
		var err error
		stats, err = statistics(tx, at, active, since)
		if err != nil {
			return nil, err
		}
	}
	view := gateway{cfg: c, geo: geo}
	feeds := make([]object, 0, len(c.Feeds))
	for _, f := range c.Feeds {
		nodes := []object{}
		for _, n := range f.Nodes {
			if selected != nil && !selected[n.ID] {
				continue
			}
			item := object{"ID": n.ID, "Name": n.display(), "Provider": n.Provider}
			if page != "settings" {
				d := view.details(n.ID)
				item["Original"], item["Type"], item["UDP"] = n.Name, n.Proxy["type"], n.Proxy["udp"]
				item["Health"], item["Checks"] = health[n.ID], d
				item["Note"], item["Favorite"] = n.Note, n.Favorite
				if page == "nodes" {
					item["Group"] = filterGroupOf(c.Filters, f, n, health[n.ID], d)
					summary := stats[n.ID]
					if summary == nil {
						summary = emptyStats()
					}
					item["Stats"] = summary
				}
			}
			nodes = append(nodes, item)
		}
		feed := object{"ID": f.ID, "Name": f.Name, "Nodes": nodes}
		if page != "settings" {
			feed["Local"], feed["Updated"], feed["Error"] = f.local(), f.Updated, f.Error
			feed["Next"], feed["Hours"], feed["Remaining"] = f.nextUpdate(), f.Hours, f.Remaining
			feed["Expires"], feed["Pending"], feed["Fetching"] = f.Expires, len(f.Pending), fetching[f.ID]
			if page == "nodes" {
				feed["Changes"] = f.Changes
			}
		}
		feeds = append(feeds, feed)
	}
	state["Feeds"] = feeds
	return state, nil
}
