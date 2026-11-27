package dynamic_test

import (
	"context"
	"os"
	"runtime/debug"
	"testing"

	sqlgunyu "github.com/mgtv-tech/sql-gunyu"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/mysqlfixture"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/testkit"
)

func TestAcceptance(t *testing.T) {
	cases, err := testkit.Load(testkit.Root(), "dynamic", os.Getenv("CASE"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range cases {
		for _, run := range s.Expectations["dynamic"] {
			t.Run(s.ID+"/"+run.ID, func(t *testing.T) {
				defer func() {
					if failure := recover(); failure != nil {
						t.Errorf("Dynamic panic for SQL %q: %v\n%s", s.Input.SQL, failure, debug.Stack())
					}
				}()
				if s.Input.Execution == "metadata" {
					runMetadata(t, s, run)
					return
				}
				if err := mysqlfixture.ValidateRules(run.Rules); err != nil {
					t.Fatal(err)
				}
				data, err := testkit.Resolve(testkit.Root(), s.Input)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("resolved dataset %s", data.Fingerprint)
				io := mysqlfixture.NewIO(t)
				mysqlfixture.ExpectEvidence(io, s, data, false)
				catalog, err := sqlgunyu.NewCatalog(sqlgunyu.WithDialects(sqlgunyu.DialectMySQL))
				if err != nil {
					t.Fatal(err)
				}
				ctx := db.NewDBContextForRequest(context.Background(), io.DB, s.Input.Database, relation.MustCanonicalizer(1), nil)
				ctx.SetLanguage(run.Language).SetLocaleCatalog(catalog)
				options := []optimizer.AnalyzeOption{optimizer.WithAnalyzeDefaultDatabase(s.Input.Database)}
				if len(run.Rules) > 0 {
					options = append(options, optimizer.WithAnalyzeRuleSet(&optimizer.RuleSet{Name: "fixture", Rules: run.Rules}))
				}
				result, analysisErr := optimizer.NewOptimizer().AnalyzeWithOptions(ctx, s.Input.SQL, options...)
				if err := io.Verify(); err != nil {
					t.Fatalf("I/O calls=%d: %v; analysis: %v", io.Calls(), err, analysisErr)
				}
				observed := testkit.Observation{Error: mysqlfixture.AnalysisError(analysisErr), Calls: io.Calls()}
				if result != nil {
					observed.Issues, err = mysqlfixture.InternalIssues(result.Issues)
					if err != nil {
						t.Fatal(err)
					}
				}
				if err := testkit.Check(s, "dynamic", run, observed); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func runMetadata(t *testing.T, s testkit.Scenario, run testkit.Run) {
	t.Helper()
	if err := mysqlfixture.ValidateRules(run.Rules); err != nil {
		t.Fatal(err)
	}
	evaluate := func() ([]*optimizer.Issue, error) {
		data, err := testkit.Resolve(testkit.Root(), s.Input)
		if err != nil {
			return nil, err
		}
		ctx, err := mysqlfixture.MetadataContext(s.Input.SQL, run.Language, s.Input.Database, data)
		if err != nil {
			return nil, err
		}
		return mysqlfixture.RunMetadataFamily(ctx, run.Rules[0])
	}
	first, err := evaluate()
	if err != nil {
		t.Fatal(err)
	}
	second, err := evaluate()
	if err != nil {
		t.Fatal(err)
	}
	if err := mysqlfixture.SameIssues(first, second); err != nil {
		t.Fatal(err)
	}
	if err := mysqlfixture.IssueContracts(first); err != nil {
		t.Fatal(err)
	}
	issues, err := mysqlfixture.InternalIssues(first)
	if err != nil {
		t.Fatal(err)
	}
	if err := testkit.Check(s, "dynamic", run, testkit.Observation{Issues: issues, Error: "none", Calls: 0}); err != nil {
		t.Fatal(err)
	}
}
