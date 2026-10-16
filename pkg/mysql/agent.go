package mysql

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	sqlgunyu "git.imgo.tv/ft/sql-gunyu"
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
	mysqlparser "git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
)

// Agent is the main entry point for SQL analysis
type Agent struct {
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

// NewAgent creates a new Agent with the given DSN and options.
// If WithLocaleCatalog is not provided, it builds an agent-scoped catalog
// that loads built-in common/mysql locales to avoid cross-dialect collisions.
func NewAgent(ctx context.Context, dsn string, opts ...Option) (*Agent, error) {
	options := defaultOptions()
	for _, opt := range opts {
		opt(options)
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

	connector, err := newDB(dsn)
	if err != nil {
		return nil, err
	}
	canonicalizer, err := db.GetRelationCanonicalizer(ctx, connector)
	if err != nil {
		if sqlDB, dbErr := connector.DB(); dbErr == nil {
			_ = sqlDB.Close()
		}
		return nil, fmt.Errorf("initialize MySQL identifier canonicalizer: %w", err)
	}

	agent := &Agent{
		opts: options,
		db:   connector,
		optimizer: optimizer.NewOptimizerWithPolicies(
			config.RulePolicy,
			config.OptimizationConfig,
			config.DiagnosticPolicy,
		),
		catalog:          catalog,
		defaultDatabase:  options.schema,
		canonicalizer:    canonicalizer,
		canonicalizerSet: true,
	}

	if options.tableCache != nil {
		agent.tableCache = db.NewTableInfoLayeredCacheWithCanonicalizer(options.tableCache, canonicalizer)
	}
	if options.optimizationCache != nil {
		agent.optimizationCache, err = cost.NewSharedOptimizationCache(options.optimizationCache)
		if err != nil {
			agent.Close()
			return nil, err
		}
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

func newDB(dsn string) (*gorm.DB, error) {
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{
		Logger: logger.Discard,
	})
	if err != nil {
		return nil, err
	}

	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(5)
	sqlDB.SetMaxIdleConns(1)
	sqlDB.SetConnMaxIdleTime(2 * time.Minute)
	sqlDB.SetConnMaxLifetime(time.Hour)

	return db, nil
}

type analysisRequest struct {
	options         requestOptions
	requestDefault  string
	sessionDatabase string
	language        string
	canonicalizer   relation.Canonicalizer
}

func (a *Agent) canonicalizerSnapshot() relation.Canonicalizer {
	if a != nil && a.canonicalizerSet {
		return a.canonicalizer
	}
	return relation.MustCanonicalizer(1)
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
	req := analysisRequest{canonicalizer: a.canonicalizerSnapshot()}
	for _, opt := range opts {
		if opt != nil {
			opt(&req.options)
		}
	}
	if req.options.ruleSetErr != nil {
		return analysisRequest{}, req.options.ruleSetErr
	}
	req.requestDefault = a.defaultDatabaseSnapshot()
	if req.options.database != "" {
		req.requestDefault = req.options.database
	}
	if req.requestDefault != "" {
		if err := relation.ValidateIdentifier(req.requestDefault); err != nil {
			return analysisRequest{}, fmt.Errorf("request database %q: %w: %w", req.requestDefault, ErrInvalidDatabaseName, err)
		}
	}
	if req.options.language != "" {
		req.language = req.options.language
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

// Close closes the agent and releases resources
func (a *Agent) Close() {
	if a.optimizationCache != nil {
		_ = a.optimizationCache.Close()
	}
	if a.tableCache != nil {
		a.tableCache.Close()
	}
	if a.db != nil {
		db, err := a.db.DB()
		if err == nil {
			db.Close()
		}
	}
}

// Explain executes traditional EXPLAIN and returns normalized, localized plan
// rows without running audit rules or what-if optimization.
func (a *Agent) Explain(ctx context.Context, sql string, opts ...RequestOption) (*SQLExplainResult, error) {
	if err := checkExplainCapability(sql); err != nil {
		return nil, err
	}
	req, err := a.prepareRequest(opts...)
	if err != nil {
		return nil, err
	}
	stmt, parseErr := parseStatement(sql)
	if parseErr != nil && req.requestDefault == "" {
		return nil, ErrDatabaseRequired
	}
	if err := a.resolveSessionDatabase(&req, stmt); err != nil {
		return nil, err
	}
	if a == nil || a.db == nil {
		return nil, errors.New("MySQL Agent has no connection pool")
	}

	var result *SQLExplainResult
	err = a.db.WithContext(ctx).Connection(func(conn *gorm.DB) error {
		if err := useDatabase(conn, req.sessionDatabase); err != nil {
			return fmt.Errorf("switch database %q: %w: %w", req.sessionDatabase, ErrDatabaseSwitchFailed, err)
		}
		dbCtx, err := a.newDBContext(ctx, conn, req)
		if err != nil {
			return err
		}
		rows, err := a.optimizer.ExplainRows(dbCtx, sql)
		if err != nil {
			return err
		}
		result = &SQLExplainResult{
			SQL:               sql,
			Database:          req.requestDefault,
			ExplainRowHeaders: optimizer.ExplainRowHeaders(dbCtx),
			ExplainRows:       rows,
		}
		return nil
	})
	return result, err
}

// Analyze performs connected SQL analysis using AST rules, read-only metadata,
// native EXPLAIN, and internal whole-query what-if planning. It never executes
// the supplied statement or generated DDL/DML suggestions.
//
// The returned NativeExplain contains database-native facts for the current
// physical plan. WhatIf contains Baseline and Candidate estimates in one
// SQL_GUNYU_INTERNAL cost space. Callers must inspect WhatIf.Status before using
// its estimates and must not compare their absolute values with MySQL query_cost.
func (a *Agent) Analyze(ctx context.Context, sql string, opts ...RequestOption) (*optimizer.OptimizeResult, error) {
	req, err := a.prepareRequest(opts...)
	if err != nil {
		return nil, err
	}
	stmt, err := parseStatement(sql)
	if err != nil {
		return nil, err
	}
	if err := a.resolveSessionDatabase(&req, stmt); err != nil {
		return nil, err
	}
	if a == nil || a.db == nil {
		return nil, errors.New("MySQL Agent has no connection pool")
	}

	var result *optimizer.OptimizeResult
	err = a.db.WithContext(ctx).Connection(func(conn *gorm.DB) error {
		if err := useDatabase(conn, req.sessionDatabase); err != nil {
			return fmt.Errorf("switch database %q: %w: %w", req.sessionDatabase, ErrDatabaseSwitchFailed, err)
		}
		dbCtx, err := a.newDBContext(ctx, conn, req)
		if err != nil {
			return err
		}
		result, err = a.optimizer.AnalyzePreparedWithOptions(dbCtx, sql, stmt, a.analyzeOptions(req)...)
		return err
	})
	return result, err
}

// AnalyzeStatic analyzes SQL text without querying database metadata or
// executing EXPLAIN. Its result contains AST-provable Issues but no
// NativeExplain or WhatIf evaluation. The context is accepted for symmetry with
// connected entry points but is not consumed by the current synchronous parser.
func (a *Agent) AnalyzeStatic(ctx context.Context, sql string, opts ...RequestOption) (*optimizer.OptimizeResult, error) {
	_ = ctx
	req, err := a.prepareRequest(opts...)
	if err != nil {
		return nil, err
	}
	result, err := a.optimizer.AnalyzeStatic(
		sql,
		req.language,
		a.analyzeOptions(req)...,
	)
	if errors.Is(err, relation.ErrInvalidIdentifier) {
		return nil, fmt.Errorf("analyze static relation: %w: %w", ErrInvalidDatabaseName, err)
	}
	return result, err
}

func (a *Agent) analyzeOptions(req analysisRequest) []optimizer.AnalyzeOption {
	options := []optimizer.AnalyzeOption{
		optimizer.WithAnalyzeCatalog(a.catalog),
		optimizer.WithAnalyzeDefaultDatabase(req.requestDefault),
		optimizer.WithAnalyzeCanonicalizer(req.canonicalizer),
	}
	if req.options.ruleSet != nil {
		options = append(options, optimizer.WithAnalyzeRuleSet(req.options.ruleSet))
	} else if req.options.ruleFilter != nil {
		options = append(options, optimizer.WithAnalyzeRuleFilter(*req.options.ruleFilter))
	} else if a != nil && a.opts != nil && a.opts.ruleSet != nil {
		options = append(options, optimizer.WithAnalyzeRuleSet(a.opts.ruleSet))
	}
	return options
}

func (a *Agent) ListRules() []optimizer.RuleDescriptor { return optimizer.DefaultRuleCatalog() }

// RenderResult refreshes structured diagnostic messages in another language
// without executing SQL analysis again. The supplied result is mutated.
func (a *Agent) RenderResult(result *optimizer.OptimizeResult, lang string) *optimizer.OptimizeResult {
	return optimizer.RenderResult(result, a.catalog, lang)
}

// RenderMessage renders one persisted optimizer message reference.
func (a *Agent) RenderMessage(ref *optimizer.MessageRef, lang string) string {
	return optimizer.RenderMessage(a.catalog, lang, ref)
}

// InvalidateTableInfoCache removes the sampled metadata entry for one table.
func (a *Agent) InvalidateTableInfoCache(schemaName, tableName string) {
	if a == nil || a.tableCache == nil {
		return
	}
	a.tableCache.InvalidateTable(schemaName, tableName)
}

// InvalidateTableCacheAll removes all cached metadata levels for one table.
func (a *Agent) InvalidateTableCacheAll(schemaName, tableName string) {
	if a == nil || a.tableCache == nil {
		return
	}
	a.tableCache.InvalidateTableAll(schemaName, tableName)
}

// newDBContext creates a request context around the callback's pinned connection.
func (a *Agent) newDBContext(ctx context.Context, conn *gorm.DB, req analysisRequest) (*db.DBContext, error) {
	dbCtx := db.NewDBContextForRequest(ctx, conn, req.requestDefault, req.canonicalizer, a.tableCache)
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
	req := &requestOptions{}
	for _, opt := range opts {
		opt(req)
	}
	if req.language != "" {
		return req.language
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
