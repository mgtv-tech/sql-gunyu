package mysql

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"sync"

	"github.com/pingcap/tidb/pkg/parser"
	_ "github.com/pingcap/tidb/pkg/parser/test_driver"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
)

// SQLAuditRuleResult represents the result of an SQL audit rule
type SQLAuditResult struct {
	Result []*SQLAuditRuleResult `json:"result"`
}

// SQLExplainResult represents the result of an SQL explain
type SQLExplainResult struct {
	SQL               string       `json:"sql"`
	ExplainRowHeaders []string     `json:"explainRowHeaders"`
	ExplainRows       []ExplainRow `json:"explainRows"`
	QueryCost         float64      `json:"queryCost"`
}

// SQLIndexSuggestion represents the result of an SQL index suggestion
type SQLIndexSuggestion struct {
	Suggestion     []*IndexSuggestion `json:"suggestion"`
	SuggestionText string             `json:"suggestion_text"`
	Explain        *SQLExplainResult  `json:"explain"`
}

func (is *SQLIndexSuggestion) FormatMarkdownText(lang string) string {

	if len(is.Suggestion) == 0 {
		return ""
	}

	msgOr := locale.Localize(lang, IndexSuggestionMessageOr, nil)
	joinTextAndSQL := func(texts, sqls []string) []string {
		var result []string
		for i, text := range texts {
			if i < len(sqls) {
				prefix := ""
				if i > 0 {
					prefix = msgOr
				}
				result = append(result, fmt.Sprintf("%s%s, SQL: `%s`", prefix, text, sqls[i]))
			}
		}
		return result
	}

	templateText := locale.Localize(lang, locale.IndexEvaluationTemplate, nil)
	buffer := bytes.Buffer{}
	tmpl := template.Must(template.New("suggestion").Funcs(template.FuncMap{
		"joinTextAndSQL": joinTextAndSQL,
	}).Parse(templateText))
	tmpl.Execute(&buffer, is)
	return buffer.String()
}

// Context represents the context for SQL operations
type Context struct {
	Context  context.Context
	Language string
	Schema   string // current schema, use db_name or speciy in DSN
}

// Audit SQL audits the given SQL statement and returns the audit result
func (mg *MysqlGroup) Audit(ctx *Context, sql string) (*SQLAuditResult, error) {
	dbCtx := mg.newDBContext(ctx)
	return mg.auditSQL(dbCtx, sql)
}

type SuggestIndexOption func(*indexSuggestOptions)

type indexSuggestOptions struct {
	textFormat string //
}

func WithTextFormat(format string) SuggestIndexOption {
	return func(opts *indexSuggestOptions) {
		opts.textFormat = format
	}
}

// SuggestIndex suggests indexes for the given SQL statement
func (mg *MysqlGroup) SuggestIndex(ctx *Context, sql string, options ...SuggestIndexOption) (*SQLIndexSuggestion, error) {

	opts := &indexSuggestOptions{}

	for _, option := range options {
		option(opts)
	}

	dbCtx := mg.newDBContext(ctx)
	expRes, err := mg.queryExplain(dbCtx, sql)
	if err != nil {
		return nil, err
	}

	node, err := parseOneStmtWithCharset(sql, dbCtx.Charset, dbCtx.Collation)
	if err != nil {
		return nil, err
	}

	suggestion, err := mg.suggestIndexByExplain(dbCtx, node, expRes)
	if err != nil {
		return nil, err
	}

	if opts.textFormat == "markdown" {
		suggestion.SuggestionText = suggestion.FormatMarkdownText(sqlCtx.GetLanguage())
	}

	suggestion.Explain = expRes
	return suggestion, nil
}

// ExplainSQL explains the given SQL statement and returns the explain result
func (mg *MysqlGroup) ExplainSQL(ctx *Context, sql string) (*SQLExplainResult, error) {
	return mg.queryExplain(mg.newSQLContext(ctx), sql)
}

// func (mg *MysqlGroup) AuditText(ctx *Context, req *SQLAudit) (*SQLAuditResult, error) {
// 	for _, sql := range SQLs {
// 		//@TODO pre cache ctx.schemaCtx
// 		//update schemaCtx
// 	}
// }

func (mg *MysqlGroup) auditSQL(ctx *db.DBContext, sql string) (*SQLAuditResult, error) {
	handlerCtx, err := newRuleHandlerCtx(ctx, mg.config.AuditRules, sql)
	if err != nil {
		return nil, err
	}
	handlerCtx.Execute()
	return &handlerCtx.res, nil
}

