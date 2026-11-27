package optimizer

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

func runtimeRulesForTest() []Rule {
	return []Rule{
		NewInefficientIndexFilterRule(), NewLossyBitmapRecheckRule(), NewSortDiskSpillRule(), NewHashBatchSpillRule(), NewCardinalityMisestimateRule(), NewNestedLoopRepeatedScanRule(), NewSubplanHighLoopsRule(),
	}
}

func TestRuntimeRulesReviewedFixtures(t *testing.T) {
	// Synthetic, reviewed PG16/17 node shapes. No SQL is executed. Counts on
	// repeated nodes are averages per loop; temp blocks are inclusive totals.
	tests := []struct {
		name      string
		rule      Rule
		positive  string
		negatives []string
	}{
		{"index filter", NewInefficientIndexFilterRule(),
			`{"Node Type":"Index Scan","Actual Rows":10,"Actual Loops":10,"Rows Removed by Filter":100,"Filter":"active"}`,
			[]string{
				`{"Node Type":"Index Scan","Actual Rows":10,"Actual Loops":1,"Rows Removed by Filter":100}`,
				`{"Node Type":"Index Scan","Actual Rows":101,"Actual Loops":1,"Rows Removed by Filter":899}`,
				`{"Node Type":"Seq Scan","Actual Rows":0,"Actual Loops":1,"Rows Removed by Filter":10000}`,
				`{"Node Type":"Index Scan","Actual Rows":0,"Actual Loops":0,"Rows Removed by Filter":10000}`,
				`{"Node Type":"Index Scan","Actual Rows":null,"Actual Loops":1,"Rows Removed by Filter":10000}`,
			}},
		{"bitmap recheck", NewLossyBitmapRecheckRule(),
			`{"Node Type":"Bitmap Heap Scan","Actual Rows":1,"Actual Loops":10,"Lossy Heap Blocks":1,"Rows Removed by Index Recheck":100}`,
			[]string{
				`{"Node Type":"Bitmap Heap Scan","Actual Loops":1,"Lossy Heap Blocks":100,"Rows Removed by Index Recheck":999}`,
				`{"Node Type":"Bitmap Heap Scan","Actual Loops":10,"Lossy Heap Blocks":0,"Rows Removed by Index Recheck":1000}`,
				`{"Node Type":"Bitmap Heap Scan","Actual Loops":1,"Lossy Heap Blocks":100}`,
				`{"Node Type":"Bitmap Heap Scan","Actual Loops":1,"Rows Removed by Index Recheck":10000}`,
			}},
		{"sort spill", NewSortDiskSpillRule(),
			`{"Node Type":"Sort","Actual Loops":1,"Sort Method":"external merge","Sort Space Type":"Disk","Sort Space Used":128}`,
			[]string{
				`{"Node Type":"Sort","Actual Loops":1,"Sort Method":"quicksort","Sort Space Type":"Memory","Sort Space Used":128}`,
				`{"Node Type":"Sort","Actual Loops":1,"Temp Written Blocks":1000}`,
				`{"Node Type":"Sort","Actual Loops":0,"Sort Method":"external merge"}`,
				`{"Node Type":"Sort","Actual Loops":1,"Sort Space Type":"Disk","Sort Space Used":0}`,
			}},
		{"hash spill", NewHashBatchSpillRule(),
			`{"Node Type":"Hash","Actual Loops":1,"Hash Batches":2,"Original Hash Batches":1}`,
			[]string{
				`{"Node Type":"Hash","Actual Loops":1,"Hash Batches":1,"Temp Written Blocks":100}`,
				`{"Node Type":"Hash","Actual Loops":1,"Original Hash Batches":16}`,
				`{"Node Type":"Hash Join","Actual Loops":1,"Temp Written Blocks":100}`,
				`{"Node Type":"Aggregate","Strategy":"Sorted","Actual Loops":1,"Disk Usage":100}`,
				`{"Node Type":"Hash","Actual Loops":1,"Hash Batches":"16"}`,
			}},
		{"cardinality", NewCardinalityMisestimateRule(),
			`{"Node Type":"Seq Scan","Plan Rows":100,"Actual Rows":1100,"Actual Loops":10}`,
			[]string{
				`{"Node Type":"Seq Scan","Plan Rows":100,"Actual Rows":100,"Actual Loops":1000}`,
				`{"Node Type":"Seq Scan","Plan Rows":1,"Actual Rows":10,"Actual Loops":1}`,
				`{"Node Type":"Seq Scan","Plan Rows":100,"Actual Rows":999,"Actual Loops":1}`,
				`{"Node Type":"Seq Scan","Actual Rows":10000,"Actual Loops":1}`,
				`{"Node Type":"Seq Scan","Plan Rows":10000,"Actual Rows":0,"Actual Loops":0}`,
				`{"Node Type":"Limit","Plans":[{"Node Type":"Seq Scan","Plan Rows":10000,"Actual Rows":1,"Actual Loops":1}]}`,
				`{"Node Type":"Nested Loop","Join Type":"Semi","Plans":[{"Node Type":"Seq Scan","Plan Rows":10000,"Actual Rows":1,"Actual Loops":100}]}`,
				`{"Node Type":"Hash Join","Inner Unique":true,"Plans":[{"Node Type":"Seq Scan","Plan Rows":10000,"Actual Rows":1,"Actual Loops":100}]}`,
				`{"Node Type":"Result","Plans":[{"Node Type":"Seq Scan","Parent Relationship":"SubPlan","Plan Rows":10000,"Actual Rows":1,"Actual Loops":100}]}`,
				`{"Node Type":"Bitmap Index Scan","Plan Rows":10000,"Actual Rows":0,"Actual Loops":1}`,
			}},
		{"nested repeated scan", NewNestedLoopRepeatedScanRule(),
			`{"Node Type":"Nested Loop","Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Actual Rows":10,"Actual Loops":1},{"Node Type":"Seq Scan","Parent Relationship":"Inner","Actual Rows":1,"Rows Removed by Filter":999,"Actual Loops":10}]}`,
			[]string{
				`{"Node Type":"Nested Loop","Plans":[{"Node Type":"Index Scan","Parent Relationship":"Inner","Actual Rows":1,"Actual Loops":100000}]}`,
				`{"Node Type":"Nested Loop","Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Inner","Actual Rows":1000,"Actual Loops":9}]}`,
				`{"Node Type":"Nested Loop","Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Actual Rows":1000,"Actual Loops":100}]}`,
				`{"Node Type":"Nested Loop","Plans":[{"Node Type":"Materialize","Parent Relationship":"Inner","Actual Rows":10000,"Actual Loops":100,"Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Actual Rows":10000,"Actual Loops":1}]}]}`,
				`{"Node Type":"Nested Loop","Plans":[{"Node Type":"Memoize","Parent Relationship":"Inner","Actual Rows":1000,"Actual Loops":100,"Plans":[{"Node Type":"Index Scan","Parent Relationship":"Outer","Actual Rows":1000,"Actual Loops":1}]}]}`,
			}},
		{"subplan loops", NewSubplanHighLoopsRule(),
			`{"Node Type":"Aggregate","Parent Relationship":"SubPlan","Actual Rows":1,"Actual Loops":100,"Actual Total Time":10}`,
			[]string{
				`{"Node Type":"Index Scan","Parent Relationship":"SubPlan","Actual Rows":1,"Actual Loops":10000,"Actual Total Time":0.001}`,
				`{"Node Type":"Aggregate","Parent Relationship":"SubPlan","Actual Loops":99,"Actual Total Time":100}`,
				`{"Node Type":"Aggregate","Parent Relationship":"InitPlan","Actual Loops":1,"Actual Total Time":10000}`,
				`{"Node Type":"Aggregate","Parent Relationship":"SubPlan","Actual Loops":10000}`,
				`{"Node Type":"Aggregate","Actual Loops":10000,"Actual Total Time":100}`,
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.rule.Requirements() != RequiresExplain || len(tt.rule.SubRules()) != 0 {
				t.Fatalf("contract: %#v", tt.rule)
			}
			registry := NewRegistry(tt.rule)
			positivePlan := planWithRoot(t, tt.positive)
			issues := registry.Analyze(&AnalyzeContext{Plan: positivePlan, Language: "en"})
			if len(issues) != 1 {
				t.Fatalf("positive issues=%#v", issues)
			}
			issue := issues[0]
			if issue.Rule != tt.rule.Name() || issue.Type != strings.TrimPrefix(tt.rule.Name(), "PG.") || issue.Source != analysis.IssueSourceExplain || issue.Category != "PERFORMANCE" || issue.Severity != analysis.SeverityWarning || !strings.HasPrefix(issue.Clause, "PLAN:") || issue.Location != nil || len(issue.Suggestions) != 0 || issue.Description.Text == "" {
				t.Fatalf("semantic fields=%+v", issue)
			}
			if strings.Contains(issue.Description.Text, "<no value>") {
				t.Fatalf("unresolved message fields: %s", issue.Description.Text)
			}
			walkPlan(positivePlan.Root, func(node *explain.PlanNode) { delete(node.NativeAttrs, "Actual Loops") })
			if got := registry.Analyze(&AnalyzeContext{Plan: positivePlan}); len(got) != 0 {
				t.Fatalf("missing loops produced an issue: %#v", got)
			}
			for i, raw := range tt.negatives {
				t.Run(fmt.Sprintf("negative_%d", i), func(t *testing.T) {
					if got := registry.Analyze(&AnalyzeContext{Plan: planWithRoot(t, raw)}); len(got) != 0 {
						t.Fatalf("false positive: %+v", got[0])
					}
				})
			}
		})
	}
}

