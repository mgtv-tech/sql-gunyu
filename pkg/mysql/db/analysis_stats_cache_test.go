package db

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/internal/analysisctx"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestAgentAnalysisBorrowsSamplesWithoutExposingCacheData(t *testing.T) {
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)
	key := cache.relationKey("test", "users")
	seed := buildTestTableInfoWithSamples(1)
	seed.Stats.PageSamples[0].Rows[0]["name"] = []byte("original")
	cache.SetTableInfoByKey(key, seed)
	raw, ok := cache.samples.Get(key.Encode(), time.Now())
	require.True(t, ok)

	newContext := func(ctx context.Context) *DBContext {
		return NewDBContextForRequestWithVersion(ctx, nil, "test", cache.Canonicalizer(), cache, util.MySQLVersion{})
	}
	agent := newContext(analysisctx.WithSharedSamples(context.Background()))
	local := &schemaCachedInfo{tables: collections.NewMap[string, *tableCachedInfo]()}
	base, ok := cache.getTableInfoWithDetail(key.Encode(), time.Now(), tableInfoDetailBase)
	require.True(t, ok)
	local.tables.Set(key.Table, &tableCachedInfo{info: base, updated: time.Now()})
	agent.schemaCache.Set(key.Database, local)
	snapshot, err := agent.GetTableInfoForAnalysis("test", "users")
	require.NoError(t, err)
	require.Same(t, raw[0], snapshot.Stats.PageSamples[0])
	require.NotZero(t, snapshot.sampleRevision)
	require.Same(t, base, local.tables.Get(key.Table).info)

	ordinary := newContext(context.Background())
	readers := []func() (*TableInfo, error){
		func() (*TableInfo, error) { return ordinary.GetTableInfoForAnalysis("test", "users") },
		func() (*TableInfo, error) { return agent.GetTableInfoWithSamples("test", "users") },
		func() (*TableInfo, error) { return agent.GetTableInfo("test", "users") },
		func() (*TableInfo, error) {
			value, ok := cache.GetTableInfoByKey(key)
			require.True(t, ok)
			return value, nil
		},
	}
	for _, read := range readers {
		detached, err := read()
		require.NoError(t, err)
		require.NotSame(t, raw[0], detached.Stats.PageSamples[0])
		detached.Stats.PageSamples[0].Rows[0]["name"].([]byte)[0] = 'X'
		detached.Stats.PageSamples[0].Rows[0]["id"] = 999
		require.Equal(t, []byte("original"), snapshot.Stats.PageSamples[0].Rows[0]["name"])
		require.Equal(t, 1, snapshot.Stats.PageSamples[0].Rows[0]["id"])
	}

	agent.InvalidateTableInfoByKey(key)
	seed.Stats.PageSamples[0].Rows[0]["id"] = 2
	cache.SetTableInfoByKey(key, seed)
	next, err := agent.GetTableInfoForAnalysis("test", "users")
	require.NoError(t, err)
	require.NotEqual(t, snapshot.sampleRevision, next.sampleRevision)
	require.Equal(t, 2, next.Stats.PageSamples[0].Rows[0]["id"])
	require.Equal(t, 1, snapshot.Stats.PageSamples[0].Rows[0]["id"])
	require.Nil(t, cache.borrowSampledTableInfo(key.Encode(), time.Now().Add(cache.cfg.SampleTTL+time.Second)))
	require.Equal(t, 2, next.Stats.PageSamples[0].Rows[0]["id"])
}

