package optimizer

import (
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

func TestJoinRuleAnalyzeReportsJoinFullScan(t *testing.T) {
	ctx, _ := newJoinRuleAnalyzeContext(nil, nil)

	result := (&JoinRule{}).Analyze(ctx)
	if !hasIssue(result.Issues, IssueJoinFullScan) {
		t.Fatalf("expected issue type %s", IssueJoinFullScan)
	}
	if got := countIssueType(result.Issues, IssueJoinFullScan); got != 1 {
		t.Fatalf("expected 1 %s issue, got %d", IssueJoinFullScan, got)
	}
}

func TestJoinRuleAnalyzeCanDisableJoinFullScan(t *testing.T) {
	ctx, _ := newJoinRuleAnalyzeContext(map[string]bool{
		"join.full_scan": true,
	}, nil)

	result := (&JoinRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueJoinFullScan) {
		t.Fatalf("did not expect issue type %s when disabled", IssueJoinFullScan)
	}
}

func TestJoinRuleAnalyzeSuppressesJoinFullScanWhenJoinBufferUsed(t *testing.T) {
	ctx, right := newJoinRuleAnalyzeContext(nil, nil)
	right.TableAccess.UsingJoinBuffer = "Block Nested Loop"

	result := (&JoinRule{}).Analyze(ctx)
	if !hasIssue(result.Issues, IssueJoinBufferUsed) {
		t.Fatalf("expected issue type %s", IssueJoinBufferUsed)
	}
	if hasIssue(result.Issues, IssueJoinFullScan) {
		t.Fatalf("did not expect issue type %s when join buffer issue exists", IssueJoinFullScan)
	}
}

func TestJoinRuleAnalyzeSuppressesJoinFullScanWhenJoinNoIndexExists(t *testing.T) {
	ctx, right := newJoinRuleAnalyzeContext(nil, map[string]*db.TableInfo{
		"orders": {
			Meta: &db.TableMeta{Name: "orders"},
			ColIndexes: map[string][]*db.TableIndexInfo{
				"user_id": {},
			},
		},
	})
	right.JoinFields.Add(explain.NewVirtualField(&parser.ColumnName{
		Table: parser.NewCIStr("orders"),
		Name:  parser.NewCIStr("user_id"),
	}, explain.VFieldJoinOn))

	result := (&JoinRule{}).Analyze(ctx)
	if !hasIssue(result.Issues, IssueJoinNoIndex) {
		t.Fatalf("expected issue type %s", IssueJoinNoIndex)
	}
	if hasIssue(result.Issues, IssueJoinFullScan) {
		t.Fatalf("did not expect issue type %s when no-index issue exists", IssueJoinFullScan)
	}
}

func newJoinRuleAnalyzeContext(disabledRules map[string]bool, tableInfos map[string]*db.TableInfo) (*AnalyzeContext, *explain.VirtualTable) {
	root := explain.NewVirtualTable(parser.CIStr{}, explain.VTableSubquery, nil)

	left := explain.NewVirtualTable(parser.NewCIStr("users"), explain.VTablePhysical, nil)
	left.RealName = parser.NewCIStr("users")
	left.TableAccess = &explain.ExplainTableAccess{
		TableName:           "users",
		AccessType:          "ref",
		RowsExaminedPerScan: 10,
	}

	right := explain.NewVirtualTable(parser.NewCIStr("orders"), explain.VTablePhysical, nil)
	right.RealName = parser.NewCIStr("orders")
	right.TableAccess = &explain.ExplainTableAccess{
		TableName:           "orders",
		AccessType:          "ALL",
		RowsExaminedPerScan: 20000,
	}

	root.AddChild(left)
	root.AddChild(right)

	cfg := DefaultOptimizeConfig()
	cfg.DisabledRules = disabledRules

	return &AnalyzeContext{
		Language:    "en",
		Config:      cfg,
		VTable:      root,
		ExplainJSON: &explain.ExplainResult{QueryBlock: &explain.ExplainQueryBlock{}},
		TableInfos:  tableInfos,
	}, right
}
