// Package native_hypopg implements the explicitly enabled PostgreSQL-native
// HypoPG what-if provider. It never installs the extension or executes the
// rendered CREATE INDEX statement directly.
package native_hypopg

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
)

const (
	defaultCandidateLimit    = 8
	absoluteCandidateLimit   = 32
	defaultCombinationLimit  = 2
	cleanupTimeout           = 3 * time.Second
	nativeComparisonRevision = "hypopg-native/v1"
)

// Extension is a verified installed HypoPG extension identity.
type Extension struct {
	Schema  string
	Version string
}

// Session is one dedicated physical PostgreSQL session. Implementations must
// not route individual calls back through a connection pool.
type Session interface {
	Probe(context.Context) (Extension, error)
	Begin(context.Context) error
	Reset(context.Context, Extension) error
	Explain(context.Context, string, string) (*pgexplain.NativePlan, error)
	CreateIndex(context.Context, Extension, string) (uint32, string, error)
	Rollback(context.Context) error
	Release() error
	Discard() error
}

// candidateScope is optional. A session without it stops after the first failed
// candidate, but can still retain prior comparisons after successful cleanup.
type candidateScope interface {
	SaveCandidateScope(context.Context) error
	RestoreCandidateScope(context.Context) error
}

// CleanupError means the session could not be safely restored or returned.
// No native comparisons from that session may be published.
type CleanupError struct{ Cause error }

// Error describes the failed session cleanup.
func (err *CleanupError) Error() string { return err.Cause.Error() }

// Unwrap exposes the operation and cleanup errors.
func (err *CleanupError) Unwrap() error { return err.Cause }

// planningIdentityValidator is implemented by the SQL session so its own
// planning settings are checked before using catalog evidence from the agent.
type planningIdentityValidator interface {
	ValidatePlanningIdentity(context.Context, pgdb.PlanningIdentity) error
}

// Factory acquires a dedicated physical session for one entire evaluation.
type Factory interface {
	Acquire(context.Context) (Session, error)
}

// Request contains a complete native-provider identity and safe structured
// candidates. Costs are never combined with internal estimates.
type Request struct {
	SQL           string
	Profile       string
	ServerVersion string
	Identity      pgdb.PlanningIdentity
	Candidates    []pgoptimizer.IndexCandidate
	// Relations supplies existing index names on candidate tables for ambiguous
	// cases where a physical index has the same name as a virtual one.
	Relations       []*pgdb.Relation
	MaxCandidates   int
	MaxCombinations int
}

// Provider evaluates native plans through an already-installed HypoPG.
type Provider struct {
	factory Factory
}

// NewProvider constructs a HypoPG provider around a session factory.
func NewProvider(factory Factory) *Provider {
	return &Provider{factory: factory}
}

