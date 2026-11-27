package postgresql

import (
	"context"
	"errors"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestAnalyzeStaticNeedsNoConnectionMetadataOrExplain(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	agent.connected = panicConnectedServices{}

	result, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM accounts")
	if err != nil {
		t.Fatalf("AnalyzeStatic: %v", err)
	}
	if result.Summary.Status != analysis.AnalysisStatusComplete || result.Context.Engine != analysis.EnginePostgreSQL {
		t.Fatalf("result summary=%#v", result)
	}
	if len(result.Issues) != 2 || migrationIssueByRule(result, "PG.SELECT_WITHOUT_WHERE") == nil {
		t.Fatalf("issues=%#v", result.Issues)
	}
	issue := migrationIssueByRule(result, "PG.SELECT_STAR")
	if issue == nil {
		t.Fatal("SELECT_STAR missing")
	}
	if issue.Rule != "PG.SELECT_STAR" || issue.Source != analysis.IssueSourceAST || issue.Type != "SELECT_STAR" || issue.Clause != "SELECT" {
		t.Fatalf("issue semantic fields=%#v", issue)
	}
	if issue.Location == nil || issue.Location.StartOffset != 7 || issue.Location.Line != 1 || issue.Location.Column != 8 {
		t.Fatalf("issue location=%#v", issue.Location)
	}
	if issue.Description.Text != "Avoid selecting every column when only a subset is needed." {
		t.Fatalf("default message=%q", issue.Description.Text)
	}
	if result.Assessment.NativePlan != nil || len(result.Assessment.Evaluations) != 0 {
		t.Fatalf("static result leaked connected fields: %#v", result)
	}
	assertStaticUncollectedTables(t, result)
}

func TestAnalyzeStaticSelectStarNegativeAndBoundaryCases(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name       string
		sql        string
		wantIssues int
	}{
		{name: "explicit columns", sql: "SELECT id, name FROM accounts", wantIssues: 1},
		{name: "aggregate star", sql: "SELECT count(*) FROM accounts", wantIssues: 1},
		{name: "qualified star", sql: "SELECT a.* FROM accounts a", wantIssues: 2},
		{name: "returning star", sql: "UPDATE accounts SET active = true WHERE id = 1 RETURNING *", wantIssues: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, analyzeErr := agent.AnalyzeStatic(context.Background(), tt.sql)
			if analyzeErr != nil {
				t.Fatal(analyzeErr)
			}
			stars := 0
			for _, issue := range result.Issues {
				if issue.Rule == "PG.SELECT_STAR" {
					stars++
				} else if issue.Rule != "PG.SELECT_WITHOUT_WHERE" {
					t.Fatalf("unexpected rule %s", issue.Rule)
				}
			}
			wantStars := 0
			if tt.name == "qualified star" || tt.name == "returning star" {
				wantStars = 1
			}
			if stars != wantStars {
				t.Fatalf("SELECT_STAR count=%d want=%d", stars, wantStars)
			}
			if len(result.Issues) != tt.wantIssues {
				t.Fatalf("issues=%#v", result.Issues)
			}
		})
	}
}

func TestAnalyzeStaticMapsStableFatalErrorsAndNeverExplainsParamRef(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	guard := &countingConnectedServices{}
	agent.connected = guard

	tests := []struct {
		name string
		sql  string
		code analysis.ErrorCode
	}{
		{name: "param", sql: "SELECT * FROM accounts WHERE id = $1", code: analysis.ErrUnsupportedParameterizedSQL},
		{name: "multiple", sql: "SELECT 1; SELECT 2", code: analysis.ErrParseError},
		{name: "unsupported", sql: "VACUUM accounts", code: analysis.ErrUnsupportedSQLShape},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, analyzeErr := agent.AnalyzeStatic(context.Background(), tt.sql)
			if result == nil || result.Execution == nil || result.Execution.Status != "FAILED" || result.Execution.ReportStatus != "NOT_AVAILABLE" || result.ValidateResult() != nil || result.ValidateReferences() == nil {
				t.Fatalf("result=%#v", result)
			}
			var structured *analysis.AnalysisError
			if !errors.As(analyzeErr, &structured) || structured.Code != tt.code || structured.Stage != analysis.StageParse {
				t.Fatalf("error=%T %#v", analyzeErr, analyzeErr)
			}
		})
	}
	if guard.metadataCalls != 0 || guard.explainCalls != 0 {
		t.Fatalf("static analysis touched connected services: %#v", guard)
	}
}

func TestExplainRejectsParamRefBeforeRequiringConnection(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	result, explainErr := agent.Explain(context.Background(), "SELECT * FROM accounts WHERE id = $1")
	if result == nil || result.Execution == nil || result.Execution.Status != "FAILED" || result.Execution.ReportStatus != "NOT_AVAILABLE" || result.Execution.Validate() != nil || result.ValidateEvidence() == nil {
		t.Fatalf("result=%#v", result)
	}
	var structured *analysis.AnalysisError
	if !errors.As(explainErr, &structured) || structured.Code != analysis.ErrUnsupportedParameterizedSQL || structured.Stage != analysis.StageParse {
		t.Fatalf("error=%T %#v", explainErr, explainErr)
	}
}

type panicConnectedServices struct{}

func (panicConnectedServices) metadata(context.Context) { panic("static analysis requested metadata") }
func (panicConnectedServices) explain(context.Context)  { panic("static analysis requested EXPLAIN") }

type countingConnectedServices struct {
	metadataCalls int
	explainCalls  int
}

func (services *countingConnectedServices) metadata(context.Context) { services.metadataCalls++ }
func (services *countingConnectedServices) explain(context.Context)  { services.explainCalls++ }

func assertStaticUncollectedTables(t *testing.T, report *analysis.AnalyzeResult) {
	t.Helper()
	for _, table := range report.Tables {
		if table.Structure.Status != "NOT_COLLECTED" || table.Statistics.Status != "NOT_COLLECTED" || len(table.References) != 0 || len(table.Structure.Columns) != 0 || len(table.Structure.Indexes) != 0 || table.Statistics.EstimatedRows.Value != nil {
			t.Fatalf("static syntax identity fabricated catalog evidence: %+v", table)
		}
	}
}

func migrationIssueByRule(result *analysis.AnalyzeResult, rule string) *analysis.Issue {
	for _, issue := range result.Issues {
		if issue.Rule == rule {
			return issue
		}
	}
	return nil
}
