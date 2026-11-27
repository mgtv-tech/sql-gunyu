package postgresql

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
)

func TestAnalyzeRuntimePlanConsumesCallerJSONWithoutConnection(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	raw := []byte(`[{
		"Plan": {
			"Node Type": "Sort", "Plan Rows": 10000, "Actual Rows": 10000, "Actual Loops": 1,
			"Sort Method": "external merge", "Sort Space Type": "Disk", "Sort Space Used": 4096,
			"Plans": [{"Node Type":"Seq Scan","Schema":"public","Relation Name":"events","Plan Rows":100,"Actual Rows":5000,"Actual Loops":1}]
		}
	}]`)
	result, err := agent.AnalyzeRuntimePlan(context.Background(), raw, "17.10")
	if err != nil {
		t.Fatal(err)
	}
	if result.Context.Engine != analysis.EnginePostgreSQL || result.Context.EngineVersion != "17.10" || result.Context.Profile.ID != "postgresql/17/v1" || len(result.Context.Capabilities) == 0 || result.Assessment.NativePlan == nil {
		t.Fatalf("result=%#v", result)
	}
	if result.Assessment.NativePlan.Source != "PROVIDED_RUNTIME_PLAN" {
		t.Fatal("caller-provided plan was mislabeled as database execution")
	}
	if err := result.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, issue := range result.Issues {
		if issue.Rule == "PG.SORT_DISK_SPILL" {
			found = true
		}
	}
	if !found {
		t.Fatalf("runtime issue missing: %#v", result.Issues)
	}
}