// Evaluate obtains baseline and candidate native planner costs on one
// dedicated session. A result returned alongside an error contains only
// comparisons from the original snapshot, after successful cleanup.
func (provider *Provider) Evaluate(ctx context.Context, request Request) (result *analysis.WhatIfEvaluation, returnErr error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if provider == nil || provider.factory == nil {
		return nil, fmt.Errorf("HypoPG provider has no session factory")
	}
	if request.Identity.Profile != request.Profile {
		return nil, fmt.Errorf("HypoPG request profile differs from planning identity")
	}
	session, err := provider.factory.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire dedicated HypoPG session: %w", err)
	}
	extension, probeErr := session.Probe(ctx)
	if probeErr == nil && (extension.Schema == "" || extension.Version == "") {
		probeErr = fmt.Errorf("incomplete extension identity")
	}
	if probeErr != nil {
		return nil, releaseSession(session, fmt.Errorf("probe installed HypoPG extension: %w", probeErr))
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		var rollbackErr, resetErr error
		if err := session.Rollback(cleanupCtx); err != nil {
			rollbackErr = fmt.Errorf("rollback HypoPG snapshot: %w", err)
		}
		if err := session.Reset(cleanupCtx, extension); err != nil {
			resetErr = fmt.Errorf("reset HypoPG session: %w", err)
		}
		var invalid *CleanupError
		if rollbackErr != nil || resetErr != nil || errors.As(returnErr, &invalid) {
			discardErr := session.Discard()
			result = nil
			returnErr = &CleanupError{Cause: errors.Join(returnErr, rollbackErr, resetErr, discardErr)}
			return
		}
		returnErr = releaseSession(session, returnErr)
		var releaseFailure *CleanupError
		if errors.As(returnErr, &releaseFailure) {
			result = nil
		}
	}()

	if err := session.Begin(ctx); err != nil {
		return nil, fmt.Errorf("begin HypoPG repeatable-read snapshot: %w", err)
	}
	if validator, ok := session.(planningIdentityValidator); ok {
		if err := validator.ValidatePlanningIdentity(ctx, request.Identity); err != nil {
			return nil, fmt.Errorf("validate dedicated HypoPG planning context: %w", err)
		}
	}
	if err := session.Reset(ctx, extension); err != nil {
		return nil, &CleanupError{Cause: fmt.Errorf("initialize HypoPG session: %w", err)}
	}
	baselinePlan, err := session.Explain(ctx, request.SQL, request.ServerVersion)
	if err != nil {
		return nil, fmt.Errorf("obtain HypoPG native baseline: %w", err)
	}
	if !validPlan(baselinePlan) || baselinePlan.Root.TotalCost == 0 {
		return nil, fmt.Errorf("obtain HypoPG native baseline: invalid root cost")
	}

	identity := request.Identity
	queryFingerprint := analysis.SemanticID("postgresql_hypopg_sql", request.SQL)
	analysisIdentity := analysis.SemanticID("postgresql_hypopg_comparison", queryFingerprint,
		nativeComparisonRevision, request.Profile, request.ServerVersion, extension.Version,
		fmt.Sprint(identity.DatabaseOID), fmt.Sprint(identity.EffectiveRoleOID),
		identity.SearchPathDigest, identity.RLSContextDigest, identity.PlannerSettingsDigest, identity.SnapshotDigest)
	result = &analysis.WhatIfEvaluation{
		Status: analysis.WhatIfComplete, Scope: analysis.CostScopeWholeQuery,
		Provider:         analysis.CostProviderPostgreSQLNativeHypoPG,
		AnalysisIdentity: analysisIdentity, LogicalQueryFingerprint: queryFingerprint,
		CatalogIdentity: identity.SnapshotDigest, StatisticsIdentity: identity.SnapshotDigest,
		ModelIdentity: analysis.CostModelIdentity{
			Engine: analysis.EnginePostgreSQL, Provider: analysis.CostProviderPostgreSQLNativeHypoPG,
			Profile: request.Profile, ServerVersion: request.ServerVersion, Revision: nativeComparisonRevision,
			ExtensionVersion: extension.Version, DatabaseOID: request.Identity.DatabaseOID,
			EffectiveRoleOID: request.Identity.EffectiveRoleOID,
			SearchPathDigest: request.Identity.SearchPathDigest, RLSContextDigest: request.Identity.RLSContextDigest,
			PlannerSettingsDigest:   request.Identity.PlannerSettingsDigest,
			CatalogStatisticsDigest: request.Identity.SnapshotDigest, Unit: "POSTGRESQL_NATIVE_COST",
		},
		Baseline:   &analysis.CostEstimate{Cost: baselinePlan.Root.TotalCost, OutputRows: float64(baselinePlan.Root.PlanRows), Confidence: analysis.ConfidenceHigh},
		Confidence: analysis.ConfidenceHigh,
		Warnings: []analysis.Diagnostic{{
			Code: analysis.DiagnosticCostEstimateOnly, Stage: analysis.StageProvider, Feature: "hypopg",
			Message: "HypoPG costs are PostgreSQL planner estimates for hypothetical indexes, not execution time or proof of physical-index behavior.",
		}},
	}

	candidates := canonicalCandidates(request.Candidates)
	limit := request.MaxCandidates
	if limit <= 0 {
		limit = defaultCandidateLimit
	}
	if limit > absoluteCandidateLimit {
		limit = absoluteCandidateLimit
	}
	safe := make([]pgoptimizer.IndexCandidate, 0, min(len(candidates), limit))
	search := scenarioSearch{session: session, extension: extension, request: request, result: result}
	candidateLimitReached := false
	for _, candidate := range candidates {
		if !candidate.Safe || candidate.Suggestion == nil || candidate.Suggestion.Action == nil {
			result.Status = analysis.WhatIfPartial
			result.Candidates = append(result.Candidates, skippedCandidate(candidate))
			continue
		}
		if len(safe) == limit {
			candidateLimitReached = true
			search.skip(candidate, string(analysis.DiagnosticSearchIncomplete))
			continue
		}
		safe = append(safe, candidate)
		if search.stopped || ctx.Err() != nil {
			search.stopped = true
			result.Status = analysis.WhatIfPartial
			search.skip(candidate, "HYPOPG_EVALUATION_INTERRUPTED")
			continue
		}
		if err := search.evaluate(ctx, []pgoptimizer.IndexCandidate{candidate}); err != nil {
			return nil, err
		}
	}
	if candidateLimitReached {
		markSearchIncomplete(result, "candidate_limit", limit)
	}
	combinationLimit := request.MaxCombinations
	if combinationLimit == 0 {
		combinationLimit = defaultCombinationLimit
	}
	if combinationLimit > 0 && !search.stopped {
		if err := search.evaluatePairs(ctx, safe, combinationLimit); err != nil {
			return nil, err
		}
	}
	if len(result.Candidates) == 0 {
		result.Status = analysis.WhatIfNotEvaluable
		result.Confidence = analysis.ConfidenceLow
		result.Unsupported = append(result.Unsupported, analysis.Diagnostic{Code: analysis.DiagnosticNotEvaluablePlan, Stage: analysis.StageProvider, Feature: "hypopg_candidate", Message: "No HypoPG-compatible candidate was available."})
		return result, ctx.Err()
	}
	sort.SliceStable(result.Candidates, func(i, j int) bool {
		left, right := result.Candidates[i], result.Candidates[j]
		if left.Estimate != nil && right.Estimate != nil && left.Estimate.Cost != right.Estimate.Cost {
			return left.Estimate.Cost < right.Estimate.Cost
		}
		if (left.Estimate != nil) != (right.Estimate != nil) {
			return left.Estimate != nil
		}
		return left.ID < right.ID
	})
	for _, candidate := range result.Candidates {
		if candidate.Estimate != nil && candidate.Estimate.Cost < result.Baseline.Cost && len(candidate.UsedHypotheticalSuggestionIDs) > 0 {
			result.CostRatio = candidate.CostRatio
			result.CostReductionPercent = candidate.CostReductionPercent
			result.ModelCostRatio = candidate.ModelCostRatio
			result.ModelCostReductionPercent = candidate.ModelCostReductionPercent
			result.Interpretation = candidate.Interpretation
			result.SelectedSuggestions = append([]string(nil), candidate.UsedHypotheticalSuggestionIDs...)
			break
		}
	}
	return result, errors.Join(search.err, ctx.Err())
}

