package parser

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestParseSupportedStatementSkeletons(t *testing.T) {
	tests := []struct {
		name         string
		sql          string
		kind         StatementKind
		features     []Feature
		relationName string
	}{
		{name: "select", sql: "SELECT id FROM accounts", kind: StatementSelect, relationName: "accounts"},
		{name: "cte", sql: "WITH recent AS (SELECT id FROM events) SELECT id FROM recent", kind: StatementSelect, features: []Feature{FeatureCTE, FeatureSubquery}, relationName: "events"},
		{name: "distinct on", sql: "SELECT DISTINCT ON (account_id) account_id, created_at FROM events ORDER BY account_id, created_at DESC", kind: StatementSelect, features: []Feature{FeatureDistinctOn}, relationName: "events"},
		{name: "lateral", sql: "SELECT a.id FROM accounts a CROSS JOIN LATERAL (SELECT 1) s", kind: StatementSelect, features: []Feature{FeatureLateral, FeatureSubquery}, relationName: "accounts"},
		{name: "set operation", sql: "SELECT id FROM active_accounts UNION SELECT id FROM archived_accounts", kind: StatementSelect, features: []Feature{FeatureSetOperation}, relationName: "active_accounts"},
		{name: "insert on conflict returning", sql: "INSERT INTO accounts(id) VALUES (1) ON CONFLICT (id) DO NOTHING RETURNING id", kind: StatementInsert, features: []Feature{FeatureOnConflict, FeatureReturning}, relationName: "accounts"},
		{name: "update from returning", sql: "UPDATE accounts a SET name = s.name FROM staging s WHERE a.id = s.id RETURNING a.id", kind: StatementUpdate, features: []Feature{FeatureUpdateFrom, FeatureReturning}, relationName: "accounts"},
		{name: "delete using returning", sql: "DELETE FROM accounts a USING stale s WHERE a.id = s.id RETURNING a.id", kind: StatementDelete, features: []Feature{FeatureDeleteUsing, FeatureReturning}, relationName: "accounts"},
		{name: "merge", sql: "MERGE INTO accounts a USING staging s ON a.id = s.id WHEN MATCHED THEN UPDATE SET name = s.name WHEN NOT MATCHED THEN INSERT (id, name) VALUES (s.id, s.name)", kind: StatementMerge, features: []Feature{FeatureMerge}, relationName: "accounts"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			statement, err := Parse(tt.sql)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if statement.Kind != tt.kind {
				t.Fatalf("kind=%s want %s", statement.Kind, tt.kind)
			}
			if statement.SQL != tt.sql || statement.Location.StartOffset != 0 || statement.Location.EndOffset != len(tt.sql) {
				t.Fatalf("statement source/location=%#v", statement)
			}
			for _, feature := range tt.features {
				if !statement.HasFeature(feature) {
					t.Errorf("missing feature %s in %#v", feature, statement.Features)
				}
			}
			if tt.relationName != "" && !hasRelation(statement.Relations, tt.relationName) {
				t.Errorf("relation %q missing from %#v", tt.relationName, statement.Relations)
			}
		})
	}
}

func TestParseRejectsMultipleStatementsParamRefAndUnsupportedRoot(t *testing.T) {
	tests := []struct {
		name       string
		sql        string
		assertType func(error) bool
	}{
		{
			name: "multiple statements",
			sql:  "SELECT 1; SELECT 2",
			assertType: func(err error) bool {
				var target *MultipleStatementsError
				return errors.As(err, &target) && target.Count == 2
			},
		},
		{
			name: "parameter reference",
			sql:  "SELECT * FROM accounts WHERE id = $1",
			assertType: func(err error) bool {
				var target *ParameterizedSQLError
				return errors.As(err, &target) && target.Location.StartOffset == 34
			},
		},
		{
			name: "unsupported root",
			sql:  "VACUUM accounts",
			assertType: func(err error) bool {
				var target *UnsupportedStatementError
				return errors.As(err, &target) && target.NodeType != ""
			},
		},
		{
			name: "ddl root",
			sql:  "CREATE TABLE audit_events(id bigint)",
			assertType: func(err error) bool {
				var target *UnsupportedStatementError
				return errors.As(err, &target) && target.NodeType != ""
			},
		},
		{
			name: "copy root",
			sql:  "COPY accounts TO STDOUT",
			assertType: func(err error) bool {
				var target *UnsupportedStatementError
				return errors.As(err, &target) && target.NodeType != ""
			},
		},
		{
			name: "procedural root",
			sql:  "DO $$ BEGIN NULL; END $$",
			assertType: func(err error) bool {
				var target *UnsupportedStatementError
				return errors.As(err, &target) && target.NodeType != ""
			},
		},
		{
			name: "listen root",
			sql:  "LISTEN audit_events",
			assertType: func(err error) bool {
				var target *UnsupportedStatementError
				return errors.As(err, &target) && target.NodeType != ""
			},
		},
		{
			name: "explain root",
			sql:  "EXPLAIN SELECT 1",
			assertType: func(err error) bool {
				var target *UnsupportedStatementError
				return errors.As(err, &target) && target.NodeType != ""
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			statement, err := Parse(tt.sql)
			if err == nil || statement != nil {
				t.Fatalf("Parse returned statement=%#v error=%v", statement, err)
			}
			if !tt.assertType(err) {
				t.Fatalf("unexpected error type/value: %T %v", err, err)
			}
		})
	}
}

