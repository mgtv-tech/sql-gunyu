package optimizer

import (
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

func TestWhereAuditRuleCheckWhereIndex_UnknownTableIsConservative(t *testing.T) {
	sql := "SELECT * FROM users u WHERE ua.log_count > 10"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}

	ctx := &AnalyzeContext{
		SQL:      sql,
		Stmt:     parser.ConvertTiDBStmtToCustom(tidbStmt),
		Language: "en",
		Config:   DefaultOptimizeConfig(),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"users": {
				Meta:       &db.TableMeta{Name: "users"},
				ColIndexes: map[string][]*db.TableIndexInfo{},
			},
		}),
	}

	whereExprs := collectWhereExprs(ctx.Stmt)
	issues := (&WhereAuditRule{}).checkWhereIndex(ctx, whereExprs)
	if len(issues) == 0 {
		t.Fatal("expected check_has_index issue for unresolved table/column reference")
	}

	found := false
	for _, issue := range issues {
		if issue.Type == IssueWhereCheckHasIndex {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected issue type %s, got %+v", IssueWhereCheckHasIndex, issues)
	}
}

func TestWhereAuditRuleCheckWhereIndex_SkipHasIndexWhenExplainAndTableIndexEnabled(t *testing.T) {
	sql := "SELECT * FROM users WHERE age = 1"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}

	cfg := DefaultOptimizeConfig()
	cfg.DisabledRules = map[string]bool{
		"where_audit.check_index_val_type": true,
	}
	ctx := &AnalyzeContext{
		SQL:         sql,
		Stmt:        parser.ConvertTiDBStmtToCustom(tidbStmt),
		Language:    "en",
		Config:      cfg,
		VTable:      &explain.VirtualTable{},
		ExplainJSON: &explain.ExplainResult{},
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

	whereExprs := collectWhereExprs(ctx.Stmt)
	issues := (&WhereAuditRule{}).checkWhereIndex(ctx, whereExprs)
	for _, issue := range issues {
		if issue.Type == IssueWhereCheckHasIndex {
			t.Fatalf("expected %s to be skipped when table_index is enabled with explain, got %+v", IssueWhereCheckHasIndex, issues)
		}
	}
}

func TestWhereAuditRuleCheckWhereIndex_RunHasIndexWhenTableIndexDisabled(t *testing.T) {
	sql := "SELECT * FROM users WHERE age = 1"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}

	cfg := DefaultOptimizeConfig()
	cfg.DisabledRules = map[string]bool{
		"table_index":                      true,
		"where_audit.check_index_val_type": true,
	}
	ctx := &AnalyzeContext{
		SQL:         sql,
		Stmt:        parser.ConvertTiDBStmtToCustom(tidbStmt),
		Language:    "en",
		Config:      cfg,
		VTable:      &explain.VirtualTable{},
		ExplainJSON: &explain.ExplainResult{},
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

	whereExprs := collectWhereExprs(ctx.Stmt)
	issues := (&WhereAuditRule{}).checkWhereIndex(ctx, whereExprs)
	found := false
	for _, issue := range issues {
		if issue.Type == IssueWhereCheckHasIndex {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected issue type %s when table_index is disabled, got %+v", IssueWhereCheckHasIndex, issues)
	}
}

func TestWhereAuditRuleAnalyze_DedupOpOnIndexedColumn(t *testing.T) {
	sql := "SELECT * FROM users WHERE ABS(age) > 1"
	ctx := newWhereAuditOpAnalyzeContext(t, sql, []string{"age"}, []string{"age"}, false)

	issues := (&WhereAuditRule{}).Analyze(ctx).Issues
	if got := countIssueType(issues, IssueWhereIndexInvalidOp); got != 1 {
		t.Fatalf("expected 1 %s issue, got %d (issues=%+v)", IssueWhereIndexInvalidOp, got, issues)
	}
	if got := countIssueType(issues, IssueWhereOpOnColumn); got != 0 {
		t.Fatalf("expected 0 %s issue after dedup, got %d (issues=%+v)", IssueWhereOpOnColumn, got, issues)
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
				SQL:      test.sql,
				Stmt:     parser.ConvertTiDBStmtToCustom(tidbStmt),
				Language: "en",
				Config:   DefaultOptimizeConfig(),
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

	cfg := DefaultOptimizeConfig()
	cfg.DisabledRules = map[string]bool{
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
		cfg.DisabledRules["where_audit.index_invalid_op"] = true
	}

	meta := &db.TableMeta{
		Name:      "users",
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

	return &AnalyzeContext{
		SQL:      sql,
		Stmt:     parser.ConvertTiDBStmtToCustom(tidbStmt),
		Language: "en",
		Config:   cfg,
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"users": {Meta: meta},
		}),
	}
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
