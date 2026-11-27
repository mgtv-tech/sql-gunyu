package db

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func buildTestTableInfoWithSamples(recordCount int) *TableInfo {
	columnMeta := &TableColumnMeta{Name: "id", NameL: "id", PrimaryKey: true}
	columnStats := &ColumnStats{Name: "id", DistinctCount: 1000, MinValue: []byte("1")}
	indexMeta := &TableIndexMeta{Table: "users", Name: "PRIMARY", Columns: []*IndexColMeta{{IndexName: "PRIMARY", ColumnName: "id", ColumnNameL: "id", IsPrimary: true}}}
	indexStats := &IndexStats{Name: "PRIMARY", Cardinality: 1000, Columns: []*IndexColumn{{Name: "id", NameL: "id", Position: 1}}}
	columnMap := collections.NewMap[string, *TableColumnMeta]()
	columnMap.Set("id", columnMeta)
	indexMap := collections.NewMap[string, *TableIndexMeta]()
	indexMap.Set("primary", indexMeta)
	indexInfo := &TableIndexInfo{Meta: indexMeta, Stats: indexStats}
	page := &PageSample{
		Rows:        []map[string]any{{"id": 1, "name": "a"}},
		PageNumber:  0,
		RecordCount: recordCount,
	}
	info := &TableInfo{
		Meta: &TableMeta{
			Schema: "test", Name: "users", Columns: []*TableColumnMeta{columnMeta},
			ColumnMap: columnMap, Indexes: indexMap,
		},
		Stats: &TableStats{
			Database:     "test",
			Table:        "users",
			TotalRows:    1000,
			SampledPages: 1,
			Columns:      []*ColumnStats{columnStats},
			Indexes:      []*IndexStats{indexStats},
			Histograms: map[string]*Histogram{
				"id": {ColumnName: "id", Buckets: []HistogramBucket{{LowerBound: []byte("1"), UpperBound: []any{1000}}}},
			},
			PageSamples: []*PageSample{page},
		},
		Columns:         []*TableColumnInfo{{Meta: columnMeta, Stats: columnStats}},
		ColIndexes:      map[string][]*TableIndexInfo{"id": {indexInfo}},
		FirstColIndexes: map[string][]*TableIndexInfo{"id": {indexInfo}},
		Indexes:         []*TableIndexInfo{indexInfo},
	}
	info.Stats.InitColumnsMap()
	return info
}

func TestDefaultTableInfoCacheConfig(t *testing.T) {
	cfg := DefaultTableInfoCacheConfig()
	require.NotNil(t, cfg)
	assert.Equal(t, 30*time.Minute, cfg.BaseTTL)
	assert.Equal(t, 128, cfg.MaxBaseEntries)
	assert.True(t, cfg.EnableSampleLayer)
	assert.Equal(t, 10*time.Minute, cfg.SampleTTL)
	assert.Equal(t, 64, cfg.MaxSampleEntries)
	assert.Equal(t, int64(256*1024*1024), cfg.MaxSampleBytes)
	assert.Equal(t, 20000, cfg.MaxSampledRowsPerEntry)
	assert.Equal(t, 30*time.Second, cfg.SweepInterval)
}

func TestTableInfoLayeredCache_BaseAndSampleHit(t *testing.T) {
	cfg := &TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()

	ti := buildTestTableInfoWithSamples(10)
	cache.SetTableInfo("test", "users", ti)

	got, ok := cache.GetTableInfo("test", "users")
	require.True(t, ok)
	require.NotNil(t, got)
	require.NotNil(t, got.Stats)
	assert.Len(t, got.Stats.PageSamples, 1)

	// Returned object must be detached from internal cache state.
	got.Stats.PageSamples = nil
	again, ok := cache.GetTableInfo("test", "users")
	require.True(t, ok)
	require.NotNil(t, again)
	assert.Len(t, again.Stats.PageSamples, 1)
	assert.Zero(t, ti.Stats.PageSamples[0].ApproxBytes)
}

