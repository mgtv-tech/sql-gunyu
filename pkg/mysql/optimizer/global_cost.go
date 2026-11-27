package optimizer

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/nicksnyder/go-i18n/v2/i18n"
)

// globalIndexCandidate is one structured physical-design mutation considered
// by the whole-query search. It keeps executable index metadata and hint
// mutations separate from localized suggestion text.
type globalIndexCandidate struct {
	Sources      []CandidateSource
	SuggestionID string
	TableAlias   string
	QueryBlockID int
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
	Candidate             *globalIndexCandidate
	Candidates            []*globalIndexCandidate
	DesignFingerprint     string
	Plan                  *cost.QueryPlanEstimate
	Valid                 bool
	Used                  bool
	Independent           *globalCandidateSearchEvaluation
	BestUsed              *globalCandidateSearchEvaluation
	Snapshot              ModelPlanEstimate
	ConstraintFingerprint string
}

// globalCandidateGroup retains diagnostic ownership, not mutual exclusion.
type globalCandidateGroup struct {
	IssueID    string
	Candidates []*globalIndexCandidate
}

// globalSearchResult captures the best legal design and enough diagnostics to
// explain which designs were accepted or rejected.
type globalSearchResult struct {
	DesignCacheHits      int
	SelectedFingerprint  string
	SelectedConstraints  string
	Valid                bool
	BestPlan             *cost.QueryPlanEstimate
	Selected             []*globalIndexCandidate
	BestDesign           []*globalIndexCandidate
	Evaluated            []*globalIndexCandidate
	Warnings             []string
	Unsupported          []string
	DesignTraces         []DesignTrace
	RejectedPlans        []RejectedPlan
	CandidateEvaluations []globalCandidateSearchEvaluation
	SearchSummary        CandidateSearchSummary
}

type candidateOutcomeState struct {
	Groups           []globalCandidateGroup
	CollectedReasons []CandidateReason
	Search           *globalSearchResult
	Recommended      []*globalIndexCandidate
}

