package analysisreport

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

// Proposal projects recorded candidate facts without approving new SQL or evaluating costs.
func Proposal(c analysis.CandidateReport, score int, title analysis.Message, reason *analysis.Message, lang string, catalog *sqli18n.Catalog) analysis.Recommendation {
	msg := func(id, english string) analysis.Message {
		return Message(catalog, lang, "report.proposal."+id, english, nil)
	}
	unknown := func(id, english string) analysis.ValidationRecord {
		return analysis.ValidationRecord{Status: "NOT_VALIDATED", Message: msg(id, english), EvidenceRefs: []analysis.EvidenceRef{}}
	}
	rec := analysis.Recommendation{
		ID: analysis.SemanticID("recommendation", c.ID), Kind: c.Kind, Priority: analysis.RecommendationPriority{Score: score}, Title: title,
		Summary:  msg("summary_unavailable", "Review the recorded opportunity; benefit and implementation safety require further validation."),
		IssueIDs: append([]string{}, c.IssueIDs...), Targets: append([]analysis.SQLTarget{}, c.Targets...), Actions: []analysis.RecommendedAction{},
		Rationale: analysis.RecommendationRationale{Observations: []analysis.RationaleClaim{}, Mechanisms: []analysis.RationaleClaim{}},
		Benefit:   analysis.RecommendationBenefit{Status: "UNAVAILABLE", Summary: msg("benefit_unavailable", "The benefit of this proposal cannot yet be quantified. Further evaluation is needed to assess its actual effect."), Assessments: []analysis.BenefitAssessment{}, Limitations: []analysis.Notice{}},
		Tradeoffs: analysis.RecommendationTradeoffs{Status: "NOT_ASSESSED", Items: []analysis.TradeoffItem{}},
		Validation: analysis.RecommendationValidation{
			SemanticSafety:  unknown("semantics_unvalidated", "It has not been verified that this proposal preserves the original SQL results or behavior."),
			ModelComparison: unknown("model_unvalidated", "No valid comparison is available for all operations in this proposal, so its overall benefit cannot yet be assessed."),
			PhysicalIndex:   unknown("index_unvalidated", "No physical index has been created or validated."),
			Runtime:         unknown("runtime_unvalidated", "Runtime performance has not been validated."),
		},
		Verification: []analysis.VerificationStep{}, Relations: []analysis.RecommendationRelation{}, Limitations: []analysis.Notice{},
		Decision:   analysis.RecommendationDecision{Outcome: "ADVISE", Code: c.FinalDecision.ReasonCode, Message: msg("advisory_decision", "A check identified a possible optimization, but its benefit has not been confirmed against the recommendation criteria. Further validation is needed."), PolicyChecks: []analysis.RecommendationPolicyCheck{}},
		Provenance: analysis.RecommendationProvenance{CandidateIDs: []string{c.ID}, EvaluationIDs: append([]string{}, c.EvaluationIDs...), RuleCodes: []string{c.Rule}},
	}
	if c.Disposition == "RECOMMENDED" {
		rec.Decision.Outcome = "RECOMMEND"
		rec.Decision.Message = msg("recorded_decision", "This proposal meets the applicability and recommendation criteria for this analysis. Its actual effect still needs validation.")
	}
	if len(c.GenerationReasons) > 0 {
		rec.Summary = c.GenerationReasons[0].Message
		rec.Rationale.Mechanisms = append(rec.Rationale.Mechanisms, c.GenerationReasons...)
		rec.Benefit.Status = "QUALITATIVE"
	} else if reason != nil && reason.Ref.ID != "" {
		rec.Summary = *reason
		rec.Rationale.Mechanisms = append(rec.Rationale.Mechanisms, analysis.RationaleClaim{Code: "RULE_RECORDED_MECHANISM", Message: *reason, Basis: "RULE_EVIDENCE", ClaimStrength: "CONDITIONAL_MECHANISM", EvidenceRefs: append([]analysis.EvidenceRef{}, c.Evidence...)})
		rec.Benefit.Status = "QUALITATIVE"
	} else {
		rec.Limitations = append(rec.Limitations, Notice(catalog, lang, "GENERATION_REASON_NOT_RECORDED", "The report lacks specific supporting evidence to explain why this recommendation may help."))
	}
	refs := []analysis.EvidenceRef{{Kind: "CANDIDATE", ObjectID: c.ID}}
	nonUnique, allRewrite := len(c.Actions) > 0, len(c.Actions) > 0
	hasIndex := false
	for _, a := range c.Actions {
		rec.Actions = append(rec.Actions, analysis.RecommendedAction{ID: a.ID, Kind: a.Kind, Target: a.Target, Definition: analysis.ActionPayload{Index: a.Index, Rewrite: a.Rewrite, Operational: a.Operational}, Execution: analysis.ActionExecution{Availability: "ADVISORY_ONLY"}, Preconditions: []analysis.ActionPrecondition{{Code: "RECHECK_CURRENT_SCHEMA", Message: msg("recheck_schema", "Before applying changes, check the latest schema, existing equivalent indexes, database version support, and a suitable change window.")}}, DependsOnActionIDs: []string{}})
		hasIndex = hasIndex || a.Kind == "INDEX"
		nonUnique = nonUnique && a.Kind == "INDEX" && a.Index != nil && a.Index.Unique != nil && !*a.Index.Unique && a.Index.Primary != nil && !*a.Index.Primary
		allRewrite = allRewrite && a.Kind == "REWRITE" && a.Rewrite != nil && a.Rewrite.Qualified && a.Rewrite.Executable && a.Rewrite.Selected && (a.Rewrite.SafetyStatus == "PROVEN_SAFE" || a.Rewrite.SafetyStatus == "CONDITIONALLY_SAFE") && len(a.Rewrite.EvidenceIdentities) > 0
	}
	if nonUnique {
		rec.Validation.SemanticSafety = analysis.ValidationRecord{Status: "PASSED", Basis: "STRUCTURAL_CHECK", Message: msg("nonunique_check", "This proposal only adds non-unique indexes and leaves the SQL unchanged. Structural checks have passed, but result consistency has not been verified through execution."), EvidenceRefs: refs}
	}
	if allRewrite {
		rec.Validation.SemanticSafety = analysis.ValidationRecord{Status: "PASSED", Basis: "RECORDED_REWRITE_QUALIFICATION", Message: msg("rewrite_check", "This rewrite passed applicability checks, but its results have not been compared with the original SQL through execution."), EvidenceRefs: refs}
	}
	if !nonUnique && !allRewrite {
		if c.Disposition == "RECOMMENDED" {
			rec.Decision.Code = "ACTION_QUALIFICATION_NOT_RECORDED"
		}
		rec.Decision.Outcome = "ADVISE"
		rec.Decision.Message = msg("advisory_decision", "A check identified a possible optimization, but its benefit has not been confirmed against the recommendation criteria. Further validation is needed.")
	}
	if !hasIndex {
		rec.Validation.PhysicalIndex.Status = "NOT_APPLICABLE"
	}
	if hasIndex {
		rec.Tradeoffs.Status = "PARTIAL"
		for _, v := range []struct{ kind, state, id, text string }{
			{"STORAGE", "NOT_QUANTIFIED", "storage", "Additional index storage is required; its size has not been estimated."},
			{"WRITE_MAINTENANCE", "QUALITATIVE", "writes", "Affected writes must maintain the new indexes; the impact has not been quantified."},
			{"DDL_OPERATION", "NOT_ASSESSED", "ddl", "Index creation duration, resource use and locking impact have not been assessed."},
			{"WORKLOAD_IMPACT", "NOT_ASSESSED", "workload", "Other queries and the overall workload have not been assessed."},
		} {
			rec.Tradeoffs.Items = append(rec.Tradeoffs.Items, analysis.TradeoffItem{Kind: v.kind, Assessment: v.state, Message: msg(v.id, v.text), EvidenceRefs: []analysis.EvidenceRef{}})
		}
	}
	for _, v := range []struct{ phase, kind, policy, id, text string }{
		{"BEFORE_APPLY", "SCHEMA_AND_OPERATION_REVIEW", "MANUAL_REVIEW", "review", "Review the current schema, workload, resource requirements and implementation window."},
		{"CONTROLLED_VALIDATION", "NATIVE_PLAN_COMPARISON", "EXPLICIT_AUTHORIZATION_REQUIRED", "plan", "After authorization, compare plans before and after optimization using EXPLAIN in an isolated test environment. Do not use EXPLAIN ANALYZE for this step, as it executes the statement."},
		{"CONTROLLED_VALIDATION", "RUNTIME_COMPARISON", "EXPLICIT_AUTHORIZATION_REQUIRED", "runtime", "After authorization, use representative business parameters in a test environment to verify result consistency, query performance, and the impact on writes."},
		{"AFTER_APPLY", "WORKLOAD_REGRESSION_REVIEW", "MANUAL_REVIEW", "after", "After an approved deployment, review the execution plan, actual duration, write performance, and the effect on other queries before deciding whether to keep or roll back the changes."},
	} {
		rec.Verification = append(rec.Verification, analysis.VerificationStep{ID: analysis.SemanticID("verification", rec.ID, v.kind), Phase: v.phase, Kind: v.kind, ExecutionPolicy: v.policy, Message: msg("verify_"+v.id, v.text)})
	}
	return isolatedProposal(rec)
}

