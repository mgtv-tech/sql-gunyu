// Package native_hypopg implements the explicitly enabled PostgreSQL-native
// HypoPG what-if provider. It never installs the extension or executes the
// rendered CREATE INDEX statement directly.
package native_hypopg

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
)

const (
	defaultCandidateLimit   = 8
	absoluteCandidateLimit  = 32
	defaultCombinationLimit = 2
	cleanupTimeout          = 3 * time.Second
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
	SQL             string
	Profile         string
	ServerVersion   string
	Identity        pgdb.PlanningIdentity
	Candidates      []pgoptimizer.IndexCandidate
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
// dedicated session. Any operational failure invalidates all native results.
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
	extension, err := session.Probe(ctx)
	if err != nil {
		_ = session.Release()
		return nil, fmt.Errorf("probe installed HypoPG extension: %w", err)
	}
	if extension.Schema == "" || extension.Version == "" {
		_ = session.Release()
		return nil, fmt.Errorf("probe installed HypoPG extension: incomplete extension identity")
	}
	begun := false
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		var cleanupErrors []error
		if begun {
			if rollbackErr := session.Rollback(cleanupCtx); rollbackErr != nil {
				cleanupErrors = append(cleanupErrors, fmt.Errorf("rollback HypoPG snapshot: %w", rollbackErr))
			}
		}
		if resetErr := session.Reset(cleanupCtx, extension); resetErr != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("reset HypoPG session: %w", resetErr))
		}
		if len(cleanupErrors) > 0 {
			_ = session.Discard()
			result = nil
			returnErr = errors.Join(append([]error{returnErr}, cleanupErrors...)...)
			return
		}
		if releaseErr := session.Release(); releaseErr != nil {
			result = nil
			returnErr = errors.Join(returnErr, fmt.Errorf("release HypoPG session: %w", releaseErr))
		}
	}()

	if err := session.Begin(ctx); err != nil {
		return nil, fmt.Errorf("begin HypoPG repeatable-read snapshot: %w", err)
	}
	begun = true
	if validator, ok := session.(planningIdentityValidator); ok {
		if err := validator.ValidatePlanningIdentity(ctx, request.Identity); err != nil {
			return nil, fmt.Errorf("validate dedicated HypoPG planning context: %w", err)
		}
	}
	if err := session.Reset(ctx, extension); err != nil {
		return nil, fmt.Errorf("initialize HypoPG session: %w", err)
	}
	baselinePlan, err := session.Explain(ctx, request.SQL, request.ServerVersion)
	if err != nil {
		return nil, fmt.Errorf("obtain HypoPG native baseline: %w", err)
	}
	if baselinePlan == nil || baselinePlan.Root == nil || !validCost(baselinePlan.Root.TotalCost) || baselinePlan.Root.TotalCost == 0 {
		return nil, fmt.Errorf("obtain HypoPG native baseline: invalid root cost")
	}

	result = &analysis.WhatIfEvaluation{
		Status: analysis.WhatIfComplete, Scope: analysis.CostScopeWholeQuery,
		Provider: analysis.CostProviderPostgreSQLNativeHypoPG,
		ModelIdentity: analysis.CostModelIdentity{
			Engine: analysis.EnginePostgreSQL, Provider: analysis.CostProviderPostgreSQLNativeHypoPG,
			Profile: request.Profile, ServerVersion: request.ServerVersion,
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
	candidateLimitReached := false
	for _, candidate := range candidates {
		if !candidate.Safe || candidate.Suggestion == nil || candidate.Suggestion.Action == nil {
			result.Status = analysis.WhatIfPartial
			result.Candidates = append(result.Candidates, skippedCandidate(candidate))
			continue
		}
		if len(safe) == limit {
			candidateLimitReached = true
			result.Candidates = append(result.Candidates, analysis.CandidateCost{
				ID: analysis.SemanticID("hypopg_design_set", candidate.Design.Identity()), Status: analysis.WhatIfNotEvaluated,
				Reason: string(analysis.DiagnosticSearchIncomplete), SuggestionIDs: []string{candidate.Suggestion.ID},
			})
			continue
		}
		evaluated, err := provider.evaluateSet(ctx, session, extension, request, baselinePlan.Root.TotalCost, []pgoptimizer.IndexCandidate{candidate})
		if err != nil {
			return nil, err
		}
		result.Candidates = append(result.Candidates, evaluated)
		safe = append(safe, candidate)
	}
	if candidateLimitReached {
		markSearchIncomplete(result, "candidate_limit", limit)
	}
	combinationLimit := request.MaxCombinations
	if combinationLimit == 0 {
		combinationLimit = defaultCombinationLimit
	}
	if combinationLimit > 0 {
		if err := provider.evaluatePairs(ctx, session, extension, request, result, safe, combinationLimit); err != nil {
			return nil, err
		}
	}
	if len(result.Candidates) == 0 {
		result.Status = analysis.WhatIfNotEvaluable
		result.Confidence = analysis.ConfidenceLow
		result.Unsupported = append(result.Unsupported, analysis.Diagnostic{Code: analysis.DiagnosticNotEvaluablePlan, Stage: analysis.StageProvider, Feature: "hypopg_candidate", Message: "No HypoPG-compatible candidate was available."})
		return result, nil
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
	return result, nil
}

func markSearchIncomplete(result *analysis.WhatIfEvaluation, feature string, limit int) {
	result.Status = analysis.WhatIfPartial
	result.Warnings = append(result.Warnings, analysis.Diagnostic{
		Code: analysis.DiagnosticSearchIncomplete, Stage: analysis.StageProvider, Feature: feature,
		Message: fmt.Sprintf("HypoPG stopped at the %s budget of %d.", feature, limit),
	})
}

func (provider *Provider) evaluatePairs(ctx context.Context, session Session, extension Extension, request Request, result *analysis.WhatIfEvaluation, safe []pgoptimizer.IndexCandidate, limit int) error {
	combinations := 0
	for i, first := range safe {
		for _, second := range safe[i+1:] {
			if competingLayouts(first.Design, second.Design) {
				continue
			}
			if combinations == limit {
				markSearchIncomplete(result, "combination_limit", limit)
				return nil
			}
			evaluation, err := provider.evaluateSet(ctx, session, extension, request, result.Baseline.Cost, []pgoptimizer.IndexCandidate{first, second})
			if err != nil {
				return err
			}
			result.Candidates = append(result.Candidates, evaluation)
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

func (provider *Provider) evaluateSet(ctx context.Context, session Session, extension Extension, request Request, baseline float64, candidates []pgoptimizer.IndexCandidate) (analysis.CandidateCost, error) {
	if err := session.Reset(ctx, extension); err != nil {
		return analysis.CandidateCost{}, fmt.Errorf("reset HypoPG before candidate set: %w", err)
	}
	ids := make([]string, 0, len(candidates))
	designs := make([]string, 0, len(candidates))
	suggestionIDs := make([]string, 0, len(candidates))
	created := make(map[string]pgoptimizer.IndexCandidate, len(candidates))
	for _, candidate := range candidates {
		rendered, err := pgoptimizer.RenderCreateIndex(candidate.Design)
		if err != nil {
			return analysis.CandidateCost{}, fmt.Errorf("render HypoPG candidate %s: %w", candidate.Design.Name, err)
		}
		_, name, err := session.CreateIndex(ctx, extension, rendered)
		if err != nil {
			return analysis.CandidateCost{}, fmt.Errorf("create HypoPG candidate %s: %w", candidate.Design.Name, err)
		}
		if _, exists := created[name]; name == "" || exists {
			return analysis.CandidateCost{}, fmt.Errorf("hypothetical index for %s has an empty or duplicate native name", candidate.Design.Name)
		}
		created[name] = candidate
		ids = append(ids, candidate.Design.Identity())
		designs = append(designs, rendered)
		if candidate.Suggestion != nil {
			suggestionIDs = append(suggestionIDs, candidate.Suggestion.ID)
		}
	}
	plan, err := session.Explain(ctx, request.SQL, request.ServerVersion)
	if err != nil {
		return analysis.CandidateCost{}, fmt.Errorf("obtain HypoPG candidate EXPLAIN: %w", err)
	}
	if plan == nil || plan.Root == nil || !validCost(plan.Root.TotalCost) {
		return analysis.CandidateCost{}, fmt.Errorf("obtain HypoPG candidate EXPLAIN: invalid root cost")
	}
	ratio, reduction, ok := nativeRatio(baseline, plan.Root.TotalCost)
	if !ok {
		return analysis.CandidateCost{}, fmt.Errorf("compare HypoPG candidate with native baseline")
	}
	sort.Strings(ids)
	sort.Strings(designs)
	sort.Strings(suggestionIDs)
	usedIndexes, usedSuggestions := observedHypotheticalIndexes(plan.Root, created)
	return analysis.CandidateCost{
		ID: analysis.SemanticID("hypopg_design_set", ids...), Design: strings.Join(designs, " + "),
		Estimate:  &analysis.CostEstimate{Cost: plan.Root.TotalCost, OutputRows: float64(plan.Root.PlanRows), Confidence: analysis.ConfidenceHigh},
		CostRatio: ratio, CostReductionPercent: reduction, Status: analysis.WhatIfComplete, SuggestionIDs: suggestionIDs,
		ModelCostRatio: &ratio, ModelCostReductionPercent: &reduction, Interpretation: analysis.CostInterpretationRelativeNativePlannerCostOnly,
		UsedHypotheticalIndexes: usedIndexes, UsedHypotheticalSuggestionIDs: usedSuggestions,
	}, nil
}

func observedHypotheticalIndexes(root *pgexplain.PlanNode, created map[string]pgoptimizer.IndexCandidate) (indexes, suggestions []string) {
	var walk func(*pgexplain.PlanNode)
	walk = func(node *pgexplain.PlanNode) {
		if node == nil {
			return
		}
		if candidate, ok := created[node.IndexName]; ok {
			indexes = append(indexes, candidate.Design.Name)
			if candidate.Suggestion != nil && candidate.Suggestion.ID != "" {
				suggestions = append(suggestions, candidate.Suggestion.ID)
			}
			delete(created, node.IndexName)
		}
		for _, child := range node.Children {
			walk(child)
		}
	}
	walk(root)
	sort.Strings(indexes)
	sort.Strings(suggestions)
	return indexes, suggestions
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
	return ratio, (1 - ratio) * 100, validCost(ratio)
}

func validCost(value float64) bool {
	return value >= 0 && !math.IsNaN(value) && !math.IsInf(value, 0)
}
