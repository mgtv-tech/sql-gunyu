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
		TableInfos: map[string]*db.TableInfo{
			"users": {
				Meta:       &db.TableMeta{Name: "users"},
				ColIndexes: map[string][]*db.TableIndexInfo{},
			},
		},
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
		TableInfos: map[string]*db.TableInfo{
			"users": {
				Meta: &db.TableMeta{
					Name:      "users",
					Indexes:   collections.NewMap[string, *db.TableIndexMeta](),
					ColumnMap: collections.NewMap[string, *db.TableColumnMeta](),
				},
			},
		},
	}
	ctx.TableInfos["users"].Meta.ColumnMap.Set("age", &db.TableColumnMeta{Name: "age", NameL: "age"})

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
		TableInfos: map[string]*db.TableInfo{
			"users": {
				Meta: &db.TableMeta{
					Name:      "users",
					Indexes:   collections.NewMap[string, *db.TableIndexMeta](),
					ColumnMap: collections.NewMap[string, *db.TableColumnMeta](),
				},
			},
		},
	}
	ctx.TableInfos["users"].Meta.ColumnMap.Set("age", &db.TableColumnMeta{Name: "age", NameL: "age"})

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
