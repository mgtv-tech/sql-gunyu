package parser

import "testing"

func TestQueryJoinReviewExtractsScopedJoinEvidence(t *testing.T) {
	sql := `SELECT a.id
FROM accounts AS a
LEFT JOIN orders AS o ON o.account_id = a.id
WHERE o.state = 'open'
  AND EXISTS (
    SELECT 1 FROM child AS c LEFT JOIN note AS n ON n.child_id = c.id
    WHERE n.kind IS NOT NULL
  )`
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	var outer, nested *QueryJoinFact
	for i := range statement.QueryJoinFacts {
		fact := &statement.QueryJoinFacts[i]
		if fact.Kind != QueryJoinOuter {
			continue
		}
		if fact.QueryBlockID == 0 {
			outer = fact
		} else {
			nested = fact
		}
	}
	if outer == nil || nested == nil {
		t.Fatalf("outer facts=%+v", statement.QueryJoinFacts)
	}
	if outer.JoinType != "LEFT" || len(outer.NullableRelations) != 1 || outer.NullableRelations[0].Alias.Value != "o" || len(outer.NullRejecting) != 1 {
		t.Fatalf("outer=%+v", *outer)
	}
	if outer.NullRejecting[0].Column.Relation.Value != "o" || outer.NullRejecting[0].Column.Column.Value != "state" || outer.NullRejecting[0].Operator != "=" || outer.NullRejecting[0].Clause != "WHERE" {
		t.Fatalf("outer predicate=%+v", outer.NullRejecting)
	}
	if got := sql[outer.NullRejecting[0].Location.StartOffset:outer.NullRejecting[0].Location.EndOffset]; got != "o.state" {
		t.Fatalf("outer location=%q fact=%+v", got, outer.NullRejecting[0])
	}
	if nested.QueryBlockID == 0 || nested.JoinType != "LEFT" || nested.NullableRelations[0].Alias.Value != "n" || nested.NullRejecting[0].Operator != "IS NOT NULL" {
		t.Fatalf("nested=%+v", *nested)
	}
}

func TestQueryJoinReviewPreservesOuterJoinSidesAndBooleanBoundary(t *testing.T) {
	tests := []struct {
		name, sql, joinType, nullable, preserved string
		wantRejecting                            int
	}{
		{name: "left", sql: `SELECT l.id FROM l LEFT JOIN r ON r.id = l.id WHERE r.v > 0`, joinType: "LEFT", nullable: "r", preserved: "l", wantRejecting: 1},
		{name: "right", sql: `SELECT r.id FROM l RIGHT JOIN r ON r.id = l.id WHERE l.v IS NOT NULL`, joinType: "RIGHT", nullable: "l", preserved: "r", wantRejecting: 1},
		{name: "full", sql: `SELECT l.id FROM l FULL JOIN r ON r.id = l.id WHERE l.v = 1 AND r.v = 2`, joinType: "FULL", nullable: "l,r", wantRejecting: 2},
		{name: "is null accepts extension", sql: `SELECT l.id FROM l LEFT JOIN r ON r.id = l.id WHERE r.v IS NULL`, joinType: "LEFT", nullable: "r", preserved: "l"},
		{name: "unsupported first and", sql: `SELECT l.id FROM l LEFT JOIN r ON r.id = l.id WHERE l.id IS NULL AND r.v IS NOT NULL`, joinType: "LEFT", nullable: "r", preserved: "l", wantRejecting: 1},
		{name: "supported first and", sql: `SELECT l.id FROM l LEFT JOIN r ON r.id = l.id WHERE r.v IS NOT NULL AND l.id IS NULL`, joinType: "LEFT", nullable: "r", preserved: "l", wantRejecting: 1},
		{name: "expression first and", sql: `SELECT l.id FROM l LEFT JOIN r ON r.id = l.id WHERE coalesce(l.id, 0) = 0 AND r.v IS NOT NULL`, joinType: "LEFT", nullable: "r", preserved: "l", wantRejecting: 1},
		{name: "or accepts extension", sql: `SELECT l.id FROM l LEFT JOIN r ON r.id = l.id WHERE r.v = 1 OR l.v = 2`, joinType: "LEFT", nullable: "r", preserved: "l"},
		{name: "unqualified mixed or", sql: `SELECT l.id FROM l LEFT JOIN r ON r.id = l.id WHERE right_only > 0 OR left_only > 0`, joinType: "LEFT", nullable: "r", preserved: "l"},
		{name: "unqualified mixed or reversed", sql: `SELECT l.id FROM l LEFT JOIN r ON r.id = l.id WHERE left_only > 0 OR right_only > 0`, joinType: "LEFT", nullable: "r", preserved: "l"},
		{name: "or rejects on both branches", sql: `SELECT l.id FROM l LEFT JOIN r ON r.id = l.id WHERE r.v = 1 OR r.v = 2`, joinType: "LEFT", nullable: "r", preserved: "l", wantRejecting: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			statement, err := Parse(tt.sql)
			if err != nil {
				t.Fatal(err)
			}
			var fact *QueryJoinFact
			for i := range statement.QueryJoinFacts {
				if statement.QueryJoinFacts[i].Kind == QueryJoinOuter {
					fact = &statement.QueryJoinFacts[i]
					break
				}
			}
			if fact == nil || fact.JoinType != tt.joinType || joinRelationNames(fact.NullableRelations) != tt.nullable || joinRelationNames(fact.PreservedRelations) != tt.preserved || len(fact.NullRejecting) != tt.wantRejecting {
				t.Fatalf("fact=%+v", fact)
			}
		})
	}
}

