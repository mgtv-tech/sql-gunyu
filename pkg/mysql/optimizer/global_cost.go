package optimizer

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
)

// globalIndexCandidate is one structured physical-design mutation considered
// by the whole-query search. It keeps executable index metadata and hint
// mutations separate from localized suggestion text.
type globalIndexCandidate struct {
	SuggestionID string
	IssueID      string
	Relation     relation.Key
	Database     string
	Table        string
	Columns      []string
	Index        *db.VirtualIndex
	TableRows    int64
	Evidence     *IndexEvidence
	HintChanges  []SuggestionHintChange
}

type globalCandidateSearchEvaluation struct {
	Candidate *globalIndexCandidate
	Plan      *cost.QueryPlanEstimate
	Valid     bool
	Used      bool
}

// globalCandidateGroup contains mutually related candidates produced for one
// issue. The search may retain at most one alternative from the group.
type globalCandidateGroup struct {
	IssueID    string
	Candidates []*globalIndexCandidate
}

// globalSearchResult captures the best legal design and enough diagnostics to
// explain which designs were accepted or rejected.
type globalSearchResult struct {
	Valid                bool
	BestPlan             *cost.QueryPlanEstimate
	Selected             []*globalIndexCandidate
	Evaluated            []*globalIndexCandidate
	Warnings             []string
	Unsupported          []string
	DesignTraces         []DesignTrace
	RejectedPlans        []RejectedPlan
	CandidateEvaluations []globalCandidateSearchEvaluation
}

// computeWhatIfEvaluation orchestrates whole-query candidate search and returns
// one comparison whose baseline and candidate remain in the same internal cost
// space. Native EXPLAIN data is used only for baseline structural validation.
func computeWhatIfEvaluation(ctx *AnalyzeContext, issues []*Issue) *WhatIfEvaluation {
	if ctx == nil || ctx.VTable == nil || ctx.Stmt == nil {
		return nil
	}
	for _, diagnostic := range ctx.Unsupported {
		if diagnostic.Code == "EXPLAIN_RELATION_AMBIGUOUS" {
			return notEvaluableWhatIfEvaluation(ctx, StatusNotEvaluableRelationAmbiguous, nil, []string{diagnostic.Message})
		}
	}
	// Treat optimizer hints from the current statement as part of the
	// baseline contract. Candidate hint removals are modeled by changing these
	// constraints, not by editing SQL text.
	baselineConstraints := cost.BuildPlanConstraints(ctx.VTable)
	groups, candidateWarnings := collectGlobalIndexCandidates(ctx, issues, baselineConstraints)
	if len(groups) == 0 {
		return notEvaluableWhatIfEvaluation(ctx, StatusNotEvaluableNoCandidate, candidateWarnings, nil)
	}

	// Build the semantic query once and reuse it for baseline and candidate
	// optimization so the comparison changes only physical design/constraints.
	logicalQuery, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		return notEvaluableWhatIfEvaluation(ctx, StatusNotEvaluableUnsupported, candidateWarnings, []string{err.Error()})
	}
	baselineDesign := cost.NewPhysicalDesign(ctx.EnsureTableInfos())
	var sharedCache *cost.SharedOptimizationCache
	if ctx.DBCtx != nil {
		sharedCache, _ = ctx.DBCtx.GetContextValue(cost.OptimizationCacheContextKey).(*cost.SharedOptimizationCache)
	}
	backend := cost.NewInternalWhatIfBackendWithCache(ctx.DBCtx, ctx.EnsureTableInfos(), sharedCache)
	goCtx := context.Background()
	if ctx.DBCtx != nil && ctx.DBCtx.Context != nil {
		goCtx = ctx.DBCtx.Context
	}
	// Optimize the current physical design first. If the model cannot produce a
	// credible baseline, any what-if delta would be misleading.
	baselineOptions := cost.DefaultGlobalOptimizeOptions()
	baselineOptions.PlanConstraints = baselineConstraints
	beforeModel, err := backend.Optimize(goCtx, logicalQuery, baselineDesign, baselineOptions)
	if err != nil {
		return notEvaluableWhatIfEvaluation(ctx, StatusNotEvaluableStats, append(candidateWarnings, err.Error()), nil)
	}
	if beforeModel == nil || !beforeModel.Valid {
		unsupported := []string(nil)
		warnings := candidateWarnings
		if beforeModel != nil {
			unsupported = beforeModel.Unsupported
			warnings = append(warnings, beforeModel.Warnings...)
		}
		return notEvaluableWhatIfEvaluation(ctx, StatusNotEvaluableStats, warnings, unsupported)
	}

	// Search candidate designs under the same logical query and cost model used
	// for the baseline. The returned plan is still an internal estimate, not a
	// promise that MySQL will pick the same native plan after DDL.
	search := searchBestGlobalDesign(goCtx, backend, logicalQuery, baselineDesign, baselineConstraints,
		groups, ctx.OptimizationConfig, beforeModel)
	if !search.Valid || search.BestPlan == nil {
		return notEvaluableWhatIfEvaluation(ctx, StatusNotEvaluableStats, append(candidateWarnings, search.Warnings...), search.Unsupported)
	}
	afterModel := search.BestPlan
	if afterModel.TotalCost > beforeModel.TotalCost {
		// CREATE INDEX candidates extend the current design, so the baseline plan
		// must remain legal. Enforce the invariant even if a future search bug
		// accidentally returns a worse plan.
		afterModel = beforeModel
		search.Selected = nil
		search.Warnings = append(search.Warnings, "candidate search returned a plan worse than baseline; baseline plan was retained")
	}

	trace := buildOptimizationTrace(ctx, backend, beforeModel, afterModel, search)
	minImprovement := 0.0
	if ctx.OptimizationConfig != nil {
		minImprovement = ctx.OptimizationConfig.MinImprovementPercent
	}
	evaluatedDesign := search.Selected
	recommendedCandidates := evaluatedDesign
	lowImprovement := false
	if len(search.Selected) > 0 && improvementPercent(beforeModel.TotalCost, afterModel.TotalCost) < minImprovement {
		recommendedCandidates = nil
		lowImprovement = true
	}
	afterConstraints := constraintsWithCandidates(baselineConstraints, evaluatedDesign)
	evaluation := buildWhatIfEvaluation(ctx, beforeModel, afterModel, search.Evaluated, evaluatedDesign, recommendedCandidates,
		search.CandidateEvaluations, minImprovement, lowImprovement, trace,
		baselineConstraints, afterConstraints)
	evaluation.Warnings = uniqueGlobalStrings(append(append(evaluation.Warnings, candidateWarnings...), search.Warnings...))
	evaluation.Unsupported = uniqueGlobalStrings(append(evaluation.Unsupported, search.Unsupported...))
	return evaluation
}

// retainWhatIfSelectedIndexSuggestions keeps executable index actions that
// were actually costed. SelectedSuggestions remains the actionable subset;
// CandidateIndexes preserves evaluated DDL evidence for baseline-best and
// below-threshold results so callers can explain what was compared.
func retainWhatIfSelectedIndexSuggestions(issues []*Issue, evaluation *WhatIfEvaluation) {
	if evaluation == nil {
		return
	}
	selected := make(map[string]bool, len(evaluation.SelectedSuggestions))
	for _, id := range evaluation.SelectedSuggestions {
		selected[id] = true
	}
	for _, candidate := range evaluation.CandidateIndexes {
		if candidate.SuggestionID != "" {
			selected[candidate.SuggestionID] = true
		}
	}
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		retained := issue.Suggestions[:0]
		for _, suggestion := range issue.Suggestions {
			if suggestion == nil || !suggestion.HasIndexAction() || selected[suggestion.ID] {
				retained = append(retained, suggestion)
			}
		}
		issue.Suggestions = retained
	}
}

