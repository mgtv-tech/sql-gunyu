package parser

import (
	"slices"
	"strings"
	"testing"
)

func TestDirectColumnProvenance(t *testing.T) {
	cases := []struct {
		name, sql, relation, column, physical string
		safe                                  bool
	}{
		{"physical_alias", "SELECT u.id FROM users u", "u", "id", "u", true},
		{"simple_derived", "SELECT d.user_id FROM (SELECT u.id AS user_id FROM users u) d", "d", "user_id", "u", true},
		{"three_levels", "SELECT d.user_id FROM (SELECT x.user_id FROM (SELECT u.id AS user_id FROM users u) x) d", "d", "user_id", "u", true},
		{"cte", "WITH chosen AS (SELECT u.id AS user_id FROM users u) SELECT c.user_id FROM chosen c", "c", "user_id", "u", true},
		{"cte_chain", "WITH a AS (SELECT u.id FROM users u), b AS (SELECT a.id AS user_id FROM a) SELECT b.user_id FROM b", "b", "user_id", "u", true},
		{"derived_column_alias", "SELECT d.user_id FROM (SELECT u.id FROM users u) d(user_id)", "d", "user_id", "u", true},
		{"cte_column_alias", "WITH chosen(user_id) AS (SELECT u.id FROM users u) SELECT c.user_id FROM chosen c", "c", "user_id", "u", true},
		{"join_qualified_projection", "SELECT d.user_id FROM (SELECT u.id AS user_id FROM users u JOIN orders o ON o.user_id=u.id) d", "d", "user_id", "u", true},
		{"derived_wildcard", "SELECT d.id FROM (SELECT u.* FROM users u) d", "d", "id", "", false},
		{"expression", "SELECT d.id FROM (SELECT u.id+1 AS id FROM users u) d", "d", "id", "", false},
		{"cast", "SELECT d.id FROM (SELECT u.id::text AS id FROM users u) d", "d", "id", "", false},
		{"duplicate_output", "SELECT d.id FROM (SELECT u.id,u.id FROM users u) d", "d", "id", "", false},
		{"ambiguous_unqualified", "SELECT id FROM users u JOIN orders o ON o.user_id=u.id", "", "id", "", false},
		{"missing_qualifier", "SELECT absent.id FROM users u", "absent", "id", "", false},
		{"hidden_physical_name", "SELECT users.id FROM users u", "users", "id", "", false},
		{"limit_barrier", "SELECT d.id FROM (SELECT u.id FROM users u LIMIT 1) d", "d", "id", "", false},
		{"offset_barrier", "SELECT d.id FROM (SELECT u.id FROM users u OFFSET 1) d", "d", "id", "", false},
		{"distinct_barrier", "SELECT d.id FROM (SELECT DISTINCT u.id FROM users u) d", "d", "id", "", false},
		{"group_barrier", "SELECT d.id FROM (SELECT u.id FROM users u GROUP BY u.id) d", "d", "id", "", false},
		{"window_barrier", "SELECT d.id FROM (SELECT u.id,ROW_NUMBER() OVER () n FROM users u) d", "d", "id", "", false},
		{"outer_null_extension", "SELECT d.id FROM (SELECT o.id FROM users u LEFT JOIN orders o ON o.user_id=u.id) d", "d", "id", "", false},
		{"union_barrier", "SELECT d.id FROM (SELECT u.id FROM users u UNION ALL SELECT o.id FROM orders o) d", "d", "id", "", false},
		{"materialized_barrier", "WITH chosen AS MATERIALIZED (SELECT u.id FROM users u) SELECT c.id FROM chosen c", "c", "id", "", false},
		{"recursive_barrier", "WITH RECURSIVE chosen(id) AS (SELECT id FROM users UNION ALL SELECT c.id FROM chosen c) SELECT c.id FROM chosen c", "c", "id", "", false},
		{"renamed_physical_columns", "SELECT u.id FROM users u(id)", "u", "id", "", false},
		{"using_merged_column", "SELECT id FROM users u JOIN orders o USING (id)", "", "id", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			ref := ColumnReference{Relation: Identifier{Value: tc.relation}, Column: Identifier{Value: tc.column}, QueryBlockID: 0}
			got, ok := statement.DirectColumnProvenance(ref)
			if ok != tc.safe {
				t.Fatalf("proof=%v want=%v ref=%+v", ok, tc.safe, got)
			}
			if !ok {
				return
			}
			if got.Relation.Value != tc.physical || got.Column.Value != "id" {
				t.Fatalf("wrong physical source: %+v", got)
			}
			found := false
			for _, source := range statement.Relations {
				if source.Alias.Value == tc.physical && source.QueryBlockID == got.QueryBlockID && source.Name.Value == "users" {
					found = true
				}
			}
			if !found {
				t.Fatalf("source crossed block: %+v", got)
			}
		})
	}
}

func TestUsingComparisons(t *testing.T) {
	for _, tc := range []struct {
		sql   string
		count int
	}{
		{"SELECT * FROM users u JOIN orders o USING (id,tenant_id)", 2},
		{"SELECT * FROM users u LEFT JOIN orders o USING (id)", 0},
		{"SELECT * FROM users u NATURAL JOIN orders o", 0},
		{"SELECT * FROM users u JOIN orders o ON u.id=o.id", 0},
		{"SELECT * FROM (SELECT id FROM users) u JOIN orders o USING (id)", 1},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			statement, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			got := statement.DirectUsingComparisons()
			if len(got) != tc.count {
				t.Fatalf("comparisons=%+v want=%d", got, tc.count)
			}
			for _, predicate := range got {
				if !predicate.ColumnComparison || predicate.Kind != PredicateEquality || predicate.Operator != "=" || predicate.Column.Relation.Value != "u" || predicate.RightColumn.Relation.Value != "o" || predicate.Column.Column.Value != predicate.RightColumn.Column.Value {
					t.Fatalf("incomplete USING proof: %+v", predicate)
				}
			}
			if len(got) > 0 {
				got[0].Column.Column.Value = "mutated"
				if statement.DirectUsingComparisons()[0].Column.Column.Value == "mutated" {
					t.Fatal("provenance slice aliases caller")
				}
			}
		})
	}
}

func TestDirectColumnOriginRetainsNestedCTEReferences(t *testing.T) {
	const sql = `WITH base AS (SELECT p.id FROM items p),
		wrapped AS NOT MATERIALIZED (SELECT b.id FROM base b)
		SELECT (SELECT l.id),r.id FROM wrapped l JOIN wrapped r ON l.id=r.id`
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, projection := range statement.ProjectionColumns {
		alias := projection.Relation.Value
		if alias != "l" && alias != "r" {
			continue
		}
		seen = append(seen, alias)
		origin, ok := statement.DirectColumnOrigin(projection)
		if !ok || origin.Physical.Relation.Value != "p" ||
			origin.Correlated != (alias == "l") || len(origin.CTEPath) != 2 {
			t.Fatalf("unexpected origin for %s: %+v", alias, origin)
		}
		var aliases []string
		for _, ref := range origin.CTEPath {
			aliases = append(aliases, ref.Alias.Value)
			if ref.Location.StartOffset != strings.Index(sql, ref.Name.Value+" "+ref.Alias.Value) {
				t.Fatalf("CTE reference lost its source location: %+v", ref)
			}
		}
		if !slices.Equal(aliases, []string{"b", alias}) {
			t.Fatalf("got CTE path %v, want [b %s]", aliases, alias)
		}
	}
	slices.Sort(seen)
	if !slices.Equal(seen, []string{"l", "r"}) {
		t.Fatalf("expected projections for both CTE references, found %v", seen)
	}
}
