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
	if len(issues) == 0 {
		t.Fatalf("expected warnings when no candidates, got 0")
	}
	if !hasIssueType(issues, IssueIndexNotUsed) {
		t.Fatalf("expected issue type %s, got %+v", IssueIndexNotUsed, issues)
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
	if !hasIssueType(issues, IssueIndexNotUsed) {
		t.Fatalf("expected issue type %s, got %+v", IssueIndexNotUsed, issues)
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
