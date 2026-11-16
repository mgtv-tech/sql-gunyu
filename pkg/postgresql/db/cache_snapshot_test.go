package db

import (
	"reflect"
	"sync"
	"testing"
)

// MySQL's layered-cache copy contracts also apply to PG catalog snapshots,
// including PG-specific nested statistics and index attributes.
func TestMetadataCacheDeepCopy(t *testing.T) {
	mutations := []struct {
		name   string
		change func(*Relation)
	}{
		{"column", func(r *Relation) { r.Columns[0].Name = "changed" }},
		{"index_key", func(r *Relation) { r.Indexes[0].KeyColumns[0] = "changed" }},
		{"index_include", func(r *Relation) { r.Indexes[0].IncludeColumns[0] = "changed" }},
		{"index_direction", func(r *Relation) { r.Indexes[0].Directions[0] = "DESC" }},
		{"index_null_order", func(r *Relation) { r.Indexes[0].NullOrdering[0] = "NULLS FIRST" }},
		{"index_opclass", func(r *Relation) { r.Indexes[0].OperatorClasses[0] = "changed" }},
		{"index_collation", func(r *Relation) { r.Indexes[0].Collations[0] = "changed" }},
		{"index_builtin", func(r *Relation) { r.Indexes[0].OperatorClassBuiltinDefault[0] = false }},
		{"index_collation_oid", func(r *Relation) { r.Indexes[0].CollationOIDs[0]++ }},
		{"mcv", func(r *Relation) { r.Statistics[0].MostCommonValues[0] = "changed" }},
		{"mcv_frequency", func(r *Relation) { r.Statistics[0].MostCommonFreqs[0] = .9 }},
		{"histogram", func(r *Relation) { r.Statistics[0].HistogramBounds[0] = "changed" }},
		{"extended_columns", func(r *Relation) { r.ExtendedStatistics[0].Columns[0] = "changed" }},
		{"extended_kinds", func(r *Relation) { r.ExtendedStatistics[0].Kinds[0] = "changed" }},
		{"extended_frequencies", func(r *Relation) { r.ExtendedStatistics[0].MostCommonFrequencies[0] = .9 }},
		{"extended_base_frequencies", func(r *Relation) { r.ExtendedStatistics[0].MostCommonBaseFrequencies[0] = .9 }},
		{"partition", func(r *Relation) { r.Partitions[0].Name = "changed" }},
		{"partition_inventory", func(r *Relation) { r.PartitionInventory[0].Name = "changed" }},
		{"publication", func(r *Relation) { r.Publications[0].Name = "changed" }},
	}
	for _, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			key := MetadataCacheKey{RelationOID: 42, Level: MetadataStats}
			cache := NewMetadataCache()
			input, want := mysqlMigrationCacheRelation(), mysqlMigrationCacheRelation()
			cache.Put(key, input)
			mutation.change(input)
			got, ok := cache.Get(key)
			if !ok || !reflect.DeepEqual(got, want) {
				t.Fatalf("input mutation leaked: got=%+v want=%+v", got, want)
			}
			mutation.change(got)
			again, ok := cache.Get(key)
			if !ok || !reflect.DeepEqual(again, want) {
				t.Fatalf("output mutation leaked: got=%+v want=%+v", again, want)
			}
		})
	}
}

func TestMetadataCacheConcurrentSnapshots(t *testing.T) {
	cache := NewMetadataCache()
	key := MetadataCacheKey{RelationOID: 42, Level: MetadataStats}
	cache.Put(key, mysqlMigrationCacheRelation())
	var wait sync.WaitGroup
	for i := 0; i < 32; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for j := 0; j < 20; j++ {
				got, ok := cache.Get(key)
				if !ok || !reflect.DeepEqual(got, mysqlMigrationCacheRelation()) {
					t.Error("reader saw mutable shared snapshot")
					return
				}
				got.Indexes[0].IncludeColumns[0] = "private"
				got.Statistics[0].MostCommonValues[0] = "private"
				cache.Put(key, mysqlMigrationCacheRelation())
			}
		}()
	}
	wait.Wait()
}

func TestMetadataCacheInvalidationAndLevels(t *testing.T) {
	cache := NewMetadataCache()
	stats := MetadataCacheKey{RelationOID: 42, Level: MetadataStats}
	base := stats
	base.Level = MetadataBase
	other := stats
	other.RelationOID = 43
	cache.Put(stats, mysqlMigrationCacheRelation())
	if _, ok := cache.Get(base); ok {
		t.Fatal("stats entry falsely satisfied another level key")
	}
	baseValue := &Relation{OID: 42, Schema: "public", Name: "orders"}
	cache.Put(base, baseValue)
	got, ok := cache.Get(stats)
	if !ok || !reflect.DeepEqual(got, mysqlMigrationCacheRelation()) {
		t.Fatal("late base publication downgraded statistics")
	}
	cache.Put(other, &Relation{OID: 43, Schema: "audit", Name: "orders"})
	cache.InvalidateName("public", "orders")
	for _, key := range []MetadataCacheKey{base, stats} {
		if _, ok := cache.Get(key); ok {
			t.Fatal("named invalidation retained a metadata level")
		}
	}
	if _, ok := cache.Get(other); !ok {
		t.Fatal("named invalidation crossed schema identity")
	}
	cache.Put(stats, mysqlMigrationCacheRelation())
	cache.Clear()
	for _, key := range []MetadataCacheKey{base, stats, other} {
		if _, ok := cache.Get(key); ok {
			t.Fatal("Clear retained cache data")
		}
	}
	cache.Put(stats, nil)
	if _, ok := cache.Get(stats); ok {
		t.Fatal("nil result was cached")
	}
	var absent *MetadataCache
	absent.Put(stats, baseValue)
	absent.Invalidate(42)
	absent.InvalidateName("public", "orders")
	absent.Clear()
	if got, hit := absent.Get(stats); hit || got != nil {
		t.Fatal("nil cache returned a hit")
	}
}

func mysqlMigrationCacheRelation() *Relation {
	return &Relation{
		OID: 42, Schema: "public", Name: "orders",
		Columns:            []Column{{Name: "id"}},
		Indexes:            []Index{{KeyColumns: []string{"id"}, IncludeColumns: []string{"status"}, Directions: []string{"ASC"}, NullOrdering: []string{"NULLS LAST"}, OperatorClasses: []string{"int4_ops"}, Collations: []string{"default"}, OperatorClassBuiltinDefault: []bool{true}, CollationOIDs: []uint32{100}}},
		Statistics:         []ColumnStatistics{{MostCommonValues: []string{"paid"}, MostCommonFreqs: []float64{.4}, HistogramBounds: []string{"a", "z"}}},
		ExtendedStatistics: []ExtendedStatistics{{Columns: []string{"id", "status"}, Kinds: []string{"m"}, MostCommonFrequencies: []float64{.4}, MostCommonBaseFrequencies: []float64{.2}}},
		Partitions:         []Partition{{RelationOID: 42, Name: "orders"}},
		PartitionInventory: []Partition{{RelationOID: 44, ParentOID: 42, Name: "orders_child"}},
		Publications:       []Publication{{Name: "orders_publication", Update: true}},
	}
}
