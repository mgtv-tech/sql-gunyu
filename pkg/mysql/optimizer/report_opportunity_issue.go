package optimizer

import (
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisreport"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// projectOpportunityImprovementIssues consumes recorded selection evidence. It
// neither evaluates candidates nor changes optimizer facts or generation sources.
func (p *publicReportProjector) projectOpportunityImprovementIssues() {
	w := p.facts.WhatIf
	if p.report.Context.Mode == "STATIC" || w == nil || w.Status != StatusEvaluatedImproved || w.CandidateOutcome == nil ||
		w.CandidateOutcome.Decision != CandidateDecisionRecommended || w.benefitPublicationCode() != "" ||
		!validModelComparison(w) || w.Baseline.TotalCost <= 0 ||
		w.Candidate.TotalCost >= w.Baseline.TotalCost || w.Candidate.TotalCost <= 0 || w.Scope != ScopeWholeQuery {
		return
	}
	defer func() {
		for _, issue := range p.report.Issues {
			if issue.Code == string(IssueIndexDesignImprovement) {
				return
			}
		}
		if len(p.facts.opportunities) == 0 {
			return
		}
		for _, notice := range p.report.Assessment.Limitations {
			if notice.Code == "INDEX_IMPROVEMENT_EVIDENCE_INCOMPLETE" {
				return
			}
		}
		p.report.Assessment.Limitations = append(p.report.Assessment.Limitations, analysisreport.Notice(p.catalog, p.report.Context.Language,
			"INDEX_IMPROVEMENT_EVIDENCE_INCOMPLETE", "The selected design lacks complete attributable index-use or action-set evidence for an index-improvement finding. Candidate assessments remain available; no additional diagnosis is asserted."))
	}()
	selected := w.CandidateOutcome.SelectedDesign
	if selected == nil || selected.Status != "EVALUATED" || selected.Plan == nil || selected.DesignFingerprint == "" ||
		selected.Plan.PlanDigest != w.Candidate.PlanDigest || selected.Plan.TotalCost != w.Candidate.TotalCost ||
		selected.Model != w.Model || w.Model.Name == "" || w.Model.Version == "" || w.Model.Unit == "" ||
		selected.StatisticsIdentity == "" || selected.BaselineDesignFingerprint == "" {
		return
	}
	threshold := w.CandidateOutcome.RecommendationThresholdPercent
	gain := improvementPercent(w.Baseline.TotalCost, w.Candidate.TotalCost)
	if math.IsNaN(threshold) || math.IsInf(threshold, 0) || math.IsNaN(gain) || math.IsInf(gain, 0) {
		return
	}
	inputs := collectEvaluationInputs(p.facts.Issues, p.facts.opportunities)
	bySource := map[string]evaluationInput{}
	for _, input := range inputs {
		if input.Origin.Kind == evaluationOriginOpportunity && input.Suggestion != nil {
			bySource[input.Origin.ID+":"+input.Suggestion.ID] = input
		}
	}
	candidates := map[string]*analysis.CandidateReport{}
	for i := range p.report.Assessment.Candidates {
		c := &p.report.Assessment.Candidates[i]
		candidates[c.ID] = c
	}
	evaluations := map[string]*analysis.EvaluationReport{}
	for i := range p.report.Assessment.Evaluations {
		e := &p.report.Assessment.Evaluations[i]
		evaluations[e.ID] = e
	}
	// Physical overlay identity is checked against the original suggestion, not
	// only its generated index name. Occurrence matching additionally checks the
	// bound alias/query block in the selected plan's access evidence.
	designs := map[string]recordedDesign{}
	for _, d := range appliedScenarioDesign(w) {
		designs[d.SuggestionID] = d
	}
	used := map[string][]evaluationInput{}
	aliases := map[string]string{}
	for _, record := range w.CandidateOutcome.Candidates {
		for _, source := range record.Sources {
			aliases[source.SuggestionID] = record.SuggestionID
		}
	}
	for _, record := range w.CandidateOutcome.Candidates {
		if !record.Selected || !record.Recommended || !record.Valid || !record.Used || record.DecisionCode != "RECOMMENDED_ABOVE_THRESHOLD" {
			continue
		}
		d, ok := designs[record.SuggestionID]
		if !ok {
			continue
		}
		for _, source := range record.Sources {
			input, ok := bySource[source.OpportunityID+":"+source.SuggestionID]
			if !ok || input.Origin.opportunityKind != OpportunityIndexDesign {
				continue
			}
			copy := *input.Suggestion
			copy.ID = record.SuggestionID
			if !w.opportunityUses[opportunityUseKey(input)] || !d.matches(&copy) || !opportunityAccessUsed(input.Origin.Target, d, w.Candidate.Accesses) {
				continue
			}
			used[record.SuggestionID] = append(used[record.SuggestionID], input)
		}
	}
	publicSources := map[string]string{}
	for _, input := range inputs {
		if input.Suggestion == nil {
			continue
		}
		id := input.Suggestion.ID
		if alias := aliases[id]; alias != "" && alias != id {
			continue
		}
		publicSources[reportCandidateID(input.Origin.reportID(), input.Suggestion)] = id
	}
	for i := range p.report.Recommendations {
		rec := &p.report.Recommendations[i]
		if rec.Decision.Outcome != "RECOMMEND" || rec.Benefit.Status != "QUANTIFIED" {
			continue
		}
		var e *analysis.EvaluationReport
		for _, benefit := range rec.Benefit.Assessments {
			candidate := evaluations[benefit.EvaluationID]
			if benefit.Basis == "INTERNAL_MODEL" && benefit.Scope.Kind == "WHOLE_QUERY" && benefit.Attribution == "EXACT_ACTION_SET" &&
				candidate != nil && candidate.ID == analysis.SemanticID("evaluation", p.report.Context.Identity, "mysql-what-if") && candidate.Status == "COMPLETE" && candidate.Comparable() &&
				sameActionIDs(rec.Actions, benefit.ActionIDs) && sameActionIDs(rec.Actions, candidate.Scenario.ActionIDs) {
				e = candidate
				break
			}
		}
		if e == nil {
			continue
		}
		var targets []analysis.SQLTarget
		var identities []string
		var participating []*analysis.CandidateReport
		complete := true
		for _, id := range rec.Provenance.CandidateIDs {
			c := candidates[id]
			if c == nil || c.Disposition != "RECOMMENDED" {
				complete = false
				break
			}
			participating = append(participating, c)
			for _, input := range used[publicSources[id]] {
				target := p.originTarget(&input.Origin)
				if target.TableID == "" || target.ReferenceID == "" {
					complete = false
					break
				}
				targets = append(targets, target)
				identities = append(identities, improvementOccurrenceIdentity(input.Origin))
			}
		}
		if !complete || len(targets) == 0 {
			continue
		}
		sort.Strings(identities)
		id := analysis.SemanticID("issue", string(IssueIndexDesignImprovement), strings.Join(uniqueGlobalStrings(identities), "|"))
		exists := false
		for _, issue := range p.report.Issues {
			if issue.ID == id {
				exists = true
				break
			}
		}
		if exists {
			continue
		}
		p.materializeOpportunityIssue(rec, e, id, targets, participating, threshold)
	}
}

// Recommendation actions are evidence, not the identity of the diagnosed
// relation occurrence. Changing index shape must not rename that occurrence.
func improvementOccurrenceIdentity(origin evaluationOrigin) string {
	t := origin.Target
	database, table, alias := t.Relation.Database, t.Relation.Table, t.TableAlias
	if !origin.binding.relationKey.Empty() {
		database, table = origin.binding.relationKey.Database, origin.binding.relationKey.Table
	}
	if origin.binding.sourceTable != nil {
		alias = origin.binding.sourceTable.Canonicalizer().Identifier(alias)
	}
	return analysis.SemanticID("occurrence", database, table, alias, strconv.Itoa(t.QueryBlockID), t.PlanPath, t.Clause)
}

func opportunityAccessUsed(t OpportunityTarget, d recordedDesign, accesses []ModelAccessSnapshot) bool {
	if !strings.EqualFold(t.Relation.Database, d.Database) || !strings.EqualFold(t.Relation.Table, d.Table) || t.QueryBlockID <= 0 || t.TableAlias == "" {
		return false
	}
	for _, a := range accesses {
		if a.Database == d.Database && a.PhysicalTable == d.Table && (a.QueryBlockID == 0 || a.QueryBlockID == t.QueryBlockID) &&
			strings.EqualFold(a.Alias, t.TableAlias) && indexNameInAccess(a.indexNames, d.Name) {
			return true
		}
	}
	return false
}

func sameActionIDs(actions []analysis.RecommendedAction, ids []string) bool {
	if len(actions) == 0 || len(actions) != len(ids) {
		return false
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			return false
		}
		seen[id] = true
	}
	for _, action := range actions {
		if !seen[action.ID] {
			return false
		}
	}
	return true
}

