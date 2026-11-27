package optimizer

import (
	"strconv"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisreport"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// projectCandidateReasons preserves terminal discovery and pruning decisions
// even when no candidate survived. These are evidence, never executable advice.
func (p *publicReportProjector) projectCandidateReasons() {
	w := p.facts.WhatIf
	if w == nil || w.CandidateOutcome == nil || len(p.report.Assessment.Evaluations) == 0 {
		return
	}
	evaluation := &p.report.Assessment.Evaluations[0]
	seenActions := map[string]bool{}
	for index, reason := range w.CandidateOutcome.Reasons {
		message := analysisreport.FromRef(p.catalog, p.report.Context.Language, publicMessageRef(reason.MessageRef, reason.Message), "report.mysql.candidate_reason", "Review the recorded candidate decision before changing indexes.")
		targets := []analysis.SQLTarget{}
		if reason.Table != "" {
			targets = append(targets, p.target(&Issue{Database: reason.Database, Table: reason.Table, TableAlias: reason.TableAlias, QueryBlockID: reason.QueryBlockID, Clause: reason.Clause, Columns: reason.Columns}))
		}
		evaluation.Limitations = append(evaluation.Limitations, analysis.Notice{
			ID:   analysis.SemanticID("notice", evaluation.ID, "candidate-reason", reason.Code, strconv.Itoa(index)),
			Code: reason.Code, Message: message, Targets: targets,
		})
		if index == 0 && evaluation.Status == "NOT_EVALUABLE" {
			evaluation.Decision.Message = message
		}
		if reason.NextAction != "" && !seenActions[reason.NextAction] {
			p.report.Assessment.NextActions = append(p.report.Assessment.NextActions, analysis.NextAction{Code: reason.NextAction, Message: message})
			seenActions[reason.NextAction] = true
		}
		for _, issue := range p.report.Issues {
			old := p.issues[issue.ID]
			if old == nil || issue.Advice.Status != "NOT_EVALUATED" || reason.Table == "" ||
				old.Database != reason.Database || old.Table != reason.Table ||
				(reason.TableAlias != "" && old.TableAlias != reason.TableAlias) ||
				(reason.QueryBlockID != 0 && old.QueryBlockID != reason.QueryBlockID) {
				continue
			}
			issue.Advice = analysis.IssueAdvice{Status: "NO_RECOMMENDATION", ReasonCode: reason.Code, Message: &message}
		}
	}
}
