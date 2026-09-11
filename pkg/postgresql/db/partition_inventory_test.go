package db

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func inventoryCacheRelation() *Relation {
	return &Relation{OID: 10, Schema: "public", Name: "events", Kind: "p",
		Columns:            []Column{{AttributeNumber: 1, Name: "id", Identity: "d", SequenceBacked: true, DefaultExpression: "nextval('events_id_seq'::regclass)"}},
		PartitionInventory: []Partition{{RelationOID: 11, ParentOID: 10, Schema: "public", Name: "events_1"}, {RelationOID: 12, ParentOID: 10, Schema: "public", Name: "events_2"}},
	}
}

func TestPartitionInventoryCacheCopiesAndAncestorInvalidation(t *testing.T) {
	for _, mode := range []string{"oid", "name"} {
		t.Run(mode, func(t *testing.T) {
			cache := NewMetadataCache()
			root := inventoryCacheRelation()
			key := MetadataCacheKey{RelationOID: root.OID, Level: MetadataBase}
			otherKey := MetadataCacheKey{RelationOID: 20, Level: MetadataBase}
			cache.Put(key, root)
			cache.Put(otherKey, &Relation{OID: 20, Schema: "archive", Name: "events_1"})
			root.PartitionInventory[0].Name = "caller_mutation"
			root.Columns[0].Identity = "a"
			got, ok := cache.Get(key)
			if !ok || got.PartitionInventory[0].Name != "events_1" || got.Columns[0].Identity != "d" {
				t.Fatalf("Put aliases source: %#v", got)
			}
			got.PartitionInventory[0].Name = "reader_mutation"
			got.Columns[0].DefaultExpression = "changed"
			again, _ := cache.Get(key)
			if again.PartitionInventory[0].Name != "events_1" || again.Columns[0].DefaultExpression == "changed" {
				t.Fatalf("Get aliases cache: %#v", again)
			}
			if mode == "oid" {
				cache.Invalidate(11)
			} else {
				cache.InvalidateName("public", "events_1")
			}
			if _, hit := cache.Get(key); hit {
				t.Fatal("descendant invalidation left ancestor inventory cached")
			}
			if _, hit := cache.Get(otherKey); !hit {
				t.Fatal("invalidated unrelated relation")
			}
		})
	}
}

func TestPartitionInventoryDigestIncludesFactsButNotOrder(t *testing.T) {
	relation := inventoryCacheRelation()
	before, _ := json.Marshal(relation)
	first := SnapshotDigest([]*Relation{relation})
	copy := cloneRelation(relation)
	copy.PartitionInventory[0], copy.PartitionInventory[1] = copy.PartitionInventory[1], copy.PartitionInventory[0]
	if got := SnapshotDigest([]*Relation{copy}); got != first {
		t.Fatal("inventory order changed digest")
	}
	copy.PartitionInventory[0].Bound = "FOR VALUES FROM (1) TO (2)"
	if got := SnapshotDigest([]*Relation{copy}); got == first {
		t.Fatal("partition bound change absent from digest")
	}
	copy = cloneRelation(relation)
	copy.Columns[0].Identity = "a"
	if got := SnapshotDigest([]*Relation{copy}); got == first {
		t.Fatal("identity change absent from digest")
	}
	after, _ := json.Marshal(relation)
	if string(before) != string(after) {
		t.Fatal("digest mutated source")
	}
	legacy, _ := json.Marshal(&Relation{OID: 10, Columns: []Column{{Name: "id"}}})
	for _, field := range []string{"PartitionInventory", "Identity", "SequenceBacked", "DefaultExpression", "Generated"} {
		if strings.Contains(string(legacy), `"`+field+`"`) {
			t.Fatalf("zero-value field changed legacy JSON: %s", legacy)
		}
	}
	var roundtrip Relation
	if err := json.Unmarshal(before, &roundtrip); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(&roundtrip, relation) {
		t.Fatal("catalog JSON roundtrip lost inventory or identity facts")
	}
}

func TestPartitionInventoryCacheConcurrentCopies(t *testing.T) {
	cache := NewMetadataCache()
	relation := inventoryCacheRelation()
	key := MetadataCacheKey{RelationOID: relation.OID, Level: MetadataBase}
	cache.Put(key, relation)
	var workers sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := 0; i < 50; i++ {
				cache.Put(key, relation)
				if copy, ok := cache.Get(key); ok {
					copy.PartitionInventory[0].Name = "private"
					SnapshotDigest([]*Relation{copy})
				}
				cache.Invalidate(11)
			}
		}()
	}
	workers.Wait()
	if relation.PartitionInventory[0].Name != "events_1" {
		t.Fatal("cache mutated shared source")
	}
}