func TestAnalyzeRuntimePlanUsesAgentDiagnosticPolicy(t *testing.T) {
	policy := analysis.DefaultDiagnosticPolicy()
	policy.Thresholds.LargeSortRows = 20
	agent, err := NewAnalysisAgent(context.Background(), "", WithAgentConfig(testAgentConfigWithDiagnosticPolicy(policy)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	raw := []byte(`[{"Plan":{"Node Type":"Sort","Plan Rows":20,"Actual Rows":20,"Actual Loops":1,"Sort Method":"external merge"}}]`)

	result, err := agent.AnalyzeRuntimePlan(context.Background(), raw, "17.10")
	if err != nil {
		t.Fatal(err)
	}
	issue := findAnalyzeDDLIssue(result.Issues, "PG.SORT_DISK_SPILL")
	if issue == nil || issue.Severity != analysis.SeverityError {
		t.Fatalf("runtime issues=%#v, want configured large spill severity Error", result.Issues)
	}
}

func TestAnalyzeRuntimePlanNilReceiverAndCancellation(t *testing.T) {
	var agent *AnalysisAgent
	result, err := agent.AnalyzeRuntimePlan(context.Background(), []byte(`[{"Plan":{"Node Type":"Result"}}]`), "17.10")
	var analysisErr *analysis.AnalysisError
	if result != nil || !errors.As(err, &analysisErr) || analysisErr.Code != analysis.ErrExplain || analysisErr.Stage != analysis.StageExplain {
		t.Fatalf("nil receiver: result=%#v err=%v", result, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err = agent.AnalyzeRuntimePlan(ctx, []byte(`not-json`), "17.10")
	if result != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: result=%#v err=%v", result, err)
	}
}

func TestAnalyzeRuntimePlanDefaultRegistrationPerLoopMathAndNoServices(t *testing.T) {
	// The store deliberately has no database. Any planning/catalog/EXPLAIN access
	// would fail; caller JSON must be sufficient even on a connected-shaped agent.
	agent := &AnalysisAgent{store: &pgdb.Store{}}
	raw := []byte(`[{"Plan":{"Node Type":"Append","Plans":[
  {"Node Type":"Index Scan","Schema":"public","Relation Name":"filtered","Actual Rows":10,"Actual Loops":10,"Rows Removed by Filter":100},
  {"Node Type":"Bitmap Heap Scan","Actual Loops":10,"Lossy Heap Blocks":1,"Rows Removed by Index Recheck":100},
  {"Node Type":"Sort","Actual Loops":1,"Sort Method":"external merge"},
  {"Node Type":"Hash","Actual Loops":1,"Hash Batches":2},
  {"Node Type":"Seq Scan","Schema":"public","Relation Name":"skewed","Plan Rows":100,"Actual Rows":1100,"Actual Loops":10},
  {"Node Type":"Nested Loop","Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Inner","Actual Rows":1000,"Actual Loops":10}]},
  {"Node Type":"Aggregate","Parent Relationship":"SubPlan","Actual Rows":1,"Actual Loops":100,"Actual Total Time":10}
 ]}}]`)
	before := append([]byte(nil), raw...)
	result, err := agent.AnalyzeRuntimePlan(context.Background(), raw, "16.6")
	if err != nil {
		t.Fatal(err)
	}
	wantRules := []string{"PG.CARDINALITY_MISESTIMATE", "PG.HASH_BATCH_SPILL", "PG.INEFFICIENT_INDEX_FILTER", "PG.LOSSY_BITMAP_RECHECK", "PG.NESTED_LOOP_REPEATED_SCAN", "PG.SORT_DISK_SPILL", "PG.SUBPLAN_HIGH_LOOPS"}
	var gotRules []string
	for _, issue := range result.Issues {
		gotRules = append(gotRules, issue.Rule)
		if issue.Source != analysis.IssueSourceExplain || issue.Severity != analysis.SeverityWarning || !strings.HasPrefix(issue.Clause, "PLAN:") || issue.Location != nil || len(issue.Suggestions) != 0 {
			t.Fatalf("issue=%+v", issue)
		}
		switch issue.Rule {
		case "PG.INEFFICIENT_INDEX_FILTER":
			if issue.Schema != "public" || issue.Table != "filtered" || !strings.Contains(issue.Description.Text, "1000 rows") {
				t.Fatalf("filter=%+v", issue)
			}
		case "PG.SUBPLAN_HIGH_LOOPS":
			if !strings.Contains(issue.Description.Text, "1000 ms") || !strings.Contains(issue.Description.Text, "not proof of correlation") {
				t.Fatalf("subplan=%+v", issue)
			}
		}
	}
	sort.Strings(gotRules)
	if !reflect.DeepEqual(gotRules, wantRules) {
		t.Fatalf("rules=%v, want %v", gotRules, wantRules)
	}
	if result.Summary.Status != analysis.AnalysisStatusComplete || result.Context.SQL != "" || len(result.Assessment.Evaluations) != 0 || len(result.Tables) != 0 {
		t.Fatalf("result=%+v", result)
	}
	if string(raw) != string(before) {
		t.Fatal("input JSON mutated")
	}
	first, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		repeated, err := agent.AnalyzeRuntimePlan(context.Background(), raw, "16.6")
		if err != nil {
			t.Fatal(err)
		}
		next, err := json.Marshal(repeated)
		if err != nil {
			t.Fatal(err)
		}
		if string(next) != string(first) {
			t.Fatal("public result is nondeterministic")
		}
	}
}

func TestAnalyzeRuntimePlanPartialFieldsAndStableDedup(t *testing.T) {
	agent := &AnalysisAgent{}
	tests := []struct {
		name, raw string
		wantCount int
		partial   bool
	}{
		{"estimate-only", `[{"Plan":{"Node Type":"Sort","Plan Rows":10}}]`, 0, false},
		{"unexecuted", `[{"Plan":{"Node Type":"Sort","Actual Loops":0,"Sort Method":"external merge"}}]`, 0, false},
		{"malformed loops", `[{"Plan":{"Node Type":"Sort","Actual Loops":"1","Sort Method":"external merge"}}]`, 0, false},
		{"null loops", `[{"Plan":{"Node Type":"Sort","Actual Loops":null,"Sort Method":"external merge"}}]`, 0, false},
		{"missing estimate not zero", `[{"Plan":{"Node Type":"Index Scan","Actual Rows":10000,"Actual Loops":1}}]`, 0, false},
		{"malformed actual rows", `[{"Plan":{"Node Type":"Index Scan","Plan Rows":1,"Actual Rows":"10000","Actual Loops":1}}]`, 0, false},
		{"malformed unrelated field", `[{"Plan":{"Node Type":"Sort","Actual Rows":null,"Actual Loops":1,"Sort Method":"external merge"}}]`, 1, false},
		{"unknown parent", `[{"Plan":{"Node Type":"Extension Node","Plans":[{"Node Type":"Sort","Actual Loops":1,"Sort Method":"external merge"}]}}]`, 1, true},
		{"duplicate spill nodes", `[{"Plan":{"Node Type":"Sort","Actual Loops":1,"Sort Method":"external merge","Plans":[{"Node Type":"Sort","Actual Loops":1,"Sort Method":"external sort"}]}}]`, 2, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := agent.AnalyzeRuntimePlan(context.Background(), []byte(tt.raw), "17.10")
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Issues) != tt.wantCount || (result.Summary.Status == analysis.AnalysisStatusPartial) != tt.partial {
				t.Fatalf("result=%+v", result)
			}
			if tt.partial && (len(result.Assessment.Limitations) != 1 || result.Assessment.Limitations[0].Code != string(analysis.DiagnosticUnknownPlanNode)) {
				t.Fatalf("unsupported=%+v", result.Assessment.Limitations)
			}
		})
	}
}

