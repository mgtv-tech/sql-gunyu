package analysisreport

import (
	"encoding/json"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

// MaxDetailReportBytes bounds serialized observation detail. Caller SQL and core
// issues/advice cannot be discarded to meet a budget; overflow is explicit.
const MaxDetailReportBytes = 2 << 20

// ApplyDetailBudget sheds optional detail without changing analysis decisions.
// Referenced identities and minimal candidate definitions are never removed.
func ApplyDetailBudget(r *analysis.AnalyzeResult, catalog *sqli18n.Catalog) {
	data, err := json.Marshal(r)
	if err != nil || len(data) <= MaxDetailReportBytes {
		return
	}
	r.Context.Recording.Status = analysis.AnalysisStatusPartial
	r.Assessment.Limitations = append(r.Assessment.Limitations, Notice(catalog, r.Context.Language, "DETAIL_BUDGET_TRUNCATED", "Some analysis details were omitted because the report is large. The main conclusions are preserved in full."))
	if r.DebugTrace != nil {
		n := len(r.DebugTrace.Events)
		r.DebugTrace.Events = []analysis.DebugEvent{}
		r.DebugTrace.Status = analysis.AnalysisStatusPartial
		r.DebugTrace.Omissions = append(r.DebugTrace.Omissions, analysis.Omission{Scope: "events", ReasonCode: "BUDGET_TRUNCATED", Count: &n})
	}
	for i := range r.Assessment.Evaluations {
		e := &r.Assessment.Evaluations[i]
		if e.Comparison != nil {
			e.Comparison.NodeMatches = []analysis.NodeMatch{}
			e.Comparison.StructureStatus = "UNAVAILABLE"
		}
		for _, a := range []*analysis.EvaluationAlternative{e.Baseline, e.Candidate} {
			if a == nil || a.Plan == nil || a.Plan.Root == nil {
				continue
			}
			a.Plan.Root = nil
			a.Plan.StructureStatus = "SUMMARY_ONLY"
			r.Context.Recording.Omissions = append(r.Context.Recording.Omissions, analysis.Omission{Scope: a.Plan.ID + "/tree", ReasonCode: "BUDGET_TRUNCATED"})
		}
	}
	for i := range r.Tables {
		t := &r.Tables[i]
		if len(t.Structure.Columns)+len(t.Structure.Indexes) == 0 {
			continue
		}
		n := len(t.Structure.Columns) + len(t.Structure.Indexes)
		for j := range r.Context.Recording.Collections {
			c := &r.Context.Recording.Collections[j]
			if c.Scope == t.ID+"/columns" || c.Scope == t.ID+"/indexes" {
				c.Returned = 0
				c.Omitted = c.Observed
			}
		}
		t.Structure.Columns = []analysis.ColumnDefinition{}
		t.Structure.Indexes = []analysis.IndexDefinition{}
		t.Structure.Status = "PARTIAL"
		r.Context.Recording.Omissions = append(r.Context.Recording.Omissions, analysis.Omission{Scope: t.ID + "/structure", ReasonCode: "BUDGET_TRUNCATED", Count: &n})
	}
	data, err = json.Marshal(r)
	if err == nil && len(data) > MaxDetailReportBytes {
		r.Assessment.Limitations = append(r.Assessment.Limitations, Notice(catalog, r.Context.Language, "CORE_REPORT_EXCEEDS_BUDGET", "Core business facts exceed the detail budget; no issue or recommendation was discarded. Analyze a smaller SQL input."))
	}
}
