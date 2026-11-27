package optimizer

import (
	"context"
	"errors"
	"sort"
	"sync"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// StaticEnricher augments already completed syntax findings with online facts.
// It must not rerun the syntax checks or mutate shared rule-owned state.
type StaticEnricher interface {
	EnrichStatic(*AnalyzeContext, []*analysis.Issue) []*analysis.Issue
}

// PreparedAnalysis retains completed syntax checks for exactly one continuation.
// StaticFacts and the supplied AST are invocation-owned; do not mutate or read
// them concurrently with Continue. No method opens a database connection.
type PreparedAnalysis struct {
	mu        sync.Mutex
	continued bool
	registry  *Registry
	request   context.Context
	evidence  AnalyzeContext
	completed map[string][]*analysis.Issue
	static    []*analysis.Issue
}

// PrepareAnalysis executes syntax checks once, retaining completed work even
// when cancellation interrupts later checks. The caller owns parsing and I/O.
func (registry *Registry) PrepareAnalysis(ctx context.Context, evidence *AnalyzeContext) (*PreparedAnalysis, error) {
	if registry == nil || evidence == nil || evidence.Statement == nil {
		return nil, errors.New("PostgreSQL preparation requires an AST and registry")
	}
	if err := registry.Validate(); err != nil {
		return nil, err
	}
	p := &PreparedAnalysis{registry: registry, request: ctx, evidence: *evidence, completed: make(map[string][]*analysis.Issue)}
	// Deliberately exclude online evidence from the static stage.
	p.evidence.Bound, p.evidence.Relations, p.evidence.Plan, p.evidence.SpecialIndexes = nil, nil, nil, nil
	p.evidence.DiagnosticPolicy = registry.diagnosticPolicy.Clone()
	for _, rule := range registry.rules {
		if err := ctx.Err(); err != nil {
			p.finishStatic()
			return p, err
		}
		if ruleDisabled(registry.rulePolicy.DisabledRules, rule.Name()) || rule.Requirements() != RequiresAST {
			continue
		}
		issues := rule.Analyze(&p.evidence)
		p.completed[rule.Name()] = issues
		p.static = append(p.static, issues...)
	}
	p.finishStatic()
	return p, ctx.Err()
}

func (p *PreparedAnalysis) finishStatic() {
	p.static = finalizeIssues(coordinateDiagnosticIssues(&p.evidence, p.static), p.registry.rulePolicy, p.evidence.DiagnosticPolicy.Severity)
}

// StaticFacts returns the completed, deterministically ordered syntax findings.
func (p *PreparedAnalysis) StaticFacts() []*analysis.Issue { return p.static }

// PendingRequirements reports the distinct dependencies of uncompleted,
// enabled checks. Callers that opt into selected-rule evidence collection can
// avoid unused sources; the Agent's default complete-report policy is unchanged.
// Static enrichers consume already available evidence and do not request extra
// sources merely because a syntax finding exists.
func (p *PreparedAnalysis) PendingRequirements() []Requirement {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.continued || p.request.Err() != nil {
		return nil
	}
	seen := map[Requirement]bool{}
	for _, rule := range p.registry.rules {
		if ruleDisabled(p.registry.rulePolicy.DisabledRules, rule.Name()) {
			continue
		}
		if _, completed := p.completed[rule.Name()]; completed {
			continue
		}
		seen[rule.Requirements()] = true
	}
	result := make([]Requirement, 0, len(seen))
	for requirement := range seen {
		result = append(result, requirement)
	}
	sort.Slice(result, func(i, j int) bool { return result[i] < result[j] })
	return result
}

// Continue consumes the preparation and runs pending online checks with the
// original context. A non-nil result accompanying an error retains prior facts.
func (p *PreparedAnalysis) Continue(evidence *AnalyzeContext) ([]*analysis.Issue, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.continued {
		return nil, errors.New("PostgreSQL analysis continuation already consumed")
	}
	p.continued = true
	if err := p.request.Err(); err != nil {
		return p.static, err
	}
	if evidence == nil || evidence.Statement != p.evidence.Statement {
		return p.static, errors.New("PostgreSQL continuation requires the original parsed statement")
	}
	resolved := *evidence
	resolved.Language, resolved.Catalog, resolved.DiagnosticPolicy = p.evidence.Language, p.evidence.Catalog, p.evidence.DiagnosticPolicy
	var issues []*analysis.Issue
	finish := func() []*analysis.Issue {
		return finalizeIssues(coordinateDiagnosticIssues(&resolved, issues), p.registry.rulePolicy, resolved.DiagnosticPolicy.Severity)
	}
	// Append all completed syntax evidence before checking cancellation again.
	for _, rule := range p.registry.rules {
		if old, ok := p.completed[rule.Name()]; ok {
			if enrich, ok := rule.(StaticEnricher); ok {
				old = enrich.EnrichStatic(&resolved, old)
			}
			issues = append(issues, old...)
		}
	}
	for _, rule := range p.registry.rules {
		if err := p.request.Err(); err != nil {
			return finish(), err
		}
		if _, completed := p.completed[rule.Name()]; completed || ruleDisabled(p.registry.rulePolicy.DisabledRules, rule.Name()) {
			continue
		}
		if !requirementAvailable(rule.Requirements(), &resolved) {
			continue
		}
		issues = append(issues, rule.Analyze(&resolved)...)
	}
	return finish(), p.request.Err()
}
