package db

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestTableInfoLayeredCacheIsolatesSameTableNameAcrossDatabases(t *testing.T) {
	cache := NewTableInfoLayeredCache(&TableInfoCacheConfig{
		BaseTTL:        time.Minute,
		MaxBaseEntries: 8,
	})
	require.NotNil(t, cache)
	defer cache.Close()

	dbA := buildTestTableInfoWithSamples(10)
	dbA.Meta.Schema = "db_a"
	dbA.Stats.Database = "db_a"
	dbA.Stats.TotalRows = 11
	dbB := buildTestTableInfoWithSamples(20)
	dbB.Meta.Schema = "db_b"
	dbB.Stats.Database = "db_b"
	dbB.Stats.TotalRows = 22

	cache.SetTableInfo("db_a", "users", dbA)
	cache.SetTableInfo("db_b", "users", dbB)

	gotA, ok := cache.GetTableInfo("db_a", "users")
	require.True(t, ok)
	require.Equal(t, int64(11), gotA.Stats.TotalRows)
	gotB, ok := cache.GetTableInfo("db_b", "users")
	require.True(t, ok)
	require.Equal(t, int64(22), gotB.Stats.TotalRows)

	cache.InvalidateTable("db_a", "users")
	_, ok = cache.GetTableInfo("db_a", "users")
	require.False(t, ok)
	gotB, ok = cache.GetTableInfo("db_b", "users")
	require.True(t, ok)
	require.Equal(t, int64(22), gotB.Stats.TotalRows)
}

func TestTableInfoLayeredCacheMode0DoesNotCollideFoldedNames(t *testing.T) {
	cache := NewTableInfoLayeredCacheWithCanonicalizer(&TableInfoCacheConfig{
		BaseTTL:        time.Minute,
		MaxBaseEntries: 8,
	}, relation.MustCanonicalizer(0))
	require.NotNil(t, cache)
	defer cache.Close()

	foo := buildTestTableInfoWithSamples(3)
	foo.Meta.Schema = "Shop"
	foo.Meta.Name = "Foo"
	foo.Stats.Database = "Shop"
	foo.Stats.Table = "Foo"
	foo.Stats.TotalRows = 3
	lower := buildTestTableInfoWithSamples(7)
	lower.Meta.Schema = "Shop"
	lower.Meta.Name = "foo"
	lower.Stats.Database = "Shop"
	lower.Stats.Table = "foo"
	lower.Stats.TotalRows = 7

	cache.SetTableInfo("Shop", "Foo", foo)
	cache.SetTableInfo("Shop", "foo", lower)

	gotFoo, ok := cache.GetTableInfo("Shop", "Foo")
	require.True(t, ok)
	require.Equal(t, int64(3), gotFoo.Stats.TotalRows)
	require.Equal(t, "Foo", gotFoo.Meta.Name)
	gotLower, ok := cache.GetTableInfo("Shop", "foo")
	require.True(t, ok)
	require.Equal(t, int64(7), gotLower.Stats.TotalRows)
	require.Equal(t, "foo", gotLower.Meta.Name)

	cache.InvalidateTable("Shop", "Foo")
	_, ok = cache.GetTableInfo("Shop", "Foo")
	require.False(t, ok)
	gotLower, ok = cache.GetTableInfo("Shop", "foo")
	require.True(t, ok)
	require.Equal(t, int64(7), gotLower.Stats.TotalRows)
}
