package parser

import (
	"fmt"
	"strings"
	"testing"
)

func BenchmarkResolveCTEReferences(b *testing.B) {
	var sql strings.Builder
	sql.WriteString("WITH q0 AS (SELECT 1 AS id)")
	for i := 1; i < 100; i++ {
		fmt.Fprintf(&sql, ", q%d AS (SELECT id FROM q%d)", i, i-1)
	}
	sql.WriteString(" SELECT id FROM q99")
	statement, err := Parse(sql.String())
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resolved := ResolveCTEReferences(statement)
		if len(resolved) != 100 {
			b.Fatalf("resolved references=%d", len(resolved))
		}
	}
}

func TestCTEReferenceDefinitionIdentityAndOrderFacts(t *testing.T) {
	statement, err := Parse(`WITH q AS (SELECT 1) SELECT * FROM (WITH q AS (SELECT * FROM q outer_ref) SELECT * FROM q inner_ref) nested`)
	if err != nil {
		t.Fatal(err)
	}
	for relationIndex, definitionIndex := range ResolveCTEReferences(statement) {
		if definitionIndex < 0 {
			t.Fatalf("CTE reference unresolved: %#v", statement.Relations[relationIndex])
		}
		definition := statement.CTEDefinitions[definitionIndex]
		alias := statement.Relations[relationIndex].Alias.Value
		if (alias == "outer_ref") != (definition.QueryBlockID == 0) {
			t.Fatalf("incorrect shadowed definition: alias=%s definition=%#v", alias, definition)
		}
	}
	ordered, err := Parse(`WITH RECURSIVE z AS (SELECT 1), a AS (SELECT * FROM z) SELECT * FROM a`)
	if err != nil {
		t.Fatal(err)
	}
	for _, definition := range ordered.CTEDefinitions {
		wantOrdinal := 0
		if definition.Name.Value == "a" {
			wantOrdinal = 1
		}
		if definition.WithOrdinal != wantOrdinal || !definition.WithRecursive {
			t.Fatalf("WITH ordering lost after name sorting: %#v", definition)
		}
	}
	original := ResolveCTEReferences(ordered)
	copied := *ordered
	copied.CTEDefinitions = append([]CTEDefinition(nil), ordered.CTEDefinitions...)
	copied.CTEDefinitions[0], copied.CTEDefinitions[1] = copied.CTEDefinitions[1], copied.CTEDefinitions[0]
	for relationIndex, definitionIndex := range ResolveCTEReferences(&copied) {
		if definitionIndex < 0 || original[relationIndex] < 0 || copied.CTEDefinitions[definitionIndex].DefinitionQueryBlockID != ordered.CTEDefinitions[original[relationIndex]].DefinitionQueryBlockID {
			t.Fatalf("classification depends on definition slice order")
		}
	}
}

func TestCTEReferenceClassificationDoesNotGuessWithoutScopeFacts(t *testing.T) {
	if got := ResolveCTEReferences(nil); got != nil {
		t.Fatalf("nil statement=%#v", got)
	}
	statement := &Statement{CTEs: []Identifier{{Value: "q"}}, Relations: []RelationRef{{Name: Identifier{Value: "q"}}}}
	if got := ResolveCTEReferences(statement); len(got) != 1 || got[0] != -1 {
		t.Fatalf("name-only CTE evidence classified as resolved: %#v", got)
	}
}

func TestCTEVisibilityUsesWithOrderAndLexicalScope(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		physical  map[string]bool
	}{
		{"later sibling is physical", `WITH earlier AS (SELECT * FROM q physical), q AS (SELECT 1) SELECT * FROM earlier consumer`, map[string]bool{"physical": true}},
		{"preceding sibling is CTE", `WITH q AS (SELECT 1), later AS (SELECT * FROM q inside) SELECT * FROM later consumer`, nil},
		{"recursive later sibling is CTE", `WITH RECURSIVE earlier AS (SELECT * FROM q inside), q AS (SELECT 1) SELECT * FROM earlier consumer`, nil},
		{"recursive self is CTE", `WITH RECURSIVE q(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM q self WHERE n<10) SELECT * FROM q consumer`, nil},
		{"ordinary self name is physical", `WITH q AS (SELECT * FROM q physical) SELECT * FROM q consumer`, map[string]bool{"physical": true}},
		{"nested scope does not escape", `SELECT * FROM q physical, (WITH q AS (SELECT 1) SELECT * FROM q inside) nested`, map[string]bool{"physical": true}},
		{"qualified name remains physical", `WITH q AS (SELECT 1) SELECT * FROM public.q physical, q consumer`, map[string]bool{"physical": true}},
		{"nested definition sees outer", `WITH q AS (SELECT 1) SELECT * FROM (WITH q AS (SELECT * FROM q outer_ref) SELECT * FROM q inner_ref) nested`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			bound, err := Bind(statement, []RelationMetadata{{OID: 10, Schema: "public", Name: "q"}}, []string{"public"})
			if err != nil {
				t.Fatal(err)
			}
			for _, binding := range bound.Relations {
				alias := binding.Reference.Alias.Value
				if alias == "" {
					t.Fatalf("test relation needs alias: %#v", binding)
				}
				if binding.IsCTE == tc.physical[alias] {
					t.Fatalf("incorrect CTE classification: %#v", binding)
				}
				if tc.physical[alias] && binding.OID != 10 {
					t.Fatalf("physical identity lost: %#v", binding)
				}
			}
		})
	}
}
