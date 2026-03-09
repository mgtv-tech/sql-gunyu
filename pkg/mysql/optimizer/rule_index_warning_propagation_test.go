package optimizer

import (
	"strings"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

func TestHandleMissingIndexByNew_ReturnsWarningsWhenNoCandidates(t *testing.T) {
	ctx := &AdvisorContext{
		AnalyzeContext: &AnalyzeContext{
			Language: "en",
			Config:   DefaultOptimizeConfig(),
		},
	}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")

	tableInfo := mockTableInfoWithColumnType("logs", "payload", "text")
	conj := mockConjunctEqOnColumn("payload")

	issues := handleMissingIndexByNew(ctx, pt, tableInfo, []*explain.Conjunct{conj}, nil)
	if len(issues) != 1 {
		t.Fatalf("expected exactly 1 blocked issue when no candidates, got %d", len(issues))
	}
	if !hasIssueType(issues, IssueMissingIndexBlocked) {
		t.Fatalf("expected issue type %s, got %+v", IssueMissingIndexBlocked, issues)
	}
	if issues[0].Severity != SeverityError {
		t.Fatalf("expected severity %v, got %v", SeverityError, issues[0].Severity)
	}
	if len(issues[0].Columns) != 1 || issues[0].Columns[0] != "payload" {
		t.Fatalf("expected blocked columns [payload], got %v", issues[0].Columns)
	}
	if !strings.Contains(issues[0].Detail, "payload") {
		t.Fatalf("expected blocked detail to contain column name payload, got %q", issues[0].Detail)
	}
	if len(issues[0].Suggestions) != 0 {
		t.Fatalf("blocked issue should not carry suggestions, got %d", len(issues[0].Suggestions))
	}
}

func TestHandleOptimizationScenario_ReturnsWarningsWhenNoCandidates(t *testing.T) {
	ctx := &AdvisorContext{
		AnalyzeContext: &AnalyzeContext{
			Language: "en",
			Config:   DefaultOptimizeConfig(),
		},
	}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")

	tableInfo := mockTableInfoWithColumnType("logs", "payload", "text")
	conj := mockConjunctEqOnColumn("payload")

	issues := handleOptimizationScenario(ctx, pt, tableInfo, []*explain.Conjunct{conj}, nil)
	if len(issues) == 0 {
		t.Fatalf("expected warnings when no candidates, got 0")
	}
	if !hasIssueType(issues, IssueNotSuitableForIndex) {
		t.Fatalf("expected issue type %s, got %+v", IssueNotSuitableForIndex, issues)
	}
}

func TestHandleMissingIndexByNew_FullScanRaisesBlockedSeverityToCritical(t *testing.T) {
	ctx := &AdvisorContext{
		AnalyzeContext: &AnalyzeContext{
			Language: "en",
			Config:   DefaultOptimizeConfig(),
		},
	}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
	pt.TableAccess = &explain.ExplainTableAccess{
		AccessType:          "ALL",
		RowsExaminedPerScan: 2000,
	}

	tableInfo := mockTableInfoWithColumnType("logs", "payload", "text")
	conj := mockConjunctEqOnColumn("payload")

	issues := handleMissingIndexByNew(ctx, pt, tableInfo, []*explain.Conjunct{conj}, nil)
	if len(issues) != 1 {
		t.Fatalf("expected exactly 1 blocked issue when no candidates, got %d", len(issues))
	}
	if issues[0].Type != IssueMissingIndexBlocked {
		t.Fatalf("expected issue type %s, got %s", IssueMissingIndexBlocked, issues[0].Type)
	}
	if issues[0].Severity != SeverityCritical {
		t.Fatalf("expected severity %v, got %v", SeverityCritical, issues[0].Severity)
	}
}

func mockTableInfoWithColumnType(tableName, columnName, dataType string) *db.TableInfo {
	return &db.TableInfo{
		Meta: &db.TableMeta{
			Name: tableName,
			Rows: 100000,
			Columns: []*db.TableColumnMeta{
				{
					Name:     columnName,
					NameL:    strings.ToLower(columnName),
					DataType: dataType,
				},
			},
		},
	}
}

func mockConjunctEqOnColumn(columnName string) *explain.Conjunct {
	conj := explain.NewConjunct()
	conj.AppendCondition(&explain.OpCondition{
		ColumnL: strings.ToLower(columnName),
		Code:    explain.OpConditionCodeEq,
	})
	return conj
}

func hasIssueType(issues []*Issue, issueType IssueType) bool {
	for _, issue := range issues {
		if issue != nil && issue.Type == issueType {
			return true
		}
	}
	return false
}