func TestQuotedIdentifiersCaseFoldingAndByteOffsets(t *testing.T) {
	sql := `SELECT * FROM "Audit".events AS "EventLog"`
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	if len(statement.Relations) != 1 {
		t.Fatalf("relations=%#v", statement.Relations)
	}
	relation := statement.Relations[0]
	want := RelationRef{
		Schema:   Identifier{Value: "Audit", Original: `"Audit"`, Quoted: true},
		Name:     Identifier{Value: "events", Original: "events", Quoted: false},
		Alias:    Identifier{Value: "EventLog", Original: `"EventLog"`, Quoted: true},
		Location: Location{StartOffset: 14, EndOffset: 28, Line: 1, Column: 15},
	}
	if !reflect.DeepEqual(relation, want) {
		t.Fatalf("relation mismatch\nwant: %#v\ngot:  %#v", want, relation)
	}
	if len(statement.Projection) != 1 || statement.Projection[0].Kind != ExpressionStar {
		t.Fatalf("projection=%#v", statement.Projection)
	}
	if got := statement.Projection[0].Location; got.StartOffset != 7 || got.EndOffset != 8 || got.Line != 1 || got.Column != 8 {
		t.Fatalf("star location=%#v", got)
	}
}

func TestParseSyntaxErrorPreservesParserFailure(t *testing.T) {
	_, err := Parse("SELECT FROM")
	var parseErr *SyntaxError
	if !errors.As(err, &parseErr) {
		t.Fatalf("error=%T %v", err, err)
	}
	if parseErr.Cause == nil {
		t.Fatal("syntax error must preserve parser cause")
	}
}

func TestQueryBlockWalkAndNativeNodeInventoryAreStable(t *testing.T) {
	sql := `WITH recent AS (SELECT account_id FROM events WHERE kind = 'login')
SELECT a.id FROM accounts a
JOIN LATERAL (SELECT o.id FROM orders o WHERE o.account_id = a.id) latest ON true
WHERE EXISTS (SELECT 1 FROM recent r WHERE r.account_id = a.id)`
	want, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	if len(want.QueryBlocks) != 4 {
		t.Fatalf("query blocks=%#v want root plus CTE, LATERAL, and EXISTS blocks", want.QueryBlocks)
	}
	for _, block := range want.QueryBlocks[1:] {
		if block.ParentID != 0 {
			t.Fatalf("top-level nested query block has parent %d: %#v", block.ParentID, want.QueryBlocks)
		}
	}
	origins := map[QueryBlockOrigin]int{}
	for _, block := range want.QueryBlocks {
		origins[block.Origin]++
	}
	if origins[QueryBlockRoot] != 1 || origins[QueryBlockCTE] != 1 || origins[QueryBlockDerived] != 1 || origins[QueryBlockSubLink] != 1 {
		t.Fatalf("query-block origins=%#v blocks=%#v", origins, want.QueryBlocks)
	}
	for iteration := 0; iteration < 50; iteration++ {
		got, parseErr := Parse(sql)
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		if !reflect.DeepEqual(got.QueryBlocks, want.QueryBlocks) ||
			!reflect.DeepEqual(got.NativeNodeTypes, want.NativeNodeTypes) ||
			!reflect.DeepEqual(got.Relations, want.Relations) ||
			!reflect.DeepEqual(got.Predicates, want.Predicates) ||
			!reflect.DeepEqual(got.Conditions, want.Conditions) ||
			!reflect.DeepEqual(got.Projection, want.Projection) {
			t.Fatalf("iteration %d produced unstable parser output\nwant: %#v\ngot:  %#v", iteration, want, got)
		}
	}
}

