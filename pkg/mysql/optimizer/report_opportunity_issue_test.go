package optimizer

import (
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisreport"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

func evaluatedOpportunityFacts(t testing.TB, threshold float64) *OptimizeResult {
	t.Helper()
	_, ctx, info := buildORIndexMergeContext(t, "SELECT * FROM users WHERE no_index_col_a = 1 AND no_index_col_b = 2")
	addGlobalCostExistingIndex(info, "idx_a", []string{"no_index_col_a"}, 100)
	ctx.OptimizationConfig.MinImprovementPercent = threshold
	result := (&TableIndexRule{}).Analyze(ctx)
	if len(result.Issues) != 0 || len(result.Opportunities) == 0 {
		t.Fatalf("discovery should produce opportunities only: %+v", result)
	}
	opportunities := collectRuleOpportunities([]*RuleResult{result})
	facts := &OptimizeResult{SQL: ctx.SQL, Database: ctx.Schema, Language: "en", Status: AnalysisStatusComplete,
		opportunities: opportunities, TablesAnalyzed: extractRelationRefs(ctx)}
	facts.WhatIf = computeWhatIfEvaluation(ctx, collectEvaluationInputs(nil, opportunities))
	return facts
}

func TestOpportunityImprovementQualifiedReport(t *testing.T) {
	facts := evaluatedOpportunityFacts(t, 0)
	before, _ := json.Marshal(facts)
	opportunityBefore, _ := json.Marshal(facts.opportunities)
	report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(report.Issues) != 1 || report.Issues[0].Code != string(IssueIndexDesignImprovement) {
		t.Fatalf("expected one evidence-backed improvement issue; issues=%+v recommendations=%+v outcome=%+v accesses=%+v", report.Issues, report.Recommendations, facts.WhatIf.CandidateOutcome, facts.WhatIf.Candidate.Accesses)
	}
	issue := report.Issues[0]
	if issue.Severity != analysis.SeverityInfo || issue.Source != analysis.IssueSourceCombined || len(issue.Evidence) != 1 {
		t.Fatalf("invalid model issue: %+v", issue)
	}
	if report.Summary.IssueCount != 1 || len(report.Recommendations) != 1 || len(report.Recommendations[0].IssueIDs) != 1 || report.Recommendations[0].IssueIDs[0] != issue.ID {
		t.Fatal("missing exact recommendation link")
	}
	foundFinding, foundEvaluation, foundPolicy := false, false, false
	expectedEvaluation := report.Recommendations[0].Benefit.Assessments[0].EvaluationID
	for _, fact := range report.Assessment.Evidence {
		if fact.ID != issue.Evidence[0].ObjectID {
			continue
		}
		foundFinding = fact.ClaimStrength == "ESTIMATE" && fact.Source == "INTERNAL_MODEL" && fact.Finding != nil && fact.Finding.Code == issue.Code
		for _, dependency := range fact.Dependencies {
			foundEvaluation = foundEvaluation || (dependency.Kind == "EVALUATION" && dependency.ObjectID == expectedEvaluation)
			for _, policy := range report.Assessment.Evidence {
				if dependency.Kind == "POLICY_FACT" && policy.ID == dependency.ObjectID && policy.Policy != nil && policy.Policy.MinimumImprovementPercent != nil && *policy.Policy.MinimumImprovementPercent == facts.WhatIf.CandidateOutcome.RecommendationThresholdPercent {
					foundPolicy = true
				}
			}
		}
	}
	if !foundFinding || !foundEvaluation || !foundPolicy {
		t.Fatal("derived finding lacks exact evaluation/policy estimate evidence")
	}
	for _, claim := range report.Recommendations[0].Rationale.Observations {
		if claim.Code == issue.Code && (claim.Basis != "INTERNAL_MODEL" || claim.ClaimStrength != "ESTIMATE") {
			t.Fatal("model finding became an observed fact")
		}
	}
	second := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
	a, _ := json.Marshal(report)
	b, _ := json.Marshal(second)
	after, _ := json.Marshal(facts)
	opportunityAfter, _ := json.Marshal(facts.opportunities)
	if string(a) != string(b) || string(before) != string(after) || string(opportunityBefore) != string(opportunityAfter) {
		t.Fatal("report build is nondeterministic or mutates input")
	}
}

func TestOpportunityImprovementRejectionGates(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*OptimizeResult)
	}{
		{"below_policy", func(f *OptimizeResult) { f.WhatIf.CandidateOutcome.Decision = CandidateDecisionNotRecommended }},
		{"unselected", func(f *OptimizeResult) { f.WhatIf.SelectedSuggestions = nil }},
		{"unused", func(f *OptimizeResult) { f.WhatIf.Candidate.Accesses = nil }},
		{"unknown_binding", func(f *OptimizeResult) { f.opportunities[0].Target.QueryBlockID = 0 }},
		{"wrong_alias", func(f *OptimizeResult) { f.opportunities[0].Target.TableAlias = "unrelated" }},
		{"missing_exact_mapping", func(f *OptimizeResult) { f.WhatIf.appliedDesign = nil; f.WhatIf.CandidateOutcome.SelectedDesign = nil }},
		{"wrong_physical_keys", func(f *OptimizeResult) { f.WhatIf.appliedDesign[0].Columns = []string{"unrelated"} }},
		{"missing_provenance", func(f *OptimizeResult) {
			for i := range f.WhatIf.CandidateOutcome.Candidates {
				f.WhatIf.CandidateOutcome.Candidates[i].Sources = nil
			}
		}},
		{"invalid_cost", func(f *OptimizeResult) { f.WhatIf.Candidate.TotalCost = math.NaN() }},
		{"zero_baseline", func(f *OptimizeResult) { f.WhatIf.Baseline.TotalCost = 0 }},
		{"zero_candidate", func(f *OptimizeResult) { f.WhatIf.Candidate.TotalCost = 0 }},
		{"local_scope", func(f *OptimizeResult) { f.WhatIf.Scope = "LOCAL_ACCESS" }},
		{"different_model", func(f *OptimizeResult) { f.WhatIf.CandidateOutcome.SelectedDesign.Model.Version = "other" }},
		{"unknown_statistics", func(f *OptimizeResult) { f.WhatIf.CandidateOutcome.SelectedDesign.StatisticsIdentity = "" }},
		{"missing_stats", func(f *OptimizeResult) { f.WhatIf.Status = StatusNotEvaluableStats }},
		{"unconditioned_first_match", func(f *OptimizeResult) { f.WhatIf.Candidate.FirstMatchUsesUnconditionedFanout = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := evaluatedOpportunityFacts(t, 0)
			tc.alter(f)
			r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
			if err := r.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if len(r.Issues) != 0 {
				t.Fatalf("unqualified opportunity promoted: %+v", r.Issues)
			}
		})
	}
}

