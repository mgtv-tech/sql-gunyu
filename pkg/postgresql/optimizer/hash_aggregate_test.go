package optimizer

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
)

func TestHashAggregateStrategyWidthSpill(t *testing.T) {
	for _, tc := range []struct {
		name, strategy, attrs string
		input, groups, width  int64
		want                  string
		severity              analysis.Severity
	}{
		{"input boundary", "Hashed", "", 10000, 10, 8, "PG.LARGE_AGGREGATION", analysis.SeverityInfo},
		{"below boundary", "Hashed", "", 9999, 10, 8, "", analysis.SeverityInfo},
		{"wide payload boundary", "Hashed", "", 8192, 8192, 8192, "PG.LARGE_AGGREGATION", analysis.SeverityInfo},
		{"wide below boundary", "Hashed", "", 8192, 8192, 8191, "", analysis.SeverityInfo},
		{"mixed grouping sets", "Mixed", "", 10000, 10, 8, "PG.LARGE_AGGREGATION", analysis.SeverityInfo},
		{"sorted legacy", "Sorted", "", 10000, 10, 8, "PG.LARGE_AGGREGATION", analysis.SeverityError},
		{"small proven spill", "Hashed", `,"Actual Loops":1,"Disk Usage":1`, 1, 1, 8, "PG.HASH_BATCH_SPILL", analysis.SeverityWarning},
		{"large batch spill dedup", "Hashed", `,"Actual Loops":1,"HashAgg Batches":2`, 10000, 100, 8, "PG.HASH_BATCH_SPILL", analysis.SeverityError},
		{"unexecuted spill ignored", "Hashed", `,"Actual Loops":0,"Disk Usage":1`, 10000, 100, 8, "PG.LARGE_AGGREGATION", analysis.SeverityInfo},
		{"inclusive temp not proof", "Hashed", `,"Actual Loops":1,"Temp Written Blocks":1000`, 10000, 100, 8, "PG.LARGE_AGGREGATION", analysis.SeverityInfo},
		{"malformed optional spill", "Hashed", `,"Actual Loops":1,"Disk Usage":"100"`, 10000, 100, 8, "PG.LARGE_AGGREGATION", analysis.SeverityInfo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fmt.Sprintf(`{"Node Type":"Aggregate","Strategy":"%s"%s,"Plan Rows":%d,"Plan Width":%d,"Plans":[{"Node Type":"Seq Scan","Plan Rows":%d}]}`, tc.strategy, tc.attrs, tc.groups, tc.width, tc.input)
			// The two rules jointly own estimated hash pressure and proven spill.
			reg := NewRegistry(largeAggregationRule{minimumInputRows: 10000}, NewHashBatchSpillRule())
			issues := reg.Analyze(&AnalyzeContext{Plan: planWithRoot(t, root), Language: "en"})
			if tc.want == "" {
				if len(issues) != 0 {
					t.Fatalf("unexpected=%+v", issues)
				}
				return
			}
			if len(issues) != 1 || issues[0].Rule != tc.want || issues[0].Severity != tc.severity || issues[0].Source != analysis.IssueSourceExplain {
				t.Fatalf("issues=%+v", issues)
			}
			if tc.severity == analysis.SeverityInfo && (!strings.Contains(issues[0].Description.Text, "not hash-state memory") || !strings.Contains(issues[0].Description.Text, fmt.Sprint(tc.groups))) {
				t.Fatalf("description=%s", issues[0].Description.Text)
			}
		})
	}
}

func TestHashAggregateLanguages(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	plan := planWithRoot(t, `{"Node Type":"Aggregate","Strategy":"Hashed","Plan Rows":10,"Plan Width":8,"Plans":[{"Node Type":"Seq Scan","Plan Rows":10000}]}`)
	for _, lang := range []string{"en", "zh-CN"} {
		issues := NewRegistry(largeAggregationRule{minimumInputRows: 10000}).Analyze(&AnalyzeContext{Plan: plan, Catalog: catalog, Language: lang})
		if len(issues) != 1 || strings.Contains(issues[0].Description.Text, "聚合") != (lang == "zh-CN") {
			t.Fatalf("%s: %+v", lang, issues)
		}
	}
}
