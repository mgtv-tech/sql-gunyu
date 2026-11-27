package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func TestWhereAuditRuleCheckWhereIndex_UnknownTableIsConservative(t *testing.T) {
	sql := "SELECT * FROM users u WHERE ua.log_count > 10"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}

	ctx := &AnalyzeContext{
		SQL:                sql,
		Stmt:               parser.ConvertTiDBStmtToCustom(tidbStmt),
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"users": {
				Meta:       &db.TableMeta{Name: "users"},
				ColIndexes: map[string][]*db.TableIndexInfo{},
			},
		}),
	}
	attachWhereVirtualTable(t, ctx, []string{"id"})

	issues := (&WhereAuditRule{}).Analyze(ctx).Issues
	if got := countIssueType(issues, IssueWhereCheckHasIndex); got != 0 {
		t.Fatalf("unresolved qualifier claimed missing index: %+v", issues)
	}
}

func TestWhereAuditNoWhereSeverityUsesConfiguredDiagnosticPolicy(t *testing.T) {
	ctx := coordinationContext(t, "SELECT id FROM users", []string{"id"}, nil, "")
	ctx.DiagnosticPolicy = analysis.DefaultDiagnosticPolicy()
	ctx.DiagnosticPolicy.Thresholds.LargeTableRows = 20
	ctx.TableInfos[tableKey("users")].Meta.Rows = 20

	issues := (&WhereAuditRule{}).checkNoWhere(ctx)
	if len(issues) != 1 || issues[0].Severity != analysis.SeverityError {
		t.Fatalf("no-WHERE issues=%+v, want configured large boundary to produce Error", issues)
	}
}

func TestWhereAuditRuleCheckWhereIndex_SkipHasIndexWhenExplainAndTableIndexEnabled(t *testing.T) {
	sql := "SELECT * FROM users WHERE age = 1"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}

	rulePolicy := DefaultRulePolicy()
	rulePolicy.DisabledRules = map[string]bool{
		"where_audit.check_index_val_type": true,
	}
	ctx := &AnalyzeContext{
		SQL:                sql,
		Stmt:               parser.ConvertTiDBStmtToCustom(tidbStmt),
		Language:           "en",
		RulePolicy:         rulePolicy,
		OptimizationConfig: DefaultOptimizationConfig(),
		VTable:             &explain.VirtualTable{},
		ExplainJSON:        &explain.ExplainResult{},
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"users": {
				Meta: &db.TableMeta{
					Name:      "users",
					Indexes:   collections.NewMap[string, *db.TableIndexMeta](),
					ColumnMap: collections.NewMap[string, *db.TableColumnMeta](),
				},
			},
		}),
	}
	ctx.EnsureTableInfos()[tableKey("users")].Meta.ColumnMap.Set("age", &db.TableColumnMeta{Name: "age", NameL: "age"})

	attachWhereVirtualTable(t, ctx, []string{"age"})

	issues := (&WhereAuditRule{}).Analyze(ctx).Issues
	if got := countIssueType(issues, IssueWhereCheckHasIndex); got != 1 {
		t.Fatalf("expected %s to remain when explain and table_index are enabled; coordination removes only an explained duplicate, got %+v", IssueWhereCheckHasIndex, issues)
	}
}

func TestWhereAuditRuleCheckWhereIndex_RunHasIndexWhenTableIndexDisabled(t *testing.T) {
	sql := "SELECT * FROM users WHERE age = 1"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}

	rulePolicy := DefaultRulePolicy()
	rulePolicy.DisabledRules = map[string]bool{
		"table_index":                      true,
		"where_audit.check_index_val_type": true,
	}
	ctx := &AnalyzeContext{
		SQL:                sql,
		Stmt:               parser.ConvertTiDBStmtToCustom(tidbStmt),
		Language:           "en",
		RulePolicy:         rulePolicy,
		OptimizationConfig: DefaultOptimizationConfig(),
		VTable:             &explain.VirtualTable{},
		ExplainJSON:        &explain.ExplainResult{},
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"users": {
				Meta: &db.TableMeta{
					Name:      "users",
					Indexes:   collections.NewMap[string, *db.TableIndexMeta](),
					ColumnMap: collections.NewMap[string, *db.TableColumnMeta](),
				},
			},
		}),
	}
	ctx.EnsureTableInfos()[tableKey("users")].Meta.ColumnMap.Set("age", &db.TableColumnMeta{Name: "age", NameL: "age"})

	attachWhereVirtualTable(t, ctx, []string{"age"})

	issues := (&WhereAuditRule{}).Analyze(ctx).Issues
	if got := countIssueType(issues, IssueWhereCheckHasIndex); got != 1 {
		t.Fatalf("expected issue type %s when table_index is disabled, got %+v", IssueWhereCheckHasIndex, issues)
	}
}