func TestFirstMatchPublicationNoticeLanguage(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "common", "zh.toml")); err != nil {
		t.Fatal(err)
	}
	facts := evaluatedOpportunityFacts(t, 0)
	facts.Language = ""
	facts.WhatIf.Candidate.FirstMatchUsesUnconditionedFanout = true
	for _, tc := range []struct{ language, want string }{
		{"", "actual probe keys may have a different distribution"},
		{"zh-CN", "实际传入的探测键可能具有不同分布"},
	} {
		t.Run(tc.language, func(t *testing.T) {
			options := analysis.ResolveRequestOptions(analysis.WithLanguage(tc.language))
			r := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED"}, options, catalog)
			for _, n := range r.Assessment.Evaluations[0].Limitations {
				if n.Code == firstMatchPublicationCode && strings.Contains(n.Message.Text, tc.want) {
					return
				}
			}
			t.Fatalf("missing localized FirstMatch evidence notice: %+v", r.Assessment.Evaluations[0].Limitations)
		})
	}
}

func TestOpportunityImprovementLanguagesAndSeverity(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatal(err)
	}
	var id string
	for _, lang := range []string{"", "en", "fr-FR", "zh-CN"} {
		f := evaluatedOpportunityFacts(t, 0)
		f.Language = lang
		f.improvementSeverity = opportunitySeverity(analysis.SeverityPolicy{Overrides: map[string]analysis.Severity{"table_index": analysis.SeverityWarning, string(IssueIndexDesignImprovement): analysis.SeverityNotice}})
		r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED", Language: lang}, analysis.RequestOptions{}, catalog)
		if len(r.Issues) != 1 {
			t.Fatalf("missing localized issue for %q", lang)
		}
		issue := r.Issues[0]
		want := "internal cost model"
		wantTitle := "Better index design found"
		if lang == "zh-CN" {
			want = "内部成本模型"
			wantTitle = "发现更优索引设计"
		}
		if !strings.Contains(issue.Description.Text, want) || issue.Title.Text != wantTitle || issue.Severity != analysis.SeverityNotice {
			t.Fatalf("incorrect translation or severity: %+v", issue)
		}
		if id != "" && id != issue.ID {
			t.Fatal("language changed issue identity")
		}
		id = issue.ID
	}
}

