package postgresqltestworkload

import (
	"fmt"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// IssueObservation is the stable subset consumed by PostgreSQL audit fixtures.
// SQL contains only explicitly available index actions linked to this issue.
type IssueObservation struct {
	ID, Rule, Code, Table, Title, Description string
	Severity                                  analysis.Severity
	Targets                                   []analysis.SQLTarget
	IndexSQL                                  []string
}

// ObserveIssues retains report identities without reconstructing recommendations
// from advisory text or assigning another issue's action to this issue.
func ObserveIssues(report *analysis.AnalyzeResult) ([]IssueObservation, error) {
	if report == nil {
		return nil, nil
	}
	known := make(map[string]bool, len(report.Issues))
	for _, issue := range report.Issues {
		if issue == nil {
			return nil, fmt.Errorf("nil PostgreSQL audit issue")
		}
		if issue.ID == "" || known[issue.ID] {
			return nil, fmt.Errorf("missing or duplicate PostgreSQL issue identity")
		}
		known[issue.ID] = true
	}
	sqlByIssue := map[string][]string{}
	for _, recommendation := range report.Recommendations {
		for _, id := range recommendation.IssueIDs {
			if !known[id] {
				continue
			}
			for _, action := range recommendation.Actions {
				if action.Kind == "INDEX" && action.Execution.Availability == "AVAILABLE" && strings.TrimSpace(action.Execution.SQL) != "" {
					sqlByIssue[id] = append(sqlByIssue[id], action.Execution.SQL)
				}
			}
		}
	}
	out := make([]IssueObservation, 0, len(report.Issues))
	for _, issue := range report.Issues {
		targets := append([]analysis.SQLTarget(nil), issue.Targets...)
		for i := range targets {
			targets[i].Columns = append([]string(nil), targets[i].Columns...)
		}
		out = append(out, IssueObservation{ID: issue.ID, Rule: issue.Rule, Code: issue.Code, Table: issue.Table, Title: issue.Title.Text, Description: issue.Description.Text, Severity: issue.Severity, Targets: targets, IndexSQL: append([]string(nil), sqlByIssue[issue.ID]...)})
	}
	return out, nil
}

// PhysicalDesignEvaluation resolves exactly one physical comparison, preferring
// a recommendation's explicit evidence identity over an arbitrary first plan.
func PhysicalDesignEvaluation(report *analysis.AnalyzeResult) *analysis.EvaluationReport {
	if report == nil {
		return nil
	}
	selected := map[string]bool{}
	for _, recommendation := range report.Recommendations {
		if id := recommendation.Validation.ModelComparison.EvaluationID; id != "" {
			selected[id] = true
		}
	}
	var result *analysis.EvaluationReport
	for i := range report.Assessment.Evaluations {
		evaluation := &report.Assessment.Evaluations[i]
		if evaluation.Kind != "PHYSICAL_DESIGN" || (len(selected) > 0 && !selected[evaluation.ID]) {
			continue
		}
		if result != nil {
			return nil
		}
		result = evaluation
	}
	return result
}