func TestWhereAuditRuleAnalyze_DedupOpOnIndexedColumn(t *testing.T) {
	sql := "SELECT * FROM users WHERE ABS(age) > 1"
	ctx := newWhereAuditOpAnalyzeContext(t, sql, []string{"age"}, []string{"age"}, false)

	issues := (&WhereAuditRule{}).Analyze(ctx).Issues
	if got := countIssueType(issues, IssueWhereIndexInvalidOp); got != 0 {
		t.Fatalf("expected 0 %s issue; index membership is evidence, not a separate issue, got %d (issues=%+v)", IssueWhereIndexInvalidOp, got, issues)
	}
	if got := countIssueType(issues, IssueWhereOpOnColumn); got != 1 {
		t.Fatalf("expected 1 %s issue, got %d (issues=%+v)", IssueWhereOpOnColumn, got, issues)
	}
}

func TestWhereAuditRuleAnalyze_KeepOpOnNonIndexedColumn(t *testing.T) {
	sql := "SELECT * FROM users WHERE LOWER(name) = 'a'"
	ctx := newWhereAuditOpAnalyzeContext(t, sql, []string{"name"}, nil, false)

	issues := (&WhereAuditRule{}).Analyze(ctx).Issues
	if got := countIssueType(issues, IssueWhereIndexInvalidOp); got != 0 {
		t.Fatalf("expected 0 %s issue on non-index column, got %d (issues=%+v)", IssueWhereIndexInvalidOp, got, issues)
	}
	if got := countIssueType(issues, IssueWhereOpOnColumn); got != 1 {
		t.Fatalf("expected 1 %s issue, got %d (issues=%+v)", IssueWhereOpOnColumn, got, issues)
	}
}

func TestWhereAuditRuleAnalyze_KeepOpOnColumnWhenIndexInvalidOpDisabled(t *testing.T) {
	sql := "SELECT * FROM users WHERE ABS(age) > 1"
	ctx := newWhereAuditOpAnalyzeContext(t, sql, []string{"age"}, []string{"age"}, true)

	issues := (&WhereAuditRule{}).Analyze(ctx).Issues
	if got := countIssueType(issues, IssueWhereIndexInvalidOp); got != 0 {
		t.Fatalf("expected 0 %s issue when rule disabled, got %d (issues=%+v)", IssueWhereIndexInvalidOp, got, issues)
	}
	if got := countIssueType(issues, IssueWhereOpOnColumn); got != 1 {
		t.Fatalf("expected 1 %s issue, got %d (issues=%+v)", IssueWhereOpOnColumn, got, issues)
	}
}