func reevaluateOpportunityFacts(t *testing.T, f *OptimizeResult, threshold float64) {
	t.Helper()
	_, ctx, info := buildORIndexMergeContext(t, f.SQL)
	addGlobalCostExistingIndex(info, "idx_a", []string{"no_index_col_a"}, 100)
	ctx.OptimizationConfig.MinImprovementPercent = threshold
	f.WhatIf = computeWhatIfEvaluation(ctx, collectEvaluationInputs(f.Issues, f.opportunities))
}

func TestOpportunityImprovementThresholdUsesUnroundedEvaluatorPolicy(t *testing.T) {
	f := evaluatedOpportunityFacts(t, 0)
	threshold := improvementPercent(f.WhatIf.Baseline.TotalCost, f.WhatIf.Candidate.TotalCost)
	for _, tc := range []struct {
		name      string
		threshold float64
		want      int
	}{
		{"equal", threshold, 1}, {"above_same_display", math.Nextafter(threshold, math.Inf(1)), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reevaluateOpportunityFacts(t, f, tc.threshold)
			r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
			if err := r.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if len(r.Issues) != tc.want {
				t.Fatalf("issues=%d threshold=%v", len(r.Issues), tc.threshold)
			}
		})
	}
}

func TestOpportunityImprovementSharesPhysicalCandidateWithDiagnosis(t *testing.T) {
	f := evaluatedOpportunityFacts(t, 0)
	o := f.opportunities[0]
	s := *o.Suggestions[0]
	s.ID = "diagnostic-suggestion"
	s.IssueID = "diagnostic"
	f.Issues = []*Issue{{ID: "diagnostic", Rule: "table_index", Category: IssueCategoryIndex, Type: IssueJoinNoIndex, Severity: analysis.SeverityWarning, Database: o.Target.Relation.Database, Table: o.Target.Relation.Table, TableAlias: o.Target.TableAlias, QueryBlockID: o.Target.QueryBlockID, Clause: o.Target.Clause, Suggestions: []*Suggestion{&s}, sourceTable: o.binding.sourceTable}}
	reevaluateOpportunityFacts(t, f, 0)
	if len(f.WhatIf.CandidateOutcome.Candidates) != 1 || len(f.WhatIf.CandidateOutcome.Candidates[0].Sources) != 2 {
		t.Fatal("equivalent physical candidate was evaluated twice or lost origins")
	}
	r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
	if err := r.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(r.Issues) != 2 || len(r.Assessment.Candidates) != 1 || len(r.Recommendations) != 1 || len(r.Recommendations[0].IssueIDs) != 2 {
		t.Fatalf("diagnosis and improvement must share one recommendation: issues=%d candidates=%d recommendations=%+v", len(r.Issues), len(r.Assessment.Candidates), r.Recommendations)
	}
}

