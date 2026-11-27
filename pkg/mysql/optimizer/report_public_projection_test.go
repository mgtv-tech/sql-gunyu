package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

func TestReportIssueIDKeepsRepeatedFindingsDistinct(t *testing.T) {
	base := Issue{
		Rule: "MYSQL.JOIN", Source: SourceExplain, Type: IssueJoinNoIndex,
		Database: "demo", Table: "orders", Columns: []string{"user_id", "sku_id"}, Clause: "JOIN_ON",
	}
	left := base
	left.QueryBlockID = 2
	left.ExplainLine = 3
	left.TableAlias = "o"
	right := base
	right.QueryBlockID = 3
	right.ExplainLine = 7
	right.TableAlias = "o"
	if reportIssueID(&left) == reportIssueID(&right) {
		t.Fatal("identical join findings in different query blocks collapsed to one issue ID")
	}

	sameBlock := left
	sameBlock.ExplainLine = 4
	if reportIssueID(&left) == reportIssueID(&sameBlock) {
		t.Fatal("identical join findings on different EXPLAIN rows collapsed to one issue ID")
	}

	reordered := left
	reordered.Columns = []string{"sku_id", "user_id"}
	if reportIssueID(&left) != reportIssueID(&reordered) {
		t.Fatal("column order changed the issue identity")
	}
}

func TestPublicReportCandidatesAndRetainedPlansValidate(t *testing.T) {
	suggestion := func(id string) *Suggestion {
		return &Suggestion{
			ID: id, Database: "demo", Table: "orders", Message: "index orders",
			Index:   &IndexSpec{Schema: "demo", Table: "orders", Name: "idx_orders_user_sku", KeyParts: []IndexKeyPart{{Column: "user_id"}, {Column: "sku_id"}}},
			Actions: []*SugAction{{Type: SugCreateIndex, SQL: "ALTER TABLE orders ADD INDEX idx_orders_user_sku (user_id, sku_id)"}},
		}
	}
	issue := func(block, line int) *Issue {
		return &Issue{
			Rule: "MYSQL.JOIN", Source: SourceExplain, Type: IssueJoinNoIndex, Severity: analysis.SeverityError,
			Clause: "JOIN_ON", Database: "demo", Table: "orders", TableAlias: "o", Columns: []string{"user_id"},
			QueryBlockID: block, ExplainLine: line, Suggestions: []*Suggestion{suggestion("SUG001")},
		}
	}
	plan := ModelPlanEstimate{
		TotalCost: 10, OutputRows: 1, PlanDigest: "retained-baseline", RootOperator: "TABLE_SCAN",
		Accesses: []ModelAccessSnapshot{{Database: "demo", PhysicalTable: "orders", Alias: "o", QueryBlockID: 2, AccessMethod: "ALL", RowsExamined: 10}},
	}
	report := BuildPublicReport(&OptimizeResult{
		SQL: "SELECT 1", Database: "demo", Language: "en", Status: AnalysisStatusComplete,
		RulesUsed:      []string{"MYSQL.JOIN"},
		TablesAnalyzed: []RelationRef{{Database: "demo", Table: "orders"}},
		Issues:         []*Issue{issue(2, 3), issue(3, 7)},
		WhatIf: &WhatIfEvaluation{
			Status: StatusEvaluatedBaselineBest, Scope: ScopeWholeQuery,
			Model:     CostModelIdentity{Name: "SQL_GUNYU_INTERNAL", Version: "mysql-internal-1", Unit: "INTERNAL_COST_UNIT"},
			Baseline:  plan,
			Candidate: plan,
			Change:    PredictedChange{CostRatio: 1, CostReductionPercent: 0},
		},
	}, analysis.AnalysisContext{EngineVersion: "8.0.36", Mode: "CONNECTED", Language: "en"}, analysis.RequestOptions{}, nil)
	if report == nil {
		t.Fatal("report is nil")
	}
	if err := report.Clone().ValidateReferences(); err != nil {
		t.Fatalf("public report rejected: %v", err)
	}
	if len(report.Issues) != 2 || report.Issues[0].ID == report.Issues[1].ID {
		t.Fatalf("issues = %#v", report.Issues)
	}
	if len(report.Assessment.Candidates) != 2 {
		t.Fatalf("candidates = %d", len(report.Assessment.Candidates))
	}
	seen := map[string]bool{}
	for _, candidate := range report.Assessment.Candidates {
		if seen[candidate.ID] {
			t.Fatalf("duplicate candidate %s", candidate.ID)
		}
		seen[candidate.ID] = true
		if candidate.FinalDecision.Subject != (analysis.SubjectRef{Kind: "CANDIDATE", ObjectID: candidate.ID}) {
			t.Fatalf("decision subject = %#v, candidate = %s", candidate.FinalDecision.Subject, candidate.ID)
		}
		if candidate.FinalDecision.ID == candidate.ID || candidate.FinalDecision.Subject.ObjectID == candidate.FinalDecision.ID {
			t.Fatalf("decision identity collapsed into the candidate: %#v", candidate.FinalDecision)
		}
	}
	evaluation := report.Assessment.Evaluations
	if len(evaluation) != 1 || evaluation[0].Baseline == nil || evaluation[0].Candidate == nil {
		t.Fatalf("evaluation = %#v", evaluation)
	}
	if evaluation[0].Baseline.Plan.ID == evaluation[0].Candidate.Plan.ID {
		t.Fatal("retained baseline and candidate plans share one identity")
	}
	if evaluation[0].Decision.Subject != (analysis.SubjectRef{Kind: "EVALUATION", ObjectID: evaluation[0].ID}) {
		t.Fatalf("evaluation decision subject = %#v", evaluation[0].Decision.Subject)
	}
}

// projectIndexStatements must not attach CREATE INDEX statement to publication-restricted proposals.
func TestProjectIndexStatementsSkipsPublicationRestrictedProposal(t *testing.T) {
	projector := &publicReportProjector{
		catalog: sqli18n.NewCatalog(),
		report: &analysis.AnalyzeResult{
			Context: analysis.AnalysisContext{Language: "en"},
			Tables: []analysis.TableSnapshot{{
				ID:       "table/app.orders",
				Identity: analysis.RelationIdentity{Schema: "app", Name: "orders"},
			}},
			Recommendations: []analysis.Recommendation{{
				ID: "rec-restricted",
				Decision: analysis.RecommendationDecision{
					Outcome: "ADVISE",
					Code:    "BENEFIT_PUBLICATION_RESTRICTED",
				},
				Actions: []analysis.RecommendedAction{{
					ID:     "act-1",
					Kind:   "INDEX",
					Target: analysis.SQLTarget{TableID: "table/app.orders"},
					Definition: analysis.ActionPayload{
						Index: &analysis.IndexDefinition{
							Name: "idx_orders_a",
							Keys: []analysis.IndexKeyPart{{Column: "a", Direction: "ASC"}},
						},
					},
					Execution: analysis.ActionExecution{Availability: "ADVISORY_ONLY"},
				}},
			}},
		},
	}
	projector.projectIndexStatements()
	if stmt := projector.report.Recommendations[0].Actions[0].Statement; stmt != nil {
		t.Fatalf("publication-restricted proposal must not emit CREATE INDEX statement, got %+v", stmt)
	}
}
