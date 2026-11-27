package optimizer

import (
	"strconv"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// projectCandidateScenarios reuses the public evaluation schema for attributable designs.
// Missing action mappings remain partial and cannot qualify executable recommendations.
func (p *publicReportProjector) projectCandidateScenarios() {
	defer p.linkCandidateEvaluations()
	w := p.facts.WhatIf
	if w == nil || w.CandidateOutcome == nil {
		return
	}
	seen := map[string]bool{}
	if selected := w.CandidateOutcome.SelectedDesign; selected != nil && len(p.report.Assessment.Evaluations) > 0 && len(p.report.Assessment.Evaluations[0].Scenario.CandidateIDs) == len(selected.Actions) {
		seen[selected.DesignFingerprint] = true
	}
	for _, record := range w.CandidateOutcome.Candidates {
		for _, s := range []*CandidateScenario{record.IndependentEvaluation, record.BestUsedEvaluation} {
			if s == nil || s.Status == "NOT_EVALUATED" || seen[s.DesignFingerprint] {
				continue
			}
			seen[s.DesignFingerprint] = true
			isolated := &WhatIfEvaluation{
				Status:                         StatusNotEvaluableUnsupported,
				Model:                          s.Model,
				Baseline:                       w.Baseline,
				Unsupported:                    s.Limitations,
				RecommendationThresholdPercent: w.RecommendationThresholdPercent,
				CandidateOutcome:               &CandidateOutcome{RecommendationThresholdPercent: w.CandidateOutcome.RecommendationThresholdPercent},
			}
			if s.Plan != nil {
				isolated.Status = StatusEvaluatedNoChange
				if s.Plan.TotalCost+1e-9 < w.Baseline.TotalCost {
					isolated.Status = StatusEvaluatedImproved
				}
				isolated.Candidate = *s.Plan
				isolated.Unsupported = nil
				isolated.Warnings = s.Limitations
			}
			isolated.appliedDesign = recordedScenarioDesign(s)
			e := p.publicEvaluation(isolated)
			e.ID = analysis.SemanticID("evaluation", p.report.Context.Identity, s.DesignFingerprint)
			// Preserve validation failures from publicEvaluation instead of
			// overwriting them with the pre-validation scenario status.
			e.Decision.Subject.ObjectID = e.ID
			if e.Comparison != nil && s.Plan.TotalCost > w.Baseline.TotalCost+1e-9 {
				e.Decision.ReasonCode = "MODEL_COST_INCREASED"
			}
			for i, a := range []*analysis.EvaluationAlternative{e.Baseline, e.Candidate} {
				if a == nil {
					continue
				}
				a.Context.StatisticsIdentity = s.StatisticsIdentity
				a.Context.CatalogIdentity = s.BaselineDesignFingerprint
				a.Context.ConstraintIdentity = w.BaselineConstraints
				if i == 1 {
					a.Context.ConstraintIdentity = s.ConstraintFingerprint
				}
				if a.Plan != nil {
					a.Plan.ID = analysis.SemanticID("plan", e.ID, strconv.Itoa(i))
					for j := range a.Plan.Accesses {
						access := &a.Plan.Accesses[j]
						access.ID = analysis.SemanticID("access", a.Plan.ID, strconv.Itoa(j))
						if s.Plan != nil && i == 1 && j < len(s.Plan.Accesses) {
							snapshot := s.Plan.Accesses[j]
							p.addTableReference(snapshot.Database, snapshot.PhysicalTable, snapshot.Alias, strconv.Itoa(snapshot.QueryBlockID), snapshot.PlanPath, "MAPPED")
						}
					}
				}
			}
			p.projectScenarioInto(isolated, &e)
			e.Decision.ID = analysis.SemanticID("decision", e.ID, e.Decision.Stage, e.Decision.Outcome, e.Decision.ReasonCode)
			p.report.Assessment.Evaluations = append(p.report.Assessment.Evaluations, e)
		}
	}
}

// Link both candidates and proposals after all exact scenarios have been mapped.
// A preliminary selected evaluation is not proof of action-set attribution.
func (p *publicReportProjector) linkCandidateEvaluations() {
	for i := range p.report.Assessment.Candidates {
		c := &p.report.Assessment.Candidates[i]
		if c.Disposition == "SUPERSEDED" && len(p.report.Assessment.Evaluations) > 0 {
			selected := p.report.Assessment.Evaluations[0].Scenario.CandidateIDs
			if len(selected) == 1 && selected[0] != c.ID {
				c.SupersededBy = selected[0]
			}
		}
		c.EvaluationIDs = nil
		c.FinalDecision.EvaluationID = ""
		for _, e := range p.report.Assessment.Evaluations {
			for _, id := range e.Scenario.CandidateIDs {
				if id == c.ID {
					c.EvaluationIDs = append(c.EvaluationIDs, e.ID)
					if c.FinalDecision.EvaluationID == "" {
						c.FinalDecision.EvaluationID = e.ID
					}
					break
				}
			}
		}
	}
	for i := range p.report.Recommendations {
		r := &p.report.Recommendations[i]
		r.Provenance.EvaluationIDs = []string{}
		for _, e := range p.report.Assessment.Evaluations {
			matched := len(r.Actions) > 0
			for _, action := range r.Actions {
				found := false
				for _, id := range e.Scenario.ActionIDs {
					found = found || id == action.ID
				}
				matched = matched && found
			}
			if matched {
				r.Provenance.EvaluationIDs = append(r.Provenance.EvaluationIDs, e.ID)
			}
		}
	}
}
