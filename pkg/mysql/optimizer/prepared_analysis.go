package optimizer

import (
	"context"
	"errors"
	"strings"
	"sync"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
)

// PreparedAnalysis bridges offline checks and a caller-owned pinned connection.
// Continue consumes it at most once. Facts and rows are invocation-owned; callers
// must not mutate them or read them concurrently with Continue.
type PreparedAnalysis struct {
	mu               sync.Mutex
	continued        bool
	optimizer        *Optimizer
	options          *analyzeOptions
	context          context.Context
	stmt             parser.StmtNode
	facts            *OptimizeResult
	results          []*RuleResult
	completedChecks  map[string]bool
	onlineContext    *AnalyzeContext
	onlineFactsReady bool
	rows             []ExplainRow
	explainErr       error
}

// PrepareAnalysis parses and executes shared AST checks without opening a connection.
func (o *Optimizer) PrepareAnalysis(ctx context.Context, sql, lang string, options ...AnalyzeOption) (*PreparedAnalysis, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p := &PreparedAnalysis{optimizer: o, context: ctx, options: &analyzeOptions{}}
	for _, option := range options {
		if option != nil {
			option(p.options)
		}
	}
	var err error
	p.facts, err = o.analyzeStaticFacts(sql, lang, p.options, p.options.catalog, p)
	if err != nil {
		return nil, err
	}
	return p, nil
}

// StaticFacts returns the completed offline facts before continuation.
func (p *PreparedAnalysis) StaticFacts() *OptimizeResult { return p.facts }

// OnlineApplicable reports whether native plan and cost stages support this AST.
func (p *PreparedAnalysis) OnlineApplicable() bool { return supportsExplainAnalysis(p.stmt) }

// ExplainArtifact returns the traditional rows collected by Continue, without I/O.
func (p *PreparedAnalysis) ExplainArtifact() ([]ExplainRow, error) { return p.rows, p.explainErr }

// OnlineFactsAvailable reports whether Continue returned newly bound online facts,
// rather than its static fallback. Read it only after Continue has returned.
func (p *PreparedAnalysis) OnlineFactsAvailable() bool { return p.onlineFactsReady }

// Continue runs online checks on a pinned connection using the original deadline.
// A non-nil result may accompany an error; callers must retain completed evidence.
func (p *PreparedAnalysis) Continue(dbCtx *db.DBContext) (*OptimizeResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.continued {
		return nil, errors.New("analysis continuation already consumed")
	}
	p.continued = true
	if err := p.context.Err(); err != nil {
		return p.facts, err
	}
	if dbCtx == nil {
		return p.facts, errors.New("analysis continuation requires a database context")
	}
	if p.options.canonicalizerSet && dbCtx.Canonicalizer().Mode() != p.options.canonicalizer.Mode() {
		return p.facts, errors.New("analysis continuation identifier semantics mismatch")
	}
	if !p.OnlineApplicable() {
		return p.facts, nil
	}
	p.rows, p.explainErr = p.optimizer.ExplainRows(dbCtx, p.facts.SQL)
	if p.rows == nil && p.explainErr == nil {
		p.rows = []ExplainRow{}
	}
	if err := p.context.Err(); err != nil {
		return p.facts, err
	}
	result, err := p.optimizer.analyzePreparedWithOptions(dbCtx, p.facts.SQL, p.stmt, p.options, p)
	if result == nil {
		return p.facts, err
	}
	p.onlineFactsReady = true
	result.Sort()
	return result, err
}

// Enrichment consumes recorded syntax facts; it does not rerun AST checks.
func (p *PreparedAnalysis) enrichStaticResults(ctx *AnalyzeContext) []*RuleResult {
	for _, result := range p.results {
		if result == nil {
			continue
		}
		for i := range result.conditionFacts {
			fact := &result.conditionFacts[i]
			if info := ctx.TableInfo(fact.RelationKey); info != nil {
				fact.ExistingIndexColumns = existingIndexNamesForColumn(info, fact.Column)
			}
		}
		for i := range result.joinOnFacts {
			fact := &result.joinOnFacts[i]
			fact.Bound, fact.ExistingIndexColumns = false, nil
			bindJoinOnFact(ctx, fact, fact.RelationKey.Database, fact.Table, fact.Alias, fact.Column)
		}
		retained := result.Issues[:0]
		for _, issue := range result.Issues {
			if issue.Type == IssueOrderByMixedAscDesc && ctx.DBCtx.Version.GEV8() {
				continue
			}
			if issue.Type == IssueWhereNoWhere {
				enrichNoWhere(ctx, issue)
			}
			retained = append(retained, issue)
		}
		result.Issues = retained
	}
	return p.results
}