func releaseSession(session Session, priorErr error) error {
	if err := session.Release(); err != nil {
		return &CleanupError{Cause: errors.Join(priorErr, fmt.Errorf("release HypoPG session: %w", err), session.Discard())}
	}
	return priorErr
}

func markSearchIncomplete(result *analysis.WhatIfEvaluation, feature string, limit int) {
	result.Status = analysis.WhatIfPartial
	result.Warnings = append(result.Warnings, analysis.Diagnostic{
		Code: analysis.DiagnosticSearchIncomplete, Stage: analysis.StageProvider, Feature: feature,
		Message: fmt.Sprintf("HypoPG stopped at the %s budget of %d.", feature, limit),
	})
}

type scenarioSearch struct {
	session   Session
	extension Extension
	request   Request
	result    *analysis.WhatIfEvaluation
	saved     bool
	stopped   bool
	err       error
}

func (search *scenarioSearch) skip(candidate pgoptimizer.IndexCandidate, reason string) {
	value := scenarioIdentity([]pgoptimizer.IndexCandidate{candidate})
	value.Status, value.Reason = analysis.WhatIfNotEvaluated, reason
	search.result.Candidates = append(search.result.Candidates, value)
}

func (search *scenarioSearch) evaluate(ctx context.Context, candidates []pgoptimizer.IndexCandidate) error {
	scope, canRestore := search.session.(candidateScope)
	if canRestore && !search.saved {
		// All candidate sets share this savepoint. HypoPG state is backend-local
		// and is reset separately; the outer transaction and snapshot stay open.
		if err := scope.SaveCandidateScope(ctx); err != nil {
			if ctx.Err() != nil {
				search.interruptBeforeAttempt(candidates)
				return nil
			}
			return fmt.Errorf("save HypoPG candidate scope: %w", err)
		}
		search.saved = true
	}
	if err := search.session.Reset(ctx, search.extension); err != nil {
		if ctx.Err() != nil && isQueryInterrupted(err) {
			search.interruptBeforeAttempt(candidates)
			return nil
		}
		return &CleanupError{Cause: errors.Join(search.err, fmt.Errorf("reset HypoPG before candidate set: %w", err))}
	}
	value, err := evaluateSet(ctx, search.session, search.extension, search.request, search.result.Baseline.Cost, candidates)
	if err != nil {
		if unsafeSessionError(err) {
			return errors.Join(search.err, err)
		}
		if search.err == nil {
			search.result.Warnings = append(search.result.Warnings, analysis.Diagnostic{
				Code: analysis.DiagnosticHypoPGScenarioFailed, Stage: analysis.StageProvider, Feature: "hypopg_candidate",
			})
		}
		search.err = errors.Join(search.err, err)
		search.result.Status = analysis.WhatIfPartial
		if ctx.Err() != nil || isQueryInterrupted(err) {
			value.Reason = "HYPOPG_CANDIDATE_TIMEOUT_OR_CANCELLED"
			search.stopped = true
		} else if !canRestore {
			search.stopped = true
		} else if err := scope.RestoreCandidateScope(ctx); err != nil {
			return &CleanupError{Cause: errors.Join(search.err, fmt.Errorf("restore HypoPG candidate scope: %w", err))}
		}
	}
	search.result.Candidates = append(search.result.Candidates, value)
	return nil
}

