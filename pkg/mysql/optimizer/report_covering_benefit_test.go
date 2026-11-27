package optimizer

import (
	"encoding/json"
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func coveringBenefitFacts() *OptimizeResult {
	f := compatibilityFacts()
	s := f.Issues[0].Suggestions[0]
	s.Index.KeyParts = []IndexKeyPart{{Column: "category_id"}, {Column: "price"}}
	s.Index.CoveringColumns = []string{"price"}
	f.WhatIf.appliedDesign = []recordedDesign{{SuggestionID: s.ID, Database: "fixture", Table: "items", Name: s.Index.Name, Columns: []string{"category_id", "price"}}}
	return f
}

func TestCoveringIndexBenefitUsesExactPhysicalKeys(t *testing.T) {
	for _, tc := range []struct {
		name      string
		alter     func(*OptimizeResult)
		qualified bool
	}{
		{"covering_key", func(*OptimizeResult) {}, true},
		{"missing_covering_key", func(f *OptimizeResult) { f.Issues[0].Suggestions[0].Index.CoveringColumns = []string{"missing"} }, false},
		{"duplicate_covering_annotation", func(f *OptimizeResult) { f.Issues[0].Suggestions[0].Index.CoveringColumns = []string{"price", "price"} }, false},
		{"different_overlay", func(f *OptimizeResult) { f.WhatIf.appliedDesign[0].Columns[1] = "other" }, false},
		{"hint_mutation", func(f *OptimizeResult) { f.WhatIf.appliedDesign[0].HasHints = true }, false},
		{"prefix_key", func(f *OptimizeResult) { f.Issues[0].Suggestions[0].Index.KeyParts[1].PrefixLength = 2 }, false},
		{"descending_key", func(f *OptimizeResult) { f.Issues[0].Suggestions[0].Index.KeyParts[1].Descending = true }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := coveringBenefitFacts()
			tc.alter(f)
			before, _ := json.Marshal(f)
			r := BuildPublicReport(f, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
			if err := r.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			e, rec := r.Assessment.Evaluations[0], r.Recommendations[0]
			if e.Baseline.Plan.Summary.TotalCost != 100 || e.Candidate.Plan.Summary.TotalCost != 50 {
				t.Fatal("projection changed model costs")
			}
			if tc.qualified {
				if e.Status != "COMPLETE" || len(e.Scenario.ActionIDs) != 1 || rec.Benefit.Status != "QUANTIFIED" || len(rec.Benefit.Assessments) != 1 || rec.Decision.Outcome != "RECOMMEND" {
					t.Fatalf("covering benefit was lost: %+v", rec)
				}
				if len(rec.Actions[0].Definition.Index.Include) != 0 {
					t.Fatal("MySQL covering keys became INCLUDE columns")
				}
				if rec.Validation.ModelComparison.Status != "PASSED" || rec.Validation.Runtime.Status != "NOT_VALIDATED" || rec.Validation.PhysicalIndex.Status != "NOT_VALIDATED" {
					t.Fatal("model evidence was lost or promoted to runtime evidence")
				}
			} else if len(e.Scenario.ActionIDs) != 0 || len(rec.Benefit.Assessments) != 0 || rec.Decision.Outcome != "ADVISE" {
				t.Fatal("unqualified design received an attributed benefit")
			}
			after, _ := json.Marshal(f)
			if string(before) != string(after) {
				t.Fatal("projection mutated source facts")
			}
		})
	}
}

func TestCandidateScenarioCostDirectionAndReferences(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cost   float64
		reason string
	}{
		{"improved", 70, "EVALUATED_IMPROVED"},
		{"unchanged", 100, "EVALUATED_NO_CHANGE"},
		{"increased", 120, "MODEL_COST_INCREASED"},
		{"invalid", math.NaN(), "INVALID_MODEL_COMPARISON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := coveringBenefitFacts()
			selected := f.Issues[0].Suggestions[0]
			other := *selected
			other.ID = "index-single"
			other.Index = &IndexSpec{Schema: "fixture", Table: "items", Name: "idx_single", Method: "BTREE", KeyParts: []IndexKeyPart{{Column: "category_id"}}}
			f.Issues[0].Suggestions = []*Suggestion{&other, selected}
			scenario := &CandidateScenario{Status: "EVALUATED", DesignFingerprint: "single", Model: f.WhatIf.Model, Plan: &ModelPlanEstimate{TotalCost: tc.cost}, Actions: []CandidateScenarioAction{{CandidateID: other.ID, Database: "fixture", Table: "items", Index: &WhatIfCandidateIndex{Name: "idx_single", Columns: []string{"category_id"}}}}}
			f.WhatIf.CandidateOutcome = &CandidateOutcome{Candidates: []CandidateDecisionRecord{{SuggestionID: other.ID, DecisionCode: "SUPERSEDED", IndependentEvaluation: scenario}}}
			r := BuildPublicReport(f, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
			if err := r.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			var superseded, chosen *analysis.CandidateReport
			for i := range r.Assessment.Candidates {
				c := &r.Assessment.Candidates[i]
				if c.Disposition == "SUPERSEDED" {
					superseded = c
				} else {
					chosen = c
				}
			}
			if superseded == nil || chosen == nil || superseded.SupersededBy != chosen.ID {
				t.Fatal("replacement relationship was lost")
			}
			if !reflect.DeepEqual(chosen.EvaluationIDs, r.Recommendations[0].Provenance.EvaluationIDs) {
				t.Fatal("recommendation and candidate evaluation links disagree")
			}
			advice := r.Issues[0].Advice
			if advice.Status != "RECOMMENDATION_AVAILABLE" || advice.ReasonCode == "SUPERSEDED" {
				t.Fatalf("stale rejected advice: %+v", advice)
			}
			found := false
			for _, e := range r.Assessment.Evaluations {
				if len(e.Scenario.CandidateIDs) == 1 && e.Scenario.CandidateIDs[0] == superseded.ID {
					found = true
					if e.Decision.ReasonCode != tc.reason {
						t.Fatalf("reason=%s, want %s", e.Decision.ReasonCode, tc.reason)
					}
				}
			}
			if !found {
				t.Fatal("independent evaluation was lost")
			}
		})
	}
}

