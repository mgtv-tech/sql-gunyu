package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func TestBuildCTESemanticsCollectsRefAndBinding(t *testing.T) {
	cteDef := explain.NewVirtualTable(parser.NewCIStr("ua"), explain.VTableCTE, nil)
	cteDef.RealName = parser.NewCIStr("ua")
	cteField := explain.NewVirtualField(&parser.ColumnName{
		Table:         parser.NewCIStr("logs"),
		Name:          parser.NewCIStr("id"),
		ResolvedTable: parser.NewCIStr("logs"),
		ResolvedName:  parser.NewCIStr("id"),
	}, explain.VFieldSelect)
	cteField.SelectAlias = "user_id"
	cteDef.SelectFields.Add(cteField)

	root := explain.NewVirtualTable(parser.CIStr{}, explain.VTableSubquery, nil)
	root.CTEDefs = []*explain.VirtualTable{cteDef}

	ref1 := explain.NewVirtualTable(parser.NewCIStr("ua"), explain.VTableCTERef, nil)
	ref1.RealName = parser.NewCIStr("ua")
	ref1.CTERef = cteDef
	root.AddChild(ref1)

	ref2 := explain.NewVirtualTable(parser.NewCIStr("ua"), explain.VTableCTERef, nil)
	ref2.RealName = parser.NewCIStr("ua")
	ref2.CTERef = cteDef
	root.AddChild(ref2)

	sem := BuildCTESemantics(root, nil)
	if sem == nil || len(sem.Entries) != 1 {
		t.Fatalf("expected 1 CTE entry, got %#v", sem)
	}

	entry := sem.Entries[0]
	if entry.RefCount != 2 {
		t.Fatalf("expected ref count = 2, got %d", entry.RefCount)
	}
	b, ok := entry.OutputBind["user_id"]
	if !ok || !b.Exact || b.TableL != "logs" || b.ColumnL != "id" {
		t.Fatalf("unexpected binding for user_id: %+v", b)
	}
	if sem.entryForRef(ref1) != entry {
		t.Fatal("expected cte ref to map to entry")
	}
}

func TestAnalyzeContextResolveCTEColumnToPhysicalFallback(t *testing.T) {
	cteDef := explain.NewVirtualTable(parser.NewCIStr("ua"), explain.VTableCTE, nil)
	cteDef.RealName = parser.NewCIStr("ua")
	cteField := explain.NewVirtualField(&parser.ColumnName{
		Table:         parser.NewCIStr("logs"),
		Name:          parser.NewCIStr("id"),
		ResolvedTable: parser.NewCIStr("logs"),
		ResolvedName:  parser.NewCIStr("id"),
	}, explain.VFieldSelect)
	cteField.SelectAlias = "user_id"
	cteDef.SelectFields.Add(cteField)

	root := explain.NewVirtualTable(parser.CIStr{}, explain.VTableSubquery, nil)
	root.CTEDefs = []*explain.VirtualTable{cteDef}

	logsInfo := &db.TableInfo{
		Meta: &db.TableMeta{
			Name: "logs",
		},
	}

	ctx := &AnalyzeContext{
		VTable: root,
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"logs": logsInfo,
		}),
	}
	gotInfo, gotCol := ctx.ResolveCTEColumnToPhysical("ua", "user_id")
	if gotInfo != logsInfo || gotCol != "id" {
		t.Fatalf("ResolveCTEColumnToPhysical() = (%#v, %q), want (%#v, %q)", gotInfo, gotCol, logsInfo, "id")
	}
}

func TestJoinRuleCheckJoinIndexByCTEExecutionMode(t *testing.T) {
	cteDef := explain.NewVirtualTable(parser.NewCIStr("ua"), explain.VTableCTE, nil)
	cteDef.RealName = parser.NewCIStr("ua")

	ref := explain.NewVirtualTable(parser.NewCIStr("ua"), explain.VTableCTERef, nil)
	ref.RealName = parser.NewCIStr("ua")
	ref.CTERef = cteDef
	ref.TableAccess = &explain.ExplainTableAccess{
		TableName:           "ua",
		AccessType:          "ALL",
		RowsExaminedPerScan: 100,
	}

	rule := &JoinRule{}

	ctxInline := &AnalyzeContext{
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
		CTE: &CTESemantics{
			refEntry: map[*explain.VirtualTable]*CTEEntry{
				ref: &CTEEntry{ExecMode: CTEExecInlined, Def: cteDef},
			},
		},
	}
	if issues := rule.checkJoinIndex(ctxInline, ref, 0); hasIssue(issues, IssueJoinCTEFullScan) {
		t.Fatalf("did not expect %s for inlined CTE", IssueJoinCTEFullScan)
	}

	ctxMat := &AnalyzeContext{
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
		CTE: &CTESemantics{
			refEntry: map[*explain.VirtualTable]*CTEEntry{
				ref: &CTEEntry{ExecMode: CTEExecMaterialized, Def: cteDef},
			},
		},
	}
	if issues := rule.checkJoinIndex(ctxMat, ref, 0); !hasIssue(issues, IssueJoinCTEFullScan) {
		t.Fatalf("expected %s for materialized CTE", IssueJoinCTEFullScan)
	}
}

