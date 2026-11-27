package cost

import (
	"math"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/stretchr/testify/require"
)

func buildDenseIntConsistencyTable(name string, rows int64, colMeta *db.TableColumnMeta, colStats *db.ColumnStats, idxCard int64) (*db.TableInfo, *db.VirtualIndex) {
	meta := &db.TableMeta{
		Schema:  "test",
		Name:    name,
		Rows:    rows,
		Columns: []*db.TableColumnMeta{colMeta},
	}
	stats := &db.TableStats{
		Database:    "test",
		Table:       name,
		TotalRows:   rows,
		TotalPages:  max(int64(1), rows/100),
		RowsPerPage: 100,
		Columns:     []*db.ColumnStats{colStats},
	}
	stats.InitColumnsMap()
	info := db.NewTableInfo(meta)
	info.Stats = stats
	info.Columns = []*db.TableColumnInfo{{Meta: colMeta, Stats: colStats}}
	var vidx *db.VirtualIndex
	if idxCard > 0 {
		idxMeta := &db.TableIndexMeta{
			Table: name,
			Name:  "idx_" + name + "_" + colMeta.NameL,
			Columns: []*db.IndexColMeta{{
				IndexName:   "idx_" + name + "_" + colMeta.NameL,
				ColumnName:  colMeta.Name,
				ColumnNameL: colMeta.NameL,
				SeqInIndex:  1,
				Cardinality: idxCard,
			}},
		}
		idxStats := &db.IndexStats{
			Name:                idxMeta.Name,
			Cardinality:         idxCard,
			PrefixCardinalities: []int64{idxCard},
		}
		info.Indexes = []*db.TableIndexInfo{{Meta: idxMeta, Stats: idxStats}}
		vidx = info.GetVirtualIndexes()[0]
	}
	return info, vidx
}

