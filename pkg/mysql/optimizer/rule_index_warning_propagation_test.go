package optimizer

import (
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func TestHandleMissingIndexByNew_ReturnsWarningsWhenNoCandidates(t *testing.T) {
	ctx := &AdvisorContext{
		AnalyzeContext: &AnalyzeContext{
			Language:           "en",
			OptimizationConfig: DefaultOptimizationConfig(),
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
	if issues[0].Severity != analysis.SeverityError {
		t.Fatalf("expected severity %v, got %v", analysis.SeverityError, issues[0].Severity)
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
			Language:           "en",
			OptimizationConfig: DefaultOptimizationConfig(),
		},
	}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")

	tableInfo := mockTableInfoWithColumnType("logs", "payload", "text")
	conj := mockConjunctEqOnColumn("payload")

	exploration := handleOptimizationScenario(ctx, pt, tableInfo, []*explain.Conjunct{conj}, nil)
	if len(exploration.Issues) == 0 {
		t.Fatalf("expected warnings when no candidates, got 0")
	}
	if !hasIssueType(exploration.Issues, IssueNotSuitableForIndex) {
		t.Fatalf("expected issue type %s, got %+v", IssueNotSuitableForIndex, exploration.Issues)
	}
}

func TestHandleOptimizationScenarioUsesDiagnosticPolicyScanThreshold(t *testing.T) {
	policy := analysis.DefaultDiagnosticPolicy()
	policy.Thresholds.LargeScanRows = 10
	config := DefaultOptimizationConfig()
	ctx := &AdvisorContext{AnalyzeContext: &AnalyzeContext{
		Language:           "en",
		OptimizationConfig: config,
		DiagnosticPolicy:   policy,
	}}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
	pt.TableAccess = &explain.ExplainTableAccess{RowsExaminedPerScan: 10}

	exploration := handleOptimizationScenario(ctx, pt, mockTableInfoWithColumnType("logs", "payload", "text"),
		[]*explain.Conjunct{mockConjunctEqOnColumn("payload")}, nil)
	if !hasIssueType(exploration.Issues, IssueNotSuitableForIndex) {
		t.Fatalf("issues=%+v, want policy boundary to allow index diagnostics", exploration.Issues)
	}

	pt.TableAccess.RowsExaminedPerScan = 9
	exploration = handleOptimizationScenario(ctx, pt, mockTableInfoWithColumnType("logs", "payload", "text"),
		[]*explain.Conjunct{mockConjunctEqOnColumn("payload")}, nil)
	if len(exploration.Issues) != 0 || len(ctx.CandidateReasons) != 1 || ctx.CandidateReasons[0].Code != "SCAN_BELOW_ROWS_THRESHOLD" {
		t.Fatalf("issues=%+v candidate reasons=%+v, want scan-threshold explanation", exploration.Issues, ctx.CandidateReasons)
	}
}

func TestHandleMissingIndexByNew_FullScanRaisesBlockedSeverityToCritical(t *testing.T) {
	ctx := &AdvisorContext{
		AnalyzeContext: &AnalyzeContext{
			Language:           "en",
			OptimizationConfig: DefaultOptimizationConfig(),
		},
	}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
	pt.TableAccess = &explain.ExplainTableAccess{
		AccessType:          "ALL",
		RowsExaminedPerScan: 1_000_000,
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
	if issues[0].Severity != analysis.SeverityCritical {
		t.Fatalf("expected severity %v, got %v", analysis.SeverityCritical, issues[0].Severity)
	}
}

func TestCriticalFullScanRowsUsesConfiguredDiagnosticPolicy(t *testing.T) {
	ctx := &AdvisorContext{AnalyzeContext: &AnalyzeContext{DiagnosticPolicy: analysis.DiagnosticPolicy{
		Thresholds: analysis.DiagnosticThresholds{LargeTableRows: 30, LargeScanRows: 20, LargeSortRows: 40},
	}}}
	if got := criticalFullScanRows(ctx); got != 30 {
		t.Fatalf("critical rows = %d, want 30", got)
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
