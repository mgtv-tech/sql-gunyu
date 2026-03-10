package db

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func buildTestTableInfoWithSamples(recordCount int) *TableInfo {
	page := &PageSample{
		Rows:        []map[string]any{{"id": 1, "name": "a"}},
		PageNumber:  0,
		RecordCount: recordCount,
	}
	return &TableInfo{
		Meta: &TableMeta{Schema: "test", Name: "users"},
		Stats: &TableStats{
			Database:     "test",
			Table:        "users",
			TotalRows:    1000,
			SampledPages: 1,
			Columns: []*ColumnStats{
				{Name: "id", DistinctCount: 1000},
			},
			Indexes:     []*IndexStats{{Name: "PRIMARY", Cardinality: 1000}},
			PageSamples: []*PageSample{page},
		},
	}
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
	assert.Equal(t, estimatePageSampleBytes(page), page.ApproxBytes)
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
	cache.samples.mu.Lock()
	_, sampleStillCached := cache.samples.byKey[tableCacheKey("test", "users")]
	cache.samples.mu.Unlock()
	assert.True(t, sampleStillCached)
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
	cache.samples.mu.Lock()
	_, sampleStillCached := cache.samples.byKey[tableCacheKey("test", "users")]
	cache.samples.mu.Unlock()
	assert.False(t, sampleStillCached)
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

	cache.base.mu.Lock()
	baseLen := cache.base.lru.Len()
	cache.base.mu.Unlock()
	assert.Equal(t, 0, baseLen, "base layer should be cleaned by background sweep")

	require.NotNil(t, cache.samples)
	cache.samples.mu.Lock()
	sampleLen := cache.samples.lru.Len()
	cache.samples.mu.Unlock()
	assert.Equal(t, 0, sampleLen, "sample layer should be cleaned by background sweep")
}
