package mysql

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/pingcap/tidb/pkg/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"

	"github.com/ikenchina/sql-GunYu/mysql/locale"
)

type RuleHandlerCtx struct {
	ctx       *sqlContext
	sql       string
	node      ast.StmtNode
	res       SQLAuditResult
	ruleItem  *AuditRuleItem
	isStopped bool
	errors    []error
	rules     map[string]*AuditRuleItem
}

func (rh *RuleHandlerCtx) Execute() {
	node, err := rh.ctx.ParseOneStmt(rh.sql)
	if err != nil {
		rh.res.Result = append(rh.res.Result, &SQLAuditRuleResult{
			Pos: 0,
			Msg: locale.Localize(rh.ctx.GetLanguage(), locale.ErrSQLParse, nil),
		})
		return
	}
	rh.node = node
	for _, rule := range rh.rules {
		if rh.stopped() {
			return
		}
		rule.RunHandler(rh)
	}
}

func (rh *RuleHandlerCtx) GetLanguage() string {
	return rh.ctx.Language
}

func (rh *RuleHandlerCtx) AddRule(rule *AuditRuleItem) {
	rh.rules[rule.ID] = rule
}

func (rh *RuleHandlerCtx) getAuditRuleById(ruleId string) *AuditRuleItem {
	if rule, ok := rh.rules[ruleId]; ok {
		if rule.Disabled || (rule.RequiredDb && rh.ctx.mysql == nil) {
			return nil
		}
		return rule
	}
	return nil
}

func (rh *RuleHandlerCtx) setRule(rule *AuditRuleItem) {
	rh.ruleItem = rule
}

func (rh *RuleHandlerCtx) GetCurrentRule() *AuditRuleItem {
	return rh.ruleItem
}

func (rh *RuleHandlerCtx) stopped() bool {
	return rh.isStopped
}

func (rh *RuleHandlerCtx) AddError(err error, stop bool) {
	rh.errors = append(rh.errors, err)
	rh.isStopped = stop
}

func (rh *RuleHandlerCtx) AddResults(result *SQLAuditRuleResult) {
	if result.Rule == nil {
		result.Rule = rh.ruleItem
	}
	if result.Level == AuditRuleLevelNormal {
		result.Level = result.Rule.Level
	}
	rh.res.Result = append(rh.res.Result, result)
}

func (rh *RuleHandlerCtx) GetSchemaName(table *ast.TableName) string {
	return rh.ctx.GetSchemaName(table)
}

func (rh *RuleHandlerCtx) GetSchemaTableInfo(table *ast.TableName) (*tableDefInfo, error) {
	return rh.ctx.GetSchemaTableInfo(table)
}

type sqlContext struct {
	Context  context.Context
	Language string
	Schema   string // current schema, use db_name or speciy in DSN

	charset     string
	collation   string
	mysql       *mysqlConnector
	sqlParser   *parser.Parser
	schemaCache map[string]*schemaDefInfo
	sysVarCache map[string]string

	astNode ast.StmtNode
}

func (ctx *sqlContext) GetCharset() string {
	return ctx.charset
}

func (ctx *sqlContext) GetCollation() string {
	return ctx.collation
}

func (ctx *sqlContext) SetMysql(mysql *mysqlConnector) *sqlContext {
	ctx.mysql = mysql
	return ctx
}

func (ctx *sqlContext) GetLanguage() string {
	return ctx.Language
}

func (ac *sqlContext) ParseOneStmt(sql string) (ast.StmtNode, error) {
	return ac.sqlParser.ParseOneStmt(sql, ac.charset, ac.collation)
}

func (ac *sqlContext) SetCurSchemaName(schemaName string) *sqlContext {
	ac.Schema = schemaName
	return ac
}

func (ac *sqlContext) SetLanguage(language string) *sqlContext {
	if language == "" {
		language = "en"
	}
	ac.Language = language
	return ac
}

func (ac *sqlContext) SetCharset(charset string) *sqlContext {
	ac.charset = charset
	return ac
}

func (ac *sqlContext) SetCollation(collation string) *sqlContext {
	ac.collation = collation
	return ac
}

func (ac *sqlContext) ShowSchema(schema string) (*ast.CreateDatabaseStmt, error) {
	showSql, err := ac.mysql.ShowCreateSchema(ac.Context, schema)
	if err != nil {
		return nil, err
	}

	stmt, err := parseOneSQL(showSql)
	if err != nil {
		return nil, err
	}
	create, ok := stmt.(*ast.CreateDatabaseStmt)
	if !ok {
		return nil, fmt.Errorf("parse create database sql failed : %s", showSql)
	}

	return create, nil
}

func (ac *sqlContext) allowCmpLowerTableName() bool {
	lowerCaseTableNames, err := ac.GetSystemVariable(sysVarLowerCaseTableNames)
	if err != nil {
		slog.Error("get system variable failed", "err", err)
		lowerCaseTableNames = "0"
	}

	return lowerCaseTableNames != "0"
}