func TestTableInfoLayeredCache_SetTableInfoCopiesCallerData(t *testing.T) {
	cfg := &TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()

	ti := buildTestTableInfoWithSamples(10)
	cache.SetTableInfo("test", "users", ti)

	ti.Stats.Columns[0].DistinctCount = 7
	ti.Stats.PageSamples[0].Rows[0]["id"] = 99
	ti.Stats.Columns[0].MinValue.([]byte)[0] = '9'
	ti.Stats.Histograms["id"].Buckets[0].LowerBound.([]byte)[0] = '9'
	ti.Meta.Columns[0].Name = "changed"
	ti.Indexes[0].Meta.Columns[0].ColumnName = "changed"
	ti.ColIndexes["id"][0].Stats.Cardinality = 7

	got, ok := cache.GetTableInfo("test", "users")
	require.True(t, ok)
	require.NotNil(t, got)
	require.NotNil(t, got.Stats)
	require.Len(t, got.Stats.Columns, 1)
	require.Len(t, got.Stats.PageSamples, 1)
	assert.Equal(t, int64(1000), got.Stats.Columns[0].DistinctCount)
	assert.Equal(t, 1, got.Stats.PageSamples[0].Rows[0]["id"])
	assert.Equal(t, []byte("1"), got.Stats.Columns[0].MinValue)
	assert.Equal(t, []byte("1"), got.Stats.Histograms["id"].Buckets[0].LowerBound)
	assert.Equal(t, "id", got.Meta.Columns[0].Name)
	assert.Equal(t, "id", got.Indexes[0].Meta.Columns[0].ColumnName)
	assert.Equal(t, int64(1000), got.ColIndexes["id"][0].Stats.Cardinality)
	assert.Same(t, got.Meta.Columns[0], got.Columns[0].Meta)
	assert.Same(t, got.Indexes[0], got.ColIndexes["id"][0])
}

func TestTableInfoLayeredCache_ReturnedInfoDoesNotShareCacheData(t *testing.T) {
	cfg := &TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()

	cache.SetTableInfo("test", "users", buildTestTableInfoWithSamples(10))

	got, ok := cache.GetTableInfo("test", "users")
	require.True(t, ok)
	require.NotNil(t, got)
	require.NotNil(t, got.Stats)
	got.Stats.Columns[0].DistinctCount = 3
	got.Stats.PageSamples[0].Rows[0]["id"] = 42
	got.Stats.Columns[0].MinValue.([]byte)[0] = '4'
	got.Stats.Histograms["id"].Buckets[0].UpperBound.([]any)[0] = 42
	got.Meta.Columns[0].Name = "changed"
	got.Indexes[0].Meta.Columns[0].ColumnName = "changed"

	again, ok := cache.GetTableInfo("test", "users")
	require.True(t, ok)
	require.NotNil(t, again)
	require.NotNil(t, again.Stats)
	assert.Equal(t, int64(1000), again.Stats.Columns[0].DistinctCount)
	assert.Equal(t, 1, again.Stats.PageSamples[0].Rows[0]["id"])
	assert.Equal(t, []byte("1"), again.Stats.Columns[0].MinValue)
	assert.Equal(t, []any{1000}, again.Stats.Histograms["id"].Buckets[0].UpperBound)
	assert.Equal(t, "id", again.Meta.Columns[0].Name)
	assert.Equal(t, "id", again.Indexes[0].Meta.Columns[0].ColumnName)
}

func TestTableInfoLayeredCache_ConcurrentReadersReceiveIndependentCopies(t *testing.T) {
	cfg := &TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()
	cache.SetTableInfo("test", "users", buildTestTableInfoWithSamples(10))

	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(value int) {
			defer wg.Done()
			for iteration := 0; iteration < 100; iteration++ {
				got, ok := cache.GetTableInfo("test", "users")
				if !ok || got == nil || got.Stats == nil {
					t.Errorf("cache miss for worker %d iteration %d", value, iteration)
					return
				}
				got.Stats.Columns[0].DistinctCount = int64(value)
				got.Stats.PageSamples[0].Rows[0]["id"] = value
			}
		}(worker)
	}
	wg.Wait()

	again, ok := cache.GetTableInfo("test", "users")
	require.True(t, ok)
	assert.Equal(t, int64(1000), again.Stats.Columns[0].DistinctCount)
	assert.Equal(t, 1, again.Stats.PageSamples[0].Rows[0]["id"])
}

func TestTableInfoLayeredCache_SkipLargeSampleEntry(t *testing.T) {
	cfg := &TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 1,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()

	ti := buildTestTableInfoWithSamples(10)
	cache.SetTableInfo("test", "users", ti)

	got, ok := cache.GetTableInfo("test", "users")
	require.True(t, ok)
	require.NotNil(t, got)
	require.NotNil(t, got.Stats)
	assert.Len(t, got.Stats.PageSamples, 0)
}

