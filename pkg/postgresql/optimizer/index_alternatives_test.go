package optimizer

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	pgparser "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestIndexAlternativesPreserveNarrowCoveringAndKeyOrder(t *testing.T) {
	input := RecommendationInput{
		Table: TableModel{Schema: "public", Name: "events", Columns: []ColumnModel{
			{Name: "tenant", Type: "int4", NDistinct: 100},
			{Name: "kind", Type: "int4", NDistinct: 10},
			{Name: "event_id", Type: "int8"},
			{Name: "payload", Type: "text", AverageWidth: 64},
		}},
		EqualityColumns:   []string{"kind", "tenant", "kind"},
		RangeColumns:      []string{"event_id"},
		OrderColumns:      []IndexColumn{{Name: "event_id", Direction: DirectionDesc, Nulls: NullsLast}},
		ProjectionColumns: []string{"event_id", "payload"},
	}
	got := generateIndexAlternatives(input)
	if len(got) != 3 {
		t.Fatalf("expected preferred, narrow and reordered designs, got %+v", got)
	}
	seenIDs, seenNames := map[string]bool{}, map[string]bool{}
	for i, want := range []struct {
		keys, include []string
	}{
		{[]string{"tenant", "kind", "event_id"}, []string{"payload"}},
		{[]string{"tenant", "kind", "event_id"}, nil},
		{[]string{"kind", "tenant", "event_id"}, []string{"payload"}},
	} {
		c := got[i]
		var columns []string
		for _, key := range c.Design.Keys {
			columns = append(columns, key.Name)
		}
		if !c.Safe || c.Suggestion.Action == nil || seenIDs[c.Suggestion.ID] || seenNames[c.Design.Name] ||
			!slices.Equal(columns, want.keys) || !slices.Equal(c.Design.Include, want.include) ||
			c.Design.Keys[2] != (IndexColumn{Name: "event_id", Direction: DirectionDesc, Nulls: NullsLast}) {
			t.Fatalf("candidate %d = %+v, want %+v", i, c, want)
		}
		seenIDs[c.Suggestion.ID], seenNames[c.Design.Name] = true, true
	}

	input.EqualityColumns = []string{"tenant", "kind"}
	slices.Reverse(input.Table.Columns)
	if reversed := generateIndexAlternatives(input); !reflect.DeepEqual(got, reversed) {
		t.Fatalf("predicate and catalog order changed candidate identities: %+v vs %+v", got, reversed)
	}
	input.Table.ExistingIndexes = []IndexModel{{Name: "existing_narrow", Valid: true, AccessMethod: AccessMethodBTree, Keys: got[1].Design.Keys}}
	if remaining := generateIndexAlternatives(input); len(remaining) != 2 ||
		remaining[0].Suggestion.ID != got[0].Suggestion.ID || remaining[1].Suggestion.ID != got[2].Suggestion.ID {
		t.Fatalf("existing narrow index did not independently suppress its duplicate: %+v", remaining)
	}
	input.Table.ExistingIndexes = nil
	input.OrderColumns = append([]IndexColumn{{Name: "tenant"}}, input.OrderColumns...)
	if ordered := generateIndexAlternatives(input); len(ordered) != 2 {
		t.Fatalf("alternative changed the explicit ORDER BY key: %+v", ordered)
	}
	input.ProjectionColumns = nil
	if narrow := generateIndexAlternatives(input); len(narrow) != 1 {
		t.Fatalf("generated duplicate narrow or reordered design without usable evidence: %+v", narrow)
	}
	input.ProjectionColumns = []string{"payload"}
	for i := range input.Table.Columns {
		if input.Table.Columns[i].Name == "payload" {
			input.Table.Columns[i].AverageWidth = maxDefaultIndexTupleWidth + 1
		}
	}
	safeFallback := generateIndexAlternatives(input)
	if len(safeFallback) != 2 || safeFallback[0].Safe || safeFallback[0].Suggestion.Action != nil ||
		!safeFallback[1].Safe || safeFallback[1].Suggestion.Action == nil || len(safeFallback[1].Design.Include) != 0 {
		t.Fatalf("wide INCLUDE bypassed safety or suppressed the usable narrow layout: %+v", safeFallback)
	}
}