func (ac *sqlContext) tableName(table string) string {
	if ac.allowCmpLowerTableName() {
		return strings.ToLower(table)
	}
	return table
}

func (ac *sqlContext) GetSchemaTable(schema string, table string) (*tableDefInfo, error) {
	if schema == "" {
		schema = ac.Schema
	}
	schemaInfo, err := ac.GetSchemaInfo(schema)
	if err != nil {
		return nil, err
	}
	if schemaInfo == nil {
		return nil, fmt.Errorf("schema %s not found", schema)
	}

	tableName := ac.tableName(table)
	tableInfo, ok := schemaInfo.Tables[tableName]
	if ok && !tableInfo.IsExpired() {
		return tableInfo, nil
	}

	showSql, err := ac.mysql.ShowCreateTableSQL(ac.Context, schema, table)
	if err != nil {
		return nil, err
	}
	if showSql == "" {
		return nil, nil
	}

	stmt, err := parseOneSQL(showSql)
	if err != nil {
		return nil, err
	}

	create, ok := stmt.(*ast.CreateTableStmt)
	if !ok {
		return nil, fmt.Errorf("parse create table sql failed : %s", showSql)
	}

	defInfo := &tableDefInfo{
		Table:      astCreateTableStmtToTableInfo(schema, create),
		TableNameO: table,
		TableNameL: tableName,
		SchemaName: schema,
	}
	schemaInfo.Tables[tableName] = defInfo
	if tableName != table {
		schemaInfo.Tables[table] = defInfo
	}

	return defInfo, nil
}

func (ac *sqlContext) GetSchemaName(table *ast.TableName) string {
	if table.Schema.String() != "" {
		return table.Schema.String()
	}
	return ac.Schema
}

func (ac *sqlContext) GetSchemaTableInfo(table *ast.TableName) (*tableDefInfo, error) {
	if table == nil {
		return nil, nil
	}
	schemaName := ac.GetSchemaName(table)
	tableInfo, err := ac.GetSchemaTable(schemaName, table.Name.O)
	if err != nil {
		return nil, err
	}
	return tableInfo, nil
}

func (ac *sqlContext) GetSchemaTableSourceInfo(table *ast.TableSource) (*tableSourceDefInfo, error) {
	if table == nil || table.Source == nil {
		return nil, nil
	}

	// @TODO: only support TableName
	tn, ok := table.Source.(*ast.TableName)
	if !ok {
		return nil, nil
	}

	schemaName := ac.GetSchemaName(tn)
	tableInfo, err := ac.GetSchemaTable(schemaName, tn.Name.O)
	if err != nil {
		return nil, err
	}
	return &tableSourceDefInfo{
		Table:   tableInfo,
		AsNameO: table.AsName.O,
		AsNameL: ac.tableName(table.AsName.O),
	}, nil
}

func (ac *sqlContext) CheckSchemaExist(schemaName string) bool {
	si, err := ac.GetSchemaInfo(schemaName)
	if err != nil {
		return false
	}
	return si != nil
}

func (ac *sqlContext) GetSchemaInfo(schemaName string) (*schemaDefInfo, error) {

	schema, ok := ac.schemaCache[schemaName]
	if ok {
		return schema, nil
	}

	if ac.mysql == nil {
		return nil, nil
	}

	schemaRo, err := ac.mysql.GetSchema(ac.Context, schemaName)
	if err != nil {
		return nil, err
	}

	if schemaRo == nil {
		return nil, nil
	}

	schema = &schemaDefInfo{
		Schema: schemaRo,
		Tables: make(map[string]*tableDefInfo),
	}
	ac.schemaCache[schemaName] = schema

	return schema, nil
}

func (ac *sqlContext) GetSystemVariable(name string) (string, error) {
	val, ok := ac.sysVarCache[name]
	if ok {
		return val, nil
	}

	val, err := ac.mysql.GetSystemVariable(ac.Context, name)
	if err != nil {
		return "", err
	}
	if ac.sysVarCache == nil {
		ac.sysVarCache = make(map[string]string)
	}
	ac.sysVarCache[name] = val
	return val, nil
}