func TestParseRetainsStaticRuleEvidence(t *testing.T) {
	tests := []struct {
		name   string
		sql    string
		assert func(*testing.T, *Statement)
	}{
		{
			name: "literal limit offset without order",
			sql:  "SELECT id FROM events LIMIT 10001 OFFSET 50001",
			assert: func(t *testing.T, statement *Statement) {
				t.Helper()
				if len(statement.Limits) != 1 {
					t.Fatalf("limits=%#v", statement.Limits)
				}
				limit := statement.Limits[0]
				if limit.QueryBlockID != 0 || limit.HasOrderBy || !limit.CountKnown || limit.Count != 10001 || !limit.OffsetKnown || limit.Offset != 50001 {
					t.Fatalf("limit=%#v", limit)
				}
			},
		},
		{
			name: "fetch with order",
			sql:  "SELECT id FROM events ORDER BY id FETCH FIRST 25 ROWS WITH TIES",
			assert: func(t *testing.T, statement *Statement) {
				t.Helper()
				if len(statement.Limits) != 1 || !statement.Limits[0].HasOrderBy || !statement.Limits[0].CountKnown || statement.Limits[0].Count != 25 {
					t.Fatalf("limits=%#v", statement.Limits)
				}
			},
		},
		{
			name: "limit all",
			sql:  "SELECT id FROM events LIMIT ALL",
			assert: func(t *testing.T, statement *Statement) {
				t.Helper()
				if len(statement.Limits) != 1 || !statement.Limits[0].All || statement.Limits[0].CountKnown {
					t.Fatalf("limits=%#v", statement.Limits)
				}
			},
		},
		{
			name: "row locking",
			sql:  "SELECT id FROM accounts FOR NO KEY UPDATE SKIP LOCKED",
			assert: func(t *testing.T, statement *Statement) {
				t.Helper()
				if len(statement.RowLocks) != 1 || statement.RowLocks[0].QueryBlockID != 0 || statement.RowLocks[0].Strength != "FOR NO KEY UPDATE" || statement.RowLocks[0].WaitPolicy != "SKIP LOCKED" {
					t.Fatalf("row locks=%#v", statement.RowLocks)
				}
			},
		},
		{
			name: "insert without target columns",
			sql:  "INSERT INTO events VALUES (1, 'login')",
			assert: func(t *testing.T, statement *Statement) {
				t.Helper()
				if statement.InsertColumnsSpecified || !statement.InsertSourcePresent {
					t.Fatalf("insert shape=%#v", statement)
				}
			},
		},
		{
			name: "insert default values",
			sql:  "INSERT INTO events DEFAULT VALUES",
			assert: func(t *testing.T, statement *Statement) {
				t.Helper()
				if statement.InsertColumnsSpecified || statement.InsertSourcePresent {
					t.Fatalf("insert shape=%#v", statement)
				}
			},
		},
		{
			name: "null comparison",
			sql:  "SELECT id FROM accounts WHERE deleted_at = NULL",
			assert: func(t *testing.T, statement *Statement) {
				t.Helper()
				if len(statement.Predicates) != 1 || !statement.Predicates[0].NullComparison || statement.Predicates[0].Operator != "=" {
					t.Fatalf("predicates=%#v", statement.Predicates)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			statement, err := Parse(tt.sql)
			if err != nil {
				t.Fatal(err)
			}
			tt.assert(t, statement)
		})
	}
}

func TestParseRetainsClauseScopedConditionEvidence(t *testing.T) {
	values := make([]string, 101)
	for i := range values {
		values[i] = "1"
	}
	sql := "SELECT 1 = 1, id FROM accounts a JOIN events e ON e.account_id = a.id AND e.kind LIKE '%login' " +
		"WHERE a.id IN (" + strings.Join(values, ",") + ") AND a.status = ' active' " +
		"AND a.owner_id IN (SELECT owner_id FROM owners) HAVING count(*) > 0"
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}

	counts := make(map[ConditionKind]int)
	for _, condition := range statement.Conditions {
		counts[condition.Kind]++
		switch condition.Kind {
		case ConditionINList:
			if condition.Clause != "WHERE" || condition.ValueCount != 101 || condition.Column.Column.Value != "id" {
				t.Fatalf("IN-list condition=%#v", condition)
			}
		case ConditionLikePattern:
			if condition.Clause != "JOIN_ON" || condition.Pattern != "%login" || condition.Column.Column.Value != "kind" {
				t.Fatalf("LIKE condition=%#v", condition)
			}
		case ConditionStringPadding:
			if condition.Clause != "WHERE" || condition.Pattern != " active" || condition.Column.Column.Value != "status" {
				t.Fatalf("padding condition=%#v", condition)
			}
		case ConditionSubqueryWithoutWhere:
			if condition.Clause != "WHERE" || condition.Column.Column.Value != "owner_id" {
				t.Fatalf("subquery condition=%#v", condition)
			}
		}
	}
	if counts[ConditionINList] != 1 || counts[ConditionLikePattern] != 1 || counts[ConditionStringPadding] != 1 || counts[ConditionSubqueryWithoutWhere] != 1 {
		t.Fatalf("conditions=%#v counts=%#v", statement.Conditions, counts)
	}
	if counts[ConditionConstantComparison] != 0 {
		t.Fatalf("SELECT-list expression leaked into predicate evidence: %#v", statement.Conditions)
	}
}

