package db

import (
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestTableInfoLayeredCacheNonPositiveCapacityDisablesLayer(t *testing.T) {
	for _, capacity := range []int{0, -1} {
		t.Run(fmt.Sprintf("base_%d", capacity), func(t *testing.T) {
			cache := NewTableInfoLayeredCache(&TableInfoCacheConfig{
				BaseTTL: time.Hour, MaxBaseEntries: capacity,
			})
			t.Cleanup(cache.Close)
			cache.SetTableInfo("test", "users", buildTestTableInfoWithSamples(1))
			got, ok := cache.GetTableInfo("test", "users")
			assert.False(t, ok)
			assert.Nil(t, got)
		})
		t.Run(fmt.Sprintf("samples_%d", capacity), func(t *testing.T) {
			cache := NewTableInfoLayeredCache(&TableInfoCacheConfig{
				BaseTTL: time.Hour, MaxBaseEntries: 1,
				EnableSampleLayer: true, SampleTTL: time.Hour, MaxSampleEntries: capacity,
			})
			t.Cleanup(cache.Close)
			cache.SetTableInfo("test", "users", buildTestTableInfoWithSamples(1))
			got, ok := cache.GetTableInfo("test", "users")
			require.True(t, ok)
			require.NotNil(t, got.Stats)
			assert.Equal(t, int64(1000), got.Stats.TotalRows)
			assert.Empty(t, got.Stats.PageSamples)
		})
	}
}

func TestTableInfoLayeredCacheKeepsExplicitNonPositiveTTL(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, ttl := range []time.Duration{0, -time.Second} {
		t.Run(ttl.String(), func(t *testing.T) {
			cache := NewTableInfoLayeredCache(&TableInfoCacheConfig{
				BaseTTL: ttl, MaxBaseEntries: 1,
			})
			t.Cleanup(cache.Close)
			key := tableCacheKey("test", "users")
			cache.setTableInfoAt(key, buildTestTableInfoWithSamples(1), now, false)
			_, ok := cache.getTableInfo(key, now)
			assert.Equal(t, ttl == 0, ok, "expiry is exclusive at the exact deadline")
			_, ok = cache.getTableInfo(key, now.Add(time.Nanosecond))
			assert.False(t, ok, "explicit TTL must not fall back to the default")
		})
	}
}

func TestTableInfoLayeredCacheSampleTTLDoesNotExpireBase(t *testing.T) {
	cache := NewTableInfoLayeredCache(&TableInfoCacheConfig{
		BaseTTL: time.Hour, MaxBaseEntries: 1,
		EnableSampleLayer: true, SampleTTL: time.Minute, MaxSampleEntries: 1,
	})
	t.Cleanup(cache.Close)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	key := tableCacheKey("test", "users")
	cache.setTableInfoAt(key, buildTestTableInfoWithSamples(1), now, false)
	got, ok := cache.getTableInfo(key, now.Add(time.Minute))
	require.True(t, ok)
	require.Len(t, got.Stats.PageSamples, 1)

	got, ok = cache.getTableInfo(key, now.Add(time.Minute+time.Nanosecond))
	require.True(t, ok)
	assert.Equal(t, int64(1000), got.Stats.TotalRows)
	assert.Empty(t, got.Stats.PageSamples)
}

func TestTableInfoLayeredCacheConcurrentCloseAndBoundedGenerations(t *testing.T) {
	// Concurrent Close() must not panic on closing stopCh.
	cfg := DefaultTableInfoCacheConfig()
	cfg.SweepInterval = 10 * time.Millisecond
	cache := NewTableInfoLayeredCache(cfg)

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cache.Close()
		}()
	}
	wg.Wait()

	// tableGenerations stays bounded while preserving monotonicity.
	genCfg := DefaultTableInfoCacheConfig()
	genCfg.MaxBaseEntries = 8
	genCfg.SweepInterval = 0
	genCache := NewTableInfoLayeredCache(genCfg)
	defer genCache.Close()

	key0 := relation.Key{Database: "app", Table: "t_0"}
	genCache.InvalidateRelation(key0)
	prevGen0 := genCache.tableGeneration(key0.Encode())
	require.Greater(t, prevGen0, uint64(0))

	limit := genCache.maxTableGenerations()
	for i := 1; i <= limit+250; i++ {
		genCache.InvalidateRelation(relation.Key{Database: "app", Table: "t_" + strconv.Itoa(i)})
	}
	genCache.writeMu.RLock()
	mapSize := len(genCache.tableGenerations)
	genCache.writeMu.RUnlock()
	require.LessOrEqual(t, mapSize, limit, "tableGenerations must be pruned once cap is exceeded")
	require.GreaterOrEqual(t, genCache.tableGeneration(key0.Encode()), prevGen0, "tableGeneration must remain monotonic after pruning")
}

