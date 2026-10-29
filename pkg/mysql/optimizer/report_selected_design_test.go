package optimizer

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/internal/analysisreport"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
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

func TestCandidateIssueShowsOrderedIndexLocationAndOutcome(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "zh-CN", "", "fr-FR"} {
		f := coveringBenefitFacts()
		f.Language = "en"
		i := f.Issues[0]
		i.Type, i.QueryBlockID, i.TableAlias, i.Clause = IssuePoorSelectivity, 2, "i", "PLAN"
		i.MessageRef = NewMessageRef(OptBetterIndexFoundMessage, map[string]any{"Table": "items"})
		f.WhatIf.SelectedSuggestions = nil
		f.WhatIf.RejectedSuggestions = []WhatIfSuggestionRejection{{SuggestionID: i.Suggestions[0].ID, Code: WhatIfRejectionBelowRecommendationThreshold,
			ReasonRef: NewMessageRef(OptWhatIfBelowRecommendationThresholdReason, map[string]any{"ImprovementPercent": "0.375596", "ThresholdPercent": "5.26"})}}
		r := BuildPublicReport(f, analysis.AnalysisContext{Language: lang}, analysis.RequestOptions{}, catalog)
		if err := r.ValidateReferences(); err != nil {
			t.Fatal(err)
		}
		issue := r.Issues[0]
		if !strings.Contains(issue.Title.Text, "category_id") || !strings.Contains(issue.Title.Text, "price") || strings.Index(issue.Title.Text, "category_id") > strings.Index(issue.Title.Text, "price") || strings.Contains(issue.Title.Text, "what_if") || strings.Contains(issue.Title.Text, "PLAN") {
			t.Fatalf("candidate definition missing: %s", issue.Title.Text)
		}
		if strings.Contains(issue.Description.Text, "Query block") || strings.Contains(issue.Description.Text, "查询块") || strings.Contains(issue.Description.Text, "PLAN") {
			t.Fatalf("plan jargon returned: %s", issue.Description.Text)
		}
		outcome := "Not recommended"
		if lang == "zh-CN" {
			outcome = "暂不推荐"
			if !strings.Contains(issue.Title.Text, "缺少索引") {
				t.Fatalf("problem title missing: %s", issue.Title.Text)
			}
		}
		if !strings.Contains(issue.Description.Text, outcome) {
			t.Fatalf("outcome missing: %s", issue.Description.Text)
		}
		if strings.Contains(issue.Advice.Message.Text, "made actionable") || strings.Contains(issue.Advice.Message.Text, "可执行建议") {
			t.Fatalf("unfriendly threshold message: %s", issue.Advice.Message.Text)
		}
		if !strings.Contains(issue.Advice.Message.Text, "0.4%") || !strings.Contains(issue.Advice.Message.Text, "5.26%") {
			t.Fatalf("readable percentages missing: %s", issue.Advice.Message.Text)
		}
		if issue.Advice.Message.Ref.Args["ImprovementPercent"] != "0.375596" {
			t.Fatal("display rounding changed recorded evidence")
		}
		wire, err := json.Marshal(issue.Description)
		if err != nil {
			t.Fatal(err)
		}
		var restored analysis.Message
		if err := json.Unmarshal(wire, &restored); err != nil {
			t.Fatal(err)
		}
		text := analysisreport.Render(catalog, "en", restored.Ref)
		if !strings.Contains(text, "Not recommended") || strings.Contains(text, "alias i") || strings.Contains(text, "{{") {
			t.Fatalf("persisted detail cannot be localized: %s", text)
		}
		if issue.Advice.Message == nil || issue.Advice.ReasonCode != r.Assessment.Candidates[0].FinalDecision.ReasonCode || issue.Advice.Message.Ref.ID != r.Assessment.Candidates[0].FinalDecision.Message.Ref.ID {
			t.Fatalf("advice drifted from assessment: %+v", issue.Advice)
		}
	}
}

func TestEquivalentCandidateNoticesMergeWithoutLosingLocations(t *testing.T) {
	f := coveringBenefitFacts()
	first := f.Issues[0]
	first.ID, first.Type, first.QueryBlockID, first.TableAlias = "first", IssuePoorSelectivity, 1, "a"
	first.MessageRef = NewMessageRef(OptBetterIndexFoundMessage, map[string]any{"Table": "items"})
	duplicate := *first
	duplicate.ID, duplicate.QueryBlockID, duplicate.TableAlias = "second", 2, "b"
	s := *first.Suggestions[0]
	s.ID = "duplicate"
	duplicate.Suggestions = []*Suggestion{&s}
	f.Issues = append(f.Issues, &duplicate)
	f.WhatIf.CandidateOutcome = &CandidateOutcome{Candidates: []CandidateDecisionRecord{{SuggestionID: first.Suggestions[0].ID,
		Sources: []CandidateSource{{IssueID: first.ID, SuggestionID: first.Suggestions[0].ID}, {IssueID: duplicate.ID, SuggestionID: s.ID}},
	}}}
	r := BuildPublicReport(f, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
	if err := r.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(r.Issues) != 1 || len(r.Assessment.Candidates) != 1 || len(r.Recommendations) != 1 {
		t.Fatal("equivalent candidate notices were not merged")
	}
	i := r.Issues[0]
	blocks := map[string]bool{}
	for _, target := range i.Targets {
		blocks[target.QueryBlockID] = true
	}
	if len(i.Targets) != 2 || len(i.Evidence) != 2 || !blocks["1"] || !blocks["2"] || strings.Contains(i.Description.Text, "alias a") {
		t.Fatalf("merged notice lost source locations: %+v", i)
	}
	if len(r.Assessment.Candidates[0].IssueIDs) != 1 || len(r.Recommendations[0].IssueIDs) != 1 {
		t.Fatal("merged issue references were not remapped")
	}
}

func TestCandidateNoticesPreserveDifferentKeyOrders(t *testing.T) {
	f := coveringBenefitFacts()
	first := f.Issues[0]
	first.Type, first.Columns = IssuePoorSelectivity, []string{"category_id", "price"}
	first.MessageRef = NewMessageRef(OptBetterIndexFoundMessage, map[string]any{"Table": "items"})
	other := *first
	s := *first.Suggestions[0]
	s.ID = "reordered"
	index := *s.Index
	index.KeyParts = []IndexKeyPart{{Column: "price"}, {Column: "category_id"}}
	s.Index = &index
	other.Suggestions = []*Suggestion{&s}
	f.Issues = append(f.Issues, &other)
	r := BuildPublicReport(f, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
	if err := r.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(r.Issues) != 2 || r.Issues[0].ID == r.Issues[1].ID || r.Issues[0].Title.Text == r.Issues[1].Title.Text {
		t.Fatal("different index key orders collapsed")
	}
}
