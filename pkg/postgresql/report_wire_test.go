package postgresql

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestPublicReportWire(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}
	for _, lang := range []string{"en", "zh", "unsupported-language"} {
		t.Run(lang, func(t *testing.T) {
			report, err := agent.AnalyzeStatic(context.Background(), `SELECT * FROM fixture.items`, analysis.WithLanguage(lang))
			if err != nil {
				t.Fatal(err)
			}
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if len(report.Issues) == 0 {
				t.Fatal("missing SELECT_STAR finding")
			}
			raw, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			var wire struct{ Issues []struct{ Severity string } }
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			for i, issue := range report.Issues {
				if wire.Issues[i].Severity != issue.Severity.String() {
					t.Fatalf("severity wire=%q want=%q", wire.Issues[i].Severity, issue.Severity.String())
				}
			}
			var restored analysis.AnalyzeResult
			if err := json.Unmarshal(raw, &restored); err != nil {
				t.Fatal(err)
			}
			if err := restored.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if len(restored.Assessment.Evaluations) != 0 || restored.Assessment.NativePlan != nil {
				t.Fatal("static analysis fabricated connected index opportunity")
			}
			for _, candidate := range restored.Assessment.Candidates {
				for _, action := range candidate.Actions {
					if action.Kind == "INDEX" {
						t.Fatal("static analysis fabricated index design")
					}
				}
			}
			for _, issue := range restored.Issues {
				for _, suggestion := range issue.Suggestions {
					if suggestion.Action != nil {
						t.Fatal("static analysis exposed executable action")
					}
				}
			}
		})
	}
}

func TestExplainDatabaseWire(t *testing.T) {
	for _, database := range []string{"", "request_database"} {
		t.Run(database, func(t *testing.T) {
			// PostgreSQL exposes the shared ExplainResult DTO. This checks its
			// wire contract, independently of connection/database selection.
			result := analysis.ExplainResult{SQL: "SELECT 1", Engine: analysis.EnginePostgreSQL, Database: database}
			payload, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(payload, &wire); err != nil {
				t.Fatal(err)
			}
			value, exists := wire["database"]
			if exists != (database != "") {
				t.Fatalf("database presence=%v for %q: %s", exists, database, payload)
			}
			if exists && string(value) != `"request_database"` {
				t.Fatalf("database identity=%s", value)
			}
			var restored analysis.ExplainResult
			if err := json.Unmarshal(payload, &restored); err != nil || restored.Database != database || restored.SQL != result.SQL {
				t.Fatalf("round trip=%+v error=%v", restored, err)
			}
		})
	}
}
