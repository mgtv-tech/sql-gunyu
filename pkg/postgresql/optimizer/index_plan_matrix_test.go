package optimizer

import (
	"reflect"
	"sort"
	"strings"
	"testing"

	pgquery "github.com/pganalyze/pg_query_go/v6"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgparser "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestIndexRecommendationPlanMatrix(t *testing.T) {
	cases := []struct {
		id  string
		run func(*testing.T)
	}{
		{"PG-IDX-S1-01", func(t *testing.T) { assertMatrixSimpleShape(t, []string{"tenant_id"}, nil, nil) }},
		{"PG-IDX-S1-02", assertMatrixCandidateRepeatability},
		{"PG-IDX-S2-01", func(t *testing.T) { assertMatrixSimpleShape(t, nil, []string{"created_at"}, nil) }},
		{"PG-IDX-S3-01", func(t *testing.T) { assertMatrixSimpleShape(t, []string{"tenant_id"}, []string{"created_at"}, nil) }},
		{"PG-IDX-S3-02", assertMatrixStableNDVOrder},
		{"PG-IDX-S4-01", func(t *testing.T) { assertMatrixSimpleShape(t, []string{"tenant_id"}, nil, []string{"payload"}) }},
		{"PG-IDX-S4-02", assertMatrixNoKeyIncludeOverlap},
		{"PG-IDX-S5-01", func(t *testing.T) {
			assertMatrixOrder(t, []IndexColumn{{Name: "created_at", Direction: DirectionDesc, Nulls: NullsFirst}})
		}},
		{"PG-IDX-S5-02", func(t *testing.T) {
			assertMatrixOrder(t, []IndexColumn{{Name: "region_id", Direction: DirectionAsc, Nulls: NullsLast}, {Name: "created_at", Direction: DirectionDesc, Nulls: NullsFirst}})
		}},
		{"PG-IDX-S5-03", assertMatrixExpressionIsDiagnostic},
		{"PG-IDX-S6-01", func(t *testing.T) {
			assertMatrixOrder(t, []IndexColumn{{Name: "created_at", Direction: DirectionDesc, Nulls: NullsFirst}})
		}},
		{"PG-IDX-S6-02", assertMatrixOffsetClaimBoundary},
		{"PG-IDX-E1-01", func(t *testing.T) { assertMatrixExistingIndex(t, "exact", true) }},
		{"PG-IDX-E1-02", func(t *testing.T) { assertMatrixExistingIndex(t, "longer", true) }},
		{"PG-IDX-E1-03", func(t *testing.T) { assertMatrixExistingIndex(t, "shorter", false) }},
		{"PG-IDX-E1-04", func(t *testing.T) { assertMatrixExistingIndex(t, "wrong-order", false) }},
		{"PG-IDX-E1-05", func(t *testing.T) { assertMatrixExistingIndex(t, "wrong-ordering", false) }},
		{"PG-IDX-E1-06", func(t *testing.T) { assertMatrixExistingIndex(t, "invalid", false) }},
		{"PG-IDX-E1-07", func(t *testing.T) { assertMatrixExistingIndex(t, "partial", false) }},
		{"PG-IDX-E1-08", func(t *testing.T) { assertMatrixExistingIndex(t, "expression", false) }},
		{"PG-IDX-E1-09", func(t *testing.T) { assertMatrixExistingIndex(t, "non-btree", false) }},
		{"PG-IDX-E1-10", assertMatrixDuplicateInputsCollapse},
		{"PG-IDX-J1-01", func(t *testing.T) {
			assertMatrixSQLIdentity(t, "SELECT o.id FROM accounts a JOIN orders o ON o.account_id=a.id", map[uint32][]string{10: {"id"}, 11: {"account_id"}})
		}},
		{"PG-IDX-J1-02", func(t *testing.T) {
			assertMatrixSQLIdentity(t, "SELECT o.id FROM accounts a JOIN orders o ON o.account_id=a.id WHERE o.status='open'", map[uint32][]string{10: {"id"}, 11: {"account_id", "status"}})
		}},
		{"PG-IDX-J1-03", func(t *testing.T) {
			assertMatrixSQLIdentity(t, "SELECT a.id FROM accounts a JOIN orders o ON o.account_id=a.id JOIN events e ON e.account_id=a.id WHERE o.status='open' AND e.status='new'", map[uint32][]string{10: {"id"}, 11: {"account_id", "status"}, 12: {"account_id", "status"}})
		}},
		{"PG-IDX-J1-04", assertMatrixOuterJoinsRemainIndexOnly},
		{"PG-IDX-J1-05", func(t *testing.T) {
			assertMatrixSQLIdentity(t, "SELECT a.id FROM accounts a JOIN LATERAL (SELECT id FROM orders o WHERE o.account_id=a.id) o ON true", map[uint32][]string{10: {"id"}, 11: {"account_id"}})
		}},
		{"PG-IDX-Q1-01", func(t *testing.T) {
			assertMatrixSQLIdentity(t, "SELECT id FROM accounts WHERE id IN (SELECT account_id FROM orders WHERE status='open')", map[uint32][]string{10: {"id"}, 11: {"status"}})
		}},
		{"PG-IDX-Q2-01", func(t *testing.T) {
			assertMatrixSQLIdentity(t, "SELECT a.id FROM accounts a WHERE EXISTS (SELECT 1 FROM orders o WHERE o.account_id=a.id AND o.status='open')", map[uint32][]string{10: {"id"}, 11: {"account_id", "status"}})
		}},
		{"PG-IDX-Q3-01", assertMatrixNullableNotInHasNoRewrite},
		{"PG-IDX-C1-01", func(t *testing.T) {
			assertMatrixDeduplicatedSQL(t, "WITH selected AS (SELECT id FROM orders WHERE status='open') SELECT s1.id FROM selected s1 JOIN selected s2 ON s1.id=s2.id")
		}},
		{"PG-IDX-U1-01", func(t *testing.T) {
			assertMatrixDeduplicatedSQL(t, "SELECT id FROM orders WHERE status='open' UNION ALL SELECT id FROM orders WHERE status='closed'")
		}},
		{"PG-IDX-DIST-01", assertMatrixDistinctOnOrdering},
		{"PG-IDX-DML-01", assertMatrixDMLSourceOwnership},
		{"PG-IDX-DML-02", assertMatrixOnConflictRecognition},
		{"PG-IDX-DML-03", assertMatrixRowLockingNoRewrite},
		{"PG-IDX-P1-01", func(t *testing.T) { assertMatrixPartialDiagnostic(t, false) }},
		{"PG-IDX-P1-02", func(t *testing.T) { assertMatrixPartialDiagnostic(t, true) }},
		{"PG-IDX-X1-01", func(t *testing.T) { assertMatrixExpressionDiagnostic(t, false) }},
		{"PG-IDX-X1-02", func(t *testing.T) { assertMatrixExpressionDiagnostic(t, true) }},
		{"PG-IDX-A1-01", assertMatrixNonBTreeMethodsDegrade},
		{"PG-IDX-T1-01", assertMatrixUnsupportedTypeDegrades},
		{"PG-IDX-T1-02", assertMatrixExcessiveWidthDegrades},
		{"PG-IDX-PART-01", assertMatrixPartitionOwnership},
		{"PG-IDX-R1-01", assertMatrixRendererQuoting},
		{"PG-IDX-R1-02", assertMatrixIdentifierByteLimit},
		{"PG-IDX-R1-03", assertMatrixRendererRejectsUnknowns},
		{"PG-IDX-STABLE-01", assertMatrixMetadataOrderStable},
		{"PG-IDX-STABLE-02", assertMatrixCandidateRepeatability},
	}
	if len(cases) != 49 {
		t.Fatalf("index recommendation matrix has %d cases; want 49", len(cases))
	}
	seen := make(map[string]struct{}, len(cases))
	for _, test := range cases {
		if _, duplicate := seen[test.id]; duplicate {
			t.Fatalf("duplicate index matrix ID %q", test.id)
		}
		seen[test.id] = struct{}{}
		t.Run(test.id, test.run)
	}
}

