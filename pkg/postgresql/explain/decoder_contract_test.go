package explain

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func BenchmarkNativeDecode(b *testing.B) {
	raw, err := os.ReadFile("testdata/postgresql16_hash_join.json")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Decode(raw, "16.6"); err != nil {
			b.Fatal(err)
		}
	}
}

// Adapt MySQL numeric-field malformed-input and version-fallback contracts to
// native PG fields: PG JSON uses numeric values, not MySQL's string percentages.
func TestNativePlanMalformedFields(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{"empty_document", `[]`}, {"multiple_documents", `[{"Plan":{}},{"Plan":{}}]`},
		{"missing_plan", `[{}]`}, {"null_plan", `[{"Plan":null}]`},
		{"missing_type", `[{"Plan":{}}]`}, {"null_type", `[{"Plan":{"Node Type":null}}]`},
		{"empty_type", `[{"Plan":{"Node Type":""}}]`},
		{"null_cost", `[{"Plan":{"Node Type":"Seq Scan","Total Cost":null}}]`},
		{"string_cost", `[{"Plan":{"Node Type":"Seq Scan","Total Cost":"2.3"}}]`},
		{"boolean_cost", `[{"Plan":{"Node Type":"Seq Scan","Total Cost":true}}]`},
		{"negative_cost", `[{"Plan":{"Node Type":"Seq Scan","Total Cost":-1}}]`},
		{"overflow_cost", `[{"Plan":{"Node Type":"Seq Scan","Total Cost":1e400}}]`},
		{"null_rows", `[{"Plan":{"Node Type":"Seq Scan","Plan Rows":null}}]`},
		{"fractional_rows", `[{"Plan":{"Node Type":"Seq Scan","Plan Rows":1.5}}]`},
		{"negative_rows", `[{"Plan":{"Node Type":"Seq Scan","Plan Rows":-1}}]`},
		{"overflow_rows", `[{"Plan":{"Node Type":"Seq Scan","Plan Rows":9223372036854775808}}]`},
		{"negative_width", `[{"Plan":{"Node Type":"Seq Scan","Plan Width":-1}}]`},
		{"negative_oid", `[{"Plan":{"Node Type":"Seq Scan","Relation Oid":-1}}]`},
		{"null_oid", `[{"Plan":{"Node Type":"Seq Scan","Relation Oid":null}}]`},
		{"wrong_parallel_type", `[{"Plan":{"Node Type":"Seq Scan","Parallel Aware":1}}]`},
		{"wrong_sort_type", `[{"Plan":{"Node Type":"Sort","Sort Key":[1]}}]`},
		{"bad_child", `[{"Plan":{"Node Type":"Append","Plans":[{"Node Type":9}]}}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := Decode([]byte(tc.raw), "16.3")
			if err == nil || plan != nil {
				t.Fatalf("malformed native evidence accepted: plan=%+v error=%v", plan, err)
			}
			if !strings.Contains(err.Error(), "PostgreSQL") {
				t.Fatalf("missing decoder context: %v", err)
			}
		})
	}
}

func TestNativePlanPresenceAndCopy(t *testing.T) {
	for _, version := range []string{"16.3", "17.2"} {
		t.Run(version, func(t *testing.T) {
			raw := []byte(`[{"Plan":{"Node Type":"Result","Plan Rows":0,"Total Cost":0,"Plan Width":0,"Custom Evidence":{"value":2}}}]`)
			plan, err := Decode(raw, version)
			if err != nil {
				t.Fatal(err)
			}
			if plan.Version != version || plan.Root.PlanRows != 0 || plan.Root.TotalCost != 0 || !plan.Root.Known {
				t.Fatalf("zero native estimate changed: %+v", plan)
			}
			raw[0] = 'x'
			if !json.Valid(plan.RawJSON) || !json.Valid(plan.Root.NativeAttrs["Custom Evidence"]) {
				t.Fatal("native evidence aliases input bytes")
			}
			missing, err := Decode([]byte(`[{"Plan":{"Node Type":"Result"}}]`), version)
			if err != nil {
				t.Fatal(err)
			}
			if _, exists := missing.Root.NativeAttrs["Plan Rows"]; exists {
				t.Fatal("omitted estimate was fabricated")
			}
			if _, exists := plan.Root.NativeAttrs["Plan Rows"]; !exists {
				t.Fatal("explicit zero lost presence")
			}
		})
	}
}
