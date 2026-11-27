package postgresql

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestPublicAnalysisEntrypointsProduceVersionedReports(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}
	for _, tc := range []struct {
		name, mode, sql string
		run             func(context.Context, string, ...analysis.RequestOption) (*analysis.AnalyzeResult, error)
	}{
		{"static", "STATIC", "SELECT * FROM accounts", agent.AnalyzeStatic},
		{"ddl", "DDL", "DROP TABLE accounts", agent.AnalyzeDDL},
		{"ddl_batch", "DDL_BATCH", "BEGIN; DROP TABLE accounts;", agent.AnalyzeDDLBatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, err := tc.run(context.Background(), tc.sql, analysis.WithLanguage("en"), analysis.WithDiagnosticDetails(true))
			if err != nil {
				t.Fatal(err)
			}
			if report.SchemaVersion != analysis.ReportSchemaVersion || report.Context.Mode != tc.mode || report.Context.SQL != tc.sql || report.Context.Engine != analysis.EnginePostgreSQL || report.Diagnostics == nil {
				t.Fatalf("invalid report context: %+v", report.Context)
			}
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if report.Assessment.NativePlan != nil || len(report.Assessment.Evaluations) != 0 {
				t.Fatal("offline report invented plan evidence")
			}
			encoded, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			var restored analysis.AnalyzeResult
			if err := json.Unmarshal(encoded, &restored); err != nil {
				t.Fatal(err)
			}
			localized := agent.RenderResult(&restored, "zh-CN")
			if localized.Context.Language != "zh-CN" || restored.Context.Language != "en" || localized.Issues[0].Description.Text == restored.Issues[0].Description.Text {
				t.Fatal("persisted messages did not render independently")
			}
			if localized.Issues[0].Title.Text != agent.RenderMessage(&localized.Issues[0].Title.Ref, "zh-CN") || localized.Issues[0].Title.Text == restored.Issues[0].Title.Text {
				t.Fatal("structured title was not re-rendered")
			}
			if err := localized.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReportAdapterRetainsFactsWithoutReleasingUnrecordedSQL(t *testing.T) {
	ref := &analysis.MessageRef{ID: "PGAdapterFixture", Default: "Review the candidate"}
	facts := &analysis.Result{Engine: analysis.EnginePostgreSQL, Language: "en", Status: analysis.AnalysisStatusComplete,
		TablesAnalyzed: []analysis.RelationRef{{Schema: "public", Relation: "items"}},
		Issues: []*analysis.Issue{{Rule: "PG.TEST", Type: "TEST", Schema: "public", Table: "items", DescriptionRef: ref,
			Suggestions: []*analysis.Suggestion{{ID: "candidate", SummaryRef: ref, Summary: ref.Default, Action: &analysis.Action{Type: analysis.ActionSQL, SQL: "CREATE INDEX idx_items_id ON items(id)"}}},
		}},
		NativeExplain: &analysis.NativeExplainSummary{RootNodeType: "Seq Scan"},
	}
	report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if report.Assessment.NativePlan == nil || report.Assessment.NativePlan.Summary.RootNodeType != "Seq Scan" || report.Issues[0].Targets[0].BindingStatus != "BOUND" {
		t.Fatal("native evidence or table binding was lost")
	}
	if len(report.Recommendations) != 1 || report.Assessment.Candidates[0].Disposition != "ADVISORY_ONLY" || report.Issues[0].Suggestions[0].Action != nil {
		t.Fatal("unrecorded action must remain advisory")
	}
	if facts.Issues[0].Suggestions[0].Action == nil {
		t.Fatal("report projection mutated engine facts")
	}
}
