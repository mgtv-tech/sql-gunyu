package mysql

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"

	sqlgunyu "git.imgo.tv/ft/sql-gunyu"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
	mysqlparser "git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
	"git.imgo.tv/ft/sql-gunyu/pkg/util"
)

// Agent is the main entry point for SQL analysis
type Agent struct {
	lifecycleMu   sync.Mutex
	active        sync.WaitGroup
	closeDone     chan struct{} // Non-nil once shutdown starts; closed after cleanup.
	initializing  chan struct{}
	retryAfter    time.Time
	initErr       error
	dsn           string
	openResources func(context.Context, string) (*onlineResources, error)

	server            analysis.ServerVersion
	opts              *agentOptions
	db                *gorm.DB
	optimizer         *optimizer.Optimizer
	tableCache        *db.TableInfoLayeredCache
	optimizationCache *cost.SharedOptimizationCache
	catalog           *sqli18n.Catalog

	defaultDatabaseMu sync.RWMutex
	defaultDatabase   string
	canonicalizer     relation.Canonicalizer
	canonicalizerSet  bool
}

// NewAgent validates and freezes local configuration without opening a connection.
// An empty DSN enables offline use. Nonempty malformed DSNs fail immediately;
// connectivity and authentication failures are reported by online requests.
// If WithLocaleCatalog is not provided, it builds an agent-scoped catalog
// that loads built-in common/mysql locales to avoid cross-dialect collisions.
func NewAgent(ctx context.Context, dsn string, opts ...Option) (*Agent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if dsn != "" {
		if _, err := gomysql.ParseDSN(dsn); err != nil {
			return nil, errors.New("invalid MySQL DSN")
		}
	}
	options := defaultOptions()
	for _, opt := range opts {
		if opt != nil {
			opt(options)
		}
	}

	if options.agentConfigErr != nil {
		return nil, options.agentConfigErr
	}
	if options.ruleSetErr != nil {
		return nil, options.ruleSetErr
	}
	config, err := options.agentConfig.Resolve()
	if err != nil {
		return nil, err
	}
	options.agentConfig = config.Clone()
	// An empty explicit option keeps the DSN database as the initial default.
	if options.schema == "" {
		options.schema = getSchemaFromDSN(dsn)
	}
	if options.schema != "" {
		if err := relation.ValidateIdentifier(options.schema); err != nil {
			return nil, fmt.Errorf("default database %q: %w: %w", options.schema, ErrInvalidDatabaseName, err)
		}
	}

	catalog, err := buildLocaleCatalog(options)
	if err != nil {
		return nil, err
	}

	agent := &Agent{
		opts: options,
		dsn:  dsn,
		optimizer: optimizer.NewOptimizerWithPolicies(
			config.RulePolicy,
			config.OptimizationConfig,
			config.DiagnosticPolicy,
		),
		catalog:         catalog,
		defaultDatabase: options.schema,
		canonicalizer:   relation.MustCanonicalizer(0),
	}

	if options.tableCache != nil {
		copy := *options.tableCache
		options.tableCache = &copy
	}
	if options.optimizationCache != nil {
		copy := *options.optimizationCache
		options.optimizationCache = &copy
	}
	if options.ruleSet != nil {
		copy := *options.ruleSet
		copy.Rules = append([]string(nil), copy.Rules...)
		options.ruleSet = &copy
	}

	return agent, nil
}

func getSchemaFromDSN(dsn string) string {
	cfg, err := gomysql.ParseDSN(dsn)
	if err != nil {
		return ""
	}
	return cfg.DBName
}

type analysisRequest struct {
	options            analysis.RequestOptions
	requestDefault     string
	sessionDatabase    string
	language           string
	canonicalizer      relation.Canonicalizer
	canonicalizerKnown bool
}

func (a *Agent) canonicalizerSnapshot() relation.Canonicalizer {
	if a != nil {
		a.lifecycleMu.Lock()
		defer a.lifecycleMu.Unlock()
		if a.canonicalizerSet {
			return a.canonicalizer
		}
	}
	return relation.MustCanonicalizer(0)
}

