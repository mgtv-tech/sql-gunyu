package optimizer

import (
	"math"
	"slices"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisreport"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

const (
	looseScanPublicationCode          = "LOOSE_SCAN_CONDITIONAL_KEY_EVIDENCE_MISSING"
	firstMatchPublicationCode         = "FIRST_MATCH_CONDITIONAL_PROBE_EVIDENCE_MISSING"
	baselineLooseScanPublicationCode  = "BASELINE_LOOSE_SCAN_CONDITIONAL_KEY_EVIDENCE_MISSING"
	baselineFirstMatchPublicationCode = "BASELINE_FIRST_MATCH_CONDITIONAL_PROBE_EVIDENCE_MISSING"
	costIntervalCrossesThresholdCode  = "MODEL_BENEFIT_INTERVAL_CROSSES_THRESHOLD"
)

func (m ModelPlanEstimate) lookupPublicationCode() string {
	switch {
	case m.LooseScanUsesRowMarginal:
		return looseScanPublicationCode
	case m.FirstMatchUsesUnconditionedFanout:
		return firstMatchPublicationCode
	default:
		return ""
	}
}

func (m ModelPlanEstimate) baselineLookupPublicationCode() string {
	switch {
	case m.LooseScanUsesRowMarginal:
		return baselineLooseScanPublicationCode
	case m.FirstMatchUsesUnconditionedFanout:
		return baselineFirstMatchPublicationCode
	default:
		return ""
	}
}

// conservativeReductionCrossesThreshold checks whether the worst-case relative
// efficiency improvement within recorded cost intervals
// ((baselineLower / candidateUpper - 1) * 100) fails to clear the
// recommendation threshold.
func (w *WhatIfEvaluation) conservativeReductionCrossesThreshold() bool {
	if w == nil || w.Status != StatusEvaluatedImproved || (!w.Baseline.HasCostInterval && !w.Candidate.HasCostInterval) {
		return false
	}
	baseLower := w.Baseline.lowerBoundCost()
	candUpper := w.Candidate.upperBoundCost()
	if baseLower <= 0 || math.IsNaN(baseLower) || math.IsInf(baseLower, 0) || candUpper < 0 || math.IsNaN(candUpper) || math.IsInf(candUpper, 0) {
		return true
	}
	if candUpper == 0 {
		return false
	}
	threshold := 0.0
	if w.CandidateOutcome != nil && w.CandidateOutcome.RecommendationThresholdPercent > 0 {
		threshold = w.CandidateOutcome.RecommendationThresholdPercent
	} else if w.RecommendationThresholdPercent > 0 {
		threshold = w.RecommendationThresholdPercent
	}
	conservative := improvementPercent(baseLower, candUpper)
	return math.IsNaN(conservative) || math.IsInf(conservative, 0) || conservative <= 0 || conservative < threshold
}

// benefitPublicationNoticeCodes collects all two-sided evidence or interval
// restrictions that prevent publishing a quantified benefit or executable DDL.
func (w *WhatIfEvaluation) benefitPublicationNoticeCodes() []string {
	if w == nil {
		return nil
	}
	var codes []string
	if w.Candidate.LooseScanUsesRowMarginal {
		codes = append(codes, looseScanPublicationCode)
	}
	if w.Candidate.FirstMatchUsesUnconditionedFanout {
		codes = append(codes, firstMatchPublicationCode)
	}
	if w.Baseline.LooseScanUsesRowMarginal {
		codes = append(codes, baselineLooseScanPublicationCode)
	}
	if w.Baseline.FirstMatchUsesUnconditionedFanout {
		codes = append(codes, baselineFirstMatchPublicationCode)
	}
	if w.conservativeReductionCrossesThreshold() {
		codes = append(codes, costIntervalCrossesThresholdCode)
	}
	return codes
}

func (w *WhatIfEvaluation) benefitPublicationCode() string {
	codes := w.benefitPublicationNoticeCodes()
	if len(codes) == 0 {
		return ""
	}
	return codes[0]
}

func (p *publicReportProjector) lookupPublicationNotice(code string) analysis.Notice {
	message := "FirstMatch uses average lookup fanout for the bound index columns before applying ancestor bindings. The actual probe keys may have a different distribution. The comparison is available for review only."
	switch code {
	case looseScanPublicationCode:
		message = "The candidate's LooseScan uses matching rows as an upper estimate for distinct-key lookups. Evidence for the number of keys after filtering is missing, so the comparison is available for review only."
	case baselineLooseScanPublicationCode:
		message = "The baseline's LooseScan uses matching rows as an upper estimate for distinct-key lookups and cannot establish a reliable baseline lower bound. The comparison is available for review only."
	case baselineFirstMatchPublicationCode:
		message = "The baseline's FirstMatch uses average lookup fanout before applying ancestor bindings and cannot establish a reliable baseline lower bound. The comparison is available for review only."
	case costIntervalCrossesThresholdCode:
		message = "Recorded model cost intervals allow the conservative efficiency improvement (baseline lower bound / candidate upper bound - 1) to fall below the recommendation threshold. The comparison is available for review only."
	}
	return analysisreport.Notice(p.catalog, p.report.Context.Language, code, message)
}

func lookupPublicationRestricted(code string) bool {
	return code == looseScanPublicationCode ||
		code == firstMatchPublicationCode ||
		code == baselineLooseScanPublicationCode ||
		code == baselineFirstMatchPublicationCode ||
		code == costIntervalCrossesThresholdCode ||
		code == "BENEFIT_PUBLICATION_RESTRICTED"
}

func recommendationPublicationRestricted(rec *analysis.Recommendation) bool {
	if rec == nil {
		return false
	}
	if lookupPublicationRestricted(rec.Decision.Code) {
		return true
	}
	for _, n := range rec.Benefit.Limitations {
		if lookupPublicationRestricted(n.Code) {
			return true
		}
	}
	for _, n := range rec.Limitations {
		if lookupPublicationRestricted(n.Code) {
			return true
		}
	}
	return false
}

func canPublishMySQLBenefit(e *analysis.EvaluationReport) bool {
	return !slices.ContainsFunc(e.Limitations, func(notice analysis.Notice) bool {
		return lookupPublicationRestricted(notice.Code)
	})
}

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
	// The assessment retains the selected plan and its estimates. Publishing a
	// quantified benefit requires sufficient evidence on both baseline and
	// candidate plans and a conservative gain above the threshold.
	var benefitLimits []analysis.Notice
	if w := p.facts.WhatIf; disposition == "RECOMMENDED" && w != nil {
		if codes := w.benefitPublicationNoticeCodes(); len(codes) > 0 {
			benefitLimits = make([]analysis.Notice, 0, len(codes))
			for _, limitCode := range codes {
				benefitLimits = append(benefitLimits, p.lookupPublicationNotice(limitCode))
			}
			primary := benefitLimits[0]
			disposition, code, message = "ADVISORY_ONLY", primary.Code, primary.Message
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

	if disposition != "RECOMMENDED" && disposition != "ADVISORY_ONLY" {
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
	if len(benefitLimits) > 0 {
		rec.Decision.Message = benefitLimits[0].Message
		rec.Benefit.Summary = benefitLimits[0].Message
		rec.Benefit.Limitations = append(rec.Benefit.Limitations, benefitLimits...)
	} else if sql := p.qualifiedIndexSQL(c, suggestion); sql != "" && rec.Decision.Outcome == "RECOMMEND" {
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