func isolatedProposal(rec analysis.Recommendation) analysis.Recommendation {
	return (&analysis.AnalyzeResult{Recommendations: []analysis.Recommendation{rec}}).Clone().Recommendations[0]
}

// ScenarioIndexProposal builds one advisory proposal from the exact index
// actions and provenance of a comparable physical-design scenario.
func ScenarioIndexProposal(r *analysis.AnalyzeResult, e *analysis.EvaluationReport, actions []analysis.ActionDefinition,
	issueIDs, rules []string, score int, title, reason analysis.Message, catalog *sqli18n.Catalog) analysis.Recommendation {
	candidate := analysis.CandidateReport{
		ID: analysis.SemanticID("scenario_index_proposal", e.ID), Kind: "INDEX",
		IssueIDs: issueIDs, Actions: actions, EvaluationIDs: []string{e.ID}, Disposition: "ADVISORY_ONLY",
		GenerationReasons: []analysis.RationaleClaim{{
			Code: "NATIVE_COMBINATION_COST_REDUCED", Message: reason, Basis: "NATIVE_PLANNER",
			ClaimStrength: "ESTIMATE", EvidenceRefs: []analysis.EvidenceRef{{Kind: "EVALUATION", ObjectID: e.ID}},
		}},
	}
	for _, action := range actions {
		candidate.Targets = append(candidate.Targets, action.Target)
	}
	rec := Proposal(candidate, score, title, nil, r.Context.Language, catalog)
	rec.Provenance.CandidateIDs = sortedSet(e.Scenario.CandidateIDs)
	rec.Provenance.RuleCodes = sortedSet(rules)
	if rec.Validation.SemanticSafety.Status == "PASSED" {
		rec.Validation.SemanticSafety.EvidenceRefs = nil
		for _, id := range rec.Provenance.CandidateIDs {
			rec.Validation.SemanticSafety.EvidenceRefs = append(rec.Validation.SemanticSafety.EvidenceRefs, analysis.EvidenceRef{Kind: "CANDIDATE", ObjectID: id})
		}
	}
	projectBenefit(&rec, e, r, catalog)
	return isolatedProposal(rec)
}

