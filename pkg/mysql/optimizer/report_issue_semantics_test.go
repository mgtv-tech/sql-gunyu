package optimizer

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

func predicateAlternativeFacts(t *testing.T) *OptimizeResult {
	t.Helper()
	const query = "SELECT * FROM users WHERE (no_index_col_a = 1 OR no_index_col_a = 2) AND (no_index_col_b = 3 OR no_index_col_b = 4)"
	pt, ctx, info := buildORIndexMergeContext(t, query)
	issues := indexIssuesAfterDedup(t, ctx, pt, info)
	if len(issues) != 1 {
		t.Fatalf("discovery emitted %d diagnoses for one predicate gap", len(issues))
	}
	first := issues[0]
	first.Suggestions = first.Suggestions[:1]
	first.Suggestions[0].ID = "original-suggestion"
	s := *first.Suggestions[0]
	s.ID = "alternative-suggestion"
	index := *s.Index
	index.Name = "idx_reverse"
	index.KeyParts = []IndexKeyPart{{Column: "no_index_col_b"}, {Column: "no_index_col_a"}, {Column: "id"}}
	s.Index = &index
	first.Suggestions = append(first.Suggestions, &s)
	return &OptimizeResult{SQL: query, Database: ctx.Schema, Language: "en", Status: AnalysisStatusComplete,
		TablesAnalyzed: []RelationRef{{Database: ctx.Schema, Table: "users"}}, Issues: issues}
}

func TestDiscoveryOwnsOneProblemWithIndependentCandidates(t *testing.T) {
	f := predicateAlternativeFacts(t)
	var expected []byte
	for _, reverse := range []bool{false, true} {
		if reverse {
			f.Issues[0].Suggestions[0], f.Issues[0].Suggestions[1] = f.Issues[0].Suggestions[1], f.Issues[0].Suggestions[0]
		}
		before, _ := json.Marshal(f)
		r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
		if err := r.ValidateReferences(); err != nil {
			t.Fatal(err)
		}
		if len(r.Issues) != 1 || r.Summary.IssueCount != 1 || len(r.Assessment.Candidates) != 2 {
			t.Fatal("projection changed discovery cardinality or discarded candidates")
		}
		issue := r.Issues[0]
		if len(issue.Evidence) != 1 {
			t.Fatal("one diagnosis should have one source finding")
		}
		if !reflect.DeepEqual(issue.Targets[0].Columns, []string{"no_index_col_a", "no_index_col_b"}) {
			t.Fatalf("candidate keys leaked into predicate columns: %+v", issue.Targets)
		}
		for _, column := range []string{"no_index_col_a", "no_index_col_b"} {
			if !strings.Contains(issue.Title.Text, column) {
				t.Fatalf("missing predicate column: %s", issue.Title.Text)
			}
		}
		for _, c := range r.Assessment.Candidates {
			if !reflect.DeepEqual(c.IssueIDs, []string{issue.ID}) {
				t.Fatalf("stale candidate issue links: %v", c.IssueIDs)
			}
		}
		after, _ := json.Marshal(f)
		if string(before) != string(after) {
			t.Fatal("projection mutated optimizer facts")
		}
		wire, _ := json.Marshal(r)
		if expected != nil && string(expected) != string(wire) {
			t.Fatal("input order changed report")
		}
		expected = wire
	}
}

// Synthetic opportunities preserve discovery targets without diagnostic identities.
func moveIssuesToOpportunities(f *OptimizeResult) {
	for _, issue := range f.Issues {
		origin := issueEvaluationOrigin(issue)
		o := &OptimizationOpportunity{Kind: OpportunityIndexDesign, Rule: issue.Rule, Source: issue.Source, Target: origin.Target, binding: origin.binding}
		o.ID = opportunityID(o)
		if f.WhatIf != nil && f.WhatIf.CandidateOutcome != nil {
			for i := range f.WhatIf.CandidateOutcome.Candidates {
				for j := range f.WhatIf.CandidateOutcome.Candidates[i].Sources {
					source := &f.WhatIf.CandidateOutcome.Candidates[i].Sources[j]
					if source.IssueID == issue.ID {
						source.IssueID = ""
						source.OpportunityID = o.ID
					}
				}
			}
		}
		for _, suggestion := range issue.Suggestions {
			v := *suggestion
			v.IssueID = ""
			o.Suggestions = append(o.Suggestions, &v)
		}
		f.opportunities = append(f.opportunities, o)
	}
	f.Issues = nil
}