func TestOpportunityImprovementCombinedIndexAndHint(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000, "status": 2})
	addGlobalCostExistingIndex(info, "idx_status", []string{"status"}, 2)
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders FORCE INDEX (idx_status) WHERE status = 1 AND user_id = 42", map[string]*db.TableInfo{"orders": info})
	ctx.OptimizationConfig = DefaultOptimizationConfig()
	ctx.OptimizationConfig.MinImprovementPercent = 0
	table := ctx.physicalTables()[0]
	o := newIndexOpportunity(table)
	s := buildIndexSuggestion(&AdvisorContext{AnalyzeContext: ctx}, "orders", &candidateIndex{columnNames: []string{"user_id", "status"}}, "", info)
	if s == nil {
		t.Fatal("missing structured suggestion")
	}
	hint := cost.BuildPlanConstraints(ctx.VTable).IndexHints[0]
	s.Actions = append(s.Actions, &SugAction{Type: SugRemoveForce})
	s.HintChanges = []SuggestionHintChange{{HintID: hint.ID, Operation: HintChangeRemove, Table: "orders", HintType: "FORCE", HintScope: "ALL", IndexNames: []string{"idx_status"}}}
	o.Suggestions = []*Suggestion{s}
	f := &OptimizeResult{SQL: ctx.SQL, Database: ctx.Schema, Language: "en", Status: AnalysisStatusComplete, TablesAnalyzed: extractRelationRefs(ctx), opportunities: []*OptimizationOpportunity{o}}
	f.WhatIf = computeWhatIfEvaluation(ctx, collectEvaluationInputs(nil, f.opportunities))
	r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
	if err := r.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(r.Issues) != 1 || len(r.Recommendations) != 1 || len(r.Recommendations[0].Actions) != 2 || !strings.Contains(r.Issues[0].Description.Text, "complete recommended action set") {
		t.Fatalf("compound benefit lost or split: issues=%+v recommendations=%+v", r.Issues, r.Recommendations)
	}
	for _, a := range r.Recommendations[0].Actions {
		if a.Execution.SQL != "" {
			t.Fatal("compound model evidence must not grant execution")
		}
	}
}

func TestOpportunityImprovementMaterializationIsIdempotentAndEstimateSafe(t *testing.T) {
	f := evaluatedOpportunityFacts(t, 0)
	r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
	before, _ := json.Marshal(r)
	p := &publicReportProjector{report: r, facts: f, catalog: sqli18n.NewCatalog()}
	p.projectOpportunityImprovementIssues()
	analysisreport.Finalize(r)
	after, _ := json.Marshal(r)
	if string(before) != string(after) {
		t.Fatal("repeated materialization changed report")
	}
	eid := r.Recommendations[0].Benefit.Assessments[0].EvaluationID
	analysisreport.ProjectProposalBenefits(r, sqli18n.NewCatalog(), eid, canPublishMySQLBenefit)
	for _, rec := range r.Recommendations {
		for _, claim := range rec.Rationale.Observations {
			if claim.Code == string(IssueIndexDesignImprovement) && (claim.Basis != "INTERNAL_MODEL" || claim.ClaimStrength != "ESTIMATE") {
				t.Fatal("shared rationale builder relabeled a model estimate")
			}
		}
	}
}

