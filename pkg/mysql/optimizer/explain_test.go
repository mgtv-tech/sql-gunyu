package optimizer

import (
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
)

func TestAnalyzeExplainRowsLowFiltered(t *testing.T) {
	ctx := &db.DBContext{Language: "en"}
	rows := []ExplainRow{
		{
			keys:     []string{""},
			Rows:     ExplainInt64{RawValue: 200000},
			Filtered: 19,
		},
	}

	rows = analyzeExplainRows(ctx, rows, nil)
	if len(rows) != 1 {
		t.Fatalf("expected 1 row, got %d", len(rows))
	}
	if len(rows[0].Rows.Results) != 2 {
		t.Fatalf("expected 2 row results, got %d", len(rows[0].Rows.Results))
	}
}

func TestAnalyzeExplainRowsCustomThresholds(t *testing.T) {
	ctx := &db.DBContext{Language: "en"}
	rows := []ExplainRow{
		{
			keys:     []string{""},
			Rows:     ExplainInt64{RawValue: 200000},
			Filtered: 19,
		},
	}
	cfg := &OptimizeConfig{
		ExplainThresholds: &ExplainThresholdConfig{
			RowsMax:        300000,
			FilterMaxRows:  300000,
			FilterMinRatio: 15,
		},
	}

	rows = analyzeExplainRows(ctx, rows, cfg)
	if len(rows) != 1 {
		t.Fatalf("expected 1 row, got %d", len(rows))
	}
	if len(rows[0].Rows.Results) != 0 {
		t.Fatalf("expected 0 row results, got %d", len(rows[0].Rows.Results))
	}
}

func TestResolveExplainThresholdsFallback(t *testing.T) {
	cfg := &OptimizeConfig{
		ExplainThresholds: &ExplainThresholdConfig{
			RowsMax:        0,
			FilterMaxRows:  -1,
			FilterMinRatio: 120,
		},
	}

	thresholds := resolveExplainThresholds(cfg)
	if thresholds.RowsMax != 100000 {
		t.Fatalf("expected default RowsMax 100000, got %d", thresholds.RowsMax)
	}
	if thresholds.FilterMaxRows != 100000 {
		t.Fatalf("expected default FilterMaxRows 100000, got %d", thresholds.FilterMaxRows)
	}
	if thresholds.FilterMinRatio != 20 {
		t.Fatalf("expected default FilterMinRatio 20, got %v", thresholds.FilterMinRatio)
	}
}

func TestExplainRowsToIssues(t *testing.T) {
	rows := []ExplainRow{
		{
			ID:        1,
			TableName: "users",
			AccessType: ExplainString{
				RawValue: "ALL",
				Results: []*ExplainRuleResult{{
					Msg:   "full scan",
					Level: ExplainRuleLevelError,
				}},
			},
			Extra: ExplainString{
				RawValue: "Using filesort",
				Results: []*ExplainRuleResult{{
					Msg:   "filesort",
					Level: ExplainRuleLevelError,
				}},
			},
			Rows: ExplainInt64{
				RawValue: 200000,
				Results: []*ExplainRuleResult{{
					Msg:   "too many rows",
					Level: ExplainRuleLevelWarn,
				}},
			},
		},
	}

	issues := explainRowsToIssues(rows)
	if !hasIssue(issues, IssueFullTableScan) {
		t.Fatalf("expected issue type %s", IssueFullTableScan)
	}
	if !hasIssue(issues, IssueFilesort) {
		t.Fatalf("expected issue type %s", IssueFilesort)
	}
	if !hasIssue(issues, IssueExplainRowsTooMany) {
		t.Fatalf("expected issue type %s", IssueExplainRowsTooMany)
	}
}
