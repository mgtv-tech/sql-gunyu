package db

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
			cache.setTableInfo(key, buildTestTableInfoWithSamples(1), now)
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
	cache.setTableInfo(key, buildTestTableInfoWithSamples(1), now)
	got, ok := cache.getTableInfo(key, now.Add(time.Minute))
	require.True(t, ok)
	require.Len(t, got.Stats.PageSamples, 1)

	got, ok = cache.getTableInfo(key, now.Add(time.Minute+time.Nanosecond))
	require.True(t, ok)
	assert.Equal(t, int64(1000), got.Stats.TotalRows)
	assert.Empty(t, got.Stats.PageSamples)
}
