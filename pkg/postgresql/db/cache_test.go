package db

import (
	"reflect"
	"testing"
)

func TestMetadataCacheKeyIncludesPlanningContextAndReturnsCopies(t *testing.T) {
	cache := NewMetadataCache()
	identity := PlanningIdentity{
		Profile: "postgresql/17/v1", ServerVersionNum: 170002,
		DatabaseOID: 5, EffectiveRoleOID: 10, SearchPathDigest: "path",
		RLSContextDigest: "rls", PlannerSettingsDigest: "settings", SnapshotDigest: "snapshot",
	}
	key := MetadataCacheKey{Identity: identity, Level: MetadataStats, RelationOID: 42}
	original := &Relation{
		OID: 42, Schema: "public", Name: "orders",
		Columns:            []Column{{AttributeNumber: 1, Name: "id"}},
		Indexes:            []Index{{OID: 99, Name: "orders_pkey", KeyColumns: []string{"id"}}},
		ExtendedStatistics: []ExtendedStatistics{{Name: "orders_stats", Columns: []string{"id", "status"}}},
	}
	cache.Put(key, original)
	original.Columns[0].Name = "mutated-after-put"

	got, ok := cache.Get(key)
	if !ok || got.Columns[0].Name != "id" {
		t.Fatalf("cached value aliases input: %#v", got)
	}
	got.Indexes[0].KeyColumns[0] = "mutated-after-get"
	got.ExtendedStatistics[0].Columns[0] = "mutated-after-get"
	again, ok := cache.Get(key)
	if !ok || again.Indexes[0].KeyColumns[0] != "id" || again.ExtendedStatistics[0].Columns[0] != "id" {
		t.Fatalf("cached value aliases output: %#v", again)
	}

	variants := []MetadataCacheKey{key}
	fields := []func(*MetadataCacheKey){
		func(value *MetadataCacheKey) { value.Identity.Profile = "postgresql/16/v1" },
		func(value *MetadataCacheKey) { value.Identity.DatabaseOID++ },
		func(value *MetadataCacheKey) { value.Identity.EffectiveRoleOID++ },
		func(value *MetadataCacheKey) { value.Identity.SearchPathDigest = "other" },
		func(value *MetadataCacheKey) { value.Identity.RLSContextDigest = "other" },
		func(value *MetadataCacheKey) { value.Identity.SnapshotDigest = "other" },
		func(value *MetadataCacheKey) { value.Identity.PlannerSettingsDigest = "other" },
		func(value *MetadataCacheKey) { value.Identity.ServerVersionNum++ },
		func(value *MetadataCacheKey) { value.Level = MetadataBase },
		func(value *MetadataCacheKey) { value.RelationOID++ },
	}
	for _, mutate := range fields {
		variant := key
		mutate(&variant)
		variants = append(variants, variant)
		if _, hit := cache.Get(variant); hit {
			t.Fatalf("cache hit across identity boundary: %#v", variant)
		}
	}
	if reflect.DeepEqual(variants[0], variants[1]) {
		t.Fatal("test did not vary cache key")
	}

	cache.Invalidate(42)
	if _, hit := cache.Get(key); hit {
		t.Fatal("invalidated relation remained cached")
	}
}