func (a *Agent) defaultDatabaseSnapshot() string {
	if a == nil {
		return ""
	}
	a.defaultDatabaseMu.RLock()
	value := a.defaultDatabase
	a.defaultDatabaseMu.RUnlock()
	// Preserve compatibility for package-local offline Agents assembled by tests.
	if value == "" && a.opts != nil {
		value = a.opts.schema
	}
	return value
}

func (a *Agent) prepareRequest(opts ...RequestOption) (analysisRequest, error) {
	req := analysisRequest{
		options: analysis.ResolveRequestOptions(opts...),
	}
	a.lifecycleMu.Lock()
	req.canonicalizer, req.canonicalizerKnown = a.canonicalizer, a.canonicalizerSet
	a.lifecycleMu.Unlock()
	if req.options.RuleSelectionError != nil {
		return analysisRequest{}, req.options.RuleSelectionError
	}
	req.requestDefault = a.defaultDatabaseSnapshot()
	if req.options.Database != "" {
		req.requestDefault = req.options.Database
	}
	if req.requestDefault != "" {
		if err := relation.ValidateIdentifier(req.requestDefault); err != nil {
			return analysisRequest{}, fmt.Errorf("request database %q: %w: %w", req.requestDefault, ErrInvalidDatabaseName, err)
		}
	}
	if req.options.Language != "" {
		req.language = req.options.Language
	} else if a != nil && a.opts != nil && a.opts.language != "" {
		req.language = a.opts.language
	} else {
		req.language = "en"
	}
	return req, nil
}

func parseStatement(sql string) (mysqlparser.StmtNode, error) {
	tidbStmt, err := mysqlparser.ParseOneStmt(sql)
	if err != nil {
		return nil, fmt.Errorf("parse SQL failed: %w", err)
	}
	return mysqlparser.ConvertTiDBStmtToCustom(tidbStmt), nil
}

func (a *Agent) resolveSessionDatabase(req *analysisRequest, stmt mysqlparser.StmtNode) error {
	if stmt == nil {
		if req.requestDefault != "" {
			req.sessionDatabase = req.requestDefault
			return nil
		}
		return ErrDatabaseRequired
	}
	vtable, err := explain.NewVirtualTableBuilder().
		WithDefaultDatabase(req.requestDefault).
		WithCanonicalizer(req.canonicalizer).
		BuildVirtualTable(stmt)
	if err != nil {
		if errors.Is(err, relation.ErrInvalidIdentifier) {
			return fmt.Errorf("resolve session database: %w: %w", ErrInvalidDatabaseName, err)
		}
		if req.requestDefault != "" {
			// AST-only statements such as DDL have no VirtualTable representation.
			req.sessionDatabase = req.requestDefault
			return nil
		}
		return fmt.Errorf("resolve session database: %w", ErrDatabaseRequired)
	}
	if req.requestDefault != "" {
		req.sessionDatabase = req.requestDefault
		return nil
	}
	physical := vtable.AllPhysicalTables()
	if len(physical) == 0 {
		return ErrDatabaseRequired
	}
	var canonicalDatabase string
	for _, table := range physical {
		identity := table.RelationIdentity()
		if identity.Key.Database == "" {
			return ErrDatabaseRequired
		}
		if canonicalDatabase != "" && canonicalDatabase != identity.Key.Database {
			return ErrDatabaseRequired
		}
		canonicalDatabase = identity.Key.Database
		display := identity.DisplayDatabase
		if display == "" {
			display = identity.Key.Database
		}
		if err := relation.ValidateIdentifier(display); err != nil {
			return fmt.Errorf("session database %q: %w: %w", display, ErrInvalidDatabaseName, err)
		}
		req.sessionDatabase = display
	}
	if req.sessionDatabase == "" {
		return ErrDatabaseRequired
	}
	return nil
}

func useDatabase(conn *gorm.DB, database string) error {
	quoted, err := relation.QuoteIdentifier(database)
	if err != nil {
		return fmt.Errorf("database %q: %w", database, err)
	}
	if conn == nil {
		return errors.New("nil database connection")
	}
	return conn.Exec("USE " + quoted).Error
}

