package main

import (
	"database/sql"
	"fmt"
	"time"

	_ "github.com/go-sql-driver/mysql" // register mysql driver for sql.Open

	"mchost/internal/clustersvc"
	"mchost/internal/dbprov"
)

// buildDatabaseOps constructs a clustersvc.DatabaseOps backed by a MariaDB
// admin connection when cfg.Enabled is true.  Returns (nil, nil) when
// Enabled=false so callers can treat nil as "feature inactive on this node"
// and skip wiring WithDatabaseOps / SetDatabaseOps entirely.
//
// The returned value satisfies both clustersvc.DatabaseOps (used by
// NewNodeServer/WithDatabaseOps on agents) and cluster.LocalDatabaseOps
// (used by localNode.SetDatabaseOps on the co-located control node) because
// both interfaces share the same method set — Go structural typing handles
// this at the call sites without a cast.
func buildDatabaseOps(cfg dbConfig) (clustersvc.DatabaseOps, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if cfg.AdminDSN == "" {
		return nil, fmt.Errorf("dataPlane.database.adminDsn is required when database is enabled")
	}
	if cfg.PluginHost == "" {
		return nil, fmt.Errorf("dataPlane.database.pluginHost is required when database is enabled")
	}
	db, err := sql.Open("mysql", cfg.AdminDSN)
	if err != nil {
		return nil, fmt.Errorf("dataPlane.database: sql.Open: %w", err)
	}
	// Small pool — the admin connection is used only for provisioning DDL, not
	// for game traffic.  3-minute lifetime avoids stale connections across
	// MariaDB server restarts.
	db.SetConnMaxLifetime(3 * time.Minute)
	db.SetMaxOpenConns(4)

	prov := dbprov.New(db)
	return clustersvc.NewAgentDatabaseOps(prov, cfg.PluginHost, int32(cfg.PluginPort)), nil
}