func TestTableInfoLayeredCache_DefaultSampleRowLimitByVersion(t *testing.T) {
	explicitDefault := DefaultTableInfoCacheConfig()
	for _, tc := range []struct {
		name    string
		version string
		cfg     *TableInfoCacheConfig
		rows    int
		hit     bool
	}{
		{name: "mysql56_at_limit", version: "5.6.51", rows: DefaultMaxSampledRows, hit: true},
		{name: "mysql56_above_limit", version: "5.6.51", rows: DefaultMaxSampledRows + 1},
		{name: "mysql57_at_limit", version: "5.7.44", rows: DefaultMaxSampledRows, hit: true},
		{name: "mysql57_above_limit", version: "5.7.44", rows: DefaultMaxSampledRows + 1},
		{name: "mysql80_at_limit", version: "8.0.46", rows: DefaultMaxSampledRows, hit: true},
		{name: "mysql80_explicit_default_at_limit", version: "8.0.46", cfg: explicitDefault, rows: DefaultMaxSampledRows, hit: true},
		{name: "mysql80_above_limit", version: "8.0.46", rows: DefaultMaxSampledRows + 1},
		{name: "mysql84_at_limit", version: "8.4.13", rows: DefaultMaxSampledRows, hit: true},
		{name: "mysql84_above_limit", version: "8.4.13", rows: DefaultMaxSampledRows + 1},
		{name: "mariadb_at_limit", version: "10.5.29-MariaDB", rows: DefaultMaxSampledRows, hit: true},
		{name: "mariadb_above_limit", version: "10.5.29-MariaDB", rows: DefaultMaxSampledRows + 1},
		{name: "unknown_above_limit", rows: DefaultMaxSampledRows + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := NewTableInfoLayeredCache(tc.cfg)
			t.Cleanup(cache.Close)
			info := buildTestTableInfoWithSamples(tc.rows)
			info.Stats.MySQLVersion = util.ParseVersion(tc.version)
			cache.SetTableInfo("test", "users", info)
			got, ok := cache.GetTableInfo("test", "users")
			require.True(t, ok, "summarized statistics must still be cached")
			require.NotNil(t, got.Stats)
			if tc.hit {
				require.Equal(t, tc.rows, sampledRows(got.Stats.PageSamples))
				require.Greater(t, got.sampleRevision, uint64(0))
			} else {
				require.Empty(t, got.Stats.PageSamples)
				require.Zero(t, got.sampleRevision)
			}
		})
	}
}

func TestDBContext_BaseCacheHitDoesNotReadSamples(t *testing.T) {
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)
	seed := buildTestTableInfoWithSamples(10)
	cache.SetTableInfo("test", "users", seed)
	ctx := NewDBContextForRequestWithVersion(context.Background(), nil, "test", cache.Canonicalizer(), cache, util.ParseVersion("5.7.44"))
	before := cache.samples.Stats()

	base, err := ctx.GetTableInfoBase("test", "users")
	require.NoError(t, err)
	require.Equal(t, seed.Meta.Name, base.Meta.Name)
	require.NotNil(t, base.GetColumn("id"))
	require.False(t, base.HasPageSamples())
	require.Equal(t, before, cache.samples.Stats())

	full, err := ctx.GetTableInfoWithSamples("test", "users")
	require.NoError(t, err)
	require.True(t, full.HasPageSamples())
	require.Equal(t, before.Hits+1, cache.samples.Stats().Hits)
}

