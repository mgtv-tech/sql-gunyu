package mysql

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"runtime/debug"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/mysqlfixture"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/testkit"
)

func TestAgentOfflineAcceptance(t *testing.T) {
	cases, err := testkit.Load(testkit.Root(), "analyze", os.Getenv("CASE"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range cases {
		for _, run := range s.Expectations["analyze"] {
			t.Run(s.ID+"/"+run.ID, func(t *testing.T) {
				defer func() {
					if failure := recover(); failure != nil {
						t.Errorf("Analyze panic for SQL %q: %v\n%s", s.Input.SQL, failure, debug.Stack())
					}
				}()
				if err := mysqlfixture.ValidateRules(run.Rules); err != nil {
					t.Fatal(err)
				}
				if err := mysqlfixture.ValidateRules(run.AgentRules); err != nil {
					t.Fatal(err)
				}
				data, err := testkit.Resolve(testkit.Root(), s.Input)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("resolved dataset %s", data.Fingerprint)
				io := mysqlfixture.NewIO(t)
				mysqlfixture.ExpectEvidence(io, s, data, true)
				catalog, err := buildLocaleCatalog(nil)
				if err != nil {
					t.Fatal(err)
				}
				agent := &Agent{opts: &agentOptions{language: run.AgentLanguage, schema: s.Input.Database}, db: io.DB, optimizer: optimizer.NewOptimizer(), catalog: catalog, defaultDatabase: s.Input.Database, canonicalizer: relation.MustCanonicalizer(1), canonicalizerSet: true}
				if run.AgentDatabase != nil {
					agent.opts.schema, agent.defaultDatabase = *run.AgentDatabase, *run.AgentDatabase
				}
				if len(run.AgentRules) > 0 {
					agent.opts.ruleSet = &optimizer.RuleSet{Name: "fixture-default", Rules: run.AgentRules}
				}
				agent.initializeServerVersion(context.Background())
				var options []RequestOption
				for _, database := range run.RequestDatabases {
					options = append(options, WithRequestDatabase(database))
				}
				options = append(options, analysis.WithDiagnosticDetails(run.DiagnosticDetails), analysis.WithOptimizationTrace(run.OptimizationTrace), analysis.WithExecutableRewrites(run.ExecutableRewrites))
				if run.Language != "" {
					options = append(options, WithRequestLanguage(run.Language))
				}
				if len(run.Rules) > 0 {
					options = append(options, WithRequestRuleSet(&optimizer.RuleSet{Name: "fixture", Rules: run.Rules}))
				}
				result, analysisErr := agent.Analyze(context.Background(), s.Input.SQL, options...)
				if result != nil && analysisErr != nil {
					if result.Execution == nil || result.Execution.Status == "COMPLETED" {
						t.Fatal("failed analysis claimed complete execution")
					}
					if err := result.ValidateResult(); err != nil {
						t.Fatal(err)
					}
				}
				if err := io.Verify(); err != nil {
					t.Fatalf("I/O calls=%d: %v; analysis: %v", io.Calls(), err, analysisErr)
				}
				observed := testkit.Observation{Error: acceptanceError(analysisErr), Calls: io.Calls()}
				if result != nil && (result.Execution == nil || result.Execution.ReportStatus == "AVAILABLE") {
					observed.Tables = mysqlfixture.PublicTables(result)
					if err := mysqlfixture.CheckPublicReferences(result); err != nil {
						t.Fatal(err)
					}
					observed.Candidates, observed.Recommendations, err = mysqlfixture.PublicProposals(result)
					if err != nil {
						t.Fatal(err)
					}
					observed.Issues, err = mysqlfixture.PublicIssues(result.Issues)
					if err != nil {
						t.Fatal(err)
					}
					observed.Wire, err = json.Marshal(result)
					if err != nil {
						t.Fatal(err)
					}
				}
				if err := testkit.Check(s, "analyze", run, observed); err != nil {
					t.Fatalf("%v\nerror=%v\nreport=%s", err, analysisErr, observed.Wire)
				}
			})
		}
	}
}

func acceptanceError(err error) string {
	if err == nil {
		return "none"
	}
	if errors.Is(err, ErrInvalidDatabaseName) {
		return "database.invalid"
	}
	if errors.Is(err, ErrDatabaseRequired) {
		return "database.required"
	}
	if errors.Is(err, ErrDatabaseSwitchFailed) {
		switch {
		case errors.Is(err, mysqlfixture.PermissionDenied):
			return "database_switch.permission"
		case errors.Is(err, context.Canceled):
			return "database_switch.canceled"
		case errors.Is(err, context.DeadlineExceeded):
			return "database_switch.deadline"
		}
	}
	var structured *analysis.AnalysisError
	if errors.As(err, &structured) && structured.Cause != nil {
		return mysqlfixture.AnalysisError(structured.Cause)
	}
	return mysqlfixture.AnalysisError(err)
}