// collectGlobalIndexCandidates converts local issue suggestions into atomic
// whole-query mutations. It preserves each issue as a candidate group so the
// search can choose at most one alternative for the same root cause.
func collectGlobalIndexCandidates(ctx *AnalyzeContext, issues []*Issue,
	baselineConstraints *cost.PlanConstraints) ([]globalCandidateGroup, []string) {
	groups := make([]globalCandidateGroup, 0)
	warnings := make([]string, 0)
	globalSeen := make(map[string]bool)
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		group := globalCandidateGroup{IssueID: issue.ID}
		for _, suggestion := range issue.Suggestions {
			if suggestion == nil || suggestion.Table == "" || len(suggestion.Actions) == 0 {
				continue
			}
			hasIndexAction, hasHintAction, supported := globalSuggestionActionKinds(suggestion)
			if !supported || (!hasIndexAction && !hasHintAction) {
				continue
			}
			relationKey, ok := ctx.relationKeyForName(suggestion.Database, suggestion.Table)
			if !ok {
				warnings = append(warnings, fmt.Sprintf("candidate %s skipped: relation %s.%s is unresolved or ambiguous", suggestion.ID, suggestion.Database, suggestion.Table))
				continue
			}
			tableL := relationKey.Table
			// A suggestion may combine a physical index addition and a hint
			// removal. Keep them together because the suggestion semantics are
			// "apply all actions" rather than independent alternatives.
			candidate := &globalIndexCandidate{
				SuggestionID: suggestion.ID, IssueID: issue.ID, Relation: relationKey,
				Database: relationKey.Database, Table: tableL,
			}
			if hasIndexAction {
				info := ctx.TableInfo(relationKey)
				if info == nil {
					warnings = append(warnings, fmt.Sprintf("candidate %s skipped: metadata for table %s is unavailable", suggestion.ID, suggestion.Table))
					continue
				}
				columns := normalizeColumns(suggestion.IndexColumns)
				// Skip redundant index candidates early; the global search should
				// spend its budget on designs that can actually change access paths.
				if len(columns) == 0 || existingIndexCovers(info.GetVirtualIndexes(), columns) {
					continue
				}
				index, err := info.BuildVirtualIndex(suggestion.Table, columns, false)
				if err != nil {
					warnings = append(warnings, fmt.Sprintf("candidate %s skipped: %v", suggestion.ID, err))
					continue
				}
				candidate.Columns = columns
				candidate.Index = index
				candidate.Evidence = buildIndexEvidence(info, columns)
				if info.Stats != nil && info.Stats.TotalRows > 0 {
					candidate.TableRows = info.Stats.TotalRows
				} else if info.Meta != nil {
					candidate.TableRows = info.Meta.Rows
				}
			}
			if hasHintAction {
				// Hint mutations must reference a structured hint discovered in the
				// baseline. Free-form hint text is intentionally not rewritten here.
				for _, change := range suggestion.HintChanges {
					if change.Operation != HintChangeRemove || change.HintID == "" ||
						baselineConstraints == nil || !baselineConstraints.HasHint(change.HintID) {
						continue
					}
					copyChange := change
					copyChange.IndexNames = append([]string(nil), change.IndexNames...)
					candidate.HintChanges = append(candidate.HintChanges, copyChange)
				}
				if len(candidate.HintChanges) == 0 {
					warnings = append(warnings, fmt.Sprintf("candidate %s skipped: structured hint mutation is unavailable", suggestion.ID))
					continue
				}
			}
			keyParts := []string{relationKey.Encode(), strings.Join(candidate.Columns, ",")}
			for _, change := range candidate.HintChanges {
				keyParts = append(keyParts, change.HintID+":"+string(change.Operation))
			}
			key := strings.Join(keyParts, "|")
			if globalSeen[key] {
				continue
			}
			globalSeen[key] = true
			group.Candidates = append(group.Candidates, candidate)
		}
		if len(group.Candidates) > 0 {
			groups = append(groups, group)
		}
	}
	return groups, uniqueGlobalStrings(warnings)
}

// globalSuggestionActionKinds accepts only actions whose effects can be modeled
// as physical-design changes or structured hint-constraint removals.
func globalSuggestionActionKinds(suggestion *Suggestion) (hasIndex, hasHint, supported bool) {
	if suggestion == nil || len(suggestion.Actions) == 0 {
		return false, false, false
	}
	supported = true
	for _, action := range suggestion.Actions {
		if action == nil {
			return false, false, false
		}
		switch action.Type {
		case SugCreateIndex, SugCoveringIndex:
			hasIndex = true
		case SugRemoveForce, SugRemoveIgnore:
			hasHint = true
		default:
			return false, false, false
		}
	}
	return hasIndex, hasHint, supported
}

// normalizeColumns canonicalizes suggestion columns for deduplication and
// virtual-index construction while preserving the original column order.
func normalizeColumns(columns []string) []string {
	result := make([]string, 0, len(columns))
	seen := make(map[string]bool)
	for _, column := range columns {
		column = strings.ToLower(strings.TrimSpace(column))
		if column == "" || seen[column] {
			continue
		}
		seen[column] = true
		result = append(result, column)
	}
	return result
}

func appendGlobalEvaluatedCandidates(existing []*globalIndexCandidate, candidates ...*globalIndexCandidate) []*globalIndexCandidate {
	seen := make(map[*globalIndexCandidate]bool, len(existing)+len(candidates))
	for _, candidate := range existing {
		if candidate != nil {
			seen[candidate] = true
		}
	}
	for _, candidate := range candidates {
		if candidate == nil || seen[candidate] {
			continue
		}
		seen[candidate] = true
		existing = append(existing, candidate)
	}
	return existing
}

// existingIndexCovers reports whether an existing index already has the
// candidate columns as its leftmost prefix.
func existingIndexCovers(indexes []*db.VirtualIndex, columns []string) bool {
	for _, index := range indexes {
		if index == nil || len(index.ColumnsL) < len(columns) {
			continue
		}
		covered := true
		for i, column := range columns {
			if !strings.EqualFold(index.ColumnsL[i], column) {
				covered = false
				break
			}
		}
		if covered {
			return true
		}
	}
	return false
}

// searchBestGlobalDesign evaluates candidate groups against the baseline and
// returns the cheapest internal plan found within configured search limits.
func searchBestGlobalDesign(ctx context.Context, backend cost.WhatIfBackend, query *cost.LogicalQuery,
	baseline *cost.PhysicalDesign, baselineConstraints *cost.PlanConstraints,
	groups []globalCandidateGroup, config *OptimizationConfig,
	before *cost.QueryPlanEstimate) globalSearchResult {

	// The defaults keep exhaustive enumeration bounded for ordinary requests.
	// Larger candidate sets fall back to greedy search rather than exploding the
	// number of modeled physical designs.
	maxCandidates, maxDesigns, maxPerTable := 8, 4096, 3
	traceEnabled, maxTraceEntries := false, 128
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
		traceEnabled = config.EnableOptimizationTrace
		if config.MaxOptimizationTraceEntries > 0 {
			maxTraceEntries = config.MaxOptimizationTraceEntries
		}
	}
	candidateCount := 0
	for _, group := range groups {
		candidateCount += len(group.Candidates)
	}
	if candidateCount > maxCandidates {
		return greedyGlobalDesignSearch(ctx, backend, query, baseline, baselineConstraints,
			groups, maxPerTable, before, config)
	}

	// Exhaustive search treats each issue as a group with one implicit "skip"
	// choice plus one choice per candidate. This preserves the rule that two
	// alternatives from the same issue are not applied together.
	best := globalSearchResult{Valid: true, BestPlan: before}
	baselineFingerprint := globalScenarioFingerprint(baseline, baselineConstraints)
	memo := map[string]*cost.QueryPlanEstimate{baselineFingerprint: before}
	evaluated := 0
	var visit func(int, []*globalIndexCandidate, map[string]int)
	visit = func(groupIndex int, selected []*globalIndexCandidate, perTable map[string]int) {
		if evaluated >= maxDesigns || ctx.Err() != nil {
			return
		}
		if groupIndex == len(groups) {
			design := designWithCandidates(baseline, selected)
			constraints := constraintsWithCandidates(baselineConstraints, selected)
			fingerprint := globalScenarioFingerprint(design, constraints)
			plan := memo[fingerprint]
			if plan == nil {
				// Reuse the backend and memoize by design plus constraints so
				// equivalent candidate combinations are costed only once.
				var err error
				options := cost.DefaultGlobalOptimizeOptions()
				options.PlanConstraints = constraints
				plan, err = backend.Optimize(ctx, query, design, options)
				if err != nil || plan == nil || !plan.Valid {
					recordGlobalCandidateSearchEvaluations(&best, selected, plan, false)
					if traceEnabled && len(best.DesignTraces) < maxTraceEntries {
						best.DesignTraces = append(best.DesignTraces, designTraceForPlan(fingerprint, selected, plan, false, "not_evaluable"))
					}
					return
				}
				memo[fingerprint] = plan
			}
			if len(selected) > 0 {
				best.Evaluated = appendGlobalEvaluatedCandidates(best.Evaluated, selected...)
				recordGlobalCandidateSearchEvaluations(&best, selected, plan, true)
			}
			if traceEnabled && len(best.DesignTraces) < maxTraceEntries {
				best.DesignTraces = append(best.DesignTraces, designTraceForPlan(fingerprint, selected, plan, true, ""))
			}
			evaluated++
			// Keep the incumbent on ties so output remains stable and avoids
			// presenting a no-benefit candidate as a selected design.
			if plan.TotalCost+1e-9 < best.BestPlan.TotalCost {
				best.BestPlan = plan
				best.Selected = append([]*globalIndexCandidate(nil), selected...)
			}
			return
		}

		// Explore the implicit "do not apply this issue's suggestion" branch
		// before concrete candidates, making baseline the natural incumbent.
		visit(groupIndex+1, selected, perTable)
		for _, candidate := range groups[groupIndex].Candidates {
			relationID := candidate.Relation.Encode()
			if candidate.Index != nil && perTable[relationID] >= maxPerTable {
				continue
			}
			if candidate.Index != nil {
				perTable[relationID]++
			}
			visit(groupIndex+1, append(selected, candidate), perTable)
			if candidate.Index != nil {
				perTable[relationID]--
			}
		}
	}
	visit(0, nil, make(map[string]int))
	if evaluated >= maxDesigns {
		best.Warnings = append(best.Warnings, fmt.Sprintf("candidate enumeration stopped at %d physical designs", maxDesigns))
	}
	return retainUsedCandidates(best)
}