func TestTableInfoLayeredCache_BaseEvictionAndTTL(t *testing.T) {
	cfg := &TableInfoCacheConfig{
		BaseTTL:                20 * time.Millisecond,
		MaxBaseEntries:         1,
		EnableSampleLayer:      false,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       0,
		MaxSampledRowsPerEntry: 0,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()

	cache.SetTableInfo("test", "users", buildTestTableInfoWithSamples(1))
	cache.SetTableInfo("test", "orders", buildTestTableInfoWithSamples(1))

	_, ok := cache.GetTableInfo("test", "users")
	assert.False(t, ok, "users should be evicted due to max entries")

	time.Sleep(30 * time.Millisecond)
	_, ok = cache.GetTableInfo("test", "orders")
	assert.False(t, ok, "orders should expire by ttl")
}

func TestTableInfoLayeredCache_SampleMemoryBudgetEviction(t *testing.T) {
	ti1 := buildTestTableInfoWithSamples(10)
	ti2 := buildTestTableInfoWithSamples(10)
	ti2.Meta = &TableMeta{Schema: "test", Name: "orders"}
	ti2.Stats.Table = "orders"
	ti2.Stats.PageSamples = []*PageSample{{
		Rows:        []map[string]any{{"id": 2, "name": "b"}},
		PageNumber:  0,
		RecordCount: 10,
	}}

	oneWeight := estimatePageSamplesBytes(ti1.Stats.PageSamples)
	require.Greater(t, oneWeight, int64(0))

	cfg := &TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampleBytes:         oneWeight,
		MaxSampledRowsPerEntry: 100,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()

	cache.SetTableInfo("test", "users", ti1)
	cache.SetTableInfo("test", "orders", ti2)

	usersInfo, ok := cache.GetTableInfo("test", "users")
	require.True(t, ok)
	require.NotNil(t, usersInfo)
	require.NotNil(t, usersInfo.Stats)
	assert.Len(t, usersInfo.Stats.PageSamples, 0, "older sample should be evicted by memory budget")

	ordersInfo, ok := cache.GetTableInfo("test", "orders")
	require.True(t, ok)
	require.NotNil(t, ordersInfo)
	require.NotNil(t, ordersInfo.Stats)
	assert.Len(t, ordersInfo.Stats.PageSamples, 1)
}

func TestEstimatePageSamplesBytes_PrefersApproxBytes(t *testing.T) {
	page := &PageSample{
		Rows:        []map[string]any{{"id": 1, "name": "a"}},
		PageNumber:  0,
		RecordCount: 1,
		ApproxBytes: 1234,
	}

	assert.Equal(t, int64(1234), estimatePageSamplesBytes([]*PageSample{page}))
}

func TestEstimatePageSamplesBytes_FallbackWithoutApproxBytes(t *testing.T) {
	page := &PageSample{
		Rows:        []map[string]any{{"id": 1, "name": "a"}},
		PageNumber:  0,
		RecordCount: 1,
	}

	assert.Equal(t, estimatePageSampleBytes(page), estimatePageSamplesBytes([]*PageSample{page}))
	assert.Zero(t, page.ApproxBytes)
}

func TestTableInfoLayeredCache_NoApproxBytesWithoutMemoryBudget(t *testing.T) {
	ti := buildTestTableInfoWithSamples(10)
	cfg := &TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampleBytes:         0,
		MaxSampledRowsPerEntry: 100,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()

	cache.SetTableInfo("test", "users", ti)

	assert.Zero(t, ti.Stats.PageSamples[0].ApproxBytes)
}

func TestTableInfoLayeredCache_InvalidateTable(t *testing.T) {
	cfg := &TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()

	cache.SetTableInfo("test", "users", buildTestTableInfoWithSamples(10))
	got, ok := cache.GetTableInfo("test", "users")
	require.True(t, ok)
	require.NotNil(t, got)

	cache.InvalidateTable("test", "users")

	got, ok = cache.GetTableInfo("test", "users")
	assert.False(t, ok)
	assert.Nil(t, got)

	require.NotNil(t, cache.samples)
	assert.Zero(t, cache.samples.Stats().Entries, "sample entry must be physically removed")
}

func TestTableInfoLayeredCache_InvalidateTableAll(t *testing.T) {
	cfg := &TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()

	cache.SetTableInfo("test", "users", buildTestTableInfoWithSamples(10))

	cache.InvalidateTableAll("test", "users")

	got, ok := cache.GetTableInfo("test", "users")
	assert.False(t, ok)
	assert.Nil(t, got)

	require.NotNil(t, cache.samples)
	assert.Zero(t, cache.samples.Stats().Entries, "sample entry must be physically removed")
}

func TestTableInfoLayeredCache_SetTableInfoClearsStaleSamples(t *testing.T) {
	cfg := &TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()

	cache.SetTableInfo("test", "users", buildTestTableInfoWithSamples(10))

	baseOnly := buildTestTableInfoWithSamples(10)
	baseOnly.Stats.PageSamples = nil
	cache.SetTableInfo("test", "users", baseOnly)

	got, ok := cache.GetTableInfo("test", "users")
	require.True(t, ok)
	require.NotNil(t, got)
	require.NotNil(t, got.Stats)
	assert.Len(t, got.Stats.PageSamples, 0)

	require.NotNil(t, cache.samples)
	assert.Zero(t, cache.samples.Stats().Entries, "sample entry must be physically removed")
}

func TestDBContext_GetTableInfo_DoesNotCopySamplesForStatsDetail(t *testing.T) {
	cfg := &TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()

	ti := buildTestTableInfoWithSamples(10)
	cache.SetTableInfo("test", "users", ti)

	// Summary-level GetTableInfo (tableInfoDetailStats) must not deep-copy raw
	// PageSamples from the shared sample layer when only stats metadata is needed.
	dbCtx := &DBContext{
		Context:     context.Background(),
		schemaCache: collections.NewMap[string, *schemaCachedInfo](),
		tableCache:  cache,
	}
	dbCtx.schemaCache.Set("test", &schemaCachedInfo{tables: collections.NewMap[string, *tableCachedInfo]()})

	got, err := dbCtx.GetTableInfo("test", "users")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.NotNil(t, got.Stats)
	assert.Equal(t, ti.Stats.TotalRows, got.Stats.TotalRows)
	assert.Empty(t, got.Stats.PageSamples, "summary-level GetTableInfo must not copy PageSamples")

	// Calling GetTableInfo again with local sample-less stats must not upgrade
	// by copying PageSamples from the shared cache.
	again, err := dbCtx.GetTableInfo("test", "users")
	require.NoError(t, err)
	require.NotNil(t, again)
	require.NotNil(t, again.Stats)
	assert.Empty(t, again.Stats.PageSamples)

	// Requesting samples explicitly still upgrades cleanly from the shared cache.
	withSamples, err := dbCtx.GetTableInfoWithSamples("test", "users")
	require.NoError(t, err)
	require.NotNil(t, withSamples)
	require.NotNil(t, withSamples.Stats)
	assert.Len(t, withSamples.Stats.PageSamples, 1)
}

func TestDBContext_GetTableInfoWithSamples_UsesSharedCacheSamples(t *testing.T) {
	cfg := &TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()

	ti := buildTestTableInfoWithSamples(10)
	cache.SetTableInfo("test", "users", ti)

	schemaTables := collections.NewMap[string, *tableCachedInfo]()
	schemaTables.Set("users", &tableCachedInfo{
		info:    cloneTableInfo(ti),
		updated: time.Now(),
	})
	schemaTables.Get("users").info.Stats.PageSamples = nil

	dbCtx := &DBContext{
		Context:     context.Background(),
		schemaCache: collections.NewMap[string, *schemaCachedInfo](),
		tableCache:  cache,
	}
	dbCtx.schemaCache.Set("test", &schemaCachedInfo{tables: schemaTables})

	got, err := dbCtx.GetTableInfoWithSamples("test", "users")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.NotNil(t, got.Stats)
	assert.Len(t, got.Stats.PageSamples, 1)

	local := dbCtx.schemaCache.Get("test").tables.Get("users")
	require.NotNil(t, local)
	require.NotNil(t, local.info)
	require.NotNil(t, local.info.Stats)
	assert.Len(t, local.info.Stats.PageSamples, 1)
}

func TestTableInfoLayeredCache_BackgroundSweep(t *testing.T) {
	cfg := &TableInfoCacheConfig{
		BaseTTL:                15 * time.Millisecond,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              15 * time.Millisecond,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
		SweepInterval:          5 * time.Millisecond,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()

	cache.SetTableInfo("test", "users", buildTestTableInfoWithSamples(10))

	time.Sleep(60 * time.Millisecond)

	baseLen := cache.base.Stats().Entries
	assert.Equal(t, 0, baseLen, "base layer should be cleaned by background sweep")

	require.NotNil(t, cache.samples)
	sampleLen := cache.samples.Stats().Entries
	assert.Equal(t, 0, sampleLen, "sample layer should be cleaned by background sweep")
}

func TestTableInfoLayeredCacheCloseDropsBaseAndSamples(t *testing.T) {
	cfg := &TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
		SweepInterval:          time.Hour,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	cache.SetTableInfo("test", "users", buildTestTableInfoWithSamples(10))
	got, ok := cache.GetTableInfo("test", "users")
	require.True(t, ok)
	require.NotNil(t, got.Stats)
	assert.Len(t, got.Stats.PageSamples, 1)

	cache.Close()
	if _, ok := cache.GetTableInfo("test", "users"); ok {
		t.Fatal("table metadata survived Close")
	}
	baseLen := cache.base.Stats().Entries
	sampleLen := cache.samples.Stats().Entries
	assert.Zero(t, baseLen)
	assert.Zero(t, sampleLen)

	cache.Close()
	if _, ok := cache.GetTableInfo("test", "users"); ok {
		t.Fatal("second Close restored table metadata")
	}
}

func BenchmarkTableInfoLayeredCacheGetWithSamples(b *testing.B) {
	cfg := &TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
	}
	cache := NewTableInfoLayeredCache(cfg)
	b.Cleanup(cache.Close)
	cache.SetTableInfo("test", "users", buildTestTableInfoWithSamples(10))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		info, ok := cache.GetTableInfo("test", "users")
		if !ok || info == nil {
			b.Fatal("cache miss")
		}
	}
}