// UseDatabase validates access on a pinned connection and atomically changes
// the default observed by requests that start after it succeeds.
func (a *Agent) UseDatabase(ctx context.Context, database string) error {
	if err := relation.ValidateIdentifier(database); err != nil {
		return fmt.Errorf("database %q: %w: %w", database, ErrInvalidDatabaseName, err)
	}
	if err := a.accept(ctx); err != nil {
		return err
	}
	defer a.active.Done()
	if err := a.ensureOnline(ctx); err != nil {
		return err
	}

	if a == nil || a.db == nil {
		return fmt.Errorf("database %q: %w: Agent has no connection pool", database, ErrDatabaseSwitchFailed)
	}
	if err := a.db.WithContext(ctx).Connection(func(conn *gorm.DB) error {
		return useDatabase(conn, database)
	}); err != nil {
		return fmt.Errorf("database %q: %w: %w", database, ErrDatabaseSwitchFailed, err)
	}
	a.defaultDatabaseMu.Lock()
	a.defaultDatabase = database
	a.defaultDatabaseMu.Unlock()
	return nil
}

// Close rejects new requests, waits for admitted requests, and releases resources.
// It closes the connection pool, drops in-memory metadata and plan caches, and
// deletes the optimization-cache file when PersistencePath is set.
func (a *Agent) Close() {
	if a == nil {
		return
	}
	a.lifecycleMu.Lock()
	if done := a.closeDone; done != nil {
		a.lifecycleMu.Unlock()
		<-done
		return
	}
	done := make(chan struct{})
	a.closeDone = done
	a.lifecycleMu.Unlock()
	a.active.Wait()
	if a.optimizationCache != nil {
		_ = a.optimizationCache.Close()
	}
	if a.tableCache != nil {
		a.tableCache.Close()
	}
	if a.db != nil {
		if conn, err := a.db.DB(); err == nil {
			_ = conn.Close()
		}
	}
	close(done)
}

// Analyze performs connected SQL analysis using AST rules, read-only metadata,
// native EXPLAIN, and internal whole-query what-if planning. It never executes
// the supplied statement or generated DDL/DML suggestions.
//
// The report keeps the native plan separate from internally modeled cost
// comparisons. Callers must inspect each evaluation's status and the declared
// model identity before using its estimates.
func (a *Agent) Analyze(ctx context.Context, sql string, opts ...RequestOption) (*analysis.AnalyzeResult, error) {
	if err := a.accept(ctx); err != nil {
		return nil, err
	}
	defer a.active.Done()
	return a.analyzeUnified(ctx, sql, false, opts...)
}

// AnalyzeStatic analyzes SQL text without querying database metadata or
// executing EXPLAIN. Its report contains AST-provable issues and no native plan
// or modeled whole-query evaluation. The context is accepted for symmetry with
// connected entry points but is not consumed by the synchronous parser.
func (a *Agent) AnalyzeStatic(ctx context.Context, sql string, opts ...RequestOption) (*analysis.AnalyzeResult, error) {
	if err := a.accept(ctx); err != nil {
		return nil, err
	}
	defer a.active.Done()
	return a.analyzeUnified(ctx, sql, true, opts...)
}

func (a *Agent) analyzeOptions(req analysisRequest) []optimizer.AnalyzeOption {
	options := []optimizer.AnalyzeOption{
		optimizer.WithAnalyzeCatalog(a.catalog),
		optimizer.WithAnalyzeServerMajor(a.ServerVersion().Major),
		optimizer.WithAnalyzeReport(analysis.AnalysisContext{
			EngineVersion: a.ServerVersion().Raw,
			Profile:       a.VersionProfile(),
			Capabilities:  a.Capabilities(),
		}, req.options),
		optimizer.WithAnalyzeDefaultDatabase(req.requestDefault),
		optimizer.WithAnalyzeCanonicalizer(req.canonicalizer),
	}
	if !req.canonicalizerKnown {
		options = append(options, optimizer.WithAnalyzeUnprobedServer())
	}

	if len(req.options.RuleNames) > 0 {
		options = append(options, optimizer.WithAnalyzeRuleSet(&optimizer.RuleSet{
			Name:  "request",
			Rules: append([]string(nil), req.options.RuleNames...),
		}))
	} else if a != nil && a.opts != nil && a.opts.ruleSet != nil {
		options = append(options, optimizer.WithAnalyzeRuleSet(a.opts.ruleSet))
	}
	return options
}

