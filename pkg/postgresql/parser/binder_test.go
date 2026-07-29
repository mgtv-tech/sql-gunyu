package parser

import (
	"reflect"
	"testing"
)

func TestBinderCoversSchemasAliasesCTELateralCorrelationAndDMLSources(t *testing.T) {
	catalog := []RelationMetadata{
		{OID: 10, NamespaceOID: 2200, Schema: "public", Name: "accounts"},
		{OID: 11, NamespaceOID: 2200, Schema: "public", Name: "events"},
		{OID: 12, NamespaceOID: 16384, Schema: "audit", Name: "events"},
		{OID: 13, NamespaceOID: 2200, Schema: "public", Name: "staging"},
		{OID: 14, NamespaceOID: 2200, Schema: "public", Name: "stale"},
	}
	searchPath := []string{"audit", "public"}
	tests := []struct {
		name string
		sql  string
		want map[string]uint32
		cte  string
	}{
		{
			name: "explicit schema and alias",
			sql:  "SELECT a.id FROM public.accounts AS a",
			want: map[string]uint32{"a": 10},
		},
		{
			name: "search path",
			sql:  "SELECT e.id FROM events e",
			want: map[string]uint32{"e": 12},
		},
		{
			name: "cte",
			sql:  "WITH recent AS (SELECT id FROM public.events) SELECT id FROM recent",
			want: map[string]uint32{"events": 11},
			cte:  "recent",
		},
		{
			name: "lateral and correlated subquery",
			sql:  "SELECT a.id FROM public.accounts a CROSS JOIN LATERAL (SELECT e.id FROM public.events e WHERE e.account_id = a.id) x WHERE EXISTS (SELECT 1 FROM public.stale s WHERE s.id = a.id)",
			want: map[string]uint32{"a": 10, "e": 11, "s": 14},
		},
		{
			name: "update from",
			sql:  "UPDATE public.accounts a SET name = s.name FROM public.staging s WHERE a.id = s.id",
			want: map[string]uint32{"a": 10, "s": 13},
		},
		{
			name: "delete using",
			sql:  "DELETE FROM public.accounts a USING public.stale s WHERE a.id = s.id",
			want: map[string]uint32{"a": 10, "s": 14},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			statement, err := Parse(tt.sql)
			if err != nil {
				t.Fatal(err)
			}
			bound, err := Bind(statement, catalog, searchPath)
			if err != nil {
				t.Fatalf("Bind: %v", err)
			}
			got := make(map[string]uint32)
			foundCTE := false
			for _, binding := range bound.Relations {
				key := binding.Reference.Alias.Value
				if key == "" {
					key = binding.Reference.Name.Value
				}
				if binding.IsCTE {
					if key == tt.cte {
						foundCTE = true
					}
					continue
				}
				got[key] = binding.OID
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("bindings mismatch\nwant: %#v\ngot:  %#v", tt.want, got)
			}
			if tt.cte != "" && !foundCTE {
				t.Fatalf("CTE %q was not bound: %#v", tt.cte, bound.Relations)
			}
		})
	}
}

func TestBinderRejectsMissingAndAmbiguousRelations(t *testing.T) {
	statement, err := Parse("SELECT * FROM accounts")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Bind(statement, nil, []string{"public"}); err == nil {
		t.Fatal("missing relation was accepted")
	}
	ambiguous := []RelationMetadata{
		{OID: 1, NamespaceOID: 10, Schema: "public", Name: "accounts"},
		{OID: 2, NamespaceOID: 10, Schema: "public", Name: "accounts"},
	}
	if _, err := Bind(statement, ambiguous, []string{"public"}); err == nil {
		t.Fatal("ambiguous relation was accepted")
	}
}

func TestBinderRetainsAliasShadowingAndCorrelatedParentScope(t *testing.T) {
	statement, err := Parse(`
		SELECT outer_a.status
		FROM public.accounts outer_a
		WHERE outer_a.tenant_id = 42
		  AND EXISTS (
		    SELECT 1 FROM public.orders a
		    WHERE a.status = 'open'
		      AND a.account_id = outer_a.id
		  )`)
	if err != nil {
		t.Fatal(err)
	}
	catalog := []RelationMetadata{
		{OID: 10, NamespaceOID: 2200, Schema: "public", Name: "accounts"},
		{OID: 11, NamespaceOID: 2200, Schema: "public", Name: "orders"},
	}
	bound, err := Bind(statement, catalog, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	if len(statement.QueryBlocks) != 2 || statement.QueryBlocks[0].ID != 0 || statement.QueryBlocks[1].ParentID != 0 {
		t.Fatalf("query blocks=%#v", statement.QueryBlocks)
	}
	wantBindings := map[int]map[string]uint32{0: {"outer_a": 10}, 1: {"a": 11}}
	gotBindings := make(map[int]map[string]uint32)
	for _, binding := range bound.Relations {
		if gotBindings[binding.Reference.QueryBlockID] == nil {
			gotBindings[binding.Reference.QueryBlockID] = make(map[string]uint32)
		}
		gotBindings[binding.Reference.QueryBlockID][binding.Reference.Alias.Value] = binding.OID
	}
	if !reflect.DeepEqual(gotBindings, wantBindings) {
		t.Fatalf("bindings\nwant=%#v\ngot=%#v", wantBindings, gotBindings)
	}
	wantColumns := map[int]map[string]int{
		0: {"outer_a.status": 1, "outer_a.tenant_id": 1},
		1: {"a.status": 1, "a.account_id": 1, "outer_a.id": 1},
	}
	gotColumns := make(map[int]map[string]int)
	appendColumn := func(column ColumnReference) {
		if gotColumns[column.QueryBlockID] == nil {
			gotColumns[column.QueryBlockID] = make(map[string]int)
		}
		gotColumns[column.QueryBlockID][column.Relation.Value+"."+column.Column.Value]++
	}
	for _, column := range statement.ProjectionColumns {
		appendColumn(column)
	}
	for _, predicate := range statement.Predicates {
		appendColumn(predicate.Column)
		if predicate.ColumnComparison {
			appendColumn(predicate.RightColumn)
		}
	}
	if !reflect.DeepEqual(gotColumns, wantColumns) {
		t.Fatalf("column scopes\nwant=%#v\ngot=%#v", wantColumns, gotColumns)
	}
}