func TestPrecomputedSnapshotFingerprintFollowsSnapshotOwnership(t *testing.T) {
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)
	info := buildTestTableInfoWithSamples(1)
	cache.SetTableInfo("test", "users", info)
	cache.SetTableInfo("test", "orders", info)
	usersKey, ordersKey := cache.relationKey("test", "users"), cache.relationKey("test", "orders")

	read := func() (*DBContext, map[relation.Key]*TableInfo) {
		ctx := NewDBContextForRequestWithVersion(analysisctx.WithSharedSamples(context.Background()), nil, "test", cache.Canonicalizer(), cache, util.MySQLVersion{})
		users, err := ctx.GetTableInfoForAnalysis("test", "users")
		require.NoError(t, err)
		orders, err := ctx.GetTableInfoForAnalysis("test", "orders")
		require.NoError(t, err)
		return ctx, map[relation.Key]*TableInfo{usersKey: users, ordersKey: orders}
	}
	ctx, infos := read()
	usersFP, cacheable, ok := ctx.PrecomputedSnapshotFingerprint(usersKey, infos[usersKey])
	require.True(t, ok)
	require.True(t, cacheable)
	liveUsersFP, liveCacheable := ComputeTableInfoFingerprint(context.Background(), infos[usersKey])
	require.True(t, liveCacheable)
	require.Equal(t, liveUsersFP, usersFP)

	next, copied := read()
	require.NotSame(t, infos[usersKey], copied[usersKey])
	copiedUsersFP, copiedCacheable, copiedOK := next.PrecomputedSnapshotFingerprint(usersKey, copied[usersKey])
	require.True(t, copiedOK)
	require.True(t, copiedCacheable)
	require.Equal(t, usersFP, copiedUsersFP, "same cached revision across requests must share precomputed fingerprint")

	other := NewDBContextForRequestWithVersion(context.Background(), nil, "test", cache.Canonicalizer(), cache, util.MySQLVersion{})
	ordinary, err := other.GetTableInfoWithSamples("test", "users")
	require.NoError(t, err)
	require.NotSame(t, ordinary, copied[usersKey])
	ordinary.Stats.PageSamples[0].Rows[0]["id"] = 7
	_, _, ok = next.PrecomputedSnapshotFingerprint(usersKey, ordinary)
	require.False(t, ok, "unregistered writable copy must miss precomputed fingerprint")
	_, _, ok = next.PrecomputedSnapshotFingerprint(ordersKey, copied[usersKey])
	require.False(t, ok, "rekeyed snapshot must miss precomputed fingerprint")

	updated := buildTestTableInfoWithSamples(1)
	updated.Stats.PageSamples[0].Rows[0]["id"] = 42
	cache.InvalidateRelation(usersKey)
	cache.SetTableInfo("test", "users", updated)
	reloaded, fresh := read()
	freshFP, freshCacheable, freshOK := reloaded.PrecomputedSnapshotFingerprint(usersKey, fresh[usersKey])
	require.True(t, freshOK)
	require.True(t, freshCacheable)
	require.NotEqual(t, usersFP, freshFP, "reloaded snapshot with new content must produce new precomputed fingerprint")

	origFP, origCacheable, origOK := ctx.PrecomputedSnapshotFingerprint(usersKey, infos[usersKey])
	require.True(t, origOK)
	require.True(t, origCacheable)
	require.Equal(t, usersFP, origFP, "existing request's pinned snapshot must retain its original precomputed fingerprint")
}

func TestAnalysisSnapshotReadsKeepBaseAndSamplesTogether(t *testing.T) {
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)
	key := cache.relationKey("test", "users")
	write := func(value int64) {
		info := buildTestTableInfoWithSamples(1)
		info.Stats.TotalRows = value
		info.Stats.PageSamples[0].Rows[0]["id"] = value
		cache.SetTableInfoByKey(key, info)
	}
	write(1)
	var workers sync.WaitGroup
	workers.Add(1)
	go func() {
		defer workers.Done()
		for i := int64(2); i <= 50; i++ {
			write(i)
		}
	}()
	for range 4 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			ctx := NewDBContextForRequestWithVersion(analysisctx.WithSharedSamples(context.Background()), nil, "test", cache.Canonicalizer(), cache, util.MySQLVersion{})
			for i := 0; i < 50; i++ {
				detached, ok := cache.GetTableInfoByKey(key)
				borrowed, err := ctx.GetTableInfoForAnalysis("test", "users")
				if !ok || err != nil {
					t.Error("sample lookup failed during replacement")
					return
				}
				for _, info := range []*TableInfo{detached, borrowed} {
					if !info.HasPageSamples() || info.sampleRevision == 0 {
						t.Error("sample snapshot was incomplete during replacement")
						return
					}
					if got := info.Stats.PageSamples[0].Rows[0]["id"]; got != info.Stats.TotalRows {
						t.Errorf("sample value %v belongs to a different snapshot than total rows %d", got, info.Stats.TotalRows)
						return
					}
				}
			}
		}()
	}
	workers.Wait()
}

