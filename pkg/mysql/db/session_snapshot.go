package db

import (
	"strconv"
	"strings"

	"gorm.io/gorm"
)

// CostConstants holds immutable MySQL server and engine cost constant overrides
// observed once per request from mysql.server_cost and mysql.engine_cost.
type CostConstants struct {
	HasRowEvaluateCost           bool
	RowEvaluateCost              float64
	HasKeyCompareCost            bool
	KeyCompareCost               float64
	HasDiskTempTableCreateCost   bool
	DiskTempTableCreateCost      float64
	HasDiskTempTableRowCost      bool
	DiskTempTableRowCost         float64
	HasMemoryTempTableCreateCost bool
	MemoryTempTableCreateCost    float64
	HasMemoryTempTableRowCost    bool
	MemoryTempTableRowCost       float64
	HasMemoryBlockReadCost       bool
	MemoryBlockReadCost          float64
	HasIOBlockReadCost           bool
	IOBlockReadCost              float64
}

// OnlineSessionFreezeOptions selects which live session values should be read
// once and frozen before releasing the request's pinned DB connection.
type OnlineSessionFreezeOptions struct {
	CostConstants    bool
	SortBufferSize   bool
	OptimizerSession bool
}

type serverCostRow struct {
	CostName     string   `gorm:"column:cost_name"`
	CostValue    *float64 `gorm:"column:cost_value"`
	DefaultValue float64  `gorm:"column:default_value"`
}

type engineCostRow struct {
	EngineName   string   `gorm:"column:engine_name"`
	CostName     string   `gorm:"column:cost_name"`
	CostValue    *float64 `gorm:"column:cost_value"`
	DefaultValue float64  `gorm:"column:default_value"`
}

// HasOnlineSession reports whether this DBContext observed a live database
// session, including after detaching the pinned connection for unpinned pool
// metadata loading or offline computation.
func (ctx *DBContext) HasOnlineSession() bool {
	return ctx != nil && (ctx.db != nil || ctx.frozenOnline)
}

func (ctx *DBContext) costConfigDB() *gorm.DB {
	if ctx == nil {
		return nil
	}
	if ctx.db != nil {
		return ctx.db
	}
	return ctx.globalConfigDB
}

// SessionCostConstants reads mysql.server_cost and mysql.engine_cost at most
// once per DBContext and returns an immutable snapshot of observed overrides.
// After metadata freeze, it may borrow a single connection from the unpinned
// pool on first actual cost consumer access and release it immediately.
func (ctx *DBContext) SessionCostConstants() CostConstants {
	if ctx == nil || !ctx.HasOnlineSession() {
		return CostConstants{}
	}
	gormDB := ctx.costConfigDB()
	if gormDB == nil {
		return ctx.costConstants
	}
	ctx.costConstantsOnce.Do(func() {
		if ctx.Context != nil && ctx.Context.Err() != nil {
			return
		}
		ctx.costConstants = readSessionCostConstants(ctx, gormDB)
	})
	return ctx.costConstants
}

func readSessionCostConstants(ctx *DBContext, gormDB *gorm.DB) CostConstants {
	var out CostConstants
	if ctx == nil || gormDB == nil {
		return out
	}
	version := &ctx.Version
	if !version.IsValid() || version.IsMariaDB() {
		return out
	}
	if version.Major < 5 || (version.Major == 5 && version.Minor < 7) {
		return out
	}
	if ctx.Context != nil {
		gormDB = gormDB.WithContext(ctx.Context)
	}
	var serverCosts []serverCostRow
	if err := gormDB.Raw("SELECT cost_name, cost_value, default_value FROM mysql.server_cost").Scan(&serverCosts).Error; err == nil {
		for _, row := range serverCosts {
			value := row.DefaultValue
			if row.CostValue != nil {
				value = *row.CostValue
			}
			switch row.CostName {
			case "row_evaluate_cost":
				out.RowEvaluateCost = value
				out.HasRowEvaluateCost = true
			case "key_compare_cost":
				out.KeyCompareCost = value
				out.HasKeyCompareCost = true
			case "disk_temptable_create_cost":
				out.DiskTempTableCreateCost = value
				out.HasDiskTempTableCreateCost = true
			case "disk_temptable_row_cost":
				out.DiskTempTableRowCost = value
				out.HasDiskTempTableRowCost = true
			case "memory_temptable_create_cost":
				out.MemoryTempTableCreateCost = value
				out.HasMemoryTempTableCreateCost = true
			case "memory_temptable_row_cost":
				out.MemoryTempTableRowCost = value
				out.HasMemoryTempTableRowCost = true
			}
		}
	}

	var engineCosts []engineCostRow
	if err := gormDB.Raw("SELECT engine_name, cost_name, cost_value, default_value FROM mysql.engine_cost WHERE engine_name IN ('default', 'InnoDB') ORDER BY engine_name DESC").Scan(&engineCosts).Error; err == nil {
		for _, row := range engineCosts {
			value := row.DefaultValue
			if row.CostValue != nil {
				value = *row.CostValue
			}
			switch row.CostName {
			case "memory_block_read_cost":
				out.MemoryBlockReadCost = value
				out.HasMemoryBlockReadCost = true
			case "io_block_read_cost":
				out.IOBlockReadCost = value
				out.HasIOBlockReadCost = true
			}
		}
	}
	return out
}

