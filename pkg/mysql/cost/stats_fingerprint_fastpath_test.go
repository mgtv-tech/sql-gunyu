package cost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/internal/analysisctx"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestComposeStatsFingerprintPrecomputedMatchesLiveAndHandlesCancellation(t *testing.T) {
	cache := db.NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)

	ts := time.Date(2026, 5, 1, 10, 20, 30, 0, time.UTC)
	buildTable := func(name string, rows int64) *db.TableInfo {
		cols := []*db.TableColumnMeta{
			{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
			{Name: "city", NameL: "city", DataType: "varchar", ColumnType: "varchar(64)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
		}
		colMap := collections.NewMap[string, *db.TableColumnMeta]()
		for _, c := range cols {
			colMap.Set(c.NameL, c)
		}
		meta := &db.TableMeta{
			Schema:    "test",
			Name:      name,
			Rows:      rows,
			Engine:    "InnoDB",
			Columns:   cols,
			ColumnMap: colMap,
		}
		stats := &db.TableStats{
			Database:    "test",
			Table:       name,
			TotalRows:   rows,
			TotalPages:  max(int64(1), rows/100),
			RowsPerPage: 100,
			Columns:     []*db.ColumnStats{{Name: "id", DistinctCount: rows}, {Name: "city", DistinctCount: 50}},
			PageSamples: []*db.PageSample{
				{
					PageNumber:  1,
					RecordCount: 2,
					Rows: []map[string]any{
						{"id": int64(1), "city": "alpha", "created_at": ts},
						{"id": int64(2), "city": "beta", "created_at": ts.Add(time.Hour)},
					},
				},
			},
		}
		stats.InitColumnsMap()
		info := db.NewTableInfo(meta)
		info.Stats = stats
		return info
	}

	usersSeed := buildTable("gc_users", 10000)
	ordersSeed := buildTable("gc_orders", 20000)
	cache.SetTableInfo("test", "gc_users", usersSeed)
	cache.SetTableInfo("test", "gc_orders", ordersSeed)

	req := db.NewDBContextForRequestWithVersion(
		analysisctx.WithSharedSamples(context.Background()),
		nil, "test", cache.Canonicalizer(), cache, util.ParseVersion("8.0.46"),
	)
	usersKey := req.RelationKey("test", "gc_users")
	ordersKey := req.RelationKey("test", "gc_orders")

	borrowedUsers, err := req.GetTableInfoForAnalysis("test", "gc_users")
	require.NoError(t, err)
	borrowedOrders, err := req.GetTableInfoForAnalysis("test", "gc_orders")
	require.NoError(t, err)
	borrowedInfos := map[relation.Key]*db.TableInfo{
		usersKey:  borrowedUsers,
		ordersKey: borrowedOrders,
	}

	usersFP, usersCacheable, usersOK := req.PrecomputedSnapshotFingerprint(usersKey, borrowedUsers)
	require.True(t, usersOK)
	require.True(t, usersCacheable)
	ordersFP, ordersCacheable, ordersOK := req.PrecomputedSnapshotFingerprint(ordersKey, borrowedOrders)
	require.True(t, ordersOK)
	require.True(t, ordersCacheable)

	// Verify exact Merkle composition order: key.Encode() is length-prefixed,
	// so "4:test8:gc_users" sorts before "4:test9:gc_orders".
	merkleInput := fmt.Sprintf("%s:%s|%s:%s", usersKey.Encode(), usersFP, ordersKey.Encode(), ordersFP)
	sum := sha256.Sum256([]byte(merkleInput))
	want := hex.EncodeToString(sum[:8])

	require.Equal(t, want, composeStatsFingerprint(req, borrowedInfos))
	require.Equal(t, want, composeStatsFingerprint(nil, borrowedInfos))
	require.Equal(t, want, TableStatsVersion(borrowedInfos))
	require.Equal(t, want, AnalysisTableStatsVersion(req, borrowedInfos))
	require.Equal(t, want, OrderedProbeStatisticsIdentity(borrowedInfos))

	// Mutating a writable copy changes the composed fingerprint.
	ordinary := db.NewDBContextForRequestWithVersion(
		context.Background(), nil, "test", cache.Canonicalizer(), cache, util.ParseVersion("8.0.46"),
	)
	writableUsers, err := ordinary.GetTableInfoWithSamples("test", "gc_users")
	require.NoError(t, err)
	writableUsers.Stats.PageSamples[0].Rows[0]["city"] = "gamma"
	mutatedInfos := map[relation.Key]*db.TableInfo{
		usersKey:  writableUsers,
		ordersKey: borrowedOrders,
	}
	require.NotEqual(t, want, composeStatsFingerprint(ordinary, mutatedInfos))

	// Canceled context must short-circuit and return "".
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	canceledDB := db.NewDBContextForRequestWithVersion(
		analysisctx.WithSharedSamples(canceledCtx),
		nil, "test", cache.Canonicalizer(), cache, util.ParseVersion("8.0.46"),
	)
	require.Empty(t, composeStatsFingerprint(canceledDB, borrowedInfos))
	require.Empty(t, AnalysisTableStatsVersion(canceledDB, borrowedInfos))
}

func TestInternalWhatIfBackendFreezeSnapshotIdentity(t *testing.T) {
	const querySQL = "SELECT u.id FROM gc_users u WHERE u.city = 'city_0042'"
	query := buildJoinCardinalityTestLogicalQuery(t, querySQL)

	makeUsersInfo := func(matchCount int) *db.TableInfo {
		rows := make([]map[string]any, 0, 20)
		for i := 0; i < 20; i++ {
			city := "city_other"
			if i < matchCount {
				city = "city_0042"
			}
			rows = append(rows, map[string]any{"id": int64(i + 1), "city": city})
		}
		cols := []*db.TableColumnMeta{
			{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
			{Name: "city", NameL: "city", DataType: "varchar", ColumnType: "varchar(64)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
		}
		colMap := collections.NewMap[string, *db.TableColumnMeta]()
		for _, c := range cols {
			colMap.Set(c.NameL, c)
		}
		meta := &db.TableMeta{
			Schema:    "test",
			Name:      "gc_users",
			Rows:      100000,
			Engine:    "InnoDB",
			Columns:   cols,
			ColumnMap: colMap,
		}
		stats := &db.TableStats{
			Database:    "test",
			Table:       "gc_users",
			TotalRows:   100000,
			TotalPages:  1000,
			RowsPerPage: 100,
			Columns: []*db.ColumnStats{
				{Name: "id", DistinctCount: 100000},
				{Name: "city", DistinctCount: 20},
			},
			PageSamples: []*db.PageSample{{PageNumber: 1, RecordCount: len(rows), Rows: rows}},
		}
		stats.InitColumnsMap()
		info := db.NewTableInfo(meta)
		info.Stats = stats
		return info
	}

	t.Run("counterexample_default_backend_revalidates_mutations", func(t *testing.T) {
		usersInfo := makeUsersInfo(2) // 10% selectivity
		infos := keyedTableInfos(map[string]*db.TableInfo{"gc_users": usersInfo})
		design := NewPhysicalDesign(infos)
		idx := db.NewVirtualIndex("gc_users", "idx_city", []string{"city"}, &db.IndexStats{
			Name: "idx_city", Cardinality: 20, PrefixCardinalities: []int64{20},
		})
		design.Tables[tableKey("gc_users")].AddedIndexes = []*db.VirtualIndex{idx}

		backend := NewInternalWhatIfBackend(nil, infos)
		opts := RecommendationOptimizeOptions()

		plan1, err := backend.Optimize(context.Background(), query, design, opts)
		require.NoError(t, err)
		require.NotNil(t, plan1)
		require.True(t, plan1.Valid)
		require.Equal(t, int64(1), backend.CacheStats().PlanMisses)
		require.Equal(t, int64(0), backend.CacheStats().PlanHits)

		// Mutate unregistered TableInfo samples in place from 10% match to 90% match.
		for i := 0; i < len(usersInfo.Stats.PageSamples[0].Rows); i++ {
			if i < 18 {
				usersInfo.Stats.PageSamples[0].Rows[i]["city"] = "city_0042"
			}
		}

		plan2, err := backend.Optimize(context.Background(), query, design, opts)
		require.NoError(t, err)
		require.NotNil(t, plan2)
		require.True(t, plan2.Valid)
		require.Equal(t, int64(2), backend.CacheStats().PlanMisses, "default backend must revalidate mutated unregistered TableInfo")
		require.Equal(t, int64(0), backend.CacheStats().PlanHits)
		require.Greater(t, plan2.OutputRows, plan1.OutputRows, "mutated selectivity must produce updated output rows")
	})

	t.Run("frozen_backend_reuses_full_and_single_table_fingerprints", func(t *testing.T) {
		usersInfo := makeUsersInfo(2)
		usersKey := tableKey("gc_users")
		infos := map[relation.Key]*db.TableInfo{usersKey: usersInfo}
		design := NewPhysicalDesign(infos)

		backend := NewInternalWhatIfBackend(nil, infos)
		backend.FreezeSnapshotIdentity()

		wholeBefore := backend.planningSnapshot(true)
		classicBefore := backend.planningSnapshot(false)
		singleBefore := backend.singleTableStatsFingerprint(usersKey, usersInfo)
		require.NotEmpty(t, wholeBefore)
		require.Equal(t, wholeBefore, classicBefore)
		require.NotEmpty(t, singleBefore)

		plan1, err := backend.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, plan1.Valid)
		require.Equal(t, int64(1), backend.CacheStats().PlanMisses)

		// Mutate samples after freezing: frozen backend must return the memoized
		// snapshot identities rather than re-hashing PageSamples.
		usersInfo.Stats.PageSamples[0].Rows[0]["city"] = "mutated_after_freeze"
		require.Equal(t, wholeBefore, backend.planningSnapshot(true))
		require.Equal(t, classicBefore, backend.planningSnapshot(false))
		require.Equal(t, singleBefore, backend.singleTableStatsFingerprint(usersKey, usersInfo))

		plan2, err := backend.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, plan2.Valid)
		require.Equal(t, int64(1), backend.CacheStats().PlanHits)
		require.Equal(t, int64(1), backend.CacheStats().PlanMisses)

		// Scoped clone with a different *db.TableInfo pointer must NOT reuse
		// the full-table cached entry.
		scopedClone := makeUsersInfo(18)
		require.NotEqual(t, singleBefore, backend.singleTableStatsFingerprint(usersKey, scopedClone))
	})
}