func TestRuntimeRulesMissingMalformedAndUnexecuted(t *testing.T) {
	for _, rule := range runtimeRulesForTest() {
		t.Run(rule.Name(), func(t *testing.T) {
			registry := NewRegistry(rule)
			for _, ctx := range []*AnalyzeContext{nil, {}, {Plan: &explain.NativePlan{}}} {
				if got := registry.Analyze(ctx); len(got) != 0 {
					t.Fatalf("missing context: %#v", got)
				}
			}
			for _, loops := range []string{"null", "0", `"1000"`, "-1", "1.5", "1e400"} {
				for _, nodeType := range []string{"Index Scan", "Bitmap Heap Scan", "Sort", "Hash", "Aggregate", "Seq Scan"} {
					raw := fmt.Sprintf(`{"Node Type":%q,"Parent Relationship":"SubPlan","Actual Loops":%s,"Actual Rows":10000,"Plan Rows":1,"Rows Removed by Filter":100000,"Rows Removed by Index Recheck":100000,"Lossy Heap Blocks":100,"Sort Method":"external merge","Hash Batches":8,"Actual Total Time":1000}`, nodeType, loops)
					if got := registry.Analyze(&AnalyzeContext{Plan: planWithRoot(t, raw)}); len(got) != 0 {
						t.Fatalf("invalid loops %s: %+v", loops, got[0])
					}
				}
			}
			if got := registry.Analyze(&AnalyzeContext{Plan: planWithRoot(t, `{"Node Type":"Index Scan","Plan Rows":1000000}`)}); len(got) != 0 {
				t.Fatalf("estimated-only=%#v", got)
			}
		})
	}
}