func matrixInput() RecommendationInput {
	return RecommendationInput{Table: TableModel{Schema: "public", Name: "events", Columns: []ColumnModel{
		{Name: "tenant_id", Type: "int8", NDistinct: 1000}, {Name: "region_id", Type: "int8", NDistinct: 100},
		{Name: "status", Type: "text", NDistinct: 10}, {Name: "created_at", Type: "timestamptz", NDistinct: 100000},
		{Name: "id", Type: "int8", NDistinct: 1000000}, {Name: "payload", Type: "text", NDistinct: 50000},
	}}}
}

func oneSafeMatrixCandidate(t *testing.T, input RecommendationInput) IndexCandidate {
	t.Helper()
	got := GenerateIndexCandidates(input)
	if len(got) != 1 || !got[0].Safe || got[0].Suggestion == nil || got[0].Suggestion.Action == nil {
		t.Fatalf("expected one executable candidate: %#v", got)
	}
	if tree, err := pgquery.Parse(got[0].Suggestion.Action.SQL); err != nil || len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt().GetIndexStmt() == nil {
		t.Fatalf("candidate action is not one CREATE INDEX: tree=%#v error=%v", tree, err)
	}
	return got[0]
}

func assertMatrixSimpleShape(t *testing.T, equality, ranges, projection []string) {
	input := matrixInput()
	input.EqualityColumns, input.RangeColumns, input.ProjectionColumns = equality, ranges, projection
	candidate := oneSafeMatrixCandidate(t, input)
	want := append(append([]string(nil), equality...), ranges...)
	got := matrixKeyNames(candidate.Design.Keys)
	if !reflect.DeepEqual(got, want) || strings.Join(candidate.Design.Include, "\x00") != strings.Join(projection, "\x00") {
		t.Fatalf("keys=%v include=%v want keys=%v include=%v", got, candidate.Design.Include, want, projection)
	}
}