func (ac *sqlContext) GetColumnSelectivity(schema string, table string, columns []string) (map[string]float32, error) {

	td, err := ac.GetSchemaTable(schema, table)
	if err != nil {
		return nil, err
	}

	sel := make(map[string]float32, len(columns))
	plainCols := []string{}
	for _, col := range columns {
		selectivity := td.GetColSelectivity(col)
		if selectivity > 0.0 {
			sel[col] = selectivity
		} else {
			plainCols = append(plainCols, col)
		}
	}

	if len(plainCols) == 0 {
		return sel, nil
	}

	// index?
	indexNames := []string{}
	indexCols := []string{}
	for i := 0; i < len(plainCols); {
		index := td.GetIndexCol(plainCols[i])
		if index != nil && !index.CompositeIndex() {
			ic := index.GetSelectivity()
			if ic > 0 {
				sel[plainCols[i]] = ic
			} else {
				indexCols = append(indexCols, plainCols[i])
				indexNames = append(indexNames, index.cons.Name)
			}
			plainCols = append(plainCols[:i], plainCols[i+1:]...)
			continue
		}
		i++
	}

	// index
	if len(indexCols) > 0 {
		err = ac.updateTableStats(td)
		if err != nil {
			return nil, err
		}
		err = ac.updateTableIndexStats(td)
		if err != nil {
			return nil, err
		}
		for i, col := range indexCols {
			idx := td.GetIndexStats(indexNames[i])
			if idx != nil && len(idx.Cols) == 1 && idx.Selectivity > 0 {
				sel[col] = idx.Selectivity
			} else {
				plainCols = append(plainCols, col)
			}
		}
	}

	// plain
	if len(plainCols) > 0 {
		cards, err := ac.calColumnSelectivity(td, plainCols)
		if err != nil {
			return nil, err
		}
		for i, col := range plainCols {
			sel[col] = cards[i]
		}
	}

	return sel, nil
}

func (sc *sqlContext) updateTableStats(td *tableDefInfo) error {
	stats, err := sc.queryTableStats(td.SchemaName, td.TableNameO)
	if err != nil {
		return err
	}

	if stats == nil {
		return nil
	}

	td.SetTableStats(stats)
	return nil
}

func (sc *sqlContext) queryTableStats(schema string, table string) (*tableInfoStats, error) {
	sql := fmt.Sprintf("SELECT TABLE_ROWS,AVG_ROW_LENGTH,DATA_LENGTH,MAX_DATA_LENGTH FROM information_schema.TABLES WHERE TABLE_SCHEMA = '%s' AND TABLE_NAME = '%s';", schema, table)
	rows, err := sc.mysql.QueryContext(sc.Context, sql)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	if rows.Next() {
		stats := &tableInfoStats{}
		_ = rows.Scan(&stats.TableRows, &stats.AvgRowLen, &stats.DataLen, &stats.MaxDataLen)
		return stats, nil
	}
	return nil, nil
}

func (sc *sqlContext) updateTableIndexStats(td *tableDefInfo) error {
	sql := fmt.Sprintf("SELECT INDEX_NAME, SEQ_IN_INDEX, COLUMN_NAME, CARDINALITY FROM information_schema.STATISTICS WHERE TABLE_SCHEMA='%s' AND TABLE_NAME='%s';",
		td.SchemaName, td.TableNameO)

	rows, err := sc.mysql.QueryContext(sc.Context, sql)
	if err != nil {
		return err
	}
	defer rows.Close()

	var idxName, colName string
	var seqInIndex int
	var cardinality int64

	tableStats := td.GetTableStats()
	if tableStats == nil || tableStats.TableRows == 0 {
		return nil
	}

	indexStats := make(map[string]*tableIndexStats)
	for rows.Next() {
		_ = rows.Scan(&idxName, &seqInIndex, &colName, &cardinality)
		if idx, ok := indexStats[idxName]; ok {
			idx.Cols = append(idx.Cols, colName)
			idx.SeqInIndex = append(idx.SeqInIndex, seqInIndex)
		} else {
			indexStats[idxName] = &tableIndexStats{
				Name:        idxName,
				Cols:        []string{colName},
				SeqInIndex:  []int{seqInIndex},
				Selectivity: float32(cardinality) / float32(tableStats.TableRows),
			}
		}
	}

	for _, idx := range indexStats {
		td.SetIndexStats(idx)
	}

	return err
}

func (sc *sqlContext) calColumnSelectivity(td *tableDefInfo, columns []string) ([]float32, error) {

	sels := make([]interface{}, 0, len(columns))
	distCol := []string{}
	for _, col := range columns {
		sels = append(sels, new(float32))
		distCol = append(distCol, fmt.Sprintf("COUNT(DISTINCT (`%s`)) / COUNT(*) AS `%s`", col, col))
	}

	sql := fmt.Sprintf(
		"SELECT %s FROM (SELECT %s FROM `%s`.`%s` LIMIT 20000) t;",
		strings.Join(distCol, ","), strings.Join(columns, ","),
		td.SchemaName, td.TableNameO,
	)

	rows, err := sc.mysql.QueryContext(sc.Context, sql)
	if err != nil {
		return nil, err
	}

	defer rows.Close()

	if rows.Next() {
		err = rows.Scan(sels...)
		if err != nil {
			return nil, err
		}
	}

	res := make([]float32, 0, len(sels))
	for _, v := range sels {
		res = append(res, *v.(*float32))
	}

	return res, nil
}
