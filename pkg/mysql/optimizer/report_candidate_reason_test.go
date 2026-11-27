package optimizer

import (
	"path/filepath"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

func TestPublicReportExplainsNoCandidateWithoutDebugOptions(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "zh", "unsupported"} {
		t.Run(lang, func(t *testing.T) {
			facts := compatibilityFacts()
			facts.Language = lang
			facts.Issues[0].Suggestions = nil
			facts.Issues[0].TableAlias = "i"
			facts.Issues[0].QueryBlockID = 2
			facts.Issues[0].MessageRef = NewMessageRef(OptWhereLikeFuzzyMatchMessage, nil)
			facts.Issues[0].DetailRef = NewMessageRef(OptWhereLikeFuzzyMatchDetail, nil)
			facts.WhatIf = &WhatIfEvaluation{Status: StatusNotEvaluableNoCandidate, CandidateOutcome: &CandidateOutcome{Reasons: []CandidateReason{{
				Code: "SCAN_BELOW_ROWS_THRESHOLD", Database: "fixture", Table: "items", TableAlias: "i", QueryBlockID: 2,
				MessageRef: NewMessageRef(OptCandidateScanBelowThreshold, map[string]any{"Rows": 10, "Threshold": 100}),
				NextAction: "REVIEW_INDEX_BLOCK_REASON",
			}}}}
			report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED", Language: lang}, analysis.RequestOptions{}, catalog)
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if len(report.Recommendations) != 0 || len(report.Assessment.Candidates) != 0 {
				t.Fatal("a reason must not invent an executable candidate or recommendation")
			}
			evaluation := report.Assessment.Evaluations[0]
			if len(evaluation.Limitations) == 0 || evaluation.Limitations[0].Code != "SCAN_BELOW_ROWS_THRESHOLD" {
				t.Fatal("terminal candidate reason was lost")
			}
			if evaluation.Decision.Message.Text == evaluation.Title.Text {
				t.Fatal("decision repeats the title instead of its reason")
			}
			if len(report.Assessment.NextActions) != 1 {
				t.Fatal("recorded follow-up was lost")
			}
			issue := report.Issues[0]
			if issue.Advice.Status != "NO_RECOMMENDATION" || issue.Advice.ReasonCode != "SCAN_BELOW_ROWS_THRESHOLD" {
				t.Fatalf("advice = %+v", issue.Advice)
			}
			if issue.Title.Text == issue.Description.Text {
				t.Fatal("issue detail was replaced by its title")
			}
			if lang == "zh" && issue.Description.Text == catalog.Localize("en", OptWhereLikeFuzzyMatchDetail, nil) {
				t.Fatal("Chinese detail used the English fallback")
			}
			if lang == "unsupported" && issue.Description.Text != catalog.Localize("en", OptWhereLikeFuzzyMatchDetail, nil) {
				t.Fatal("unsupported language did not default to English")
			}
		})
	}
}

func TestCandidateReasonsDoNotCrossOccurrencesOrDowngradeAdvice(t *testing.T) {
	facts := compatibilityFacts()
	facts.Issues[0].TableAlias, facts.Issues[0].QueryBlockID = "selected", 1
	other := *facts.Issues[0]
	other.Suggestions = nil
	other.TableAlias, other.QueryBlockID = "other", 2
	facts.Issues = append(facts.Issues, &other)
	facts.WhatIf.CandidateOutcome = &CandidateOutcome{Reasons: []CandidateReason{{
		Code: "EXISTING_INDEX_COVERS", Database: "fixture", Table: "items", TableAlias: "selected", QueryBlockID: 1, Message: "Another candidate duplicates an existing index.",
	}}}
	report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	for _, issue := range report.Issues {
		switch issue.Targets[0].QueryBlockID {
		case "1":
			if issue.Advice.Status != "RECOMMENDATION_AVAILABLE" && issue.Advice.Status != "ADVISORY_ONLY" {
				t.Fatal("a rejected alternative downgraded surviving advice")
			}
		case "2":
			if issue.Advice.Status != "NOT_EVALUATED" {
				t.Fatal("reason leaked to another table occurrence")
			}
		}
	}
}