func TestWhereAuditRuleCheckCompareNullKeepsNullSafeForms(t *testing.T) {
	for _, test := range []struct {
		name      string
		sql       string
		wantIssue bool
	}{
		{
			name:      "equals null is unsafe",
			sql:       "SELECT * FROM users WHERE deleted_at = NULL",
			wantIssue: true,
		},
		{
			name:      "is null is semantically correct",
			sql:       "SELECT * FROM users WHERE deleted_at IS NULL",
			wantIssue: false,
		},
		{
			name:      "is not null is semantically correct",
			sql:       "SELECT * FROM users WHERE deleted_at IS NOT NULL",
			wantIssue: false,
		},
		{
			name:      "null safe equality is semantically correct",
			sql:       "SELECT * FROM users WHERE deleted_at <=> NULL",
			wantIssue: false,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tidbStmt, err := parser.ParseOneStmt(test.sql)
			if err != nil {
				t.Fatalf("parse SQL failed: %v", err)
			}
			ctx := &AnalyzeContext{
				SQL:                test.sql,
				Stmt:               parser.ConvertTiDBStmtToCustom(tidbStmt),
				Language:           "en",
				OptimizationConfig: DefaultOptimizationConfig(),
			}
			issues := (&WhereAuditRule{}).checkCompareNull(ctx, collectWhereExprs(ctx.Stmt))
			if got := hasIssue(issues, IssueWhereCompareNull); got != test.wantIssue {
				t.Fatalf("has %s = %v, want %v (issues=%+v)", IssueWhereCompareNull, got, test.wantIssue, issues)
			}
		})
	}
}

func newWhereAuditOpAnalyzeContext(t *testing.T, sql string, columns []string, indexedColumns []string, disableIndexInvalidOp bool) *AnalyzeContext {
	t.Helper()

	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}

	rulePolicy := DefaultRulePolicy()
	rulePolicy.DisabledRules = map[string]bool{
		"where_audit.no_where":               true,
		"where_audit.like_fuzzy_match":       true,
		"where_audit.like_no_wildcard":       true,
		"where_audit.compare_null":           true,
		"where_audit.or_diff_table":          true,
		"where_audit.index_invalid_not":      true,
		"where_audit.check_has_index":        true,
		"where_audit.check_index_val_type":   true,
		"where_audit.combine_index_leftmost": true,
	}
	if disableIndexInvalidOp {
		rulePolicy.DisabledRules["where_audit.index_invalid_op"] = true
	}

	meta := &db.TableMeta{
		Name:      "users",
		Schema:    "test",
		ColumnMap: collections.NewMap[string, *db.TableColumnMeta](),
		Indexes:   collections.NewMap[string, *db.TableIndexMeta](),
	}
	for _, col := range columns {
		meta.ColumnMap.Set(col, &db.TableColumnMeta{Name: col, NameL: col, TableName: "users"})
	}
	for _, col := range indexedColumns {
		idxName := "idx_" + col
		meta.Indexes.Set(idxName, &db.TableIndexMeta{
			Table: "users",
			Name:  idxName,
			Columns: []*db.IndexColMeta{{
				IndexName:   idxName,
				ColumnName:  col,
				ColumnNameL: col,
				SeqInIndex:  1,
			}},
		})
	}

	ctx := &AnalyzeContext{
		SQL:                sql,
		Stmt:               parser.ConvertTiDBStmtToCustom(tidbStmt),
		Language:           "en",
		Schema:             "test",
		RulePolicy:         rulePolicy,
		OptimizationConfig: DefaultOptimizationConfig(),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"users": {Meta: meta},
		}),
	}

	provider := &mockWhereProvider{cols: columns}
	ctx.VTable, _ = explain.NewVirtualTableBuilder().
		WithColumnProvider(provider).
		WithDefaultDatabase("test").
		BuildVirtualTable(ctx.Stmt)

	return ctx
}

type mockWhereProvider struct {
	cols []string
}

func (m *mockWhereProvider) GetTableColumns(_, _ string) []string      { return m.cols }
func (m *mockWhereProvider) GetPrimaryKeyColumns(_, _ string) []string { return nil }

func attachWhereVirtualTable(t *testing.T, ctx *AnalyzeContext, columns []string) {
	t.Helper()
	if ctx == nil || ctx.Stmt == nil {
		t.Fatal("analyze context is missing a statement")
	}
	vtable, err := explain.NewVirtualTableBuilder().
		WithColumnProvider(&mockWhereProvider{cols: columns}).
		WithDefaultDatabase("test").
		BuildVirtualTable(ctx.Stmt)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}
	ctx.VTable = vtable
	ctx.AllPhyTables = vtable.AllPhysicalTables()
}