func (search *scenarioSearch) interruptBeforeAttempt(candidates []pgoptimizer.IndexCandidate) {
	search.stopped = true
	search.result.Status = analysis.WhatIfPartial
	if len(candidates) == 1 {
		search.skip(candidates[0], "HYPOPG_EVALUATION_INTERRUPTED")
	}
}

func sqlState(err error) string {
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return state.SQLState()
	}
	return ""
}

func unsafeSessionError(err error) bool {
	state := sqlState(err)
	return errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) ||
		strings.HasPrefix(state, "08") || strings.HasPrefix(state, "25") && state != "25P02" ||
		strings.HasPrefix(state, "40") || state == "57P01" || state == "57P02" || state == "57P03"
}

func isQueryInterrupted(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || sqlState(err) == "57014"
}

func (search *scenarioSearch) evaluatePairs(ctx context.Context, safe []pgoptimizer.IndexCandidate, limit int) error {
	combinations := 0
	for i, first := range safe {
		for _, second := range safe[i+1:] {
			if competingLayouts(first.Design, second.Design) {
				continue
			}
			if combinations == limit {
				markSearchIncomplete(search.result, "combination_limit", limit)
				return nil
			}
			if ctx.Err() != nil {
				search.result.Status = analysis.WhatIfPartial
				return nil
			}
			if err := search.evaluate(ctx, []pgoptimizer.IndexCandidate{first, second}); err != nil {
				return err
			}
			if search.stopped {
				return nil
			}
			combinations++
		}
	}
	return nil
}

// Ordinary B-tree layouts on the same relation with the same key columns
// compete as alternatives. Other designs may serve complementary lookups.
func competingLayouts(a, b pgoptimizer.CandidateDesign) bool {
	if a.Schema != b.Schema || a.Table != b.Table || len(a.Keys) != len(b.Keys) ||
		a.AccessMethod != pgoptimizer.AccessMethodBTree || b.AccessMethod != pgoptimizer.AccessMethodBTree ||
		a.Predicate != "" || b.Predicate != "" || a.Expression != "" || b.Expression != "" {
		return false
	}
	for _, key := range a.Keys {
		if !slices.ContainsFunc(b.Keys, func(other pgoptimizer.IndexColumn) bool { return key.Name == other.Name }) {
			return false
		}
	}
	return true
}

func scenarioIdentity(candidates []pgoptimizer.IndexCandidate) analysis.CandidateCost {
	ids := make([]string, 0, len(candidates))
	suggestionIDs := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		ids = append(ids, candidate.Design.Identity())
		suggestionIDs = append(suggestionIDs, candidate.Suggestion.ID)
	}
	sort.Strings(ids)
	sort.Strings(suggestionIDs)
	return analysis.CandidateCost{ID: analysis.SemanticID("hypopg_design_set", ids...), SuggestionIDs: suggestionIDs}
}