func (mg *MysqlGroup) newSQLContext(ctx *Context) *sqlContext {
	return &sqlContext{
		Context:     ctx.Context,
		Language:    ctx.Language,
		Schema:      ctx.Schema,
		charset:     mg.getMysqlCharset(),
		collation:   mg.getMysqlCollation(),
		mysql:       mg.getMysqlInstance(),
		schemaCache: make(map[string]*schemaDefInfo), // @TODO move to mysqlfacade
		sysVarCache: make(map[string]string),
		kvCache:     collections.NewMap[string, interface{}](),
		sqlParser:   parser.New(),
	}
}

func (mg *MysqlGroup) newDBContext(ctx *Context) *db.DBContext {
	dbCtx := db.NewDBContext(ctx.Context, mg.getMysqlInstance().db)
	dbCtx.Language = ctx.Language
	dbCtx.Schema = ctx.Schema
	dbCtx.Charset = mg.getMysqlCharset()
	dbCtx.Collation = mg.getMysqlCollation()
	return dbCtx
}

func newRuleHandlerCtx(ctx *db.DBContext, rules map[string]*AuditRuleItem, sql string) (*RuleHandlerCtx, error) {
	node, err := parseOneStmt(sql)
	if err != nil {
		return nil, err
	}

	handlerCtx := &RuleHandlerCtx{
		dbCtx: ctx,
		node:  node,
		sql:   sql,
		res: SQLAuditResult{
			Result: []*SQLAuditRuleResult{},
		},
		rules: rules,
	}
	return handlerCtx, nil
}

// MysqlInstanceConfig represents the configuration for a MySQL instance
type MysqlInstanceConfig struct {
	Name      string
	Role      MysqlInstanceRole
	Dsn       string
	Charset   string
	Collation string
}

type MysqlGroupConfig struct {
	MaxTableIndexCount           int
	MaxCombineIndexCount         int
	MinColumnSelectivityForIndex float32
	AuditRules                   map[string]*AuditRuleItem
}

func DefaultMysqlGroupConfig() MysqlGroupConfig {
	return MysqlGroupConfig{
		MaxTableIndexCount:           8,
		MaxCombineIndexCount:         6,
		MinColumnSelectivityForIndex: 0.1,
		AuditRules:                   ruleMap,
	}
}

type MysqlGroup struct {
	instances map[string]*MysqlInstance
	master    *MysqlInstance
	instance  *MysqlInstance
	replicas  []*MysqlInstance
	config    MysqlGroupConfig
}

func (mg *MysqlGroup) AddInstance(instance *MysqlInstance) *MysqlGroup {
	if instance == nil {
		return mg
	}
	mg.instances[instance.config.Name] = instance
	if instance.config.Role == MysqlInstanceRoleMaster {
		mg.master = instance
	} else {
		mg.replicas = append(mg.replicas, instance)
	}
	if mg.master != nil {
		mg.instance = mg.master
	} else {
		mg.instance = mg.replicas[0]
	}
	return mg
}

type MysqlInstanceRole int

const (
	MysqlInstanceRoleMaster MysqlInstanceRole = iota
	MysqlInstanceRoleSlave
)

type MysqlInstance struct {
	config   MysqlInstanceConfig
	mysql    *mysqlConnector
	initOnce sync.Once
}

func NewMysqlInstance(ctx context.Context, config MysqlInstanceConfig) (*MysqlInstance, error) {
	mi := &MysqlInstance{
		config: config,
	}
	err := mi.init(ctx)
	if err != nil {
		return nil, err
	}
	return mi, nil
}

func (mi *MysqlInstance) init(ctx context.Context) (err error) {
	mi.initOnce.Do(func() {
		mi.mysql, err = newMysqlFacade(ctx, mi.config.Dsn)
		if err != nil {
			return
		}
	})
	return
}

func (mi *MysqlInstance) Close() {
	mi.mysql.Close()
}

func (mg *MysqlGroup) Close() {
	for _, inst := range mg.instances {
		inst.Close()
	}
}

func NewMysqlGroup(config MysqlGroupConfig) *MysqlGroup {
	return &MysqlGroup{
		instances: map[string]*MysqlInstance{},
		config:    config,
	}
}

func (mg *MysqlGroup) getMysqlInstance() *mysqlConnector {
	if mg.instance == nil {
		return nil
	}
	return mg.instance.mysql
}

func (mg *MysqlGroup) getMysqlCharset() string {
	if mg.instance == nil {
		return ""
	}
	return mg.instance.config.Charset
}

func (mg *MysqlGroup) getMysqlCollation() string {
	if mg.instance == nil {
		return ""
	}
	return mg.instance.config.Collation
}