// greedyGlobalDesignSearch handles candidate sets that are too large for
// exhaustive enumeration. It repeatedly accepts the single remaining candidate
// with the best strict marginal cost reduction.
func greedyGlobalDesignSearch(ctx context.Context, backend cost.WhatIfBackend, query *cost.LogicalQuery,
	baseline *cost.PhysicalDesign, baselineConstraints *cost.PlanConstraints,
	groups []globalCandidateGroup, maxPerTable int,
	before *cost.QueryPlanEstimate, config *OptimizationConfig) globalSearchResult {

	result := globalSearchResult{Valid: true, BestPlan: before, Warnings: []string{"candidate count exceeded exhaustive-search limit; marginal-gain greedy search was used"}}
	traceEnabled, maxTraceEntries := false, 128
	if config != nil {
		traceEnabled = config.EnableOptimizationTrace
		if config.MaxOptimizationTraceEntries > 0 {
			maxTraceEntries = config.MaxOptimizationTraceEntries
		}
	}
	if traceEnabled {
		result.DesignTraces = append(result.DesignTraces,
			designTraceForPlan(globalScenarioFingerprint(baseline, baselineConstraints), nil, before, true, ""))
	}
	selectedGroups := make(map[string]bool)
	perTable := make(map[string]int)
	for {
		var bestCandidate *globalIndexCandidate
		var bestPlan *cost.QueryPlanEstimate
		for _, group := range groups {
			if selectedGroups[group.IssueID] {
				continue
			}
			for _, candidate := range group.Candidates {
				relationID := candidate.Relation.Encode()
				if candidate.Index != nil && perTable[relationID] >= maxPerTable {
					continue
				}
				// Evaluate one-step extensions of the current selected set. Greedy
				// search is intentionally local, so it can miss designs that only
				// become useful when multiple candidates are applied together.
				selected := append(result.Selected, candidate)
				design := designWithCandidates(baseline, selected)
				constraints := constraintsWithCandidates(baselineConstraints, selected)
				options := cost.DefaultGlobalOptimizeOptions()
				options.PlanConstraints = constraints
				plan, err := backend.Optimize(ctx, query, design, options)
				if err != nil || plan == nil || !plan.Valid {
					recordGlobalCandidateSearchEvaluations(&result, selected, plan, false)
					continue
				}
				result.Evaluated = appendGlobalEvaluatedCandidates(result.Evaluated, candidate)
				recordGlobalCandidateSearchEvaluations(&result, selected, plan, true)
				if traceEnabled && len(result.DesignTraces) < maxTraceEntries {
					result.DesignTraces = append(result.DesignTraces,
						designTraceForPlan(globalScenarioFingerprint(design, constraints), selected, plan, true, ""))
				}
				if plan.TotalCost+1e-9 < result.BestPlan.TotalCost && (bestPlan == nil || plan.TotalCost < bestPlan.TotalCost) {
					bestCandidate, bestPlan = candidate, plan
				}
			}
		}
		if bestCandidate == nil {
			break
		}
		result.Selected = append(result.Selected, bestCandidate)
		result.BestPlan = bestPlan
		selectedGroups[bestCandidate.IssueID] = true
		if bestCandidate.Index != nil {
			perTable[bestCandidate.Relation.Encode()]++
		}
	}
	return retainUsedCandidates(result)
}

func recordGlobalCandidateSearchEvaluations(result *globalSearchResult, candidates []*globalIndexCandidate,
	plan *cost.QueryPlanEstimate, valid bool) {
	if result == nil {
		return
	}
	for _, candidate := range candidates {
		if candidate == nil {
			continue
		}
		evaluation := globalCandidateSearchEvaluation{
			Candidate: candidate,
			Plan:      plan,
			Valid:     valid,
			Used:      valid && globalCandidateUsedByPlan(candidate, plan),
		}
		index := -1
		for i := range result.CandidateEvaluations {
			if result.CandidateEvaluations[i].Candidate == candidate {
				index = i
				break
			}
		}
		if index < 0 {
			result.CandidateEvaluations = append(result.CandidateEvaluations, evaluation)
			continue
		}
		current := result.CandidateEvaluations[index]
		if (!current.Valid && valid) ||
			(current.Valid && valid && plan != nil && current.Plan != nil &&
				(plan.TotalCost+1e-9 < current.Plan.TotalCost ||
					(math.Abs(plan.TotalCost-current.Plan.TotalCost) <= 1e-9 && evaluation.Used && !current.Used))) {
			result.CandidateEvaluations[index] = evaluation
		}
	}
}

func globalCandidateUsedByPlan(candidate *globalIndexCandidate, plan *cost.QueryPlanEstimate) bool {
	if candidate == nil || plan == nil {
		return false
	}
	if candidate.Index == nil {
		return len(candidate.HintChanges) > 0
	}
	for _, index := range plan.UsedIndexes {
		if strings.EqualFold(index.Table, candidate.Table) && strings.EqualFold(index.Name, candidate.Index.Name) {
			return true
		}
	}
	return false
}

// designWithCandidates clones the baseline design and adds only the virtual
// indexes selected by the search. It never mutates shared table metadata.
func designWithCandidates(baseline *cost.PhysicalDesign, candidates []*globalIndexCandidate) *cost.PhysicalDesign {
	design := baseline.Clone()
	for _, candidate := range candidates {
		if candidate == nil || candidate.Index == nil {
			continue
		}
		td := design.Tables[candidate.Relation]
		if td == nil {
			td = &cost.TablePhysicalDesign{RemovedIndexes: make(map[string]bool)}
			design.Tables[candidate.Relation] = td
		}
		td.AddedIndexes = append(td.AddedIndexes, candidate.Index)
	}
	return design
}

// constraintsWithCandidates derives the plan constraints after applying
// selected structured hint removals.
func constraintsWithCandidates(baseline *cost.PlanConstraints,
	candidates []*globalIndexCandidate) *cost.PlanConstraints {
	constraints := baseline
	if constraints == nil {
		constraints = &cost.PlanConstraints{}
	}
	var removals []string
	for _, candidate := range candidates {
		if candidate == nil {
			continue
		}
		for _, change := range candidate.HintChanges {
			if change.Operation == HintChangeRemove && change.HintID != "" {
				removals = append(removals, change.HintID)
			}
		}
	}
	return constraints.WithoutHints(removals...)
}

// globalScenarioFingerprint identifies the combined what-if state. Both the
// physical design and the hint constraints must be included because either can
// change the optimized plan.
func globalScenarioFingerprint(design *cost.PhysicalDesign, constraints *cost.PlanConstraints) string {
	designFingerprint, constraintFingerprint := "", ""
	if design != nil {
		designFingerprint = design.Fingerprint()
	}
	if constraints != nil {
		constraintFingerprint = constraints.Fingerprint()
	}
	return designFingerprint + "|constraints=" + constraintFingerprint
}

// retainUsedCandidates removes selected virtual-index candidates that the best
// plan did not actually use, while preserving hint-only mutations because their
// effect is represented through constraints rather than UsedIndexes.
func retainUsedCandidates(result globalSearchResult) globalSearchResult {
	if result.BestPlan == nil || len(result.Selected) == 0 {
		result.Selected = nil
		return finalizeGlobalSearchTrace(result)
	}
	used := make(map[string]bool)
	for _, index := range result.BestPlan.UsedIndexes {
		used[strings.ToLower(index.Table)+"|"+strings.ToLower(index.Name)] = true
	}
	selected := result.Selected[:0]
	for _, candidate := range result.Selected {
		if candidate == nil {
			continue
		}
		if candidate.Index == nil && len(candidate.HintChanges) > 0 {
			selected = append(selected, candidate)
			continue
		}
		if candidate.Index == nil {
			continue
		}
		key := candidate.Table + "|" + strings.ToLower(candidate.Index.Name)
		if used[key] {
			selected = append(selected, candidate)
		}
	}
	result.Selected = selected
	return finalizeGlobalSearchTrace(result)
}