func evaluateSet(ctx context.Context, session Session, extension Extension, request Request, baseline float64, candidates []pgoptimizer.IndexCandidate) (analysis.CandidateCost, error) {
	result := scenarioIdentity(candidates)
	result.Status = analysis.WhatIfFailed
	designs := make([]string, 0, len(candidates))
	created := make(map[string]pgoptimizer.IndexCandidate, len(candidates))
	ambiguous := make(map[string]bool)
	for _, candidate := range candidates {
		rendered, err := pgoptimizer.RenderCreateIndex(candidate.Design)
		if err != nil {
			result.Reason = "HYPOPG_RENDER_FAILED"
			return result, fmt.Errorf("render HypoPG candidate %s: %w", candidate.Design.Name, err)
		}
		_, name, err := session.CreateIndex(ctx, extension, rendered)
		if err != nil {
			result.Reason = "HYPOPG_CREATE_INDEX_FAILED"
			return result, fmt.Errorf("create HypoPG candidate %s: %w", candidate.Design.Name, err)
		}
		if _, exists := created[name]; name == "" || exists {
			result.Reason = "HYPOPG_CREATE_INDEX_FAILED"
			return result, fmt.Errorf("hypothetical index for %s has an empty or duplicate native name", candidate.Design.Name)
		}
		created[name] = candidate
		result.CreatedHypotheticalSuggestionIDs = append(result.CreatedHypotheticalSuggestionIDs, candidate.Suggestion.ID)
		for _, relation := range request.Relations {
			if relation != nil && relation.Schema == candidate.Design.Schema && relation.Name == candidate.Design.Table {
				ambiguous[name] = slices.ContainsFunc(relation.Indexes, func(index pgdb.Index) bool { return index.Name == name })
				break
			}
		}
		designs = append(designs, rendered)
	}
	result.Reason = "HYPOPG_CANDIDATE_EXPLAIN_FAILED"
	plan, err := session.Explain(ctx, request.SQL, request.ServerVersion)
	if err != nil {
		return result, fmt.Errorf("obtain HypoPG candidate EXPLAIN: %w", err)
	}
	if !validPlan(plan) {
		return result, fmt.Errorf("obtain HypoPG candidate EXPLAIN: invalid root estimate")
	}
	ratio, reduction, ok := nativeRatio(baseline, plan.Root.TotalCost)
	if !ok {
		return result, fmt.Errorf("compare HypoPG candidate with native baseline")
	}
	sort.Strings(designs)
	result.Status, result.Reason = analysis.WhatIfComplete, ""
	result.Design = strings.Join(designs, " + ")
	result.CostRatio, result.CostReductionPercent = ratio, reduction
	result.ModelCostRatio, result.ModelCostReductionPercent = &ratio, &reduction
	result.Interpretation = analysis.CostInterpretationRelativeNativePlannerCostOnly
	result.Estimate = &analysis.CostEstimate{Cost: plan.Root.TotalCost, OutputRows: float64(plan.Root.PlanRows), Confidence: analysis.ConfidenceHigh}
	result.NativeAccesses, result.UsedHypotheticalIndexes, result.UsedHypotheticalSuggestionIDs = observeCandidateAccesses(plan.Root, created, ambiguous)
	return result, nil
}

func canonicalCandidates(values []pgoptimizer.IndexCandidate) []pgoptimizer.IndexCandidate {
	result := append([]pgoptimizer.IndexCandidate(nil), values...)
	sort.SliceStable(result, func(i, j int) bool {
		left, right := result[i].Design, result[j].Design
		if left.Name != right.Name {
			return left.Name < right.Name
		}
		return left.Identity() < right.Identity()
	})
	return result
}

func skippedCandidate(candidate pgoptimizer.IndexCandidate) analysis.CandidateCost {
	reason := candidate.Reason
	if reason == "" {
		reason = "candidate is not safe and executable for HypoPG"
	}
	result := analysis.CandidateCost{ID: analysis.SemanticID("hypopg_design_set", candidate.Design.Identity()), Status: analysis.WhatIfNotEvaluable, Reason: reason}
	if candidate.Suggestion != nil {
		result.SuggestionIDs = []string{candidate.Suggestion.ID}
	}
	return result
}

func nativeRatio(baseline, candidate float64) (float64, float64, bool) {
	if baseline <= 0 || candidate < 0 || !validCost(baseline) || !validCost(candidate) {
		return 0, 0, false
	}
	ratio := candidate / baseline
	reduction := (1 - ratio) * 100
	return ratio, reduction, validCost(ratio) && !math.IsInf(reduction, 0)
}

func validCost(value float64) bool {
	return value >= 0 && !math.IsNaN(value) && !math.IsInf(value, 0)
}

func validPlan(plan *pgexplain.NativePlan) bool {
	return plan != nil && plan.Root != nil && validCost(plan.Root.TotalCost) && plan.Root.PlanRows >= 0
}
