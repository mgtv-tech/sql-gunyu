package optimizer

import (
	"encoding/json"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
)

func missingIndexIdentityFacts() *OptimizeResult {
	f := coveringBenefitFacts()
	f.WhatIf = nil
	first := f.Issues[0]
	first.Type = IssueFullTableScan
	first.MessageRef = NewMessageRef(OptMissingIndexMessage, map[string]any{"Table": "items"})
	first.Columns = nil
	stampCombinableIndexIssue(first, []string{"category_id", "price"})
	second := *first
	second.ID = "second-issue"
	second.Columns, second.ExprSQL, second.LocationKey = nil, "", ""
	stampCombinableIndexIssue(&second, []string{"price", "category_id"})
	suggestion := *first.Suggestions[0]
	suggestion.ID = "second-suggestion"
	index := *suggestion.Index
	index.Name = "idx_price_category"
	index.KeyParts = []IndexKeyPart{{Column: "price"}, {Column: "category_id"}}
	suggestion.Index = &index
	second.Suggestions = []*Suggestion{&suggestion}
	f.Issues = []*Issue{first, &second}
	return f
}

func TestMissingIndexReportKeepsOrderedCandidatesDistinct(t *testing.T) {
	var expected []byte
	for _, reverse := range []bool{false, true} {
		f := missingIndexIdentityFacts()
		if reverse {
			f.Issues[0], f.Issues[1] = f.Issues[1], f.Issues[0]
		}
		before, _ := json.Marshal(f)
		r := BuildPublicReport(f, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
		if err := r.ValidateReferences(); err != nil {
			t.Fatalf("ordered missing-index candidates produced an invalid report: %v", err)
		}
		if len(r.Issues) != 2 || len(r.Assessment.Candidates) != 2 || r.Issues[0].ID == r.Issues[1].ID {
			t.Fatal("distinct index orders lost their diagnostic identities")
		}
		owners := map[string]bool{}
		for _, c := range r.Assessment.Candidates {
			if len(c.IssueIDs) != 1 || owners[c.IssueIDs[0]] {
				t.Fatalf("candidate has ambiguous issue ownership: %+v", c.IssueIDs)
			}
			owners[c.IssueIDs[0]] = true
		}
		after, _ := json.Marshal(f)
		if string(before) != string(after) {
			t.Fatal("projection mutated optimizer facts")
		}
		wire, _ := json.Marshal(r)
		if expected != nil && string(expected) != string(wire) {
			t.Fatal("issue input order changed the public report")
		}
		expected = wire
	}
}

func TestMissingIndexIssueIdentityIsStableWithoutPhysicalChange(t *testing.T) {
	f := missingIndexIdentityFacts()
	first := f.Issues[0]
	want := reportIssueID(first)
	copy := *first
	copy.ID, copy.Message = "another-internal-id", "Localized display text"
	copy.Columns = []string{"price", "category_id"}
	copy.Suggestions = append([]*Suggestion{nil}, first.Suggestions...)
	if got := reportIssueID(&copy); got != want {
		t.Fatalf("non-semantic fields changed identity: got %s, want %s", got, want)
	}
	// Keep the index name fixed so key order alone must distinguish the design.
	reversed := *first.Suggestions[0]
	index := *reversed.Index
	index.KeyParts = []IndexKeyPart{{Column: "price"}, {Column: "category_id"}}
	reversed.Index = &index
	copy.Suggestions = []*Suggestion{&reversed}
	if got := reportIssueID(&copy); got == want {
		t.Fatal("ordered physical keys did not change candidate identity")
	}
	copy.Suggestions = nil
	if got := reportIssueID(&copy); got == want {
		t.Fatal("missing physical design retained candidate identity")
	}
}
