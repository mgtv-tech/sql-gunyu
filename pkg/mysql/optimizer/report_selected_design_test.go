package optimizer

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisreport"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

func selectedDesignFacts() *OptimizeResult {
	f := coveringBenefitFacts()
	first := f.Issues[0].Suggestions[0]
	second := *first
	second.ID = "index-second"
	second.Index = &IndexSpec{Schema: "fixture", Table: "items", Name: "idx_other", Method: "BTREE", KeyParts: []IndexKeyPart{{Column: "other_id"}}}
	issue := *f.Issues[0]
	issue.Columns = []string{"other_id"}
	issue.Suggestions = []*Suggestion{&second}
	f.Issues = append(f.Issues, &issue)
	f.WhatIf.SelectedSuggestions = append(f.WhatIf.SelectedSuggestions, second.ID)
	f.WhatIf.appliedDesign = append(f.WhatIf.appliedDesign, recordedDesign{SuggestionID: second.ID, Database: "fixture", Table: "items", Name: "idx_other", Columns: []string{"other_id"}})
	f.WhatIf.CandidateOutcome = &CandidateOutcome{}
	for i, s := range []*Suggestion{first, &second} {
		columns := []string{}
		for _, k := range s.Index.KeyParts {
			columns = append(columns, k.Column)
		}
		f.WhatIf.CandidateOutcome.Candidates = append(f.WhatIf.CandidateOutcome.Candidates, CandidateDecisionRecord{
			SuggestionID: s.ID,
			IndependentEvaluation: &CandidateScenario{Status: "EVALUATED", DesignFingerprint: s.ID, Model: f.WhatIf.Model,
				StatisticsIdentity: "fixture-statistics", BaselineDesignFingerprint: "fixture-catalog",
				Plan:    &ModelPlanEstimate{TotalCost: float64(70 + i*10)},
				Actions: []CandidateScenarioAction{{CandidateID: s.ID, Database: "fixture", Table: "items", Index: &WhatIfCandidateIndex{Name: s.Index.Name, Columns: columns}}}},
		})
	}
	return f
}

