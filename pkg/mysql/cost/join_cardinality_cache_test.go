package cost

import (
	"strings"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/require"
)

type joinCardinalityTestColumns struct{}

func (joinCardinalityTestColumns) GetTableColumns(_, table string) []string {
	switch strings.ToLower(table) {
	case "gc_users":
		return []string{"id", "city", "created_at"}
	case "gc_orders":
		return []string{"id", "user_id", "status", "created_at"}
	case "gc_logs":
		return []string{"id", "user_id", "level", "created_at"}
	default:
		return nil
	}
}

func (joinCardinalityTestColumns) GetPrimaryKeyColumns(_, _ string) []string {
	return []string{"id"}
}

func buildJoinCardinalityTestLogicalQuery(t *testing.T, sql string) *LogicalQuery {
	t.Helper()
	stmt, err := parser.ParseOneStmt(sql)
	require.NoError(t, err)
	custom := parser.ConvertTiDBStmtToCustom(stmt)
	custom.SetText(sql)
	root, err := explain.NewVirtualTableBuilder().
		WithDefaultDatabase("test").
		WithColumnProvider(joinCardinalityTestColumns{}).
		BuildVirtualTable(custom)
	require.NoError(t, err)
	logical, err := BuildLogicalQuery(custom, root)
	require.NoError(t, err)
	require.True(t, hasQueryCacheIdentity(logical), "query must have cache identity")
	return logical
}

func buildJoinCardinalityTestTableInfo(name string, totalRows int64, colStats []*db.ColumnStats, sampleTime time.Time, tag string) *db.TableInfo {
	meta := &db.TableMeta{
		Schema: "test",
		Name:   name,
		Rows:   totalRows,
	}
	stats := &db.TableStats{
		Database:    "test",
		Table:       name,
		TotalRows:   totalRows,
		TotalPages:  max(int64(1), totalRows/100),
		RowsPerPage: 100,
		Columns:     colStats,
		PageSamples: []*db.PageSample{
			{
				PageNumber:  1,
				RecordCount: 2,
				Rows: []map[string]any{
					{"id": int64(1), "tag": tag + "_a", "created_at": sampleTime},
					{"id": int64(2), "tag": tag + "_b", "created_at": sampleTime.Add(time.Hour)},
				},
			},
		},
	}
	stats.InitColumnsMap()
	info := db.NewTableInfo(meta)
	info.Stats = stats
	return info
}