func TestOpportunityImprovementMergeDoesNotBorrowBenefit(t *testing.T) {
	left := evaluatedOpportunityFacts(t, 0)
	right := evaluatedOpportunityFacts(t, 0)
	o := right.opportunities[0]
	s := *o.Suggestions[0]
	index := *s.Index
	index.KeyParts = []IndexKeyPart{{Column: "no_index_col_b"}, {Column: "no_index_col_a"}}
	s.Index = &index
	s.ID = "unevaluated-alternative"
	o.Suggestions = []*Suggestion{&s}
	merged := Merge(left, right)
	r := BuildPublicReport(merged, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
	if err := r.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(r.Issues) != 1 || len(r.Assessment.Candidates) != 2 {
		t.Fatal("merge lost retained evaluated design or alternative")
	}
	for _, c := range r.Assessment.Candidates {
		if c.Disposition != "RECOMMENDED" && len(c.IssueIDs) != 0 {
			t.Fatal("unevaluated merged opportunity borrowed the selected benefit")
		}
	}
}

func BenchmarkOpportunityReportAssembly(b *testing.B) {
	// Build a small fully recorded report without any database or estimator work.
	f := evaluatedOpportunityFacts(b, 0)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
	}
}

type opportunityOnlyTestRule struct{ result *RuleResult }

func (r opportunityOnlyTestRule) Name() string                        { return "opportunity_test" }
func (r opportunityOnlyTestRule) SubRules() []string                  { return nil }
func (r opportunityOnlyTestRule) Requires() AnalyzerRequires          { return RequiresAST }
func (r opportunityOnlyTestRule) Analyze(*AnalyzeContext) *RuleResult { return r.result }

func TestOpportunityOnlyRuleSurvivesDiagnosticProcessingAndSerialization(t *testing.T) {
	f := evaluatedOpportunityFacts(t, 0)
	rule := opportunityOnlyTestRule{&RuleResult{Rule: "opportunity_test", Opportunities: f.opportunities}}
	ctx := &AnalyzeContext{}
	results := runConnectedRules(ctx, []Rule{rule})
	if len(results) != 1 || len(flattenRuleResults(results)) != 0 {
		t.Fatal("scheduler dropped opportunity-only output or invented diagnoses")
	}
	snapshot := collectRuleOpportunities(results)
	results[0].Opportunities = nil
	if len(snapshot) != 1 || len(snapshot[0].Suggestions) == 0 {
		t.Fatal("diagnostic replacement erased opportunity snapshot")
	}
	encoded, _ := json.Marshal(RuleResult{Rule: "opportunity_test", Opportunities: snapshot})
	if strings.Contains(string(encoded), "Opportunities") || strings.Contains(string(encoded), "opportunity/") {
		t.Fatal("private rule opportunities leaked into serialization")
	}
	ctx.EnabledRules = map[string]bool{"other_rule": true}
	if len(runConnectedRules(ctx, []Rule{rule})) != 0 {
		t.Fatal("disabled rule ran")
	}
	wire, _ := json.Marshal(f.WhatIf)
	if !strings.Contains(string(wire), "opportunity_id") {
		t.Fatal("legacy candidate provenance lost the opportunity origin")
	}
	for _, o := range f.opportunities {
		for _, s := range o.Suggestions {
			if s.IssueID != "" {
				t.Fatal("opportunity ID used as a diagnosis ID")
			}
		}
	}
}

func TestOpportunityUnsupportedKindAndBindingFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*OptimizationOpportunity)
		code  string
	}{
		{"unsupported_kind", func(o *OptimizationOpportunity) { o.Kind = "FUTURE_KIND" }, "UNSUPPORTED_OPPORTUNITY_KIND"},
		{"unsupported_key", func(o *OptimizationOpportunity) { o.Suggestions[0].Index.KeyParts[0].Descending = true }, "UNSUPPORTED_INDEX_DEFINITION"},
		{"unbound_target", func(o *OptimizationOpportunity) { o.Target.QueryBlockID = 999 }, "RELATION_UNRESOLVED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := evaluatedOpportunityFacts(t, 0)
			tc.alter(f.opportunities[0])
			reevaluateOpportunityFacts(t, f, 0)
			found := false
			for _, reason := range f.WhatIf.CandidateOutcome.Reasons {
				found = found || reason.Code == tc.code
			}
			if !found || len(f.WhatIf.SelectedSuggestions) != 0 {
				t.Fatalf("missing closed failure %s: %+v", tc.code, f.WhatIf.CandidateOutcome)
			}
		})
	}
}