// designTraceForPlan converts one evaluated design into a deterministic trace
// entry suitable for public diagnostics.
func designTraceForPlan(fingerprint string, selected []*globalIndexCandidate,
	plan *cost.QueryPlanEstimate, valid bool, reason string) DesignTrace {
	trace := DesignTrace{DesignFingerprint: fingerprint, Valid: valid, Reason: reason}
	for _, candidate := range selected {
		if candidate != nil {
			trace.SuggestionIDs = append(trace.SuggestionIDs, candidate.SuggestionID)
		}
	}
	sort.Strings(trace.SuggestionIDs)
	if plan != nil {
		trace.PlanDigest = plan.PlanDigest
		trace.TotalCost = plan.TotalCost
		for _, index := range plan.UsedIndexes {
			trace.UsedIndexes = append(trace.UsedIndexes, index.Table+"."+index.Name)
		}
		sort.Strings(trace.UsedIndexes)
	}
	return trace
}

// finalizeGlobalSearchTrace marks the selected design and classifies all other
// traced designs as rejected for higher cost, invalidity, or unused candidates.
func finalizeGlobalSearchTrace(result globalSearchResult) globalSearchResult {
	selectedIDs := make([]string, 0, len(result.Selected))
	for _, candidate := range result.Selected {
		if candidate != nil {
			selectedIDs = append(selectedIDs, candidate.SuggestionID)
		}
	}
	sort.Strings(selectedIDs)
	for i := range result.DesignTraces {
		trace := &result.DesignTraces[i]
		trace.Selected = result.BestPlan != nil && trace.Valid && trace.PlanDigest == result.BestPlan.PlanDigest &&
			sameGlobalStringSet(trace.SuggestionIDs, selectedIDs)
		if trace.Selected {
			trace.Reason = "selected"
			continue
		}
		reason := trace.Reason
		if reason == "" {
			reason = "higher_cost"
			if result.BestPlan != nil && trace.PlanDigest == result.BestPlan.PlanDigest {
				reason = "candidate_not_used"
			}
			trace.Reason = reason
		}
		result.RejectedPlans = append(result.RejectedPlans, RejectedPlan{
			DesignFingerprint: trace.DesignFingerprint, SuggestionIDs: append([]string(nil), trace.SuggestionIDs...),
			PlanDigest: trace.PlanDigest, TotalCost: trace.TotalCost, Reason: reason,
		})
	}
	return result
}

// buildWhatIfEvaluation assembles one public comparison without rewriting or
// calibrating the internal baseline and candidate costs.
func buildWhatIfEvaluation(ctx *AnalyzeContext, beforeModel, afterModel *cost.QueryPlanEstimate,
	evaluatedCandidates, evaluatedDesign, selected []*globalIndexCandidate,
	candidateSearchEvaluations []globalCandidateSearchEvaluation, recommendationThreshold float64, lowImprovement bool,
	trace *OptimizationTrace,
	beforeConstraints, afterConstraints *cost.PlanConstraints) *WhatIfEvaluation {

	confidence := math.Min(beforeModel.Confidence, afterModel.Confidence)
	warnings := append(append([]string(nil), beforeModel.Warnings...), afterModel.Warnings...)
	alignment := validateBaselineAlignment(ctx, beforeModel)
	if alignment.Matched {
		if trace != nil {
			trace.Validation = ValidationTrace{Attempted: true, Matched: true}
		}
	} else {
		warnings = append(warnings, alignment.Reasons...)
		confidence = math.Min(confidence, 0.55)
		if trace != nil {
			trace.Validation = ValidationTrace{
				Attempted: alignment.Attempted, Matched: false,
				Reasons: append([]string(nil), alignment.Reasons...),
			}
		}
	}

	// Preserve raw internal estimates. Native EXPLAIN alignment can lower
	// confidence, but it must not rescale or overwrite model costs.
	rawBaseline := modelPlanEstimateFromPlan(beforeModel)
	rawCandidate := modelPlanEstimateFromPlan(afterModel)

	selectedIDs := make([]string, 0, len(selected))
	for _, candidate := range selected {
		if candidate != nil {
			selectedIDs = append(selectedIDs, candidate.SuggestionID)
		}
	}
	usedNames := make([]string, 0, len(evaluatedDesign))
	candidateIndexes := make([]WhatIfCandidateIndex, 0, len(evaluatedCandidates))
	var constraintChanges []ConstraintChangeTrace
	for _, candidate := range evaluatedCandidates {
		if candidate == nil {
			continue
		}
		if candidate.Index != nil {
			candidateIndexes = append(candidateIndexes, WhatIfCandidateIndex{
				SuggestionID: candidate.SuggestionID,
				Database:     candidate.Database,
				Table:        candidate.Table,
				Name:         candidate.Index.Name,
				Columns:      append([]string(nil), candidate.Index.ColumnsO...),
			})
		}
	}
	for _, candidate := range evaluatedDesign {
		if candidate == nil {
			continue
		}
		if candidate.Index != nil {
			usedNames = append(usedNames, candidate.Database+"."+candidate.Table+"."+candidate.Index.Name)
		}
		for _, change := range candidate.HintChanges {
			constraintChanges = append(constraintChanges, ConstraintChangeTrace{
				HintID: change.HintID, Operation: string(change.Operation), Table: change.Table,
				HintType: change.HintType, HintScope: change.HintScope,
				IndexNames: append([]string(nil), change.IndexNames...),
			})
		}
	}
	sort.Strings(selectedIDs)
	sort.Strings(usedNames)
	sort.SliceStable(candidateIndexes, func(i, j int) bool {
		if candidateIndexes[i].Database != candidateIndexes[j].Database {
			return candidateIndexes[i].Database < candidateIndexes[j].Database
		}
		if candidateIndexes[i].Table != candidateIndexes[j].Table {
			return candidateIndexes[i].Table < candidateIndexes[j].Table
		}
		return candidateIndexes[i].Name < candidateIndexes[j].Name
	})
	// Keep output deterministic; downstream golden tests and callers should not
	// observe map or slice traversal order from candidate collection.
	sort.SliceStable(constraintChanges, func(i, j int) bool {
		if constraintChanges[i].HintID != constraintChanges[j].HintID {
			return constraintChanges[i].HintID < constraintChanges[j].HintID
		}
		return constraintChanges[i].Operation < constraintChanges[j].Operation
	})
	status := StatusEvaluatedBaselineBest
	if lowImprovement {
		status = StatusEvaluatedLowImprovement
	} else if rawCandidate.TotalCost+1e-9 < rawBaseline.TotalCost {
		status = StatusEvaluatedImproved
	} else if len(selected) > 0 {
		status = StatusEvaluatedNoChange
	}
	beforeConstraintFingerprint, afterConstraintFingerprint := "", ""
	if beforeConstraints != nil {
		beforeConstraintFingerprint = beforeConstraints.Fingerprint()
	}
	if afterConstraints != nil {
		afterConstraintFingerprint = afterConstraints.Fingerprint()
	}
	recommendationThresholdOutput := 0.0
	if lowImprovement {
		recommendationThresholdOutput = recommendationThreshold
	}
	rejectedSuggestions := buildWhatIfRejectedSuggestions(ctx, beforeModel, afterModel, candidateSearchEvaluations,
		evaluatedDesign, selected, recommendationThreshold, lowImprovement)
	return &WhatIfEvaluation{
		Status:                         status,
		Scope:                          ScopeWholeQuery,
		Confidence:                     confidence,
		Model:                          CostModelIdentity{Name: internalCostModelName, Unit: internalCostUnit},
		Baseline:                       rawBaseline,
		Candidate:                      rawCandidate,
		Change:                         predictedChange(rawBaseline, rawCandidate),
		Alignment:                      alignment,
		PlanChanged:                    beforeModel.PlanDigest != afterModel.PlanDigest,
		SelectedSuggestions:            append([]string(nil), selectedIDs...),
		RejectedSuggestions:            rejectedSuggestions,
		UsedSuggestedIndexes:           append([]string(nil), usedNames...),
		CandidateIndexes:               append([]WhatIfCandidateIndex(nil), candidateIndexes...),
		RecommendationThresholdPercent: recommendationThresholdOutput,
		ConstraintChanges:              append([]ConstraintChangeTrace(nil), constraintChanges...),
		BaselineConstraints:            beforeConstraintFingerprint,
		CandidateConstraints:           afterConstraintFingerprint,
		Warnings:                       uniqueGlobalStrings(warnings),
		Trace:                          trace,
	}
}

