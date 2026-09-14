package mysql

import (
	"context"
	"fmt"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	sqlgunyu "git.imgo.tv/ft/sql-gunyu"
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
)

// Agent is the main entry point for SQL analysis
type Agent struct {
	opts              *agentOptions
	db                *gorm.DB
	optimizer         *optimizer.Optimizer
	tableCache        *db.TableInfoLayeredCache
	optimizationCache *cost.SharedOptimizationCache
	catalog           *sqli18n.Catalog
}

// NewAgent creates a new Agent with the given DSN and options.
// If WithLocaleCatalog is not provided, it builds an agent-scoped catalog
// that loads built-in common/mysql locales to avoid cross-dialect collisions.
func NewAgent(ctx context.Context, dsn string, opts ...Option) (*Agent, error) {
	options := defaultOptions()
	for _, opt := range opts {
		opt(options)
	}

	// 如果没有schema，从dsn中获取
	if options.schema == "" {
		options.schema = getSchemaFromDSN(dsn)
	}

	catalog, err := buildLocaleCatalog(options)
	if err != nil {
		return nil, err
	}

	connector, err := newDB(dsn)
	if err != nil {
		return nil, err
	}

	agent := &Agent{
		opts:      options,
		db:        connector,
		optimizer: optimizer.NewOptimizerWithConfig(options.optimizeConfig),
		catalog:   catalog,
	}

	if options.tableCache != nil {
		agent.tableCache = db.NewTableInfoLayeredCache(options.tableCache)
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

	dbCtx, err := a.newDBContext(ctx, opts...)
	if err != nil {
		return nil, err
	}

	rows, err := a.optimizer.ExplainRows(dbCtx, sql)
	if err != nil {
		return nil, err
	}

	return &SQLExplainResult{
		SQL:               sql,
		ExplainRowHeaders: optimizer.ExplainRowHeaders(dbCtx),
		ExplainRows:       rows,
	}, nil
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
	dbCtx, err := a.newDBContext(ctx, opts...)
	if err != nil {
		return nil, err
	}
	ro := &requestOptions{}
	for _, fn := range opts {
		fn(ro)
	}
	var ao []optimizer.AnalyzeOption
	if ro.ruleSet != nil {
		ao = append(ao, optimizer.WithAnalyzeRuleSet(ro.ruleSet))
	} else if ro.ruleFilter != nil {
		ao = append(ao, optimizer.WithAnalyzeRuleFilter(*ro.ruleFilter))
	} else if a.opts.ruleSet != nil {
		ao = append(ao, optimizer.WithAnalyzeRuleSet(a.opts.ruleSet))
	}
	return a.optimizer.AnalyzeWithOptions(dbCtx, sql, ao...)
}

// AnalyzeStatic analyzes SQL text without querying database metadata or
// executing EXPLAIN. Its result contains AST-provable Issues but no
// NativeExplain or WhatIf evaluation. The context is accepted for symmetry with
// connected entry points but is not consumed by the current synchronous parser.
func (a *Agent) AnalyzeStatic(ctx context.Context, sql string, opts ...RequestOption) (*optimizer.OptimizeResult, error) {
	_ = ctx

	ro := &requestOptions{}
	for _, fn := range opts {
		fn(ro)
	}
	var ao []optimizer.AnalyzeOption
	if ro.ruleSet != nil {
		ao = append(ao, optimizer.WithAnalyzeRuleSet(ro.ruleSet))
	} else if ro.ruleFilter != nil {
		ao = append(ao, optimizer.WithAnalyzeRuleFilter(*ro.ruleFilter))
	} else if a.opts.ruleSet != nil {
		ao = append(ao, optimizer.WithAnalyzeRuleSet(a.opts.ruleSet))
	}
	return a.optimizer.AnalyzeStatic(
		sql,
		a.resolveLanguage(opts...),
		append(ao, optimizer.WithAnalyzeCatalog(a.catalog))...,
	)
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

// newDBContext creates a new DBContext from the agent's options.
func (a *Agent) newDBContext(ctx context.Context, opts ...RequestOption) (*db.DBContext, error) {
	dbCtx := db.NewDBContextWithTableCache(ctx, a.db, a.tableCache)
	dbCtx.Language = a.resolveLanguage(opts...)
	dbCtx.Schema = a.opts.schema
	dbCtx.SetLocaleCatalog(a.catalog)
	if a.optimizationCache != nil {
		dbCtx.SetContextKV(cost.OptimizationCacheContextKey, a.optimizationCache)
	}

	// 如果未显式设置 charset/collation，则从 schema 获取
	if a.opts.charset != "" {
		dbCtx.Charset = a.opts.charset
	}
	if a.opts.collation != "" {
		dbCtx.Collation = a.opts.collation
	}
	if (dbCtx.Charset == "" || dbCtx.Collation == "") && dbCtx.Schema != "" {
		schemaMeta, err := db.GetSchemaMeta(ctx, a.db, dbCtx.Schema)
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
	// ExplainRowHeaders contains localized column labels for ExplainRows.
	ExplainRowHeaders []string `json:"explainRowHeaders"`
	// ExplainRows contains normalized native EXPLAIN rows in execution order.
	ExplainRows []optimizer.ExplainRow `json:"explainRows"`
}
