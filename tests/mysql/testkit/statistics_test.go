package testkit

import (
	"encoding/json"
	"testing"
)

func sampledInput() Input {
	return Input{Database: "fixture", Version: "8.0.45", CatalogRef: "catalogs/sampled-commerce-v1.json", StatisticsRef: "statistics/commerce-sampled-v1.json", Relations: []string{"fixture.users"}}
}

func TestSampledStatisticsRejectIncoherentEvidence(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Dataset)
	}{
		{"missing sample", func(d *Dataset) {
			s := d.Statistics.Tables["fixture.users"]
			s.Sample = nil
			d.Statistics.Tables["fixture.users"] = s
		}},
		{"unavailable with sample", func(d *Dataset) {
			s := d.Statistics.Tables["fixture.users"]
			s.Distribution = "unavailable"
			s.Reason = "permission"
			d.Statistics.Tables["fixture.users"] = s
		}},
		{"empty population", func(d *Dataset) { *d.Statistics.Tables["fixture.users"].RowEstimate = 0 }},
		{"random bounds", func(d *Dataset) { d.Statistics.Tables["fixture.users"].Sample.Max = 100 }},
		{"unknown column", func(d *Dataset) { d.Statistics.Tables["fixture.users"].Sample.Column = "missing" }},
		{"missing column", func(d *Dataset) { d.Statistics.Tables["fixture.users"].Sample.Rows[0].Values = nil }},
		{"unbounded allocation", func(d *Dataset) { d.Statistics.Tables["fixture.users"].Sample.Rows[0].Count = 10000000 }},
		{"negative repeat", func(d *Dataset) { d.Statistics.Tables["fixture.users"].Sample.Rows[0].Count = -1 }},
		{"incomplete bounded read", func(d *Dataset) { d.Statistics.Tables["fixture.users"].Sample.Rows[0].Count = 2 }},
		{"null sampling key", func(d *Dataset) {
			d.Statistics.Tables["fixture.users"].Sample.Rows[0].Values[0] = json.RawMessage(`null`)
		}},
		{"outside bounds", func(d *Dataset) { d.Statistics.Tables["fixture.users"].Sample.Rows[0].Values[0] = json.RawMessage(`3`) }},
		{"wrong string type", func(d *Dataset) {
			d.Statistics.Tables["fixture.users"].Sample.Rows[0].Values[1] = json.RawMessage(`42`)
		}},
		{"duplicate unique key", func(d *Dataset) { *d.Catalog.Tables[0].Indexes[0].Unique = true }},
		{"unsupported version", func(d *Dataset) { d.Statistics.Versions = []string{"8.0.44"} }},
		{"overlapping versions", func(d *Dataset) { d.Statistics.Versions = []string{"8.0.45", "8.0.45"} }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			input := sampledInput()
			d, err := Resolve(Root(), input)
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(&d)
			root := t.TempDir()
			writeJSON(t, root, input.CatalogRef, d.Catalog)
			writeJSON(t, root, input.StatisticsRef, d.Statistics)
			if _, err := Resolve(root, input); err == nil {
				t.Fatal("incoherent sampled evidence accepted")
			}
		})
	}
}

func TestSampledStatisticsVersionIsolationAndVariant(t *testing.T) {
	for _, version := range []string{"8.0.45", "8.4.0"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			input := sampledInput()
			input.Version = version
			d, err := Resolve(Root(), input)
			if err != nil {
				t.Fatal(err)
			}
			fingerprint := d.Fingerprint
			d.Statistics.Tables["fixture.users"].Sample.Rows[0].Values[1][1] = 'X'
			d.Statistics.Versions[0] = "changed"
			again, err := Resolve(Root(), input)
			if err != nil || again.Fingerprint != fingerprint {
				t.Fatalf("mutable evidence leaked: %v", err)
			}
			input.VariantRef = "variants/sampled-users-with-city-index-v1.json"
			variant, err := Resolve(Root(), input)
			if err != nil || len(variant.Catalog.Tables[0].Indexes) != 2 || variant.Fingerprint == fingerprint {
				t.Fatalf("invalid variant: %v", err)
			}
		})
	}
	input := sampledInput()
	input.Version = "8.4.1"
	if _, err := Resolve(Root(), input); err == nil {
		t.Fatal("missing version evidence accepted")
	}
	input = sampledInput()
	input.Execution = "metadata"
	if _, err := Resolve(Root(), input); err == nil {
		t.Fatal("sampled evidence ignored by metadata-only execution")
	}
}