func TestSelectedDesignRemainsPrimaryWithIndependentComparisons(t *testing.T) {
	var expected []byte
	for _, reverse := range []bool{false, true} {
		f := selectedDesignFacts()
		if reverse {
			f.Issues[0], f.Issues[1] = f.Issues[1], f.Issues[0]
		}
		before, _ := json.Marshal(f)
		r := BuildPublicReport(f, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
		if err := r.ValidateReferences(); err != nil {
			t.Fatal(err)
		}
		if len(r.Recommendations) != 1 || len(r.Recommendations[0].Actions) != 2 {
			t.Fatalf("selected combination was split: %+v", r.Recommendations)
		}
		rec := r.Recommendations[0]
		if len(rec.Benefit.Assessments) != 1 || len(rec.Benefit.Assessments[0].ActionIDs) != 2 {
			t.Fatal("independent benefits leaked into the combined proposal")
		}
		if got := *rec.Benefit.Assessments[0].Metrics[0].Candidate; got != 50 {
			t.Fatalf("primary cost=%v, want selected cost 50", got)
		}
		if len(r.Assessment.Evaluations) != 3 {
			t.Fatal("independent comparisons were discarded")
		}
		for _, e := range r.Assessment.Evaluations {
			if !e.Comparable() {
				t.Fatalf("comparison evidence was lost: %s", e.ID)
			}
		}
		for _, n := range rec.Limitations {
			if n.Code == "COMBINED_EFFECT_NOT_EVALUATED" {
				t.Fatal("evaluated combination was labeled unevaluated")
			}
		}
		after, _ := json.Marshal(f)
		if string(before) != string(after) {
			t.Fatal("projection mutated optimizer facts")
		}
		wire, _ := json.Marshal(r)
		if expected != nil && string(wire) != string(expected) {
			t.Fatal("issue order changed the selected proposal")
		}
		expected = wire
	}
}

func TestSelectedDesignMissingMappingDoesNotInventCombinedBenefit(t *testing.T) {
	f := selectedDesignFacts()
	f.WhatIf.appliedDesign[1].Columns = []string{"unmapped"}
	r := BuildPublicReport(f, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
	if err := r.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	for _, rec := range r.Recommendations {
		for _, a := range rec.Benefit.Assessments {
			if len(a.ActionIDs) > 1 {
				t.Fatal("unmapped selected design received a combined benefit")
			}
		}
	}
}

func TestCandidateExplorationPreservesLocalizedOutcome(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "zh-CN", "", "fr-FR"} {
		f := coveringBenefitFacts()
		f.Language = "en"
		i := f.Issues[0]
		i.QueryBlockID, i.TableAlias, i.Clause = 2, "i", "PLAN"
		f.WhatIf.SelectedSuggestions = nil
		f.WhatIf.RejectedSuggestions = []WhatIfSuggestionRejection{{SuggestionID: i.Suggestions[0].ID, Code: WhatIfRejectionBelowRecommendationThreshold,
			ReasonRef: NewMessageRef(OptWhatIfBelowRecommendationThresholdReason, map[string]any{"ImprovementPercent": "0.375596", "ThresholdPercent": "5.26"})}}
		moveIssuesToOpportunities(f)
		r := BuildPublicReport(f, analysis.AnalysisContext{Language: lang}, analysis.RequestOptions{}, catalog)
		if err := r.ValidateReferences(); err != nil {
			t.Fatal(err)
		}
		if len(r.Issues) != 0 || len(r.Assessment.Candidates) != 1 {
			t.Fatal("exploration created a diagnosis or lost a candidate")
		}
		c := r.Assessment.Candidates[0]
		keys := c.Actions[0].Index.Keys
		if len(keys) != 2 || keys[0].Column != "category_id" || keys[1].Column != "price" {
			t.Fatal("ordered physical design was lost")
		}
		if c.Disposition != "REJECTED" || c.FinalDecision.ReasonCode != string(WhatIfRejectionBelowRecommendationThreshold) {
			t.Fatal("candidate decision changed")
		}
		message := c.FinalDecision.Message
		if strings.Contains(message.Text, "made actionable") || strings.Contains(message.Text, "可执行建议") {
			t.Fatalf("unfriendly decision: %s", message.Text)
		}
		if !strings.Contains(message.Text, "0.4%") || !strings.Contains(message.Text, "5.26%") || message.Ref.Args["ImprovementPercent"] != "0.375596" {
			t.Fatalf("display rounding changed evidence: %+v", message)
		}
		wire, err := json.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		var restored analysis.Message
		if err := json.Unmarshal(wire, &restored); err != nil {
			t.Fatal(err)
		}
		text := analysisreport.Render(catalog, "en", restored.Ref)
		if !strings.Contains(text, "0.4%") || strings.Contains(text, "{{") {
			t.Fatalf("persisted decision cannot be localized: %s", text)
		}
	}
}

func TestEquivalentOpportunitiesRetainAllSourceLocations(t *testing.T) {
	f := coveringBenefitFacts()
	first := f.Issues[0]
	first.ID, first.QueryBlockID, first.TableAlias = "first", 1, "a"
	duplicate := *first
	duplicate.ID, duplicate.QueryBlockID, duplicate.TableAlias = "second", 2, "b"
	s := *first.Suggestions[0]
	s.ID = "duplicate"
	duplicate.Suggestions = []*Suggestion{&s}
	f.Issues = append(f.Issues, &duplicate)
	f.WhatIf.CandidateOutcome = &CandidateOutcome{Candidates: []CandidateDecisionRecord{{SuggestionID: first.Suggestions[0].ID,
		Sources: []CandidateSource{{IssueID: first.ID, SuggestionID: first.Suggestions[0].ID}, {IssueID: duplicate.ID, SuggestionID: s.ID}},
	}}}
	moveIssuesToOpportunities(f)
	r := BuildPublicReport(f, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
	if err := r.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(r.Issues) != 0 || len(r.Assessment.Candidates) != 1 || len(r.Recommendations) != 1 {
		t.Fatal("equivalent physical opportunities changed")
	}
	c := r.Assessment.Candidates[0]
	blocks := map[string]bool{}
	for _, target := range c.Targets {
		blocks[target.QueryBlockID] = true
	}
	if len(c.Targets) != 2 || !blocks["1"] || !blocks["2"] {
		t.Fatalf("lost source locations: %+v", c.Targets)
	}
	if len(c.IssueIDs) != 0 || len(r.Recommendations[0].IssueIDs) != 0 {
		t.Fatal("optional designs reference nonexistent problems")
	}
}

func TestCandidateOpportunitiesPreserveDifferentKeyOrders(t *testing.T) {
	f := coveringBenefitFacts()
	first := f.Issues[0]
	other := *first
	other.ID = "other-source"
	s := *first.Suggestions[0]
	s.ID = "reordered"
	index := *s.Index
	index.KeyParts = []IndexKeyPart{{Column: "price"}, {Column: "category_id"}}
	s.Index = &index
	other.Suggestions = []*Suggestion{&s}
	f.Issues = append(f.Issues, &other)
	moveIssuesToOpportunities(f)
	r := BuildPublicReport(f, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
	if err := r.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(r.Issues) != 0 || len(r.Assessment.Candidates) != 2 || r.Assessment.Candidates[0].ID == r.Assessment.Candidates[1].ID {
		t.Fatal("different key orders collapsed")
	}
	if r.Assessment.Candidates[0].Actions[0].Index.Keys[0].Column == r.Assessment.Candidates[1].Actions[0].Index.Keys[0].Column {
		t.Fatal("physical key order was lost")
	}
}

func TestDowngradedMultiActionSelectedDesignCombinesWithoutUnevaluatedNotice(t *testing.T) {
	t.Run("interval crossing downgrades joint design into one advisory proposal", func(t *testing.T) {
		f := selectedDesignFacts()
		f.WhatIf.Baseline = ModelPlanEstimate{
			TotalCost:       1000,
			CostLower:       900,
			CostUpper:       1000,
			HasCostInterval: true,
		}
		f.WhatIf.Candidate = ModelPlanEstimate{
			TotalCost:       880,
			CostLower:       880,
			CostUpper:       880,
			HasCostInterval: true,
		}
		f.WhatIf.CandidateOutcome.RecommendationThresholdPercent = 5.2631578947368425

		r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED", Language: "en"}, analysis.RequestOptions{}, nil)
		if err := r.ValidateReferences(); err != nil {
			t.Fatal(err)
		}
		if len(r.Recommendations) != 1 {
			t.Fatalf("expected 1 combined advisory recommendation, got %d: %+v", len(r.Recommendations), r.Recommendations)
		}
		rec := r.Recommendations[0]
		if len(rec.Actions) != 2 {
			t.Fatalf("combined downgraded recommendation lost actions: %+v", rec.Actions)
		}
		if rec.Decision.Outcome != "ADVISE" || rec.Decision.Code != costIntervalCrossesThresholdCode {
			t.Fatalf("unexpected decision: %+v", rec.Decision)
		}
		if rec.Benefit.Status == "QUANTIFIED" || len(rec.Benefit.Assessments) != 0 {
			t.Fatalf("downgraded joint design must not publish quantified benefit: %+v", rec.Benefit)
		}
		if len(rec.Benefit.Limitations) != 1 || rec.Benefit.Limitations[0].Code != costIntervalCrossesThresholdCode {
			t.Fatalf("combined downgraded recommendation must deduplicate Benefit.Limitations: %+v", rec.Benefit.Limitations)
		}
		for _, a := range rec.Actions {
			if a.Execution.Availability != "ADVISORY_ONLY" || a.Execution.SQL != "" {
				t.Fatalf("downgraded joint design must keep execution closed: %+v", a.Execution)
			}
		}
		for _, n := range rec.Limitations {
			if n.Code == "COMBINED_EFFECT_NOT_EVALUATED" {
				t.Fatalf("evaluated joint design was contradicting itself with COMBINED_EFFECT_NOT_EVALUATED: %+v", rec.Limitations)
			}
		}
		if len(rec.Provenance.EvaluationIDs) != 1 {
			t.Fatalf("expected provenance to point to the joint evaluation only, got %+v", rec.Provenance.EvaluationIDs)
		}
	})

	t.Run("loose scan missing conditional evidence downgrades joint design into one advisory proposal", func(t *testing.T) {
		f := selectedDesignFacts()
		f.WhatIf.Candidate.LooseScanUsesRowMarginal = true
		f.WhatIf.CandidateOutcome.RecommendationThresholdPercent = 5.2631578947368425

		r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED", Language: "en"}, analysis.RequestOptions{}, nil)
		if err := r.ValidateReferences(); err != nil {
			t.Fatal(err)
		}
		if len(r.Recommendations) != 1 || len(r.Recommendations[0].Actions) != 2 {
			t.Fatalf("expected 1 combined 2-action advisory proposal, got %+v", r.Recommendations)
		}
		rec := r.Recommendations[0]
		if rec.Decision.Outcome != "ADVISE" || rec.Decision.Code != looseScanPublicationCode ||
			rec.Benefit.Status == "QUANTIFIED" || len(rec.Benefit.Assessments) != 0 {
			t.Fatalf("unexpected downgraded proposal state: %+v", rec)
		}
		if len(rec.Benefit.Limitations) != 1 || rec.Benefit.Limitations[0].Code != looseScanPublicationCode {
			t.Fatalf("combined downgraded recommendation must deduplicate Benefit.Limitations: %+v", rec.Benefit.Limitations)
		}
		for _, n := range rec.Limitations {
			if n.Code == "COMBINED_EFFECT_NOT_EVALUATED" {
				t.Fatalf("evaluated joint design must not emit COMBINED_EFFECT_NOT_EVALUATED: %+v", rec.Limitations)
			}
		}
	})

	t.Run("multiple publication restrictions are all retained on single and combined proposals", func(t *testing.T) {
		f := coveringBenefitFacts()
		f.WhatIf.Candidate.FirstMatchUsesUnconditionedFanout = true
		f.WhatIf.Baseline = ModelPlanEstimate{
			TotalCost:                         1000,
			CostLower:                         900,
			CostUpper:                         1000,
			HasCostInterval:                   true,
			FirstMatchUsesUnconditionedFanout: true,
		}
		f.WhatIf.Candidate.TotalCost = 880
		f.WhatIf.Candidate.CostLower = 880
		f.WhatIf.Candidate.CostUpper = 880
		f.WhatIf.Candidate.HasCostInterval = true
		f.WhatIf.RecommendationThresholdPercent = 5.2631578947368425

		r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED", Language: "en"}, analysis.RequestOptions{}, nil)
		if err := r.ValidateReferences(); err != nil {
			t.Fatal(err)
		}
		if len(r.Recommendations) != 1 {
			t.Fatalf("expected 1 advisory recommendation, got %d", len(r.Recommendations))
		}
		rec := r.Recommendations[0]
		if rec.Decision.Outcome != "ADVISE" || rec.Decision.Code != firstMatchPublicationCode {
			t.Fatalf("unexpected primary decision: %+v", rec.Decision)
		}
		var codes []string
		for _, n := range rec.Benefit.Limitations {
			codes = append(codes, n.Code)
		}
		want := []string{
			firstMatchPublicationCode,
			baselineFirstMatchPublicationCode,
			costIntervalCrossesThresholdCode,
		}
		if len(codes) != len(want) {
			t.Fatalf("Benefit.Limitations codes = %v, want %v", codes, want)
		}
		for i := range want {
			if codes[i] != want[i] {
				t.Fatalf("Benefit.Limitations[%d] = %q, want %q (all=%v)", i, codes[i], want[i], codes)
			}
		}
	})
}