// ProjectProposalBenefits groups only recorded exact scenarios, then copies comparisons.
// It never searches for combinations or executes an estimator or database operation.
// canPublish optionally limits benefit attribution without discarding a comparison.
func ProjectProposalBenefits(r *analysis.AnalyzeResult, catalog *sqli18n.Catalog, selectedEvaluationID string, canPublish func(*analysis.EvaluationReport) bool) {
	// Project the engine-selected design before independent comparisons. IDs
	// identify evidence; their lexical order must not select an optimization plan.
	sort.Slice(r.Assessment.Evaluations, func(i, j int) bool {
		a, b := r.Assessment.Evaluations[i].ID, r.Assessment.Evaluations[j].ID
		if (a == selectedEvaluationID) != (b == selectedEvaluationID) {
			return a == selectedEvaluationID
		}
		return a < b
	})
	for i := range r.Assessment.Evaluations {
		RecordComparison(&r.Assessment.Evaluations[i])
	}
	modelFindings := map[string]bool{}
	for _, evidence := range r.Assessment.Evidence {
		if evidence.Source == "INTERNAL_MODEL" && evidence.ClaimStrength == "ESTIMATE" {
			modelFindings[evidence.ID] = true
		}
	}
	for i := range r.Recommendations {
		rec := &r.Recommendations[i]
		for _, issue := range r.Issues {
			if contains(rec.IssueIDs, issue.ID) {
				basis := "RULE_EVIDENCE"
				if issue.Source == analysis.IssueSourceAST {
					basis = "AST_BINDER"
				} else if issue.Source == analysis.IssueSourceMetadata {
					basis = "METADATA"
				} else if issue.Source == analysis.IssueSourceExplain {
					basis = "NATIVE_PLANNER"
				}
				strength := "OBSERVED_FACT"
				for _, ref := range issue.Evidence {
					if modelFindings[ref.ObjectID] {
						basis, strength = "INTERNAL_MODEL", "ESTIMATE"
						break
					}
				}
				rec.Rationale.Observations = append(rec.Rationale.Observations, analysis.RationaleClaim{Code: issue.Code, Message: issue.Description, Basis: basis, ClaimStrength: strength, EvidenceRefs: append([]analysis.EvidenceRef{}, issue.Evidence...)})
			}
		}
	}
	for i := range r.Assessment.Evaluations {
		e := &r.Assessment.Evaluations[i]
		if e.Status != "COMPLETE" || len(e.Scenario.ActionIDs) == 0 || !e.Comparable() ||
			(e.ID != selectedEvaluationID && !e.Scenario.IndependentEvaluation) {
			continue
		}
		publishable := canPublish == nil || canPublish(e)
		indices := []int{}
		actions := []string{}
		for j, rec := range r.Recommendations {
			if !contains(rec.Provenance.EvaluationIDs, e.ID) {
				continue
			}
			if publishable && rec.Decision.Outcome != "RECOMMEND" {
				continue
			}
			if !publishable && rec.Decision.Outcome != "RECOMMEND" && rec.Decision.Outcome != "ADVISE" {
				continue
			}
			indices = append(indices, j)
			for _, a := range rec.Actions {
				actions = append(actions, a.ID)
			}
		}
		if len(indices) == 0 || !sameSet(actions, e.Scenario.ActionIDs) {
			continue
		}
		rec := combineProposals(r, indices, e.ID, catalog)
		removed := map[int]bool{}
		for _, j := range indices[1:] {
			removed[j] = true
		}
		remaining := []analysis.Recommendation{}
		for j, v := range r.Recommendations {
			if !removed[j] {
				if j == indices[0] {
					v = rec
				}
				remaining = append(remaining, v)
			}
		}
		r.Recommendations = remaining
		if publishable {
			projectBenefit(&rec, e, r, catalog)
		} else {
			if rec.Decision.Outcome == "RECOMMEND" {
				rec.Decision.Outcome = "ADVISE"
				rec.Decision.PolicyChecks = []analysis.RecommendationPolicyCheck{}
				var restrictionNotices []analysis.Notice
				for _, n := range e.Limitations {
					if n.Code == "" || n.Code == "MODEL_ROWS_SCOPE" || n.Code == "MODEL_PLAN_TREE_NOT_RECORDED" {
						continue
					}
					restrictionNotices = append(restrictionNotices, n)
				}
				switch {
				case len(restrictionNotices) > 0:
					rec.Decision.Code = restrictionNotices[0].Code
					rec.Decision.Message = restrictionNotices[0].Message
				case e.Decision.ReasonCode != "":
					rec.Decision.Code = e.Decision.ReasonCode
					rec.Decision.Message = e.Decision.Message
				default:
					rec.Decision.Code = "BENEFIT_PUBLICATION_RESTRICTED"
					rec.Decision.Message = Message(catalog, r.Context.Language, "report.proposal.publication_restricted", "Quantified benefit could not be published for this proposal; review the recorded evaluation limitations before applying.", nil)
				}
				if len(restrictionNotices) > 0 {
					rec.Benefit.Limitations = dedupeNotices(append(rec.Benefit.Limitations, restrictionNotices...))
					rec.Limitations = dedupeNotices(append(rec.Limitations, restrictionNotices...))
				}
			}
			for k := range rec.Actions {
				if rec.Actions[k].Execution.Availability == "AVAILABLE" || rec.Actions[k].Execution.SQL != "" {
					rec.Actions[k].Execution = analysis.ActionExecution{Availability: "ADVISORY_ONLY"}
				}
			}
		}
		for j := range r.Recommendations {
			if r.Recommendations[j].ID == rec.ID {
				r.Recommendations[j] = isolatedProposal(rec)
				break
			}
		}
	}
	if len(r.Recommendations) > 1 {
		for i := range r.Recommendations {
			r.Recommendations[i].Limitations = dedupeNotices(append(r.Recommendations[i].Limitations, Notice(catalog, r.Context.Language, "COMBINED_EFFECT_NOT_EVALUATED", "The effect and risks of applying these recommendations together have not been evaluated. Their benefit percentages cannot be added together.")))
		}
	}

}

