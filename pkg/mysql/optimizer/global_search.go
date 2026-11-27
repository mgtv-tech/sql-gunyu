package optimizer

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
)

// runBoundedGlobalSearch shares one budget and memo across independent and combined designs.
// Invalid attempts consume budget too. Candidate count selects the search strategy, not admission.
func runBoundedGlobalSearch(ctx context.Context, backend cost.WhatIfBackend, query *cost.LogicalQuery,
	baseline *cost.PhysicalDesign, constraints *cost.PlanConstraints, input []globalCandidateGroup,
	config *OptimizationConfig, before *cost.QueryPlanEstimate) globalSearchResult {
	maxCandidates, maxDesigns, maxPerTable := 8, 4096, 3
	trace, traceLimit := false, 128
	marginalThreshold := 0.0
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
		if config.MinImprovementPercent > 0 {
			marginalThreshold = config.MinImprovementPercent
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
	sort.SliceStable(groups, func(i, j int) bool {
		ki := globalCandidateSortKey(groups[i].Candidates[0])
		kj := globalCandidateSortKey(groups[j].Candidates[0])
		if ki != kj {
			return ki < kj
		}
		return groups[i].IssueID < groups[j].IssueID
	})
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
	type designChoice struct {
		selected           []*globalIndexCandidate
		plan               *cost.QueryPlanEstimate
		fingerprint        string
		constraints        string
		independentCostSum float64
	}
	baselineFingerprint := globalScenarioFingerprint(baseline, constraints)
	baselineConstraintsFP := constraintsWithCandidates(constraints, nil).Fingerprint()
	singleActionCost := map[string]float64{}
	makeDesignChoice := func(selected []*globalIndexCandidate, plan *cost.QueryPlanEstimate) designChoice {
		copied := append([]*globalIndexCandidate(nil), selected...)
		var independentSum float64
		for _, c := range copied {
			one := []*globalIndexCandidate{c}
			fp := globalScenarioFingerprint(designWithCandidates(baseline, one), constraintsWithCandidates(constraints, one))
			if costVal, ok := singleActionCost[fp]; ok {
				independentSum += costVal
			} else {
				independentSum += before.TotalCost
			}
		}
		return designChoice{
			selected:           copied,
			plan:               plan,
			fingerprint:        globalScenarioFingerprint(designWithCandidates(baseline, copied), constraintsWithCandidates(constraints, copied)),
			constraints:        constraintsWithCandidates(constraints, copied).Fingerprint(),
			independentCostSum: independentSum,
		}
	}
	setSelectedChoice := func(choice designChoice) {
		result.BestPlan = choice.plan
		result.Selected = append([]*globalIndexCandidate(nil), choice.selected...)
		result.SelectedFingerprint = choice.fingerprint
		result.SelectedConstraints = choice.constraints
	}
	designChoiceBetter := func(a, b designChoice, useFingerprintTieBreak bool) bool {
		if a.plan.TotalCost+1e-9 < b.plan.TotalCost {
			return true
		}
		if b.plan.TotalCost+1e-9 < a.plan.TotalCost {
			return false
		}
		if len(a.selected) != len(b.selected) {
			return len(a.selected) < len(b.selected)
		}
		if a.independentCostSum+1e-9 < b.independentCostSum {
			return true
		}
		if b.independentCostSum+1e-9 < a.independentCostSum {
			return false
		}
		if useFingerprintTieBreak {
			return a.fingerprint < b.fingerprint
		}
		return false
	}
	sortDesignChoices := func(choices []designChoice) {
		sort.SliceStable(choices, func(i, j int) bool {
			return designChoiceBetter(choices[i], choices[j], true)
		})
	}
	memo := map[string]attempt{baselineFingerprint: {before, true}}
	searchAborted := false
	planSearchTruncated := false
	evaluate := func(selected []*globalIndexCandidate) *cost.QueryPlanEstimate {
		if ctx.Err() != nil {
			searchAborted = true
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
				searchAborted = true
				result.SearchSummary.Truncated = true
				return nil
			}
			result.SearchSummary.DesignsAttempted++
			options := cost.RecommendationOptimizeOptions()
			options.PlanConstraints = changed
			plan, err := backend.Optimize(ctx, query, design, options)
			if err == nil && plan != nil && plan.SearchTruncated {
				planSearchTruncated = true
				result.SearchSummary.PlanSearchTruncated = true
			}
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
	bestBySize := map[int]designChoice{}
	traceReasons := map[string]string{}
	reconcileUpTo := func(maxLimit int) designChoice {
		maxSize := 0
		for size := range bestBySize {
			if size > maxSize && (maxLimit <= 0 || size <= maxLimit) {
				maxSize = size
			}
		}
		eligibleWinner := designChoice{
			plan:        before,
			fingerprint: baselineFingerprint,
			constraints: baselineConstraintsFP,
		}
		bestSubThreshold := designChoice{
			plan:        before,
			fingerprint: baselineFingerprint,
			constraints: baselineConstraintsFP,
		}
		for size := 1; size <= maxSize; size++ {
			cand, ok := bestBySize[size]
			if !ok || cand.plan == nil {
				continue
			}
			if cand.plan.TotalCost+1e-9 < bestSubThreshold.plan.TotalCost {
				bestSubThreshold = cand
			}
			if len(eligibleWinner.selected) == 0 {
				if marginalGainMeetsThreshold(before.TotalCost, cand.plan.TotalCost, marginalThreshold) {
					eligibleWinner = cand
				}
				continue
			}
			if marginalGainMeetsThreshold(eligibleWinner.plan.TotalCost, cand.plan.TotalCost, marginalThreshold) {
				eligibleWinner = cand
			}
		}
		if len(eligibleWinner.selected) > 0 {
			return eligibleWinner
		}
		return bestSubThreshold
	}
	reconcileBest := func() {
		setSelectedChoice(reconcileUpTo(0))
	}
	beatsSmallerBest := func(choice designChoice) (bool, designChoice) {
		if len(choice.selected) <= 1 {
			return true, designChoice{}
		}
		smaller := reconcileUpTo(len(choice.selected) - 1)
		if len(smaller.selected) > 0 {
			smallerEligible := marginalGainMeetsThreshold(before.TotalCost, smaller.plan.TotalCost, marginalThreshold)
			choiceEligible := marginalGainMeetsThreshold(before.TotalCost, choice.plan.TotalCost, marginalThreshold)
			if choiceEligible && !smallerEligible {
				return true, designChoice{}
			}
			if !marginalGainMeetsThreshold(smaller.plan.TotalCost, choice.plan.TotalCost, marginalThreshold) {
				return false, smaller
			}
		}
		return true, designChoice{}
	}
	checkMarginalThreshold := func(selected []*globalIndexCandidate, plan *cost.QueryPlanEstimate) (bool, []designChoice, bool) {
		if len(selected) <= 1 {
			return true, nil, false
		}
		allMeet := true
		var failingSubsets []designChoice
		for i := range selected {
			subset := make([]*globalIndexCandidate, 0, len(selected)-1)
			subset = append(subset, selected[:i]...)
			subset = append(subset, selected[i+1:]...)
			fingerprint := globalScenarioFingerprint(designWithCandidates(baseline, subset), constraintsWithCandidates(constraints, subset))
			entry, ok := memo[fingerprint]
			var subsetPlan *cost.QueryPlanEstimate
			if ok {
				if !entry.valid || entry.plan == nil {
					// An invalid leave-one-out subset cannot prove marginal gain;
					// conservatively reject the combination instead of skipping.
					allMeet = false
					continue
				}
				subsetPlan = entry.plan
			} else {
				subsetPlan = evaluate(subset)
				if subsetPlan == nil {
					if ctx.Err() != nil || searchAborted {
						return false, nil, true
					}
					allMeet = false
					continue
				}
			}
			if !marginalGainMeetsThreshold(subsetPlan.TotalCost, plan.TotalCost, marginalThreshold) {
				allMeet = false
				failingSubsets = append(failingSubsets, makeDesignChoice(subset, subsetPlan))
			}
		}
		if allMeet {
			return true, nil, false
		}
		sortDesignChoices(failingSubsets)
		return false, failingSubsets, false
	}
	var consider func([]*globalIndexCandidate, *cost.QueryPlanEstimate)
	consider = func(selected []*globalIndexCandidate, plan *cost.QueryPlanEstimate) {
		if plan == nil || plan.TotalCost+1e-9 >= before.TotalCost {
			return
		}
		size := len(selected)
		choice := makeDesignChoice(selected, plan)
		if existing, ok := bestBySize[size]; ok && !designChoiceBetter(choice, existing, true) {
			return
		}
		ok, failingSubsets, truncated := checkMarginalThreshold(selected, plan)
		if ok {
			bestBySize[size] = choice
			reconcileBest()
			return
		}
		if truncated {
			traceReasons[choice.fingerprint] = "search_budget_exhausted"
			return
		}
		traceReasons[choice.fingerprint] = "marginal_gain_below_threshold"
		for _, sub := range failingSubsets {
			if ctx.Err() != nil || searchAborted {
				break
			}
			if sub.plan.TotalCost+1e-9 < before.TotalCost {
				consider(sub.selected, sub.plan)
			}
		}
	}
	// Independent evidence gets a deterministic first pass; the same attempts are reused below.
	for _, g := range groups {
		for _, c := range g.Candidates {
			one := []*globalIndexCandidate{c}
			p := evaluate(one)
			if p != nil {
				fp := globalScenarioFingerprint(designWithCandidates(baseline, one), constraintsWithCandidates(constraints, one))
				singleActionCost[fp] = p.TotalCost
			}
			consider(one, p)
		}
	}
	if result.SearchSummary.Strategy == CandidateSearchExhaustive {
		var visit func(int, []*globalIndexCandidate, map[string]int)
		visit = func(i int, selected []*globalIndexCandidate, perTable map[string]int) {
			if ctx.Err() != nil {
				searchAborted = true
				result.SearchSummary.Truncated = true
				return
			}
			if i == len(groups) {
				if len(selected) > 1 {
					consider(selected, evaluate(selected))
				}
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
				if searchAborted {
					return
				}
			}
			visit(i+1, selected, perTable)
		}
		visit(0, nil, map[string]int{})
	} else {
		// Pair seeds find bounded complementary designs even when neither index
		// improves the baseline alone. Higher-order synergy remains heuristic.
		var pairCandidates []designChoice
		for i := 0; i < len(groups) && !searchAborted; i++ {
			for j := i + 1; j < len(groups) && !searchAborted; j++ {
				a, b := groups[i].Candidates[0], groups[j].Candidates[0]
				if !globalCandidatesCompatible([]*globalIndexCandidate{a}, b) ||
					(a.Index != nil && b.Index != nil && a.Relation == b.Relation && maxPerTable < 2) {
					continue
				}
				pair := []*globalIndexCandidate{a, b}
				if plan := evaluate(pair); plan != nil && plan.TotalCost+1e-9 < before.TotalCost {
					pairCandidates = append(pairCandidates, makeDesignChoice(pair, plan))
				}
			}
		}
		sortDesignChoices(pairCandidates)
		for _, pc := range pairCandidates {
			if searchAborted {
				break
			}
			if existing, ok := bestBySize[2]; ok && pc.plan.TotalCost+1e-9 >= existing.plan.TotalCost {
				break
			}
			consider(pc.selected, pc.plan)
		}
		for !searchAborted {
			current := append([]*globalIndexCandidate(nil), result.Selected...)
			usedGroups, perTable := map[string]bool{}, map[string]int{}
			for _, c := range current {
				usedGroups[candidateIDForGlobal(c)] = true
				if c.Index != nil {
					perTable[c.Relation.Encode()]++
				}
			}
			roundStartCost := result.BestPlan.TotalCost
			roundStartFP := result.SelectedFingerprint
			var roundCandidates []designChoice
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
					if plan := evaluate(selected); plan != nil && plan.TotalCost+1e-9 < roundStartCost {
						roundCandidates = append(roundCandidates, makeDesignChoice(selected, plan))
					}
					if searchAborted {
						break
					}
				}
				if searchAborted {
					break
				}
			}
			if len(roundCandidates) == 0 || searchAborted {
				break
			}
			sortDesignChoices(roundCandidates)
			for _, rc := range roundCandidates {
				if searchAborted {
					break
				}
				if rc.plan.TotalCost+1e-9 >= result.BestPlan.TotalCost {
					break
				}
				consider(rc.selected, rc.plan)
			}
			if result.SelectedFingerprint == roundStartFP || searchAborted {
				break
			}
		}
	}
	// Never attribute a combined score to a pruned subset without evaluating it,
	// and re-verify marginal gain on the pruned subset so free riders cannot
	// slip through when unused actions are dropped.
	var bestCompliantSubset func([]designChoice) (designChoice, bool)
	bestCompliantSubset = func(candidates []designChoice) (designChoice, bool) {
		for _, cand := range candidates {
			if ctx.Err() != nil || searchAborted {
				return designChoice{}, false
			}
			if cand.plan == nil || cand.plan.TotalCost+1e-9 >= before.TotalCost {
				continue
			}
			ok, failing, truncated := checkMarginalThreshold(cand.selected, cand.plan)
			if ok {
				if beats, smaller := beatsSmallerBest(cand); beats {
					return cand, true
				} else if len(smaller.selected) > 0 {
					traceReasons[cand.fingerprint] = "marginal_gain_below_threshold"
					return smaller, true
				}
				continue
			}
			if truncated {
				traceReasons[cand.fingerprint] = "search_budget_exhausted"
				return designChoice{}, false
			}
			traceReasons[cand.fingerprint] = "marginal_gain_below_threshold"
			if fallback, found := bestCompliantSubset(failing); found {
				return fallback, true
			}
		}
		return designChoice{}, false
	}
	for len(result.Selected) > 0 {
		used := make([]*globalIndexCandidate, 0, len(result.Selected))
		for _, c := range result.Selected {
			if globalCandidateUsedByPlan(c, result.BestPlan) {
				used = append(used, c)
			}
		}
		if len(used) == 0 || len(used) == len(result.Selected) {
			break
		}
		plan := evaluate(used)
		if plan == nil || plan.TotalCost > result.BestPlan.TotalCost {
			break
		}
		pruned := makeDesignChoice(used, plan)
		ok, failing, truncated := checkMarginalThreshold(pruned.selected, pruned.plan)
		if ok {
			if beats, smaller := beatsSmallerBest(pruned); beats {
				setSelectedChoice(pruned)
				continue
			} else if len(smaller.selected) > 0 {
				traceReasons[pruned.fingerprint] = "marginal_gain_below_threshold"
				setSelectedChoice(smaller)
				continue
			}
			break
		}
		if truncated {
			traceReasons[pruned.fingerprint] = "search_budget_exhausted"
			break
		}
		traceReasons[pruned.fingerprint] = "marginal_gain_below_threshold"
		if fallback, found := bestCompliantSubset(failing); found {
			setSelectedChoice(fallback)
			continue
		}
		break
	}

	if result.BestPlan != nil {
		for _, cand := range bestBySize {
			if cand.plan != nil && cand.fingerprint != result.SelectedFingerprint &&
				cand.plan.TotalCost+1e-9 < result.BestPlan.TotalCost {
				if _, exists := traceReasons[cand.fingerprint]; !exists {
					traceReasons[cand.fingerprint] = "marginal_gain_below_threshold"
				}
			}
		}
	}
	for i := range result.DesignTraces {
		if result.DesignTraces[i].Reason == "" {
			if reason := traceReasons[result.DesignTraces[i].DesignFingerprint]; reason != "" {
				result.DesignTraces[i].Reason = reason
			}
		}
	}

	if searchAborted {
		result.Warnings = append(result.Warnings, fmt.Sprintf("candidate search incomplete: budget %d or context cancellation", maxDesigns))
	} else if planSearchTruncated {
		result.Warnings = append(result.Warnings, "one or more candidate plans reached an internal plan-enumeration budget")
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

func marginalGainMeetsThreshold(withoutCost, withCost, minImprovement float64) bool {
	if withCost+1e-9 >= withoutCost {
		return false
	}
	if minImprovement <= 0 {
		return true
	}
	if withoutCost > 0 && withCost <= 0 {
		return true
	}
	return improvementPercent(withoutCost, withCost) >= minImprovement
}

func globalCandidateSortKey(c *globalIndexCandidate) string {
	if c == nil {
		return ""
	}
	indexName := ""
	if c.Index != nil {
		indexName = strings.ToLower(c.Index.Name)
	}
	var hints []string
	if len(c.HintChanges) > 0 {
		hints = make([]string, len(c.HintChanges))
		for i, h := range c.HintChanges {
			hints[i] = h.HintID + ":" + string(h.Operation)
		}
		sort.Strings(hints)
	}
	return strings.Join([]string{
		c.Relation.Encode(),
		strings.Join(c.Columns, ","),
		indexName,
		strings.Join(hints, ","),
		strings.ToLower(c.TableAlias),
		strconv.Itoa(c.QueryBlockID),
	}, "|")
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
