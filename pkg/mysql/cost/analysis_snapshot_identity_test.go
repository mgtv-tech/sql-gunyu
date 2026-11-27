package cost

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/internal/analysisctx"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnalysisSnapshotsFollowSampleOwnership(t *testing.T) {
	const sql = "SELECT c.id FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE c.id=o.customer_id AND EXISTS (SELECT 1 FROM order_items i WHERE o.id=i.order_id)) ORDER BY c.id LIMIT 2"
	cache := db.NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)
	schema := indexmatrix.Database
	tables := make(map[string]*db.TableInfo)
	for _, info := range indexmatrix.Infos(indexmatrix.ReviewCasesByPrefix("SQ09-B")[0]) {
		info.Stats.PageSamples = []*db.PageSample{{PageNumber: 1, RecordCount: 1, Rows: []map[string]any{{"id": int64(1)}}}}
		tables[info.Meta.Name] = info
		cache.SetTableInfo(schema, info.Meta.Name, info)
	}
	stmt := testParseSQLToNode(t, sql)
	root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(schema).WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
	require.NoError(t, err)
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)
	query.Statement.SetText(sql)
	opts := RecommendationOptimizeOptions()
	opts.PlanConstraints = BuildPlanConstraints(root)
	key := cache.Canonicalizer().Key(schema, "orders")
	outer := cache.Canonicalizer().Key(schema, "customers")
	leaf := cache.Canonicalizer().Key(schema, "order_items")
	counts := ProbeWorkCounts{Bindings: 2, Hits: 1, LeafProbes: 2}
	profile := OrderedProbeProfile{
		StatisticsIdentity: OrderedProbeStatisticsIdentity(keyedTableInfos(tables)), OuterKey: []string{"id"}, MiddleKey: []string{"id"}, Required: 2,
		Full: counts, Prefix: counts,
		Levels: []ProbeLevel{{Relation: outer}, {Relation: key, Links: []ProbeLink{{Column: "customer_id", ParentColumn: "id"}}}, {Relation: leaf, Links: []ProbeLink{{Column: "order_id", ParentColumn: "id"}}}},
	}
	request := func(ctx context.Context) (*db.DBContext, map[relation.Key]*db.TableInfo) {
		req := db.NewDBContextForRequestWithVersion(WithOrderedProbeProfile(ctx, profile), nil, schema, cache.Canonicalizer(), cache, tables["orders"].Stats.MySQLVersion)
		infos := make(map[relation.Key]*db.TableInfo)
		for name := range tables {
			info, err := req.GetTableInfoForAnalysis(schema, name)
			require.NoError(t, err)
			infos[req.RelationKey(schema, name)] = info
		}
		return req, infos
	}
	t.Run("writable", func(t *testing.T) {
		req, infos := request(context.Background())
		shared := newContractPlanCache(t, nil)
		b := NewInternalWhatIfBackendWithCache(req, infos, shared)
		design := NewPhysicalDesign(infos)
		before, err := b.Optimize(req.Context, query, design, opts)
		require.NoError(t, err)
		require.True(t, before.Valid)
		require.NotNil(t, b.observedNestedPopulation(query, opts))
		require.EqualValues(t, 1, before.OutputRows)
		oldPublic := AnalysisTableStatsVersion(req, infos)
		infos[key].Stats.PageSamples[0].Rows[0]["id"] = int64(37)
		cached, ok := cache.GetTableInfoByKey(key)
		require.True(t, ok)
		assert.EqualValues(t, 1, cached.Stats.PageSamples[0].Rows[0]["id"])
		assert.NotEqual(t, oldPublic, AnalysisTableStatsVersion(req, infos))
		assert.Equal(t, OrderedProbeStatisticsIdentity(infos), b.planningSnapshot(true))
		assert.Nil(t, b.observedNestedPopulation(query, opts), "the old census must no longer match the changed data")
		hits := shared.stats().Hits
		after, err := b.Optimize(req.Context, query, design, opts)
		require.NoError(t, err)
		assert.Equal(t, hits, shared.stats().Hits, "the same backend must miss the old plan")
		assert.EqualValues(t, 2, after.OutputRows, "after rejecting the one-hit census, use ordinary planning")
		other := NewInternalWhatIfBackendWithCache(req, infos, shared)
		hits = shared.stats().Hits
		replayed, err := other.Optimize(req.Context, query, design, opts)
		require.NoError(t, err)
		assert.Equal(t, after.PlanDigest, replayed.PlanDigest)
		assert.Equal(t, hits+1, shared.stats().Hits, "identical owned content can reuse the newly computed plan")
	})
	t.Run("read only", func(t *testing.T) {
		ctx := analysisctx.WithSharedSamples(context.Background())
		req, infos := request(ctx)
		require.Equal(t, profile.StatisticsIdentity, analysisStatsFingerprint(req, infos, true))
		next, same := request(ctx)
		for k, info := range same {
			preFP, cacheable, ok := next.PrecomputedSnapshotFingerprint(k, info)
			require.True(t, ok, "borrowed snapshot %s must expose precomputed fingerprint", k.Encode())
			require.True(t, cacheable)
			require.NotEmpty(t, preFP)
		}
		require.Equal(t, profile.StatisticsIdentity, composeStatsFingerprint(next, same))
		require.NotNil(t, NewInternalWhatIfBackend(next, same).observedNestedPopulation(query, opts))
	})
}

