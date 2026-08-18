package parser

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sqlfacts "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/facts"
)

func TestExtractFactsSelectStarLimit(t *testing.T) {
	facts, err := ExtractFacts("SELECT * FROM users LIMIT 10;")
	if err != nil {
		t.Fatalf("ExtractFacts() error = %v", err)
	}

	if facts.Kind != sqlfacts.StmtSelect {
		t.Fatalf("unexpected statement kind: %q", facts.Kind)
	}
	if !hasTable(facts, "users", "") {
		t.Fatalf("expected users table, got %#v", facts.Tables)
	}
	if len(facts.SelectStars) != 1 {
		t.Fatalf("expected one SELECT * fact, got %#v", facts.SelectStars)
	}
	if facts.Limit == nil || !facts.Limit.HasLimit || facts.Limit.Limit != 10 {
		t.Fatalf("expected LIMIT 10, got %#v", facts.Limit)
	}
}

func TestExtractFactsSelectWhere(t *testing.T) {
	facts, err := ExtractFacts("SELECT id, name FROM users WHERE city = 'shanghai';")
	if err != nil {
		t.Fatalf("ExtractFacts() error = %v", err)
	}

	if !facts.HasWhere {
		t.Fatalf("expected WHERE fact")
	}
	if !hasColumn(facts.WhereCols, "", "city") {
		t.Fatalf("expected city WHERE column, got %#v", facts.WhereCols)
	}
	if len(facts.SelectStars) != 0 {
		t.Fatalf("did not expect SELECT * fact, got %#v", facts.SelectStars)
	}
}

func TestExtractFactsWhereAuditDetails(t *testing.T) {
	sql := "SELECT * FROM users u JOIN orders o ON u.id = o.user_id WHERE u.name ILIKE '%ann' OR o.status LIKE 'paid' OR lower(u.email) = 'a@example.com' OR u.deleted_at = NULL OR u.role NOT IN ('guest') OR u.age NOT BETWEEN 1 AND 10 OR u.id = '42';"
	facts, err := ExtractFacts(sql)
	if err != nil {
		t.Fatalf("ExtractFacts() error = %v", err)
	}

	if len(facts.LikePredicates) != 2 {
		t.Fatalf("expected two LIKE predicates, got %#v", facts.LikePredicates)
	}
	if !facts.LikePredicates[0].CaseInsensitive || !facts.LikePredicates[0].LeadingWildcard {
		t.Fatalf("expected leading-wildcard ILIKE fact, got %#v", facts.LikePredicates[0])
	}
	if facts.LikePredicates[1].HasWildcard {
		t.Fatalf("expected LIKE without wildcard fact, got %#v", facts.LikePredicates[1])
	}
	if len(facts.NullComparisons) != 1 || facts.NullComparisons[0].Column.Name != "deleted_at" {
		t.Fatalf("expected deleted_at NULL comparison, got %#v", facts.NullComparisons)
	}
	if len(facts.OrPredicates) == 0 {
		t.Fatalf("expected OR predicate facts")
	}
	if len(facts.ColumnOps) == 0 || facts.ColumnOps[0].Column.Name != "email" {
		t.Fatalf("expected lower(email) column operation, got %#v", facts.ColumnOps)
	}
	if len(facts.NegativePredicates) < 2 {
		t.Fatalf("expected NOT IN and NOT BETWEEN facts, got %#v", facts.NegativePredicates)
	}
	if !hasComparison(facts.Comparisons, "id", sqlfacts.ValueString) {
		t.Fatalf("expected id string comparison fact, got %#v", facts.Comparisons)
	}
}

func TestExtractFactsSQLStyleDetails(t *testing.T) {
	facts, err := ExtractFacts("SELECT public.trim(name) FROM users WHERE id IN (SELECT user_id FROM orders) AND status = ' active ' LIMIT 10 OFFSET 1;")
	if err != nil {
		t.Fatalf("ExtractFacts() error = %v", err)
	}

	if facts.Limit == nil || !facts.Limit.HasOffset || facts.Limit.Offset != 1 {
		t.Fatalf("expected OFFSET 1, got %#v", facts.Limit)
	}
	if len(facts.InPredicates) != 1 {
		t.Fatalf("expected one IN predicate, got %#v", facts.InPredicates)
	}
	in := facts.InPredicates[0]
	if !in.Subquery || in.SubqueryHasWhere || in.Column.Name != "id" {
		t.Fatalf("unexpected IN subquery fact: %#v", in)
	}
	if !hasFunction(facts.FunctionCalls, "public", "trim") {
		t.Fatalf("expected public.trim function call, got %#v", facts.FunctionCalls)
	}
	if !hasStringLiteral(facts.StringLiterals, " active ") {
		t.Fatalf("expected spaced string literal, got %#v", facts.StringLiterals)
	}
}