func TestOpportunityImprovementStaticAndIncompleteSearch(t *testing.T) {
	f := evaluatedOpportunityFacts(t, 0)
	static := BuildPublicReport(f, analysis.AnalysisContext{Mode: "STATIC"}, analysis.RequestOptions{}, nil)
	if len(static.Issues) != 0 {
		t.Fatal("static report promoted connected model findings")
	}
	f.WhatIf.CandidateOutcome.Search.Truncated = true
	r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
	if len(r.Issues) != 1 {
		t.Fatal("accepted bounded-search design lost its qualified finding")
	}
	found := false
	for _, e := range r.Assessment.Evaluations {
		for _, n := range e.Limitations {
			found = found || n.Code == "SEARCH_INCOMPLETE"
		}
	}
	if !found {
		t.Fatal("bounded-search limitation was lost")
	}
}

func TestOpportunityImprovementMultipleIndexesHaveOneCombinedFinding(t *testing.T) {
	pt, ctx, info := buildORIndexMergeContext(t, "SELECT * FROM users WHERE no_index_col_a = 123 OR no_index_col_b = 23")
	diagnoses := indexIssuesAfterDedup(t, ctx, pt, info)
	o := newIndexOpportunity(pt)
	for _, s := range diagnoses[0].Suggestions {
		v := *s
		v.IssueID = ""
		o.Suggestions = append(o.Suggestions, &v)
	}
	f := &OptimizeResult{SQL: ctx.SQL, Database: ctx.Schema, Language: "en", Status: AnalysisStatusComplete, TablesAnalyzed: extractRelationRefs(ctx), opportunities: []*OptimizationOpportunity{o}}
	f.WhatIf = computeWhatIfEvaluation(ctx, collectEvaluationInputs(nil, f.opportunities))
	if len(f.WhatIf.SelectedSuggestions) != 2 {
		t.Fatal("fixture did not select both OR indexes")
	}
	r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
	if err := r.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(r.Issues) != 1 || len(r.Recommendations) != 1 || len(r.Recommendations[0].Actions) != 2 || len(r.Recommendations[0].Benefit.Assessments) != 1 {
		t.Fatalf("combined model benefit duplicated or lost: issues=%+v recommendations=%+v", r.Issues, r.Recommendations)
	}
	if !strings.Contains(r.Issues[0].Description.Text, "not the independent benefit") {
		t.Fatal("compound finding misattributes benefit")
	}
	for _, c := range r.Assessment.Candidates {
		if len(c.IssueIDs) != 1 || c.IssueIDs[0] != r.Issues[0].ID {
			t.Fatal("participating index lost its combined finding link")
		}
	}
	before, _ := json.Marshal(r)
	o.Suggestions[0], o.Suggestions[1] = o.Suggestions[1], o.Suggestions[0]
	after, _ := json.Marshal(BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil))
	if string(before) != string(after) {
		t.Fatal("suggestion traversal order changed the report")
	}
}

func TestOpportunityPureHintRemovalDoesNotCreateIndexFinding(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000, "status": 2})
	addGlobalCostExistingIndex(info, "idx_status", []string{"status"}, 2)
	addGlobalCostExistingIndex(info, "idx_user", []string{"user_id"}, 10000)
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders FORCE INDEX (idx_status) WHERE status = 1 AND user_id = 42", map[string]*db.TableInfo{"orders": info})
	hint := cost.BuildPlanConstraints(ctx.VTable).IndexHints[0]
	o := newIndexOpportunity(ctx.physicalTables()[0])
	o.Suggestions = []*Suggestion{{ID: "remove-hint", Table: "orders", Actions: []*SugAction{{Type: SugRemoveForce}}, HintChanges: []SuggestionHintChange{{HintID: hint.ID, Operation: HintChangeRemove, Table: "orders"}}}}
	f := &OptimizeResult{SQL: ctx.SQL, Database: ctx.Schema, Language: "en", Status: AnalysisStatusComplete, TablesAnalyzed: extractRelationRefs(ctx), opportunities: []*OptimizationOpportunity{o}}
	f.WhatIf = computeWhatIfEvaluation(ctx, collectEvaluationInputs(nil, f.opportunities))
	if len(f.WhatIf.SelectedSuggestions) != 1 {
		t.Fatal("fixture must recommend the pure hint change")
	}
	r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
	if err := r.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(r.Issues) != 0 {
		t.Fatal("pure hint removal became an index-design improvement")
	}
}