// computeWhatIfEvaluation orchestrates whole-query candidate search and returns
// one comparison whose baseline and candidate remain in the same internal cost
// space. Native EXPLAIN data is used only for baseline structural validation.
func computeWhatIfEvaluation(ctx *AnalyzeContext, inputs []evaluationInput) *WhatIfEvaluation {
	if ctx == nil || ctx.VTable == nil || ctx.Stmt == nil {
		return nil
	}
	for _, diagnostic := range ctx.Unsupported {
		if diagnostic.Code == "EXPLAIN_RELATION_AMBIGUOUS" {
			evaluation := notEvaluableWhatIfEvaluation(ctx, StatusNotEvaluableRelationAmbiguous, nil, []string{diagnostic.Message})
			return finalizeCandidateOutcome(ctx, inputs, evaluation, candidateOutcomeState{})
		}
	}
	// Treat optimizer hints from the current statement as part of the
	// baseline contract. Candidate hint removals are modeled by changing these
	// constraints, not by editing SQL text.
	baselineConstraints := cost.BuildPlanConstraints(ctx.VTable)
	groups, candidateWarnings, candidateReasons := collectGlobalIndexCandidates(ctx, inputs, baselineConstraints)
	if len(groups) == 0 {
		evaluation := notEvaluableWhatIfEvaluation(ctx, StatusNotEvaluableNoCandidate, candidateWarnings, nil)
		allReasons := append(append([]CandidateReason(nil), candidateReasons...), ctx.CandidateReasons...)
		for _, reason := range allReasons {
			switch reason.Code {
			case "METADATA_UNAVAILABLE":
				evaluation.Status = StatusNotEvaluableStats
			case "RELATION_UNRESOLVED":
				if evaluation.Status == StatusNotEvaluableNoCandidate {
					evaluation.Status = StatusNotEvaluableRelationAmbiguous
				}
			}
		}
		return finalizeCandidateOutcome(ctx, inputs, evaluation, candidateOutcomeState{
			Groups: groups, CollectedReasons: candidateReasons,
		})
	}

	// Build the semantic query once and reuse it for baseline and candidate
	// optimization so the comparison changes only physical design/constraints.
	logicalQuery, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		evaluation := notEvaluableWhatIfEvaluation(ctx, StatusNotEvaluableUnsupported, candidateWarnings, []string{err.Error()})
		return finalizeCandidateOutcome(ctx, inputs, evaluation, candidateOutcomeState{
			Groups: groups, CollectedReasons: candidateReasons,
		})
	}
	baselineDesign := cost.NewPhysicalDesign(ctx.EnsureTableInfos())
	var sharedCache *cost.SharedOptimizationCache
	if ctx.DBCtx != nil {
		sharedCache, _ = ctx.DBCtx.GetContextValue(cost.OptimizationCacheContextKey).(*cost.SharedOptimizationCache)
	}
	backend := cost.NewInternalWhatIfBackendWithCache(ctx.DBCtx, ctx.EnsureTableInfos(), sharedCache)
	backend.FreezeSnapshotIdentity()
	goCtx := context.Background()
	if ctx.DBCtx != nil && ctx.DBCtx.Context != nil {
		goCtx = ctx.DBCtx.Context
	}
	// Optimize the current physical design first. If the model cannot produce a
	// credible baseline, any what-if delta would be misleading.
	baselineOptions := cost.RecommendationOptimizeOptions()
	baselineOptions.PlanConstraints = baselineConstraints
	beforeModel, err := backend.Optimize(goCtx, logicalQuery, baselineDesign, baselineOptions)
	if err != nil {
		evaluation := notEvaluableWhatIfEvaluation(ctx, StatusNotEvaluableStats, append(candidateWarnings, err.Error()), nil)
		return finalizeCandidateOutcome(ctx, inputs, evaluation, candidateOutcomeState{
			Groups: groups, CollectedReasons: candidateReasons,
		})
	}
	if !validCandidateSearchEvaluation(globalCandidateSearchEvaluation{Valid: true, Plan: beforeModel}) {
		unsupported := []string(nil)
		warnings := candidateWarnings
		if beforeModel != nil {
			unsupported = beforeModel.Unsupported
			warnings = append(warnings, beforeModel.Warnings...)
		}
		status := StatusNotEvaluableStats
		if beforeModel != nil && beforeModel.UnsupportedScope {
			status = StatusNotEvaluableUnsupported
		}
		evaluation := notEvaluableWhatIfEvaluation(ctx, status, warnings, unsupported)
		return finalizeCandidateOutcome(ctx, inputs, evaluation, candidateOutcomeState{
			Groups: groups, CollectedReasons: candidateReasons,
		})
	}

	if unsupportedRecommendationScope(beforeModel) {
		evaluation := notEvaluableWhatIfEvaluation(ctx, StatusNotEvaluableUnsupported, candidateWarnings, []string{"producer work is excluded from the model root; whole-query recommendation comparison is unavailable"})
		return finalizeCandidateOutcome(ctx, inputs, evaluation, candidateOutcomeState{Groups: groups, CollectedReasons: candidateReasons})
	}

	// Search candidate designs under the same logical query and cost model used
	// for the baseline. The returned plan is still an internal estimate, not a
	// promise that MySQL will pick the same native plan after DDL.
	search := searchBestGlobalDesign(goCtx, backend, logicalQuery, baselineDesign, baselineConstraints,
		groups, ctx.OptimizationConfig, beforeModel)
	if !search.Valid || search.BestPlan == nil || search.SearchSummary.DesignsEvaluated == 0 {
		evaluation := notEvaluableWhatIfEvaluation(ctx, StatusNotEvaluableStats, append(candidateWarnings, search.Warnings...), search.Unsupported)
		return finalizeCandidateOutcome(ctx, inputs, evaluation, candidateOutcomeState{
			Groups: groups, CollectedReasons: candidateReasons, Search: &search,
		})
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
	evaluatedDesign := search.BestDesign
	recommendedCandidates := search.Selected
	if len(search.Selected) != len(search.BestDesign) {
		recommendedCandidates = nil
	}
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
	return finalizeCandidateOutcome(ctx, inputs, evaluation, candidateOutcomeState{
		Groups: groups, CollectedReasons: candidateReasons, Search: &search, Recommended: recommendedCandidates,
	})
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
	if evaluation.CandidateOutcome != nil {
		for _, c := range evaluation.CandidateOutcome.Candidates {
			if c.Submitted {
				selected[c.SuggestionID] = true
				for _, source := range c.Sources {
					selected[source.SuggestionID] = true
				}
			}
		}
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

// collectGlobalIndexCandidates converts typed suggestion origins into atomic
// whole-query mutations. Equivalent actions share evaluation and retain sources.
func collectGlobalIndexCandidates(ctx *AnalyzeContext, inputs []evaluationInput,
	baselineConstraints *cost.PlanConstraints) ([]globalCandidateGroup, []string, []CandidateReason) {
	groups := make([]globalCandidateGroup, 0)
	warnings := make([]string, 0)
	reasons := make([]CandidateReason, 0)
	globalSeen := make(map[string]*globalIndexCandidate)
	usedCandidateNames := make(map[relation.Key]map[string]bool)
	usedSuggestionDDLNames := make(map[relation.Key]map[string]bool)
	for _, input := range inputs {
		if ctx != nil && ctx.DBCtx != nil && ctx.DBCtx.Context != nil && ctx.DBCtx.Context.Err() != nil {
			break
		}
		origin, suggestion := &input.Origin, input.Suggestion
		group := globalCandidateGroup{IssueID: origin.issueID()}
		if suggestion == nil {
			continue
		}
		baseReason := candidateReasonForSuggestion(origin, suggestion)
		if origin.Kind == evaluationOriginOpportunity && origin.opportunityKind != OpportunityIndexDesign {
			baseReason.Code, baseReason.Disposition = "UNSUPPORTED_OPPORTUNITY_KIND", CandidateDispositionUnsupported
			setCandidateReasonMessage(ctx, &baseReason, OptCandidateUnsupportedSuggestionAction, nil)
			reasons = append(reasons, baseReason)
			continue
		}

		if len(suggestion.Actions) == 0 {
			continue
		}
		if suggestion.Table == "" {
			baseReason.Code = "SUGGESTION_INCOMPLETE"
			baseReason.Disposition = CandidateDispositionUnsupported
			setCandidateReasonMessage(ctx, &baseReason, OptCandidateSuggestionIncomplete, nil)
			reasons = append(reasons, baseReason)
			continue
		}
		hasIndexAction, hasHintAction, supported := globalSuggestionActionKinds(suggestion)
		if !supported || (!hasIndexAction && !hasHintAction) {
			if origin.isIndex() {
				baseReason.Code = "UNSUPPORTED_SUGGESTION_ACTION"
				baseReason.Disposition = CandidateDispositionUnsupported
				setCandidateReasonMessage(ctx, &baseReason, OptCandidateUnsupportedSuggestionAction, nil)
				reasons = append(reasons, baseReason)
			}
			continue
		}
		if origin.Kind == evaluationOriginOpportunity && !bindOpportunityOrigin(ctx, origin, suggestion) {
			baseReason.Code, baseReason.Disposition = "RELATION_UNRESOLVED", CandidateDispositionInsufficientEvidence
			baseReason.NextAction = "CHECK_RELATION_BINDING"
			setCandidateReasonMessage(ctx, &baseReason, OptCandidateRelationUnresolved, map[string]any{"Table": origin.Target.Relation.Table})
			reasons = append(reasons, baseReason)
			continue
		}
		relationKey, ok := ctx.relationKeyForName(suggestion.Database, suggestion.Table)
		if !ok {
			message := fmt.Sprintf("candidate %s skipped: relation %s.%s is unresolved or ambiguous", suggestion.ID, suggestion.Database, suggestion.Table)
			warnings = append(warnings, message)
			baseReason.Code = "RELATION_UNRESOLVED"
			baseReason.Disposition = CandidateDispositionInsufficientEvidence
			setCandidateReasonMessage(ctx, &baseReason, OptCandidateRelationUnresolved, map[string]any{"Table": suggestion.Table})
			baseReason.NextAction = "CHECK_RELATION_BINDING"
			reasons = append(reasons, baseReason)
			continue
		}
		tableL := relationKey.Table
		// A suggestion may combine a physical index addition and a hint
		// removal. Keep them together because the suggestion semantics are
		// "apply all actions" rather than independent alternatives.
		candidate := &globalIndexCandidate{
			Sources:      []CandidateSource{candidateSource(origin, suggestion)},
			SuggestionID: suggestion.ID, IssueID: origin.issueID(), Relation: relationKey,
			Database: relationKey.Database, Table: tableL, TableAlias: origin.Target.TableAlias, QueryBlockID: origin.Target.QueryBlockID,
		}
		candidate.TableAlias = candidate.Sources[0].TableAlias
		candidate.QueryBlockID = candidate.Sources[0].QueryBlockID
		if hasIndexAction {
			if !supportedPhysicalIndexSuggestion(suggestion) {
				baseReason.Code, baseReason.Disposition = "UNSUPPORTED_INDEX_DEFINITION", CandidateDispositionUnsupported
				setCandidateReasonMessage(ctx, &baseReason, OptCandidateUnsupportedSuggestionAction, nil)
				reasons = append(reasons, baseReason)
				continue
			}
			info := ctx.TableInfo(relationKey)
			if info == nil {
				message := fmt.Sprintf("candidate %s skipped: metadata for table %s is unavailable", suggestion.ID, suggestion.Table)
				warnings = append(warnings, message)
				baseReason.Code = "METADATA_UNAVAILABLE"
				baseReason.Disposition = CandidateDispositionInsufficientEvidence
				setCandidateReasonMessage(ctx, &baseReason, OptCandidateMetadataUnavailable, map[string]any{"Table": suggestion.Table})
				baseReason.NextAction = "CHECK_METADATA_PERMISSIONS"
				reasons = append(reasons, baseReason)
				continue
			}
			columns := normalizeColumns(suggestion.IndexColumns)
			// Skip redundant index candidates early; the global search should
			// spend its budget on designs that can actually change access paths.
			if len(columns) == 0 {
				baseReason.Code = "INDEX_COLUMNS_INVALID"
				baseReason.Disposition = CandidateDispositionUnsupported
				setCandidateReasonMessage(ctx, &baseReason, OptCandidateColumnsInvalid, nil)
				reasons = append(reasons, baseReason)
				continue
			}
			if existingIndex := existingCoveringIndex(info.GetVirtualIndexes(), columns); existingIndex != "" {
				baseReason.Code = "EXISTING_INDEX_COVERS"
				baseReason.Disposition = CandidateDispositionNoOpportunity
				baseReason.Columns = append([]string(nil), columns...)
				baseReason.ExistingIndex = existingIndex
				setCandidateReasonMessage(ctx, &baseReason, OptCandidateExistingIndexCovers, map[string]any{
					"Table": suggestion.Table, "Columns": strings.Join(columns, ", "),
				})
				reasons = append(reasons, baseReason)
				continue
			}
			index, err := ctx.DBCtx.BuildAnalysisVirtualIndex(info, suggestion.Table, columns, false)
			if err != nil {
				message := fmt.Sprintf("candidate %s skipped: %v", suggestion.ID, err)
				warnings = append(warnings, message)
				baseReason.Code = "VIRTUAL_INDEX_BUILD_FAILED"
				baseReason.Disposition = CandidateDispositionInternalFailure
				setCandidateReasonMessage(ctx, &baseReason, OptCandidateVirtualIndexBuildFailed, map[string]any{"Table": suggestion.Table})
				reasons = append(reasons, baseReason)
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
				message := fmt.Sprintf("candidate %s skipped: structured hint mutation is unavailable", suggestion.ID)
				warnings = append(warnings, message)
				baseReason.Code = "HINT_MUTATION_UNAVAILABLE"
				baseReason.Disposition = CandidateDispositionUnsupported
				setCandidateReasonMessage(ctx, &baseReason, OptCandidateHintMutationUnavailable, nil)
				reasons = append(reasons, baseReason)
				continue
			}
		}
		keyParts := []string{relationKey.Encode(), strings.Join(candidate.Columns, ",")}
		for _, change := range candidate.HintChanges {
			keyParts = append(keyParts, change.HintID+":"+string(change.Operation))
		}
		sort.Strings(keyParts[2:])
		key := strings.Join(keyParts, "|")
		if existing := globalSeen[key]; existing != nil {
			mergeCandidateSources(existing, candidate)
			baseReason.Code = "DEDUPLICATED_EQUIVALENT_CANDIDATE"
			baseReason.Disposition = CandidateDispositionFilteredByPolicy
			setCandidateReasonMessage(ctx, &baseReason, OptCandidateDeduplicatedEquivalent, nil)
			reasons = append(reasons, baseReason)
			continue
		}
		globalSeen[key] = candidate
		if candidate.Index != nil {
			used := usedCandidateNames[relationKey]
			if used == nil {
				used = existingTableIndexNames(ctx.TableInfo(relationKey))
				if used == nil {
					used = make(map[string]bool)
				}
				usedCandidateNames[relationKey] = used
			}
			finalName := disambiguateBoundedIndexName(candidate.Index.Name, used)
			if finalName != candidate.Index.Name {
				cloned := *candidate.Index
				cloned.Name = finalName
				candidate.Index = &cloned
			}
			used[strings.ToLower(finalName)] = true

			if suggestion.Index != nil && suggestion.Index.Name != "" {
				usedDDL := usedSuggestionDDLNames[relationKey]
				if usedDDL == nil {
					usedDDL = existingTableIndexNames(ctx.TableInfo(relationKey))
					if usedDDL == nil {
						usedDDL = make(map[string]bool)
					}
					usedSuggestionDDLNames[relationKey] = usedDDL
				}
				ddlName := disambiguateBoundedIndexName(suggestion.Index.Name, usedDDL)
				if ddlName != suggestion.Index.Name {
					syncSuggestionIndexName(ctx, suggestion, relationKey, ddlName)
				}
				usedDDL[strings.ToLower(ddlName)] = true
			}
		}
		group.Candidates = append(group.Candidates, candidate)
		if len(group.Candidates) > 0 {
			groups = append(groups, group)
		}
	}
	return groups, uniqueGlobalStrings(warnings), reasons
}

// disambiguateBoundedIndexName returns a case-insensitively unique MySQL index
// identifier (<= 64 bytes) against used without mutating used.
func disambiguateBoundedIndexName(baseName string, used map[string]bool) string {
	if len(baseName) > 64 {
		baseName = baseName[:64]
	}
	if !used[strings.ToLower(baseName)] {
		return baseName
	}
	for suffix := 2; ; suffix++ {
		tail := fmt.Sprintf("_%d", suffix)
		prefix := baseName
		if len(prefix)+len(tail) > 64 {
			prefix = prefix[:64-len(tail)]
		}
		alt := prefix + tail
		if !used[strings.ToLower(alt)] {
			return alt
		}
	}
}

// syncSuggestionIndexName keeps a suggestion's Index spec and CREATE INDEX DDL
// aligned with the disambiguated candidate index name so combined designs never
// emit duplicate or >64-character index identifiers.
func syncSuggestionIndexName(ctx *AnalyzeContext, suggestion *Suggestion, key relation.Key, indexName string) {
	if suggestion == nil || indexName == "" {
		return
	}
	if suggestion.Index != nil && suggestion.Index.Name == indexName {
		return
	}
	cols := sanitizeIndexColumns(suggestion.IndexColumns)
	if suggestion.Index != nil && len(suggestion.Index.KeyParts) > 0 {
		partCols := make([]string, 0, len(suggestion.Index.KeyParts))
		for _, kp := range suggestion.Index.KeyParts {
			if kp.Column != "" {
				partCols = append(partCols, kp.Column)
			}
		}
		if len(partCols) > 0 {
			cols = sanitizeIndexColumns(partCols)
		}
	}
	if suggestion.Index != nil {
		specCopy := *suggestion.Index
		specCopy.Name = indexName
		suggestion.Index = &specCopy
	}
	if len(cols) == 0 {
		return
	}
	identity := ctx.relationIdentity(key)
	if identity.DisplayTable == "" {
		identity.DisplayDatabase = suggestion.Database
		identity.DisplayTable = suggestion.Table
	}
	sqlText, err := renderCreateIndexSQL(identity, indexName, cols)
	if err != nil {
		return
	}
	tableLabel := identity.DisplayTable
	if identity.DisplayDatabase != "" {
		tableLabel = identity.DisplayDatabase + "." + identity.DisplayTable
	}
	actionArgs := map[string]any{"IndexName": indexName, "Table": tableLabel}
	for _, action := range suggestion.Actions {
		if action == nil || (action.Type != SugCreateIndex && action.Type != SugCoveringIndex) {
			continue
		}
		action.SQL = sqlText
		if ctx != nil {
			action.Message = ctx.Localize(OptSugCreateIndexActionMessage, actionArgs)
			action.MessageRef = NewMessageRef(OptSugCreateIndexActionMessage, actionArgs)
		}
	}
}

func candidateReasonForSuggestion(origin *evaluationOrigin, suggestion *Suggestion) CandidateReason {
	reason := CandidateReason{Stage: "GLOBAL_COLLECTION"}
	if origin != nil {
		reason.Rule = origin.Rule
		reason.Database = origin.Target.Relation.Database
		reason.Table = origin.Target.Relation.Table
		reason.TableAlias = origin.Target.TableAlias
		reason.QueryBlockID = origin.Target.QueryBlockID
		reason.Clause = origin.Target.Clause
		if origin.diagnosis != nil {
			reason.Columns = append([]string(nil), origin.diagnosis.Columns...)
		}
	}
	if suggestion != nil {
		reason.SuggestionID = suggestion.ID
		if suggestion.Database != "" {
			reason.Database = suggestion.Database
		}
		if suggestion.Table != "" {
			reason.Table = suggestion.Table
		}
		if len(suggestion.IndexColumns) > 0 {
			reason.Columns = append([]string(nil), suggestion.IndexColumns...)
		}
	}
	return reason
}

func setCandidateReasonMessage(ctx *AnalyzeContext, reason *CandidateReason, message *i18n.Message, args map[string]any) {
	if reason == nil || message == nil {
		return
	}
	reason.MessageRef = NewMessageRef(message, args)
	if ctx != nil {
		reason.Message = ctx.Localize(message, args)
	} else {
		reason.Message = sqli18n.Localize("en", message, args)
	}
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

// existingKeyPartMatchesFullWidthAscending reports whether a catalog key part
// is equivalent to a proposed full-width ascending B-tree key part.
// Observed non-BTREE methods, functional expressions, prefix-only keys, and
// descending parts are not equivalent to a full-width ascending B-tree key.
func existingKeyPartMatchesFullWidthAscending(part db.IndexPartOrder) bool {
	return !part.Unordered && !part.Expression && !(part.WidthKnown && !part.FullWidth) && part.Direction != "DESC"
}

// existingMatchingIndex returns the name of an existing catalog index whose
// leading key parts match columns as full-width ascending B-tree key parts.
// When exactLength is true, only exact key-count duplicates match; otherwise
// any existing index whose leftmost prefix matches columns is returned.
func existingMatchingIndex(indexes []*db.VirtualIndex, columns []string, exactLength bool) string {
	for _, index := range indexes {
		if index == nil {
			continue
		}
		if exactLength {
			if len(index.ColumnsL) != len(columns) {
				continue
			}
		} else if len(index.ColumnsL) < len(columns) {
			continue
		}
		covered := true
		for i, column := range columns {
			if !strings.EqualFold(index.ColumnsL[i], column) || !existingKeyPartMatchesFullWidthAscending(index.PartOrder(i)) {
				covered = false
				break
			}
		}
		if covered {
			return index.Name
		}
	}
	return ""
}

// existingCoveringIndex rejects exact key duplicates, not narrower designs.
// A wider prefix match does not establish equal read or maintenance cost.
func existingCoveringIndex(indexes []*db.VirtualIndex, columns []string) string {
	return existingMatchingIndex(indexes, columns, true)
}

// searchBestGlobalDesign evaluates candidate groups against the baseline and
// returns the cheapest internal plan found within configured search limits.
func searchBestGlobalDesign(ctx context.Context, backend cost.WhatIfBackend, query *cost.LogicalQuery,
	baseline *cost.PhysicalDesign, constraints *cost.PlanConstraints, groups []globalCandidateGroup,
	config *OptimizationConfig, before *cost.QueryPlanEstimate) globalSearchResult {
	return runBoundedGlobalSearch(ctx, backend, query, baseline, constraints, groups, config, before)
}

func recordGlobalCandidateSearchEvaluations(result *globalSearchResult, candidates []*globalIndexCandidate,
	plan *cost.QueryPlanEstimate, valid bool, designFingerprint string, constraintFingerprint ...string) {
	if result == nil {
		return
	}
	for _, candidate := range candidates {
		if candidate == nil {
			continue
		}
		evaluation := globalCandidateSearchEvaluation{
			Candidate:         candidate,
			Candidates:        append([]*globalIndexCandidate(nil), candidates...),
			DesignFingerprint: designFingerprint,
			Plan:              plan,
			Valid:             valid,
			Used:              valid && globalCandidateUsedByPlan(candidate, plan),
		}
		if len(constraintFingerprint) > 0 {
			evaluation.ConstraintFingerprint = constraintFingerprint[0]
		}
		index := -1
		for i := range result.CandidateEvaluations {
			if result.CandidateEvaluations[i].Candidate == candidate {
				index = i
				break
			}
		}
		if plan != nil {
			evaluation.Snapshot = modelPlanEstimateFromPlan(plan)
			compact := *plan
			compact.Root = nil
			evaluation.Plan = &compact
		}
		if index < 0 {
			result.CandidateEvaluations = append(result.CandidateEvaluations, evaluation)
			index = len(result.CandidateEvaluations) - 1
		}
		current := result.CandidateEvaluations[index]
		independent, bestUsed := current.Independent, current.BestUsed
		if len(candidates) == 1 {
			copy := evaluation
			independent = &copy
		}
		if evaluation.Used && (bestUsed == nil || evaluation.Plan.TotalCost < bestUsed.Plan.TotalCost) {
			copy := evaluation
			bestUsed = &copy
		}
		if independent != nil {
			current = *independent
		} else if bestUsed != nil {
			current = *bestUsed
		} else if !current.Valid && evaluation.Valid {
			current = evaluation
		}
		current.Independent, current.BestUsed = independent, bestUsed
		result.CandidateEvaluations[index] = current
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
		if globalIndexMatches(candidate, index) {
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
	result.BestDesign = append([]*globalIndexCandidate(nil), result.Selected...)
	selected := make([]*globalIndexCandidate, 0, len(result.Selected))
	for _, candidate := range result.Selected {
		if globalCandidateUsedByPlan(candidate, result.BestPlan) {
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
	if plan != nil && valid {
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
	selectedIDs := make([]string, 0, len(result.BestDesign))
	for _, candidate := range result.BestDesign {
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
			} else if result.BestPlan != nil && trace.TotalCost+1e-9 < result.BestPlan.TotalCost {
				if result.SearchSummary.Truncated {
					reason = "search_budget_exhausted"
				} else {
					reason = "marginal_gain_below_threshold"
				}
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
		if candidate.Index != nil && globalCandidateUsedByPlan(candidate, afterModel) {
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
		appliedDesign:                  recordEvaluatedDesign(evaluatedDesign),
		Status:                         status,
		Scope:                          ScopeWholeQuery,
		Confidence:                     confidence,
		Model:                          internalCostModelIdentity(ctx),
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
		searchEvaluation = decisionSearchEvaluation(searchEvaluation)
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
		combination := len(searchEvaluation.Candidates) > 1
		switch {
		case !validCandidateSearchEvaluation(searchEvaluation):
			rejection.Code = WhatIfRejectionEvaluationFailed
			rejection.Reason, rejection.ReasonRef = candidateEvaluationFailureReason(ctx, searchEvaluation.Plan)
			result = append(result, rejection)
			continue
		case lowImprovement && evaluatedSet[candidate]:
			rejection.Code = WhatIfRejectionBelowRecommendationThreshold
			message = OptWhatIfBelowRecommendationThresholdReason
			if len(evaluatedDesign) > 1 {
				message = OptWhatIfCombinationBelowThresholdReason
			}
			messageArgs = map[string]any{
				"ImprovementPercent": formatWhatIfPercent(improvementPercent(beforeModel.TotalCost, afterModel.TotalCost)),
				"ThresholdPercent":   formatWhatIfPercent(recommendationThreshold),
			}
		case !searchEvaluation.Used:
			rejection.Code = WhatIfRejectionCandidateIndexNotUsed
			message = OptWhatIfCandidateIndexNotUsedReason
			if combination {
				message = OptWhatIfCandidateUnusedInCombinationReason
			} else if args, samePlan, ok := candidateIndexNotUsedEvidence(beforeModel, searchEvaluation.Plan); ok {
				if samePlan {
					message = OptWhatIfCandidateIndexNotUsedSamePlanReason
				} else {
					message = OptWhatIfCandidateIndexNotUsedDifferentPlanReason
				}
				messageArgs = args
			}
		case searchEvaluation.Independent != nil && validCandidateSearchEvaluation(*searchEvaluation.Independent) && beforeModel != nil && searchEvaluation.Used && searchEvaluation.Plan.TotalCost+1e-9 < beforeModel.TotalCost:
			if improvementPercent(beforeModel.TotalCost, searchEvaluation.Plan.TotalCost) < recommendationThreshold {
				rejection.Code = WhatIfRejectionBelowRecommendationThreshold
				message = OptWhatIfBelowRecommendationThresholdReason
				messageArgs = map[string]any{"ImprovementPercent": formatWhatIfPercent(improvementPercent(beforeModel.TotalCost, searchEvaluation.Plan.TotalCost)), "ThresholdPercent": formatWhatIfPercent(recommendationThreshold)}
			} else if afterModel != nil && afterModel.TotalCost+1e-9 < searchEvaluation.Plan.TotalCost {
				rejection.Code = WhatIfRejectionSuperseded
				message = OptCandidateSuperseded
			} else {
				rejection.Code = WhatIfRejectionCandidateNotSelected
				message = OptWhatIfCandidateNotSelectedReason
			}
		case combination || (beforeModel != nil && searchEvaluation.Plan.TotalCost < beforeModel.TotalCost):
			rejection.Code = WhatIfRejectionCandidateNotSelected
			message = OptWhatIfCandidateNotSelectedReason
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

// candidateIndexNotUsedEvidence builds the plan and cost evidence shown when a
// candidate index was evaluated but the retained plan did not use it. It
// returns false when either plan is missing or the baseline plan digest is
// unavailable, in which case callers should keep the generic explanation.
func candidateIndexNotUsedEvidence(beforeModel, candidatePlan *cost.QueryPlanEstimate) (map[string]any, bool, bool) {
	if beforeModel == nil || candidatePlan == nil || beforeModel.TotalCost <= 0 {
		return nil, false, false
	}
	if beforeModel.PlanDigest == "" || candidatePlan.PlanDigest == "" {
		return nil, false, false
	}
	return map[string]any{
		"PlanDigest":    candidatePlan.PlanDigest,
		"BaselineCost":  formatWhatIfCost(beforeModel.TotalCost),
		"CandidateCost": formatWhatIfCost(candidatePlan.TotalCost),
		"CostRatio":     formatWhatIfCost(candidatePlan.TotalCost / beforeModel.TotalCost),
		"RowsExamined":  candidatePlan.RowsExamined,
	}, beforeModel.PlanDigest == candidatePlan.PlanDigest, true
}

// validCandidateSearchEvaluation guards diagnostic claims, not search admission.
func validCandidateSearchEvaluation(evaluation globalCandidateSearchEvaluation) bool {
	plan := evaluation.Plan
	return evaluation.Valid && plan != nil && plan.Valid &&
		!math.IsNaN(plan.TotalCost) && !math.IsInf(plan.TotalCost, 0) && plan.TotalCost >= 0 &&
		plan.OutputRows >= 0 && plan.RowsExamined >= 0 &&
		!math.IsNaN(plan.StartupCost) && !math.IsInf(plan.StartupCost, 0) && plan.StartupCost >= 0 && plan.StartupCost <= plan.TotalCost
}

func candidateEvaluationFailureReason(ctx *AnalyzeContext, plan *cost.QueryPlanEstimate) (string, *MessageRef) {
	if plan != nil && len(plan.Unsupported) > 0 {
		return localized(ctx, OptWhatIfCandidateEvaluationUnsupportedReason, map[string]any{"Reason": strings.Join(plan.Unsupported, "; ")})
	}
	return localized(ctx, OptWhatIfCandidateEvaluationFailedReason, nil)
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

// formatWhatIfCost keeps the full decimal cost used in planner diagnostics
// instead of rounding it to the six significant digits used for percentages.
func formatWhatIfCost(value float64) string {
	return fmt.Sprintf("%.10g", value)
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
		StatsSources:     collectGlobalStatsTrace(ctx.DBCtx, ctx.EnsureTableInfos()),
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
func collectGlobalStatsTrace(dbCtx *db.DBContext, tableInfos map[relation.Key]*db.TableInfo) []StatsTrace {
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
			trace.Version = cost.AnalysisTableStatsVersion(dbCtx, map[relation.Key]*db.TableInfo{key: info})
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
				if (access.Table == "" || strings.EqualFold(index.Table, access.Table)) && (access.Database == "" || index.Relation.Database == "" || index.Relation.Database == access.Database) {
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
		Model:       internalCostModelIdentity(ctx),
		Alignment:   BaselineAlignment{Attempted: false, Matched: false, Reasons: reasons},
		Warnings:    uniqueGlobalStrings(warnings),
		Unsupported: uniqueGlobalStrings(unsupported),
	}
	if ctx != nil && ctx.OptimizationConfig != nil && ctx.OptimizationConfig.EnableOptimizationTrace {
		evaluation.Trace = &OptimizationTrace{
			StatsSources: collectGlobalStatsTrace(ctx.DBCtx, ctx.EnsureTableInfos()),
			Validation: ValidationTrace{
				Attempted: false, Matched: false, Reasons: reasons,
			},
		}
	}
	return evaluation
}

func finalizeCandidateOutcome(ctx *AnalyzeContext, inputs []evaluationInput, evaluation *WhatIfEvaluation,
	state candidateOutcomeState) *WhatIfEvaluation {
	if evaluation == nil {
		return nil
	}
	attachWhatIfDiagnosticRefs(ctx, evaluation)
	evaluation.CandidateOutcome = buildCandidateOutcome(ctx, inputs, evaluation, state)
	evaluation.opportunityUses = recordOpportunityUses(ctx, inputs, state)
	return evaluation
}

func buildCandidateOutcome(ctx *AnalyzeContext, inputs []evaluationInput, evaluation *WhatIfEvaluation,
	state candidateOutcomeState) *CandidateOutcome {
	reasons := append([]CandidateReason(nil), state.CollectedReasons...)
	if ctx != nil {
		reasons = append(reasons, ctx.CandidateReasons...)
	}
	seenDiagnoses := map[*Issue]bool{}
	for _, input := range inputs {
		issue := input.Origin.diagnosis
		if issue == nil || seenDiagnoses[issue] || !candidateIssueHasOpportunity(issue) {
			continue
		}
		seenDiagnoses[issue] = true
		hasCandidate := false
		for _, suggestion := range issue.Suggestions {
			hasIndex, hasHint, supported := globalSuggestionActionKinds(suggestion)
			if supported && (hasIndex || hasHint) {
				hasCandidate = true
				break
			}
		}
		if !hasCandidate {
			if reason := candidateReasonFromIssue(ctx, issue); reason.Code != "" {
				reasons = append(reasons, reason)
			}
		}
	}
	if len(reasons) == 0 && evaluation.Status == StatusNotEvaluableNoCandidate {
		reason := CandidateReason{
			Code: "NO_INDEXABLE_CANDIDATE", Stage: "ELIGIBILITY",
			Disposition: CandidateDispositionNoOpportunity, Rule: "table_index",
		}
		setCandidateReasonMessage(ctx, &reason, OptCandidateNoIndexable, nil)
		if ctx != nil && !ctx.IsEnabled("table_index") {
			reason.Code = "RULE_NOT_ENABLED"
			reason.Disposition = CandidateDispositionUnsupported
			setCandidateReasonMessage(ctx, &reason, OptCandidateRuleNotEnabled, nil)
			reason.NextAction = "ENABLE_TABLE_INDEX_RULE"
		}
		reasons = append(reasons, reason)
	}
	if len(reasons) == 0 && strings.HasPrefix(string(evaluation.Status), "NOT_EVALUABLE_") {
		reason := CandidateReason{Stage: "DISCOVERY", Disposition: CandidateDispositionInsufficientEvidence}
		switch evaluation.Status {
		case StatusNotEvaluableRelationAmbiguous:
			reason.Code = "RELATION_UNRESOLVED"
			reason.NextAction = "CHECK_RELATION_BINDING"
		case StatusNotEvaluableUnsupported:
			reason.Code = "UNSUPPORTED_SQL"
			reason.Disposition = CandidateDispositionUnsupported
			reason.NextAction = "REVIEW_UNSUPPORTED_SQL_FEATURE"
		default:
			reason.Code = "WHAT_IF_EVIDENCE_UNAVAILABLE"
			reason.NextAction = "CHECK_METADATA_AND_STATISTICS"
		}
		if len(evaluation.Unsupported) > 0 {
			reason.Message = evaluation.Unsupported[0]
			if len(evaluation.UnsupportedRefs) > 0 {
				reason.MessageRef = evaluation.UnsupportedRefs[0]
			}
		} else if len(evaluation.Warnings) > 0 {
			reason.Message = evaluation.Warnings[0]
			if len(evaluation.WarningRefs) > 0 {
				reason.MessageRef = evaluation.WarningRefs[0]
			}
		}
		reasons = append(reasons, reason)
	}
	reasons = canonicalCandidateReasons(reasons)
	relations := buildCandidateRelationEvidence(ctx, reasons)
	sharedEvidence := newScenarioEvidenceContext(ctx)
	candidates := buildCandidateDecisionRecordsWithContext(ctx, inputs, evaluation, state, reasons, sharedEvidence)
	counts := buildCandidateCounts(ctx, inputs, candidates, relations)
	decision, primary, summaryCode := candidateOutcomeSummary(evaluation.Status, reasons, candidates)
	searchSummary := CandidateSearchSummary{Strategy: CandidateSearchNotStarted}
	searchSummary.CandidateLimit, searchSummary.DesignLimit = candidateSearchLimits(ctx)
	if state.Search != nil {
		searchSummary = state.Search.SearchSummary
	}
	if len(state.Recommended) == 0 && state.Search != nil {
		if state.Search.SearchSummary.Truncated {
			decision, primary, summaryCode = CandidateDecisionNotRecommended, CandidateDispositionInsufficientEvidence, "SEARCH_INCOMPLETE"
		} else if evaluation.Status == StatusEvaluatedImproved {
			decision, primary, summaryCode = CandidateDecisionNotRecommended, CandidateDispositionInsufficientEvidence, "COMBINATION_REQUIRES_REVIEW"
		}
	}
	var selectedScenario *CandidateScenario
	if state.Search != nil && state.Search.SearchSummary.DesignsEvaluated > 0 {
		selectedScenario = scenarioEvidenceWithContext(ctx, &globalCandidateSearchEvaluation{Candidates: state.Search.BestDesign, Plan: state.Search.BestPlan, Snapshot: modelPlanEstimateFromPlan(state.Search.BestPlan), Valid: state.Search.Valid, DesignFingerprint: state.Search.SelectedFingerprint, ConstraintFingerprint: state.Search.SelectedConstraints}, sharedEvidence)
	}
	return &CandidateOutcome{
		Decision: decision, PrimaryDisposition: primary, SummaryCode: summaryCode, SelectedDesign: selectedScenario,
		RecommendationThresholdPercent: candidateRecommendationThreshold(ctx), Counts: counts,
		Search: searchSummary, Candidates: candidates, Reasons: reasons, Relations: relations,
	}
}

func candidateRecommendationThreshold(ctx *AnalyzeContext) float64 {
	if ctx == nil || ctx.OptimizationConfig == nil {
		return 0
	}
	return ctx.OptimizationConfig.MinImprovementPercent
}

func candidateIssueHasOpportunity(issue *Issue) bool {
	if issue == nil {
		return false
	}
	if issue.Category == IssueCategoryIndex {
		return true
	}
	for _, suggestion := range issue.Suggestions {
		hasIndex, hasHint, supported := globalSuggestionActionKinds(suggestion)
		if supported && (hasIndex || hasHint) {
			return true
		}
	}
	return false
}

func candidateSearchLimits(ctx *AnalyzeContext) (int, int) {
	candidateLimit, designLimit := 8, 4096
	if ctx == nil || ctx.OptimizationConfig == nil {
		return candidateLimit, designLimit
	}
	if ctx.OptimizationConfig.MaxGlobalCandidates > 0 {
		candidateLimit = ctx.OptimizationConfig.MaxGlobalCandidates
	}
	if ctx.OptimizationConfig.MaxGlobalDesigns > 0 {
		designLimit = ctx.OptimizationConfig.MaxGlobalDesigns
	}
	return candidateLimit, designLimit
}

func buildCandidateCounts(ctx *AnalyzeContext, inputs []evaluationInput, candidates []CandidateDecisionRecord,
	relations []CandidateRelationEvidence) CandidateCounts {
	counts := CandidateCounts{RelationsExamined: len(relations)}
	if ctx != nil {
		counts.OpportunitiesFound = ctx.CandidateFunnel.OpportunitiesFound
		counts.CandidatesGenerated = ctx.CandidateFunnel.CandidatesGenerated
	}
	origins := map[string]bool{}
	for _, input := range inputs {
		if input.Origin.isIndex() || (input.Origin.diagnosis != nil && candidateIssueHasOpportunity(input.Origin.diagnosis)) {
			origins[string(input.Origin.Kind)+":"+input.Origin.ID] = true
		}
	}
	if len(origins) > counts.OpportunitiesFound {
		counts.OpportunitiesFound = len(origins)
	}
	generated := 0
	for _, candidate := range candidates {
		if candidateStageRank(candidate.StageReached) >= candidateStageRank(CandidateStageGeneration) {
			generated++
		}
		if candidate.Submitted {
			counts.CandidatesSubmitted++
		}
		if candidate.Evaluated {
			counts.CandidatesEvaluated++
		}
		if candidate.Used {
			counts.CandidatesUsed++
		}
		if candidate.Selected {
			counts.CandidatesSelected++
		}
		if candidate.Recommended {
			counts.CandidatesRecommended++
		}
	}
	if generated > counts.CandidatesGenerated {
		counts.CandidatesGenerated = generated
	}
	return counts
}

func candidateOutcomeSummary(status WhatIfStatus, reasons []CandidateReason, candidates []CandidateDecisionRecord) (CandidateDecision, CandidateDisposition, string) {
	switch status {
	case StatusEvaluatedImproved:
		return CandidateDecisionRecommended, CandidateDispositionActionable, "CANDIDATES_RECOMMENDED"
	case StatusEvaluatedLowImprovement:
		return CandidateDecisionNotRecommended, CandidateDispositionEvaluatedNotActionable, "CANDIDATES_BELOW_THRESHOLD"
	case StatusEvaluatedBaselineBest:
		return CandidateDecisionNotRecommended, CandidateDispositionEvaluatedNotActionable, "BASELINE_PLAN_RETAINED"
	case StatusEvaluatedNoChange:
		return CandidateDecisionNotRecommended, CandidateDispositionEvaluatedNotActionable, "CANDIDATES_NO_MATERIAL_CHANGE"
	}
	dispositions := append([]CandidateReason(nil), reasons...)
	for _, candidate := range candidates {
		dispositions = append(dispositions, CandidateReason{Disposition: candidate.Disposition})
	}
	primary := candidatePrimaryDisposition(dispositions)
	if len(dispositions) == 0 {
		switch status {
		case StatusNotEvaluableUnsupported:
			primary = CandidateDispositionUnsupported
		case StatusNotEvaluableRelationAmbiguous, StatusNotEvaluableStats:
			primary = CandidateDispositionInsufficientEvidence
		}
	}
	return CandidateDecisionNotEvaluable, primary, candidateSummaryCode(primary)
}

func candidateStageRank(stage CandidateStage) int {
	switch stage {
	case CandidateStageRecommendation:
		return 6
	case CandidateStageSelection:
		return 5
	case CandidateStageEvaluation:
		return 4
	case CandidateStageCollection:
		return 3
	case CandidateStageGeneration:
		return 2
	default:
		return 1
	}
}

func buildCandidateDecisionRecords(ctx *AnalyzeContext, inputs []evaluationInput, evaluation *WhatIfEvaluation,
	state candidateOutcomeState, reasons []CandidateReason) []CandidateDecisionRecord {
	return buildCandidateDecisionRecordsWithContext(ctx, inputs, evaluation, state, reasons, newScenarioEvidenceContext(ctx))
}

func buildCandidateDecisionRecordsWithContext(ctx *AnalyzeContext, inputs []evaluationInput, evaluation *WhatIfEvaluation,
	state candidateOutcomeState, reasons []CandidateReason, sharedEvidence *scenarioEvidenceContext) []CandidateDecisionRecord {
	records := make(map[string]*CandidateDecisionRecord)
	aliases := mergedCandidateAliases(state.Groups)
	originsBySuggestion := make(map[string]*evaluationOrigin)
	for _, input := range inputs {
		origin, suggestion := &input.Origin, input.Suggestion
		if suggestion != nil {
			originsBySuggestion[suggestion.ID] = origin
		}
		if suggestion == nil || len(suggestion.Actions) == 0 {
			continue
		}
		id := candidateIDForSuggestion(origin, suggestion)
		if aliases[id] != "" {
			continue
		}
		if _, exists := records[id]; exists {
			continue
		}
		columns := append([]string(nil), suggestion.IndexColumns...)
		if len(columns) == 0 && suggestion.Index != nil {
			for _, part := range suggestion.Index.KeyParts {
				if part.Column != "" {
					columns = append(columns, part.Column)
				}
			}
		}
		records[id] = &CandidateDecisionRecord{
			CandidateID: id, SuggestionID: suggestion.ID, IssueID: origin.issueID(), Rule: origin.Rule,
			Kind: candidateKindForSuggestion(suggestion), Database: firstNonEmptyGlobal(suggestion.Database, origin.Target.Relation.Database),
			Table: firstNonEmptyGlobal(suggestion.Table, origin.Target.Relation.Table), TableAlias: origin.Target.TableAlias,
			QueryBlockID: origin.Target.QueryBlockID, Clause: origin.Target.Clause, Columns: normalizeColumns(columns),
			StageReached: CandidateStageGeneration, Disposition: CandidateDispositionActionable,
			DecisionCode: "CANDIDATE_GENERATED", Evidence: cloneWhatIfIndexEvidence(suggestion.Evidence),
		}
		if origin.Kind == evaluationOriginOpportunity {
			records[id].Sources = []CandidateSource{candidateSource(origin, suggestion)}
		}

	}

	for _, group := range state.Groups {
		for _, candidate := range group.Candidates {
			if candidate == nil {
				continue
			}
			record := ensureCandidateRecord(records, candidate, originsBySuggestion[candidate.SuggestionID])
			record.Submitted = true
			record.StageReached = CandidateStageCollection
			record.Disposition = CandidateDispositionActionable
			record.DecisionCode = "CANDIDATE_SUBMITTED"
			populateCandidateRecordMutation(record, candidate)
		}
	}

	for _, reason := range reasons {
		if aliases[reason.SuggestionID] != "" || reason.Code == "DEDUPLICATED_EQUIVALENT_CANDIDATE" {
			continue
		}
		record := candidateRecordForReason(records, reason)
		if record == nil {
			continue
		}
		stage := candidateStageForReason(reason)
		if candidateStageRank(stage) < candidateStageRank(record.StageReached) {
			continue
		}
		record.StageReached = stage
		record.Disposition = reason.Disposition
		record.DecisionCode = reason.Code
		record.Reason = reason.Message
		record.ReasonRef = reason.MessageRef
		record.NextAction = reason.NextAction
	}

	if state.Search != nil {
		for _, searchEvaluation := range state.Search.CandidateEvaluations {
			searchEvaluation = decisionSearchEvaluation(searchEvaluation)
			candidate := searchEvaluation.Candidate
			if candidate == nil {
				continue
			}
			record := ensureCandidateRecord(records, candidate, originsBySuggestion[candidate.SuggestionID])
			record.Submitted = true
			record.Evaluated = true
			record.Valid = validCandidateSearchEvaluation(searchEvaluation)
			record.Used = record.Valid && searchEvaluation.Used
			record.StageReached = CandidateStageEvaluation
			record.Evaluation = candidateEvaluationSummary(evaluation, searchEvaluation)
			record.IndependentEvaluation = scenarioEvidenceWithContext(ctx, searchEvaluation.Independent, sharedEvidence)
			if searchEvaluation.BestUsed != nil {
				record.BestUsedEvaluation = scenarioEvidenceWithContext(ctx, searchEvaluation.BestUsed, sharedEvidence)
			}
			switch {
			case !record.Valid:
				record.Disposition = CandidateDispositionInternalFailure
				record.DecisionCode = "EVALUATION_FAILED"
				record.Reason, record.ReasonRef = candidateEvaluationFailureReason(ctx, searchEvaluation.Plan)
			case !searchEvaluation.Used:
				record.Disposition = CandidateDispositionEvaluatedNotActionable
				record.DecisionCode = string(WhatIfRejectionCandidateIndexNotUsed)
			default:
				record.Disposition = CandidateDispositionActionable
				record.DecisionCode = "CANDIDATE_EVALUATED"
			}
		}
		for _, candidate := range state.Search.Selected {
			if candidate == nil {
				continue
			}
			record := ensureCandidateRecord(records, candidate, originsBySuggestion[candidate.SuggestionID])
			record.Selected = true
			chosen := globalCandidateSearchEvaluation{Candidate: candidate, Candidates: state.Search.BestDesign, Plan: state.Search.BestPlan, Valid: state.Search.Valid, Used: globalCandidateUsedByPlan(candidate, state.Search.BestPlan), DesignFingerprint: state.Search.SelectedFingerprint}
			record.Valid = validCandidateSearchEvaluation(chosen)
			record.Used = chosen.Used
			record.Evaluation = candidateEvaluationSummary(evaluation, chosen)
			record.StageReached = CandidateStageSelection
			record.Disposition = CandidateDispositionActionable
			record.DecisionCode = "CANDIDATE_SELECTED"
		}
	}

	recommended := make(map[string]bool, len(state.Recommended))
	for _, candidate := range state.Recommended {
		if candidate != nil {
			recommended[candidateIDForGlobal(candidate)] = true
		}
	}
	rejections := make(map[string]WhatIfSuggestionRejection, len(evaluation.RejectedSuggestions))
	for _, rejection := range evaluation.RejectedSuggestions {
		rejections[rejection.SuggestionID] = rejection
	}
	for id, record := range records {
		if recommended[id] || (record.SuggestionID != "" && recommended[record.SuggestionID]) {
			record.Selected = true
			record.Recommended = true
			record.StageReached = CandidateStageRecommendation
			record.Disposition = CandidateDispositionActionable
			record.DecisionCode = "RECOMMENDED_ABOVE_THRESHOLD"
			record.Reason, record.ReasonRef = localized(ctx, OptWhatIfRecommendedReason, map[string]any{
				"ImprovementPercent": formatWhatIfPercent(improvementPercent(evaluation.Baseline.TotalCost, evaluation.Candidate.TotalCost)),
				"ThresholdPercent":   formatWhatIfPercent(candidateRecommendationThreshold(ctx)),
			})
			continue
		}
		if rejection, ok := rejections[record.SuggestionID]; ok {
			record.StageReached = CandidateStageRecommendation
			record.Disposition = CandidateDispositionEvaluatedNotActionable
			record.DecisionCode = string(rejection.Code)
			if rejection.Code == WhatIfRejectionEvaluationFailed {
				record.Disposition = CandidateDispositionInternalFailure
				record.StageReached = CandidateStageEvaluation
			}
			record.Reason = rejection.Reason
			record.ReasonRef = rejection.ReasonRef
			if record.Evidence == nil {
				record.Evidence = cloneWhatIfIndexEvidence(rejection.Evidence)
			}
			continue
		}

		if record.Submitted && !record.Evaluated {
			record.IndependentEvaluation = scenarioEvidenceWithContext(ctx, nil, sharedEvidence)
			record.DecisionCode = "SEARCH_INCOMPLETE"
			record.Disposition = CandidateDispositionInsufficientEvidence
			record.Reason, record.ReasonRef = localized(ctx, OptCandidateSearchIncomplete, nil)
		}
		if record.Submitted && !record.Evaluated && strings.HasPrefix(string(evaluation.Status), "NOT_EVALUABLE_") {
			if evaluation.Status == StatusNotEvaluableUnsupported {
				record.Disposition = CandidateDispositionUnsupported
			} else {
				record.Disposition = CandidateDispositionInsufficientEvidence
			}
			record.DecisionCode = string(evaluation.Status)
			record.Reason, record.ReasonRef = candidateEvaluationFailureReason(ctx, &cost.QueryPlanEstimate{Unsupported: evaluation.Unsupported})
		}
	}

	result := make([]CandidateDecisionRecord, 0, len(records))
	for _, record := range records {
		result = append(result, *record)
	}
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].CandidateID != result[j].CandidateID {
			return result[i].CandidateID < result[j].CandidateID
		}
		return result[i].DecisionCode < result[j].DecisionCode
	})
	return result
}

func candidateIDForSuggestion(origin *evaluationOrigin, suggestion *Suggestion) string {
	if suggestion != nil && strings.TrimSpace(suggestion.ID) != "" {
		return suggestion.ID
	}
	parts := []string{"candidate"}
	if origin != nil {
		parts = append(parts, origin.issueID(), origin.Target.Relation.Database, origin.Target.Relation.Table, origin.Target.Clause)
	}
	if suggestion != nil {
		parts = append(parts, suggestion.Database, suggestion.Table, strings.Join(normalizeColumns(suggestion.IndexColumns), ","))
	}
	return strings.ToLower(strings.Join(parts, "|"))
}

func candidateIDForGlobal(candidate *globalIndexCandidate) string {
	if candidate == nil {
		return ""
	}
	if candidate.SuggestionID != "" {
		return candidate.SuggestionID
	}
	return strings.ToLower(strings.Join([]string{
		"candidate", candidate.IssueID, candidate.Relation.Encode(), strings.Join(candidate.Columns, ","),
	}, "|"))
}

func candidateKindForSuggestion(suggestion *Suggestion) CandidateKind {
	hasIndex, hasHint, _ := globalSuggestionActionKinds(suggestion)
	switch {
	case hasIndex && hasHint:
		return CandidateKindIndexAndHint
	case hasIndex:
		return CandidateKindIndex
	case hasHint:
		return CandidateKindHint
	default:
		return CandidateKindUnknown
	}
}

func ensureCandidateRecord(records map[string]*CandidateDecisionRecord, candidate *globalIndexCandidate,
	origin *evaluationOrigin) *CandidateDecisionRecord {
	id := candidateIDForGlobal(candidate)
	if record := records[id]; record != nil {
		return record
	}
	record := &CandidateDecisionRecord{
		CandidateID: id, SuggestionID: candidate.SuggestionID, IssueID: candidate.IssueID,
		Kind: CandidateKindUnknown, Database: candidate.Database, Table: candidate.Table,
		Columns: append([]string(nil), candidate.Columns...), StageReached: CandidateStageGeneration,
		Disposition: CandidateDispositionActionable, DecisionCode: "CANDIDATE_GENERATED",
	}
	if origin != nil {
		record.Rule = origin.Rule
		record.TableAlias = origin.Target.TableAlias
		record.QueryBlockID = origin.Target.QueryBlockID
		record.Clause = origin.Target.Clause
	}
	populateCandidateRecordMutation(record, candidate)
	records[id] = record
	return record
}

func populateCandidateRecordMutation(record *CandidateDecisionRecord, candidate *globalIndexCandidate) {
	if record == nil || candidate == nil {
		return
	}
	if len(candidate.Sources) > 1 || (len(candidate.Sources) == 1 && candidate.Sources[0].OpportunityID != "") {
		record.Sources = cloneCandidateSources(candidate.Sources)
	}
	record.Database = firstNonEmptyGlobal(record.Database, candidate.Database)
	record.Table = firstNonEmptyGlobal(record.Table, candidate.Table)
	record.TableAlias = firstNonEmptyGlobal(record.TableAlias, candidate.TableAlias)
	if record.QueryBlockID == 0 {
		record.QueryBlockID = candidate.QueryBlockID
	}
	if len(record.Columns) == 0 {
		record.Columns = append([]string(nil), candidate.Columns...)
	}
	hasIndex, hasHint := candidate.Index != nil, len(candidate.HintChanges) > 0
	switch {
	case hasIndex && hasHint:
		record.Kind = CandidateKindIndexAndHint
	case hasIndex:
		record.Kind = CandidateKindIndex
	case hasHint:
		record.Kind = CandidateKindHint
	}
	if candidate.Index != nil {
		record.Index = &WhatIfCandidateIndex{
			SuggestionID: candidate.SuggestionID, Database: candidate.Database, Table: candidate.Table,
			Name: candidate.Index.Name, Columns: append([]string(nil), candidate.Index.ColumnsO...),
		}
	}
	record.HintChanges = candidateConstraintChanges(candidate)
	record.Evidence = cloneWhatIfIndexEvidence(candidate.Evidence)
}

func candidateConstraintChanges(candidate *globalIndexCandidate) []ConstraintChangeTrace {
	if candidate == nil {
		return nil
	}
	changes := make([]ConstraintChangeTrace, 0, len(candidate.HintChanges))
	for _, change := range candidate.HintChanges {
		changes = append(changes, ConstraintChangeTrace{
			HintID: change.HintID, Operation: string(change.Operation), Table: change.Table,
			HintType: change.HintType, HintScope: change.HintScope, IndexNames: append([]string(nil), change.IndexNames...),
		})
	}
	return changes
}

func candidateRecordForReason(records map[string]*CandidateDecisionRecord, reason CandidateReason) *CandidateDecisionRecord {
	if reason.SuggestionID != "" {
		if record := records[reason.SuggestionID]; record != nil {
			return record
		}
	}
	if len(reason.Columns) == 0 && reason.ExistingIndex == "" {
		return nil
	}
	id := strings.ToLower(strings.Join([]string{
		"candidate", reason.Rule, reason.Database, reason.Table, reason.TableAlias,
		strings.Join(normalizeColumns(reason.Columns), ","),
	}, "|"))
	if record := records[id]; record != nil {
		return record
	}
	record := &CandidateDecisionRecord{
		CandidateID: id, SuggestionID: reason.SuggestionID, Rule: reason.Rule, Kind: CandidateKindIndex,
		Database: reason.Database, Table: reason.Table, TableAlias: reason.TableAlias, QueryBlockID: reason.QueryBlockID,
		Clause: reason.Clause, Columns: normalizeColumns(reason.Columns), StageReached: candidateStageForReason(reason),
		Disposition: reason.Disposition, DecisionCode: reason.Code, Reason: reason.Message,
		ReasonRef: reason.MessageRef, NextAction: reason.NextAction,
	}
	records[id] = record
	return record
}

func candidateStageForReason(reason CandidateReason) CandidateStage {
	switch reason.Stage {
	case "GLOBAL_COLLECTION":
		return CandidateStageCollection
	case "CANDIDATE_GENERATION", "FAST_VALIDATION":
		return CandidateStageGeneration
	case "ELIGIBILITY":
		if reason.Code == "EXISTING_INDEX_COVERS" {
			return CandidateStageGeneration
		}
		return CandidateStageDiscovery
	default:
		return CandidateStageDiscovery
	}
}

func candidateEvaluationSummary(evaluation *WhatIfEvaluation, searchEvaluation globalCandidateSearchEvaluation) *CandidateEvaluationSummary {
	if !validCandidateSearchEvaluation(searchEvaluation) {
		return nil
	}
	summary := &CandidateEvaluationSummary{
		Scope: ScopeWholeQuery, DesignFingerprint: searchEvaluation.DesignFingerprint,
		PlanDigest: searchEvaluation.Plan.PlanDigest, TotalCost: searchEvaluation.Plan.TotalCost,
		OutputRows: searchEvaluation.Plan.OutputRows, RowsExamined: searchEvaluation.Plan.RowsExamined,
	}
	for _, candidate := range searchEvaluation.Candidates {
		if id := candidateIDForGlobal(candidate); id != "" && candidate != searchEvaluation.Candidate {
			summary.CoCandidateIDs = append(summary.CoCandidateIDs, id)
		}
	}
	sort.Strings(summary.CoCandidateIDs)
	if evaluation != nil && evaluation.Baseline.TotalCost > 0 {
		summary.CostRatio = searchEvaluation.Plan.TotalCost / evaluation.Baseline.TotalCost
		summary.CostReductionPercent = (evaluation.Baseline.TotalCost - searchEvaluation.Plan.TotalCost) / evaluation.Baseline.TotalCost * 100
		if summary.CostReductionPercent < 0 {
			summary.CostReductionPercent = 0
		} else if summary.CostReductionPercent > 100 {
			summary.CostReductionPercent = 100
		}
	}
	return summary
}

func buildCandidateRelationEvidence(ctx *AnalyzeContext, reasons []CandidateReason) []CandidateRelationEvidence {
	if ctx == nil {
		return []CandidateRelationEvidence{}
	}
	tables := make(map[relation.Key]*explain.VirtualTable)
	columns := make(map[relation.Key]map[string]bool)
	for _, table := range ctx.physicalTables() {
		key := relationKeyOf(table)
		if key.Empty() {
			continue
		}
		tables[key] = table
		for _, fieldSet := range []*explain.VirtualFieldSet{table.WhereFields, table.JoinFields, table.OrderFields, table.GroupFields} {
			if fieldSet == nil {
				continue
			}
			for _, field := range fieldSet.All() {
				if field == nil {
					continue
				}
				addCandidateEvidenceColumn(columns, key, field.Name())
			}
		}
	}
	for key := range ctx.PeekTableInfos() {
		if !key.Empty() {
			if _, ok := tables[key]; !ok {
				tables[key] = nil
			}
		}
	}
	for _, reason := range reasons {
		key, ok := ctx.relationKeyForName(reason.Database, reason.Table)
		if !ok && len(tables) == 1 {
			for candidate := range tables {
				key, ok = candidate, true
			}
		}
		if !ok {
			continue
		}
		for _, column := range reason.Columns {
			addCandidateEvidenceColumn(columns, key, column)
		}
	}

	keys := make([]relation.Key, 0, len(tables))
	for key := range tables {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Database != keys[j].Database {
			return keys[i].Database < keys[j].Database
		}
		return keys[i].Table < keys[j].Table
	})

	infos := ctx.PeekTableInfos()
	result := make([]CandidateRelationEvidence, 0, len(keys))
	for _, key := range keys {
		info := infos[key]
		if info == nil && infos == nil {
			database, tableName := candidateEvidenceRelationName(key, tables[key])
			info = ctx.loadBaseTableInfo(database, tableName)
		}
		structure := buildTableStructure(key, info)
		evidence := CandidateRelationEvidence{
			Database: structure.Database, Table: structure.Table, TableStructure: &structure,
			Statistics: candidateTableStatistics(ctx.DBCtx, key, info),
		}
		columnNames := make([]string, 0, len(columns[key]))
		for column := range columns[key] {
			columnNames = append(columnNames, column)
		}
		sort.Strings(columnNames)
		if stats := buildIndexEvidence(info, columnNames); stats != nil {
			evidence.Columns = append(evidence.Columns, stats.Columns...)
		}
		result = append(result, evidence)
	}
	return result
}

func candidateEvidenceRelationName(key relation.Key, table *explain.VirtualTable) (string, string) {
	database, tableName := key.Database, key.Table
	if table == nil {
		return database, tableName
	}
	if table.Schema.O != "" {
		database = table.Schema.O
	}
	if table.GetRealNameO() != "" {
		tableName = table.GetRealNameO()
	}
	return database, tableName
}

func addCandidateEvidenceColumn(columns map[relation.Key]map[string]bool, key relation.Key, column string) {
	column = strings.ToLower(strings.TrimSpace(column))
	if key.Empty() || column == "" {
		return
	}
	if columns[key] == nil {
		columns[key] = make(map[string]bool)
	}
	columns[key][column] = true
}

func candidateTableStatistics(dbCtx *db.DBContext, key relation.Key, info *db.TableInfo) CandidateTableStatistics {
	statistics := CandidateTableStatistics{Status: "UNAVAILABLE", Source: "UNAVAILABLE"}
	if info == nil {
		return statistics
	}
	statistics.TableRows = info.GetTableRows()
	statistics.TotalPages = info.GetTotalPages()
	if info.PageConfig != nil {
		statistics.RowsPerPage = info.PageConfig.RowsPerPage
	}
	if info.Stats != nil {
		statistics.Status = "AVAILABLE"
		statistics.RowsPerPage = info.Stats.RowsPerPage
		statistics.SampledPages = info.Stats.SampledPages
	} else {
		statistics.Status = "PARTIAL"
	}
	trace := collectGlobalStatsTrace(dbCtx, map[relation.Key]*db.TableInfo{key: info})
	if len(trace) == 1 {
		statistics.Source = trace[0].Source
		statistics.Confidence = trace[0].Confidence
		statistics.Version = trace[0].Version
	}
	return statistics
}

func recordCandidateReason(ctx *AnalyzeContext, table *explain.VirtualTable, reason CandidateReason) {
	if ctx == nil || reason.Code == "" {
		return
	}
	if table != nil {
		key := relationKeyOf(table)
		reason.Database = firstNonEmptyGlobal(table.Schema.O, key.Database)
		reason.Table = firstNonEmptyGlobal(table.GetRealNameO(), key.Table)
		reason.TableAlias = table.Name.O
		reason.QueryBlockID = queryBlockID(table)
	}
	ctx.CandidateReasons = append(ctx.CandidateReasons, reason)
}

func candidateReasonFromIssue(ctx *AnalyzeContext, issue *Issue) CandidateReason {
	message := firstNonEmptyGlobal(issue.Detail, issue.Message)
	messageRef := issue.DetailRef
	if messageRef == nil {
		messageRef = issue.MessageRef
	}
	reason := CandidateReason{
		Stage: "CANDIDATE_GENERATION", Rule: issue.Rule, Database: issue.Database, Table: issue.Table,
		TableAlias: issue.TableAlias, QueryBlockID: issue.QueryBlockID, Clause: issue.Clause,
		Columns: append([]string(nil), issue.Columns...), Message: message,
		MessageRef: messageRef,
	}
	switch issue.Type {
	case IssueMissingIndexBlocked:
		reason.Code = "NO_ACTIONABLE_INDEX_CANDIDATE"
		reason.Disposition = CandidateDispositionUnsupported
		reason.NextAction = "REVIEW_INDEX_BLOCK_REASON"
	case IssueNotSuitableForIndex:
		reason.Code = "UNSUPPORTED_COLUMN_TYPE"
		reason.Disposition = CandidateDispositionUnsupported
		reason.NextAction = "REVIEW_INDEX_METHOD"
	case IssuePoorSelectivity:
		reason.Code = "LOW_SELECTIVITY"
		reason.Disposition = CandidateDispositionFilteredByPolicy
		reason.NextAction = "REVIEW_COMPOSITE_INDEX_OPPORTUNITY"
	case IssueFullTableScan:
		reason.Code = "TABLE_BELOW_SIZE_THRESHOLD"
		reason.Disposition = CandidateDispositionNoOpportunity
		rows := issue.Rows
		if ctx != nil {
			if key, ok := ctx.relationKeyForName(issue.Database, issue.Table); ok {
				if info := ctx.TableInfo(key); info != nil {
					rows = info.GetTableRows()
				}
			}
			reason.Threshold = fmt.Sprintf("%d rows", diagnosticThresholds(ctx).LargeTableRows)
		}
		reason.ObservedValue = fmt.Sprintf("%d rows", rows)
	default:
		reason.Code = "NO_ACTIONABLE_INDEX_CANDIDATE"
		reason.Disposition = CandidateDispositionNoOpportunity
	}
	return reason
}

func canonicalCandidateReasons(reasons []CandidateReason) []CandidateReason {
	seen := make(map[string]bool)
	out := make([]CandidateReason, 0, len(reasons))
	for _, reason := range reasons {
		key := strings.Join([]string{reason.Code, reason.Database, reason.Table, reason.TableAlias,
			strings.Join(reason.Columns, ","), reason.SuggestionID}, "|")
		if reason.Code == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, reason)
	}
	sort.SliceStable(out, func(i, j int) bool {
		left := out[i].Database + "|" + out[i].Table + "|" + out[i].Code + "|" + strings.Join(out[i].Columns, ",")
		right := out[j].Database + "|" + out[j].Table + "|" + out[j].Code + "|" + strings.Join(out[j].Columns, ",")
		return left < right
	})
	return out
}

func candidatePrimaryDisposition(reasons []CandidateReason) CandidateDisposition {
	priority := map[CandidateDisposition]int{
		CandidateDispositionActionable: 0, CandidateDispositionNoOpportunity: 1,
		CandidateDispositionEvaluatedNotActionable: 2, CandidateDispositionFilteredByPolicy: 3,
		CandidateDispositionUnsupported: 4, CandidateDispositionInsufficientEvidence: 5,
		CandidateDispositionInternalFailure: 6,
	}
	primary := CandidateDispositionNoOpportunity
	for _, reason := range reasons {
		if priority[reason.Disposition] > priority[primary] {
			primary = reason.Disposition
		}
	}
	return primary
}

func candidateSummaryCode(disposition CandidateDisposition) string {
	switch disposition {
	case CandidateDispositionActionable:
		return "CANDIDATES_RECOMMENDED"
	case CandidateDispositionEvaluatedNotActionable:
		return "CANDIDATES_NOT_RECOMMENDED"
	case CandidateDispositionInternalFailure:
		return "CANDIDATE_PIPELINE_FAILED"
	case CandidateDispositionInsufficientEvidence:
		return "CANDIDATE_EVIDENCE_MISSING"
	case CandidateDispositionUnsupported:
		return "CANDIDATE_NOT_SUPPORTED"
	case CandidateDispositionFilteredByPolicy:
		return "ALL_CANDIDATES_FILTERED"
	default:
		return "NO_INDEX_OPPORTUNITY"
	}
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