func TestAnalysisVirtualIndexStatisticsReuseAndIsolation(t *testing.T) {
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)
	seed := buildTestTableInfoWithSamples(1)
	cache.SetTableInfo("test", "users", seed)
	read := func() (*DBContext, *TableInfo) {
		ctx := NewDBContextForRequestWithVersion(analysisctx.WithSharedSamples(context.Background()), nil, "test", cache.Canonicalizer(), cache, util.MySQLVersion{})
		info, err := ctx.GetTableInfoForAnalysis("test", "users")
		require.NoError(t, err)
		return ctx, info
	}
	ctx, info := read()
	columns := []string{"id", "name"}
	want, err := info.BuildVirtualIndex("users", columns, false)
	require.NoError(t, err)
	first, err := ctx.BuildAnalysisVirtualIndex(info, "users", columns, false)
	require.NoError(t, err)
	require.Equal(t, want, first)
	require.NotEmpty(t, first.Statistics.PrefixCardinalities)
	first.Statistics.PrefixCardinalities[0] = 900

	next, copied := read()
	second, err := next.BuildAnalysisVirtualIndex(copied, "users", columns, false)
	require.NoError(t, err)
	require.Equal(t, want, second)
	require.EqualValues(t, 1, cache.virtualIndexStats.Stats().Hits)
	unique, err := next.BuildAnalysisVirtualIndex(copied, "alias", columns, true)
	require.NoError(t, err)
	uniqueWant, err := copied.BuildVirtualIndex("alias", columns, true)
	require.NoError(t, err)
	require.Equal(t, uniqueWant, unique)
	require.EqualValues(t, 2, cache.virtualIndexStats.Stats().Hits)

	_, err = next.BuildAnalysisVirtualIndex(copied, "users", []string{"name", "id"}, false)
	require.NoError(t, err)
	require.Equal(t, 2, cache.virtualIndexStats.Stats().Entries)

	seed.Stats.TotalRows++
	cache.SetTableInfo("test", "users", seed)
	reloaded, fresh := read()
	updated, err := reloaded.BuildAnalysisVirtualIndex(fresh, "users", columns, false)
	require.NoError(t, err)
	expected, err := fresh.BuildVirtualIndex("users", columns, false)
	require.NoError(t, err)
	require.Equal(t, expected, updated)
	require.Equal(t, 3, cache.virtualIndexStats.Stats().Entries)

	base, ok := cache.getTableInfo(tableCacheKey("test", "users"), time.Now().Add(cache.cfg.SampleTTL+time.Second))
	require.True(t, ok)
	require.False(t, base.HasPageSamples())
	require.Zero(t, base.sampleRevision)
}

func TestAnalysisLocalSampleCopiesCannotMemoizeVirtualIndexes(t *testing.T) {
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)
	seed := buildTestTableInfoWithSamples(2)
	seed.Stats.TotalRows, seed.Stats.TotalPages = 2, 1
	page := seed.Stats.PageSamples[0]
	page.Rows = []map[string]any{{"id": 1, "name": "tea"}, {"id": 2, "name": "tea"}}
	cache.SetTableInfo("test", "users", seed)
	for _, tc := range []struct {
		name string
		ctx  context.Context
	}{{"ordinary request", context.Background()}, {"writable local copy in read-only request", analysisctx.WithSharedSamples(context.Background())}} {
		t.Run(tc.name, func(t *testing.T) {
			req := NewDBContextForRequestWithVersion(tc.ctx, nil, "test", cache.Canonicalizer(), cache, util.MySQLVersion{})
			req.schemaCache.Set("test", &schemaCachedInfo{tables: collections.NewMap[string, *tableCachedInfo]()})
			local, err := req.GetTableInfoWithSamples("test", "users")
			require.NoError(t, err)
			input, err := req.GetTableInfoForAnalysis("test", "users")
			require.NoError(t, err)
			require.Same(t, local, input)
			cols := []string{"name"}
			old, err := req.BuildAnalysisVirtualIndex(input, "users", cols, false)
			require.NoError(t, err)
			require.Equal(t, []int64{1}, old.Statistics.PrefixCardinalities)
			local.Stats.PageSamples[0].Rows[1]["name"] = "coffee"
			fresh, err := req.BuildAnalysisVirtualIndex(input, "users", cols, false)
			require.NoError(t, err)
			require.Equal(t, []int64{2}, fresh.Statistics.PrefixCardinalities)
			require.Zero(t, cache.virtualIndexStats.Stats().Entries, "writable derivatives must not populate the immutable cache")
		})
	}
}