func enrichNoWhere(ctx *AnalyzeContext, issue *Issue) {
	key, ok := ctx.relationKeyForName(issue.Database, firstNonEmpty(issue.TableAlias, issue.Table))
	if !ok {
		return
	}
	info := ctx.TableInfo(key)
	if info == nil {
		return
	}
	rows := info.GetTableRows()
	args := map[string]any{"Table": issue.Table, "Rows": rows}
	threshold := resolvedDiagnosticPolicy(ctxDiagnosticPolicy(ctx)).Thresholds.LargeTableRows
	if rows > 0 && rows < threshold {
		issue.Severity = analysis.SeverityNotice
		issue.Detail, issue.DetailRef = localized(ctx, OptWhereNoWhereSmallTableDetail, args)
	} else if rows >= threshold {
		issue.Severity = analysis.SeverityError
		issue.Detail, issue.DetailRef = localized(ctx, OptWhereNoWhereLargeTableDetail, args)
	}
}

// OnlineEvidenceStatus exposes collection outcomes without leaking driver errors.
func (p *PreparedAnalysis) OnlineEvidenceStatus() (metadata, explain string) {
	metadata, explain = analysis.ExecutionStatusSkipped, analysis.ExecutionStatusSkipped
	// Traditional rows can outlive a cancelled or failed online-context setup.
	if p.rows != nil && p.explainErr == nil {
		explain = analysis.ExecutionStatusPartial
	} else if p.explainErr != nil {
		explain = analysis.ExecutionStatusFailed
	}
	c := p.onlineContext
	if c == nil {
		return
	}
	if c.PeekTableInfos() != nil {
		metadata = analysis.ExecutionStatusCompleted
	}
	if len(c.AllPhyTables) == 0 {
		metadata = analysis.ExecutionStatusNotApplicable
	}
	for _, warning := range c.Warnings {
		if strings.Contains(warning.Code, "METADATA") {
			metadata = analysis.ExecutionStatusPartial
		}
	}
	if c.fetchTableErr != nil {
		metadata = analysis.ExecutionStatusFailed
	}
	if c.PeekExplainJSON() != nil && p.rows != nil && p.explainErr == nil {
		explain = analysis.ExecutionStatusCompleted
	} else if c.PeekExplainJSON() != nil || (p.rows != nil && p.explainErr == nil) {
		explain = analysis.ExecutionStatusPartial
	} else if c.fetchExplainErr != nil || p.explainErr != nil {
		explain = analysis.ExecutionStatusFailed
	}
	return
}

// BindCanonicalizer adopts observed server semantics before continuation. Static
// preparation uses case-preserving keys; online context construction rebinds the
// original AST. This method does not rerun completed syntax checks.
func (p *PreparedAnalysis) BindCanonicalizer(c relation.Canonicalizer) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.continued {
		return errors.New("analysis continuation already consumed")
	}
	if p.options.canonicalizerSet && p.options.canonicalizer.Mode() != relation.CaseSensitive && p.options.canonicalizer.Mode() != c.Mode() {
		return errors.New("cannot recover original identifiers from folded static bindings")
	}
	p.options.canonicalizer, p.options.canonicalizerSet = c, true
	for _, result := range p.results {
		if result == nil {
			continue
		}
		for i := range result.conditionFacts {
			f := &result.conditionFacts[i]
			f.RelationKey = c.Key(f.RelationKey.Database, f.RelationKey.Table)
		}
		for i := range result.joinOnFacts {
			f := &result.joinOnFacts[i]
			f.RelationKey = c.Key(f.RelationKey.Database, f.RelationKey.Table)
		}
		for i := range result.orderingFacts {
			f := &result.orderingFacts[i]
			f.RelationKey = c.Key(f.RelationKey.Database, f.RelationKey.Table)
		}
	}
	return nil
}
