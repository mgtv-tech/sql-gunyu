package optimizer

import (
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"gopkg.in/yaml.v3"
)

func TestRejectionsSeparateInvalidAndUnusedEvidence(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatal(err)
	}
	for _, language := range []string{"", "en", "zh-CN", "unsupported"} {
		for _, tc := range []struct {
			name  string
			valid bool
			plan  *cost.QueryPlanEstimate
			code  string
		}{
			{"unused", true, &cost.QueryPlanEstimate{Valid: true, TotalCost: 100, PlanDigest: "baseline"}, "CANDIDATE_INDEX_NOT_USED"},
			{"invalid", false, &cost.QueryPlanEstimate{Unsupported: []string{"no supported access path"}}, "EVALUATION_FAILED"},
			{"missing_plan", true, nil, "EVALUATION_FAILED"},
			{"nonfinite", true, &cost.QueryPlanEstimate{Valid: true, TotalCost: math.NaN()}, "EVALUATION_FAILED"},
			{"plan_invalid", true, &cost.QueryPlanEstimate{TotalCost: 100}, "EVALUATION_FAILED"},
			{"negative_cost", true, &cost.QueryPlanEstimate{Valid: true, TotalCost: -1}, "EVALUATION_FAILED"},
			{"negative_rows", true, &cost.QueryPlanEstimate{Valid: true, TotalCost: 100, RowsExamined: -1}, "EVALUATION_FAILED"},
		} {
			t.Run(language+"/"+tc.name, func(t *testing.T) {
				ctx := &AnalyzeContext{Language: language, Catalog: catalog, OptimizationConfig: DefaultOptimizationConfig()}
				candidate := &globalIndexCandidate{SuggestionID: "index-category", IssueID: "issue", Database: "fixture", Table: "items",
					Index:    db.NewVirtualIndex("items", "idx_category", []string{"category_id"}, &db.IndexStats{}),
					Evidence: &IndexEvidence{TableRows: 100000, Columns: []IndexColumnEvidence{{Column: "category_id", Cardinality: 2, Selectivity: 0.00002}}}}
				baseline := &cost.QueryPlanEstimate{Valid: true, TotalCost: 100, PlanDigest: "baseline"}
				search := globalCandidateSearchEvaluation{Candidate: candidate, Candidates: []*globalIndexCandidate{candidate}, Valid: tc.valid, Plan: tc.plan}
				rejections := buildWhatIfRejectedSuggestions(ctx, baseline, baseline, []globalCandidateSearchEvaluation{search}, nil, nil, 10, false)
				if len(rejections) != 1 || string(rejections[0].Code) != tc.code {
					t.Fatalf("rejection = %+v, want %s", rejections, tc.code)
				}
				if rejections[0].Evidence.Columns[0].Cardinality != 2 || rejections[0].ReasonRef == nil {
					t.Fatal("descriptive statistics or message reference was lost")
				}
				if strings.Contains(rejections[0].ReasonRef.ID, "LowCardinality") {
					t.Fatal("unproven low-cardinality causality was restored")
				}
				if tc.name == "invalid" && !strings.Contains(rejections[0].Reason, "no supported access path") {
					t.Fatal("recorded model limitation was lost")
				}
				if tc.code == "EVALUATION_FAILED" {
					for _, recorded := range [][]WhatIfSuggestionRejection{nil, rejections} {
						records := buildCandidateDecisionRecords(ctx, nil, &WhatIfEvaluation{RejectedSuggestions: recorded}, candidateOutcomeState{
							Search: &globalSearchResult{CandidateEvaluations: []globalCandidateSearchEvaluation{search}},
						}, nil)
						if len(records) != 1 || records[0].Valid || records[0].Used || records[0].Evaluation != nil ||
							records[0].Disposition != CandidateDispositionInternalFailure || records[0].StageReached != CandidateStageEvaluation ||
							records[0].DecisionCode != tc.code || records[0].Reason != rejections[0].Reason {
							t.Fatalf("invalid record lost its failure semantics: %+v", records)
						}
					}
				}
				facts := compatibilityFacts()
				facts.Language = language
				rejections[0].SuggestionID = facts.Issues[0].Suggestions[0].ID
				facts.WhatIf.SelectedSuggestions = nil
				facts.WhatIf.RejectedSuggestions = rejections
				report := BuildPublicReport(facts, analysis.AnalysisContext{Language: language}, analysis.RequestOptions{}, catalog)
				if err := report.ValidateReferences(); err != nil {
					t.Fatal(err)
				}
				decision := report.Assessment.Candidates[0].FinalDecision
				if decision.ReasonCode != tc.code || decision.Message.Text != rejections[0].Reason {
					t.Fatalf("projection changed rejection meaning: %+v", decision)
				}
				if language == "zh-CN" {
					if !strings.Contains(decision.Message.Text, "候选") {
						t.Fatal("Chinese request did not use the translated explanation")
					}
				} else if !strings.Contains(decision.Message.Text, "candidate") {
					t.Fatal("default or unsupported language did not fall back to English")
				}
				if tc.code == "EVALUATION_FAILED" {
					if report.Assessment.Candidates[0].Disposition != "NOT_EVALUABLE" || candidateEvaluationSummary(facts.WhatIf, search) != nil {
						t.Fatal("invalid evaluation was published as a usable comparison")
					}
				}
			})
		}
	}
}
func TestCombinationDoesNotDisproveIndependentBenefit(t *testing.T) {
	a := &globalIndexCandidate{SuggestionID: "A", Table: "items", Index: db.NewVirtualIndex("items", "idx_a", []string{"a"}, &db.IndexStats{})}
	b := &globalIndexCandidate{SuggestionID: "B", Table: "items", Index: db.NewVirtualIndex("items", "idx_b", []string{"b"}, &db.IndexStats{})}
	baseline := &cost.QueryPlanEstimate{Valid: true, TotalCost: 1000, PlanDigest: "baseline"}
	search := globalSearchResult{}
	recordGlobalCandidateSearchEvaluations(&search, []*globalIndexCandidate{a}, &cost.QueryPlanEstimate{Valid: true, TotalCost: 600, UsedIndexes: []cost.IndexRef{{Table: "items", Name: "idx_a"}}}, true, "a-only")
	combined := &cost.QueryPlanEstimate{Valid: true, TotalCost: 400, PlanDigest: "combined", UsedIndexes: []cost.IndexRef{{Table: "items", Name: "idx_b"}}}
	recordGlobalCandidateSearchEvaluations(&search, []*globalIndexCandidate{a, b}, combined, true, "a-and-b")
	// Preserve independent evidence while recording combinations separately.
	if search.CandidateEvaluations[0].DesignFingerprint != "a-only" || !search.CandidateEvaluations[0].Used {
		t.Fatal("independent benefit was overwritten")
	}
	rejections := buildWhatIfRejectedSuggestions(&AnalyzeContext{Language: "en"}, baseline, combined, search.CandidateEvaluations, []*globalIndexCandidate{b}, []*globalIndexCandidate{b}, 10, false)
	if len(rejections) != 1 || rejections[0].Code != WhatIfRejectionSuperseded || !strings.Contains(rejections[0].Reason, "independently") {
		t.Fatalf("independent benefit must survive displacement: %+v", rejections)
	}
}
func TestScopedRejectionsSurviveRequestLanguageOverride(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatal(err)
	}
	a := &globalIndexCandidate{SuggestionID: "A", Index: db.NewVirtualIndex("items", "idx_a", []string{"a"}, &db.IndexStats{})}
	b := &globalIndexCandidate{SuggestionID: "B", Index: db.NewVirtualIndex("items", "idx_b", []string{"b"}, &db.IndexStats{})}
	baseline := &cost.QueryPlanEstimate{Valid: true, TotalCost: 100}
	plan := &cost.QueryPlanEstimate{Valid: true, TotalCost: 95}
	for _, tc := range []struct {
		name       string
		used       bool
		threshold  bool
		candidates []*globalIndexCandidate
		messageID  string
	}{
		{"unused_combination", false, false, []*globalIndexCandidate{a, b}, OptWhatIfCandidateUnusedInCombinationReason.ID},
		{"used_combination", true, false, []*globalIndexCandidate{a, b}, OptWhatIfCandidateNotSelectedReason.ID},
		{"below_threshold_combination", true, true, []*globalIndexCandidate{a, b}, OptWhatIfCombinationBelowThresholdReason.ID},
		{"beneficial_unselected_single", true, false, []*globalIndexCandidate{a}, OptWhatIfCandidateNotSelectedReason.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rejections := buildWhatIfRejectedSuggestions(&AnalyzeContext{Language: "en", Catalog: catalog}, baseline, plan,
				[]globalCandidateSearchEvaluation{{Candidate: a, Candidates: tc.candidates, Valid: true, Used: tc.used, Plan: plan}}, tc.candidates, nil, 10, tc.threshold)
			if len(rejections) != 1 || rejections[0].ReasonRef.ID != tc.messageID || !strings.Contains(rejections[0].Reason, "independent") {
				t.Fatalf("missing scoped explanation: %+v", rejections)
			}
			if tc.threshold && (!strings.Contains(rejections[0].Reason, "5.26316%") || !strings.Contains(rejections[0].Reason, "10%")) {
				t.Fatal("combination threshold evidence was lost")
			}
			facts := compatibilityFacts()
			facts.Language = "en"
			rejections[0].SuggestionID = facts.Issues[0].Suggestions[0].ID
			facts.WhatIf.RejectedSuggestions = rejections
			// A persisted English analysis must respect the report request locale.
			report := BuildPublicReport(facts, analysis.AnalysisContext{Language: "zh-CN"}, analysis.RequestOptions{}, catalog)
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			decision := report.Assessment.Candidates[0].FinalDecision
			if decision.ReasonCode != string(rejections[0].Code) || strings.Contains(decision.Message.Text, "independent") ||
				(!strings.Contains(decision.Message.Text, "独立收益") && !strings.Contains(decision.Message.Text, "单独使用")) {
				t.Fatalf("request language override lost scope: %+v", decision)
			}
			if len(report.Recommendations) != 0 {
				t.Fatal("a rejection was promoted to a recommendation")
			}
		})
	}
}
func TestRejectionCodesRemainInOpenAPI(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Enum []string
				}
			}
		}
	}
	if err := yaml.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	codes := document.Components.Schemas["WhatIfSuggestionRejection"].Properties["code"].Enum
	for _, code := range []WhatIfSuggestionRejectionCode{
		WhatIfRejectionCandidateIndexNotUsed, WhatIfRejectionLowCardinalityIndexNotUsed,
		WhatIfRejectionBaselineCostNotImproved, WhatIfRejectionBelowRecommendationThreshold,
		WhatIfRejectionEvaluationFailed, WhatIfRejectionCandidateNotSelected, WhatIfRejectionSuperseded,
	} {
		if !slices.Contains(codes, string(code)) {
			t.Errorf("OpenAPI is missing rejection code %s", code)
		}
	}
}
