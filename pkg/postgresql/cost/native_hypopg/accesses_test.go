package native_hypopg

import (
	"fmt"
	"slices"
	"testing"

	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
)

func TestNativeCandidateAccessEvidence(t *testing.T) {
	const virtual = "<9001>btree_items"
	const unsubmitted = "<9002>btree_items"
	plan, err := pgexplain.Decode([]byte(`[{"Plan":{"Node Type":"Append","Plans":[
		{"Node Type":"Index Scan","Schema":"public","Relation Name":"items","Alias":"direct","Index Name":"<9001>btree_items"},
		{"Node Type":"Bitmap Heap Scan","Schema":"public","Relation Name":"items","Alias":"bitmap","Plans":[
			{"Node Type":"BitmapAnd","Plans":[
				{"Node Type":"Bitmap Index Scan","Index Name":"<9001>btree_items"},
				{"Node Type":"Bitmap Index Scan","Index Name":"items_id_key"}
			]}
		]},
		{"Node Type":"Index Scan","Schema":"other","Relation Name":"items","Alias":"foreign","Index Name":"<9001>btree_items"},
		{"Node Type":"Index Scan","Schema":"public","Relation Name":"items","Alias":"unsubmitted","Index Name":"<9002>btree_items"},
		{"Node Type":"Bitmap Index Scan","Index Name":"<9001>btree_items"}
	]}}]`), "16.14")
	if err != nil {
		t.Fatal(err)
	}
	design := safeCandidate("idx_items_a", "a")
	created := map[string]pgoptimizer.IndexCandidate{virtual: design}
	accesses, indexes, suggestions := observeCandidateAccesses(plan.Root, created, nil)
	if !slices.Equal(indexes, []string{design.Design.Name}) || !slices.Equal(suggestions, []string{design.Suggestion.ID}) {
		t.Fatalf("adoption set = %v, %v", indexes, suggestions)
	}
	want := []struct{ path, label, schema, index, kind string }{
		{"0/0", "direct", "public", virtual, "HYPOTHETICAL"},
		{"0/1", "bitmap", "public", "", ""},
		{"0/1/0/0", "bitmap", "public", virtual, "HYPOTHETICAL"},
		{"0/1/0/1", "bitmap", "public", "items_id_key", "PHYSICAL"},
		{"0/2", "foreign", "other", virtual, "PHYSICAL"},
		{"0/3", "unsubmitted", "public", unsubmitted, "PHYSICAL"},
		{"0/4", "", "", virtual, "UNRESOLVED"},
	}
	if len(accesses) != len(want) {
		t.Fatalf("accesses=%v, want %d", accesses, len(want))
	}
	for i, expected := range want {
		record := accesses[i]
		access := record.Access
		if access.PlanPath != expected.path || access.RelationLabel != expected.label ||
			access.IndexUsed != expected.index || access.IndexKind != expected.kind ||
			(access.PhysicalRelation == nil) != (expected.schema == "") ||
			(access.PhysicalRelation != nil && (access.PhysicalRelation.Schema != expected.schema || access.PhysicalRelation.Relation != "items")) ||
			(record.SuggestionID == design.Suggestion.ID) != (expected.kind == "HYPOTHETICAL") {
			t.Fatalf("at %s got %+v, want %+v", expected.path, record, expected)
		}
	}
	colliding, indexes, suggestions := observeCandidateAccesses(plan.Root, created, map[string]bool{virtual: true})
	if len(indexes) != 0 || len(suggestions) != 0 || colliding[0].Access.IndexKind != "UNRESOLVED" || colliding[2].Access.IndexKind != "UNRESOLVED" {
		t.Fatalf("an indistinguishable physical name was attributed to a virtual design: %v %v %v", colliding, indexes, suggestions)
	}
}

func BenchmarkNativeCandidateAccessEvidence(b *testing.B) {
	index := "<9001>btree_items"
	created := map[string]pgoptimizer.IndexCandidate{index: safeCandidate("idx_items_a", "a")}
	for _, size := range []int{8, 64} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			root := &pgexplain.PlanNode{Path: "0", NodeType: "Append"}
			for i := 0; i < size; i++ {
				root.Children = append(root.Children, &pgexplain.PlanNode{
					Path: fmt.Sprintf("0/%d", i), NodeType: "Index Scan",
					Schema: "public", Relation: "items", Alias: fmt.Sprintf("i%d", i), IndexName: index,
				})
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				accesses, _, used := observeCandidateAccesses(root, created, nil)
				if len(accesses) != size || len(used) != 1 {
					b.Fatalf("invalid evidence: accesses=%d used=%d", len(accesses), len(used))
				}
			}
		})
	}
}