func TestConcurrentBorrowedAnalysisFingerprints(t *testing.T) {
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)
	seed := buildTestTableInfoWithSamples(1)
	wantFP, wantCacheable := ComputeTableInfoFingerprint(context.Background(), seed)
	require.True(t, wantCacheable)
	cache.SetTableInfo("test", "users", seed)
	req := NewDBContextForRequestWithVersion(analysisctx.WithSharedSamples(context.Background()), nil, "test", cache.Canonicalizer(), cache, util.MySQLVersion{})
	key := req.RelationKey("test", "users")
	const workers = 6
	start := make(chan struct{})
	seenPtrs := make([]*TableInfo, workers)
	var group sync.WaitGroup
	for idx := range workers {
		group.Add(1)
		go func(worker int) {
			defer group.Done()
			<-start
			for range 16 {
				info, err := req.GetTableInfoForAnalysis(key.Database, key.Table)
				if err != nil {
					t.Error(err)
					return
				}
				if seenPtrs[worker] == nil {
					seenPtrs[worker] = info
				} else if seenPtrs[worker] != info {
					t.Errorf("worker %d observed distinct borrowed pointers for the same revision", worker)
					return
				}
				got, cacheable, ok := req.PrecomputedSnapshotFingerprint(key, info)
				if !ok || !cacheable || got != wantFP {
					t.Errorf("unexpected precomputed fingerprint (%q, cacheable=%v, ok=%v), want %q", got, cacheable, ok, wantFP)
					return
				}
			}
		}(idx)
	}
	close(start)
	group.Wait()

	for idx := 1; idx < workers; idx++ {
		require.Same(t, seenPtrs[0], seenPtrs[idx], "all concurrent callers on the same revision must share one registered snapshot pointer")
	}
	count := 0
	req.analysisSnapshots.Range(func(_, _ any) bool {
		count++
		return true
	})
	require.Equal(t, 1, count, "analysisSnapshots must keep exactly one entry per relation.Key")

	t.Run("same_and_older_revisions_do_not_evict_registered_snapshot", func(t *testing.T) {
		ctx := NewDBContextForRequestWithVersion(analysisctx.WithSharedSamples(context.Background()), nil, "test", cache.Canonicalizer(), cache, util.MySQLVersion{})
		rev2A := &TableInfo{sampleRevision: 2, snapshotFP: "fp2", snapshotFPCacheable: true, snapshotFPSet: true}
		rev2B := &TableInfo{sampleRevision: 2, snapshotFP: "fp2", snapshotFPCacheable: true, snapshotFPSet: true}
		rev1 := &TableInfo{sampleRevision: 1, snapshotFP: "fp1", snapshotFPCacheable: true, snapshotFPSet: true}
		rev3 := &TableInfo{sampleRevision: 3, snapshotFP: "fp3", snapshotFPCacheable: true, snapshotFPSet: true}

		require.Same(t, rev2A, ctx.registerAnalysisSnapshot(key, rev2A))
		// Same revision from a racing clone reuses rev2A without evicting it.
		require.Same(t, rev2A, ctx.registerAnalysisSnapshot(key, rev2B))
		require.True(t, ctx.IsRegisteredAnalysisSnapshot(rev2A))
		// Older revision arriving out of order must not overwrite or evict rev2A.
		require.Same(t, rev2A, ctx.registerAnalysisSnapshot(key, rev1))
		require.True(t, ctx.IsRegisteredAnalysisSnapshot(rev2A))
		require.False(t, ctx.IsRegisteredAnalysisSnapshot(rev1))
		// Newer revision replaces rev2A cleanly.
		require.Same(t, rev3, ctx.registerAnalysisSnapshot(key, rev3))
		require.False(t, ctx.IsRegisteredAnalysisSnapshot(rev2A))
		require.True(t, ctx.IsRegisteredAnalysisSnapshot(rev3))
	})
}

func TestLoadTableInfoBorrowedColdPathReusesSingleSampleCopyAndRegistersSnapshot(t *testing.T) {
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)
	key := cache.relationKey("test", "users")

	started := make(chan struct{})
	release := make(chan struct{})
	seed := buildTestTableInfoWithSamples(4)
	seed.Stats.PageSamples[0].Rows[0]["name"] = []byte("cold")

	var wg sync.WaitGroup
	var borrowedLeader, borrowedFollower, ownedFollower *TableInfo
	var errLeader, errBorrowed, errOwned error

	wg.Add(1)
	go func() {
		defer wg.Done()
		borrowedLeader, _, errLeader = cache.loadTableInfo(context.Background(), key, tableLoadOptions{
			detail:        tableInfoDetailSamples,
			borrowSamples: true,
			loader: func(uint64) (*TableInfo, error) {
				close(started)
				<-release
				return seed, nil
			},
		})
	}()

	<-started

	wg.Add(2)
	go func() {
		defer wg.Done()
		borrowedFollower, _, errBorrowed = cache.loadTableInfo(context.Background(), key, tableLoadOptions{
			detail:        tableInfoDetailSamples,
			borrowSamples: true,
			loader: func(uint64) (*TableInfo, error) {
				t.Error("follower must coalesce with leader")
				return nil, nil
			},
		})
	}()
	go func() {
		defer wg.Done()
		ownedFollower, _, errOwned = cache.loadTableInfo(context.Background(), key, tableLoadOptions{
			detail:        tableInfoDetailSamples,
			borrowSamples: false,
			loader: func(uint64) (*TableInfo, error) {
				t.Error("owned follower must coalesce with leader")
				return nil, nil
			},
		})
	}()

	// Give followers a moment to join the in-flight call.
	time.Sleep(15 * time.Millisecond)
	close(release)
	wg.Wait()

	require.NoError(t, errLeader)
	require.NoError(t, errBorrowed)
	require.NoError(t, errOwned)

	raw, ok := cache.samples.Get(key.Encode(), time.Now())
	require.True(t, ok)
	require.NotEmpty(t, raw)

	// Borrowed callers share the single immutable cached PageSamples slice
	// without a second deep copy.
	require.NotZero(t, borrowedLeader.sampleRevision)
	require.Same(t, raw[0], borrowedLeader.Stats.PageSamples[0])
	require.NotSame(t, seed.Stats.PageSamples[0], borrowedLeader.Stats.PageSamples[0])
	require.Same(t, raw[0], borrowedFollower.Stats.PageSamples[0])

	// Owned callers still receive an isolated deep copy; mutating it cannot
	// affect cached or borrowed samples.
	require.NotSame(t, raw[0], ownedFollower.Stats.PageSamples[0])
	ownedFollower.Stats.PageSamples[0].Rows[0]["name"].([]byte)[0] = 'X'
	require.Equal(t, []byte("cold"), borrowedLeader.Stats.PageSamples[0].Rows[0]["name"])

	// Summary-level detail never copies PageSamples from cache.
	statsOnly, ok := cache.getTableInfoWithDetail(key.Encode(), time.Now(), tableInfoDetailStats)
	require.True(t, ok)
	require.NotNil(t, statsOnly.Stats)
	require.Empty(t, statsOnly.Stats.PageSamples)
	require.Zero(t, statsOnly.sampleRevision)

	// Verify DBContext registers the cold-loaded borrowed view in analysisSnapshots
	// with its precomputed fingerprint and does not expose it through schemaCache.
	ctx := NewDBContextForRequestWithVersion(analysisctx.WithSharedSamples(context.Background()), nil, "test", cache.Canonicalizer(), cache, util.MySQLVersion{})
	ctx.analysisSnapshots.Store(borrowedLeader, analysisSnapshot{key, borrowedLeader.sampleRevision})
	gotFP, cacheable, ok := ctx.PrecomputedSnapshotFingerprint(key, borrowedLeader)
	require.True(t, ok)
	require.True(t, cacheable)
	wantFP, wantCacheable := ComputeTableInfoFingerprint(context.Background(), borrowedLeader)
	require.True(t, wantCacheable)
	require.Equal(t, wantFP, gotFP)
}