func TestOccurrenceIndexAlternativesAndRangeOrder(t *testing.T) {
	tests := []struct {
		name, sql, permuted string
		want                []string
		sources             map[string][]string
	}{
		{
			name:     "left_join_multiple_ranges",
			sql:      `SELECT o.id FROM accounts a LEFT JOIN orders o ON o.account_id=a.id AND o.created_at > DATE '2021-01-01' AND o.amount BETWEEN 10 AND 50 WHERE a.id=1`,
			permuted: `SELECT o.id FROM accounts a LEFT JOIN orders o ON o.amount BETWEEN 5 AND 20 AND o.account_id=a.id AND o.created_at > DATE '2025-01-01' WHERE a.id=2`,
			want:     []string{"accounts:id|", "orders:account_id,amount,created_at|id", "orders:account_id,created_at,amount|", "orders:account_id,created_at,amount|id"},
		},
		{
			name:     "self_join_uses_independent_alias_shapes",
			sql:      `SELECT l.id,r.id FROM orders l JOIN orders r ON l.account_id=r.account_id WHERE l.tenant_id=1 AND r.amount>10`,
			permuted: `SELECT l.id,r.id FROM orders r JOIN orders l ON r.account_id=l.account_id WHERE r.amount>20 AND l.tenant_id=2`,
			want:     []string{"orders:account_id,amount|", "orders:account_id,amount|id", "orders:account_id,tenant_id|", "orders:account_id,tenant_id|id"},
		},
		{
			name:     "correlation_only_keys_inner_occurrence",
			sql:      `SELECT o.id,(SELECT max(i.amount) FROM orders i WHERE i.account_id=o.account_id AND i.created_at>DATE '2021-01-01' AND i.amount>10 AND o.status='active') FROM orders o WHERE o.tenant_id=1`,
			permuted: `SELECT o.id,(SELECT max(i.amount) FROM orders i WHERE i.amount>20 AND o.status='open' AND i.created_at>DATE '2023-01-01' AND o.account_id=i.account_id) FROM orders o WHERE o.tenant_id=2`,
			want:     []string{"orders:account_id,amount,created_at|", "orders:account_id,created_at,amount|", "orders:tenant_id|", "orders:tenant_id|id"},
			sources: map[string][]string{
				"orders:account_id,amount,created_at|": {"1:i"}, "orders:account_id,created_at,amount|": {"1:i"},
				"orders:tenant_id|": {"0:o"}, "orders:tenant_id|id": {"0:o"},
			},
		},
		{
			name:     "shadowed_alias_is_bound_by_block",
			sql:      `SELECT r.id,(SELECT max(r.amount) FROM orders r WHERE r.amount>10) FROM accounts r WHERE r.tenant_id=1`,
			permuted: `SELECT r.id,(SELECT max(r.amount) FROM orders r WHERE r.amount>20) FROM accounts r WHERE r.tenant_id=2`,
			want:     []string{"accounts:tenant_id|", "accounts:tenant_id|id", "orders:amount|"},
			sources:  map[string][]string{"accounts:tenant_id|": {"0:r"}, "accounts:tenant_id|id": {"0:r"}, "orders:amount|": {"1:r"}},
		},
		{
			name:     "same_design_deduplicated_after_occurrence_analysis",
			sql:      `SELECT l.id,r.id FROM orders l JOIN orders r ON l.account_id=r.account_id`,
			permuted: `SELECT l.id,r.id FROM orders r JOIN orders l ON l.account_id=r.account_id`,
			want:     []string{"orders:account_id|", "orders:account_id|id"},
			sources:  map[string][]string{"orders:account_id|": {"0:l", "0:r"}, "orders:account_id|id": {"0:l", "0:r"}},
		},
		{
			name:     "same_keys_different_include",
			sql:      `SELECT l.amount,r.id FROM orders l JOIN orders r ON l.account_id=r.account_id`,
			permuted: `SELECT l.amount,r.id FROM orders r JOIN orders l ON r.account_id=l.account_id`,
			want:     []string{"orders:account_id|", "orders:account_id|amount", "orders:account_id|id"},
			sources:  map[string][]string{"orders:account_id|": {"0:l", "0:r"}, "orders:account_id|amount": {"0:l"}, "orders:account_id|id": {"0:r"}},
		},
		{
			name:     "non_lookup_expressions_do_not_set_range_order",
			sql:      `SELECT o.id FROM orders o WHERE o.tenant_id=1 AND o.id>100 AND o.amount>o.account_id AND o.created_at NOT BETWEEN DATE '2021-01-01' AND DATE '2021-02-01'`,
			permuted: `SELECT o.id FROM orders o WHERE o.amount>o.account_id AND o.created_at NOT BETWEEN DATE '2020-01-01' AND DATE '2021-02-01' AND o.id>50 AND o.tenant_id=2`,
			want:     []string{"orders:tenant_id,id|"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			catalog, relations := diversityRecommendationCatalog()
			candidates := func(sql string) map[string]string {
				statement, err := pgparser.Parse(sql)
				if err != nil {
					t.Fatal(err)
				}
				bound, err := pgparser.Bind(statement, catalog, []string{"public"})
				if err != nil {
					t.Fatal(err)
				}
				got, ddlNames := map[string]string{}, map[string]bool{}
				for _, group := range GenerateStatementIndexAlternatives(statement, bound, relations) {
					for _, candidate := range group.Candidates {
						var keys []string
						for _, key := range candidate.Design.Keys {
							keys = append(keys, key.Name)
						}
						shape := group.Relation.Name + ":" + strings.Join(keys, ",") + "|" + strings.Join(candidate.Design.Include, ",")
						if !candidate.Safe || got[shape] != "" || ddlNames[candidate.Design.Name] {
							t.Fatalf("duplicate or unsafe design %+v", candidate)
						}
						if want, checked := tt.sources[shape]; checked {
							var got []string
							for _, ref := range candidate.SourceReferences() {
								got = append(got, strconv.Itoa(ref.QueryBlockID)+":"+ref.Alias.Value)
							}
							slices.Sort(got)
							if !slices.Equal(got, want) {
								t.Fatalf("%s source occurrences=%v, want %v", shape, got, want)
							}
						}
						got[shape] = candidate.Suggestion.ID + " " + candidate.Suggestion.Action.SQL
						ddlNames[candidate.Design.Name] = true
					}
				}
				var shapes []string
				for shape := range got {
					shapes = append(shapes, shape)
				}
				slices.Sort(shapes)
				if !slices.Equal(shapes, tt.want) {
					t.Fatalf("candidate shapes = %v, want %v", shapes, tt.want)
				}
				return got
			}
			if first, second := candidates(tt.sql), candidates(tt.permuted); !reflect.DeepEqual(first, second) {
				t.Fatalf("equivalent inputs changed designs: %v vs %v", first, second)
			}
		})
	}
}

