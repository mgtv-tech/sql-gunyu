package db

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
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

func TestDBContext_GetTableInfo_RetainsSamplesLocally(t *testing.T) {
	cfg := &TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              20 * time.Millisecond,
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

	got, err := dbCtx.GetTableInfo("test", "users")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.NotNil(t, got.Stats)
	assert.Len(t, got.Stats.PageSamples, 1)

	local := dbCtx.schemaCache.Get("test").tables.Get("users")
	require.NotNil(t, local)
	require.NotNil(t, local.info)
	require.NotNil(t, local.info.Stats)
	assert.Len(t, local.info.Stats.PageSamples, 1)

	time.Sleep(30 * time.Millisecond)

	again, err := dbCtx.GetTableInfo("test", "users")
	require.NoError(t, err)
	require.NotNil(t, again)
	require.NotNil(t, again.Stats)
	assert.Len(t, again.Stats.PageSamples, 1)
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