func assertMatrixCandidateRepeatability(t *testing.T) {
	// This input has no literal values. Repeating it proves deterministic
	// generation; SQL literal independence is covered by the parser/binder
	// pairs in TestStatementCandidateSQLLiteralAndPredicateOrderIndependence.
	input := matrixInput()
	input.EqualityColumns = []string{"status"}
	left := oneSafeMatrixCandidate(t, input)
	right := oneSafeMatrixCandidate(t, input)
	if !reflect.DeepEqual(left, right) {
		t.Fatalf("candidate generation is not repeatable: left=%#v right=%#v", left, right)
	}
}

func assertMatrixStableNDVOrder(t *testing.T) {
	input := matrixInput()
	input.EqualityColumns = []string{"status", "tenant_id", "region_id"}
	want := []string{"tenant_id", "region_id", "status"}
	if got := matrixKeyNames(oneSafeMatrixCandidate(t, input).Design.Keys); !reflect.DeepEqual(got, want) {
		t.Fatalf("NDV key order=%v want=%v", got, want)
	}
}

func assertMatrixNoKeyIncludeOverlap(t *testing.T) {
	input := matrixInput()
	input.EqualityColumns = []string{"tenant_id"}
	input.ProjectionColumns = []string{"tenant_id", "id", "id"}
	candidate := oneSafeMatrixCandidate(t, input)
	if !reflect.DeepEqual(candidate.Design.Include, []string{"id"}) {
		t.Fatalf("INCLUDE=%v", candidate.Design.Include)
	}
}

func assertMatrixOrder(t *testing.T, order []IndexColumn) {
	input := matrixInput()
	input.EqualityColumns = []string{"tenant_id"}
	input.OrderColumns = order
	candidate := oneSafeMatrixCandidate(t, input)
	want := append([]IndexColumn{{Name: "tenant_id", Direction: DirectionAsc, Nulls: NullsLast}}, order...)
	if !reflect.DeepEqual(candidate.Design.Keys, want) {
		t.Fatalf("ordered keys=%#v want=%#v", candidate.Design.Keys, want)
	}
}

