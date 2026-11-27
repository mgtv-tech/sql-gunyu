//go:build soak

package mysql

import (
	"database/sql"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

// SoakSnapshot contains read-only instrumentation available only in soak builds.
type SoakSnapshot struct {
	Pool                     sql.DBStats
	Tables                   db.SoakCacheSnapshot
	Optimization             cost.OptimizationCacheStats
	OptimizationEncodedBytes int64
}

// SoakInspect samples resources; it does not initialize online resources.
func (a *Agent) SoakInspect() SoakSnapshot {
	a.lifecycleMu.Lock()
	pool, tables, plans := a.db, a.tableCache, a.optimizationCache
	a.lifecycleMu.Unlock()
	s := SoakSnapshot{Tables: tables.SoakInspect(), Optimization: plans.SoakInspect(), OptimizationEncodedBytes: plans.SoakEncodedBytes()}
	if pool != nil {
		if p, e := pool.DB(); e == nil {
			s.Pool = p.Stats()
		}
	}
	return s
}

// SoakFlush exercises the configured persistence path in soak builds.
func (a *Agent) SoakFlush() error {
	a.lifecycleMu.Lock()
	c := a.optimizationCache
	a.lifecycleMu.Unlock()
	if c == nil {
		return nil
	}
	return c.Flush()
}
