package optimizer

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// PreparedAnalysis bridges offline checks and online database evidence
// collection. Either Continue or the CollectOnlineSessionEvidence +
// CollectOnlineMetadata + FinishOnline sequence (or CollectOnlineEvidence +
// FinishOnline) consumes it at most once. Facts and rows are invocation-owned;
// callers must not mutate them or read them concurrently with online continuation.
type PreparedAnalysis struct {
	mu                sync.Mutex
	continued         bool
	sessionCollected  bool
	metadataCollected bool
	finished          bool
	optimizer         *Optimizer
	options           *analyzeOptions
	context           context.Context
	stmt              parser.StmtNode
	facts             *OptimizeResult
	results           []*RuleResult
	completedChecks   map[string]bool
	onlineDBCtx       *db.DBContext
	onlineContext     *AnalyzeContext
	rawExplain        precollectedExplain
	onlineFallback    bool
	onlineCollectErr  error
	onlineFactsReady  bool
	rows              []ExplainRow
	explainErr        error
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

// OnlineApplicable reports whether native plan and cost stages support this AST
// and SQL text safely under the read-only EXPLAIN boundary.
func (p *PreparedAnalysis) OnlineApplicable() bool {
	if p == nil || p.facts == nil || !supportsExplainAnalysis(p.stmt) {
		return false
	}
	return explain.ValidateExplainSQL(p.facts.SQL) == nil
}

// ExplainArtifact returns the traditional rows collected by Continue, without I/O.
func (p *PreparedAnalysis) ExplainArtifact() ([]ExplainRow, error) { return p.rows, p.explainErr }

// SessionExplainError returns the native EXPLAIN error captured during
// CollectOnlineSessionEvidence, preferring EXPLAIN FORMAT=JSON over
// traditional EXPLAIN when both failed.
func (p *PreparedAnalysis) SessionExplainError() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.rawExplain.err != nil {
		return p.rawExplain.err
	}
	return p.explainErr
}

// ResetSessionCollectionForRetry clears session-stage state so the caller can
// retry CollectOnlineSessionEvidence on a fresh pinned connection after a
// transient broken-connection failure. It returns false once metadata
// collection or online finalization has begun.
func (p *PreparedAnalysis) ResetSessionCollectionForRetry() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.metadataCollected || p.finished {
		return false
	}
	p.continued = false
	p.sessionCollected = false
	p.onlineDBCtx = nil
	p.onlineFallback = false
	p.onlineCollectErr = nil
	p.rawExplain = precollectedExplain{}
	p.rows = nil
	p.explainErr = nil
	return true
}

// OnlineFactsAvailable reports whether Continue returned newly bound online facts,
// rather than its static fallback. Read it only after Continue has returned.
func (p *PreparedAnalysis) OnlineFactsAvailable() bool { return p.onlineFactsReady }

// Continue runs online checks on a pinned connection using the original deadline.
// A non-nil result may accompany an error; callers must retain completed evidence.
func (p *PreparedAnalysis) Continue(dbCtx *db.DBContext) (*OptimizeResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.continued || p.sessionCollected {
		return nil, errors.New("analysis continuation already consumed")
	}
	p.continued = true
	p.sessionCollected = true
	p.metadataCollected = true
	if err := p.context.Err(); err != nil {
		p.onlineCollectErr = err
		return p.facts, err
	}
	if dbCtx == nil {
		p.onlineCollectErr = errors.New("analysis continuation requires a database context")
		return p.facts, p.onlineCollectErr
	}
	if p.options.canonicalizerSet && dbCtx.Canonicalizer().Mode() != p.options.canonicalizer.Mode() {
		p.onlineCollectErr = errors.New("analysis continuation identifier semantics mismatch")
		return p.facts, p.onlineCollectErr
	}
	p.onlineDBCtx = dbCtx
	if !p.OnlineApplicable() {
		p.onlineFallback = true
		return p.finishOnlineLocked()
	}
	p.rows, p.explainErr = p.optimizer.ExplainRows(dbCtx, p.facts.SQL)
	if p.rows == nil && p.explainErr == nil {
		p.rows = []ExplainRow{}
	}
	if err := p.context.Err(); err != nil {
		p.onlineCollectErr = err
		return p.facts, err
	}
	ctx, fallback, err := p.optimizer.prepareOnlineContext(dbCtx, p.facts.SQL, p.stmt, p.options, p, nil)
	if err != nil {
		p.onlineCollectErr = err
		return p.facts, err
	}
	p.onlineContext = ctx
	p.onlineFallback = fallback
	return p.finishOnlineLocked()
}