func modelBenefitArgs(m analysis.MetricComparison) map[string]any {
	args := map[string]any{"Percent": *m.ReductionPercent}
	if m.Baseline != nil && m.Candidate != nil {
		if multiple, ok := sqli18n.ImprovementMultiple(*m.Baseline, *m.Candidate); ok {
			args["Multiple"] = multiple
		}
	}
	return args
}

func projectBenefit(rec *analysis.Recommendation, e *analysis.EvaluationReport, r *analysis.AnalyzeResult, catalog *sqli18n.Catalog) {
	if e.Comparison == nil || e.Comparison.Status != "COMPARABLE" || len(e.Comparison.Metrics) == 0 {
		return
	}
	basis := "INTERNAL_MODEL"
	if e.Baseline.Context.Provider == analysis.CostProviderPostgreSQLNativeHypoPG {
		basis = "NATIVE_PLANNER"
	}
	rec.Benefit.Assessments = append(rec.Benefit.Assessments, analysis.BenefitAssessment{EvaluationID: e.ID, Basis: basis, Scope: analysis.BenefitScope{Kind: string(e.Scenario.Scope)}, ActionIDs: sortedSet(e.Scenario.ActionIDs), Attribution: "EXACT_ACTION_SET", Metrics: e.Comparison.Metrics, PlanChanges: e.Comparison.PlanChanges})
	rec.Benefit.Status = "QUANTIFIED"
	rec.Benefit.Limitations = []analysis.Notice{}
	rec.Benefit.Summary = Message(catalog, r.Context.Language, "report.proposal.quantified", "Cost comparison is available for this proposal. Review the estimated changes before and after optimization; actual performance has not been validated.", nil)
	for _, m := range e.Comparison.Metrics {
		if m.Metric == "MODEL_COST" && m.ReductionPercent != nil {
			rec.Benefit.Summary = Message(catalog, r.Context.Language, "report.proposal.model_reduction", "The model estimates a query cost reduction of about {{formatPercent .Percent}}% for this proposal{{if .Multiple}}, about a {{formatMultiple .Multiple}}x improvement{{end}}. Validate actual performance in a test environment.", modelBenefitArgs(m))
			rec.Summary = rec.Benefit.Summary
		}
	}
	rec.Benefit.Limitations = append(rec.Benefit.Limitations, Notice(catalog, r.Context.Language, "NOT_RUNTIME_PREDICTION", "These results are model estimates. Confirm the execution plan chosen by the database and the actual query duration in a test environment."))
	rec.Validation.ModelComparison = analysis.ValidationRecord{Status: "PASSED", Basis: basis, EvaluationID: e.ID, Message: e.Comparison.Summary, EvidenceRefs: []analysis.EvidenceRef{{Kind: "EVALUATION", ObjectID: e.ID}}}
	for _, ref := range e.Decision.Evidence {
		for _, fact := range r.Assessment.Evidence {
			if ref.Kind != "POLICY_FACT" || fact.ID != ref.ObjectID || fact.Policy == nil || fact.Policy.MinimumImprovementPercent == nil || e.Comparison.Cost == nil || e.Comparison.Cost.ModelCostReductionPercent == nil {
				continue
			}
			actual, threshold := *e.Comparison.Cost.ModelCostReductionPercent, *fact.Policy.MinimumImprovementPercent
			if rec.Decision.Outcome != "RECOMMEND" || actual < threshold {
				continue
			}
			rec.Decision.PolicyChecks = append(rec.Decision.PolicyChecks, analysis.RecommendationPolicyCheck{Code: "MINIMUM_MODEL_COST_REDUCTION", Metric: "MODEL_COST_REDUCTION_PERCENT", Actual: actual, Operator: "GREATER_THAN_OR_EQUAL", Threshold: threshold, Result: "PASSED", EvaluationID: e.ID})
			rec.Decision.Code = "MODEL_BENEFIT_POLICY_PASSED"
			args := map[string]any{"Percent": actual, "Threshold": threshold}
			if e.Baseline != nil && e.Baseline.Plan != nil && e.Candidate != nil && e.Candidate.Plan != nil {
				if multiple, ok := sqli18n.ImprovementMultiple(e.Baseline.Plan.Summary.TotalCost, e.Candidate.Plan.Summary.TotalCost); ok {
					args["Multiple"] = multiple
				}
			}
			rec.Decision.Message = Message(catalog, r.Context.Language, "report.proposal.policy_passed", "The estimated model cost reduction of about {{formatPercent .Percent}}%{{if .Multiple}} (about a {{formatMultiple .Multiple}}x improvement){{end}} meets the configured recommendation threshold ({{.Threshold}}%). Actual performance still needs validation.", args)
		}
	}
}