func TestGetTableInfoForAnalysisColdPathRegistersSnapshotAndIsolatesSchemaCache(t *testing.T) {
	gormDB, mock := newMockDB(t)
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)

	// Seed only base metadata (no Stats, no PageSamples) so GetTableInfoForAnalysis
	// takes the cold path through CollectTableStatsByTableMetaWithHistogramConfig.
	baseInfo := buildTestTableInfoWithSamples(1)
	baseInfo.Meta.Schema = "test_db"
	baseInfo.Meta.Name = "users"
	baseInfo.Meta.Rows = 10
	baseInfo.Meta.Columns[0].DataTypeClass = ColumnDataTypeInt
	baseInfo.Stats = nil
	cache.SetTableInfo("test_db", "users", baseInfo)

	mock.ExpectQuery(`SELECT MIN\(\x60id\x60\) as min_val, MAX\(\x60id\x60\) as max_val FROM \x60test_db\x60\.\x60users\x60`).
		WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(1)))
	mock.ExpectQuery(`SELECT \* FROM \x60test_db\x60\.\x60users\x60 WHERE \x60id\x60 >= \? AND \x60id\x60 <= \? LIMIT \?`).
		WithArgs(int64(1), int64(1), DefaultSampleRangeSize).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow(int64(1), "alice"))
	// Histogram config / storage settings / optimizer switches are best-effort
	// queries in CollectTableStatsByTableMetaWithHistogramConfig; sqlmock returns
	// default errors for unmocked optional queries and falls back cleanly.

	agent := NewDBContextForRequestWithVersion(
		analysisctx.WithSharedSamples(context.Background()),
		gormDB, "test_db", cache.Canonicalizer(), cache, util.ParseVersion("8.0.36"),
	)
	agent.schemaCache.Set("test_db", &schemaCachedInfo{
		meta:   &SchemaMeta{Name: "test_db"},
		tables: collections.NewMap[string, *tableCachedInfo](),
	})

	loaded, err := agent.GetTableInfoForAnalysis("test_db", "users")
	require.NoError(t, err)
	require.NotNil(t, loaded)
	require.NotNil(t, loaded.Stats)
	require.NotEmpty(t, loaded.Stats.PageSamples)
	require.NotZero(t, loaded.sampleRevision)

	key := agent.RelationKey("test_db", "users")
	raw, ok := cache.samples.Get(key.Encode(), time.Now())
	require.True(t, ok)
	require.Same(t, raw[0], loaded.Stats.PageSamples[0], "cold GetTableInfoForAnalysis must borrow cached samples directly without a second deep copy")

	// Cold result must already be registered in analysisSnapshots on the first call
	// with its precomputed snapshot fingerprint.
	fp, cacheable, ok := agent.PrecomputedSnapshotFingerprint(key, loaded)
	require.True(t, ok)
	require.True(t, cacheable)
	wantColdFP, wantColdCacheable := ComputeTableInfoFingerprint(context.Background(), loaded)
	require.True(t, wantColdCacheable)
	require.Equal(t, wantColdFP, fp)

	// Borrowed view must NOT have been exposed via schemaCache to mutable getters.
	require.Nil(t, agent.schemaCache.Get("test_db").tables.Get(key.Table))
	owned, err := agent.GetTableInfoWithSamples("test_db", "users")
	require.NoError(t, err)
	require.NotSame(t, raw[0], owned.Stats.PageSamples[0])
	owned.Stats.PageSamples[0].Rows[0]["name"] = "mutated"
	require.Equal(t, "alice", loaded.Stats.PageSamples[0].Rows[0]["name"])
}