func (a *Agent) ListRules() []optimizer.RuleDescriptor { return optimizer.DefaultRuleCatalog() }

// InvalidateTableInfoCache removes the sampled metadata entry for one table.
func (a *Agent) InvalidateTableInfoCache(schemaName, tableName string) {
	if a == nil {
		return
	}
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()
	if a.closeDone != nil {
		return
	}
	if a == nil || a.tableCache == nil {
		return
	}
	a.tableCache.InvalidateTable(schemaName, tableName)
}

// InvalidateTableCacheAll removes all cached metadata levels for one table.
func (a *Agent) InvalidateTableCacheAll(schemaName, tableName string) {
	if a == nil {
		return
	}
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()
	if a.closeDone != nil {
		return
	}
	if a == nil || a.tableCache == nil {
		return
	}
	a.tableCache.InvalidateTableAll(schemaName, tableName)
}

// newDBContext creates a request context around the callback's pinned connection.
func (a *Agent) newDBContext(ctx context.Context, conn *gorm.DB, req analysisRequest) (*db.DBContext, error) {
	version := util.ParseVersion(a.ServerVersion().Raw)
	var dbCtx *db.DBContext
	if version.IsValid() {
		dbCtx = db.NewDBContextForRequestWithVersion(ctx, conn, req.requestDefault, req.canonicalizer, a.tableCache, version)
	} else {
		// Legacy package-local Agents may attach a pool without initialization.
		dbCtx = db.NewDBContextForRequest(ctx, conn, req.requestDefault, req.canonicalizer, a.tableCache)
	}
	dbCtx.Language = req.language
	dbCtx.SetLocaleCatalog(a.catalog)
	if a.optimizationCache != nil {
		dbCtx.SetContextKV(cost.OptimizationCacheContextKey, a.optimizationCache)
	}

	if a.opts != nil && a.opts.charset != "" {
		dbCtx.Charset = a.opts.charset
	}
	if a.opts != nil && a.opts.collation != "" {
		dbCtx.Collation = a.opts.collation
	}
	if (dbCtx.Charset == "" || dbCtx.Collation == "") && req.sessionDatabase != "" {
		schemaMeta, err := db.GetSchemaMeta(ctx, conn, req.sessionDatabase)
		if err != nil {
			return nil, err
		}
		if dbCtx.Charset == "" {
			dbCtx.Charset = schemaMeta.Character
		}
		if dbCtx.Collation == "" {
			dbCtx.Collation = schemaMeta.Collation
		}
	}
	return dbCtx, nil
}

func (a *Agent) resolveLanguage(opts ...RequestOption) string {
	options := analysis.ResolveRequestOptions(opts...)
	if options.Language != "" {
		return options.Language
	}
	if a != nil && a.opts != nil && a.opts.language != "" {
		return a.opts.language
	}
	return "en"
}

func buildLocaleCatalog(options *agentOptions) (*sqli18n.Catalog, error) {
	if options != nil && options.localeCatalog != nil {
		return options.localeCatalog, nil
	}

	// Create an agent-scoped catalog that only loads common + mysql built-ins
	// to avoid cross-dialect key collisions in the shared default catalog.
	catalog, err := sqlgunyu.NewCatalog(
		sqlgunyu.WithDialects(sqlgunyu.DialectMySQL),
	)
	if err != nil {
		return nil, fmt.Errorf("load mysql built-in translations failed: %w", err)
	}

	if options != nil && len(options.translationFiles) > 0 {
		if err := catalog.LoadTranslateFiles(options.translationFiles...); err != nil {
			return nil, fmt.Errorf("load translation files failed: %w", err)
		}
	}
	return catalog, nil
}

// SQLExplainResult contains normalized rows returned by traditional EXPLAIN.
type SQLExplainResult struct {
	// SQL is the original statement supplied by the caller.
	SQL string `json:"sql"`
	// Database is the request default database used for this request.
	Database string `json:"database,omitempty"`
	// ExplainRowHeaders contains localized column labels for ExplainRows.
	ExplainRowHeaders []string `json:"explainRowHeaders"`
	// ExplainRows contains normalized native EXPLAIN rows in execution order.
	ExplainRows []optimizer.ExplainRow `json:"explainRows"`
}