func BenchmarkTableInfoLayeredCacheSetWithSamples(b *testing.B) {
	cfg := &TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampleBytes:         256 * 1024 * 1024,
		MaxSampledRowsPerEntry: 25000,
	}
	cache := NewTableInfoLayeredCache(cfg)
	b.Cleanup(cache.Close)
	ti := buildLargeSampledTableInfo("test", "users", 2000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cache.SetTableInfo("test", "users", ti)
	}
}

func BenchmarkEstimatePageSamplesBytes(b *testing.B) {
	ti := buildLargeSampledTableInfo("test", "users", 2000)
	pages := ti.Stats.PageSamples
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if n := estimatePageSamplesBytes(pages); n <= 0 {
			b.Fatal("expected positive estimate")
		}
	}
}

func TestTableInfoLayeredCache_SampleRefreshPreservesBaseExpiry(t *testing.T) {
	t0 := time.Unix(2000, 0)
	cfg := &TableInfoCacheConfig{
		BaseTTL:                30 * time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              10 * time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()

	key := tableCacheKey("test", "users")
	initial := buildTestTableInfoWithSamples(10)
	cache.setTableInfoAt(key, initial, t0, false)

	// At t0+11m, samples have expired while base is still live.
	t11 := t0.Add(11 * time.Minute)
	got11, ok := cache.getTableInfoWithDetail(key, t11, tableInfoDetailSamples)
	require.True(t, ok)
	require.Empty(t, got11.Stats.PageSamples)

	// Writing with preserveBaseExpiry=true must keep base expiry at t0+30m.
	refreshed := buildTestTableInfoWithSamples(20)
	cache.setTableInfoAt(key, refreshed, t11, true)
	got29, ok := cache.getTableInfoWithDetail(key, t0.Add(29*time.Minute), tableInfoDetailStats)
	require.True(t, ok)
	require.NotNil(t, got29)
	_, okAfter := cache.getTableInfoWithDetail(key, t0.Add(31*time.Minute), tableInfoDetailStats)
	require.False(t, okAfter, "preserving base expiry must let base expire at t0+30m instead of extending infinitely")

	// Counterexample: preserveBaseExpiry=false (fresh TableMeta from DB) DOES refresh base TTL.
	cache.setTableInfoAt(key, initial, t0, false)
	cache.setTableInfoAt(key, refreshed, t11, false)
	_, okExtended := cache.getTableInfoWithDetail(key, t0.Add(31*time.Minute), tableInfoDetailStats)
	require.True(t, okExtended, "fresh metadata load must reset base TTL to t11+30m")
}

func TestGetPageConfigFromTableMetaComputesWideRowGeometry(t *testing.T) {
	meta := &TableMeta{
		Schema:       "test",
		Name:         "wide_events",
		Engine:       "InnoDB",
		Rows:         100000,
		AvgRowLength: 2000,
		DataLength:   200000000,
	}
	pc, _ := getPageConfigFromTableMeta(context.Background(), nil, meta, nil)
	require.NotNil(t, pc)
	require.Equal(t, int64(DefaultPageSize), pc.PageSize)
	fillFactor := DefaultFillFactor
	expectedUsable := int64(float64(DefaultPageSize-PageOverhead) * fillFactor)
	expectedRowsPerPage := expectedUsable / 2000
	require.Equal(t, expectedRowsPerPage, pc.RowsPerPage, "wide-row table must compute true rows/page instead of DefaultRowsPerPage=100")
	require.Less(t, pc.RowsPerPage, int64(DefaultRowsPerPage))
	require.Equal(t, (100000+expectedRowsPerPage-1)/expectedRowsPerPage, pc.EstimatedPages)

	// When AvgRowLength is missing, fall back to DataLength / Rows.
	metaNoAvg := &TableMeta{
		Schema:     "test",
		Name:       "wide_events_no_avg",
		Rows:       50000,
		DataLength: 100000000,
	}
	pc2, _ := getPageConfigFromTableMeta(context.Background(), nil, metaNoAvg, nil)
	require.NotNil(t, pc2)
	require.Equal(t, int64(2000), pc2.AvgRowLength)
	require.Equal(t, expectedRowsPerPage, pc2.RowsPerPage)
}

func TestTableInfoLayeredCache_PreserveExpiryDoesNotResurrectExpiredOrInvalidatedBase(t *testing.T) {
	t0 := time.Unix(2000, 0)
	cfg := &TableInfoCacheConfig{
		BaseTTL:                30 * time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              10 * time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()

	key := tableCacheKey("test", "users")
	initial := buildTestTableInfoWithSamples(10)
	cache.setTableInfoAt(key, initial, t0, false)

	// 1. After base expires at t0+30m, a delayed preserveBaseExpiry write must
	// NOT resurrect stale TableMeta or write orphan samples.
	t31 := t0.Add(31 * time.Minute)
	res := cache.setTableInfoAt(key, buildTestTableInfoWithSamples(20), t31, true)
	require.Zero(t, res.sampleRevision)
	require.Nil(t, res.storedPages)
	_, ok := cache.getTableInfoWithDetail(key, t31, tableInfoDetailBase)
	require.False(t, ok, "preserveBaseExpiry must not resurrect expired base metadata")
	require.Zero(t, cache.samples.Stats().Entries, "expired base upgrade must not leave orphan samples")

	// 2. After InvalidateTable removes base, a preserveBaseExpiry write must
	// NOT resurrect pre-DDL metadata.
	cache.setTableInfoAt(key, initial, t0, false)
	cache.InvalidateTable("test", "users")
	res = cache.setTableInfoAt(key, buildTestTableInfoWithSamples(20), t0.Add(5*time.Minute), true)
	require.Zero(t, res.sampleRevision)
	require.Nil(t, res.storedPages)
	_, ok = cache.getTableInfoWithDetail(key, t0.Add(5*time.Minute), tableInfoDetailBase)
	require.False(t, ok, "preserveBaseExpiry must not resurrect invalidated table metadata")
	require.Zero(t, cache.samples.Stats().Entries, "invalidated base upgrade must not leave orphan samples")
}

func TestTableInfoLayeredCache_SampleTTLCappedToBaseRemainingTTL(t *testing.T) {
	t0 := time.Unix(2000, 0)
	cfg := &TableInfoCacheConfig{
		BaseTTL:                30 * time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              10 * time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()

	key := tableCacheKey("test", "users")
	cache.setTableInfoAt(key, buildTestTableInfoWithSamples(10), t0, false)

	// Refresh at t0+25m: remaining base TTL is 5m (< SampleTTL 10m).
	t25 := t0.Add(25 * time.Minute)
	res := cache.setTableInfoAt(key, buildTestTableInfoWithSamples(15), t25, true)
	require.NotZero(t, res.sampleRevision)
	require.Len(t, res.storedPages, 1)

	// Still live before t0+30m.
	got29, ok := cache.getTableInfoWithDetail(key, t0.Add(29*time.Minute), tableInfoDetailSamples)
	require.True(t, ok)
	require.Len(t, got29.Stats.PageSamples, 1)

	// At t0+31m (after base expires at t0+30m, before t25+10m=t0+35m), samples
	// must also be expired so no orphan sample survives past base.
	_, sampleLive := cache.samples.Get(key, t0.Add(31*time.Minute))
	require.False(t, sampleLive, "sample TTL must be capped to remaining base TTL")

	// Also verify fresh writes when SampleTTL > BaseTTL never outlive BaseTTL.
	shortBaseCfg := &TableInfoCacheConfig{
		BaseTTL:                5 * time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              10 * time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
	}
	shortCache := NewTableInfoLayeredCache(shortBaseCfg)
	defer shortCache.Close()
	shortCache.setTableInfoAt(key, buildTestTableInfoWithSamples(10), t0, false)
	_, sampleLive = shortCache.samples.Get(key, t0.Add(6*time.Minute))
	require.False(t, sampleLive, "sample TTL must not exceed BaseTTL")
}

func TestTableInfoLayeredCache_OversizedSampleEvictionDoesNotIncrementRevision(t *testing.T) {
	t0 := time.Unix(2000, 0)
	cfg := &TableInfoCacheConfig{
		BaseTTL:                30 * time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              10 * time.Minute,
		MaxSampleEntries:       8,
		MaxSampleBytes:         1, // smaller than any sample page
		MaxSampledRowsPerEntry: 100,
	}
	cache := NewTableInfoLayeredCache(cfg)
	require.NotNil(t, cache)
	defer cache.Close()

	key := tableCacheKey("test", "users")
	res := cache.setTableInfoAt(key, buildTestTableInfoWithSamples(10), t0, false)
	require.Zero(t, res.sampleRevision, "evicted oversized sample must not produce non-zero sampleRevision")
	require.Nil(t, res.storedPages, "evicted oversized sample must not return storedPages")
	require.Zero(t, cache.sampleRevision, "evicted oversized sample must not increment cache sampleRevision")
	require.Zero(t, cache.samples.Stats().Entries)

	base, ok := cache.base.Get(key, t0)
	require.True(t, ok)
	require.Zero(t, base.sampleRevision, "base header must record sampleRevision=0 when sample was evicted")
	require.Nil(t, cache.borrowSampledTableInfo(key, t0))
}

func TestTableInfoLayeredCache_InvalidateDuringInFlightLoadDiscardsStaleWrite(t *testing.T) {
	cache := NewTableInfoLayeredCache(&TableInfoCacheConfig{
		BaseTTL:                30 * time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              10 * time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
	})
	require.NotNil(t, cache)
	defer cache.Close()

	key := cache.relationKey("test", "users")

	// Case 1: Invalidate during in-flight load with no replacement load leaves cache empty.
	started := make(chan struct{})
	release := make(chan struct{})
	type loadOut struct {
		info *TableInfo
		err  error
	}
	done := make(chan loadOut, 1)
	go func() {
		info, _, err := cache.loadTableInfo(context.Background(), key, tableLoadOptions{
			detail: tableInfoDetailSamples,
			loader: func(uint64) (*TableInfo, error) {
				close(started)
				<-release
				ti := buildTestTableInfoWithSamples(10)
				ti.Stats.TotalRows = 1000
				return ti, nil
			},
		})
		done <- loadOut{info: info, err: err}
	}()

	<-started
	cache.InvalidateTable("test", "users")
	close(release)

	out := <-done
	require.NoError(t, out.err)
	require.NotNil(t, out.info)
	require.Zero(t, out.info.sampleRevision, "discarded stale load must not carry a cached sampleRevision")
	_, ok := cache.GetTableInfoByKey(key)
	require.False(t, ok, "stale in-flight load must not repopulate cache after InvalidateTable")
	require.Zero(t, cache.samples.Stats().Entries)

	// Case 2: Post-DDL load arriving while pre-DDL load is still in flight must NOT
	// coalesce onto the pre-DDL load and must survive after the pre-DDL load finishes.
	staleStarted := make(chan struct{})
	staleRelease := make(chan struct{})
	staleDone := make(chan loadOut, 1)
	go func() {
		info, _, err := cache.loadTableInfo(context.Background(), key, tableLoadOptions{
			detail: tableInfoDetailSamples,
			loader: func(uint64) (*TableInfo, error) {
				close(staleStarted)
				<-staleRelease
				ti := buildTestTableInfoWithSamples(10)
				ti.Stats.TotalRows = 1111
				return ti, nil
			},
		})
		staleDone <- loadOut{info: info, err: err}
	}()

	<-staleStarted
	cache.InvalidateTable("test", "users")

	fresh, _, err := cache.loadTableInfo(context.Background(), key, tableLoadOptions{
		detail: tableInfoDetailSamples,
		loader: func(uint64) (*TableInfo, error) {
			ti := buildTestTableInfoWithSamples(12)
			ti.Stats.TotalRows = 2222
			return ti, nil
		},
	})
	require.NoError(t, err)
	require.Equal(t, int64(2222), fresh.Stats.TotalRows)

	close(staleRelease)
	<-staleDone

	cached, ok := cache.GetTableInfoByKey(key)
	require.True(t, ok)
	require.Equal(t, int64(2222), cached.Stats.TotalRows, "pre-DDL load must not overwrite post-DDL entry")
}

func TestTableInfoLayeredCache_ConcurrentLoadAndInvalidateRace(t *testing.T) {
	cache := NewTableInfoLayeredCache(&TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         16,
		EnableSampleLayer:      true,
		SampleTTL:              30 * time.Second,
		MaxSampleEntries:       16,
		MaxSampledRowsPerEntry: 100,
	})
	require.NotNil(t, cache)
	defer cache.Close()

	key := cache.relationKey("test", "users")
	var wg sync.WaitGroup
	for worker := 0; worker < 6; worker++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				switch (id + i) % 4 {
				case 0:
					_, _, _ = cache.loadTableInfo(context.Background(), key, tableLoadOptions{
						detail:        tableInfoDetailSamples,
						borrowSamples: true,
						loader: func(uint64) (*TableInfo, error) {
							return buildTestTableInfoWithSamples(5), nil
						},
					})
				case 1:
					_, _, _ = cache.loadTableInfo(context.Background(), key, tableLoadOptions{
						detail: tableInfoDetailSamples,
						baseUpgrade: func() tableBaseUpgradePolicy {
							return tableBaseUpgradePolicy{preserveBaseExpiry: true}
						},
						loader: func(uint64) (*TableInfo, error) {
							return buildTestTableInfoWithSamples(5), nil
						},
					})
				case 2:
					cache.InvalidateTable("test", "users")
				case 3:
					_, _ = cache.GetTableInfoByKey(key)
					_ = cache.borrowSampledTableInfo(key.Encode(), time.Now())
				}
			}
		}(worker)
	}
	wg.Wait()
}