func buildWhatIfRejectedSuggestions(ctx *AnalyzeContext, beforeModel, afterModel *cost.QueryPlanEstimate,
	searchEvaluations []globalCandidateSearchEvaluation, evaluatedDesign, selected []*globalIndexCandidate,
	recommendationThreshold float64, lowImprovement bool) []WhatIfSuggestionRejection {
	selectedSet := make(map[*globalIndexCandidate]bool, len(selected))
	for _, candidate := range selected {
		selectedSet[candidate] = true
	}
	evaluatedSet := make(map[*globalIndexCandidate]bool, len(evaluatedDesign))
	for _, candidate := range evaluatedDesign {
		evaluatedSet[candidate] = true
	}
	result := make([]WhatIfSuggestionRejection, 0, len(searchEvaluations))
	for _, searchEvaluation := range searchEvaluations {
		candidate := searchEvaluation.Candidate
		if candidate == nil || candidate.Index == nil || selectedSet[candidate] {
			continue
		}
		rejection := WhatIfSuggestionRejection{
			SuggestionID: candidate.SuggestionID,
			Evidence:     cloneWhatIfIndexEvidence(candidate.Evidence),
		}
		var messageArgs map[string]any
		message := OptWhatIfBaselineCostNotImprovedReason
		switch {
		case lowImprovement && evaluatedSet[candidate]:
			rejection.Code = WhatIfRejectionBelowRecommendationThreshold
			message = OptWhatIfBelowRecommendationThresholdReason
			messageArgs = map[string]any{
				"ImprovementPercent": formatWhatIfPercent(improvementPercent(beforeModel.TotalCost, afterModel.TotalCost)),
				"ThresholdPercent":   formatWhatIfPercent(recommendationThreshold),
			}
		case !searchEvaluation.Valid || !searchEvaluation.Used:
			rejection.Code = WhatIfRejectionCandidateIndexNotUsed
			message = OptWhatIfCandidateIndexNotUsedReason
			if args, ok := lowCardinalityCandidateReason(ctx, candidate); ok {
				rejection.Code = WhatIfRejectionLowCardinalityIndexNotUsed
				message = OptWhatIfLowCardinalityCandidateIndexNotUsedReason
				messageArgs = args
			}
		default:
			rejection.Code = WhatIfRejectionBaselineCostNotImproved
		}
		rejection.Reason, rejection.ReasonRef = localized(ctx, message, messageArgs)
		result = append(result, rejection)
	}
	sort.SliceStable(result, func(i, j int) bool {
		return result[i].SuggestionID < result[j].SuggestionID
	})
	return result
}

func lowCardinalityCandidateReason(ctx *AnalyzeContext, candidate *globalIndexCandidate) (map[string]any, bool) {
	if candidate == nil || candidate.Evidence == nil || candidate.Evidence.TableRows <= 0 || len(candidate.Evidence.Columns) == 0 {
		return nil, false
	}
	threshold := 0.0
	if ctx != nil && ctx.OptimizationConfig != nil {
		threshold = ctx.OptimizationConfig.MinColumnSelectivity
	}
	column := candidate.Evidence.Columns[0]
	if column.Cardinality <= 0 || column.Selectivity < 0 {
		return nil, false
	}
	if threshold <= 0 {
		// A disabled rule threshold should not erase explanatory evidence. Use
		// the default only as a conservative diagnostic cutoff.
		threshold = DefaultOptimizationConfig().MinColumnSelectivity
	}
	if threshold <= 0 || column.Selectivity >= threshold {
		return nil, false
	}
	return map[string]any{
		"Column":             column.Column,
		"Cardinality":        column.Cardinality,
		"Rows":               candidate.Evidence.TableRows,
		"SelectivityPercent": formatWhatIfPercent(column.Selectivity * 100),
	}, true
}

func cloneWhatIfIndexEvidence(evidence *IndexEvidence) *IndexEvidence {
	if evidence == nil {
		return nil
	}
	cloned := &IndexEvidence{TableRows: evidence.TableRows}
	cloned.Columns = append(cloned.Columns, evidence.Columns...)
	return cloned
}

func formatWhatIfPercent(value float64) string {
	return fmt.Sprintf("%.6g", value)
}

// buildOptimizationTrace collects optional debugging data for why the global
// search picked a design. It is intentionally gated by config because traces can
// be verbose and are not needed for normal audit output.
func buildOptimizationTrace(ctx *AnalyzeContext, backend *cost.InternalWhatIfBackend,
	before, after *cost.QueryPlanEstimate, search globalSearchResult) *OptimizationTrace {
	if ctx == nil || ctx.OptimizationConfig == nil || !ctx.OptimizationConfig.EnableOptimizationTrace {
		return nil
	}
	stats := backend.CacheStats()
	trace := &OptimizationTrace{
		CandidateDesigns: append([]DesignTrace(nil), search.DesignTraces...),
		RejectedPlans:    append([]RejectedPlan(nil), search.RejectedPlans...),
		BaselinePlan:     planTraceFromEstimate(before),
		SelectedPlan:     planTraceFromEstimate(after),
		StatsSources:     collectGlobalStatsTrace(ctx.EnsureTableInfos()),
		Cache: CacheTrace{
			Hits: stats.Hits, Misses: stats.Misses, Entries: stats.Entries,
			PlanHits: stats.PlanHits, PlanMisses: stats.PlanMisses,
			AccessPathHits: stats.AccessPathHits, AccessPathMisses: stats.AccessPathMisses,
			CardinalityHits: stats.CardinalityHits, CardinalityMisses: stats.CardinalityMisses,
			Version: backend.CacheVersion(),
		},
	}
	return trace
}

// planTraceFromEstimate keeps only the compact plan fields that are useful for
// explaining selected and baseline plans in optimization traces.
func planTraceFromEstimate(plan *cost.QueryPlanEstimate) PlanTrace {
	if plan == nil {
		return PlanTrace{}
	}
	trace := PlanTrace{
		PlanDigest: plan.PlanDigest, TotalCost: plan.TotalCost, OutputRows: plan.OutputRows, RowsExamined: plan.RowsExamined,
	}
	if plan.Root != nil {
		trace.RootOperator = string(plan.Root.Operator)
	}
	return trace
}

// collectGlobalStatsTrace summarizes the available statistics tier per table so
// users can judge whether a cost comparison is based on weak metadata or richer
// histograms/samples.
func collectGlobalStatsTrace(tableInfos map[relation.Key]*db.TableInfo) []StatsTrace {
	keys := make([]relation.Key, 0, len(tableInfos))
	for key := range tableInfos {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Database != keys[j].Database {
			return keys[i].Database < keys[j].Database
		}
		return keys[i].Table < keys[j].Table
	})
	result := make([]StatsTrace, 0, len(keys))
	for _, key := range keys {
		info := tableInfos[key]
		trace := StatsTrace{Database: key.Database, Table: key.Table, Source: "UNAVAILABLE", Confidence: 0.3}
		if info != nil && info.HasStats() {
			trace.Source, trace.Confidence = "TABLE_STATISTICS", 0.65
			if len(info.GetIndexStats()) > 0 {
				trace.Source, trace.Confidence = "INDEX_CARDINALITY", 0.72
			}
			if info.Stats != nil && len(info.Stats.Histograms) > 0 {
				trace.Source, trace.Confidence = "HISTOGRAM", 0.8
			}
			if info.HasPageSamples() {
				trace.Source, trace.Confidence = "PAGE_SAMPLES", 0.85
			}
			trace.Version = cost.TableStatsVersion(map[relation.Key]*db.TableInfo{key: info})
		}
		result = append(result, trace)
	}
	return result
}

// planAccessSummary extracts the first modeled table access from a plan tree.
// It supports the legacy non-JSON EXPLAIN alignment path, where only a compact
// native access summary is available.
func planAccessSummary(root *cost.PlanNode) (string, string, bool) {
	if root == nil {
		return "", "", false
	}
	needsSorting := root.Operator == cost.PlanSort
	if root.Operator == cost.PlanTableScan || root.Operator == cost.PlanIndexScan {
		access, _ := root.Details["access_method"].(string)
		index, _ := root.Details["index_used"].(string)
		return access, index, needsSorting
	}
	for _, child := range root.Children {
		access, index, childSort := planAccessSummary(child)
		if access != "" || index != "" {
			return access, index, needsSorting || childSort
		}
	}
	return "", "", needsSorting
}

