// Package postgres provides the PostgreSQL adapter entry point.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	sqlgunyu "git.imgo.tv/ft/sql-gunyu"
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	sqlfacts "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/facts"
	sqlmeta "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/meta"
	postgrescost "git.imgo.tv/ft/sql-gunyu/pkg/postgres/cost"
	postgresdb "git.imgo.tv/ft/sql-gunyu/pkg/postgres/db"
	postgresexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgres/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgres/optimizer"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgres/parser"
	"gorm.io/gorm"
)

// ErrNotImplemented is returned by PostgreSQL adapter methods that are planned
// for later phases of the PostgreSQL support roadmap.
var ErrNotImplemented = errors.New("postgresql support method is not implemented in the current phase")

// Agent is the PostgreSQL adapter entry point.
type Agent struct {
	opts      *agentOptions
	db        *gorm.DB
	optimizer *optimizer.Optimizer
	catalog   *sqli18n.Catalog
}

// NewAgent creates a PostgreSQL adapter shell.
func NewAgent(ctx context.Context, dsn string, opts ...Option) (*Agent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	options := defaultOptions()
	for _, opt := range opts {
		opt(options)
	}
	if options.schema == "" {
		options.schema = "public"
	}

	catalog, err := buildLocaleCatalog(options)
	if err != nil {
		return nil, err
	}

	var connector *gorm.DB
	if strings.TrimSpace(dsn) != "" {
		connector, err = postgresdb.Open(dsn)
		if err != nil {
			return nil, err
		}
	}

	return &Agent{
		opts:      options,
		db:        connector,
		optimizer: optimizer.NewOptimizerWithConfig(options.optimizeConfig),
		catalog:   catalog,
	}, nil
}

// Close releases resources held by the agent.
func (a *Agent) Close() {
	if a == nil || a.db == nil {
		return
	}
	sqlDB, err := a.db.DB()
	if err == nil {
		_ = sqlDB.Close()
	}
}

// ExplainSQL runs PostgreSQL EXPLAIN FORMAT JSON without ANALYZE.
func (a *Agent) ExplainSQL(ctx context.Context, sql string, opts ...RequestOption) (*SQLExplainResult, error) {
	_ = opts
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := parser.ParseOneStmt(sql); err != nil {
		return nil, err
	}
	return postgresexplain.Explain(ctx, a.db, sql)
}

// Audit runs PostgreSQL static analysis and attaches the current planner cost.
func (a *Agent) Audit(ctx context.Context, sql string, opts ...RequestOption) (*optimizer.OptimizeResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	req := resolveRequestOptions(opts...)

	facts, err := parser.ExtractFacts(sql)
	if err != nil {
		return nil, err
	}
	explainResult, err := postgresexplain.Explain(ctx, a.db, sql)
	if err != nil {
		return nil, err
	}

	tables, err := a.collectTableInfos(ctx, facts)
	if err != nil {
		return nil, err
	}

	report := a.optimizerFacade().Analyze(sql, facts, explainResult.NormalizedPlan, tables,
		optimizer.WithAnalyzeLocale(a.catalog, a.resolveLanguage(opts...)),
		optimizer.WithRuleSelector(req.ruleSelector))
	report.CurrentCost = postgrescost.CurrentCost(explainResult.NormalizedPlan)
	if report.Meta == nil {
		report.Meta = make(map[string]any)
	}
	report.Meta["phase"] = "postgresql_dynamic_rules"
	return report, nil
}

// AnalyzeAST parses PostgreSQL SQL and runs Phase 4 static checks.
func (a *Agent) AnalyzeAST(ctx context.Context, sql string, opts ...RequestOption) (*optimizer.OptimizeResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	req := resolveRequestOptions(opts...)

	facts, err := parser.ExtractFacts(sql)
	if err != nil {
		return nil, err
	}
	return a.optimizer.AnalyzeFacts(sql, facts,
		optimizer.WithAnalyzeLocale(a.catalog, a.resolveLanguage(opts...)),
		optimizer.WithRuleSelector(req.ruleSelector)), nil
}

func (a *Agent) optimizerFacade() *optimizer.Optimizer {
	if a != nil && a.optimizer != nil {
		return a.optimizer
	}
	return optimizer.NewOptimizerWithConfig(nil)
}

func (a *Agent) collectTableInfos(ctx context.Context, facts *sqlfacts.StatementFacts) (map[string]*sqlmeta.TableInfo, error) {
	tables := make(map[string]*sqlmeta.TableInfo)
	if a == nil || a.db == nil || facts == nil {
		return tables, nil
	}
	defaultSchema := "public"
	if a.opts != nil && strings.TrimSpace(a.opts.schema) != "" {
		defaultSchema = strings.TrimSpace(a.opts.schema)
	}
	for _, ref := range facts.Tables {
		tableName := strings.TrimSpace(ref.Name)
		if tableName == "" || isCTEName(facts, tableName) {
			continue
		}
		schema := strings.TrimSpace(ref.Schema)
		if schema == "" {
			schema = defaultSchema
		}
		key := strings.ToLower(schema + "." + tableName)
		info := tables[key]
		if info == nil {
			var err error
			info, err = postgresdb.CollectTableInfoWithStats(ctx, a.db, schema, tableName)
			if err != nil {
				return nil, fmt.Errorf("collect postgresql metadata for %s.%s: %w", schema, tableName, err)
			}
			tables[key] = info
			tables[strings.ToLower(tableName)] = info
		}
		if ref.Alias != "" {
			tables[strings.ToLower(ref.Alias)] = info
		}
	}
	return tables, nil
}

func isCTEName(facts *sqlfacts.StatementFacts, table string) bool {
	if facts == nil || table == "" {
		return false
	}
	for _, cte := range facts.CTEs {
		if strings.EqualFold(cte.Name, table) {
			return true
		}
	}
	return false
}

func (a *Agent) resolveLanguage(opts ...RequestOption) string {
	req := resolveRequestOptions(opts...)
	if req.language != "" {
		return req.language
	}
	if a != nil && a.opts != nil && a.opts.language != "" {
		return a.opts.language
	}
	return "en"
}

func resolveRequestOptions(opts ...RequestOption) *requestOptions {
	req := &requestOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(req)
		}
	}
	return req
}

func buildLocaleCatalog(options *agentOptions) (*sqli18n.Catalog, error) {
	if options != nil && options.localeCatalog != nil {
		return options.localeCatalog, nil
	}

	catalog, err := sqlgunyu.NewCatalog(
		sqlgunyu.WithDialects(sqlgunyu.DialectPostgreSQL),
	)
	if err != nil {
		return nil, fmt.Errorf("load postgresql built-in translations failed: %w", err)
	}

	if options != nil && len(options.translationFiles) > 0 {
		if err := catalog.LoadTranslateFiles(options.translationFiles...); err != nil {
			return nil, fmt.Errorf("load translation files failed: %w", err)
		}
	}
	return catalog, nil
}

// SQLExplainResult represents a PostgreSQL explain result.
type SQLExplainResult = postgresexplain.Result
