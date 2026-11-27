package optimizer

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
)

func selectedDesignFactsWithIDs(issueID1, sugID1, issueID2, sugID2 string) *OptimizeResult {
	f := selectedDesignFacts()
	f.Issues[0].ID = issueID1
	f.Issues[0].Suggestions[0].ID = sugID1
	f.Issues[0].Suggestions[0].IssueID = issueID1
	f.Issues[1].ID = issueID2
	f.Issues[1].Suggestions[0].ID = sugID2
	f.Issues[1].Suggestions[0].IssueID = issueID2

	f.WhatIf.SelectedSuggestions = []string{sugID1, sugID2}
	f.WhatIf.appliedDesign[0].SuggestionID = sugID1
	f.WhatIf.appliedDesign[1].SuggestionID = sugID2

	// Independent evaluations in real runs carry physical DesignFingerprints,
	// not ephemeral SuggestionIDs.
	for i, sugID := range []string{sugID1, sugID2} {
		rec := &f.WhatIf.CandidateOutcome.Candidates[i]
		rec.SuggestionID = sugID
		rec.IndependentEvaluation.DesignFingerprint = "design:" + rec.IndependentEvaluation.Actions[0].Index.Name
		rec.IndependentEvaluation.Actions[0].CandidateID = sugID
	}
	return f
}

func TestPublicReportDeterministicAcrossSuggestionIDs(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatal(err)
	}

	variants := []struct {
		name                             string
		issueID1, sugID1, issueID2, sug2 string
	}{
		{"low_counter", "IDX001", "SUG001", "IDX002", "SUG002"},
		{"digit_rollover", "IDX999", "SUG999", "IDX1000", "SUG1000"},
		{"swapped", "IDX002", "SUG002", "IDX001", "SUG001"},
	}

	var baselineWire []byte
	var baselineCandidateIDs []string
	var baselineActionIDs []string
	var baselineIssueSugIDs []string

	for _, tc := range variants {
		f := selectedDesignFactsWithIDs(tc.issueID1, tc.sugID1, tc.issueID2, tc.sug2)
		r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED", Language: "en"}, analysis.RequestOptions{}, catalog)
		if err := r.ValidateReferences(); err != nil {
			t.Fatalf("%s: ValidateReferences failed: %v", tc.name, err)
		}
		wire, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("%s: json.Marshal failed: %v", tc.name, err)
		}
		if len(r.Recommendations) != 1 || len(r.Recommendations[0].Actions) != 2 {
			t.Fatalf("%s: expected 1 combined recommendation with 2 actions, got %+v", tc.name, r.Recommendations)
		}
		var candIDs []string
		for _, c := range r.Assessment.Candidates {
			candIDs = append(candIDs, c.ID)
		}
		var actionIDs []string
		for _, a := range r.Recommendations[0].Actions {
			actionIDs = append(actionIDs, a.ID)
		}
		var issueSugIDs []string
		for _, issue := range r.Issues {
			for _, s := range issue.Suggestions {
				issueSugIDs = append(issueSugIDs, s.ID)
			}
		}

		if baselineWire == nil {
			baselineWire = wire
			baselineCandidateIDs = candIDs
			baselineActionIDs = actionIDs
			baselineIssueSugIDs = issueSugIDs
			continue
		}
		if !slices.Equal(candIDs, baselineCandidateIDs) {
			t.Fatalf("%s: Assessment.Candidates IDs/order drifted: got %v, want %v", tc.name, candIDs, baselineCandidateIDs)
		}
		if !slices.Equal(actionIDs, baselineActionIDs) {
			t.Fatalf("%s: Recommendation.Actions IDs/order drifted: got %v, want %v", tc.name, actionIDs, baselineActionIDs)
		}
		if !slices.Equal(issueSugIDs, baselineIssueSugIDs) {
			t.Fatalf("%s: Issues[].Suggestions[].ID drifted: got %v, want %v", tc.name, issueSugIDs, baselineIssueSugIDs)
		}
		if string(wire) != string(baselineWire) {
			t.Fatalf("%s: public report JSON changed across internal Suggestion.ID assignments", tc.name)
		}
	}

	// Structured suggestion/candidate/action IDs must remain identical across locales.
	fZh := selectedDesignFactsWithIDs("IDX999", "SUG999", "IDX1000", "SUG1000")
	rZh := BuildPublicReport(fZh, analysis.AnalysisContext{Mode: "CONNECTED", Language: "zh-CN"}, analysis.RequestOptions{Language: "zh-CN"}, catalog)
	if err := rZh.ValidateReferences(); err != nil {
		t.Fatalf("zh-CN ValidateReferences failed: %v", err)
	}
	var zhCandIDs, zhActionIDs, zhIssueSugIDs []string
	for _, c := range rZh.Assessment.Candidates {
		zhCandIDs = append(zhCandIDs, c.ID)
	}
	for _, a := range rZh.Recommendations[0].Actions {
		zhActionIDs = append(zhActionIDs, a.ID)
	}
	for _, issue := range rZh.Issues {
		for _, s := range issue.Suggestions {
			zhIssueSugIDs = append(zhIssueSugIDs, s.ID)
		}
	}
	if !slices.Equal(zhCandIDs, baselineCandidateIDs) || !slices.Equal(zhActionIDs, baselineActionIDs) || !slices.Equal(zhIssueSugIDs, baselineIssueSugIDs) {
		t.Fatalf("public IDs changed between en and zh-CN: cand=%v/%v action=%v/%v sug=%v/%v",
			zhCandIDs, baselineCandidateIDs, zhActionIDs, baselineActionIDs, zhIssueSugIDs, baselineIssueSugIDs)
	}
}