// validateBaselineAlignment compares the modeled baseline with native EXPLAIN
// structure. It affects confidence and diagnostics only; it never converts
// native and internal cost units.
func validateBaselineAlignment(ctx *AnalyzeContext, model *cost.QueryPlanEstimate) BaselineAlignment {
	alignment := BaselineAlignment{Attempted: ctx != nil && ctx.NativeCost != nil && model != nil}
	if ctx == nil || ctx.NativeCost == nil || ctx.NativeCost.TotalCost <= 0 || model == nil || model.TotalCost <= 0 {
		alignment.Reasons = []string{"native MySQL baseline is unavailable; costs are reported in internal model units"}
		return alignment
	}
	if ctx.EnsureExplainJSON() != nil {
		// JSON EXPLAIN gives enough structure to compare multi-table and
		// multi-block plans without relying on native cost numbers.
		if warnings, ok := validateDMLStatementShape(model.Root, ctx.Stmt); !ok {
			alignment.Reasons = warnings
			return alignment
		}
		if warnings, ok := validateStructuredBaseline(model.Root, ctx.EnsureExplainJSON()); !ok {
			alignment.Reasons = warnings
			return alignment
		}
		alignment.Matched = true
		return alignment
	}
	if planContainsJoin(model.Root) {
		alignment.Reasons = []string{"native EXPLAIN structure is unavailable for JOIN baseline validation; costs are reported in internal model units"}
		return alignment
	}
	modelAccess, modelIndex, _ := planAccessSummary(model.Root)
	if !strings.EqualFold(modelAccess, string(ctx.NativeCost.AccessMethod)) {
		alignment.Reasons = []string{fmt.Sprintf("internal baseline access method %s differs from MySQL %s", modelAccess, ctx.NativeCost.AccessMethod)}
		return alignment
	}
	if ctx.NativeCost.IndexUsed != "" && !strings.EqualFold(modelIndex, ctx.NativeCost.IndexUsed) {
		alignment.Reasons = []string{fmt.Sprintf("internal baseline index %s differs from MySQL %s", modelIndex, ctx.NativeCost.IndexUsed)}
		return alignment
	}
	modelRows := model.RowsExamined
	nativeRows := ctx.NativeCost.RowsExaminedPerScan
	if modelRows > 0 && nativeRows > 0 {
		ratio := float64(modelRows) / float64(nativeRows)
		if ratio < 0.25 || ratio > 4 {
			alignment.Reasons = []string{fmt.Sprintf("internal baseline rows estimate %d differs materially from MySQL %d", modelRows, nativeRows)}
			return alignment
		}
	}
	alignment.Matched = true
	return alignment
}

// planContainsJoin reports whether a modeled plan has any join operator. The
// compact native-cost path cannot validate join order or join algorithms safely.
func planContainsJoin(root *cost.PlanNode) bool {
	if root == nil {
		return false
	}
	switch root.Operator {
	case cost.PlanNestedLoopJoin, cost.PlanHashJoin, cost.PlanBatchedKeyAccess,
		cost.PlanLeftOuterJoin, cost.PlanRightOuterJoin:
		return true
	}
	for _, child := range root.Children {
		if planContainsJoin(child) {
			return true
		}
	}
	return false
}

// planRequiresMultiBlockValidation identifies plans where native EXPLAIN table
// accesses should be matched as a set because query blocks, materialization, or
// blocking operators can change the displayed order.
func planRequiresMultiBlockValidation(root *cost.PlanNode) bool {
	if root == nil {
		return false
	}
	switch root.Operator {
	case cost.PlanSort, cost.PlanGroup, cost.PlanDistinct, cost.PlanWindow, cost.PlanDerivedScan,
		cost.PlanSemiJoin, cost.PlanScalarSubqueryOnce, cost.PlanSubqueryMaterialize, cost.PlanCorrelatedSubquery,
		cost.PlanCTEInline, cost.PlanCTEMaterialize, cost.PlanFirstMatch,
		cost.PlanDuplicateWeedout, cost.PlanLooseScan, cost.PlanAppend,
		cost.PlanRecursiveCTE, cost.PlanUnionDistinct, cost.PlanIntersect, cost.PlanExcept,
		cost.PlanUpdate, cost.PlanDelete, cost.PlanInsert, cost.PlanReplace:
		return true
	}
	for _, child := range root.Children {
		if planRequiresMultiBlockValidation(child) {
			return true
		}
	}
	return false
}

// structuredPlanAccess is the model-side access signature used to align one
// baseline leaf with its native EXPLAIN counterpart.
type structuredPlanAccess struct {
	Database     string
	Table        string
	Alias        string
	QueryBlockID int
	PlanPath     string
	Method       string
	Indexes      []string
	Rows         int64
	Materialized bool
}

// validateStructuredBaseline compares modeled table accesses, join algorithms,
// and blocking-query shape with JSON EXPLAIN without comparing native costs.
func validateStructuredBaseline(root *cost.PlanNode, native *explain.ExplainResult) ([]string, bool) {
	extended := planRequiresMultiBlockValidation(root)
	modelAccesses := collectStructuredPlanAccesses(root)
	nativeAccesses := explain.GetExplainTableAccesses(native)
	if extended {
		// Extended plans may expose table accesses from nested query blocks. Use a
		// multiset match so validation checks the same accesses without requiring
		// native output order to mirror the internal tree walk.
		nativeAccesses = explain.GetAllExplainTableAccesses(native)
	}
	if len(modelAccesses) == 0 || len(nativeAccesses) == 0 {
		return []string{"structured baseline table accesses are unavailable"}, false
	}
	if len(modelAccesses) != len(nativeAccesses) {
		return []string{fmt.Sprintf("internal baseline has %d table accesses while MySQL has %d", len(modelAccesses), len(nativeAccesses))}, false
	}
	if extended {
		if warnings, ok := validateExtendedAccessMultiset(modelAccesses, nativeAccesses); !ok {
			return warnings, false
		}
		if warnings, ok := validateBlockingAndMultiBlockShape(root, native); !ok {
			return warnings, false
		}
		return nil, true
	}
	for i := range modelAccesses {
		modelAccess := modelAccesses[i]
		nativeAccess := nativeAccesses[i]
		if !structuredTableMatches(modelAccess, nativeAccess.TableName) {
			return []string{fmt.Sprintf("baseline join order differs at position %d: internal=%s MySQL=%s", i+1, firstNonEmptyGlobal(modelAccess.Alias, modelAccess.Table), nativeAccess.TableName)}, false
		}
		if !structuredAccessMethodMatches(modelAccess, nativeAccess) {
			return []string{fmt.Sprintf("baseline access method differs for table %s: internal=%s MySQL=%s", nativeAccess.TableName, modelAccess.Method, nativeAccess.AccessType)}, false
		}
		if len(nativeAccess.Keys) > 0 && !sameGlobalStringSet(modelAccess.Indexes, nativeAccess.Keys) {
			return []string{fmt.Sprintf("baseline index differs for table %s: internal=%v MySQL=%v", nativeAccess.TableName, modelAccess.Indexes, nativeAccess.Keys)}, false
		}
		if modelAccess.Rows > 0 && nativeAccess.RowsExaminedPerScan > 0 {
			ratio := float64(modelAccess.Rows) / float64(nativeAccess.RowsExaminedPerScan)
			if ratio < 0.25 || ratio > 4 {
				return []string{fmt.Sprintf("baseline rows estimate differs for table %s: internal=%d MySQL=%d", nativeAccess.TableName, modelAccess.Rows, nativeAccess.RowsExaminedPerScan)}, false
			}
		}
	}
	modelAlgorithms := collectModelJoinAlgorithms(root)
	nativeAlgorithms := collectNativeJoinAlgorithms(nativeAccesses)
	if !sameGlobalStringMultiset(modelAlgorithms, nativeAlgorithms) {
		return []string{fmt.Sprintf("baseline JOIN algorithms differ: internal=%v MySQL=%v", modelAlgorithms, nativeAlgorithms)}, false
	}
	return nil, true
}

// validateExtendedAccessMultiset matches modeled and native accesses for
// multi-block plans where positional comparison is too fragile.
func validateExtendedAccessMultiset(modelAccesses []structuredPlanAccess,
	nativeAccesses []*explain.ExplainTableAccess) ([]string, bool) {
	used := make([]bool, len(nativeAccesses))
	for _, modelAccess := range modelAccesses {
		matched := -1
		for i, nativeAccess := range nativeAccesses {
			tableMatches := structuredTableMatches(modelAccess, nativeAccess.TableName) ||
				(modelAccess.Materialized && nativeAccess.MaterializedFromSubquery != nil)
			if used[i] || !tableMatches ||
				!structuredAccessMethodMatches(modelAccess, nativeAccess) {
				continue
			}
			if len(nativeAccess.Keys) > 0 && !sameGlobalStringSet(modelAccess.Indexes, nativeAccess.Keys) {
				continue
			}
			matched = i
			break
		}
		if matched < 0 {
			return []string{fmt.Sprintf("extended baseline access could not be matched: table=%s method=%s indexes=%v",
				firstNonEmptyGlobal(modelAccess.Alias, modelAccess.Table), modelAccess.Method, modelAccess.Indexes)}, false
		}
		if modelAccess.Rows > 0 && nativeAccesses[matched].RowsExaminedPerScan > 0 {
			ratio := float64(modelAccess.Rows) / float64(nativeAccesses[matched].RowsExaminedPerScan)
			if ratio < 0.25 || ratio > 4 {
				return []string{fmt.Sprintf("extended baseline rows differ for table %s: internal=%d MySQL=%d",
					firstNonEmptyGlobal(modelAccess.Alias, modelAccess.Table), modelAccess.Rows,
					nativeAccesses[matched].RowsExaminedPerScan)}, false
			}
		}
		used[matched] = true
	}
	return nil, true
}