// SessionSortBufferSize reads sort_buffer_size at most once per DBContext and
// returns the cached positive byte size when observed.
func (ctx *DBContext) SessionSortBufferSize() (int64, bool) {
	if ctx == nil || !ctx.HasOnlineSession() {
		return 0, false
	}
	gormDB := ctx.costConfigDB()
	if gormDB == nil {
		return ctx.sortBufferSize, ctx.sortBufferKnown
	}
	ctx.sortBufferOnce.Do(func() {
		if ctx.Context != nil && ctx.Context.Err() != nil {
			return
		}
		raw, err := GetSystemVariable(ctx.Context, gormDB, SysVarSortBufferSize)
		if err != nil {
			return
		}
		size, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil || size <= 0 {
			return
		}
		ctx.sortBufferSize = size
		ctx.sortBufferKnown = true
	})
	return ctx.sortBufferSize, ctx.sortBufferKnown
}

// SnapshotOptimizerSession reads @@optimizer_switch and
// @@SESSION.max_heap_table_size once on the pinned session connection.
func (ctx *DBContext) SnapshotOptimizerSession() {
	if ctx == nil || ctx.db == nil || ctx.sessionDetached {
		return
	}
	_, _ = ctx.ensureOptimizerSession()
}

// DetachPinnedConnection detaches the pinned session connection so it cannot
// outlive its gorm.Connection callback while preserving online-session identity.
func (ctx *DBContext) DetachPinnedConnection() {
	if ctx == nil {
		return
	}
	if ctx.db != nil {
		ctx.frozenOnline = true
		ctx.sessionDetached = true
		ctx.db = nil
	}
}

// AttachPool binds an unpinned pool handle for explicit-schema metadata and
// statistics loading after the pinned session connection has been released.
func (ctx *DBContext) AttachPool(poolDB *gorm.DB) {
	if ctx == nil {
		return
	}
	ctx.db = poolDB
	if poolDB != nil {
		ctx.frozenOnline = true
	}
}

// FreezeMetadataForOffline detaches table metadata DB access while retaining an
// optional unpinned pool handle solely for lazy single-shot global cost config
// queries (mysql.server_cost, mysql.engine_cost, sort_buffer_size).
func (ctx *DBContext) FreezeMetadataForOffline(globalPool *gorm.DB) {
	if ctx == nil {
		return
	}
	ctx.frozenOnline = true
	ctx.sessionDetached = true
	ctx.db = nil
	ctx.globalConfigDB = globalPool
}

// FreezeOnlineSession eagerly snapshots the selected session settings while
// still on the pinned connection, then detaches all DB handles so offline
// computation performs zero database I/O.
func (ctx *DBContext) FreezeOnlineSession(opts OnlineSessionFreezeOptions) {
	if ctx == nil || ctx.db == nil {
		return
	}
	if opts.CostConstants {
		_ = ctx.SessionCostConstants()
	}
	if opts.SortBufferSize {
		_, _ = ctx.SessionSortBufferSize()
	}
	if opts.OptimizerSession {
		_, _ = ctx.ensureOptimizerSession()
	}
	ctx.frozenOnline = true
	ctx.sessionDetached = true
	ctx.db = nil
	ctx.globalConfigDB = nil
}