func countIssueType(issues []*Issue, issueType IssueType) int {
	count := 0
	for _, issue := range issues {
		if issue != nil && issue.Type == issueType {
			count++
		}
	}
	return count
}
func TestWhereAuditRuleAnalyze_DNFAttachesConjunctFacts(t *testing.T) {
	sql := "SELECT * FROM users WHERE ABS(age) > 1"
	ctx := newWhereAuditOpAnalyzeContext(t, sql, []string{"age"}, []string{"age"}, false)
	result := (&WhereAuditRule{}).Analyze(ctx)
	if got := countIssueType(result.Issues, IssueWhereOpOnColumn); got != 1 {
		t.Fatalf("expected 1 %s, got %d (issues=%+v)", IssueWhereOpOnColumn, got, result.Issues)
	}
	if len(result.conditionFacts) != 1 {
		t.Fatalf("expected 1 condition fact from WhereDNF, got %d", len(result.conditionFacts))
	}
	fact := result.conditionFacts[0]
	if fact.Issue == nil || fact.Kind != conditionFactFunction || fact.Column != "age" {
		t.Fatalf("fact = %+v, want function on age attached to the issue", fact)
	}
	if fact.ConditionSet == "" || fact.ConjunctIndex != 0 {
		t.Fatalf("fact identity = set %q conjunct %d, want stable DNF identity", fact.ConditionSet, fact.ConjunctIndex)
	}
	if len(fact.ExistingIndexColumns) == 0 {
		t.Fatalf("indexed column fact missing ExistingIndexColumns: %+v", fact)
	}
}

func TestWhereAuditRuleAnalyze_ReportsEachNegationAndLeadingLike(t *testing.T) {
	sql := "SELECT * FROM users WHERE name LIKE '%a%' AND status NOT IN (1, 2) AND city NOT LIKE 'x%'"
	ctx := newWhereAuditOpAnalyzeContext(t, sql, []string{"name", "status", "city"}, nil, true)
	ctx.RulePolicy.DisabledRules["where_audit.like_fuzzy_match"] = false
	ctx.RulePolicy.DisabledRules["where_audit.index_invalid_not"] = false
	issues := (&WhereAuditRule{}).Analyze(ctx).Issues
	if got := countIssueType(issues, IssueWhereLikeFuzzyMatch); got != 1 {
		t.Fatalf("leading LIKE count = %d, want 1 (issues=%+v)", got, issues)
	}
	if got := countIssueType(issues, IssueWhereIndexInvalidNot); got != 2 {
		t.Fatalf("negation count = %d, want 2 specific expressions (issues=%+v)", got, issues)
	}
}

func TestWhereAuditRuleAnalyze_FunctionOnlyDoesNotReportMissingIndex(t *testing.T) {
	sql := "SELECT * FROM users WHERE DATE(create_time) = '2023-01-01'"
	ctx := newWhereAuditOpAnalyzeContext(t, sql, []string{"create_time"}, []string{"create_time"}, false)
	ctx.RulePolicy.DisabledRules["where_audit.check_has_index"] = false
	issues := (&WhereAuditRule{}).Analyze(ctx).Issues
	if got := countIssueType(issues, IssueWhereOpOnColumn); got != 1 {
		t.Fatalf("expected function fact, got %+v", issues)
	}
	if got := countIssueType(issues, IssueWhereCheckHasIndex); got != 0 {
		t.Fatalf("function-only predicate reported missing index: %+v", issues)
	}
}

func TestWhereAuditRuleAndTableIndexShareDNFFactKeys(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE DATE(create_time) = '2023-01-01'",
		[]string{"create_time"}, map[string][]string{"idx_create_time": {"create_time"}}, "ALL")
	whereResult := (&WhereAuditRule{}).Analyze(ctx)
	indexResult := (&TableIndexRule{}).Analyze(ctx)
	if len(whereResult.conditionFacts) == 0 {
		t.Fatal("where_audit produced no DNF facts")
	}
	if len(indexResult.accessAssessments) == 0 {
		t.Fatal("table_index produced no conjunct assessments")
	}
	keys := map[string]bool{}
	for _, assessment := range indexResult.accessAssessments {
		for _, key := range assessment.FactKeys {
			keys[key] = true
		}
	}
	for _, fact := range whereResult.conditionFacts {
		if !keys[factKey(fact)] {
			t.Fatalf("where fact %q was not present in table_index assessment keys %v", factKey(fact), keys)
		}
	}
}