// globalPlanShape records blocking and multi-query-block operators whose
// presence must agree for the modeled baseline to match native EXPLAIN.
type globalPlanShape struct {
	Sort, Group, Window, Distinct, SetOperation, Subquery, Materialized bool
}

// validateBlockingAndMultiBlockShape checks that model-only high-level
// operators are not missing from native EXPLAIN.
func validateBlockingAndMultiBlockShape(root *cost.PlanNode, native *explain.ExplainResult) ([]string, bool) {
	modelShape := collectModelPlanShape(root)
	nativeShape := collectNativePlanShape(native)
	checks := []struct {
		name          string
		model, native bool
	}{
		{"sort", modelShape.Sort, nativeShape.Sort},
		{"group", modelShape.Group, nativeShape.Group},
		{"window", modelShape.Window, nativeShape.Window},
		{"distinct", modelShape.Distinct, nativeShape.Distinct},
		{"set operation", modelShape.SetOperation, nativeShape.SetOperation},
		{"subquery", modelShape.Subquery, nativeShape.Subquery},
		{"materialization", modelShape.Materialized, nativeShape.Materialized},
	}
	for _, check := range checks {
		if check.model && !check.native {
			return []string{fmt.Sprintf("internal baseline contains %s but native EXPLAIN does not", check.name)}, false
		}
	}
	return nil, true
}

