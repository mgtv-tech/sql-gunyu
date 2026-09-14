package parser

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestNotInSubqueryOutputProvenance(t *testing.T) {
	sql := `SELECT a.id FROM public.accounts a WHERE (a.id, a.other_id) NOT IN
 (SELECT o."ID" AS ignored, o.other_id FROM archive.owners o WHERE o.other_id = a.other_id)
 AND a.id NOT IN (SELECT id FROM public.owners)`
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	var conditions []Condition
	for _, c := range statement.Conditions {
		if c.Kind == ConditionNotInSubquery {
			conditions = append(conditions, c)
		}
	}
	if len(conditions) != 2 {
		t.Fatalf("conditions=%#v", conditions)
	}
	first, ok := statement.NotInSubqueryOutputColumns(conditions[0])
	if !ok || len(first) != 2 {
		t.Fatalf("first=%#v proven=%v", first, ok)
	}
	if first[0].Column.Value != "ID" || !first[0].Column.Quoted || first[0].Relation.Value != "o" ||
		first[1].Column.Value != "other_id" || first[0].QueryBlockID == 0 || first[0].QueryBlockID != first[1].QueryBlockID ||
		sql[first[0].Location.StartOffset:first[0].Location.EndOffset] != `o."ID"` || first[0].Location.Line != 2 {
		t.Fatalf("output provenance=%#v", first)
	}
	block := statement.QueryBlocks[first[0].QueryBlockID]
	if block.Origin != QueryBlockSubLink || block.ParentID != conditions[0].QueryBlockID || conditions[0].Clause != "WHERE" {
		t.Fatalf("block=%#v condition=%#v", block, conditions[0])
	}
	second, ok := statement.NotInSubqueryOutputColumns(conditions[1])
	if !ok || len(second) != 1 || second[0].Column.Value != "id" || second[0].QueryBlockID == first[0].QueryBlockID {
		t.Fatalf("sibling output=%#v", second)
	}
	first[0].Column.Value = "mutated"
	again, _ := statement.NotInSubqueryOutputColumns(conditions[0])
	if again[0].Column.Value != "ID" {
		t.Fatal("output slice aliases parser evidence")
	}
	encoded, err := json.Marshal(statement)
	if err != nil {
		t.Fatal(err)
	}
	withoutEvidence := *statement
	withoutEvidence.notInOutputs = nil
	oldJSON, err := json.Marshal(&withoutEvidence)
	if err != nil || !reflect.DeepEqual(encoded, oldJSON) {
		t.Fatal("projection proof changed JSON contract")
	}
}

func TestNotInSubqueryOutputDeclinesIncompleteProof(t *testing.T) {
	for _, projection := range []string{
		`SELECT * FROM owners`, `SELECT o.* FROM owners o`, `SELECT id, NULL FROM owners`,
		`SELECT NULLIF(id, 1) FROM owners`, `SELECT id::integer FROM owners`,
		`SELECT id FROM owners UNION SELECT id FROM accounts`, `VALUES (1)`,
		`SELECT id FROM owners GROUP BY ROLLUP(id)`, `SELECT d.id FROM (SELECT id FROM owners) d`,
		`SELECT o.id FROM owners o(id)`, `SELECT x.id FROM (owners o JOIN accounts a ON o.id=a.id) AS x`,
	} {
		t.Run(projection, func(t *testing.T) {
			statement, err := Parse(`SELECT id FROM accounts WHERE id NOT IN (` + projection + `)`)
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, condition := range statement.Conditions {
				if condition.Kind != ConditionNotInSubquery {
					continue
				}
				count++
				if columns, ok := statement.NotInSubqueryOutputColumns(condition); ok || len(columns) != 0 {
					t.Fatalf("unsafe proof=%#v", columns)
				}
			}
			if count != 1 {
				t.Fatalf("NOT IN facts=%d", count)
			}
		})
	}
}

func TestNotInSubqueryNestedFactsDoNotBorrowOutput(t *testing.T) {
	statement, err := Parse(`SELECT a.id FROM accounts a WHERE a.id NOT IN (SELECT o.id FROM owners o WHERE o.id NOT IN (SELECT x.nullable_id FROM owners x))`)
	if err != nil {
		t.Fatal(err)
	}
	var outputs []string
	for _, condition := range statement.Conditions {
		if condition.Kind != ConditionNotInSubquery {
			continue
		}
		columns, ok := statement.NotInSubqueryOutputColumns(condition)
		if !ok || len(columns) != 1 {
			t.Fatalf("output=%#v", columns)
		}
		block := statement.QueryBlocks[columns[0].QueryBlockID]
		if block.ParentID != condition.QueryBlockID {
			t.Fatalf("crossed query block: %#v", block)
		}
		outputs = append(outputs, columns[0].Column.Value)
	}
	if !reflect.DeepEqual(outputs, []string{"id", "nullable_id"}) {
		t.Fatalf("outputs=%v", outputs)
	}
}

func BenchmarkParseNotInSubquery(b *testing.B) {
	for _, tc := range []struct{ name, sql string }{
		{"no subquery", `SELECT a.id FROM public.accounts a WHERE a.id=1`},
		{"scalar", `SELECT a.id FROM public.accounts a WHERE a.id NOT IN (SELECT o.id FROM public.owners o WHERE o.other_id=a.other_id)`},
		{"row", `SELECT a.id FROM public.accounts a WHERE (a.id,a.other_id) NOT IN (SELECT o.id,o.other_id FROM public.owners o)`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := Parse(tc.sql); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