func TestDBContextConcurrentUpgradeHasNoDataRace(t *testing.T) {
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)
	seed := buildTestTableInfoWithSamples(4)
	seed.Stats.PageSamples[0].Rows[0]["name"] = []byte("original")
	cache.SetTableInfo("test", "users", seed)

	key := cache.relationKey("test", "users")
	raw, ok := cache.samples.Get(key.Encode(), time.Now())
	require.True(t, ok)

	base, ok := cache.getTableInfoWithDetail(key.Encode(), time.Now(), tableInfoDetailBase)
	require.True(t, ok)
	base.Stats = nil

	dbCtx := NewDBContextForRequestWithVersion(
		analysisctx.WithSharedSamples(context.Background()),
		nil, "test", cache.Canonicalizer(), cache, util.ParseVersion("8.0.36"),
	)
	localTables := collections.NewMap[string, *tableCachedInfo]()
	localTables.Set(key.Table, &tableCachedInfo{info: base, updated: time.Now()})
	dbCtx.schemaCache.Set(key.Database, &schemaCachedInfo{tables: localTables})

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for iter := 0; iter < 32; iter++ {
				switch (worker + iter) % 4 {
				case 0:
					info, err := dbCtx.GetTableInfoBase("test", "users")
					if err != nil || info == nil || info.Meta == nil {
						t.Errorf("GetTableInfoBase failed: info=%v err=%v", info, err)
						return
					}
				case 1:
					info, err := dbCtx.GetTableInfo("test", "users")
					if err != nil || info == nil || info.Stats == nil {
						t.Errorf("GetTableInfo failed: info=%v err=%v", info, err)
						return
					}
				case 2:
					info, err := dbCtx.GetTableInfoWithSamples("test", "users")
					if err != nil || info == nil || !info.HasPageSamples() {
						t.Errorf("GetTableInfoWithSamples failed: info=%v err=%v", info, err)
						return
					}
					if info.Stats.PageSamples[0] == raw[0] {
						t.Error("ordinary GetTableInfoWithSamples must never expose borrowed cache samples")
						return
					}
				case 3:
					info, err := dbCtx.GetTableInfoForAnalysis("test", "users")
					if err != nil || info == nil || !info.HasPageSamples() {
						t.Errorf("GetTableInfoForAnalysis failed: info=%v err=%v", info, err)
						return
					}
					if _, registered := dbCtx.analysisSnapshots.Load(info); registered {
						if info.Stats.PageSamples[0] != raw[0] {
							t.Error("registered analysis snapshot must share immutable cached samples")
							return
						}
					}
				}
			}
		}(i)
	}
	close(start)
	wg.Wait()

	// Ensure whatever ended up in schemaCache is never registered in analysisSnapshots.
	if local := dbCtx.schemaCache.Get(key.Database).tables.Get(key.Table); local != nil && local.info != nil {
		_, leaked := dbCtx.analysisSnapshots.Load(local.info)
		require.False(t, leaked, "mutable schemaCache entry must never be registered in analysisSnapshots")
	}
}

func TestDBContextGetTableInfoWithSamplesDoesNotDoubleLookupTableCache(t *testing.T) {
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)

	// Seed shared cache with base+stats but no samples (simulating expired SampleTTL).
	statsOnly := buildTestTableInfoWithSamples(4)
	statsOnly.Stats.PageSamples = nil
	cache.SetTableInfo("test", "users", statsOnly)

	key := cache.relationKey("test", "users")
	baseOnly := buildTestTableInfoWithSamples(4)
	baseOnly.Stats = nil

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	dbCtx := NewDBContextForRequestWithVersion(
		canceledCtx, nil, "test", cache.Canonicalizer(), cache, util.ParseVersion("8.0.36"),
	)
	localTables := collections.NewMap[string, *tableCachedInfo]()
	localTables.Set(key.Table, &tableCachedInfo{info: baseOnly, updated: time.Now()})
	dbCtx.schemaCache.Set(key.Database, &schemaCachedInfo{tables: localTables})

	beforeHits := cache.base.Stats().Hits
	_, err := dbCtx.GetTableInfoWithSamples("test", "users")
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, beforeHits+1, cache.base.Stats().Hits, "tableCache should be probed once before loadTableInfo, not twice")
}

