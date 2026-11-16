package analysis

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
)

// Comparable checks paired cost-space and evidence identities without estimating costs.
func (e EvaluationReport) Comparable() bool {
	if e.Comparison == nil || e.Comparison.Status != "COMPARABLE" || e.Baseline == nil || e.Candidate == nil || e.Baseline.Plan == nil || e.Candidate.Plan == nil {
		return false
	}
	b, c := e.Baseline.Context, e.Candidate.Context
	if b.Provider == "" || b.ModelIdentity.Engine == "" || b.ModelIdentity.Provider != b.Provider || b.ModelIdentity.Unit == "" || b.ModelIdentity.Revision == "" || b.AnalysisIdentity == "" || b.LogicalQueryFingerprint == "" || b.CatalogIdentity == "" || b.StatisticsIdentity == "" {
		return false
	}
	return b.Provider == c.Provider && b.ModelIdentity == c.ModelIdentity && b.Scope == c.Scope && b.Scope == e.Scenario.Scope && b.AnalysisIdentity == c.AnalysisIdentity && b.CatalogIdentity == c.CatalogIdentity && b.StatisticsIdentity == c.StatisticsIdentity && (b.LogicalQueryFingerprint == c.LogicalQueryFingerprint || e.Kind == "REWRITE" && e.Scenario.RewriteAttemptID != "" && c.LogicalQueryFingerprint != "")
}

func canonicalRecommendation(rec *Recommendation) {
	rec.Provenance.RuleCodes = canonicalStrings(rec.Provenance.RuleCodes)
	// Only sets are sorted. Index keys, prerequisites and plan inputs retain order.
	sort.Slice(rec.Actions, func(i, j int) bool { return rec.Actions[i].ID < rec.Actions[j].ID })
	rec.Relations = nonNil(rec.Relations)
	rec.Limitations = nonNil(rec.Limitations)
	rec.Verification = nonNil(rec.Verification)
	rec.Targets = nonNil(rec.Targets)
	rec.Actions = nonNil(rec.Actions)
	rec.Provenance.CandidateIDs = nonNil(rec.Provenance.CandidateIDs)
	rec.Provenance.EvaluationIDs = nonNil(rec.Provenance.EvaluationIDs)
	rec.Provenance.RuleCodes = nonNil(rec.Provenance.RuleCodes)
	rec.Rationale.Observations = nonNil(rec.Rationale.Observations)
	rec.Rationale.Mechanisms = nonNil(rec.Rationale.Mechanisms)
	canonicalClaims(rec.Rationale.Observations)
	canonicalClaims(rec.Rationale.Mechanisms)
	sort.Slice(rec.Targets, func(i, j int) bool {
		a, _ := json.Marshal(rec.Targets[i])
		b, _ := json.Marshal(rec.Targets[j])
		return string(a) < string(b)
	})
	rec.Benefit.Assessments = nonNil(rec.Benefit.Assessments)
	rec.Benefit.Limitations = nonNil(rec.Benefit.Limitations)
	rec.Tradeoffs.Items = nonNil(rec.Tradeoffs.Items)
	rec.Decision.PolicyChecks = nonNil(rec.Decision.PolicyChecks)
	for i := range rec.Actions {
		a := &rec.Actions[i]
		a.Preconditions = nonNil(a.Preconditions)
		a.DependsOnActionIDs = nonNil(canonicalStrings(a.DependsOnActionIDs))
	}
	for i := range rec.Benefit.Assessments {
		a := &rec.Benefit.Assessments[i]
		a.ActionIDs = canonicalStrings(a.ActionIDs)
		a.Metrics = nonNil(a.Metrics)
		a.PlanChanges = nonNil(a.PlanChanges)
	}
}
func nonNil[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}
func equalSet(a, b []string) bool {
	return reflect.DeepEqual(nonNil(canonicalStrings(a)), nonNil(canonicalStrings(b)))
}
func member(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}
func enum(value string, allowed ...string) bool { return member(allowed, value) }

