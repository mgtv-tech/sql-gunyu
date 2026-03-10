package mysql

import (
	"context"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
)

// Agent is the main entry point for SQL analysis
type Agent struct {
	opts       *agentOptions
	db         *gorm.DB
	optimizer  *optimizer.Optimizer
	tableCache *db.TableInfoLayeredCache
}

// NewAgent creates a new Agent with the given DSN and options
func NewAgent(ctx context.Context, dsn string, opts ...Option) (*Agent, error) {
	options := defaultOptions()
	for _, opt := range opts {
		opt(options)
	}

	// 如果没有schema，从dsn中获取
	if options.schema == "" {
		options.schema = getSchemaFromDSN(dsn)
	}

	connector, err := newDB(dsn)
	if err != nil {
		return nil, err
	}

	agent := &Agent{
		opts:      options,
		db:        connector,
		optimizer: optimizer.NewOptimizerWithConfig(options.optimizeConfig),
	}

	if options.tableCache != nil {
		agent.tableCache = db.NewTableInfoLayeredCache(options.tableCache)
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

// ExplainSQL analyzes and explains the given SQL
func (a *Agent) ExplainSQL(ctx context.Context, sql string) (*SQLExplainResult, error) {
	dbCtx, err := a.newDBContext(ctx)
	if err != nil {
		return nil, err
	}

	rows, err := a.optimizer.AnalyzeExplain(dbCtx, sql)
	if err != nil {
		return nil, err
	}

	return &SQLExplainResult{
		SQL:               sql,
		ExplainRowHeaders: optimizer.ExplainRowHeaders(dbCtx.GetLanguage()),
		ExplainRows:       rows,
	}, nil
}

// Audit analyzes the given SQL and returns optimization suggestions
func (a *Agent) Audit(ctx context.Context, sql string) (*optimizer.OptimizeResult, error) {
	dbCtx, err := a.newDBContext(ctx)
	if err != nil {
		return nil, err
	}
	return a.optimizer.Analyze(dbCtx, sql)
}

func (a *Agent) InvalidateTableInfoCache(schemaName, tableName string) {
	if a == nil || a.tableCache == nil {
		return
	}
	a.tableCache.InvalidateTable(schemaName, tableName)
}

func (a *Agent) InvalidateTableCacheAll(schemaName, tableName string) {
	if a == nil || a.tableCache == nil {
		return
	}
	a.tableCache.InvalidateTableAll(schemaName, tableName)
}

// newDBContext creates a new DBContext from the agent's options
func (a *Agent) newDBContext(ctx context.Context) (*db.DBContext, error) {
	dbCtx := db.NewDBContextWithTableCache(ctx, a.db, a.tableCache)
	dbCtx.Language = a.opts.language
	dbCtx.Schema = a.opts.schema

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

// SQLExplainResult represents the result of an SQL explain
type SQLExplainResult struct {
	SQL               string                 `json:"sql"`
	ExplainRowHeaders []string               `json:"explainRowHeaders"`
	ExplainRows       []optimizer.ExplainRow `json:"explainRows"`
}
