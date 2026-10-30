package mysql

import (
	"context"
	"strings"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
	"git.imgo.tv/ft/sql-gunyu/tests/mysql/mysqlfixture"
	"git.imgo.tv/ft/sql-gunyu/tests/mysql/testkit"
	"github.com/DATA-DOG/go-sqlmock"
)

func TestAgentDiagnosesPredicatesNotCandidateDesigns(t *testing.T) {
	cases, err := testkit.Load(testkit.Root(), "analyze", "statistics.sampled.mysql8_0_45")
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 1 {
		t.Fatalf("expected one shared dataset, got %d", len(cases))
	}
	for _, tc := range []struct {
		name, sql string
		missing   bool
	}{
		{"missing_path", "SELECT * FROM users WHERE city = 'North' OR city = 'South'", true},
		{"covered_path", "SELECT * FROM users WHERE (city = 'North' OR city = 'South') AND (id = 1 OR id = 2)", false},
	} {
		for _, lang := range []string{"en", "zh-CN"} {
			t.Run(tc.name+"/"+lang, func(t *testing.T) {
				scenario := cases[0]
				scenario.Input.SQL = tc.sql
				data, err := testkit.Resolve(testkit.Root(), scenario.Input)
				if err != nil {
					t.Fatal(err)
				}
				io := mysqlfixture.NewIO(t)
				mysqlfixture.ExpectEvidence(io, scenario, data, true)
				// Each additional DNF conjunct records its own quick-cost inputs.
				extra := 1
				if !tc.missing {
					extra = 3
				}
				for i := 0; i < extra; i++ {
					io.Mock.ExpectQuery("SELECT cost_name, cost_value, default_value FROM mysql.server_cost").WillReturnRows(sqlmock.NewRows([]string{"cost_name", "cost_value", "default_value"}))
					io.Mock.ExpectQuery("SELECT engine_name, cost_name, cost_value, default_value FROM mysql.engine_cost WHERE engine_name IN ('default', 'InnoDB') ORDER BY engine_name DESC").WillReturnRows(sqlmock.NewRows([]string{"engine_name", "cost_name", "cost_value", "default_value"}))
				}
				catalog, err := buildLocaleCatalog(nil)
				if err != nil {
					t.Fatal(err)
				}
				agent := &Agent{opts: &agentOptions{language: "en", schema: "fixture"}, db: io.DB, optimizer: optimizer.NewOptimizer(), catalog: catalog,
					defaultDatabase: "fixture", canonicalizer: relation.MustCanonicalizer(1), canonicalizerSet: true}
				agent.initializeServerVersion(context.Background())
				r, err := agent.Analyze(context.Background(), tc.sql, WithRequestLanguage(lang), WithRequestRuleSet(&optimizer.RuleSet{Name: "test", Rules: []string{"table_index"}}))
				if err != nil {
					t.Fatal(err)
				}
				if err := io.Verify(); err != nil {
					t.Fatal(err)
				}
				if err := r.ValidateReferences(); err != nil {
					t.Fatal(err)
				}
				if r.SchemaVersion != analysis.ReportSchemaVersion || len(r.Assessment.Candidates) == 0 {
					t.Fatal("report contract or candidate exploration was lost")
				}
				if tc.missing {
					if len(r.Issues) != 1 || !strings.Contains(r.Issues[0].Title.Text, "city") {
						t.Fatalf("expected one column-specific diagnosis: %+v", r.Issues)
					}
					for _, c := range r.Assessment.Candidates {
						if len(c.IssueIDs) != 1 || c.IssueIDs[0] != r.Issues[0].ID {
							t.Fatal("candidate is detached from the source diagnosis")
						}
					}
				} else {
					if len(r.Issues) != 0 || r.Summary.IssueCount != 0 {
						t.Fatal("existing coverage exploration invented a missing-index problem")
					}
					for _, c := range r.Assessment.Candidates {
						if len(c.IssueIDs) != 0 {
							t.Fatal("opportunity references an invented problem")
						}
					}
				}
			})
		}
	}
}