func TestOpportunityBindingPreservesCaseSensitiveRelations(t *testing.T) {
	ctx := buildMode0Context(t, "SELECT a.id, b.id FROM Foo a JOIN foo b ON a.id=b.id", "Shop")
	var opportunities []*OptimizationOpportunity
	for _, table := range ctx.physicalTables() {
		o := newIndexOpportunity(table)
		o.Suggestions = []*Suggestion{{ID: o.ID + "-index", Database: "Shop", Table: table.GetRealNameO(), Actions: []*SugAction{{Type: SugCreateIndex}}, IndexColumns: []string{"id"}}}
		input := collectEvaluationInputs(nil, []*OptimizationOpportunity{o})[0]
		if !bindOpportunityOrigin(ctx, &input.Origin, input.Suggestion) {
			t.Fatalf("case-sensitive binding failed for %s", table.GetRealNameO())
		}
		if input.Origin.binding.relationKey != relationKeyOf(table) || o.Target.Relation.Database != "Shop" {
			t.Fatal("binding lost canonical or display identity")
		}
		opportunities = append(opportunities, o)
	}
	if len(opportunities) != 2 || len(mergeOpportunities(nil, opportunities)) != 2 || opportunities[0].ID == opportunities[1].ID {
		t.Fatal("distinct case-sensitive opportunities collapsed")
	}
}

func TestOpportunityBoundSourcesSurvivePhysicalDedup(t *testing.T) {
	ctx := unionDesignContext(t)
	var opportunities []*OptimizationOpportunity
	for _, table := range ctx.physicalTables() {
		if table.GetRealNameL() != "order_items" {
			continue
		}
		o := newIndexOpportunity(table)
		s := buildIndexSuggestion(&AdvisorContext{AnalyzeContext: ctx}, "order_items", &candidateIndex{columnNames: []string{"sku_id"}}, "", ctx.TableInfoOf(table))
		if s == nil {
			t.Fatal("missing bound source suggestion")
		}
		o.Suggestions = []*Suggestion{s}
		opportunities = append(opportunities, o)
	}
	inputs := collectEvaluationInputs(nil, opportunities)
	groups, _, _ := collectGlobalIndexCandidates(ctx, inputs, nil)
	if len(groups) != 1 || len(groups[0].Candidates) != 1 {
		t.Fatal("equivalent physical opportunities were not deduplicated")
	}
	sources := groups[0].Candidates[0].Sources
	if len(sources) != 2 || sources[0].OpportunityID == sources[1].OpportunityID || sources[0].QueryBlockID == sources[1].QueryBlockID {
		t.Fatalf("bound source occurrences collapsed: %+v", sources)
	}
	for _, source := range sources {
		if source.IssueID != "" || len(source.Predicates) == 0 {
			t.Fatal("opportunity source lost predicate provenance or acquired a dummy issue ID")
		}
	}
	inputs[0], inputs[1] = inputs[1], inputs[0]
	reversed, _, _ := collectGlobalIndexCandidates(ctx, inputs, nil)
	a, _ := json.Marshal(sources)
	b, _ := json.Marshal(reversed[0].Candidates[0].Sources)
	if string(a) != string(b) {
		t.Fatal("input traversal order changed bound provenance")
	}
}