func assertMatrixExpressionIsDiagnostic(t *testing.T) {
	assertMatrixExpressionDiagnostic(t, false)
}

func assertMatrixOffsetClaimBoundary(t *testing.T) {
	input := matrixInput()
	input.OrderColumns = []IndexColumn{{Name: "created_at"}, {Name: "id"}}
	candidate := oneSafeMatrixCandidate(t, input)
	if !reflect.DeepEqual(matrixKeyNames(candidate.Design.Keys), []string{"created_at", "id"}) || strings.Contains(strings.ToLower(candidate.Reason), "offset") {
		t.Fatalf("OFFSET design/claim boundary failed: %#v", candidate)
	}
}

func assertMatrixExistingIndex(t *testing.T, variant string, suppressed bool) {
	input := matrixInput()
	input.EqualityColumns, input.RangeColumns, input.ProjectionColumns = []string{"tenant_id"}, []string{"created_at"}, []string{"payload"}
	keys := []IndexColumn{{Name: "tenant_id", Direction: DirectionAsc, Nulls: NullsLast}, {Name: "created_at", Direction: DirectionAsc, Nulls: NullsLast}}
	index := IndexModel{AccessMethod: AccessMethodBTree, Valid: true, Keys: append([]IndexColumn(nil), keys...), Include: []string{"payload"}}
	switch variant {
	case "longer":
		index.Keys = append(index.Keys, IndexColumn{Name: "payload", Direction: DirectionAsc, Nulls: NullsLast})
		index.Include = nil
	case "shorter":
		index.Keys = index.Keys[:1]
	case "wrong-order":
		index.Keys[0], index.Keys[1] = index.Keys[1], index.Keys[0]
	case "wrong-ordering":
		index.Keys[1] = IndexColumn{Name: "created_at", Direction: DirectionDesc, Nulls: NullsFirst}
	case "invalid":
		index.Valid = false
	case "partial":
		index.Predicate = "tenant_id = 7"
	case "expression":
		index.Expression = "lower(payload)"
	case "non-btree":
		index.AccessMethod = AccessMethodGIN
	}
	input.Table.ExistingIndexes = []IndexModel{index}
	got := GenerateIndexCandidates(input)
	if (len(got) == 0) != suppressed {
		t.Fatalf("variant=%s candidate=%#v suppressed=%v", variant, got, suppressed)
	}
}

func assertMatrixDuplicateInputsCollapse(t *testing.T) {
	input := matrixInput()
	input.EqualityColumns = []string{"tenant_id", "tenant_id", "tenant_id"}
	input.ProjectionColumns = []string{"payload", "payload"}
	candidate := oneSafeMatrixCandidate(t, input)
	if len(candidate.Design.Keys) != 1 || len(candidate.Design.Include) != 1 {
		t.Fatalf("duplicate input leaked into candidate: %#v", candidate)
	}
}

