//go:build soak

package db

import (
	"testing"
	"time"
)

func TestSoakInspectDoesNotChangeCounters(t *testing.T) {
	c := NewTableInfoLayeredCache(nil)
	defer c.Close()

	c.SetTableInfo("test", "users", buildTestTableInfoWithSamples(10))
	c.statsFingerprints.Set("key", "fingerprint", time.Now())
	c.virtualIndexStats.Set("vidx", IndexStats{
		Name:                "idx_test",
		Columns:             []*IndexColumn{{Name: "id", NameL: "id", Position: 1}},
		PrefixCardinalities: []int64{100},
	}, time.Now())

	a, b := c.SoakInspect(), c.SoakInspect()
	if a.Layers["statsFingerprints"] != b.Layers["statsFingerprints"] || a.Layers["statsFingerprints"].Entries != 1 {
		t.Fatal(a, b)
	}
	if a.Layers["base"] != b.Layers["base"] || a.Layers["base"].Entries != 1 {
		t.Fatal(a, b)
	}
	if a.Layers["virtualIndexStats"] != b.Layers["virtualIndexStats"] || a.Layers["virtualIndexStats"].Entries != 1 {
		t.Fatal(a, b)
	}
	if a.EstimatedBytes["statsFingerprints"] != 14 {
		t.Fatal(a.EstimatedBytes)
	}
	if a.EstimatedBytes["base"] <= 0 || a.EstimatedBytes["base"] != b.EstimatedBytes["base"] {
		t.Fatalf("unexpected base estimated bytes: %v vs %v", a.EstimatedBytes["base"], b.EstimatedBytes["base"])
	}
	if a.EstimatedBytes["samples"] <= 0 || a.EstimatedBytes["samples"] != b.EstimatedBytes["samples"] {
		t.Fatalf("unexpected samples estimated bytes: %v vs %v", a.EstimatedBytes["samples"], b.EstimatedBytes["samples"])
	}
	if a.EstimatedBytes["virtualIndexStats"] <= 0 || a.EstimatedBytes["virtualIndexStats"] != b.EstimatedBytes["virtualIndexStats"] {
		t.Fatalf("unexpected virtualIndexStats estimated bytes: %v vs %v", a.EstimatedBytes["virtualIndexStats"], b.EstimatedBytes["virtualIndexStats"])
	}

	c.Close()
	if c.SoakInspect().Layers["statsFingerprints"].Entries != 0 {
		t.Fatal("not cleared")
	}
}