// collectModelPlanShape records high-level operators whose presence should be
// corroborated by native EXPLAIN before trusting the modeled baseline fully.
func collectModelPlanShape(root *cost.PlanNode) globalPlanShape {
	shape := globalPlanShape{}
	var visit func(*cost.PlanNode)
	visit = func(node *cost.PlanNode) {
		if node == nil {
			return
		}
		switch node.Operator {
		case cost.PlanSort:
			shape.Sort = true
		case cost.PlanGroup:
			shape.Group = true
		case cost.PlanWindow:
			shape.Window = true
		case cost.PlanDistinct, cost.PlanDuplicateWeedout:
			shape.Distinct = true
		case cost.PlanAppend, cost.PlanIntersect, cost.PlanExcept:
			shape.SetOperation = true
		case cost.PlanSemiJoin, cost.PlanScalarSubqueryOnce,
			cost.PlanCorrelatedSubquery, cost.PlanFirstMatch, cost.PlanLooseScan:
			shape.Subquery = true
		case cost.PlanCTEMaterialize, cost.PlanDerivedScan, cost.PlanRecursiveCTE:
			shape.Materialized = true
		}
		if node.Operator == cost.PlanUnionDistinct {
			shape.Distinct = true
			shape.SetOperation = true
		}
		if node.Operator == cost.PlanSubqueryMaterialize {
			shape.Subquery = true
			shape.Materialized = true
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(root)
	return shape
}

// collectNativePlanShape walks JSON EXPLAIN query blocks and records the same
// shape signals used by the internal plan validator.
func collectNativePlanShape(native *explain.ExplainResult) globalPlanShape {
	shape := globalPlanShape{}
	if native == nil {
		return shape
	}
	seen := make(map[*explain.ExplainQueryBlock]bool)
	var visit func(*explain.ExplainQueryBlock)
	visit = func(qb *explain.ExplainQueryBlock) {
		if qb == nil || seen[qb] {
			return
		}
		seen[qb] = true
		blocking := collectNativeBlockingShape(qb)
		shape.Sort = shape.Sort || blocking.Sort || queryBlockUsesFilesort(qb)
		shape.Group = shape.Group || blocking.Group
		shape.Window = shape.Window || blocking.Window
		shape.Distinct = shape.Distinct || blocking.Distinct
		shape.Subquery = shape.Subquery || blocking.Subquery
		shape.SetOperation = shape.SetOperation || qb.UnionResult != nil
		if len(qb.SelectListSubqueries)+len(qb.AttachedSubqueries)+len(qb.Subqueries) > 0 {
			shape.Subquery = true
		}
		for _, access := range explain.GetAllExplainTableAccesses(&explain.ExplainResult{QueryBlock: qb}) {
			if access != nil && access.MaterializedFromSubquery != nil {
				shape.Materialized = true
			}
		}
		for _, access := range explain.GetExplainTableAccesses(&explain.ExplainResult{QueryBlock: qb}) {
			if access != nil && access.MaterializedFromSubquery != nil {
				visit(access.MaterializedFromSubquery.Explain)
			}
		}
		for _, subquery := range qb.SelectListSubqueries {
			if subquery != nil {
				visit(subquery.Explain)
			}
		}
		for _, subquery := range qb.AttachedSubqueries {
			if subquery != nil {
				visit(subquery.Explain)
			}
		}
		for _, subquery := range qb.Subqueries {
			if subquery != nil {
				visit(subquery.Explain)
			}
		}
		if qb.UnionResult != nil {
			for _, spec := range qb.UnionResult.QuerySpecifications {
				if spec != nil {
					visit(spec.Explain)
				}
			}
		}
	}
	visit(native.QueryBlock)
	return shape
}

// collectNativeBlockingShape extracts blocking operators nested inside one JSON
// EXPLAIN query block.
func collectNativeBlockingShape(qb *explain.ExplainQueryBlock) globalPlanShape {
	shape := globalPlanShape{}
	var ordering func(*explain.ExplainOrderingOperation)
	var grouping func(*explain.ExplainGroupingOperation)
	var window func(*explain.ExplainWindowingOperation)
	var distinct func(*explain.ExplainDuplicatesRemoval)
	var buffer func(*explain.ExplainBufferResult)
	ordering = func(operation *explain.ExplainOrderingOperation) {
		if operation == nil {
			return
		}
		shape.Sort = true
		shape.Subquery = shape.Subquery || len(operation.SelectListSubqueries) > 0
		grouping(operation.GroupingOperation)
		window(operation.WindowingOperation)
		distinct(operation.DuplicatesRemoval)
	}
	grouping = func(operation *explain.ExplainGroupingOperation) {
		if operation == nil {
			return
		}
		shape.Group = true
		shape.Sort = shape.Sort || operation.UsingFilesort
		shape.Subquery = shape.Subquery || len(operation.SelectListSubqueries) > 0
		ordering(operation.OrderingOperation)
		window(operation.WindowingOperation)
		distinct(operation.DuplicatesRemoval)
	}
	window = func(operation *explain.ExplainWindowingOperation) {
		if operation == nil {
			return
		}
		shape.Window = true
		for _, definition := range operation.Windows {
			shape.Sort = shape.Sort || definition.UsingFilesort
		}
		ordering(operation.OrderingOperation)
		grouping(operation.GroupingOperation)
		distinct(operation.DuplicatesRemoval)
		buffer(operation.BufferResult)
	}
	distinct = func(operation *explain.ExplainDuplicatesRemoval) {
		if operation == nil {
			return
		}
		shape.Distinct = true
		shape.Sort = shape.Sort || operation.UsingFilesort
		shape.Subquery = shape.Subquery || len(operation.SelectListSubqueries) > 0
		ordering(operation.OrderingOperation)
		grouping(operation.GroupingOperation)
		window(operation.WindowingOperation)
	}
	buffer = func(operation *explain.ExplainBufferResult) {
		if operation == nil {
			return
		}
		shape.Materialized = shape.Materialized || operation.UsingTemporaryTable
		ordering(operation.OrderingOperation)
		grouping(operation.GroupingOperation)
		window(operation.WindowingOperation)
		distinct(operation.DuplicatesRemoval)
	}
	ordering(qb.OrderingOperation)
	grouping(qb.GroupingOperation)
	window(qb.WindowingOperation)
	distinct(qb.DuplicatesRemoval)
	buffer(qb.BufferResult)
	return shape
}

// queryBlockUsesFilesort checks table-level filesort flags that may not be
// represented as a top-level ordering operation in JSON EXPLAIN.
func queryBlockUsesFilesort(qb *explain.ExplainQueryBlock) bool {
	if qb == nil {
		return false
	}
	for _, access := range explain.GetExplainTableAccesses(&explain.ExplainResult{QueryBlock: qb}) {
		if access != nil && access.UsingFilesort {
			return true
		}
	}
	return false
}

// validateDMLStatementShape ensures the modeled root operator preserves the
// statement category before a DML baseline is considered aligned.
func validateDMLStatementShape(root *cost.PlanNode, stmt parser.StmtNode) ([]string, bool) {
	if root == nil {
		return nil, true
	}
	operator := root.Operator
	switch stmt.(type) {
	case *parser.UpdateStmt:
		if operator != cost.PlanUpdate {
			return []string{"native statement is UPDATE but internal baseline root differs"}, false
		}
	case *parser.DeleteStmt:
		if operator != cost.PlanDelete {
			return []string{"native statement is DELETE but internal baseline root differs"}, false
		}
	case *parser.InsertStmt:
		if operator != cost.PlanInsert && operator != cost.PlanReplace {
			return []string{"native statement is INSERT/REPLACE but internal baseline root differs"}, false
		}
	}
	return nil, true
}

// collectStructuredPlanAccesses flattens modeled access-path nodes into the
// table-level signature used for native EXPLAIN alignment.
func collectStructuredPlanAccesses(root *cost.PlanNode) []structuredPlanAccess {
	var result []structuredPlanAccess
	var visit func(*cost.PlanNode, string)
	visit = func(node *cost.PlanNode, path string) {
		if node == nil {
			return
		}
		switch node.Operator {
		case cost.PlanCTEMaterialize, cost.PlanRecursiveCTE, cost.PlanSubqueryMaterialize:
			access := structuredPlanAccess{Method: string(cost.AccessMethodTableScan), Rows: node.OutputRows, Materialized: true, PlanPath: path}
			access.Database, _ = node.Details["database"].(string)
			access.Table, _ = node.Details["cte"].(string)
			if access.Table == "" {
				access.Table, _ = node.Details["location"].(string)
			}
			if rows, ok := globalDetailInt64(node.Details["materialized_rows"]); ok {
				access.Rows = rows
			} else if rows, ok := globalDetailInt64(node.Details["total_rows"]); ok {
				access.Rows = rows
			}
			if queryBlockID, ok := globalDetailInt64(node.Details["query_block_id"]); ok {
				access.QueryBlockID = int(queryBlockID)
			}
			result = append(result, access)
		case cost.PlanTableScan, cost.PlanIndexScan, cost.PlanParameterizedLookup, cost.PlanMultiRangeRead, cost.PlanDerivedScan:
			access := structuredPlanAccess{Rows: node.RowsExamined, PlanPath: path}
			access.Database, _ = node.Details["database"].(string)
			access.Table, _ = node.Details["table"].(string)
			access.Alias, _ = node.Details["alias"].(string)
			access.Method, _ = node.Details["access_method"].(string)
			if queryBlockID, ok := globalDetailInt64(node.Details["query_block_id"]); ok {
				access.QueryBlockID = int(queryBlockID)
			}
			if node.Operator == cost.PlanMultiRangeRead && access.Method == "" {
				access.Method = string(cost.AccessMethodIndexRef)
			}
			if node.Operator == cost.PlanDerivedScan && access.Method == "" {
				access.Method = string(cost.AccessMethodTableScan)
				access.Materialized = true
			}
			for _, index := range node.UsedIndexes {
				if access.Table == "" || strings.EqualFold(index.Table, access.Table) {
					access.Indexes = append(access.Indexes, index.Name)
				}
			}
			if len(access.Indexes) == 0 {
				if index, ok := node.Details["index_used"].(string); ok && strings.TrimSpace(index) != "" {
					access.Indexes = append(access.Indexes, index)
				}
			}
			if rows, ok := globalDetailInt64(node.Details["rows_per_lookup"]); ok && rows > 0 {
				access.Rows = rows
			}
			result = append(result, access)
			if node.Operator != cost.PlanDerivedScan {
				return
			}
		}
		for i, child := range node.Children {
			visit(child, fmt.Sprintf("%s.children[%d]", path, i))
		}
	}
	visit(root, "root")
	return result
}

// globalDetailInt64 normalizes numeric detail values produced by different
// plan builders into the integer form used by validation.
func globalDetailInt64(value any) (int64, bool) {
	switch typed := value.(type) {
	case int:
		return int64(typed), true
	case int64:
		return typed, true
	case float64:
		return int64(typed), true
	default:
		return 0, false
	}
}

// structuredTableMatches compares modeled table/alias names with native EXPLAIN
// names after applying the same MySQL-style identifier normalization.
func structuredTableMatches(model structuredPlanAccess, native string) bool {
	native = normalizeGlobalIdentifier(native)
	return native != "" && (native == normalizeGlobalIdentifier(model.Alias) || native == normalizeGlobalIdentifier(model.Table))
}

// structuredAccessMethodMatches allows small native/model naming differences
// that are semantically equivalent for baseline alignment.
func structuredAccessMethodMatches(model structuredPlanAccess, native *explain.ExplainTableAccess) bool {
	modelMethod := strings.ToLower(model.Method)
	nativeMethod := strings.ToLower(native.AccessType)
	if len(model.Indexes) > 1 {
		modelMethod = "index_merge"
	}
	if modelMethod == nativeMethod {
		return true
	}
	if (modelMethod == "ref" || modelMethod == "eq_ref" || modelMethod == "const") &&
		(nativeMethod == "ref" || nativeMethod == "eq_ref" || nativeMethod == "const") {
		return true
	}
	return false
}

// collectModelJoinAlgorithms extracts modeled join algorithm labels for
// comparison with JSON EXPLAIN join-buffer metadata.
func collectModelJoinAlgorithms(root *cost.PlanNode) []string {
	var algorithms []string
	var visit func(*cost.PlanNode)
	visit = func(node *cost.PlanNode) {
		if node == nil {
			return
		}
		switch node.Operator {
		case cost.PlanNestedLoopJoin:
			algorithms = append(algorithms, "NESTED_LOOP")
		case cost.PlanHashJoin:
			algorithms = append(algorithms, "HASH_JOIN")
		case cost.PlanBatchedKeyAccess:
			algorithms = append(algorithms, "BKA")
		case cost.PlanLeftOuterJoin, cost.PlanRightOuterJoin:
			if algorithm, _ := node.Details["algorithm"].(string); algorithm != "" {
				algorithms = append(algorithms, strings.ToUpper(algorithm))
			}
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(root)
	return algorithms
}

// collectNativeJoinAlgorithms derives a join algorithm label for every inner
// table access in native EXPLAIN output.
func collectNativeJoinAlgorithms(accesses []*explain.ExplainTableAccess) []string {
	algorithms := make([]string, 0, len(accesses)-1)
	for i := 1; i < len(accesses); i++ {
		buffer := strings.ToLower(accesses[i].UsingJoinBuffer)
		switch {
		case strings.Contains(buffer, "hash"):
			algorithms = append(algorithms, "HASH_JOIN")
		case strings.Contains(buffer, "batched key access"):
			algorithms = append(algorithms, "BKA")
		default:
			algorithms = append(algorithms, "NESTED_LOOP")
		}
	}
	return algorithms
}

// normalizeGlobalIdentifier canonicalizes identifiers for diagnostics and
// comparisons while ignoring schema qualifiers and MySQL backticks.
func normalizeGlobalIdentifier(value string) string {
	value = strings.ToLower(strings.Trim(strings.TrimSpace(value), "`"))
	if dot := strings.LastIndex(value, "."); dot >= 0 {
		value = value[dot+1:]
	}
	return value
}

// sameGlobalStringSet compares two string sets with project-wide identifier
// normalization.
func sameGlobalStringSet(left, right []string) bool {
	return sameGlobalStringMultiset(uniqueGlobalStrings(left), uniqueGlobalStrings(right))
}

// sameGlobalStringMultiset compares two normalized string multisets so repeated
// values remain meaningful when validating native/model plan shape.
func sameGlobalStringMultiset(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	counts := make(map[string]int, len(left))
	for _, value := range left {
		counts[normalizeGlobalIdentifier(value)]++
	}
	for _, value := range right {
		key := normalizeGlobalIdentifier(value)
		counts[key]--
		if counts[key] < 0 {
			return false
		}
	}
	return true
}

// firstNonEmptyGlobal returns the first available display name for diagnostics.
func firstNonEmptyGlobal(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// notEvaluableWhatIfEvaluation reports failure without copying native EXPLAIN
// costs into the internal model fields.
func notEvaluableWhatIfEvaluation(ctx *AnalyzeContext, status WhatIfStatus, warnings, unsupported []string) *WhatIfEvaluation {
	reasons := uniqueGlobalStrings(append(append([]string(nil), unsupported...), warnings...))
	evaluation := &WhatIfEvaluation{
		Status:      status,
		Scope:       ScopeWholeQuery,
		Model:       CostModelIdentity{Name: internalCostModelName, Unit: internalCostUnit},
		Alignment:   BaselineAlignment{Attempted: false, Matched: false, Reasons: reasons},
		Warnings:    uniqueGlobalStrings(warnings),
		Unsupported: uniqueGlobalStrings(unsupported),
	}
	if ctx != nil && ctx.OptimizationConfig != nil && ctx.OptimizationConfig.EnableOptimizationTrace {
		evaluation.Trace = &OptimizationTrace{
			StatsSources: collectGlobalStatsTrace(ctx.EnsureTableInfos()),
			Validation: ValidationTrace{
				Attempted: false, Matched: false, Reasons: reasons,
			},
		}
	}
	return evaluation
}

// uniqueGlobalStrings trims, removes empty strings, and preserves first-seen
// order for stable warning and diagnostic output.
func uniqueGlobalStrings(values []string) []string {
	seen := make(map[string]bool)
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}