func TestAnalyzeRuntimePlanRequestLanguageAndVersionFallback(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "", WithLanguage("zh-CN"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.server.Raw = "16.6"
	raw := []byte(`[{"Plan":{"Node Type":"Sort","Actual Loops":1,"Sort Method":"external merge"}}]`)
	zh, err := agent.AnalyzeRuntimePlan(context.Background(), raw, "")
	if err != nil {
		t.Fatal(err)
	}
	en, err := agent.AnalyzeRuntimePlan(context.Background(), raw, "17.10", analysis.WithLanguage("en"))
	if err != nil {
		t.Fatal(err)
	}
	if len(zh.Issues) != 1 || len(en.Issues) != 1 || zh.Issues[0].Description.Text == en.Issues[0].Description.Text || !strings.Contains(en.Issues[0].Description.Text, "external sort") {
		t.Fatalf("language zh=%+v en=%+v", zh.Issues, en.Issues)
	}
	if zh.Context.EngineVersion != "16.6" || zh.Assessment.NativePlan.EngineVersion != "16.6" || en.Context.EngineVersion != "17.10" || en.Assessment.NativePlan.EngineVersion != "17.10" {
		t.Fatalf("version fallback zh=%+v en=%+v", zh, en)
	}
}

func TestOrdinaryAnalyzeRejectsCallerExplainAnalyzeBeforeServices(t *testing.T) {
	agent := &AnalysisAgent{store: &pgdb.Store{}}
	statement := "EXPLAIN ANALYZE DELETE FROM events"
	_, err := agent.Analyze(context.Background(), statement)
	var analysisErr *analysis.AnalysisError
	if !errors.As(err, &analysisErr) || analysisErr.Stage != analysis.StageParse {
		t.Fatalf("Analyze error=%v", err)
	}
	_, err = agent.NativeExplain(context.Background(), statement)
	if !errors.As(err, &analysisErr) || analysisErr.Stage != analysis.StageParse {
		t.Fatalf("NativeExplain error=%v", err)
	}
}

func TestAnalyzeRuntimePlanReturnsStructuredDecodeError(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	for _, raw := range []string{"not-json", "", "[]", "[null]", `[{"Plan":null}]`, `[{"Plan":{"Node Type":"Result"}},{"Plan":{"Node Type":"Result"}}]`} {
		result, err := agent.AnalyzeRuntimePlan(context.Background(), []byte(raw), "17.10")
		var analysisErr *analysis.AnalysisError
		if result != nil || !errors.As(err, &analysisErr) || analysisErr.Code != analysis.ErrExplain || analysisErr.Stage != analysis.StageExplain || analysisErr.Engine != analysis.EnginePostgreSQL || analysisErr.Cause == nil {
			t.Fatalf("input=%q result=%#v error=%#v", raw, result, err)
		}
	}
}