func TestCachedJoinSubsetRowsIgnoresPageSamplesAndDetectsNDVMutations(t *testing.T) {
	const joinSQL = "SELECT u.id, o.id, l.id FROM gc_users u JOIN gc_orders o ON o.user_id = u.id JOIN gc_logs l ON l.user_id = u.id WHERE u.city = 'city_0042' AND o.status = 'PAID' AND l.level = 'ERROR'"

	query := buildJoinCardinalityTestLogicalQuery(t, joinSQL)
	require.Len(t, query.Tables, 3)
	require.Len(t, query.Joins, 2)

	t1 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	// Use exact powers of two for TotalRows, DistinctCount, and baseRows so
	// floating-point reciprocals in the independent join formula are exact.
	usersInfo := buildJoinCardinalityTestTableInfo("gc_users", 65536, []*db.ColumnStats{
		{Name: "id", DistinctCount: 65536},
		{Name: "city", DistinctCount: 128},
	}, t1, "u1")
	ordersInfo := buildJoinCardinalityTestTableInfo("gc_orders", 262144, []*db.ColumnStats{
		{Name: "id", DistinctCount: 262144},
		{Name: "user_id", DistinctCount: 32768},
		{Name: "status", DistinctCount: 8},
	}, t1, "o1")
	logsInfo := buildJoinCardinalityTestTableInfo("gc_logs", 524288, []*db.ColumnStats{
		{Name: "id", DistinctCount: 524288},
		{Name: "user_id", DistinctCount: 16384},
		{Name: "level", DistinctCount: 4},
	}, t1, "l1")

	infos := keyedTableInfos(map[string]*db.TableInfo{
		"gc_users":  usersInfo,
		"gc_orders": ordersInfo,
		"gc_logs":   logsInfo,
	})
	backend := NewInternalWhatIfBackend(nil, infos)

	baseRows := make([]int64, len(query.Tables))
	for _, tbl := range query.Tables {
		switch strings.ToLower(tbl.RealName) {
		case "gc_users":
			baseRows[tbl.ID] = 1024
		case "gc_orders":
			baseRows[tbl.ID] = 16384
		case "gc_logs":
			baseRows[tbl.ID] = 32768
		default:
			t.Fatalf("unexpected logical table %q", tbl.RealName)
		}
	}
	fullMask := (1 << len(query.Tables)) - 1

	// Independent formula:
	//   baseRows[u]*baseRows[o]*baseRows[l] / (max(ndv_u, ndv_o) * max(ndv_u, ndv_l))
	//   = (2^10 * 2^14 * 2^15) / (max(2^16, 2^15) * max(2^16, 2^14))
	//   = 2^39 / (2^16 * 2^16) = 2^7 = 128.
	rows, _, _ := backend.cachedJoinSubsetRows(query, baseRows)
	stats := backend.CacheStats()
	require.Equal(t, int64(1), stats.CardinalityMisses)
	require.Equal(t, int64(0), stats.CardinalityHits)
	require.Equal(t, int64(128), rows[fullMask])

	// Replace PageSamples with completely different sampled rows and timestamps
	// while keeping TotalRows and join-column DistinctCount unchanged.
	// Join subset cardinality does not depend on raw PageSamples, so this must hit.
	t2 := time.Date(2026, 7, 15, 9, 30, 0, 0, time.UTC)
	usersInfo.Stats.PageSamples = []*db.PageSample{
		{PageNumber: 9, RecordCount: 1, Rows: []map[string]any{{"id": int64(999), "city": "tokyo", "created_at": t2}}},
	}
	ordersInfo.Stats.PageSamples = []*db.PageSample{
		{PageNumber: 10, RecordCount: 1, Rows: []map[string]any{{"id": int64(888), "user_id": int64(77), "created_at": t2.Add(2 * time.Hour)}}},
	}
	logsInfo.Stats.PageSamples = []*db.PageSample{
		{PageNumber: 11, RecordCount: 1, Rows: []map[string]any{{"id": int64(777), "user_id": int64(66), "created_at": t2.Add(3 * time.Hour)}}},
	}

	rows, _, _ = backend.cachedJoinSubsetRows(query, baseRows)
	stats = backend.CacheStats()
	require.Equal(t, int64(1), stats.CardinalityHits, "replacing PageSamples must hit join cardinality cache")
	require.Equal(t, int64(1), stats.CardinalityMisses, "replacing PageSamples must not invalidate join cardinality cache")
	require.Equal(t, int64(128), rows[fullMask])

	// Counterexample 1: mutating DistinctCount of gc_orders.user_id from 2^15 to 2^18
	// changes max(ndv_u, ndv_o) from 2^16 to 2^18 => 2^39 / (2^18 * 2^16) = 32.
	ordersInfo.GetColumnStats("user_id").DistinctCount = 262144
	rows, _, _ = backend.cachedJoinSubsetRows(query, baseRows)
	stats = backend.CacheStats()
	require.Equal(t, int64(2), stats.CardinalityMisses)
	require.Equal(t, int64(1), stats.CardinalityHits)
	require.Equal(t, int64(32), rows[fullMask])

	// Counterexample 2: mutating TotalRows (and Meta.Rows) of gc_users below
	// DistinctCount (65536 -> 32768) changes ndv_u = min(DistinctCount, TotalRows)
	// from 2^16 to 2^15, changing max(ndv_u, ndv_l) from 2^16 to 2^15 =>
	// 2^39 / (2^18 * 2^15) = 64.
	usersInfo.Meta.Rows = 32768
	usersInfo.Stats.TotalRows = 32768
	rows, _, _ = backend.cachedJoinSubsetRows(query, baseRows)
	stats = backend.CacheStats()
	require.Equal(t, int64(3), stats.CardinalityMisses)
	require.Equal(t, int64(1), stats.CardinalityHits)
	require.Equal(t, int64(64), rows[fullMask])

	// Counterexample 3: clear ColumnStats on gc_logs.user_id and supply a fallback
	// index on gc_logs with leading column user_id, then mutate PrefixCardinalities[0].
	logsInfo.Stats.Columns = []*db.ColumnStats{
		{Name: "id", DistinctCount: 524288},
		{Name: "level", DistinctCount: 4},
	}
	logsInfo.Stats.InitColumnsMap()
	require.Nil(t, logsInfo.GetColumnStats("user_id"))

	idxStats := &db.IndexStats{
		Name:                "idx_logs_user_id",
		Cardinality:         65536,
		PrefixCardinalities: []int64{65536},
	}
	logsInfo.Indexes = []*db.TableIndexInfo{
		{
			Meta: &db.TableIndexMeta{
				Table: "gc_logs",
				Name:  "idx_logs_user_id",
				Columns: []*db.IndexColMeta{
					{IndexName: "idx_logs_user_id", ColumnName: "user_id", ColumnNameL: "user_id", SeqInIndex: 1},
				},
			},
			Stats: idxStats,
		},
	}
	vIdxs := logsInfo.GetVirtualIndexes()
	require.Len(t, vIdxs, 1)
	require.Equal(t, []int64{65536}, vIdxs[0].Statistics.PrefixCardinalities)

	// With fallback index PrefixCardinalities[0] = 2^16:
	// max(ndv_u=2^15, ndv_l=2^16) = 2^16 => 2^39 / (2^18 * 2^16) = 32.
	rows, _, _ = backend.cachedJoinSubsetRows(query, baseRows)
	stats = backend.CacheStats()
	require.Equal(t, int64(4), stats.CardinalityMisses)
	require.Equal(t, int64(32), rows[fullMask])

	// Mutating VirtualIndex.Statistics.PrefixCardinalities[0] from 2^16 to 2^17
	// (while keeping Cardinality unchanged) must miss and yield 2^39 / (2^18 * 2^17) = 16.
	vIdxs[0].Statistics.PrefixCardinalities[0] = 131072
	rows, _, _ = backend.cachedJoinSubsetRows(query, baseRows)
	stats = backend.CacheStats()
	require.Equal(t, int64(5), stats.CardinalityMisses)
	require.Equal(t, int64(16), rows[fullMask])

	// Qualifying variant: CTE output column resolves through resolveCTEOutputColumn
	// to gc_users.id. Replacing PageSamples on gc_users must hit cardinalityCache,
	// while mutating gc_users.id DistinctCount must miss and update the estimate.
	t.Run("cte_output_column", func(t *testing.T) {
		const cteSQL = "WITH cte_u AS (SELECT id FROM gc_users) SELECT c.id, o.id FROM cte_u c JOIN gc_orders o ON o.user_id = c.id"
		cteQuery := buildJoinCardinalityTestLogicalQuery(t, cteSQL)
		require.Len(t, cteQuery.Tables, 2)
		require.Len(t, cteQuery.Joins, 1)

		cteUsers := buildJoinCardinalityTestTableInfo("gc_users", 65536, []*db.ColumnStats{
			{Name: "id", DistinctCount: 65536},
		}, t1, "cte_u1")
		cteOrders := buildJoinCardinalityTestTableInfo("gc_orders", 262144, []*db.ColumnStats{
			{Name: "id", DistinctCount: 262144},
			{Name: "user_id", DistinctCount: 16384},
		}, t1, "cte_o1")
		cteBackend := NewInternalWhatIfBackend(nil, keyedTableInfos(map[string]*db.TableInfo{
			"gc_users":  cteUsers,
			"gc_orders": cteOrders,
		}))

		cteBaseRows := make([]int64, len(cteQuery.Tables))
		for _, tbl := range cteQuery.Tables {
			if tbl.CTEName != "" {
				cteBaseRows[tbl.ID] = 2048
			} else {
				cteBaseRows[tbl.ID] = 32768
			}
		}
		cteFullMask := (1 << len(cteQuery.Tables)) - 1

		// 2^11 * 2^15 / max(2^16, 2^14) = 2^26 / 2^16 = 1024.
		cteRows, _, _ := cteBackend.cachedJoinSubsetRows(cteQuery, cteBaseRows)
		cteStats := cteBackend.CacheStats()
		require.Equal(t, int64(1), cteStats.CardinalityMisses)
		require.Equal(t, int64(0), cteStats.CardinalityHits)
		require.Equal(t, int64(1024), cteRows[cteFullMask])

		// Replace PageSamples on gc_users -> must hit cache.
		cteUsers.Stats.PageSamples = []*db.PageSample{
			{PageNumber: 42, RecordCount: 1, Rows: []map[string]any{{"id": int64(4242), "created_at": t2}}},
		}
		cteRows, _, _ = cteBackend.cachedJoinSubsetRows(cteQuery, cteBaseRows)
		cteStats = cteBackend.CacheStats()
		require.Equal(t, int64(1), cteStats.CardinalityHits, "replacing PageSamples on CTE source table must hit cardinality cache")
		require.Equal(t, int64(1), cteStats.CardinalityMisses)
		require.Equal(t, int64(1024), cteRows[cteFullMask])

		// Mutate gc_users.id DistinctCount from 2^16 to 2^15 -> must miss cache
		// and yield 2^11 * 2^15 / max(2^15, 2^14) = 2^26 / 2^15 = 2048.
		cteUsers.GetColumnStats("id").DistinctCount = 32768
		cteRows, _, _ = cteBackend.cachedJoinSubsetRows(cteQuery, cteBaseRows)
		cteStats = cteBackend.CacheStats()
		require.Equal(t, int64(2), cteStats.CardinalityMisses)
		require.Equal(t, int64(1), cteStats.CardinalityHits)
		require.Equal(t, int64(2048), cteRows[cteFullMask])
	})
}