func TestGetTableInfoForAnalysisIsolatesMutableLocalSamplesFromAnalysisSnapshots(t *testing.T) {
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)

	seed := buildTestTableInfoWithSamples(2)
	seed.Stats.TotalRows, seed.Stats.TotalPages = 2, 1
	seed.Stats.PageSamples[0].Rows = []map[string]any{{"id": 1, "name": "tea"}, {"id": 2, "name": "tea"}}
	cache.SetTableInfo("test", "users", seed)

	key := cache.relationKey("test", "users")
	raw, ok := cache.samples.Get(key.Encode(), time.Now())
	require.True(t, ok)

	// Counterexample: a mutable sampled TableInfo (with sampleRevision > 0) already
	// lives in schemaCache. Even if getTableInfoWithBorrow is reached with
	// borrowSamples=true (e.g. after a concurrent GetTableInfoWithSamples),
	// GetTableInfoForAnalysis must NOT register that mutable copy in analysisSnapshots.
	dbCtx := NewDBContextForRequestWithVersion(
		analysisctx.WithSharedSamples(context.Background()),
		nil, "test", cache.Canonicalizer(), cache, util.ParseVersion("8.0.36"),
	)
	dbCtx.schemaCache.Set(key.Database, &schemaCachedInfo{tables: collections.NewMap[string, *tableCachedInfo]()})

	owned, err := dbCtx.GetTableInfoWithSamples("test", "users")
	require.NoError(t, err)
	require.NotZero(t, owned.sampleRevision)
	require.NotSame(t, raw[0], owned.Stats.PageSamples[0])

	// Verify direct local hit never registers in analysisSnapshots.
	analysisView, err := dbCtx.GetTableInfoForAnalysis("test", "users")
	require.NoError(t, err)
	require.Same(t, owned, analysisView)
	_, registered := dbCtx.analysisSnapshots.Load(analysisView)
	require.False(t, registered, "mutable schemaCache copy must not enter analysisSnapshots")

	// Even if getTableInfoWithBorrow is reached after a concurrent
	// GetTableInfoWithSamples populated schemaCache, it must report borrowed=false.
	directLocal, borrowed, err := dbCtx.getTableInfoWithBorrow("test", "users", tableInfoDetailSamples, true)
	require.NoError(t, err)
	require.Same(t, owned, directLocal)
	require.False(t, borrowed, "schemaCache entry must never be flagged as a borrowed immutable snapshot")

	// Mutating owned copy must be reflected in BuildAnalysisVirtualIndex without
	// polluting the shared virtualIndexStats cache.
	owned.Stats.PageSamples[0].Rows[1]["name"] = "coffee"
	vi, err := dbCtx.BuildAnalysisVirtualIndex(analysisView, "users", []string{"name"}, false)
	require.NoError(t, err)
	require.Equal(t, []int64{2}, vi.Statistics.PrefixCardinalities)
	require.Zero(t, cache.virtualIndexStats.Stats().Entries)

	// Qualifying variant: when schemaCache only has base-only metadata,
	// getTableInfoWithBorrow(..., borrowSamples=true) must return a borrowed
	// immutable view without overwriting schemaCache or deep-copying PageSamples.
	baseOnly := buildTestTableInfoWithSamples(2)
	baseOnly.Stats = nil
	borrowCtx := NewDBContextForRequestWithVersion(
		analysisctx.WithSharedSamples(context.Background()),
		nil, "test", cache.Canonicalizer(), cache, util.ParseVersion("8.0.36"),
	)
	localTables := collections.NewMap[string, *tableCachedInfo]()
	localTables.Set(key.Table, &tableCachedInfo{info: baseOnly, updated: time.Now()})
	borrowCtx.schemaCache.Set(key.Database, &schemaCachedInfo{tables: localTables})

	borrowedView, isBorrowed, err := borrowCtx.getTableInfoWithBorrow("test", "users", tableInfoDetailSamples, true)
	require.NoError(t, err)
	require.True(t, isBorrowed)
	require.Same(t, raw[0], borrowedView.Stats.PageSamples[0])
	require.Same(t, baseOnly, borrowCtx.schemaCache.Get(key.Database).tables.Get(key.Table).info,
		"borrow path must not write borrowed snapshot into mutable schemaCache")
}

func TestBuildAnalysisVirtualIndexNormalizesColumnCaseInCacheKey(t *testing.T) {
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)
	seed := buildTestTableInfoWithSamples(4)
	cache.SetTableInfo("test", "users", seed)

	req := NewDBContextForRequestWithVersion(
		analysisctx.WithSharedSamples(context.Background()),
		nil, "test", cache.Canonicalizer(), cache, util.MySQLVersion{},
	)
	info, err := req.GetTableInfoForAnalysis("test", "users")
	require.NoError(t, err)

	first, err := req.BuildAnalysisVirtualIndex(info, "users", []string{"id", "name"}, false)
	require.NoError(t, err)
	require.Equal(t, 1, cache.virtualIndexStats.Stats().Entries)
	require.EqualValues(t, 0, cache.virtualIndexStats.Stats().Hits)

	// Mixed-case and whitespace-padded column names must reuse the same cache entry.
	second, err := req.BuildAnalysisVirtualIndex(info, "users", []string{"ID", " Name "}, false)
	require.NoError(t, err)
	require.Equal(t, first.Statistics.PrefixCardinalities, second.Statistics.PrefixCardinalities)
	require.Equal(t, 1, cache.virtualIndexStats.Stats().Entries)
	require.EqualValues(t, 1, cache.virtualIndexStats.Stats().Hits)
}