func TestComplexQueryIndexAlternatives(t *testing.T) {
	for _, tc := range []struct {
		name          string
		queries       []string
		expected      []string
		mergedSources map[string]int
	}{
		{
			name: "inline_cte_references",
			queries: []string{
				`WITH c AS NOT MATERIALIZED (SELECT o.id,o.amount,o.tenant_id,o.account_id,o.status FROM orders o WHERE o.status='open')
				SELECT l.id FROM c l WHERE l.tenant_id=1 AND l.id>10 UNION ALL SELECT r.amount FROM c r WHERE r.account_id=2 AND r.amount>20`,
				`WITH c AS NOT MATERIALIZED (SELECT o.id,o.amount,o.tenant_id,o.account_id,o.status FROM orders o WHERE o.status='closed')
				SELECT r.amount FROM c r WHERE r.amount>30 AND r.account_id=3 UNION ALL SELECT l.id FROM c l WHERE l.id>40 AND l.tenant_id=4`,
			},
			expected: []string{"orders:account_id,status,amount|", "orders:status,account_id,amount|", "orders:status,tenant_id,id|", "orders:tenant_id,status,id|"},
		},
		{
			name:     "derived_passthrough",
			queries:  []string{`SELECT d.id FROM (SELECT o.id,o.tenant_id AS tenant FROM orders o WHERE o.amount>10) d WHERE d.tenant=2`},
			expected: []string{"orders:tenant_id,amount|", "orders:tenant_id,amount|id"},
		},
		{
			name: "cte_covering_columns_follow_each_consumer",
			queries: []string{`WITH c AS NOT MATERIALIZED (SELECT o.id,o.amount,o.account_id FROM orders o)
				SELECT l.id FROM c l WHERE l.account_id=1 UNION ALL SELECT r.amount FROM c r WHERE r.account_id=2`},
			expected:      []string{"orders:account_id|", "orders:account_id|amount", "orders:account_id|id"},
			mergedSources: map[string]int{"orders:account_id|": 2},
		},
		{
			name: "union_separates_keys_and_covering",
			queries: []string{
				`SELECT a.id FROM orders a WHERE a.tenant_id=1 AND a.status='open' UNION ALL SELECT b.amount FROM orders b WHERE b.account_id=7`,
				`SELECT b.amount FROM orders b WHERE b.account_id=9 UNION ALL SELECT a.id FROM orders a WHERE a.status='closed' AND a.tenant_id=2`,
			},
			expected: []string{"orders:account_id|", "orders:account_id|amount", "orders:status,tenant_id|id", "orders:tenant_id,status|", "orders:tenant_id,status|id"},
		},
		{
			name: "materialized_cte_keeps_only_local_evidence",
			queries: []string{
				`WITH c AS MATERIALIZED (SELECT o.id,o.tenant_id FROM orders o WHERE o.account_id=1) SELECT c.id FROM c WHERE c.tenant_id=2`,
				`WITH c AS (SELECT o.id,o.tenant_id FROM orders o WHERE o.account_id=1) SELECT l.id FROM c l WHERE l.tenant_id=2 UNION ALL SELECT r.id FROM c r WHERE r.tenant_id=3`,
			},
			expected: []string{"orders:account_id|", "orders:account_id|id,tenant_id"},
		},
		{
			name: "cannot_prove_outer_search_keys",
			queries: []string{
				`SELECT d.id FROM (SELECT o.id FROM orders o LIMIT 1) d WHERE d.id=1`,
				`SELECT d.id FROM (SELECT o.id FROM orders o GROUP BY o.id) d WHERE d.id=1`,
				`SELECT d.id FROM (SELECT o.id+1 AS id FROM orders o) d WHERE d.id=1`,
				`SELECT d.id FROM (SELECT o.id,o.id FROM orders o) d WHERE d.id=1`,
				`SELECT d.id FROM (SELECT o.id FROM orders o UNION ALL SELECT a.id FROM accounts a) d WHERE d.id=1`,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog, relations := diversityRecommendationCatalog()
			var first map[string]string
			for _, sql := range tc.queries {
				statement, err := pgparser.Parse(sql)
				if err != nil {
					t.Fatal(err)
				}
				bound, err := pgparser.Bind(statement, catalog, []string{"public"})
				if err != nil {
					t.Fatal(err)
				}
				got := map[string]string{}
				for _, group := range GenerateStatementIndexAlternatives(statement, bound, relations) {
					for _, candidate := range group.Candidates {
						shape := group.Relation.Name + ":" + strings.Join(matrixKeyNames(candidate.Design.Keys), ",") + "|" + strings.Join(candidate.Design.Include, ",")
						if !candidate.Safe || got[shape] != "" || len(candidate.SourceReferences()) != 1 {
							t.Fatalf("expected one physical source for %q: %+v", shape, candidate)
						}
						if want := max(1, tc.mergedSources[shape]); len(candidate.SourceOccurrences()) != want {
							t.Fatalf("%s has sources %+v, want %d", shape, candidate.SourceOccurrences(), want)
						}
						got[shape] = candidate.Suggestion.ID + " " + candidate.Suggestion.Action.SQL
					}
				}
				var shapes []string
				for shape := range got {
					shapes = append(shapes, shape)
				}
				slices.Sort(shapes)
				if !slices.Equal(shapes, tc.expected) {
					t.Fatalf("query %s\nshapes = %v, want %v", sql, shapes, tc.expected)
				}
				if first != nil && !reflect.DeepEqual(first, got) {
					t.Fatalf("equivalent occurrence evidence changed DDL or identity: %v vs %v", first, got)
				}
				first = got
			}
		})
	}
}

func BenchmarkComplexQueryIndexAlternatives(b *testing.B) {
	for _, count := range []int{8, 64} {
		b.Run(strconv.Itoa(count)+"_cte_consumers", func(b *testing.B) {
			branches := make([]string, count)
			for i := range branches {
				branches[i] = "SELECT c.id FROM c WHERE c.tenant_id=" + strconv.Itoa(i)
			}
			statement, err := pgparser.Parse("WITH c AS NOT MATERIALIZED (SELECT id,tenant_id FROM orders) " +
				strings.Join(branches, " UNION ALL "))
			if err != nil {
				b.Fatal(err)
			}
			catalog, relations := diversityRecommendationCatalog()
			bound, err := pgparser.Bind(statement, catalog, []string{"public"})
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				got := GenerateStatementIndexAlternatives(statement, bound, relations)
				if len(got) != 1 || len(got[0].Candidates) != 2 {
					b.Fatal("expected one narrow and one covering design across all consumers")
				}
			}
		})
	}
}