func TestParseRetainsSubqueryConditionSemantics(t *testing.T) {
	statement, err := Parse(`SELECT id FROM accounts
WHERE balance > (SELECT avg(balance) FROM accounts)
AND owner_id NOT IN (SELECT owner_id FROM suspended_owners)`)
	if err != nil {
		t.Fatal(err)
	}
	counts := make(map[ConditionKind]int)
	for _, condition := range statement.Conditions {
		counts[condition.Kind]++
	}
	if counts[ConditionScalarSubquery] != 1 || counts[ConditionNotInSubquery] != 1 || counts[ConditionSubqueryWithoutWhere] != 1 {
		t.Fatalf("conditions=%#v counts=%#v", statement.Conditions, counts)
	}
}

func TestParseRetainsInsertSetAndNotInEvidence(t *testing.T) {
	tests := []struct {
		name   string
		sql    string
		assert func(*testing.T, *Statement)
	}{
		{
			name: "insert rows and conflict update",
			sql:  "INSERT INTO accounts(id, status) VALUES (1, 'active'), (2) ON CONFLICT (id) DO UPDATE SET status = excluded.status",
			assert: func(t *testing.T, statement *Statement) {
				t.Helper()
				if statement.InsertTargetColumnCount != 2 || !reflect.DeepEqual(statement.InsertRowValueCounts, []int{2, 1}) || statement.OnConflictAction != OnConflictUpdate {
					t.Fatalf("insert evidence=%#v", statement)
				}
			},
		},
		{
			name: "set operations",
			sql:  "SELECT id FROM active UNION SELECT id FROM archived EXCEPT ALL SELECT id FROM blocked",
			assert: func(t *testing.T, statement *Statement) {
				t.Helper()
				if len(statement.SetOperations) != 2 {
					t.Fatalf("set operations=%#v", statement.SetOperations)
				}
				distinct, all := 0, 0
				for _, operation := range statement.SetOperations {
					if operation.Operation == "" {
						t.Fatalf("set operations=%#v", statement.SetOperations)
					}
					if operation.All {
						all++
					} else {
						distinct++
					}
				}
				if distinct != 1 || all != 1 {
					t.Fatalf("set operations=%#v", statement.SetOperations)
				}
			},
		},
		{
			name: "not in list null",
			sql:  "SELECT id FROM accounts WHERE id NOT IN (1, NULL)",
			assert: func(t *testing.T, statement *Statement) {
				t.Helper()
				for _, condition := range statement.Conditions {
					if condition.Kind == ConditionINList && condition.Negated && condition.ContainsNull {
						return
					}
				}
				t.Fatalf("conditions=%#v", statement.Conditions)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			statement, err := Parse(tt.sql)
			if err != nil {
				t.Fatal(err)
			}
			tt.assert(t, statement)
		})
	}
}

func TestParseRetainsPredicateExpressionAndCrossRelationOR(t *testing.T) {
	statement, err := Parse(`SELECT a.id FROM accounts a JOIN events e ON e.account_id = a.id
WHERE lower(a.email) = 'admin@example.com'
AND (a.status = 'active' OR e.kind = 'login')`)
	if err != nil {
		t.Fatal(err)
	}
	counts := make(map[ConditionKind]int)
	for _, condition := range statement.Conditions {
		counts[condition.Kind]++
		if condition.Kind == ConditionPredicateExpression && condition.Column.Column.Value != "email" {
			t.Fatalf("predicate expression=%#v", condition)
		}
		if condition.Kind == ConditionORDifferentRelations && !reflect.DeepEqual(condition.Relations, []string{"a", "e"}) {
			t.Fatalf("OR relations=%#v", condition)
		}
	}
	if counts[ConditionPredicateExpression] != 1 || counts[ConditionORDifferentRelations] != 1 {
		t.Fatalf("conditions=%#v counts=%#v", statement.Conditions, counts)
	}
}