func (p *publicReportProjector) materializeOpportunityIssue(rec *analysis.Recommendation, e *analysis.EvaluationReport, id string, targets []analysis.SQLTarget, candidates []*analysis.CandidateReport, threshold float64) {
	w := p.facts.WhatIf
	policyID := analysis.SemanticID("policy", e.ID, "RECORDED_MODEL_EFFICIENCY_GAIN_THRESHOLD")
	policyRef := analysis.EvidenceRef{Kind: "POLICY_FACT", ObjectID: policyID}
	evaluationRef := analysis.EvidenceRef{Kind: "EVALUATION", ObjectID: e.ID}
	policyFound := false
	for _, fact := range p.report.Assessment.Evidence {
		if fact.ID == policyID {
			policyFound = true
			break
		}
	}
	if !policyFound {
		p.report.Assessment.Evidence = append(p.report.Assessment.Evidence, analysis.EvidenceRecord{ID: policyID, Kind: "POLICY_FACT", Source: "INTERNAL_MODEL", Quality: "RECORDED_POLICY", ClaimStrength: "FACT", Dependencies: []analysis.EvidenceRef{}, Policy: &analysis.PolicyFact{ID: policyID, MinimumImprovementPercent: &threshold}})
	}
	title := analysisreport.FromRef(p.catalog, p.report.Context.Language, publicMessageRef(NewMessageRef(ReportIndexImprovementTitle, nil), ""), ReportIndexImprovementTitle.ID, ReportIndexImprovementTitle.Other)
	validation := analysisreport.FromRef(p.catalog, p.report.Context.Language, publicMessageRef(NewMessageRef(ReportIndexImprovementValidation, nil), ""), ReportIndexImprovementValidation.ID, ReportIndexImprovementValidation.Other)
	args := map[string]any{"BaselineCost": formatWhatIfCost(w.Baseline.TotalCost), "CandidateCost": formatWhatIfCost(w.Candidate.TotalCost), "ImprovementPercent": formatWhatIfPercent((1 - w.Candidate.TotalCost/w.Baseline.TotalCost) * 100), "ThresholdPercent": formatWhatIfPercent(threshold)}
	message := ReportIndexImprovementCombined
	names := []string{}
	for _, action := range rec.Actions {
		if action.Definition.Index != nil {
			name := displayOpportunityIndex(action.Definition.Index)
			for _, table := range p.report.Tables {
				if table.ID == action.Target.TableID {
					name = table.Identity.Schema + "." + table.Identity.Name + " " + name
					break
				}
			}
			names = append(names, name)
		}
	}
	args["TargetSummary"] = strings.Join(names, "; ")
	if len(rec.Actions) == 1 && rec.Actions[0].Kind == "INDEX" {
		message = ReportIndexImprovementSingle
		args["IndexDefinition"] = displayOpportunityIndex(rec.Actions[0].Definition.Index)
		for _, table := range p.report.Tables {
			if table.ID == rec.Actions[0].Target.TableID {
				args["QualifiedTable"] = table.Identity.Schema + "." + table.Identity.Name
			}
		}
	}
	description := analysisreport.FromRef(p.catalog, p.report.Context.Language, publicMessageRef(NewMessageRef(message, args), ""), message.ID, message.Other)
	findingID := analysis.SemanticID("evidence", id, "model_improvement")
	refs := []analysis.EvidenceRef{{Kind: "FINDING", ObjectID: findingID}}
	p.report.Assessment.Evidence = append(p.report.Assessment.Evidence, analysis.EvidenceRecord{ID: findingID, Kind: "FINDING", Source: "INTERNAL_MODEL", Quality: "MODEL_ESTIMATE", ClaimStrength: "ESTIMATE", Dependencies: []analysis.EvidenceRef{evaluationRef, policyRef}, Finding: &analysis.FindingFact{Rule: "table_index", Code: string(IssueIndexDesignImprovement), Targets: targets}})
	severity := p.facts.improvementSeverity
	issue := &analysis.Issue{ID: id, Code: string(IssueIndexDesignImprovement), Type: string(IssueIndexDesignImprovement), Rule: "table_index", Category: "INDEX", Source: analysis.IssueSourceCombined, Severity: severity, Title: title, Description: description, Message: title.Text, Targets: targets, Evidence: refs, Advice: analysis.IssueAdvice{Status: "RECOMMENDATION_AVAILABLE", ReasonCode: "MODEL_IMPROVEMENT_QUALIFIED", Message: &validation}, Suggestions: []*analysis.Suggestion{}}
	p.report.Issues = append(p.report.Issues, issue)
	rec.IssueIDs = append(rec.IssueIDs, id)
	rec.Rationale.Observations = append(rec.Rationale.Observations, analysis.RationaleClaim{Code: issue.Code, Basis: "INTERNAL_MODEL", ClaimStrength: "ESTIMATE", Message: description, EvidenceRefs: refs})
	rec.Limitations = append(rec.Limitations, analysis.Notice{ID: analysis.SemanticID("notice", id, "validation"), Code: "MODEL_IMPROVEMENT_REQUIRES_VALIDATION", Message: validation, Targets: targets})
	for _, c := range candidates {
		c.IssueIDs = append(c.IssueIDs, id)
	}
}

func displayOpportunityIndex(index *analysis.IndexDefinition) string {
	if index == nil {
		return ""
	}
	keys := make([]string, 0, len(index.Keys))
	for _, key := range index.Keys {
		value := key.Column
		if key.PrefixLength != nil {
			value += "(" + strconv.FormatInt(*key.PrefixLength, 10) + ")"
		}
		if key.Direction == "DESC" {
			value += " DESC"
		}
		keys = append(keys, value)
	}
	return "(" + strings.Join(keys, ", ") + ")"
}

func indexNameInAccess(names []string, name string) bool {
	for _, candidate := range names {
		if strings.EqualFold(candidate, name) {
			return true
		}
	}
	return false
}
