package optimizer

import (
	"git.imgo.tv/ft/sql-gunyu/internal/analysisreport"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
)

// publishIndexCandidate retains the engine decision without treating every
// generated design as approved advice or promoting legacy SQL to executable DDL.
func (p *publicReportProjector) publishIndexCandidate(c analysis.CandidateReport, suggestion *Suggestion) {
	disposition, code := "NOT_EVALUATED", "EVALUATION_DISABLED"
	message := c.FinalDecision.Message
	if w := p.facts.WhatIf; w != nil {
		if len(p.report.Assessment.Evaluations) > 0 && p.report.Assessment.Evaluations[0].Status == "NOT_EVALUABLE" {
			disposition, code = "NOT_EVALUABLE", p.report.Assessment.Evaluations[0].Decision.ReasonCode
			message = p.change("candidate_not_evaluable", code, "The index candidate could not be evaluated; review the recorded evaluation limitations.")
		} else if p.isSelected(suggestion.ID) {
			disposition, code = "RECOMMENDED", "RECOMMENDATION_POLICY_PASSED"
		}
		// A recorded rejection takes precedence over an inconsistent selected list.
		for _, rejected := range w.RejectedSuggestions {
			if rejected.SuggestionID == suggestion.ID {
				disposition, code = "REJECTED", string(rejected.Code)
				if rejected.Code == WhatIfRejectionEvaluationFailed {
					disposition = "NOT_EVALUABLE"
				}
				if code == "" {
					code = "CANDIDATE_REJECTED"
				}
				message = analysisreport.FromRef(p.catalog, p.report.Context.Language, publicMessageRef(rejected.ReasonRef, rejected.Reason), "report.candidate_rejected", "The candidate did not pass the recorded recommendation policy.")
				break
			}
		}
		if len(p.report.Assessment.Evaluations) > 0 {
			c.EvaluationIDs = []string{p.report.Assessment.Evaluations[0].ID}
		}
	}
	if w := p.facts.WhatIf; w != nil && w.CandidateOutcome != nil {
		for _, record := range w.CandidateOutcome.Candidates {
			if record.SuggestionID != suggestion.ID {
				continue
			}
			switch record.DecisionCode {
			case "SEARCH_INCOMPLETE":
				disposition, code = "NOT_EVALUATED", record.DecisionCode
			case "SUPERSEDED":
				disposition, code = "SUPERSEDED", record.DecisionCode
			case "EVALUATION_FAILED":
				disposition, code = "NOT_EVALUABLE", record.DecisionCode
			default:
				continue
			}
			message = analysisreport.FromRef(p.catalog, p.report.Context.Language, publicMessageRef(record.ReasonRef, record.Reason), "report.candidate_rejected", record.Reason)
		}
	}
	c.Disposition = disposition
	c.FinalDecision = analysisreport.Decision(c.ID, "CANDIDATE", "RECOMMENDATION", disposition, code, message)
	if len(c.EvaluationIDs) > 0 {
		c.FinalDecision.EvaluationID = c.EvaluationIDs[0]
	}
	var related []*analysis.Issue
	for _, entry := range p.report.Issues {
		for _, sourceID := range c.IssueIDs {
			if entry.ID == sourceID {
				related = append(related, entry)
				c.Evidence = append(c.Evidence, entry.Evidence...)
				break
			}
		}
	}
	p.report.Assessment.Candidates = append(p.report.Assessment.Candidates, c)

	if disposition != "RECOMMENDED" {
		for _, source := range related {
			if source.Advice.Status != "RECOMMENDATION_AVAILABLE" && source.Advice.Status != "ADVISORY_ONLY" {
				source.Advice = analysis.IssueAdvice{Status: "NO_RECOMMENDATION", ReasonCode: code, Message: &message}
			}
		}
		return
	}
	var reason *analysis.Message
	if suggestion.BasisRef != nil {
		value := analysisreport.FromRef(p.catalog, p.report.Context.Language, publicMessageRef(suggestion.BasisRef, suggestion.Basis), "report.mysql.index_basis", "Recorded index opportunity")
		reason = &value
	}
	rec := analysisreport.Proposal(c, suggestion.Priority, c.FinalDecision.Message, reason, p.report.Context.Language, p.catalog)
	// The complete modeled index-plus-hint design can be recommended without
	// claiming semantic execution qualification or publishing executable SQL.
	if c.Kind == "COMPOSITE" && p.recordedIndex(suggestion) && c.Disposition == "RECOMMENDED" {
		rec.Decision.Outcome, rec.Decision.Code = "RECOMMEND", "RECORDED_COMPOSITE_MODEL_DESIGN"
		rec.Decision.Message = analysisreport.Message(p.catalog, p.report.Context.Language, "report.mysql.composite_model_design", "The complete index and hint design passed the recorded model policy. Review and validate every action together; executable SQL is not supplied.", nil)
	}
	// Selected IDs alone do not prove a one-to-one match between the legacy SQL
	// actions and the public definition. Keep execution closed until it is proven.
	if sql := p.qualifiedIndexSQL(c, suggestion); sql != "" && rec.Decision.Outcome == "RECOMMEND" {
		if p.qualifiedSQL == nil {
			p.qualifiedSQL = map[string]string{}
		}
		p.qualifiedSQL[c.Actions[0].ID] = sql
	} else if p.recordedIndex(suggestion) {
		rec.Limitations = append(rec.Limitations, analysisreport.Notice(p.catalog, p.report.Context.Language, "INDEX_DDL_CAPABILITY_NOT_VALIDATED", "The evaluated index design is recorded, but DDL capability and current schema conflicts have not been validated. Execution remains unavailable."))
	} else {
		rec.Limitations = append(rec.Limitations, analysisreport.Notice(p.catalog, p.report.Context.Language, "LEGACY_ACTION_QUALIFICATION_NOT_RECORDED", "The legacy analyzer has not recorded exact executable action qualification. Review the index design before applying changes."))
	}
	p.report.Recommendations = append(p.report.Recommendations, rec)
	for _, source := range related {
		if rec.Decision.Outcome == "RECOMMEND" {
			source.Advice = analysis.IssueAdvice{Status: "RECOMMENDATION_AVAILABLE"}
		} else if source.Advice.Status != "RECOMMENDATION_AVAILABLE" {
			source.Advice = analysis.IssueAdvice{Status: "ADVISORY_ONLY", ReasonCode: rec.Decision.Code, Message: &rec.Decision.Message}
		}
	}
}