func (r *Report) validateRecommendations(check func(string, string) error) error {
	candidates := map[string]CandidateReport{}
	actions := map[string]ActionDefinition{}
	owners := map[string]string{}
	evaluations := map[string]EvaluationReport{}
	recs := map[string]Recommendation{}
	for _, c := range r.Assessment.Candidates {
		candidates[c.ID] = c
		for _, claim := range c.GenerationReasons {
			if claim.Code == "" || claim.Message.Ref.ID == "" || len(claim.EvidenceRefs) == 0 || !enum(claim.Basis, "AST_BINDER", "METADATA", "NATIVE_PLANNER", "INTERNAL_MODEL", "RULE_EVIDENCE") || !enum(claim.ClaimStrength, "OBSERVED_FACT", "ESTIMATE", "CONDITIONAL_MECHANISM") {
				return fmt.Errorf("unsupported candidate generation claim %s", c.ID)
			}
		}
		for _, a := range c.Actions {
			actions[a.ID] = a
			owners[a.ID] = c.ID
		}
	}
	for _, e := range r.Assessment.Evaluations {
		evaluations[e.ID] = e
	}
	for _, rec := range r.Recommendations {
		recs[rec.ID] = rec
	}
	for _, e := range r.Assessment.Evaluations {
		for _, side := range []*EvaluationAlternative{e.Baseline, e.Candidate} {
			if side == nil || side.Plan == nil {
				continue
			}
			p := side.Plan
			if p.Summary.TotalCost < 0 {
				return fmt.Errorf("negative plan cost %s", p.ID)
			}
			for _, v := range []*float64{p.Summary.StartupCost, p.Summary.OutputRows, p.Summary.RowsExamined} {
				if v != nil && *v < 0 {
					return fmt.Errorf("negative plan quantity %s", p.ID)
				}
			}
			var walk func(*EstimatedPlanNode) error
			walk = func(n *EstimatedPlanNode) error {
				if n == nil {
					return nil
				}
				for _, v := range []*float64{n.Estimates.TotalCost, n.Estimates.StartupCost, n.Estimates.SelfCost, n.Estimates.OutputRows, n.Estimates.RowsExamined, n.Estimates.Invocations} {
					if v != nil && *v < 0 {
						return fmt.Errorf("negative node quantity %s", n.ID)
					}
				}
				for _, child := range n.Inputs {
					if err := walk(child.Node); err != nil {
						return err
					}
				}
				return nil
			}
			if err := walk(p.Root); err != nil {
				return err
			}
		}
		if e.Comparison != nil {
			seen := map[string]bool{}
			for _, m := range e.Comparison.Metrics {
				if seen[m.Metric] {
					return fmt.Errorf("duplicate comparison metric %s", m.Metric)
				}
				seen[m.Metric] = true
				if !e.Comparable() {
					return fmt.Errorf("comparison %s has metrics without comparable identities", e.ID)
				}
				if err := validateMetric(m, e); err != nil {
					return err
				}
			}
			for _, change := range e.Comparison.PlanChanges {
				if err := validatePlanChange(change, e, check); err != nil {
					return err
				}
			}
		}
	}
	for _, rec := range r.Recommendations {
		if !enum(rec.Kind, "INDEX", "REWRITE", "OPERATIONAL", "COMPOSITE") || !enum(rec.Decision.Outcome, "RECOMMEND", "ADVISE") || rec.Decision.Code == "" || rec.Decision.Message.Ref.ID == "" || rec.Title.Ref.ID == "" || rec.Summary.Ref.ID == "" {
			return fmt.Errorf("invalid proposal decision/kind/messages %s", rec.ID)
		}
		if !enum(rec.Benefit.Status, "QUANTIFIED", "QUALITATIVE", "UNAVAILABLE", "NOT_APPLICABLE") || !enum(rec.Tradeoffs.Status, "ASSESSED", "PARTIAL", "NOT_ASSESSED", "NOT_APPLICABLE") {
			return fmt.Errorf("invalid benefit/tradeoff status %s", rec.ID)
		}
		if len(rec.Actions) == 0 || len(rec.Provenance.CandidateIDs) == 0 {
			return fmt.Errorf("proposal %s has no recorded actions", rec.ID)
		}
		recActions := []string{}
		dependencies := map[string][]string{}
		for _, a := range rec.Actions {
			if err := check("ACTION", a.ID); err != nil {
				return err
			}
			owner := owners[a.ID]
			source := actions[a.ID]
			if !member(rec.Provenance.CandidateIDs, owner) {
				return fmt.Errorf("proposal %s has foreign action %s", rec.ID, a.ID)
			}
			if !enum(candidates[owner].Disposition, "RECOMMENDED", "ADVISORY_ONLY") || rec.Decision.Outcome == "RECOMMEND" && candidates[owner].Disposition != "RECOMMENDED" {
				return fmt.Errorf("proposal %s publishes a rejected/unapproved action", rec.ID)
			}
			if member(recActions, a.ID) {
				return fmt.Errorf("duplicate proposal action %s", a.ID)
			}
			recActions = append(recActions, a.ID)
			if a.Kind != source.Kind || !reflect.DeepEqual(a.Target, source.Target) || !reflect.DeepEqual(a.Definition, ActionPayload{Index: source.Index, Rewrite: source.Rewrite, Operational: source.Operational}) {
				return fmt.Errorf("proposal action %s differs from candidate definition", a.ID)
			}
			if !enum(a.Execution.Availability, "AVAILABLE", "ADVISORY_ONLY", "NOT_REQUESTED", "UNAVAILABLE") {
				return fmt.Errorf("invalid execution availability %s", a.ID)
			}
			if a.Execution.SQL != "" && (a.Execution.Availability != "AVAILABLE" || rec.Decision.Outcome != "RECOMMEND" || rec.Validation.SemanticSafety.Status != "PASSED") {
				return fmt.Errorf("unqualified executable action %s", a.ID)
			}
			if a.Execution.Availability == "AVAILABLE" && a.Execution.SQL == "" {
				return fmt.Errorf("available action %s has no SQL", a.ID)
			}
			if a.Execution.SQL != "" {
				if a.Kind == "OPERATIONAL" {
					return fmt.Errorf("operational action %s leaks SQL", a.ID)
				}
				if a.Kind == "INDEX" && (a.Definition.Index.Unique == nil || *a.Definition.Index.Unique || a.Definition.Index.Primary == nil || *a.Definition.Index.Primary) {
					return fmt.Errorf("unqualified index SQL %s", a.ID)
				}
				if a.Kind == "REWRITE" && (!a.Definition.Rewrite.Qualified || !a.Definition.Rewrite.Executable || !a.Definition.Rewrite.Selected || len(a.Definition.Rewrite.EvidenceIdentities) == 0) {
					return fmt.Errorf("unqualified rewrite SQL %s", a.ID)
				}
			}
			for _, dep := range a.DependsOnActionIDs {
				if dep == a.ID {
					return fmt.Errorf("self-dependent action %s", a.ID)
				}
				dependencies[a.ID] = append(dependencies[a.ID], dep)
			}
		}
		for _, deps := range dependencies {
			for _, dep := range deps {
				if !member(recActions, dep) {
					return fmt.Errorf("action dependency outside proposal %s", rec.ID)
				}
			}
		}
		if cyclic(dependencies) {
			return fmt.Errorf("cyclic action dependencies %s", rec.ID)
		}
		for _, claim := range append(append([]RationaleClaim{}, rec.Rationale.Observations...), rec.Rationale.Mechanisms...) {
			if !enum(claim.Basis, "AST_BINDER", "METADATA", "NATIVE_PLANNER", "INTERNAL_MODEL", "RULE_EVIDENCE") || !enum(claim.ClaimStrength, "OBSERVED_FACT", "ESTIMATE", "CONDITIONAL_MECHANISM") || len(claim.EvidenceRefs) == 0 {
				return fmt.Errorf("unsupported rationale claim %s", rec.ID)
			}
		}
		quantified := false
		for _, a := range rec.Benefit.Assessments {
			if err := check("EVALUATION", a.EvaluationID); err != nil {
				return err
			}
			e := evaluations[a.EvaluationID]
			if !member(rec.Provenance.EvaluationIDs, e.ID) || !e.Comparable() || e.Status != "COMPLETE" || a.Attribution != "EXACT_ACTION_SET" || !equalSet(a.ActionIDs, e.Scenario.ActionIDs) || !equalSet(a.ActionIDs, recActions) {
				return fmt.Errorf("benefit %s has invalid scenario attribution", rec.ID)
			}
			basis := "INTERNAL_MODEL"
			if e.Baseline.Context.Provider == CostProviderPostgreSQLNativeHypoPG {
				basis = "NATIVE_PLANNER"
			}
			if a.Basis != basis || a.Scope.Kind != string(e.Scenario.Scope) || a.Scope.Kind != "WHOLE_QUERY" || a.Scope.Target != nil || a.Scope.BaselineNodeID != "" || a.Scope.CandidateNodeID != "" || a.Scope.MatchBasis != "" || !reflect.DeepEqual(a.Metrics, e.Comparison.Metrics) || !reflect.DeepEqual(a.PlanChanges, e.Comparison.PlanChanges) {
				return fmt.Errorf("benefit %s differs from authority", rec.ID)
			}
			if basis == "NATIVE_PLANNER" && len(recActions) > 1 {
				if rec.Kind != "INDEX" || rec.Decision.Outcome != "ADVISE" || e.Scenario.IndependentEvaluation ||
					!equalSet(rec.Provenance.CandidateIDs, e.Scenario.CandidateIDs) ||
					!equalSet(e.Scenario.ActionIDs, e.Candidate.UsedActionIDs) || len(e.Candidate.NativeAccesses) == 0 ||
					e.Candidate.Plan.Summary.TotalCost >= e.Baseline.Plan.Summary.TotalCost {
					return fmt.Errorf("native combination %s lacks exact adopted scenario evidence", rec.ID)
				}
				for _, id := range recActions {
					recorded := false
					for _, change := range e.Scenario.Changes {
						recorded = recorded || change.Kind == "ADD_INDEX" && change.ActionID == id
					}
					if !recorded || actions[id].Kind != "INDEX" || !member(candidates[owners[id]].EvaluationIDs, e.ID) {
						return fmt.Errorf("native combination %s lacks submitted action evidence for %s", rec.ID, id)
					}
				}
			}
			for _, m := range a.Metrics {
				quantified = quantified || m.Status == "COMPARABLE" && m.Baseline != nil && m.Candidate != nil
			}
		}
		if (rec.Benefit.Status == "QUANTIFIED") != quantified {
			return fmt.Errorf("proposal %s misstates quantitative availability", rec.ID)
		}
		for _, v := range []ValidationRecord{rec.Validation.SemanticSafety, rec.Validation.ModelComparison, rec.Validation.PhysicalIndex, rec.Validation.Runtime} {
			if !enum(v.Status, "PASSED", "FAILED", "NOT_VALIDATED", "NOT_APPLICABLE") {
				return fmt.Errorf("invalid validation status %s", rec.ID)
			}
			if v.EvaluationID != "" {
				if err := check("EVALUATION", v.EvaluationID); err != nil {
					return err
				}
				if !member(rec.Provenance.EvaluationIDs, v.EvaluationID) {
					return fmt.Errorf("foreign validation evaluation %s", rec.ID)
				}
			}
			if v.Status == "PASSED" && (v.Basis == "" || len(v.EvidenceRefs) == 0 && v.EvaluationID == "") {
				return fmt.Errorf("unsupported passed validation %s", rec.ID)
			}
		}
		if rec.Validation.SemanticSafety.Status == "PASSED" {
			if !enum(rec.Validation.SemanticSafety.Basis, "STRUCTURAL_CHECK", "RECORDED_REWRITE_QUALIFICATION") {
				return fmt.Errorf("unknown semantic qualification basis %s", rec.ID)
			}
			for _, a := range rec.Actions {
				if rec.Validation.SemanticSafety.Basis == "STRUCTURAL_CHECK" && (a.Kind != "INDEX" || a.Definition.Index.Unique == nil || *a.Definition.Index.Unique || a.Definition.Index.Primary == nil || *a.Definition.Index.Primary) {
					return fmt.Errorf("unproven structural safety %s", rec.ID)
				}
				if rec.Validation.SemanticSafety.Basis == "RECORDED_REWRITE_QUALIFICATION" && (a.Kind != "REWRITE" || !a.Definition.Rewrite.Qualified || !a.Definition.Rewrite.Executable || !a.Definition.Rewrite.Selected || !enum(a.Definition.Rewrite.SafetyStatus, "PROVEN_SAFE", "CONDITIONALLY_SAFE") || len(a.Definition.Rewrite.EvidenceIdentities) == 0) {
					return fmt.Errorf("unproven rewrite safety %s", rec.ID)
				}
			}
		}
		if rec.Validation.ModelComparison.Status == "PASSED" && !quantified {
			return fmt.Errorf("unattributed passed model validation %s", rec.ID)
		}
		if rec.Validation.PhysicalIndex.Status == "PASSED" || rec.Validation.Runtime.Status == "PASSED" {
			return fmt.Errorf("normal analysis cannot claim physical/runtime validation %s", rec.ID)
		}
		for _, item := range rec.Tradeoffs.Items {
			if !enum(item.Kind, "STORAGE", "WRITE_MAINTENANCE", "DDL_OPERATION", "WORKLOAD_IMPACT") || !enum(item.Assessment, "NOT_QUANTIFIED", "QUALITATIVE", "NOT_ASSESSED", "QUANTIFIED") || item.Assessment == "QUANTIFIED" && (item.Estimate == nil || len(item.EvidenceRefs) == 0) || item.Estimate != nil && item.Estimate.Value < 0 {
				return fmt.Errorf("invalid tradeoff %s", rec.ID)
			}
		}
		if rec.Tradeoffs.Status == "ASSESSED" && len(rec.Tradeoffs.Items) == 0 {
			return fmt.Errorf("empty assessed tradeoffs %s", rec.ID)
		}
		for _, step := range rec.Verification {
			if step.ID == "" || !enum(step.Kind, "SCHEMA_AND_OPERATION_REVIEW", "NATIVE_PLAN_COMPARISON", "RUNTIME_COMPARISON", "WORKLOAD_REGRESSION_REVIEW") || !enum(step.Phase, "BEFORE_APPLY", "CONTROLLED_VALIDATION", "AFTER_APPLY") || !enum(step.ExecutionPolicy, "MANUAL_REVIEW", "EXPLICIT_AUTHORIZATION_REQUIRED") || step.ExecutionPolicy == "MANUAL_REVIEW" && !enum(step.Kind, "SCHEMA_AND_OPERATION_REVIEW", "WORKLOAD_REGRESSION_REVIEW") {
				return fmt.Errorf("unsafe verification step %s", rec.ID)
			}
		}
		for _, p := range rec.Decision.PolicyChecks {
			e, ok := evaluations[p.EvaluationID]
			if !ok || !member(rec.Provenance.EvaluationIDs, p.EvaluationID) || !quantified || rec.Decision.Outcome != "RECOMMEND" || e.Comparison == nil || e.Comparison.Cost == nil || e.Comparison.Cost.ModelCostReductionPercent == nil || p.Actual != *e.Comparison.Cost.ModelCostReductionPercent || p.Operator != "GREATER_THAN_OR_EQUAL" || p.Metric != "MODEL_COST_REDUCTION_PERCENT" || p.Code != "MINIMUM_MODEL_COST_REDUCTION" {
				return fmt.Errorf("invalid adoption policy %s", rec.ID)
			}
			thresholdRecorded := false
			for _, ref := range e.Decision.Evidence {
				for _, fact := range r.Assessment.Evidence {
					if ref.Kind == "POLICY_FACT" && fact.ID == ref.ObjectID && fact.Policy != nil && fact.Policy.MinimumImprovementPercent != nil && *fact.Policy.MinimumImprovementPercent == p.Threshold {
						thresholdRecorded = true
					}
				}
			}
			if !thresholdRecorded || p.Result != "PASSED" || p.Actual < p.Threshold {
				return fmt.Errorf("unsupported policy pass %s", rec.ID)
			}
		}
		for _, rel := range rec.Relations {
			if !enum(rel.Kind, "ALTERNATIVE_TO", "REQUIRES", "CONFLICTS_WITH") || len(rel.EvidenceRefs) == 0 || rel.Message.Ref.ID == "" {
				return fmt.Errorf("unproven proposal relation %s", rec.ID)
			}
			if rel.Kind != "REQUIRES" {
				symmetric := false
				for _, other := range recs[rel.RecommendationID].Relations {
					symmetric = symmetric || other.Kind == rel.Kind && other.RecommendationID == rec.ID
				}
				if !symmetric {
					return fmt.Errorf("asymmetric proposal relation %s", rec.ID)
				}
			}
		}
	}
	return nil
}