func TestExtractFactsInSubqueryWithWhere(t *testing.T) {
	facts, err := ExtractFacts("SELECT * FROM users WHERE id IN (SELECT user_id FROM orders WHERE status = 'paid');")
	if err != nil {
		t.Fatalf("ExtractFacts() error = %v", err)
	}

	if len(facts.InPredicates) != 1 || !facts.InPredicates[0].SubqueryHasWhere {
		t.Fatalf("expected IN subquery WHERE fact, got %#v", facts.InPredicates)
	}
}

func TestExtractFactsSubqueryDetails(t *testing.T) {
	sql := "SELECT (SELECT max(o.total) FROM orders o WHERE o.user_id = u.id) FROM users u WHERE u.id NOT IN (SELECT user_id FROM bans WHERE reason IS NOT NULL) AND EXISTS (SELECT 1 FROM logins l WHERE l.user_id = u.id);"
	facts, err := ExtractFacts(sql)
	if err != nil {
		t.Fatalf("ExtractFacts() error = %v", err)
	}

	if len(facts.Subqueries) != 3 {
		t.Fatalf("expected three subquery facts, got %#v", facts.Subqueries)
	}
	if !hasSubquery(facts.Subqueries, sqlfacts.SubqueryScalar, sqlfacts.SubqueryLocationSelect, false) {
		t.Fatalf("expected SELECT scalar subquery, got %#v", facts.Subqueries)
	}
	if !hasSubquery(facts.Subqueries, sqlfacts.SubqueryIn, sqlfacts.SubqueryLocationWhere, true) {
		t.Fatalf("expected negated WHERE IN subquery, got %#v", facts.Subqueries)
	}
	if !hasSubquery(facts.Subqueries, sqlfacts.SubqueryExists, sqlfacts.SubqueryLocationWhere, false) {
		t.Fatalf("expected WHERE EXISTS subquery, got %#v", facts.Subqueries)
	}
	var notIn sqlfacts.SubqueryFact
	for _, sub := range facts.Subqueries {
		if sub.Kind == sqlfacts.SubqueryIn && sub.Negated {
			notIn = sub
		}
	}
	if notIn.OutputColumn.Table != "bans" || notIn.OutputColumn.Name != "user_id" {
		t.Fatalf("expected NOT IN output column bans.user_id, got %#v", notIn.OutputColumn)
	}
}

func TestExtractFactsJoinColumns(t *testing.T) {
	facts, err := ExtractFacts("SELECT u.id, o.id FROM users u JOIN orders o ON u.id = o.user_id;")
	if err != nil {
		t.Fatalf("ExtractFacts() error = %v", err)
	}

	if !hasTable(facts, "users", "u") || !hasTable(facts, "orders", "o") {
		t.Fatalf("expected users/orders aliases, got %#v", facts.Tables)
	}
	if len(facts.Joins) != 1 {
		t.Fatalf("expected one join fact, got %#v", facts.Joins)
	}
	join := facts.Joins[0]
	if join.LeftTable != "u" || join.RightTable != "o" || !join.HasOn {
		t.Fatalf("unexpected join endpoints: %#v", join)
	}
	if len(join.Columns) != 1 {
		t.Fatalf("expected one join column pair, got %#v", join.Columns)
	}
	if join.Columns[0].Left.Table != "u" || join.Columns[0].Left.Name != "id" {
		t.Fatalf("unexpected left join column: %#v", join.Columns[0].Left)
	}
	if join.Columns[0].Right.Table != "o" || join.Columns[0].Right.Name != "user_id" {
		t.Fatalf("unexpected right join column: %#v", join.Columns[0].Right)
	}
}

func TestExtractFactsJoinStaticDetails(t *testing.T) {
	facts, err := ExtractFacts("SELECT id, lower(o.status) FROM users u JOIN orders o ON lower(u.email) = o.email WHERE status = 'paid';")
	if err != nil {
		t.Fatalf("ExtractFacts() error = %v", err)
	}

	if !hasColumn(facts.SelectCols, "", "id") || !hasColumn(facts.SelectCols, "o", "status") {
		t.Fatalf("expected SELECT column facts, got %#v", facts.SelectCols)
	}
	if !hasColumn(facts.WhereCols, "", "status") {
		t.Fatalf("expected unqualified WHERE status, got %#v", facts.WhereCols)
	}
	if len(facts.Joins) != 1 || !facts.Joins[0].HasOnOpCol {
		t.Fatalf("expected JOIN ON column operation fact, got %#v", facts.Joins)
	}
}

