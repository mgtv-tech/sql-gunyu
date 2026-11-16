package db

import "testing"

func TestCacheReplacementClearsStaleStatistics(t *testing.T) {
	cache := NewMetadataCache()
	key := MetadataCacheKey{RelationOID: 42, Level: MetadataStats}
	initial := &Relation{OID: 42, Schema: "fixture", Name: "users", Tuples: 1000, Statistics: []ColumnStatistics{{Column: "city", NDistinct: 2, HasMostCommonValues: true, MostCommonValues: []string{"North", "South"}, MostCommonFreqs: []float64{.01, .99}, HasHistogram: true, HistogramBounds: []string{"A", "Z"}}}}
	cache.Put(key, initial)
	got, ok := cache.Get(key)
	if !ok || len(got.Statistics) != 1 || got.Statistics[0].MostCommonValues[0] != "North" {
		t.Fatal("initial statistics missing")
	}
	replacement := &Relation{OID: 42, Schema: "fixture", Name: "users", Tuples: 1000}
	cache.Put(key, replacement)
	again, ok := cache.Get(key)
	if !ok || again.Tuples != 1000 || len(again.Statistics) != 0 || len(cache.base.Snapshot(cache.now()).Entries[0].Value.relation.Statistics) != 0 {
		t.Fatal("replacement retained stale statistics distribution")
	}
	// Previously returned snapshots remain usable and immutable; invalidating
	// the cache cannot alter evidence already owned by an in-flight analysis.
	if len(initial.Statistics) != 1 || len(got.Statistics) != 1 || got.Statistics[0].MostCommonValues[0] != "North" {
		t.Fatal("replacement mutated a prior observation")
	}
}