func TestPublicReportCandidateIdentityPermutedHints(t *testing.T) {
	build := func(sugID string, hints []SuggestionHintChange) *analysis.AnalyzeResult {
		f := coveringBenefitFacts()
		s := f.Issues[0].Suggestions[0]
		s.ID = sugID
		s.HintChanges = hints
		s.Actions = append(s.Actions, &SugAction{Type: SugRemoveForce})
		f.WhatIf.SelectedSuggestions = []string{sugID}
		f.WhatIf.appliedDesign[0].SuggestionID = sugID
		f.WhatIf.appliedDesign[0].HasHints = true
		f.WhatIf.appliedDesign[0].Hints = candidateConstraintChanges(&globalIndexCandidate{HintChanges: hints})
		r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED", Language: "en"}, analysis.RequestOptions{}, nil)
		if err := r.ValidateReferences(); err != nil {
			t.Fatalf("ValidateReferences failed: %v", err)
		}
		return r
	}

	r1 := build("SUG001", []SuggestionHintChange{
		{HintID: "h1", Operation: HintChangeRemove, Table: "items", HintType: "FORCE", HintScope: "JOIN", IndexNames: []string{"idx_b", "idx_a"}},
		{HintID: "h2", Operation: HintChangeRemove, Table: "items", HintType: "IGNORE", HintScope: "ORDER BY", IndexNames: []string{"idx_c"}},
	})
	r2 := build("SUG1000", []SuggestionHintChange{
		{HintID: "h2", Operation: HintChangeRemove, Table: "items", HintType: "IGNORE", HintScope: "ORDER BY", IndexNames: []string{"idx_c"}},
		{HintID: "h1", Operation: HintChangeRemove, Table: "items", HintType: "FORCE", HintScope: "JOIN", IndexNames: []string{"idx_a", "idx_b"}},
	})
	if len(r1.Assessment.Candidates) != 1 || len(r2.Assessment.Candidates) != 1 {
		t.Fatalf("expected 1 candidate each, got %d and %d", len(r1.Assessment.Candidates), len(r2.Assessment.Candidates))
	}
	if r1.Assessment.Candidates[0].ID != r2.Assessment.Candidates[0].ID {
		t.Fatalf("permuted HintChanges / IndexNames changed candidateID: %s vs %s",
			r1.Assessment.Candidates[0].ID, r2.Assessment.Candidates[0].ID)
	}
	if r1.Assessment.Candidates[0].Actions[0].ID != r2.Assessment.Candidates[0].Actions[0].ID {
		t.Fatalf("permuted HintChanges / IndexNames changed primary index actionID: %s vs %s",
			r1.Assessment.Candidates[0].Actions[0].ID, r2.Assessment.Candidates[0].Actions[0].ID)
	}
}