func TestAnalysisSnapshotsDeduplicateAndOverwriteByRelationKey(t *testing.T) {
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)
	key := cache.relationKey("test", "users")
	seed := buildTestTableInfoWithSamples(2)
	cache.SetTableInfoByKey(key, seed)

	req := NewDBContextForRequestWithVersion(
		analysisctx.WithSharedSamples(context.Background()),
		nil, "test", cache.Canonicalizer(), cache, util.MySQLVersion{},
	)

	countSnapshots := func() int {
		n := 0
		req.analysisSnapshots.Range(func(_, _ any) bool {
			n++
			return true
		})
		return n
	}

	// Repeated calls on the same revision reuse the registered immutable snapshot
	// without growing analysisSnapshots.
	first, err := req.GetTableInfoForAnalysis("test", "users")
	require.NoError(t, err)
	for range 10 {
		again, err := req.GetTableInfoForAnalysis("test", "users")
		require.NoError(t, err)
		require.Same(t, first, again)
	}
	require.Equal(t, 1, countSnapshots())

	// Reloading the shared cache with a new revision replaces the previous entry
	// instead of pinning stale *TableInfo pointers in analysisSnapshots.
	for rev := 2; rev <= 5; rev++ {
		nextSeed := buildTestTableInfoWithSamples(2)
		nextSeed.Stats.TotalRows = int64(rev * 100)
		cache.SetTableInfoByKey(key, nextSeed)
		latest, err := req.GetTableInfoForAnalysis("test", "users")
		require.NoError(t, err)
		require.NotSame(t, first, latest)
		require.Equal(t, 1, countSnapshots(), "analysisSnapshots must keep at most one entry per relation.Key")
		first = latest
	}

	// Invalidation removes the entry from analysisSnapshots as well.
	req.InvalidateTableInfoByKey(key)
	require.Equal(t, 0, countSnapshots())
}

func TestGetTableInfoForAnalysisHonorsSharedCacheGenerationOnLocalHit(t *testing.T) {
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)
	key := cache.relationKey("test", "users")
	v1 := buildTestTableInfoWithSamples(2)
	v1.Stats.TotalRows = 100
	cache.SetTableInfoByKey(key, v1)

	req := NewDBContextForRequestWithVersion(
		analysisctx.WithSharedSamples(context.Background()),
		nil, "test", cache.Canonicalizer(), cache, util.MySQLVersion{},
	)
	// Populate request-local cache via ordinary getter (sets local.fromCache = true and local.cacheGen).
	localBefore, err := req.GetTableInfoWithSamples("test", "users")
	require.NoError(t, err)
	require.Equal(t, int64(100), localBefore.Stats.TotalRows)

	// Invalidate shared cache (increments table generation) and install a fresh DDL revision.
	cache.InvalidateTable("test", "users")
	v2 := buildTestTableInfoWithSamples(2)
	v2.Stats.TotalRows = 999
	cache.SetTableInfoByKey(key, v2)

	// GetTableInfoForAnalysis must detect stale local.cacheGen and return the refreshed revision.
	after, err := req.GetTableInfoForAnalysis("test", "users")
	require.NoError(t, err)
	require.Equal(t, int64(999), after.Stats.TotalRows)
}

func TestTableInfoDerivedGettersConcurrentReadNoRace(t *testing.T) {
	// Construct a raw TableInfo without calling initDerivedCaches (same shape as NewTableInfo + appended columns).
	ti := NewTableInfo(&TableMeta{Schema: "test", Name: "users"})
	ti.Columns = []*TableColumnInfo{
		{Meta: &TableColumnMeta{Name: "ID", NameL: "id", PrimaryKey: true, AutoIncrement: true}},
		{Meta: &TableColumnMeta{Name: "Email", NameL: "email"}},
	}

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				require.Equal(t, []string{"ID", "Email"}, ti.GetColumnNames())
				require.Equal(t, []string{"id", "email"}, ti.GetColumnNamesL())
				require.Equal(t, []string{"id"}, ti.GetPrimaryKeyColumns("test", "users"))
				require.Equal(t, []string{"id", "email"}, ti.GetTableColumns("test", "users"))
				auto := ti.GetAutoIncrementColumn()
				require.NotNil(t, auto)
				require.Equal(t, "id", auto.NameL)
			}
		}()
	}
	wg.Wait()
}