func TestRuntimeAdditionalBoundariesAndNodeShapes(t *testing.T) {
	tests := []struct {
		name string
		rule Rule
		raw  string
		want bool
	}{
		{"filter ratio inclusive", NewInefficientIndexFilterRule(), `{"Node Type":"Index Only Scan","Actual Rows":100,"Actual Loops":2,"Rows Removed by Filter":900}`, true},
		{"filter zero output", NewInefficientIndexFilterRule(), `{"Node Type":"Index Scan","Actual Rows":0,"Actual Loops":1,"Rows Removed by Filter":1000}`, true},
		{"filter malformed removal", NewInefficientIndexFilterRule(), `{"Node Type":"Index Scan","Actual Rows":0,"Actual Loops":1,"Rows Removed by Filter":null}`, false},
		{"filter overflowing total", NewInefficientIndexFilterRule(), `{"Node Type":"Index Scan","Actual Rows":0,"Actual Loops":100,"Rows Removed by Filter":1e308}`, false},
		{"lossy block totals not multiplied", NewLossyBitmapRecheckRule(), `{"Node Type":"Bitmap Heap Scan","Actual Loops":1000,"Lossy Heap Blocks":1,"Rows Removed by Index Recheck":0}`, false},
		{"sort disk space", NewSortDiskSpillRule(), `{"Node Type":"Sort","Actual Loops":1,"Sort Space Type":"Disk","Sort Space Used":1}`, true},
		{"external sort", NewSortDiskSpillRule(), `{"Node Type":"Sort","Actual Loops":1,"Sort Method":"external sort"}`, true},
		{"sort unrelated malformed field", NewSortDiskSpillRule(), `{"Node Type":"Sort","Actual Loops":1,"Actual Rows":null,"Sort Method":"external merge"}`, true},
		{"worker-only sort excluded", NewSortDiskSpillRule(), `{"Node Type":"Sort","Actual Loops":2,"Workers":[{"Worker Number":0,"Sort Method":"external merge","Sort Space Used":128,"Sort Space Type":"Disk"}]}`, false},
		{"incremental sort groups excluded", NewSortDiskSpillRule(), `{"Node Type":"Incremental Sort","Actual Loops":1,"Full-sort Groups":{"Group Count":1,"Sort Methods Used":["external merge"],"Sort Space Disk":{"Average Sort Space Used":128,"Peak Sort Space Used":128}}}`, false},
		{"hash aggregate batches", NewHashBatchSpillRule(), `{"Node Type":"Aggregate","Strategy":"Hashed","Actual Loops":1,"HashAgg Batches":2}`, true},
		{"mixed aggregate disk", NewHashBatchSpillRule(), `{"Node Type":"Aggregate","Strategy":"Mixed","Actual Loops":1,"Disk Usage":1}`, true},
		{"hash aggregate no spill", NewHashBatchSpillRule(), `{"Node Type":"Aggregate","Strategy":"Hashed","Actual Loops":1,"HashAgg Batches":1,"Disk Usage":0}`, false},
		{"hash aggregate unknown strategy", NewHashBatchSpillRule(), `{"Node Type":"Aggregate","Actual Loops":1,"HashAgg Batches":2}`, false},
		{"cardinality overestimate zero", NewCardinalityMisestimateRule(), `{"Node Type":"Seq Scan","Plan Rows":1000,"Actual Rows":0,"Actual Loops":1}`, true},
		{"cardinality explicit zero estimate", NewCardinalityMisestimateRule(), `{"Node Type":"Seq Scan","Plan Rows":0,"Actual Rows":1000,"Actual Loops":1}`, true},
		{"cardinality gap just below", NewCardinalityMisestimateRule(), `{"Node Type":"Seq Scan","Plan Rows":0,"Actual Rows":999,"Actual Loops":1}`, false},
		{"cardinality ratio inclusive", NewCardinalityMisestimateRule(), `{"Node Type":"Seq Scan","Plan Rows":200,"Actual Rows":2000,"Actual Loops":1}`, true},
		{"cardinality ratio just below", NewCardinalityMisestimateRule(), `{"Node Type":"Seq Scan","Plan Rows":201,"Actual Rows":2000,"Actual Loops":1}`, false},
		{"cardinality merge early termination", NewCardinalityMisestimateRule(), `{"Node Type":"Merge Join","Join Type":"Inner","Plans":[{"Node Type":"Index Scan","Plan Rows":10000,"Actual Rows":1,"Actual Loops":1}]}`, false},
		{"cardinality empty hash build", NewCardinalityMisestimateRule(), `{"Node Type":"Hash Join","Join Type":"Inner","Actual Rows":0,"Actual Loops":1,"Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Plan Rows":10000,"Actual Rows":1,"Actual Loops":1}]}`, false},
		{"unknown node cardinality excluded", NewCardinalityMisestimateRule(), `{"Node Type":"Extension Scan","Plan Rows":10000,"Actual Rows":1,"Actual Loops":1}`, false},
		{"nested cheap per loop", NewNestedLoopRepeatedScanRule(), `{"Node Type":"Nested Loop","Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Inner","Actual Rows":999,"Actual Loops":100}]}`, false},
		{"nested repeated below materialize", NewNestedLoopRepeatedScanRule(), `{"Node Type":"Nested Loop","Plans":[{"Node Type":"Materialize","Parent Relationship":"Inner","Actual Loops":100,"Plans":[{"Node Type":"Seq Scan","Actual Rows":1000,"Actual Loops":10}]}]}`, true},
		{"subplan time just below", NewSubplanHighLoopsRule(), `{"Node Type":"Aggregate","Parent Relationship":"SubPlan","Actual Loops":100,"Actual Total Time":9.99}`, false},
		{"subplan fractional time per loop", NewSubplanHighLoopsRule(), `{"Node Type":"Aggregate","Parent Relationship":"SubPlan","Actual Loops":10000,"Actual Total Time":0.1}`, true},
		{"subplan total overflow", NewSubplanHighLoopsRule(), `{"Node Type":"Aggregate","Parent Relationship":"SubPlan","Actual Loops":1000,"Actual Total Time":1e308}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NewRegistry(tt.rule).Analyze(&AnalyzeContext{Plan: planWithRoot(t, tt.raw)})
			if (len(got) == 1) != tt.want {
				t.Fatalf("want issue=%v, got=%#v", tt.want, got)
			}
		})
	}
}

func TestRuntimeMessagesFallbackAndRequestCatalogOverride(t *testing.T) {
	plan := planWithRoot(t, `{"Node Type":"Sort","Actual Loops":1,"Sort Method":"external merge"}`)
	registry := NewRegistry(NewSortDiskSpillRule())
	catalog := sqli18n.NewCatalog()
	en := registry.Analyze(&AnalyzeContext{Plan: plan, Catalog: catalog})[0]
	fallback := registry.Analyze(&AnalyzeContext{Plan: plan, Catalog: catalog, Language: "zh-CN"})[0]
	if fallback.Description.Text != en.Description.Text || !strings.Contains(en.Description.Text, "external sort") {
		t.Fatalf("fallback: %q / %q", en.Description.Text, fallback.Description.Text)
	}
	// In-memory translation proves request-level selection without editing locales.
	fsys := fstest.MapFS{"zh.toml": &fstest.MapFile{Data: []byte("[PGSortDiskSpillDescription]\nother = \"ZH runtime {{.Loops}}\"\n")}}
	custom := sqli18n.NewCatalog()
	if err := custom.LoadTranslateFileFS(fsys, "zh.toml"); err != nil {
		t.Fatal(err)
	}
	zh := registry.Analyze(&AnalyzeContext{Plan: plan, Catalog: custom, Language: "zh-CN"})[0]
	override := registry.Analyze(&AnalyzeContext{Plan: plan, Catalog: custom, Language: "en"})[0]
	if zh.Description.Text != "ZH runtime 1" || override.Description.Text != en.Description.Text {
		t.Fatalf("request language: %q / %q", zh.Description.Text, override.Description.Text)
	}
}

func TestRuntimeRulesConcurrentSharedPlan(t *testing.T) {
	plan := planWithRoot(t, `{"Node Type":"Index Scan","Schema":"public","Relation Name":"events","Actual Loops":10,"Actual Rows":1001,"Plan Rows":1,"Rows Removed by Filter":10000}`)
	registry := NewRegistry(runtimeRulesForTest()...)
	ctx := &AnalyzeContext{Plan: plan, Catalog: sqli18n.NewCatalog()}
	want := registry.Analyze(ctx)
	var wait sync.WaitGroup
	for i := 0; i < 8; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for j := 0; j < 10; j++ {
				if got := registry.Analyze(ctx); !reflect.DeepEqual(got, want) {
					t.Errorf("concurrent output differs: %#v", got)
				}
			}
		}()
	}
	wait.Wait()
}

func BenchmarkRuntimeRulesDecodedPlan(b *testing.B) {
	plan, err := explain.Decode([]byte(`[{"Plan":{"Node Type":"Nested Loop","Actual Rows":10,"Actual Loops":1,"Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Plan Rows":10,"Actual Rows":10,"Actual Loops":1},{"Node Type":"Index Scan","Parent Relationship":"Inner","Plan Rows":1,"Actual Rows":1,"Actual Loops":10,"Rows Removed by Filter":0}]}}]`), "17.2")
	if err != nil {
		b.Fatal(err)
	}
	registry := NewRegistry(runtimeRulesForTest()...)
	ctx := &AnalyzeContext{Plan: plan}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		registry.Analyze(ctx)
	}
}

func TestRuntimeRulesDeterministicAndReadOnly(t *testing.T) {
	plan := planWithRoot(t, `{"Node Type":"Sort","Actual Loops":1,"Sort Method":"external merge","Plans":[{"Node Type":"Index Scan","Schema":"public","Relation Name":"events","Plan Rows":1,"Actual Rows":1001,"Actual Loops":1,"Rows Removed by Filter":10000}]}`)
	before, _ := json.Marshal(plan)
	rules := runtimeRulesForTest()
	left := NewRegistry(rules...).Analyze(&AnalyzeContext{Plan: plan})
	for i, j := 0, len(rules)-1; i < j; i, j = i+1, j-1 {
		rules[i], rules[j] = rules[j], rules[i]
	}
	for i := 0; i < 10; i++ {
		right := NewRegistry(rules...).Analyze(&AnalyzeContext{Plan: plan})
		if !reflect.DeepEqual(left, right) {
			t.Fatalf("unstable issues: %+v / %+v", left, right)
		}
	}
	if len(left) != 3 || left[0].Rule != "PG.CARDINALITY_MISESTIMATE" || left[1].Rule != "PG.INEFFICIENT_INDEX_FILTER" || left[2].Rule != "PG.SORT_DISK_SPILL" {
		t.Fatalf("order/coverage=%#v", left)
	}
	if left[0].Schema != "public" || left[0].Table != "events" {
		t.Fatalf("identity=%+v", left[0])
	}
	after, _ := json.Marshal(plan)
	if string(before) != string(after) {
		t.Fatal("rules mutated plan")
	}
}