func TestParseRetainsJoinAndOrderingAuditFacts(t *testing.T) {
	statement, err := Parse(`SELECT a.status, e.kind
FROM accounts a CROSS JOIN events e
JOIN logins l ON l.account_id = id
GROUP BY a.status, e.kind
ORDER BY 'fixed', a.status ASC, e.kind DESC`)
	if err != nil {
		t.Fatal(err)
	}
	if len(statement.JoinClauses) != 2 {
		t.Fatalf("join clauses=%#v", statement.JoinClauses)
	}
	var cross, unqualified bool
	for _, join := range statement.JoinClauses {
		cross = cross || join.Cross
		unqualified = unqualified || len(join.UnqualifiedColumns) == 1 && join.UnqualifiedColumns[0].Column.Value == "id"
	}
	if !cross || !unqualified {
		t.Fatalf("join facts=%#v", statement.JoinClauses)
	}
	if len(statement.OrderByTerms) != 3 || statement.OrderByTerms[0].Kind != ClauseTermConstant || statement.OrderByTerms[0].Positional || statement.OrderByTerms[1].Direction != "ASC" || statement.OrderByTerms[2].Direction != "DESC" {
		t.Fatalf("order terms=%#v", statement.OrderByTerms)
	}
	if len(statement.GroupByTerms) != 2 || statement.GroupByTerms[0].Column.Relation.Value != "a" || statement.GroupByTerms[1].Column.Relation.Value != "e" {
		t.Fatalf("group terms=%#v", statement.GroupByTerms)
	}
}

func TestParseRetainsDistinctInsertSelectAndSameColumnFacts(t *testing.T) {
	statement, err := Parse(`INSERT INTO archive_accounts(id)
SELECT DISTINCT ON (a.id) a.id
FROM accounts a
WHERE a.id = a.id
LIMIT 10`)
	if err != nil {
		t.Fatal(err)
	}
	if !statement.InsertSelectSource || len(statement.SelectClauses) != 1 || !statement.SelectClauses[0].DistinctOn || statement.SelectClauses[0].HasOrderBy {
		t.Fatalf("insert/select facts=%#v", statement)
	}
	var sameColumn bool
	for _, condition := range statement.Conditions {
		sameColumn = sameColumn || condition.Kind == ConditionSameColumnComparison && condition.Column.Column.Value == "id"
	}
	if !sameColumn {
		t.Fatalf("conditions=%#v", statement.Conditions)
	}
}

func TestParseRetainsGroupingAndOrderingTerms(t *testing.T) {
	statement, err := Parse(`SELECT tenant_id, lower(region), count(*)
FROM accounts
GROUP BY tenant_id, lower(region), 1
ORDER BY random(), tenant_id DESC, lower(region) ASC`)
	if err != nil {
		t.Fatal(err)
	}
	if len(statement.GroupByTerms) != 3 {
		t.Fatalf("group terms=%#v", statement.GroupByTerms)
	}
	if statement.GroupByTerms[0].Kind != ClauseTermColumn || statement.GroupByTerms[0].Column.Column.Value != "tenant_id" ||
		statement.GroupByTerms[1].Kind != ClauseTermFunction || statement.GroupByTerms[1].Function != "lower" ||
		statement.GroupByTerms[2].Kind != ClauseTermConstant {
		t.Fatalf("group terms=%#v", statement.GroupByTerms)
	}
	if len(statement.OrderByTerms) != 3 {
		t.Fatalf("order terms=%#v", statement.OrderByTerms)
	}
	if statement.OrderByTerms[0].Kind != ClauseTermFunction || statement.OrderByTerms[0].Function != "random" ||
		statement.OrderByTerms[1].Kind != ClauseTermColumn || statement.OrderByTerms[1].Direction != "DESC" ||
		statement.OrderByTerms[2].Kind != ClauseTermFunction || statement.OrderByTerms[2].Direction != "ASC" {
		t.Fatalf("order terms=%#v", statement.OrderByTerms)
	}
}

func hasRelation(relations []RelationRef, name string) bool {
	for _, relation := range relations {
		if relation.Name.Value == name {
			return true
		}
	}
	return false
}