func TestClassifyConditionFactDoesNotTreatEqualityAsArithmetic(t *testing.T) {
	sql := "SELECT * FROM users WHERE age = 1"
	ctx := newWhereAuditOpAnalyzeContext(t, sql, []string{"age"}, nil, false)
	result := (&WhereAuditRule{}).Analyze(ctx)
	if got := countIssueType(result.Issues, IssueWhereOpOnColumn); got != 0 {
		t.Fatalf("plain equality was reported as op_on_column: %+v", result.Issues)
	}
	for _, fact := range result.conditionFacts {
		if fact.Kind == conditionFactArithmetic || fact.Kind == conditionFactFunction {
			t.Fatalf("plain equality produced a writing fact: %+v", fact)
		}
	}
}

func TestWhereAuditRuleAnalyze_DNFReportsMissingIndexAndLeftmost(t *testing.T) {
	missing := newWhereAuditOpAnalyzeContext(t, "SELECT * FROM users WHERE age = 1", []string{"age"}, nil, false)
	missing.RulePolicy.DisabledRules["where_audit.check_has_index"] = false
	issues := (&WhereAuditRule{}).Analyze(missing).Issues
	if got := countIssueType(issues, IssueWhereCheckHasIndex); got != 1 {
		t.Fatalf("DNF missing index count = %d, want 1 (issues=%+v)", got, issues)
	}

	leftmost := newWhereAuditOpAnalyzeContext(t, "SELECT * FROM users WHERE city = 'x'", []string{"name", "city"}, nil, false)
	meta := leftmost.EnsureTableInfos()[tableKey("users")].Meta
	meta.Indexes.Set("idx_name_city", &db.TableIndexMeta{
		Table: "users",
		Name:  "idx_name_city",
		Columns: []*db.IndexColMeta{
			{IndexName: "idx_name_city", ColumnName: "name", ColumnNameL: "name", SeqInIndex: 1},
			{IndexName: "idx_name_city", ColumnName: "city", ColumnNameL: "city", SeqInIndex: 2},
		},
	})
	leftmost.RulePolicy.DisabledRules["where_audit.combine_index_leftmost"] = false
	leftmost.RulePolicy.DisabledRules["where_audit.check_has_index"] = true
	issues = (&WhereAuditRule{}).Analyze(leftmost).Issues
	if got := countIssueType(issues, IssueWhereCombineIndexLeft); got != 1 {
		t.Fatalf("DNF leftmost count = %d, want 1 (issues=%+v)", got, issues)
	}
}

