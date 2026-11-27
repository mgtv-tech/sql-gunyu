package optimizer

import (
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestAcceptanceAccessBinding(t *testing.T) {
	facts := compatibilityFacts()
	facts.WhatIf.Baseline.Accesses = []ModelAccessSnapshot{
		{Database: "fixture", PhysicalTable: "items", Alias: "left_item", QueryBlockID: 1, RowsExamined: 10},
		{Database: "fixture", PhysicalTable: "items", Alias: "right_item", QueryBlockID: 1, RowsExamined: 10},
		{Database: "other", PhysicalTable: "items", Alias: "nested_item", QueryBlockID: 2, RowsExamined: 10},
		{PhysicalTable: "items", Alias: "unknown"},
	}
	report := BuildPublicReport(facts, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
	accesses := report.Assessment.Evaluations[0].Baseline.Plan.Accesses
	for _, a := range accesses[:3] {
		if a.Target.TableID == "" || a.Target.ReferenceID == "" || a.Target.BindingStatus != "BOUND" {
			t.Fatalf("missing bound target: %#v", a.Target)
		}
	}
	if accesses[0].Target.TableID != accesses[1].Target.TableID || accesses[0].Target.ReferenceID == accesses[1].Target.ReferenceID {
		t.Fatal("self join lost occurrence identity")
	}
	if accesses[0].Target.TableID == accesses[2].Target.TableID {
		t.Fatal("cross-schema tables collapsed")
	}
	if accesses[3].Target.BindingStatus != "UNRESOLVED" {
		t.Fatal("unknown schema was guessed")
	}
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
}

func TestAcceptanceTableSnapshot(t *testing.T) {
	info := &db.TableInfo{Meta: &db.TableMeta{Schema: "fixture", Name: "items", Engine: "InnoDB", Rows: 100,
		Columns: []*db.TableColumnMeta{{Name: "category_id", ColumnType: "int", OrdinalPosition: 1}},
	}, Stats: &db.TableStats{TotalRows: 100, Columns: []*db.ColumnStats{{Name: "category_id", DistinctCount: 10}}}, CreateTableSQL: "CREATE TABLE items(category_id int)"}
	facts := compatibilityFacts()
	facts.TableStructures = []TableStructure{buildTableStructure(relation.Key{Database: "fixture", Table: "items"}, info)}
	info.Meta.Columns[0].Name = "changed"
	info.Stats.Columns[0].DistinctCount = 99
	report := BuildPublicReport(facts, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
	table := report.Tables[0]
	if len(table.Structure.Columns) != 1 || table.Structure.Columns[0].Name != "category_id" {
		t.Fatal("collected columns lost or shared")
	}
	if strings.Contains(table.Structure.SnapshotID, "CREATE TABLE") {
		t.Fatal("DDL stored as snapshot identity")
	}
	if table.Statistics.EstimatedRows.Value == nil || *table.Statistics.EstimatedRows.Value != 100 {
		t.Fatal("known row estimate lost")
	}
	if len(table.Statistics.Columns) != 1 || *table.Statistics.Columns[0].EstimatedDistinctValues.Value != 10 {
		t.Fatal("column statistics lost or shared")
	}
	if table.Statistics.DataBytes.Value != nil {
		t.Fatal("ambiguous metadata zero treated as a measurement")
	}
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
}

func TestAcceptanceOrderingStrategyIsNotProof(t *testing.T) {
	info := &db.TableInfo{Meta: &db.TableMeta{Schema: testRelationDatabase(), Name: "items", Columns: []*db.TableColumnMeta{{Name: "sku_id", NameL: "sku_id"}}}}
	ctx := &AdvisorContext{AnalyzeContext: &AnalyzeContext{Language: "en", Schema: testRelationDatabase(), OptimizationConfig: DefaultOptimizationConfig(), TableInfos: keyedTableInfos(map[string]*db.TableInfo{"items": info})}}
	s := buildIndexSuggestion(ctx, "items", &candidateIndex{candidateType: "ESR", columnNames: []string{"sku_id"}}, "", info)
	if s == nil {
		t.Fatal("candidate disappeared")
	}
	if strings.Contains(s.Reason, "eliminates filesort") || strings.Contains(s.Reason, "filtered via ICP") {
		t.Fatalf("strategy promoted to proven plan behavior: %s", s.Reason)
	}
}

func TestAcceptanceRecordedScenarioAndUnsafeBoundary(t *testing.T) {
	for _, altered := range []bool{false, true} {
		facts := compatibilityFacts()
		facts.WhatIf.appliedDesign = []recordedDesign{{SuggestionID: "index-category", Database: "fixture", Table: "items", Name: "idx_category", Columns: []string{"category_id"}}}
		if altered {
			facts.WhatIf.appliedDesign[0].Columns = []string{"other_column"}
		}
		report := BuildPublicReport(facts, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
		e := report.Assessment.Evaluations[0]
		if altered {
			if len(e.Scenario.ActionIDs) != 0 || e.Status != "PARTIAL" || report.Recommendations[0].Decision.Outcome != "ADVISE" {
				t.Fatal("mismatched overlay was attributed")
			}
		} else {
			if e.Status != "COMPLETE" || len(e.Scenario.ActionIDs) != 1 || e.Scenario.ActionIDs[0] != report.Assessment.Candidates[0].Actions[0].ID {
				t.Fatal("recorded overlay lost")
			}
			if strings.Contains(report.Recommendations[0].Benefit.Summary.Text, "{{") {
				t.Fatal("unrendered template escaped into quantified benefit")
			}
			if len(report.Recommendations) != 1 || len(report.Recommendations[0].Benefit.Assessments) != 1 {
				t.Fatal("exact scenario did not receive its model comparison")
			}
		}
		if report.Recommendations[0].Actions[0].Execution.SQL != "" {
			t.Fatal("DDL qualification was bypassed")
		}
		if err := report.ValidateReferences(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAcceptanceInvalidComparisonCannotRecommend(t *testing.T) {
	facts := compatibilityFacts()
	facts.WhatIf.Baseline.OutputRows = 20
	facts.WhatIf.Candidate.OutputRows = 10
	report := BuildPublicReport(facts, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
	e := report.Assessment.Evaluations[0]
	if e.Status != "NOT_EVALUABLE" || e.Comparison != nil || len(report.Recommendations) != 0 {
		t.Fatal("inconsistent logical outputs produced a recommendation")
	}
	if report.Summary.Status != "PARTIAL" {
		t.Fatal("incomplete evidence claimed complete analysis")
	}
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
}

func TestAcceptanceNativeMismatchKeepsInternalComparison(t *testing.T) {
	facts := compatibilityFacts()
	facts.WhatIf.Alignment = BaselineAlignment{Attempted: true, Matched: false}
	facts.WhatIf.Baseline.RowsExamined = 100
	facts.WhatIf.Candidate.RowsExamined = 1000
	report := BuildPublicReport(facts, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
	e := report.Assessment.Evaluations[0]
	if e.Comparison == nil || e.Comparison.Status != "COMPARABLE" {
		t.Fatal("native alignment was confused with internal comparability")
	}
	found := false
	for _, n := range e.Limitations {
		found = found || n.Code == "NATIVE_BASELINE_DIVERGENCE"
	}
	if !found {
		t.Fatal("native mismatch was hidden")
	}
}

func TestAcceptanceCombinedScenarioIsNotIndependentBenefit(t *testing.T) {
	facts := compatibilityFacts()
	first := facts.Issues[0].Suggestions[0]
	second := *first
	second.ID = "index-second"
	spec := *first.Index
	spec.Name = "idx_other"
	spec.KeyParts = []IndexKeyPart{{Column: "other_id"}}
	second.Index = &spec
	issue := *facts.Issues[0]
	issue.Type = IssueFullTableScan
	issue.Columns = []string{"other_id"}
	issue.Suggestions = []*Suggestion{&second}
	facts.Issues = append(facts.Issues, &issue)
	facts.WhatIf.SelectedSuggestions = append(facts.WhatIf.SelectedSuggestions, second.ID)
	facts.WhatIf.appliedDesign = []recordedDesign{
		{SuggestionID: first.ID, Database: "fixture", Table: "items", Name: first.Index.Name, Columns: []string{"category_id"}},
		{SuggestionID: second.ID, Database: "fixture", Table: "items", Name: second.Index.Name, Columns: []string{"other_id"}},
	}
	report := BuildPublicReport(facts, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
	e := report.Assessment.Evaluations[0]
	if e.Scenario.IndependentEvaluation || len(e.Scenario.ActionIDs) != 2 {
		t.Fatal("combined overlay was represented as an independent evaluation")
	}
	if len(report.Recommendations) != 1 || len(report.Recommendations[0].Actions) != 2 || len(report.Recommendations[0].Benefit.Assessments) != 1 {
		t.Fatal("combined benefit must belong to one action set, not individual members")
	}
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
}

func TestAcceptanceQualifiedSQLUsesStructuredDefinition(t *testing.T) {
	for _, typ := range []string{"int", "text", ""} {
		t.Run("type_"+typ, func(t *testing.T) {
			facts := compatibilityFacts()
			facts.Issues[0].Suggestions[0].Actions[0].SQL = "untrusted legacy payload"
			facts.WhatIf.appliedDesign = []recordedDesign{{SuggestionID: "index-category", Database: "fixture", Table: "items", Name: "idx_category", Columns: []string{"category_id"}}}
			info := &db.TableInfo{Indexes: []*db.TableIndexInfo{}, Meta: &db.TableMeta{Schema: "fixture", Name: "items", Engine: "InnoDB", Columns: []*db.TableColumnMeta{{Name: "category_id", ColumnType: typ}}}}
			facts.TableStructures = []TableStructure{buildTableStructure(relation.Key{Database: "fixture", Table: "items"}, info)}
			report := BuildPublicReport(facts, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
			execution := report.Recommendations[0].Actions[0].Execution
			if typ == "int" {
				if execution.Availability != "AVAILABLE" || !strings.HasPrefix(execution.SQL, "CREATE INDEX") || strings.Contains(execution.SQL, "untrusted") {
					t.Fatal("safe definition was not independently rendered")
				}
			} else if execution.SQL != "" || execution.Availability != "ADVISORY_ONLY" {
				t.Fatal("unqualified type became executable")
			}
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func BenchmarkCapturePublicTable(b *testing.B) {
	info := &db.TableInfo{Meta: &db.TableMeta{Schema: "fixture", Name: "items", Rows: 1000}}
	for i := 0; i < 128; i++ {
		info.Meta.Columns = append(info.Meta.Columns, &db.TableColumnMeta{Name: "column", ColumnType: "bigint", OrdinalPosition: uint64(i + 1)})
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		capturePublicTable("fixture", "items", info)
	}
}

func TestAcceptanceSearchRecordsDesignBeforeRecommendationPolicy(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10})
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE user_id = 42", map[string]*db.TableInfo{"orders": info})
	ctx.OptimizationConfig.MinImprovementPercent = 800
	issue := &Issue{ID: "IDX001", Suggestions: []*Suggestion{{ID: "SUG001", IssueID: "IDX001", Table: "orders", IndexColumns: []string{"user_id"}, Actions: []*SugAction{{Type: SugCreateIndex}}}}}
	comparison := evaluateIssueSuggestions(ctx, []*Issue{issue})
	if comparison == nil || comparison.Status != StatusEvaluatedLowImprovement || len(comparison.SelectedSuggestions) != 0 {
		t.Fatal("fixture did not exercise policy rejection after successful search")
	}
	if len(comparison.appliedDesign) != 1 || comparison.appliedDesign[0].SuggestionID != "SUG001" || len(comparison.appliedDesign[0].Columns) != 1 {
		t.Fatal("actually evaluated design was lost when policy rejected the recommendation")
	}
}

func TestAcceptanceInvalidNumericEstimates(t *testing.T) {
	for _, value := range []float64{math.NaN(), math.Inf(1), -1} {
		facts := compatibilityFacts()
		facts.WhatIf.Candidate.TotalCost = value
		e := ToPublicEvaluation(facts.WhatIf, analysis.AnalysisContext{})
		if e.Comparison != nil || e.Status != "NOT_EVALUABLE" {
			t.Fatal("invalid number escaped comparison guard")
		}
	}
	facts := compatibilityFacts()
	facts.WhatIf.Baseline.TotalCost = 0
	e := ToPublicEvaluation(facts.WhatIf, analysis.AnalysisContext{})
	if e.Comparison == nil || e.Comparison.Cost != nil {
		t.Fatal("zero baseline produced a relative benefit")
	}
}

func TestAcceptanceLocalizedEvidenceAndStrategy(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	for _, folder := range []string{"mysql", "common"} {
		if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", folder, "zh.toml")); err != nil {
			t.Fatal(err)
		}
	}
	for _, language := range []string{"en", "zh"} {
		ctx := &AnalyzeContext{Language: language, Catalog: catalog}
		text := ctx.Localize(OptESRSelectedReason, nil)
		if language == "zh" && !strings.Contains(text, "并不证明") {
			t.Fatal("Chinese strategy qualification missing")
		}
		if language == "en" && !strings.Contains(text, "not proof") {
			t.Fatal("English strategy qualification missing")
		}
		facts := compatibilityFacts()
		facts.Language = language
		facts.WhatIf.Alignment = BaselineAlignment{Attempted: true}
		r := BuildPublicReport(facts, analysis.AnalysisContext{}, analysis.RequestOptions{}, catalog)
		for _, n := range r.Assessment.Evaluations[0].Limitations {
			if n.Code == "NATIVE_BASELINE_DIVERGENCE" && language == "zh" && !strings.Contains(n.Message.Text, "原生计划") {
				t.Fatal("Chinese evidence limitation missing")
			}
		}
	}
}

func TestAcceptanceAmbiguousAccessOccurrenceStaysUnresolved(t *testing.T) {
	facts := compatibilityFacts()
	access := ModelAccessSnapshot{Database: "fixture", PhysicalTable: "items", Alias: "reused"}
	facts.WhatIf.Baseline.Accesses = []ModelAccessSnapshot{access, access}
	report := BuildPublicReport(facts, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
	for _, a := range report.Assessment.Evaluations[0].Baseline.Plan.Accesses {
		if a.Target.BindingStatus != "UNRESOLVED" || a.Target.ReferenceID != "" {
			t.Fatal("ambiguous occurrences were falsely bound")
		}
	}
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
}

func TestAcceptanceAggregateSortRetainedByWholeQueryModel(t *testing.T) {
	orders := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 2000, "status": 50})
	users := globalCostTableInfo("users", 50000, map[string]int64{"status": 100, "name": 2000})
	const sql = "SELECT o.user_id, COUNT(*) AS row_count FROM orders o JOIN users u ON o.status = u.status WHERE u.name LIKE '%7' AND o.user_id BETWEEN 100 AND 1200 GROUP BY o.user_id ORDER BY row_count DESC LIMIT 20"
	ctx := buildGlobalCostContext(t, sql, map[string]*db.TableInfo{"orders": orders, "users": users})
	suggestions := []*Suggestion{
		{ID: "SUG_FILTER", Table: "orders", IndexColumns: []string{"user_id"}, Actions: []*SugAction{{Type: SugCreateIndex}}},
		{ID: "SUG_JOIN", Table: "users", IndexColumns: []string{"status"}, Actions: []*SugAction{{Type: SugCreateIndex}}},
	}
	issues := []*Issue{{ID: "FILTER", Suggestions: []*Suggestion{suggestions[0]}}, {ID: "JOIN", Suggestions: []*Suggestion{suggestions[1]}}}
	comparison := evaluateIssueSuggestions(ctx, issues)
	if comparison == nil || strings.HasPrefix(string(comparison.Status), "NOT_EVALUABLE") {
		t.Fatalf("whole-query fixture did not evaluate: %#v", comparison)
	}
	if !comparison.Baseline.NeedsSorting || !comparison.Candidate.NeedsSorting {
		t.Fatal("index design incorrectly eliminated aggregate-result sorting")
	}
	if comparison.Baseline.OutputRows != 20 || comparison.Candidate.OutputRows != 20 {
		t.Fatal("index design changed LIMIT cardinality")
	}
	if !validModelComparison(comparison) {
		t.Fatal("whole-query model comparison is invalid")
	}
}

func TestAcceptanceScenarioRejectsWrongTargetAndUnrecordedIndexes(t *testing.T) {
	facts := compatibilityFacts()
	facts.WhatIf.appliedDesign = []recordedDesign{{SuggestionID: "index-category", Database: "other", Table: "items", Name: "idx_category", Columns: []string{"category_id"}}}
	facts.Issues[0].Suggestions[0].Index.Schema = "other"
	report := BuildPublicReport(facts, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
	if report.Assessment.Evaluations[0].Status == "COMPLETE" || report.Recommendations[0].Decision.Outcome != "ADVISE" {
		t.Fatal("index overlay was attributed to a different physical table")
	}
	facts = compatibilityFacts()
	facts.WhatIf.appliedDesign = []recordedDesign{{SuggestionID: "index-category", Database: "fixture", Table: "items", Name: "idx_category", Columns: []string{"category_id"}}}
	info := &db.TableInfo{Meta: &db.TableMeta{Schema: "fixture", Name: "items", Engine: "InnoDB", Columns: []*db.TableColumnMeta{{Name: "category_id", ColumnType: "int"}}}}
	facts.TableStructures = []TableStructure{buildTableStructure(relation.Key{Database: "fixture", Table: "items"}, info)}
	report = BuildPublicReport(facts, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
	if report.Recommendations[0].Actions[0].Execution.SQL != "" {
		t.Fatal("missing index catalog was treated as an observed empty catalog")
	}
}