func TestQueryJoinReviewNaturalUnusedLimitAndDistinctFacts(t *testing.T) {
	sql := `SELECT DISTINCT a.id, a.label
FROM accounts AS a NATURAL LEFT JOIN profiles AS p
ORDER BY a.label
LIMIT 20`
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[QueryJoinFactKind]int{}
	for _, fact := range statement.QueryJoinFacts {
		counts[fact.Kind]++
		switch fact.Kind {
		case QueryJoinNatural:
			if fact.JoinType != "LEFT" || len(fact.LeftRelations) != 1 || fact.LeftRelations[0].Alias.Value != "a" || len(fact.RightRelations) != 1 || fact.RightRelations[0].Alias.Value != "p" {
				t.Fatalf("natural=%+v", fact)
			}
		case QueryJoinUnusedOuter:
			if fact.Relation.Alias.Value != "p" || fact.RelationReferenced || fact.JoinType != "LEFT" {
				t.Fatalf("unused=%+v", fact)
			}
		case QueryJoinLimitOrder:
			if !fact.HasPagination || fact.ExpressionsComplete || len(fact.Columns) != 1 || fact.Columns[0].Relation.Value != "a" || fact.Columns[0].Column.Value != "label" {
				t.Fatalf("limit=%+v", fact)
			}
		case QueryJoinDistinct:
			if !fact.ExpressionsComplete || len(fact.Columns) != 2 || fact.Columns[0].Column.Value != "id" || fact.Columns[1].Column.Value != "label" {
				t.Fatalf("distinct=%+v", fact)
			}
		}
	}
	for _, kind := range []QueryJoinFactKind{QueryJoinNatural, QueryJoinUnusedOuter, QueryJoinLimitOrder, QueryJoinDistinct} {
		if counts[kind] != 1 {
			t.Fatalf("kind %s count=%d facts=%+v", kind, counts[kind], statement.QueryJoinFacts)
		}
	}
}

func TestQueryJoinReviewDoesNotTreatGlobalOrUnsupportedExpressionsAsProof(t *testing.T) {
	statement, err := Parse(`SELECT generate_series(1, 2), * FROM (SELECT DISTINCT id FROM items) AS s ORDER BY lower(id) LIMIT 10`)
	if err != nil {
		t.Fatal(err)
	}
	var rootLimit, nestedDistinct *QueryJoinFact
	for i := range statement.QueryJoinFacts {
		fact := &statement.QueryJoinFacts[i]
		if fact.Kind == QueryJoinLimitOrder && fact.QueryBlockID == 0 {
			rootLimit = fact
		}
		if fact.Kind == QueryJoinDistinct && fact.QueryBlockID != 0 {
			nestedDistinct = fact
		}
	}
	if rootLimit == nil || rootLimit.ExpressionsComplete || !rootLimit.HasPagination {
		t.Fatalf("root limit=%+v", rootLimit)
	}
	if nestedDistinct == nil || nestedDistinct.QueryBlockID == 0 || len(nestedDistinct.Columns) != 1 || nestedDistinct.Columns[0].Column.Value != "id" {
		t.Fatalf("nested distinct=%+v", nestedDistinct)
	}
}

func TestQueryJoinReviewMarksRelationColumnAliasesIncomplete(t *testing.T) {
	statement, err := Parse(`SELECT a.account_key FROM accounts AS a(account_key, tenant_key) NATURAL JOIN profiles AS p(profile_key, tenant_key) ORDER BY a.account_key LIMIT 10`)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, fact := range statement.QueryJoinFacts {
		if fact.Kind != QueryJoinNatural && fact.Kind != QueryJoinLimitOrder {
			continue
		}
		seen++
		if fact.RelationsComplete {
			t.Fatalf("column alias list treated as physical catalog names: %+v", fact)
		}
	}
	if seen != 2 {
		t.Fatalf("facts=%+v", statement.QueryJoinFacts)
	}
}

func joinRelationNames(relations []RelationRef) string {
	result := ""
	for _, relation := range relations {
		if result != "" {
			result += ","
		}
		name := relation.Alias.Value
		if name == "" {
			name = relation.Name.Value
		}
		result += name
	}
	return result
}