// CollectOnlineSessionEvidence executes ONLY the session-dependent reads
// (traditional EXPLAIN, EXPLAIN FORMAT=JSON, and session-scoped
// @@optimizer_switch / @@SESSION.max_heap_table_size) on the caller's pinned
// connection and detaches that connection before returning so the caller can
// release it back to the pool immediately.
func (p *PreparedAnalysis) CollectOnlineSessionEvidence(dbCtx *db.DBContext) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.collectOnlineSessionEvidenceLocked(dbCtx)
}

// CollectOnlineMetadata builds the online AnalyzeContext against an unpinned
// pool handle (attached by the caller via dbCtx.AttachPool), binds the
// precollected EXPLAIN FORMAT=JSON result, and loads required table metadata
// and statistics through the shared layered cache singleflight.
func (p *PreparedAnalysis) CollectOnlineMetadata() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.collectOnlineMetadataLocked()
}

// CollectOnlineEvidence runs both session evidence collection and metadata
// loading against dbCtx, then freezes metadata DB access while retaining a
// read-only global cost config loader.
func (p *PreparedAnalysis) CollectOnlineEvidence(dbCtx *db.DBContext) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if dbCtx == nil {
		p.onlineCollectErr = errors.New("analysis continuation requires a database context")
		return p.onlineCollectErr
	}
	poolDB := dbCtx.GetDB()
	if err := p.collectOnlineSessionEvidenceLocked(dbCtx); err != nil {
		return err
	}
	dbCtx.AttachPool(poolDB)
	err := p.collectOnlineMetadataLocked()
	dbCtx.FreezeMetadataForOffline(poolDB)
	return err
}

// FinishOnline runs dynamic rules, post-processors, and whole-query what-if
// evaluation using the collected evidence. Table metadata reads are frozen;
// global cost constants (mysql.server_cost, mysql.engine_cost, sort_buffer_size)
// are loaded lazily at most once via sync.Once only if a cost consumer needs them.
func (p *PreparedAnalysis) FinishOnline() (*OptimizeResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.finishOnlineLocked()
}

func (p *PreparedAnalysis) collectOnlineSessionEvidenceLocked(dbCtx *db.DBContext) error {
	if p.continued || p.sessionCollected {
		return errors.New("analysis continuation already consumed")
	}
	p.continued = true
	p.sessionCollected = true
	if dbCtx != nil {
		defer dbCtx.DetachPinnedConnection()
	}
	if err := p.context.Err(); err != nil {
		p.onlineCollectErr = err
		return err
	}
	if dbCtx == nil {
		p.onlineCollectErr = errors.New("analysis continuation requires a database context")
		return p.onlineCollectErr
	}
	if p.options.canonicalizerSet && dbCtx.Canonicalizer().Mode() != p.options.canonicalizer.Mode() {
		p.onlineCollectErr = errors.New("analysis continuation identifier semantics mismatch")
		return p.onlineCollectErr
	}
	p.onlineDBCtx = dbCtx
	if !p.OnlineApplicable() {
		p.onlineFallback = true
		p.metadataCollected = true
		return nil
	}
	p.rows, p.explainErr = p.optimizer.ExplainRows(dbCtx, p.facts.SQL)
	if p.rows == nil && p.explainErr == nil {
		p.rows = []ExplainRow{}
	}
	if err := p.context.Err(); err != nil {
		p.onlineCollectErr = err
		return err
	}
	explainRes, explainErr := executeExplainJSON(dbCtx, p.facts.SQL)
	p.rawExplain = precollectedExplain{done: true, result: explainRes, err: explainErr}
	if err := p.context.Err(); err != nil {
		p.onlineCollectErr = err
		return err
	}
	if explainErr == nil && p.optimizer.hasPendingMetadataOrDynamicRules(p.options, p.completedChecks) {
		defaultSchema := dbCtx.Schema
		if p.options != nil && p.options.defaultDatabase != "" {
			defaultSchema = p.options.defaultDatabase
		}
		if stmtNeedsOptimizerSession(p.stmt, dbCtx, defaultSchema) {
			dbCtx.SnapshotOptimizerSession()
		}
	}
	if err := p.context.Err(); err != nil {
		p.onlineCollectErr = err
		return err
	}
	return nil
}

