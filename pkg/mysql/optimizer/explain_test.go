package optimizer

import (
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"github.com/DATA-DOG/go-sqlmock"
)

func TestParseExplainRowsHandlesNullableID(t *testing.T) {
	tests := []struct {
		name    string
		id      any
		wantID  int
		wantErr bool
	}{
		{name: "null id", id: nil, wantID: 0},
		{name: "numeric id", id: int64(2), wantID: 2},
		{name: "invalid id", id: "not-a-number", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sqlDB, mock, err := sqlmock.New()
			if err != nil {
				t.Fatalf("create sqlmock: %v", err)
			}
			t.Cleanup(func() { _ = sqlDB.Close() })

			mock.ExpectQuery("EXPLAIN test").WillReturnRows(sqlmock.NewRows([]string{
				"id", "select_type", "table", "partitions", "type", "possible_keys",
				"key", "key_len", "ref", "rows", "filtered", "Extra",
			}).AddRow(
				tt.id, "PRIMARY", "orders", nil, "ALL", nil,
				nil, nil, nil, 2048, 100, "Using where",
			))

			resRows, err := sqlDB.Query("EXPLAIN test")
			if err != nil {
				t.Fatalf("query mock rows: %v", err)
			}
			defer resRows.Close()

			rows, err := parseExplainRows(&db.DBContext{Language: "en"}, resRows, nil)
			if tt.wantErr {
				if err == nil {
					t.Fatal("parseExplainRows() error = nil, want scan error")
				}
			} else {
				if err != nil {
					t.Fatalf("parseExplainRows() error = %v", err)
				}
				if len(rows) != 1 || rows[0].ID != tt.wantID {
					t.Fatalf("parseExplainRows() rows = %+v, want one row with ID %d", rows, tt.wantID)
				}
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatalf("sqlmock expectations: %v", err)
			}
		})
	}
}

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
