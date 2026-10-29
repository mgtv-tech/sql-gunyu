package optimizer

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
)

// runBoundedGlobalSearch shares one budget and memo across independent and combined designs.
// Invalid attempts consume budget too. Candidate count selects the search strategy, not admission.
func runBoundedGlobalSearch(ctx context.Context, backend cost.WhatIfBackend, query *cost.LogicalQuery,
	baseline *cost.PhysicalDesign, constraints *cost.PlanConstraints, input []globalCandidateGroup,
	config *OptimizationConfig, before *cost.QueryPlanEstimate) globalSearchResult {
	maxCandidates, maxDesigns, maxPerTable := 8, 4096, 3
	trace, traceLimit := false, 128
	if config != nil {
		if config.MaxGlobalCandidates > 0 {
			maxCandidates = config.MaxGlobalCandidates
		}
		if config.MaxGlobalDesigns > 0 {
			maxDesigns = config.MaxGlobalDesigns
		}
		if config.MaxNewIndexesPerTable > 0 {
			maxPerTable = config.MaxNewIndexesPerTable
		}
		trace = config.EnableOptimizationTrace
		if config.MaxOptimizationTraceEntries > 0 {
			traceLimit = config.MaxOptimizationTraceEntries
		}
	}
	// Diagnostic ownership is provenance, not physical incompatibility.
	var groups []globalCandidateGroup
	for _, group := range input {
		for _, candidate := range group.Candidates {
			if candidate != nil {
				groups = append(groups, globalCandidateGroup{IssueID: candidateIDForGlobal(candidate), Candidates: []*globalIndexCandidate{candidate}})
			}
		}
	}
	count := len(groups)
	sort.SliceStable(groups, func(i, j int) bool { return groups[i].IssueID < groups[j].IssueID })
	result := globalSearchResult{Valid: true, BestPlan: before, SearchSummary: CandidateSearchSummary{Strategy: CandidateSearchExhaustive, CandidateLimit: maxCandidates, DesignLimit: maxDesigns}}
	if count > maxCandidates {
		result.SearchSummary.Strategy = CandidateSearchGreedy
		result.Warnings = append(result.Warnings, "candidate count exceeded exhaustive-search limit; marginal-gain greedy search was used")
	}
	result.SelectedFingerprint = globalScenarioFingerprint(baseline, constraints)
	result.SelectedConstraints = constraintsWithCandidates(constraints, nil).Fingerprint()
	type attempt struct {
		plan  *cost.QueryPlanEstimate
		valid bool
	}
	memo := map[string]attempt{globalScenarioFingerprint(baseline, constraints): {before, true}}
	evaluate := func(selected []*globalIndexCandidate) *cost.QueryPlanEstimate {
		if ctx.Err() != nil {
			result.SearchSummary.Truncated = true
			return nil
		}
		design := designWithCandidates(baseline, selected)
		changed := constraintsWithCandidates(constraints, selected)
		fingerprint := globalScenarioFingerprint(design, changed)
		entry, ok := memo[fingerprint]
		if ok {
			result.DesignCacheHits++
		}
		if !ok {
			if result.SearchSummary.DesignsAttempted >= maxDesigns {
				result.SearchSummary.Truncated = true
				return nil
			}
			result.SearchSummary.DesignsAttempted++
			options := cost.RecommendationOptimizeOptions()
			options.PlanConstraints = changed
			plan, err := backend.Optimize(ctx, query, design, options)
			valid := err == nil && validCandidateSearchEvaluation(globalCandidateSearchEvaluation{Valid: true, Plan: plan}) && plan.OutputRows == before.OutputRows
			if err != nil {
				plan = &cost.QueryPlanEstimate{Unsupported: []string{err.Error()}}
			}
			if !valid && plan != nil && plan.Valid {
				copy := *plan
				copy.Valid = false
				copy.Unsupported = append(append([]string(nil), plan.Unsupported...), "invalid estimates or logical output cardinality changed")
				plan = &copy
			}
			entry = attempt{plan, valid}
			memo[fingerprint] = entry
			if valid {
				result.SearchSummary.DesignsEvaluated++
			}
			if trace && len(result.DesignTraces) < traceLimit {
				reason := ""
				if !valid {
					reason = "not_evaluable"
				}
				result.DesignTraces = append(result.DesignTraces, designTraceForPlan(fingerprint, selected, plan, valid, reason))
			}
		}
		result.Evaluated = appendGlobalEvaluatedCandidates(result.Evaluated, selected...)
		recordGlobalCandidateSearchEvaluations(&result, selected, entry.plan, entry.valid, fingerprint, changed.Fingerprint())
		if !entry.valid {
			return nil
		}
		return entry.plan
	}
	consider := func(selected []*globalIndexCandidate, plan *cost.QueryPlanEstimate) {
		if plan != nil && plan.TotalCost+1e-9 < result.BestPlan.TotalCost {
			result.BestPlan = plan
			result.Selected = append([]*globalIndexCandidate(nil), selected...)
			result.SelectedFingerprint = globalScenarioFingerprint(designWithCandidates(baseline, selected), constraintsWithCandidates(constraints, selected))
			result.SelectedConstraints = constraintsWithCandidates(constraints, selected).Fingerprint()
		}
	}
	// Independent evidence gets a deterministic first pass; the same attempts are reused below.
	for _, g := range groups {
		for _, c := range g.Candidates {
			p := evaluate([]*globalIndexCandidate{c})
			consider([]*globalIndexCandidate{c}, p)
		}
	}
	if result.SearchSummary.Strategy == CandidateSearchExhaustive {
		var visit func(int, []*globalIndexCandidate, map[string]int)
		visit = func(i int, selected []*globalIndexCandidate, perTable map[string]int) {
			if ctx.Err() != nil {
				result.SearchSummary.Truncated = true
				return
			}
			if i == len(groups) {
				if len(selected) > 1 {
					consider(selected, evaluate(selected))
				}
				return
			}
			visit(i+1, selected, perTable)
			if result.SearchSummary.Truncated {
				return
			}
			for _, c := range groups[i].Candidates {
				if !globalCandidatesCompatible(selected, c) {
					continue
				}
				key := c.Relation.Encode()
				if c.Index != nil && perTable[key] >= maxPerTable {
					continue
				}
				if c.Index != nil {
					perTable[key]++
				}
				visit(i+1, append(append([]*globalIndexCandidate(nil), selected...), c), perTable)
				if c.Index != nil {
					perTable[key]--
				}
				if result.SearchSummary.Truncated {
					return
				}
			}
		}
		visit(0, nil, map[string]int{})
	} else {
		// Pair seeds find bounded complementary designs even when neither index
		// improves the baseline alone. Higher-order synergy remains heuristic.
		for i := 0; i < len(groups) && !result.SearchSummary.Truncated; i++ {
			for j := i + 1; j < len(groups) && !result.SearchSummary.Truncated; j++ {
				a, b := groups[i].Candidates[0], groups[j].Candidates[0]
				if !globalCandidatesCompatible([]*globalIndexCandidate{a}, b) ||
					(a.Index != nil && b.Index != nil && a.Relation == b.Relation && maxPerTable < 2) {
					continue
				}
				pair := []*globalIndexCandidate{a, b}
				consider(pair, evaluate(pair))
			}
		}
		for {
			current := append([]*globalIndexCandidate(nil), result.Selected...)
			usedGroups, perTable := map[string]bool{}, map[string]int{}
			for _, c := range current {
				usedGroups[candidateIDForGlobal(c)] = true
				if c.Index != nil {
					perTable[c.Relation.Encode()]++
				}
			}
			best := result.BestPlan
			for _, g := range groups {
				if usedGroups[g.IssueID] {
					continue
				}
				for _, c := range g.Candidates {
					if !globalCandidatesCompatible(current, c) {
						continue
					}
					if c.Index != nil && perTable[c.Relation.Encode()] >= maxPerTable {
						continue
					}
					selected := append(append([]*globalIndexCandidate(nil), current...), c)
					consider(selected, evaluate(selected))
				}
			}
			if best == result.BestPlan || result.SearchSummary.Truncated {
				break
			}
		}
	}
	// Never attribute a combined score to a pruned subset without evaluating it.
	used := []*globalIndexCandidate{}
	for _, c := range result.Selected {
		if globalCandidateUsedByPlan(c, result.BestPlan) {
			used = append(used, c)
		}
	}
	if len(used) > 0 && len(used) < len(result.Selected) {
		if plan := evaluate(used); plan != nil && plan.TotalCost <= result.BestPlan.TotalCost {
			result.BestPlan = plan
			result.Selected = used
			result.SelectedFingerprint = globalScenarioFingerprint(designWithCandidates(baseline, used), constraintsWithCandidates(constraints, used))
			result.SelectedConstraints = constraintsWithCandidates(constraints, used).Fingerprint()
		}
	}

	if result.SearchSummary.Truncated {
		result.Warnings = append(result.Warnings, fmt.Sprintf("candidate search incomplete: budget %d or context cancellation", maxDesigns))
	}
	return retainUsedCandidates(result)
}

// Additions and structured removals commute. Duplicate index actions and
// conflicting same-name definitions cannot form an executable design.
func globalCandidatesCompatible(selected []*globalIndexCandidate, next *globalIndexCandidate) bool {
	for _, current := range selected {
		if current == next || candidateIDForGlobal(current) == candidateIDForGlobal(next) {
			return false
		}
		if current.Relation == next.Relation && current.Index != nil && next.Index != nil {
			if strings.EqualFold(current.Index.Name, next.Index.Name) || columnsEqual(current.Columns, next.Columns) {
				return false
			}
		}
		for _, a := range current.HintChanges {
			for _, b := range next.HintChanges {
				if a.HintID == b.HintID && a.Operation != b.Operation {
					return false
				}
			}
		}
	}
	return true
}

func globalIndexMatches(candidate *globalIndexCandidate, index cost.IndexRef) bool {
	if candidate == nil || candidate.Index == nil || !strings.EqualFold(index.Name, candidate.Index.Name) {
		return false
	}
	if !candidate.Relation.Empty() {
		return index.Relation == candidate.Relation
	}
	return candidate.Database == "" && index.Relation.Database == "" && strings.EqualFold(index.Table, candidate.Table)
}