func TestSubqueryRuleCheckNotInNullWithCTEColumnResolution(t *testing.T) {
	sql := "WITH ua AS (SELECT id AS user_id FROM logs) SELECT * FROM users WHERE id NOT IN (SELECT user_id FROM ua)"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}

	cteDef := explain.NewVirtualTable(parser.NewCIStr("ua"), explain.VTableCTE, nil)
	cteDef.RealName = parser.NewCIStr("ua")
	cteField := explain.NewVirtualField(&parser.ColumnName{
		Table:         parser.NewCIStr("logs"),
		Name:          parser.NewCIStr("id"),
		ResolvedTable: parser.NewCIStr("logs"),
		ResolvedName:  parser.NewCIStr("id"),
	}, explain.VFieldSelect)
	cteField.SelectAlias = "user_id"
	cteDef.SelectFields.Add(cteField)

	root := explain.NewVirtualTable(parser.CIStr{}, explain.VTableSubquery, nil)
	root.CTEDefs = []*explain.VirtualTable{cteDef}

	ctx := &AnalyzeContext{
		SQL:                sql,
		Stmt:               parser.ConvertTiDBStmtToCustom(tidbStmt),
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
		VTable:             root,
		CTE:                BuildCTESemantics(root, nil),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"logs": {
				Meta: &db.TableMeta{
					Name: "logs",
					Columns: []*db.TableColumnMeta{
						{Name: "id", NameL: "id", IsNullable: true},
					},
				},
			},
		}),
	}

	issues := (&SubqueryRule{}).checkNotInNull(ctx)
	if !hasIssue(issues, IssueNotInNullableColumn) {
		t.Fatalf("expected issue type %s, got %+v", IssueNotInNullableColumn, issues)
	}
}

func TestSubqueryRuleCheckNotInNullSkipsNonNullableCTEColumn(t *testing.T) {
	sql := "WITH ua AS (SELECT id AS user_id FROM logs) SELECT * FROM users WHERE id NOT IN (SELECT user_id FROM ua)"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}

	cteDef := explain.NewVirtualTable(parser.NewCIStr("ua"), explain.VTableCTE, nil)
	cteDef.RealName = parser.NewCIStr("ua")
	cteField := explain.NewVirtualField(&parser.ColumnName{
		Table:         parser.NewCIStr("logs"),
		Name:          parser.NewCIStr("id"),
		ResolvedTable: parser.NewCIStr("logs"),
		ResolvedName:  parser.NewCIStr("id"),
	}, explain.VFieldSelect)
	cteField.SelectAlias = "user_id"
	cteDef.SelectFields.Add(cteField)

	root := explain.NewVirtualTable(parser.CIStr{}, explain.VTableSubquery, nil)
	root.CTEDefs = []*explain.VirtualTable{cteDef}

	ctx := &AnalyzeContext{
		SQL:                sql,
		Stmt:               parser.ConvertTiDBStmtToCustom(tidbStmt),
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
		VTable:             root,
		CTE:                BuildCTESemantics(root, nil),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"logs": {
				Meta: &db.TableMeta{
					Name: "logs",
					Columns: []*db.TableColumnMeta{
						{Name: "id", NameL: "id", IsNullable: false},
					},
				},
			},
		}),
	}

	issues := (&SubqueryRule{}).checkNotInNull(ctx)
	if hasIssue(issues, IssueNotInNullableColumn) {
		t.Fatalf("did not expect issue type %s for non-nullable CTE output, got %+v", IssueNotInNullableColumn, issues)
	}
}