func validateMetric(m MetricComparison, e EvaluationReport) error {
	if !enum(m.Metric, "MODEL_COST", "NATIVE_PLANNER_COST", "ESTIMATED_ROWS_EXAMINED") || !enum(m.Status, "COMPARABLE", "UNAVAILABLE", "NOT_COMPARABLE") || m.Scope.Kind != "WHOLE_QUERY" || m.Scope.Target != nil || m.Scope.BaselineNodeID != "" || m.Scope.CandidateNodeID != "" || m.Scope.MatchBasis != "" {
		return fmt.Errorf("invalid metric tag/scope %s", e.ID)
	}
	for _, v := range []*float64{m.Baseline, m.Candidate} {
		if v != nil && *v < 0 {
			return fmt.Errorf("negative metric %s", e.ID)
		}
	}
	b, c := e.Baseline.Plan.Summary, e.Candidate.Plan.Summary
	if m.Metric == "ESTIMATED_ROWS_EXAMINED" {
		if m.Unit != "ROWS" || !reflect.DeepEqual(m.Baseline, b.RowsExamined) || !reflect.DeepEqual(m.Candidate, c.RowsExamined) {
			return fmt.Errorf("rows metric differs from recorded scope %s", e.ID)
		}
	} else {
		native := e.Baseline.Context.Provider == CostProviderPostgreSQLNativeHypoPG
		if (m.Metric == "NATIVE_PLANNER_COST") != native || m.Unit != e.Baseline.Context.ModelIdentity.Unit || m.Baseline == nil || m.Candidate == nil || *m.Baseline != b.TotalCost || *m.Candidate != c.TotalCost {
			return fmt.Errorf("cost metric differs from paired estimates %s", e.ID)
		}
		if m.ReductionPercent != nil && (e.Comparison.Cost == nil || !reflect.DeepEqual(m.ReductionPercent, e.Comparison.Cost.ModelCostReductionPercent)) {
			return fmt.Errorf("cost metric bypasses comparator %s", e.ID)
		}
	}
	if m.Status == "COMPARABLE" {
		if m.Baseline == nil || m.Candidate == nil || m.AbsoluteChange == nil || !recordedMetricDifferenceMatches(*m.Baseline, *m.Candidate, *m.AbsoluteChange) {
			return fmt.Errorf("invalid comparable metric %s", e.ID)
		}
		if *m.Baseline == 0 && (m.ReductionPercent != nil || m.ReasonCode != "ZERO_BASELINE") {
			return fmt.Errorf("invalid zero baseline metric %s", e.ID)
		}
		if m.ReductionPercent != nil {
			expected := (*m.Baseline - *m.Candidate) / *m.Baseline * 100
			if math.Abs(*m.ReductionPercent-expected) > 1e-8*math.Max(1, math.Abs(expected)) {
				return fmt.Errorf("inconsistent reduction metric %s", e.ID)
			}
		}
	} else if m.ReductionPercent != nil || m.AbsoluteChange != nil || m.ReasonCode == "" {
		return fmt.Errorf("unavailable metric has invented changes %s", e.ID)
	}
	return nil
}