func TestColumnNDVConsistentWithRefPrefixFanoutDenseIntegerBound(t *testing.T) {
	t.Run("column stats path matches refPrefixFanout dense integer bound", func(t *testing.T) {
		colMeta := &db.TableColumnMeta{
			Name: "user_id", NameL: "user_id",
			DataType: "bigint", ColumnType: "bigint",
			DataTypeClass: db.ColumnDataTypeInt,
		}
		colStats := &db.ColumnStats{
			Name:          "user_id",
			DataType:      "bigint",
			DistinctCount: 78451,
			MinValue:      int64(1),
			MaxValue:      int64(50000),
		}
		ordersInfo, idx := buildDenseIntConsistencyTable("orders", 200000, colMeta, colStats, 78451)
		infos := keyedTableInfos(map[string]*db.TableInfo{"orders": ordersInfo})
		backend := NewInternalWhatIfBackend(nil, infos)
		tbl := &LogicalTable{ID: 0, RealName: "orders", Alias: "o"}

		ndv, conf, warn := backend.columnNDV(tbl, "user_id")
		require.Empty(t, warn)
		require.Equal(t, 0.85, conf)
		require.Equal(t, float64(50000), ndv, "columnNDV must clamp dense integer domain [1,50000] instead of keeping 78451")

		fanout := refPrefixFanout(ordersInfo, idx, 1)
		require.InDelta(t, float64(ordersInfo.GetTableRows())/ndv, fanout.mean, 1e-9,
			"columnNDV and refPrefixFanout must agree on dense integer fanout")
	})

	t.Run("leading index fallback also applies dense integer bound", func(t *testing.T) {
		colMeta := &db.TableColumnMeta{
			Name: "user_id", NameL: "user_id",
			DataType: "bigint", ColumnType: "bigint",
			DataTypeClass: db.ColumnDataTypeInt,
		}
		colStats := &db.ColumnStats{
			Name:          "user_id",
			DataType:      "bigint",
			DistinctCount: 0, // force leading-index fallback
			MinValue:      int64(1),
			MaxValue:      int64(50000),
		}
		ordersInfo, idx := buildDenseIntConsistencyTable("orders", 200000, colMeta, colStats, 78451)
		infos := keyedTableInfos(map[string]*db.TableInfo{"orders": ordersInfo})
		backend := NewInternalWhatIfBackend(nil, infos)
		tbl := &LogicalTable{ID: 0, RealName: "orders", Alias: "o"}

		ndv, conf, warn := backend.columnNDV(tbl, "user_id")
		require.Empty(t, warn)
		require.Equal(t, 0.75, conf)
		require.Equal(t, float64(50000), ndv)

		fanout := refPrefixFanout(ordersInfo, idx, 1)
		require.InDelta(t, float64(ordersInfo.GetTableRows())/ndv, fanout.mean, 1e-9)
	})

	t.Run("qualifying variant: 3-table join uses consistent bounded NDV across edges", func(t *testing.T) {
		const joinSQL = "SELECT u.id, o.id, l.id FROM gc_users u JOIN gc_orders o ON o.user_id = u.id JOIN gc_logs l ON l.user_id = u.id WHERE u.city = 'city_0042' AND o.status = 'PAID' AND l.level = 'ERROR'"
		query := buildJoinCardinalityTestLogicalQuery(t, joinSQL)

		mkTable := func(name string, rows int64, cols []*db.TableColumnMeta, stats []*db.ColumnStats) *db.TableInfo {
			meta := &db.TableMeta{Schema: "test", Name: name, Rows: rows, Columns: cols}
			ts := &db.TableStats{Database: "test", Table: name, TotalRows: rows, TotalPages: max(int64(1), rows/100), RowsPerPage: 100, Columns: stats}
			ts.InitColumnsMap()
			info := db.NewTableInfo(meta)
			info.Stats = ts
			return info
		}

		// Use exact powers of two for domain and baseRows so IEEE-754 float64
		// reciprocals (1/32768) are exact under clampRows (math.Ceil).
		usersInfo := mkTable("gc_users", 32768,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
				{Name: "city", NameL: "city", DataType: "varchar", DataTypeClass: db.ColumnDataTypeString},
			},
			[]*db.ColumnStats{
				{Name: "id", DataType: "bigint", DistinctCount: 32768, MinValue: int64(1), MaxValue: int64(32768)},
				{Name: "city", DataType: "varchar", DistinctCount: 64},
			})
		ordersInfo := mkTable("gc_orders", 131072,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
				{Name: "user_id", NameL: "user_id", DataType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
				{Name: "status", NameL: "status", DataType: "varchar", DataTypeClass: db.ColumnDataTypeString},
			},
			[]*db.ColumnStats{
				{Name: "id", DataType: "bigint", DistinctCount: 131072},
				{Name: "user_id", DataType: "bigint", DistinctCount: 48000, MinValue: int64(1), MaxValue: int64(32768)},
				{Name: "status", DataType: "varchar", DistinctCount: 4},
			})
		logsInfo := mkTable("gc_logs", 262144,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
				{Name: "user_id", NameL: "user_id", DataType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
				{Name: "level", NameL: "level", DataType: "varchar", DataTypeClass: db.ColumnDataTypeString},
			},
			[]*db.ColumnStats{
				{Name: "id", DataType: "bigint", DistinctCount: 262144},
				{Name: "user_id", DataType: "bigint", DistinctCount: 40000, MinValue: int64(1), MaxValue: int64(32768)},
				{Name: "level", DataType: "varchar", DistinctCount: 4},
			})

		infos := keyedTableInfos(map[string]*db.TableInfo{
			"gc_users":  usersInfo,
			"gc_orders": ordersInfo,
			"gc_logs":   logsInfo,
		})
		backend := NewInternalWhatIfBackend(nil, infos)
		baseRows := make([]int64, len(query.Tables))
		for _, tbl := range query.Tables {
			switch tbl.RealName {
			case "gc_users":
				baseRows[tbl.ID] = 512
			case "gc_orders":
				baseRows[tbl.ID] = 32768
			case "gc_logs":
				baseRows[tbl.ID] = 65536
			}
		}
		rowsByMask, _, _ := backend.estimateJoinSubsetRows(query, baseRows)
		fullMask := (1 << len(query.Tables)) - 1
		// Expected with consistent dense-bounded NDV=32768 on both edges:
		// 512 * 32768 * 65536 / (32768 * 32768) = 1024 (exact in float64).
		require.Equal(t, int64(1024), rowsByMask[fullMask])
	})

	t.Run("counterexample: sparse integer domain stays unchanged", func(t *testing.T) {
		colMeta := &db.TableColumnMeta{
			Name: "user_id", NameL: "user_id",
			DataType: "bigint", ColumnType: "bigint",
			DataTypeClass: db.ColumnDataTypeInt,
		}
		colStats := &db.ColumnStats{
			Name:          "user_id",
			DataType:      "bigint",
			DistinctCount: 10000, // domain/estimate = 50000/10000 = 5.0 > 1.5
			MinValue:      int64(1),
			MaxValue:      int64(50000),
		}
		ordersInfo, _ := buildDenseIntConsistencyTable("orders", 200000, colMeta, colStats, 10000)
		infos := keyedTableInfos(map[string]*db.TableInfo{"orders": ordersInfo})
		backend := NewInternalWhatIfBackend(nil, infos)
		tbl := &LogicalTable{ID: 0, RealName: "orders", Alias: "o"}

		ndv, _, _ := backend.columnNDV(tbl, "user_id")
		require.Equal(t, float64(10000), ndv)
	})

	t.Run("counterexample: varchar column with numeric strings does not apply integer bound", func(t *testing.T) {
		colMeta := &db.TableColumnMeta{
			Name: "code", NameL: "code",
			DataType: "varchar", ColumnType: "varchar(32)",
			DataTypeClass: db.ColumnDataTypeString,
		}
		colStats := &db.ColumnStats{
			Name:          "code",
			DataType:      "varchar",
			DistinctCount: 78451,
			MinValue:      "1",
			MaxValue:      "50000",
		}
		ordersInfo, _ := buildDenseIntConsistencyTable("orders", 200000, colMeta, colStats, 78451)
		infos := keyedTableInfos(map[string]*db.TableInfo{"orders": ordersInfo})
		backend := NewInternalWhatIfBackend(nil, infos)
		tbl := &LogicalTable{ID: 0, RealName: "orders", Alias: "o"}

		ndv, _, _ := backend.columnNDV(tbl, "code")
		require.Equal(t, math.Min(78451, 200000), ndv)
	})
}