func (p *PreparedAnalysis) collectOnlineMetadataLocked() error {
	if !p.sessionCollected {
		return errors.New("online session evidence was not collected")
	}
	if p.metadataCollected {
		return nil
	}
	p.metadataCollected = true
	if p.onlineCollectErr != nil {
		return p.onlineCollectErr
	}
	if !p.OnlineApplicable() || p.onlineFallback {
		return nil
	}
	if err := p.context.Err(); err != nil {
		p.onlineCollectErr = err
		return err
	}
	ctx, fallback, err := p.optimizer.prepareOnlineContext(p.onlineDBCtx, p.facts.SQL, p.stmt, p.options, p, &p.rawExplain)
	if err != nil {
		p.onlineCollectErr = err
		return err
	}
	p.onlineContext = ctx
	p.onlineFallback = fallback
	if !fallback {
		p.optimizer.collectOnlineMetadata(ctx, p)
	}
	return nil
}

func (p *PreparedAnalysis) finishOnlineLocked() (*OptimizeResult, error) {
	if !p.sessionCollected {
		return p.facts, errors.New("online evidence was not collected")
	}
	if p.finished {
		return nil, errors.New("analysis continuation already finished")
	}
	p.finished = true
	if p.onlineCollectErr != nil {
		return p.facts, p.onlineCollectErr
	}
	if !p.OnlineApplicable() {
		return p.facts, nil
	}
	if p.onlineFallback {
		result, err := p.optimizer.analyzeUnsupportedOnline(p.onlineDBCtx, p.facts.SQL, p.stmt, p.options)
		if result == nil {
			return p.facts, err
		}
		p.onlineFactsReady = true
		result.Sort()
		return result, err
	}
	if p.onlineContext == nil {
		return p.facts, nil
	}
	result, err := p.optimizer.finishPreparedOnlineContext(p.onlineContext, p.facts.SQL, p)
	if result == nil {
		return p.facts, err
	}
	p.onlineFactsReady = true
	result.Sort()
	return result, err
}

func (p *PreparedAnalysis) needsMetadataEnrichment() bool {
	if p == nil {
		return false
	}
	for _, res := range p.results {
		if res == nil {
			continue
		}
		if len(res.conditionFacts) > 0 || len(res.joinOnFacts) > 0 {
			return true
		}
		for _, issue := range res.Issues {
			if issue != nil && issue.Type == IssueWhereNoWhere {
				return true
			}
		}
	}
	return false
}

// Enrichment consumes recorded syntax facts; it does not rerun AST checks.
func (p *PreparedAnalysis) enrichStaticResults(ctx *AnalyzeContext) []*RuleResult {
	for _, result := range p.results {
		if result == nil {
			continue
		}
		for i := range result.conditionFacts {
			fact := &result.conditionFacts[i]
			fact.Bound, fact.ExistingIndexColumns = false, nil
			rebindConditionFact(ctx, fact)
			if len(fact.ExistingIndexColumns) == 0 {
				if info := ctx.TableInfo(fact.RelationKey); info != nil {
					fact.ExistingIndexColumns = existingIndexNamesForColumn(info, fact.Column)
				}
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