func TestReportCandidateExplorationDoesNotInventProblems(t *testing.T) {
	for _, selected := range []bool{false, true} {
		f := coveringBenefitFacts()
		if !selected {
			f.WhatIf.SelectedSuggestions = nil
			f.WhatIf.RejectedSuggestions = []WhatIfSuggestionRejection{{SuggestionID: f.Issues[0].Suggestions[0].ID, Code: WhatIfRejectionBaselineCostNotImproved}}
		}
		moveIssuesToOpportunities(f)
		r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
		if err := r.ValidateReferences(); err != nil {
			t.Fatal(err)
		}
		if len(r.Issues) != 0 || r.Summary.IssueCount != 0 {
			t.Fatal("candidate exploration became a missing-index problem")
		}
		if len(r.Assessment.Candidates) != 1 || len(r.Assessment.Candidates[0].IssueIDs) != 0 || len(r.Assessment.Candidates[0].GenerationReasons) != 1 {
			t.Fatal("candidate provenance was lost")
		}
		if selected && (len(r.Recommendations) != 1 || len(r.Recommendations[0].IssueIDs) != 0 || r.Recommendations[0].Benefit.Status != "QUANTIFIED") {
			t.Fatal("selected opportunity lost its proposal or quantified benefit")
		}
	}
}

func TestExistingCoverageGeneratesOpportunitiesNotIssues(t *testing.T) {
	_, ctx, info := buildORIndexMergeContext(t, "SELECT * FROM users WHERE no_index_col_a = 1 AND no_index_col_b = 2")
	addGlobalCostExistingIndex(info, "idx_a", []string{"no_index_col_a"}, 100)
	exploration := (&TableIndexRule{}).Analyze(ctx)
	if len(exploration.Issues) != 0 || len(exploration.Opportunities) == 0 {
		t.Fatalf("expected optional designs without diagnoses, got %d issues, %d opportunities", len(exploration.Issues), len(exploration.Opportunities))
	}
	inputs := collectEvaluationInputs(exploration.Issues, exploration.Opportunities)
	evaluation := computeWhatIfEvaluation(ctx, inputs)
	if evaluation == nil || evaluation.CandidateOutcome == nil || len(evaluation.CandidateOutcome.Candidates) == 0 {
		t.Fatal("opportunities did not reach global evaluation")
	}
}

func TestMergePreservesOpportunitiesWithoutCreatingIssues(t *testing.T) {
	left, right := coveringBenefitFacts(), coveringBenefitFacts()
	moveIssuesToOpportunities(left)
	moveIssuesToOpportunities(right)
	merged := Merge(left, right)
	if len(merged.Issues) != 0 || len(merged.opportunities) != 1 {
		t.Fatal("merging repeated analysis lost or duplicated the optional design")
	}
	report := BuildPublicReport(merged, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(report.Issues) != 0 || len(report.Assessment.Candidates) != 1 || len(report.Recommendations) != 1 {
		t.Fatal("merged analysis did not preserve the candidate and recommendation independently of issues")
	}

	alternative := *right.opportunities[0].Suggestions[0]
	index := *alternative.Index
	index.KeyParts = append([]IndexKeyPart(nil), index.KeyParts...)
	if len(index.KeyParts) < 2 {
		t.Fatal("fixture must contain multiple ordered index keys")
	}
	index.KeyParts[0], index.KeyParts[1] = index.KeyParts[1], index.KeyParts[0]
	alternative.Index = &index
	right.opportunities[0].Suggestions = []*Suggestion{&alternative}
	merged = Merge(left, right)
	if len(merged.Issues) != 0 || len(merged.opportunities) != 1 || len(merged.opportunities[0].Suggestions) != 2 {
		t.Fatal("merging analysis collapsed different physical index orders")
	}
}

func TestMissingPredicateMessageLanguages(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "zh-CN", "", "fr-FR"} {
		f := predicateAlternativeFacts(t)
		f.Language = lang
		r := BuildPublicReport(f, analysis.AnalysisContext{Language: lang}, analysis.RequestOptions{}, catalog)
		text := r.Issues[0].Title.Text
		expected := "usable index search path"
		if lang == "zh-CN" {
			expected = "索引查找路径"
		}
		if !strings.Contains(text, expected) || !strings.Contains(text, "no_index_col_a") || !strings.Contains(text, "no_index_col_b") {
			t.Fatalf("incorrect localized diagnosis: %s", text)
		}
	}
}
