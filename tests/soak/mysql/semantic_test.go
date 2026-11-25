//go:build soak

package main

import (
	"encoding/json"
	"testing"
)

func semanticFixture(id string, cost float64, target string) any {
	return map[string]any{"objects": []any{map[string]any{"id": id, "kind": "INDEX", "columns": []any{"city"}, "cost": cost, "target": target}}, "reference": id}
}
func encoded(v any) string { b, _ := json.Marshal(canonicalIDs(v)); return string(b) }
func TestCanonicalIDsPreserveSemanticChanges(t *testing.T) {
	a := encoded(semanticFixture("SUG012", 10, "users"))
	if a != encoded(semanticFixture("SUG9000", 10, "users")) {
		t.Fatal("invocation ID changed semantic digest")
	}
	if a == encoded(semanticFixture("SUG012", 11, "users")) {
		t.Fatal("cost change hidden")
	}
	if a == encoded(semanticFixture("SUG012", 10, "orders")) {
		t.Fatal("target change hidden")
	}
}
func TestCanonicalIDsPreserveReferenceChanges(t *testing.T) {
	a := map[string]any{"objects": []any{map[string]any{"id": "a", "name": "users"}, map[string]any{"id": "b", "name": "orders"}}, "target": "a"}
	before := encoded(a)
	a["target"] = "b"
	if before == encoded(a) {
		t.Fatal("reference change hidden")
	}
}

func TestCanonicalIDsRepeatedDefinitionsAreDeterministic(t *testing.T) {
	v := map[string]any{"first": map[string]any{"id": "shared", "name": "users"}, "second": map[string]any{"id": "shared", "name": "users", "detail": "catalog"}, "target": "shared"}
	want := encoded(v)
	for i := 0; i < 100; i++ {
		if encoded(v) != want {
			t.Fatal("duplicate object definitions changed canonical identity")
		}
	}
}
