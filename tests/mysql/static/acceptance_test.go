package static_test

import (
	"os"
	"testing"

	sqlgunyu "github.com/mgtv-tech/sql-gunyu"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/mysqlfixture"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/testkit"
)

func TestAcceptance(t *testing.T) {
	cases, err := testkit.Load(testkit.Root(), "static", os.Getenv("CASE"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range cases {
		for _, run := range s.Expectations["static"] {
			t.Run(s.ID+"/"+run.ID, func(t *testing.T) {
				if err := mysqlfixture.ValidateRules(run.Rules); err != nil {
					t.Fatal(err)
				}
				catalog, err := sqlgunyu.NewCatalog(sqlgunyu.WithDialects(sqlgunyu.DialectMySQL))
				if err != nil {
					t.Fatal(err)
				}
				opt := optimizer.NewOptimizer()
				if len(s.Input.ForbiddenFunctions) > 0 {
					policy := optimizer.DefaultRulePolicy()
					policy.ForbiddenFunctions = append([]string(nil), s.Input.ForbiddenFunctions...)
					opt = optimizer.NewOptimizerWithPolicies(*policy, *optimizer.DefaultOptimizationConfig(), analysis.DefaultDiagnosticPolicy())
				}
				options := []optimizer.AnalyzeOption{optimizer.WithAnalyzeCatalog(catalog), optimizer.WithAnalyzeDefaultDatabase(s.Input.Database)}
				if len(run.Rules) > 0 {
					options = append(options, optimizer.WithAnalyzeRuleSet(&optimizer.RuleSet{Name: "fixture", Rules: run.Rules}))
				}
				first, firstErr := opt.AnalyzeStatic(s.Input.SQL, run.Language, options...)
				second, secondErr := opt.AnalyzeStatic(s.Input.SQL, run.Language, options...)
				if (firstErr == nil) != (secondErr == nil) {
					t.Fatalf("static error is not deterministic: %v vs %v", firstErr, secondErr)
				}
				observation := testkit.Observation{Error: "none", Calls: 0}
				if firstErr != nil {
					observation.Error = "parse"
				} else {
					if first.NativeExplain != nil || first.WhatIf != nil || second.NativeExplain != nil || second.WhatIf != nil {
						t.Fatal("static analysis returned connected evidence")
					}
					if err := mysqlfixture.SameIssues(first.Issues, second.Issues); err != nil {
						t.Fatal(err)
					}
					if err := mysqlfixture.IssueContracts(first.Issues); err != nil {
						t.Fatal(err)
					}
					observation.Issues, err = mysqlfixture.InternalIssues(first.Issues)
					if err != nil {
						t.Fatal(err)
					}
				}
				if err := testkit.Check(s, "static", run, observation); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}