func TestExtractFactsUpdateDeleteWithoutWhere(t *testing.T) {
	updateFacts, err := ExtractFacts("UPDATE users SET status = 'inactive';")
	if err != nil {
		t.Fatalf("ExtractFacts(update) error = %v", err)
	}
	if updateFacts.Kind != sqlfacts.StmtUpdate || updateFacts.HasWhere {
		t.Fatalf("unexpected update facts: %#v", updateFacts)
	}
	if len(updateFacts.Mutations) != 1 || !hasColumn(updateFacts.Mutations[0].Columns, "users", "status") {
		t.Fatalf("expected update mutation status column, got %#v", updateFacts.Mutations)
	}

	deleteFacts, err := ExtractFacts("DELETE FROM logs;")
	if err != nil {
		t.Fatalf("ExtractFacts(delete) error = %v", err)
	}
	if deleteFacts.Kind != sqlfacts.StmtDelete || deleteFacts.HasWhere {
		t.Fatalf("unexpected delete facts: %#v", deleteFacts)
	}
}

func TestExtractFactsInsertColumnsAndLockingClause(t *testing.T) {
	insertFacts, err := ExtractFacts("INSERT INTO users (id, name) VALUES (1, 'alice');")
	if err != nil {
		t.Fatalf("ExtractFacts(insert) error = %v", err)
	}
	if insertFacts.Kind != sqlfacts.StmtInsert || insertFacts.Insert == nil || !insertFacts.Insert.HasTargetColumns {
		t.Fatalf("expected insert target columns, got %#v", insertFacts)
	}
	if !hasColumn(insertFacts.Insert.TargetColumns, "users", "id") || !hasColumn(insertFacts.Insert.TargetColumns, "users", "name") {
		t.Fatalf("expected id/name target columns, got %#v", insertFacts.Insert.TargetColumns)
	}
	if len(insertFacts.Mutations) != 1 || insertFacts.Mutations[0].Kind != sqlfacts.MutationInsert {
		t.Fatalf("expected insert mutation, got %#v", insertFacts.Mutations)
	}

	noColumnFacts, err := ExtractFacts("INSERT INTO users VALUES (1, 'alice');")
	if err != nil {
		t.Fatalf("ExtractFacts(insert without columns) error = %v", err)
	}
	if noColumnFacts.Insert == nil || noColumnFacts.Insert.HasTargetColumns || noColumnFacts.Insert.DefaultValues {
		t.Fatalf("expected insert without target columns, got %#v", noColumnFacts.Insert)
	}
	if len(noColumnFacts.Mutations) != 1 || !noColumnFacts.Mutations[0].ImplicitAllColumns {
		t.Fatalf("expected implicit-all insert mutation, got %#v", noColumnFacts.Mutations)
	}

	lockFacts, err := ExtractFacts("SELECT * FROM users FOR NO KEY UPDATE;")
	if err != nil {
		t.Fatalf("ExtractFacts(lock) error = %v", err)
	}
	if len(lockFacts.Locks) != 1 || lockFacts.Locks[0].Strength != sqlfacts.LockForNoKeyUpdate {
		t.Fatalf("expected FOR NO KEY UPDATE lock fact, got %#v", lockFacts.Locks)
	}
}

func TestExtractFactsCTE(t *testing.T) {
	facts, err := ExtractFacts("WITH recent AS MATERIALIZED (SELECT * FROM orders LIMIT 100) SELECT * FROM recent;")
	if err != nil {
		t.Fatalf("ExtractFacts() error = %v", err)
	}

	if len(facts.CTEs) != 1 || facts.CTEs[0].Name != "recent" {
		t.Fatalf("expected recent CTE, got %#v", facts.CTEs)
	}
	if !facts.CTEs[0].Materialized || facts.CTEs[0].ReferenceCount != 1 || !facts.CTEs[0].HasLimit {
		t.Fatalf("expected materialized single-use limited CTE, got %#v", facts.CTEs[0])
	}
	if !hasTable(facts, "orders", "") || !hasTable(facts, "recent", "") {
		t.Fatalf("expected orders and recent table facts, got %#v", facts.Tables)
	}
	if len(facts.SelectStars) != 2 {
		t.Fatalf("expected inner and outer SELECT * facts, got %#v", facts.SelectStars)
	}
}

func TestExtractFactsRecursiveCTETerminator(t *testing.T) {
	facts, err := ExtractFacts("WITH RECURSIVE nums(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM nums WHERE n < 10) SELECT * FROM nums;")
	if err != nil {
		t.Fatalf("ExtractFacts() error = %v", err)
	}

	if len(facts.CTEs) != 1 || !facts.CTEs[0].Recursive {
		t.Fatalf("expected recursive CTE, got %#v", facts.CTEs)
	}
	if !facts.CTEs[0].HasRecursiveTerminator {
		t.Fatalf("expected recursive terminator, got %#v", facts.CTEs[0])
	}
	if facts.CTEs[0].ReferenceCount != 1 {
		t.Fatalf("expected one top-level CTE reference, got %#v", facts.CTEs[0])
	}
}