func combineProposals(r *analysis.AnalyzeResult, indices []int, eid string, catalog *sqli18n.Catalog) analysis.Recommendation {
	sort.Slice(indices, func(i, j int) bool { return r.Recommendations[indices[i]].ID < r.Recommendations[indices[j]].ID })
	rec := isolatedProposal(r.Recommendations[indices[0]])
	kinds := map[string]bool{rec.Kind: true}
	for _, j := range indices[1:] {
		other := r.Recommendations[j]
		kinds[other.Kind] = true
		if other.Priority.Score > rec.Priority.Score {
			rec.Priority.Score = other.Priority.Score
		}
		rec.IssueIDs = append(rec.IssueIDs, other.IssueIDs...)
		rec.Targets = append(rec.Targets, other.Targets...)
		rec.Actions = append(rec.Actions, other.Actions...)
		rec.Provenance.CandidateIDs = append(rec.Provenance.CandidateIDs, other.Provenance.CandidateIDs...)
		rec.Provenance.RuleCodes = append(rec.Provenance.RuleCodes, other.Provenance.RuleCodes...)
		rec.Rationale.Observations = append(rec.Rationale.Observations, other.Rationale.Observations...)
		rec.Rationale.Mechanisms = append(rec.Rationale.Mechanisms, other.Rationale.Mechanisms...)
		rec.Benefit.Limitations = append(rec.Benefit.Limitations, other.Benefit.Limitations...)
		rec.Limitations = append(rec.Limitations, other.Limitations...)
		if rec.Decision.Outcome == "RECOMMEND" && other.Decision.Outcome == "ADVISE" {
			rec.Decision = other.Decision
		}
		if other.Validation.SemanticSafety.Status != "PASSED" {
			rec.Validation.SemanticSafety = other.Validation.SemanticSafety
		} else if rec.Validation.SemanticSafety.Status == "PASSED" {
			rec.Validation.SemanticSafety.EvidenceRefs = append(rec.Validation.SemanticSafety.EvidenceRefs, other.Validation.SemanticSafety.EvidenceRefs...)
		}
	}
	rec.Benefit.Limitations = dedupeNotices(rec.Benefit.Limitations)
	rec.Limitations = dedupeNotices(rec.Limitations)
	if len(kinds) > 1 {
		rec.Kind = "COMPOSITE"
	}
	ids := []string{}
	for _, a := range rec.Actions {
		ids = append(ids, a.ID)
	}
	rec.ID = analysis.SemanticID("recommendation", strings.Join(sortedSet(ids), "|"), eid)
	rec.Provenance.EvaluationIDs = []string{eid}
	if len(indices) > 1 {
		rec.Title = Message(catalog, r.Context.Language, "report.proposal.combined_title", "Combined optimization proposal (evaluate these operations together)", nil)
	}
	rec.Provenance.CandidateIDs = sortedSet(rec.Provenance.CandidateIDs)
	rec.Provenance.RuleCodes = sortedSet(rec.Provenance.RuleCodes)
	for j := range rec.Verification {
		rec.Verification[j].ID = analysis.SemanticID("verification", rec.ID, rec.Verification[j].Kind)
	}
	return rec
}