func TestSampleMatchCacheRecomputesOnMutableTableInfoMutation(t *testing.T) {
	const schema = "testdb"
	const sql = "SELECT id FROM users WHERE city = 'target'"
	canon := relation.MustCanonicalizer(1)

	buildTable := func(matchingRows int) *db.TableInfo {
		rows := make([]map[string]any, 10)
		for i := 0; i < 10; i++ {
			city := "other"
			if i < matchingRows {
				city = "target"
			}
			rows[i] = map[string]any{"id": int64(i + 1), "city": city}
		}
		meta := &db.TableMeta{
			Schema: schema, Name: "users", Engine: "InnoDB",
			Rows: 10000, AvgRowLength: 64, DataLength: 10000 * 64,
			Columns: []*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
				{Name: "city", NameL: "city", DataType: "varchar", ColumnType: "varchar(64)", DataTypeClass: db.ColumnDataTypeString},
			},
		}
		stats := &db.TableStats{
			TotalRows: 10000, TotalPages: 40, BufferPoolSize: 128 * 1024 * 1024, EqRangeIndexDiveLimit: 200,
			PageSamples: []*db.PageSample{{PageNumber: 1, RecordCount: len(rows), Rows: rows}},
			Columns: []*db.ColumnStats{
				{Name: "id", DistinctCount: 10000},
				{Name: "city", DistinctCount: 10},
			},
			Indexes: []*db.IndexStats{
				{Name: "PRIMARY", IsUnique: true, IsPrimary: true, Cardinality: 10000, Columns: []*db.IndexColumn{{Name: "id", NameL: "id"}}, PrefixCardinalities: []int64{10000}},
			},
		}
		stats.InitColumnsMap()
		info := db.NewTableInfo(meta)
		info.Stats = stats
		return info
	}

	stmt := testParseSQLToNode(t, sql)
	root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(schema).WithCanonicalizer(canon).BuildVirtualTable(stmt)
	require.NoError(t, err)
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)
	query.Statement.SetText(sql)
	opts := RecommendationOptimizeOptions()

	t.Run("mutable_unregistered_recomputes_after_inplace_row_mutation", func(t *testing.T) {
		info := buildTable(1) // 10% match -> ~1000 rows
		key := canon.Key(schema, "users")
		infos := map[relation.Key]*db.TableInfo{key: info}
		design := NewPhysicalDesign(infos)
		vidx, buildErr := info.BuildVirtualIndex("users", []string{"city"}, false)
		require.NoError(t, buildErr)
		designWithIdx := design.Clone()
		designWithIdx.Tables[key].AddedIndexes = append(designWithIdx.Tables[key].AddedIndexes, vidx)

		backend := NewInternalWhatIfBackend(nil, infos)
		before, optErr := backend.Optimize(context.Background(), query, designWithIdx, opts)
		require.NoError(t, optErr)
		require.True(t, before.Valid)
		require.EqualValues(t, 1000, before.Root.OutputRows)

		// Mutate sampled rows in place (same slice, same page pointer, same row count):
		// change 1/10 matching rows -> 8/10 matching rows (80% -> ~8000 rows).
		for i := 1; i < 8; i++ {
			info.Stats.PageSamples[0].Rows[i]["city"] = "target"
		}
		after, optErr := backend.Optimize(context.Background(), query, designWithIdx, opts)
		require.NoError(t, optErr)
		require.True(t, after.Valid)
		require.EqualValues(t, 8000, after.Root.OutputRows,
			"SampleMatchCache must not return stale match count after in-place mutation of unregistered TableInfo")
	})

	t.Run("registered_immutable_snapshot_reuses_sample_match_cache", func(t *testing.T) {
		cache := db.NewTableInfoLayeredCache(nil)
		t.Cleanup(cache.Close)
		cache.SetTableInfo(schema, "users", buildTable(2))
		req := db.NewDBContextForRequestWithVersion(
			analysisctx.WithSharedSamples(context.Background()), nil, schema, canon, cache, buildTable(2).Stats.MySQLVersion,
		)
		info, loadErr := req.GetTableInfoForAnalysis(schema, "users")
		require.NoError(t, loadErr)
		require.True(t, req.IsRegisteredAnalysisSnapshot(info))
		key := canon.Key(schema, "users")
		infos := map[relation.Key]*db.TableInfo{key: info}
		require.True(t, req.AllRegisteredAnalysisSnapshots(infos))

		baselineDesign := NewPhysicalDesign(infos)
		vidx, buildErr := info.BuildVirtualIndex("users", []string{"city"}, false)
		require.NoError(t, buildErr)
		candDesign := baselineDesign.Clone()
		candDesign.Tables[key].AddedIndexes = append(candDesign.Tables[key].AddedIndexes, vidx)

		backend := NewInternalWhatIfBackend(req, infos)
		p1, optErr := backend.Optimize(req.Context, query, baselineDesign, opts)
		require.NoError(t, optErr)
		require.True(t, p1.Valid)
		statsAfterBase := req.SampleMatchCache().Stats()

		p2, optErr := backend.Optimize(req.Context, query, candDesign, opts)
		require.NoError(t, optErr)
		require.True(t, p2.Valid)
		statsAfterCand := req.SampleMatchCache().Stats()
		require.Equal(t, statsAfterBase.Scans, statsAfterCand.Scans, "registered immutable snapshot must reuse SampleMatchCache across candidates")
		require.Greater(t, statsAfterCand.CacheHits, statsAfterBase.CacheHits)
	})
}