func TestExtractFactsGroupByOrderByItems(t *testing.T) {
	facts, err := ExtractFacts("SELECT u.city, o.status, count(*) FROM users u JOIN orders o ON u.id = o.user_id GROUP BY u.city, lower(o.status), 1 ORDER BY lower(u.city), 'x', 2;")
	if err != nil {
		t.Fatalf("ExtractFacts() error = %v", err)
	}

	if len(facts.GroupByItems) != 3 {
		t.Fatalf("expected three GROUP BY items, got %#v", facts.GroupByItems)
	}
	if facts.GroupByItems[0].Kind != sqlfacts.ExprColumn || facts.GroupByItems[0].Column.Table != "u" || facts.GroupByItems[0].Column.Name != "city" {
		t.Fatalf("unexpected GROUP BY column item: %#v", facts.GroupByItems[0])
	}
	if facts.GroupByItems[1].Kind != sqlfacts.ExprFunction || len(facts.GroupByItems[1].Tables) != 1 || facts.GroupByItems[1].Tables[0] != "o" {
		t.Fatalf("unexpected GROUP BY function item: %#v", facts.GroupByItems[1])
	}
	if facts.GroupByItems[2].Kind != sqlfacts.ExprOrdinal || facts.GroupByItems[2].Ordinal != 1 {
		t.Fatalf("unexpected GROUP BY ordinal item: %#v", facts.GroupByItems[2])
	}
	if len(facts.OrderByItems) != 3 {
		t.Fatalf("expected three ORDER BY items, got %#v", facts.OrderByItems)
	}
	if facts.OrderByItems[0].Kind != sqlfacts.ExprFunction {
		t.Fatalf("expected ORDER BY function item, got %#v", facts.OrderByItems[0])
	}
	if facts.OrderByItems[1].Kind != sqlfacts.ExprConstant {
		t.Fatalf("expected ORDER BY constant item, got %#v", facts.OrderByItems[1])
	}
	if facts.OrderByItems[2].Kind != sqlfacts.ExprOrdinal || facts.OrderByItems[2].Ordinal != 2 {
		t.Fatalf("expected ORDER BY ordinal item, got %#v", facts.OrderByItems[2])
	}
}

func TestParseOneStmtRejectsMultipleStatements(t *testing.T) {
	if _, err := ParseOneStmt("SELECT 1; SELECT 2;"); err == nil {
		t.Fatalf("expected multiple statement error")
	}
}

func TestParserPackageDoesNotImportMySQLParser(t *testing.T) {
	disallowed := []string{
		"git.imgo.tv/ft/sql-gunyu/pkg/mysql",
		"github.com/pingcap/tidb",
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") {
			continue
		}

		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s imports: %v", name, err)
		}
		for _, imp := range file.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			for _, prefix := range disallowed {
				if strings.HasPrefix(path, prefix) {
					t.Fatalf("postgres parser must not import %q in %s", path, name)
				}
			}
		}
	}
}

func hasTable(facts *sqlfacts.StatementFacts, name, alias string) bool {
	for _, table := range facts.Tables {
		if table.Name == name && table.Alias == alias {
			return true
		}
	}
	return false
}

func hasColumn(cols []sqlfacts.ColumnRef, table, name string) bool {
	for _, col := range cols {
		if col.Table == table && col.Name == name {
			return true
		}
	}
	return false
}

func hasFunction(calls []sqlfacts.FunctionCallFact, schema, name string) bool {
	for _, call := range calls {
		if call.Schema == schema && call.Name == name {
			return true
		}
	}
	return false
}

func hasStringLiteral(literals []sqlfacts.StringLiteralFact, value string) bool {
	for _, literal := range literals {
		if literal.Value == value {
			return true
		}
	}
	return false
}

func hasSubquery(subqueries []sqlfacts.SubqueryFact, kind sqlfacts.SubqueryKind, location sqlfacts.SubqueryLocation, negated bool) bool {
	for _, subquery := range subqueries {
		if subquery.Kind == kind && subquery.Location == location && subquery.Negated == negated {
			return true
		}
	}
	return false
}

func hasComparison(comparisons []sqlfacts.ComparisonFact, column string, valueKind sqlfacts.ValueKind) bool {
	for _, comparison := range comparisons {
		if comparison.Column.Name == column && comparison.ValueKind == valueKind {
			return true
		}
	}
	return false
}