func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}
func sortedSet(values []string) []string {
	out := append([]string{}, values...)
	sort.Strings(out)
	n := 0
	for _, v := range out {
		if n == 0 || out[n-1] != v {
			out[n] = v
			n++
		}
	}
	return out[:n]
}
func sameSet(a, b []string) bool {
	return strings.Join(sortedSet(a), "|") == strings.Join(sortedSet(b), "|")
}

// dedupeNotices removes exact duplicate notices in first-occurrence order
// without collapsing notices that share a code but carry distinct targets or
// message arguments.
func dedupeNotices(values []analysis.Notice) []analysis.Notice {
	if len(values) < 2 {
		return values
	}
	out := make([]analysis.Notice, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, n := range values {
		key := noticeKey(n)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, n)
	}
	return out
}

func noticeKey(n analysis.Notice) string {
	targets := n.Targets
	if len(targets) == 0 {
		targets = nil
	}
	ref := n.Message.Ref
	if len(ref.Args) == 0 {
		ref.Args = nil
	}
	raw, _ := json.Marshal(struct {
		ID      string               `json:"id"`
		Code    string               `json:"code"`
		Text    string               `json:"text"`
		Ref     analysis.MessageRef  `json:"ref"`
		Targets []analysis.SQLTarget `json:"targets"`
	}{
		ID:      n.ID,
		Code:    n.Code,
		Text:    n.Message.Text,
		Ref:     ref,
		Targets: targets,
	})
	return string(raw)
}