func TestCoveringIndexDDLRetainsTypeAndSchemaGuards(t *testing.T) {
	for _, typ := range []string{"decimal(10,2)", "varchar(64)", "text", ""} {
		t.Run("covering_type_"+typ, func(t *testing.T) {
			f := coveringBenefitFacts()
			info := &db.TableInfo{Indexes: []*db.TableIndexInfo{}, Meta: &db.TableMeta{Schema: "fixture", Name: "items", Engine: "InnoDB", Columns: []*db.TableColumnMeta{{Name: "category_id", ColumnType: "int"}, {Name: "price", ColumnType: typ}}}}
			f.TableStructures = []TableStructure{buildTableStructure(relation.Key{Database: "fixture", Table: "items"}, info)}
			r := BuildPublicReport(f, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
			if err := r.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			rec := r.Recommendations[0]
			if rec.Benefit.Status != "QUANTIFIED" {
				t.Fatal("DDL capability must not erase a model comparison")
			}
			execution := rec.Actions[0].Execution
			if typ == "decimal(10,2)" || typ == "varchar(64)" {
				if execution.Availability != "AVAILABLE" || !strings.Contains(execution.SQL, "price") || strings.Contains(execution.SQL, "INCLUDE") {
					t.Fatalf("invalid MySQL covering DDL: %+v", execution)
				}
				if rec.Actions[0].Statement != nil {
					t.Fatal("executable SQL also duplicated a review statement")
				}
			} else if execution.Availability != "ADVISORY_ONLY" || execution.SQL != "" {
				t.Fatal("unsupported or unknown covering type became executable")
			} else if rec.Actions[0].Statement == nil || !strings.Contains(rec.Actions[0].Statement.Text, "CREATE INDEX") || !strings.Contains(rec.Actions[0].Statement.Text, "price") {
				t.Fatalf("advisory index statement missing: %+v", rec.Actions[0].Statement)
			}
		})
	}
}

func TestCoveringProposalMessageLanguages(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "common", "zh.toml")); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "zh-CN", "", "fr-FR"} {
		for _, qualified := range []bool{true, false} {
			f := coveringBenefitFacts()
			f.Language = lang
			if !qualified {
				f.WhatIf.appliedDesign = nil
			}
			r := BuildPublicReport(f, analysis.AnalysisContext{Language: lang}, analysis.RequestOptions{}, catalog)
			raw, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			var wire any
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			checked := 0
			var visit func(any)
			visit = func(value any) {
				switch v := value.(type) {
				case map[string]any:
					if ref, ok := v["ref"].(map[string]any); ok {
						id, _ := ref["id"].(string)
						if strings.HasPrefix(id, "report.proposal.") || id == "report.conclusion" {
							text, _ := v["text"].(string)
							hasChinese := strings.IndexFunc(text, func(r rune) bool { return unicode.Is(unicode.Han, r) }) >= 0
							if text == "" || strings.Contains(text, "{{") || hasChinese != (lang == "zh-CN") {
								t.Errorf("language=%q id=%s text=%q", lang, id, text)
							}
							checked++
						}
					}
					for _, child := range v {
						visit(child)
					}
				case []any:
					for _, child := range v {
						visit(child)
					}
				}
			}
			visit(wire)
			if checked < 12 {
				t.Fatalf("only checked %d messages", checked)
			}
		}
	}
}