func TestWhereAuditRuleAnalyze_CombineIndexLeftmostChecksEachORConjunct(t *testing.T) {
	tests := []struct {
		name      string
		sql       string
		columns   []string
		wantCount int
		wantMsgID string
	}{
		{
			name:      "or both miss leftmost",
			sql:       "SELECT * FROM users WHERE city = 'x' OR city = 'y'",
			columns:   []string{"name", "city"},
			wantCount: 1,
			wantMsgID: OptWhereCombineIndexLeftMessage.ID,
		},
		{
			name:      "or and-groups both miss leftmost",
			sql:       "SELECT * FROM users WHERE (city = 'x' AND age = 1) OR (city = 'y' AND age = 2)",
			columns:   []string{"name", "city", "age"},
			wantCount: 1,
			wantMsgID: OptWhereCombineIndexLeftMessage.ID,
		},
		{
			name:      "mixed or reports the missing-prefix branch",
			sql:       "SELECT * FROM users WHERE name = 'a' OR city = 'x'",
			columns:   []string{"name", "city"},
			wantCount: 1,
			wantMsgID: OptWhereCombineIndexLeftMessage.ID,
		},
		{
			name:      "distributed or still misses leftmost on one branch",
			sql:       "SELECT * FROM users WHERE city = 'x' AND (name = 'a' OR age = 1)",
			columns:   []string{"name", "city", "age"},
			wantCount: 1,
			wantMsgID: OptWhereCombineIndexLeftMessage.ID,
		},
		{
			name:      "or both use leftmost",
			sql:       "SELECT * FROM users WHERE name = 'a' OR name = 'b'",
			columns:   []string{"name", "city"},
			wantCount: 0,
		},
		{
			name:      "and-groups both use leftmost",
			sql:       "SELECT * FROM users WHERE (name = 'a' AND city = 'x') OR (name = 'b' AND city = 'y')",
			columns:   []string{"name", "city"},
			wantCount: 0,
		},
		{
			name:      "leftmost present on every distributed branch",
			sql:       "SELECT * FROM users WHERE name = 'a' AND (city = 'x' OR age = 1)",
			columns:   []string{"name", "city", "age"},
			wantCount: 0,
		},
		{
			name:      "or leading wildcard on leftmost",
			sql:       "SELECT * FROM users WHERE name LIKE '%a%' OR name LIKE '%b%'",
			columns:   []string{"name", "city"},
			wantCount: 1,
			wantMsgID: OptWhereCombineIndexLeftNotEqMessage.ID,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := newWhereAuditOpAnalyzeContext(t, test.sql, test.columns, nil, false)
			attachUsersCompositeIndex(t, ctx, "idx_name_city", []string{"name", "city"})
			ctx.RulePolicy.DisabledRules["where_audit.combine_index_leftmost"] = false
			ctx.RulePolicy.DisabledRules["where_audit.check_has_index"] = true
			issues := (&WhereAuditRule{}).Analyze(ctx).Issues
			got := countIssueType(issues, IssueWhereCombineIndexLeft)
			if got != test.wantCount {
				t.Fatalf("leftmost count = %d, want %d (sql=%s issues=%+v)", got, test.wantCount, test.sql, issues)
			}
			if test.wantCount == 0 {
				return
			}
			var found *Issue
			for _, issue := range issues {
				if issue != nil && issue.Type == IssueWhereCombineIndexLeft {
					found = issue
					break
				}
			}
			if found == nil || found.MessageRef == nil || found.MessageRef.ID != test.wantMsgID {
				t.Fatalf("leftmost message = %+v, want %s", found, test.wantMsgID)
			}
		})
	}
}

func attachUsersCompositeIndex(t *testing.T, ctx *AnalyzeContext, name string, columns []string) {
	t.Helper()
	if ctx == nil {
		t.Fatal("analyze context is nil")
	}
	info := ctx.EnsureTableInfos()[tableKey("users")]
	if info == nil || info.Meta == nil || info.Meta.Indexes == nil {
		t.Fatal("users table metadata is missing")
	}
	cols := make([]*db.IndexColMeta, 0, len(columns))
	for i, col := range columns {
		cols = append(cols, &db.IndexColMeta{
			IndexName:   name,
			ColumnName:  col,
			ColumnNameL: col,
			SeqInIndex:  i + 1,
		})
	}
	info.Meta.Indexes.Set(name, &db.TableIndexMeta{
		Table:   "users",
		Name:    name,
		Columns: cols,
	})
}

func TestWhereAuditRuleAnalyze_WithoutVirtualTableSkipsPredicateShapeRules(t *testing.T) {
	sql := "SELECT * FROM users WHERE ABS(age) > 1 AND name LIKE '%a%' AND status NOT IN (1)"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}
	ctx := &AnalyzeContext{
		SQL:                sql,
		Stmt:               parser.ConvertTiDBStmtToCustom(tidbStmt),
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
	}
	issues := (&WhereAuditRule{}).Analyze(ctx).Issues
	if got := countIssueType(issues, IssueWhereOpOnColumn) + countIssueType(issues, IssueWhereLikeFuzzyMatch) + countIssueType(issues, IssueWhereIndexInvalidNot); got != 0 {
		t.Fatalf("predicate-shape rules fell back to AST without WhereDNF: %+v", issues)
	}
}