func TestPublicReportCandidateIdentityDistinctKeyOrder(t *testing.T) {
	f := coveringBenefitFacts()
	f.WhatIf = nil
	first := f.Issues[0].Suggestions[0]
	first.ID = "SUG001"
	first.Index.Name = "idx_ab"
	first.Index.KeyParts = []IndexKeyPart{{Column: "category_id"}, {Column: "price"}}
	first.Index.CoveringColumns = nil

	second := *first
	second.ID = "SUG002"
	idx2 := *first.Index
	idx2.KeyParts = []IndexKeyPart{{Column: "price"}, {Column: "category_id"}}
	second.Index = &idx2
	f.Issues[0].Suggestions = []*Suggestion{first, &second}

	r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED", Language: "en"}, analysis.RequestOptions{}, nil)
	if err := r.ValidateReferences(); err != nil {
		t.Fatalf("ValidateReferences failed: %v", err)
	}
	if len(r.Assessment.Candidates) != 2 {
		t.Fatalf("expected 2 candidates, got %d", len(r.Assessment.Candidates))
	}
	if r.Assessment.Candidates[0].ID == r.Assessment.Candidates[1].ID {
		t.Fatalf("candidates differing only in key column order collapsed to same ID: %s", r.Assessment.Candidates[0].ID)
	}
}

type orderRecordingBackend struct {
	costs     map[string]float64
	evalOrder []string
}

func (b *orderRecordingBackend) Optimize(_ context.Context, _ *cost.LogicalQuery, d *cost.PhysicalDesign, _ cost.OptimizeOptions) (*cost.QueryPlanEstimate, error) {
	var names []string
	var used []cost.IndexRef
	for rel, td := range d.Tables {
		for _, idx := range td.AddedIndexes {
			names = append(names, idx.Name)
			used = append(used, cost.IndexRef{Relation: rel, Table: rel.Table, Name: idx.Name})
		}
	}
	sort.Strings(names)
	sort.Slice(used, func(i, j int) bool { return used[i].Name < used[j].Name })
	key := strings.Join(names, "+")
	b.evalOrder = append(b.evalOrder, key)
	total, ok := b.costs[key]
	if !ok {
		total = b.costs[""]
	}
	return &cost.QueryPlanEstimate{
		Valid:       true,
		TotalCost:   total,
		PlanDigest:  "plan:" + key,
		UsedIndexes: used,
	}, nil
}

func (b *orderRecordingBackend) Name() string { return "order-recording-fixture" }

func TestGlobalSearchDeterministicAcrossSuggestionIDs(t *testing.T) {
	runWith := func(idA, idB, idC string) (evalOrder []string, selected []string, costVal float64) {
		a := marginalCandidate(idA, "orders", "a")
		b := marginalCandidate(idB, "orders", "b")
		c := marginalCandidate(idC, "orders", "c")
		backend := &orderRecordingBackend{
			costs: map[string]float64{
				"":      10000,
				"idx_a": 500,
				"idx_b": 400,
				"idx_c": 300,
			},
		}
		cfg := DefaultOptimizationConfig()
		cfg.MaxGlobalDesigns = 2 // Budget-limited so evaluation order also determines selection.
		groups := []globalCandidateGroup{
			{IssueID: a.IssueID, Candidates: []*globalIndexCandidate{a}},
			{IssueID: b.IssueID, Candidates: []*globalIndexCandidate{b}},
			{IssueID: c.IssueID, Candidates: []*globalIndexCandidate{c}},
		}
		before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 10000, PlanDigest: "plan:"}
		r := runBoundedGlobalSearch(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfg, before)
		var selNames []string
		for _, cand := range r.Selected {
			if cand.Index != nil {
				selNames = append(selNames, cand.Index.Name)
			}
		}
		sort.Strings(selNames)
		return backend.evalOrder, selNames, r.BestPlan.TotalCost
	}

	order1, sel1, cost1 := runWith("SUG001", "SUG002", "SUG003")
	order2, sel2, cost2 := runWith("SUG999", "SUG1000", "SUG1001")
	order3, sel3, cost3 := runWith("SUG003", "SUG001", "SUG002")

	if !slices.Equal(order1, order2) || !slices.Equal(order1, order3) {
		t.Fatalf("runBoundedGlobalSearch evaluation order depended on SuggestionID: %v vs %v vs %v", order1, order2, order3)
	}
	if !slices.Equal(sel1, sel2) || !slices.Equal(sel1, sel3) || cost1 != cost2 || cost1 != cost3 {
		t.Fatalf("runBoundedGlobalSearch selection depended on SuggestionID: (%v, %v) vs (%v, %v) vs (%v, %v)",
			sel1, cost1, sel2, cost2, sel3, cost3)
	}
}