// recordedMetricDifferenceMatches allows only binary64 storage roundoff, not
// model error. Four ULPs at the operand scale cover rounding of both operands,
// the recorded difference, and subtraction. There is no absolute epsilon floor.
func recordedMetricDifferenceMatches(baseline, candidate, recorded float64) bool {
	for _, value := range []float64{baseline, candidate, recorded} {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return false
		}
	}
	expected := candidate - baseline
	if math.IsInf(expected, 0) {
		return false
	}
	if recorded == expected {
		return true
	}
	// Never turn equality into a benefit, erase a change, or reverse its sign.
	if recorded == 0 || expected == 0 || math.Signbit(recorded) != math.Signbit(expected) {
		return false
	}
	scale := math.Max(math.Abs(baseline), math.Abs(candidate))
	// The inward neighbor remains finite even at MaxFloat64.
	ulp := scale - math.Nextafter(scale, 0)
	return math.Abs(recorded-expected) <= 4*ulp
}

func validatePlanChange(change PlanChange, e EvaluationReport, check func(string, string) error) error {
	if err := check("TABLE_REFERENCE", change.TargetReferenceID); err != nil {
		return err
	}
	if !e.Comparable() {
		return fmt.Errorf("plan change without comparable evidence %s", e.ID)
	}
	var b, c []EstimatedAccess
	for _, a := range e.Baseline.Plan.Accesses {
		if a.Target.ReferenceID == change.TargetReferenceID {
			b = append(b, a)
		}
	}
	for _, a := range e.Candidate.Plan.Accesses {
		if a.Target.ReferenceID == change.TargetReferenceID {
			c = append(c, a)
		}
	}
	if len(b) != 1 || len(c) != 1 || b[0].Target.TableID != c[0].Target.TableID || b[0].Target.QueryBlockID != c[0].Target.QueryBlockID || b[0].Target.BindingStatus != "BOUND" || c[0].Target.BindingStatus != "BOUND" {
		return fmt.Errorf("unproven plan alignment %s", e.ID)
	}
	switch change.Kind {
	case "ACCESS_METHOD":
		if change.AccessMethod == nil || change.UsedIndexes != nil || change.AccessMethod.Before != b[0].Method || change.AccessMethod.After != c[0].Method || change.AccessMethod.Before == change.AccessMethod.After {
			return fmt.Errorf("invalid access change %s", e.ID)
		}
	case "USED_INDEXES":
		if change.UsedIndexes == nil || change.AccessMethod != nil || !equalSet(change.UsedIndexes.Before, b[0].UsedIndexes) || !equalSet(change.UsedIndexes.After, c[0].UsedIndexes) || equalSet(change.UsedIndexes.Before, change.UsedIndexes.After) {
			return fmt.Errorf("invalid index change %s", e.ID)
		}
	default:
		return fmt.Errorf("unknown plan change %s", e.ID)
	}
	return nil
}
func cyclic(graph map[string][]string) bool {
	state := map[string]int{}
	var visit func(string) bool
	visit = func(id string) bool {
		if state[id] == 1 {
			return true
		}
		if state[id] == 2 {
			return false
		}
		state[id] = 1
		for _, next := range graph[id] {
			if visit(next) {
				return true
			}
		}
		state[id] = 2
		return false
	}
	for id := range graph {
		if visit(id) {
			return true
		}
	}
	return false
}

func canonicalClaims(claims []RationaleClaim) {
	key := func(c RationaleClaim) string {
		refs := []string{}
		for _, ref := range c.EvidenceRefs {
			refs = append(refs, ref.Kind+":"+ref.ObjectID)
		}
		sort.Strings(refs)
		return c.Code + ":" + c.Basis + ":" + c.Message.Ref.ID + ":" + strings.Join(refs, "|")
	}
	sort.SliceStable(claims, func(i, j int) bool { return key(claims[i]) < key(claims[j]) })
}