func assertMatrixSQLIdentity(t *testing.T, sql string, want map[uint32][]string) {
	t.Helper()
	statement, err := pgparser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	catalog, relations := matrixSQLCatalog()
	bound, err := pgparser.Bind(statement, catalog, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	groups := GenerateStatementIndexCandidates(statement, bound, relations)
	got := make(map[uint32][]string)
	for _, group := range groups {
		if len(group.Candidates) != 1 || group.Relation == nil {
			t.Fatalf("candidate group=%#v", group)
		}
		got[group.Relation.OID] = matrixKeyNames(group.Candidates[0].Design.Keys)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("relation-owned keys=%v want=%v", got, want)
	}
}

func matrixSQLCatalog() ([]pgparser.RelationMetadata, []*pgdb.Relation) {
	catalog := []pgparser.RelationMetadata{
		{OID: 10, NamespaceOID: 2200, Schema: "public", Name: "accounts"},
		{OID: 11, NamespaceOID: 2200, Schema: "public", Name: "orders"},
		{OID: 12, NamespaceOID: 2200, Schema: "public", Name: "events"},
	}
	return catalog, []*pgdb.Relation{
		testRelation(10, "accounts", "id", "status", "tenant_id"),
		testRelation(11, "orders", "id", "account_id", "status", "nullable_account_id", "amount"),
		testRelation(12, "events", "id", "account_id", "status"),
	}
}

func assertMatrixOuterJoinsRemainIndexOnly(t *testing.T) {
	for _, join := range []string{"LEFT", "RIGHT", "FULL"} {
		statement, err := pgparser.Parse("SELECT a.id FROM accounts a " + join + " JOIN orders o ON o.account_id=a.id")
		if err != nil {
			t.Fatal(err)
		}
		catalog, relations := matrixSQLCatalog()
		bound, err := pgparser.Bind(statement, catalog, []string{"public"})
		if err != nil {
			t.Fatal(err)
		}
		assertMatrixOnlyIndexActions(t, GenerateStatementIndexCandidates(statement, bound, relations))
	}
}

func assertMatrixNullableNotInHasNoRewrite(t *testing.T) {
	statement, err := pgparser.Parse("SELECT id FROM accounts WHERE id NOT IN (SELECT nullable_account_id FROM orders)")
	if err != nil {
		t.Fatal(err)
	}
	catalog, relations := matrixSQLCatalog()
	bound, err := pgparser.Bind(statement, catalog, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	assertMatrixOnlyIndexActions(t, GenerateStatementIndexCandidates(statement, bound, relations))
}

func assertMatrixDeduplicatedSQL(t *testing.T, sql string) {
	statement, err := pgparser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	catalog, relations := matrixSQLCatalog()
	bound, err := pgparser.Bind(statement, catalog, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	groups := GenerateStatementIndexCandidates(statement, bound, relations)
	if len(groups) != 1 || groups[0].Relation.OID != 11 || len(groups[0].Candidates) != 1 {
		t.Fatalf("physical design was not deduplicated: %#v", groups)
	}
}

func assertMatrixDistinctOnOrdering(t *testing.T) {
	statement, err := pgparser.Parse("SELECT DISTINCT ON (account_id) account_id,id FROM orders ORDER BY account_id,created_at DESC,id DESC")
	if err != nil || !statement.HasFeature(pgparser.FeatureDistinctOn) {
		t.Fatalf("DISTINCT ON feature=%v error=%v", statement, err)
	}
	input := matrixInput()
	input.OrderColumns = []IndexColumn{{Name: "account_id"}, {Name: "created_at", Direction: DirectionDesc}, {Name: "id", Direction: DirectionDesc}}
	input.Table.Columns = append(input.Table.Columns, ColumnModel{Name: "account_id"})
	candidate := oneSafeMatrixCandidate(t, input)
	if !reflect.DeepEqual(matrixKeyNames(candidate.Design.Keys), []string{"account_id", "created_at", "id"}) {
		t.Fatalf("DISTINCT ON order=%#v", candidate.Design.Keys)
	}
}

func assertMatrixDMLSourceOwnership(t *testing.T) {
	for _, sql := range []string{
		"UPDATE accounts a SET status='x' FROM orders o WHERE o.account_id=a.id AND o.status='open'",
		"DELETE FROM accounts a USING orders o WHERE o.account_id=a.id AND o.status='open'",
	} {
		statement, err := pgparser.Parse(sql)
		if err != nil {
			t.Fatal(err)
		}
		catalog, relations := matrixSQLCatalog()
		bound, err := pgparser.Bind(statement, catalog, []string{"public"})
		if err != nil {
			t.Fatal(err)
		}
		assertMatrixOnlyIndexActions(t, GenerateStatementIndexCandidates(statement, bound, relations))
	}
}

func assertMatrixOnConflictRecognition(t *testing.T) {
	statement, err := pgparser.Parse("INSERT INTO accounts(id,status) VALUES (1,'x') ON CONFLICT (id) DO UPDATE SET status=EXCLUDED.status")
	if err != nil || !statement.HasFeature(pgparser.FeatureOnConflict) {
		t.Fatalf("ON CONFLICT feature=%#v error=%v", statement, err)
	}
}

func assertMatrixRowLockingNoRewrite(t *testing.T) {
	statement, err := pgparser.Parse("SELECT id FROM accounts WHERE tenant_id=42 FOR UPDATE")
	if err != nil || !statement.HasFeature(pgparser.FeatureRowLocking) {
		t.Fatalf("row-locking feature=%#v error=%v", statement, err)
	}
	catalog, relations := matrixSQLCatalog()
	bound, err := pgparser.Bind(statement, catalog, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	assertMatrixOnlyIndexActions(t, GenerateStatementIndexCandidates(statement, bound, relations))
}

func assertMatrixPartialDiagnostic(t *testing.T, proven bool) {
	input := matrixInput()
	input.EqualityColumns = []string{"tenant_id"}
	input.PartialPredicate, input.PredicateProvenStable = "tenant_id=42", proven
	assertMatrixUnsafeNoAction(t, GenerateIndexCandidates(input))
}

func assertMatrixExpressionDiagnostic(t *testing.T, immutable bool) {
	input := matrixInput()
	input.EqualityColumns = []string{"status"}
	input.Expression, input.ExpressionImmutable = "lower(status)", immutable
	assertMatrixUnsafeNoAction(t, GenerateIndexCandidates(input))
}

func assertMatrixNonBTreeMethodsDegrade(t *testing.T) {
	for _, method := range []AccessMethod{AccessMethodGIN, AccessMethodGiST, AccessMethodSPGiST, AccessMethodBRIN, AccessMethodHash} {
		input := matrixInput()
		input.EqualityColumns, input.PreferredAccessMethod = []string{"status"}, method
		assertMatrixUnsafeNoAction(t, GenerateIndexCandidates(input))
	}
}

func assertMatrixUnsupportedTypeDegrades(t *testing.T) {
	input := RecommendationInput{Table: TableModel{Schema: "public", Name: "documents", Columns: []ColumnModel{{Name: "document", Type: "json"}}}, EqualityColumns: []string{"document"}}
	assertMatrixUnsafeNoAction(t, GenerateIndexCandidates(input))
}

func assertMatrixExcessiveWidthDegrades(t *testing.T) {
	input := RecommendationInput{Table: TableModel{Schema: "public", Name: "documents", Columns: []ColumnModel{{Name: "payload", Type: "text", AverageWidth: 4096}}}, EqualityColumns: []string{"payload"}}
	assertMatrixUnsafeNoAction(t, GenerateIndexCandidates(input))
}

func assertMatrixPartitionOwnership(t *testing.T) {
	statement, err := pgparser.Parse("SELECT id FROM orders WHERE created_at >= DATE '2026-01-01'")
	if err != nil {
		t.Fatal(err)
	}
	catalog := []pgparser.RelationMetadata{{OID: 77, NamespaceOID: 2200, Schema: "public", Name: "orders"}}
	relation := testRelation(77, "orders", "id", "created_at")
	relation.Kind = "p"
	bound, err := pgparser.Bind(statement, catalog, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	groups := GenerateStatementIndexCandidates(statement, bound, []*pgdb.Relation{relation})
	if len(groups) != 1 || groups[0].Relation.OID != 77 || groups[0].Candidates[0].Design.Table != "orders" {
		t.Fatalf("partitioned relation ownership=%#v", groups)
	}
}

func assertMatrixRendererQuoting(t *testing.T) {
	design := CandidateDesign{Name: `idx_pg_odd"name`, Schema: "Mixed.Schema", Table: "Order", AccessMethod: AccessMethodBTree, Keys: []IndexColumn{{Name: `select"列`, Direction: DirectionDesc, Nulls: NullsFirst}}}
	ddl, err := RenderCreateIndex(design)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pgquery.Parse(ddl); err != nil || !strings.Contains(ddl, `"select""列"`) {
		t.Fatalf("quoted DDL=%q error=%v", ddl, err)
	}
}

func assertMatrixIdentifierByteLimit(t *testing.T) {
	// A legal 60-byte table name plus index prefix/key exercises shortening.
	input := RecommendationInput{Table: TableModel{Schema: "public", Name: strings.Repeat("订单", 10), Columns: []ColumnModel{{Name: "标识"}}}, EqualityColumns: []string{"标识"}}
	candidate := oneSafeMatrixCandidate(t, input)
	if len(candidate.Design.Name) > 63 {
		t.Fatalf("generated name is %d bytes: %q", len(candidate.Design.Name), candidate.Design.Name)
	}
}

func assertMatrixRendererRejectsUnknowns(t *testing.T) {
	for _, design := range []CandidateDesign{
		{Name: "idx_pg_x", Schema: "public", AccessMethod: AccessMethodBTree, Keys: []IndexColumn{{Name: "id"}}},
		{Name: "idx_pg_x", Schema: "public", Table: "events", AccessMethod: "unknown", Keys: []IndexColumn{{Name: "id"}}},
		{Name: "idx_pg_x", Schema: "public", Table: "events", AccessMethod: AccessMethodBTree, Keys: []IndexColumn{{Name: ""}}},
	} {
		if sql, err := RenderCreateIndex(design); err == nil || sql != "" {
			t.Fatalf("unknown design rendered: %#v SQL=%q error=%v", design, sql, err)
		}
	}
}

func assertMatrixMetadataOrderStable(t *testing.T) {
	input := matrixInput()
	input.EqualityColumns, input.RangeColumns, input.ProjectionColumns = []string{"tenant_id", "status"}, []string{"created_at"}, []string{"id", "payload"}
	left := GenerateIndexCandidates(input)
	rightInput := input
	rightInput.Table.Columns = reverseColumns(input.Table.Columns)
	rightInput.EqualityColumns = []string{"status", "tenant_id"}
	rightInput.ProjectionColumns = []string{"payload", "id"}
	right := GenerateIndexCandidates(rightInput)
	if len(left) != 1 || len(right) != 1 || !reflect.DeepEqual(left[0].Design.Keys, right[0].Design.Keys) {
		t.Fatalf("metadata order changed keys: left=%#v right=%#v", left, right)
	}
	leftInclude, rightInclude := append([]string(nil), left[0].Design.Include...), append([]string(nil), right[0].Design.Include...)
	sort.Strings(leftInclude)
	sort.Strings(rightInclude)
	if !reflect.DeepEqual(leftInclude, rightInclude) {
		t.Fatalf("metadata order changed INCLUDE set: left=%v right=%v", leftInclude, rightInclude)
	}
}

func assertMatrixUnsafeNoAction(t *testing.T, candidates []IndexCandidate) {
	t.Helper()
	if len(candidates) != 1 || candidates[0].Safe || candidates[0].Suggestion == nil || candidates[0].Suggestion.Action != nil || candidates[0].Diagnostic.Code != analysis.DiagnosticUnsafeRecommendation || candidates[0].Reason == "" {
		t.Fatalf("unsafe candidate contract=%#v", candidates)
	}
}

func assertMatrixOnlyIndexActions(t *testing.T, groups []RelationCandidates) {
	t.Helper()
	for _, group := range groups {
		for _, candidate := range group.Candidates {
			if candidate.Suggestion == nil || candidate.Suggestion.Type != analysis.SuggestionIndex {
				t.Fatalf("non-index rewrite emitted: %#v", candidate)
			}
			if candidate.Suggestion.Action != nil && !strings.HasPrefix(candidate.Suggestion.Action.SQL, "CREATE INDEX ") {
				t.Fatalf("semantic rewrite emitted: %#v", candidate.Suggestion.Action)
			}
		}
	}
}

func matrixKeyNames(keys []IndexColumn) []string {
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, key.Name)
	}
	return result
}