func TestEstimatePageSamplesDeterministicLargeNestedContainers(t *testing.T) {
	// Nested map[string]any (>16 keys) and []any (>16 elements) must yield
	// identical, non-trivial byte estimates across repeated calls and enforce
	// MaxSampleBytes eviction without collapsing to a tiny constant.
	nestedMap := make(map[string]any, 40)
	nestedSlice := make([]any, 24)
	for i := range 40 {
		key := fmt.Sprintf("k_%02d", i)
		nestedMap[key] = string(make([]byte, (i+1)*17))
	}
	for i := range 24 {
		nestedSlice[i] = make([]byte, (i+1)*13)
	}
	page := &PageSample{
		PageNumber:  1,
		RecordCount: 1,
		Rows: []map[string]any{
			{"id": int64(1), "doc": nestedMap, "items": nestedSlice},
		},
	}

	want, ok := estimatePageSamplesBytesChecked([]*PageSample{page})
	require.True(t, ok)
	require.Greater(t, want, int64(4000), "nested containers must reflect payload size rather than a flat constant")
	for range 32 {
		got, supported := estimatePageSamplesBytesChecked([]*PageSample{page})
		require.True(t, supported)
		require.Equal(t, want, got)
	}

	// Verify budget admission and eviction using nested containers.
	ti1 := buildTestTableInfoWithSamples(1)
	ti1.Meta.Name = "nested_a"
	ti1.Stats.Table = "nested_a"
	ti1.Stats.PageSamples = []*PageSample{page}

	ti2 := buildTestTableInfoWithSamples(1)
	ti2.Meta.Name = "nested_b"
	ti2.Stats.Table = "nested_b"
	ti2.Stats.PageSamples = []*PageSample{page}

	cache := NewTableInfoLayeredCache(&TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampleBytes:         want,
		MaxSampledRowsPerEntry: 100,
	})
	t.Cleanup(cache.Close)

	cache.SetTableInfo("test", "nested_a", ti1)
	assert.Equal(t, want, cache.samples.Stats().UsedBytes)

	// Bidirectional isolation on nested map[string]any / []any / []byte.
	nestedMap["k_00"] = "mutated_by_caller"
	nestedSlice[0].([]byte)[0] = 0xFF
	gotA, hitA := cache.GetTableInfo("test", "nested_a")
	require.True(t, hitA)
	require.Len(t, gotA.Stats.PageSamples, 1)
	assert.NotEqual(t, "mutated_by_caller", gotA.Stats.PageSamples[0].Rows[0]["doc"].(map[string]any)["k_00"])
	assert.Equal(t, byte(0), gotA.Stats.PageSamples[0].Rows[0]["items"].([]any)[0].([]byte)[0])

	// Second table with same weight must evict nested_a's sample layer under MaxSampleBytes.
	cache.SetTableInfo("test", "nested_b", ti2)
	gotAAfter, hitAAfter := cache.GetTableInfo("test", "nested_a")
	require.True(t, hitAAfter)
	assert.Empty(t, gotAAfter.Stats.PageSamples, "older nested sample must be evicted by MaxSampleBytes")
	gotB, hitB := cache.GetTableInfo("test", "nested_b")
	require.True(t, hitB)
	assert.Len(t, gotB.Stats.PageSamples, 1)
}

func TestMonotonicWriteWithOpaqueSamplesDoesNotDowngradeValidSamples(t *testing.T) {
	cache := NewTableInfoLayeredCache(&TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampleBytes:         64 * 1024 * 1024,
		MaxSampledRowsPerEntry: 100,
	})
	t.Cleanup(cache.Close)

	key := cache.relationKey("test", "users")
	gen := cache.tableGeneration(key.Encode())
	valid := buildTestTableInfoWithSamples(5)
	first := cache.setTableInfoMonotonic(key, valid, gen, tableBaseUpgradePolicy{})
	require.NotZero(t, first.sampleRevision)

	type opaquePayload struct{ secret int }
	opaque := buildTestTableInfoWithSamples(5)
	opaque.Stats.PageSamples[0].Rows = []map[string]any{{"id": 1, "bad": opaquePayload{secret: 7}}}
	second := cache.setTableInfoMonotonic(key, opaque, gen, tableBaseUpgradePolicy{})
	assert.Zero(t, second.sampleRevision, "opaque sample write must not downgrade existing valid samples")

	got, ok := cache.GetTableInfoByKey(key)
	require.True(t, ok)
	assert.Equal(t, first.sampleRevision, got.sampleRevision)
	assert.True(t, got.HasPageSamples())
}
