package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pingcap/tidb/pkg/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
	"git.imgo.tv/ft/sql-gunyu/pkg/util"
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

func (rh *RuleHandlerCtx) getAuditRuleByID(ruleID string) *AuditRuleItem {
	if rule, ok := rh.rules[ruleID]; ok {
		if rule.Disabled || (rule.RequiredDB && rh.ctx.mysql == nil) {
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
	kvCache     *collections.Map[string, interface{}]

	astNode ast.StmtNode

	estimateSelectivity bool
}

func (ctx *sqlContext) SetContextKV(key string, value interface{}) {
	ctx.kvCache.Set(key, value)
}

func (ctx *sqlContext) GetContextValue(key string) interface{} {
	v, _ := ctx.kvCache.Get(key)
	return v
}

func (ctx *sqlContext) GetContextValueString(key string) string {
	v, _ := ctx.kvCache.Get(key)
	if str, ok := v.(string); ok {
		return str
	}
	return ""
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
	showSQL, err := ac.mysql.ShowCreateSchema(ac.Context, schema)
	if err != nil {
		return nil, err
	}

	stmt, err := parseOneSQL(showSQL)
	if err != nil {
		return nil, err
	}
	create, ok := stmt.(*ast.CreateDatabaseStmt)
	if !ok {
		return nil, fmt.Errorf("parse create database sql failed : %s", showSQL)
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

	showSQL, err := ac.mysql.ShowCreateTableSQL(ac.Context, schema, table)
	if err != nil {
		return nil, err
	}
	if showSQL == "" {
		return nil, nil
	}

	stmt, err := parseOneSQL(showSQL)
	if err != nil {
		return nil, err
	}

	create, ok := stmt.(*ast.CreateTableStmt)
	if !ok {
		return nil, fmt.Errorf("parse create table sql failed : %s", showSQL)
	}

	defInfo := &tableDefInfo{
		Table:      astCreateTableStmtToTableInfo(ac, schema, create),
		TableNameO: table,
		TableNameL: tableName,
		SchemaName: schema,
		CachedTime: time.Now(),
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

	// schemaRo, err := ac.mysql.GetSchema(ac.Context, schemaName)
	// if err != nil {
	// 	return nil, err
	// }

	// if schemaRo == nil {
	// 	return nil, nil
	// }

	schema = &schemaDefInfo{
		//Schema: schemaRo,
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

func (ac *sqlContext) UpdateStats(schema string, table string) error {
	if ac.mysql == nil {
		return nil
	}

	td, err := ac.GetSchemaTable(schema, table)
	if err != nil {
		return err
	}
	err = ac.updateTableStats(td)
	if err != nil {
		return err
	}

	for _, idx := range td.Table.Indexes {
		if idx.GetStats() != nil {
		}
	}

	return nil
}

// func (sc *sqlContext) GetColumnSelectivity(schema string, table string, columns []string) (map[string]float32, error) {

// 	td, err := sc.GetSchemaTable(schema, table)
// 	if err != nil {
// 		return nil, err
// 	}

// 	sel := make(map[string]float32, len(columns))
// 	plainCols := []string{}
// 	for _, col := range columns {
// 		selectivity := td.GetColSelectivity(col)
// 		if selectivity > 0.0 {
// 			sel[col] = selectivity
// 		} else {
// 			plainCols = append(plainCols, col)
// 		}
// 	}

// 	if len(plainCols) == 0 {
// 		return sel, nil
// 	}

// 	// index?
// 	indexNames := []string{}
// 	indexCols := []string{}
// 	for i := 0; i < len(plainCols); {
// 		indexes := td.GetIndexCol(plainCols[i])
// 		matched := false
// 		for _, index := range indexes {
// 			if index != nil && !index.CompositeIndex() {
// 				ic := index.GetSelectivity()
// 				if ic > 0 {
// 					sel[plainCols[i]] = ic
// 				} else {
// 					indexCols = append(indexCols, plainCols[i])
// 					indexNames = append(indexNames, index.cons.Name)
// 				}
// 				plainCols = append(plainCols[:i], plainCols[i+1:]...)
// 				matched = true
// 				break
// 			}
// 		}
// 		if !matched {
// 			i++
// 		}
// 	}

// 	// index
// 	if len(indexCols) > 0 {
// 		for i, col := range indexCols {
// 			idx := td.GetIndexStats(indexNames[i])
// 			if idx != nil && len(idx.Cols) == 1 && idx.Selectivity > 0 {
// 				sel[col] = idx.Selectivity
// 			} else {
// 				plainCols = append(plainCols, col)
// 			}
// 		}
// 	}

// 	// plain
// 	if len(plainCols) > 0 {
// 		cards, err := sc.calColumnSelectivity(td, plainCols)
// 		if err != nil {
// 			return nil, err
// 		}
// 		for i, col := range plainCols {
// 			sel[col] = cards[i]
// 		}
// 	}

// 	for col, sel := range sel {
// 		colInfo := td.GetColumn(col)
// 		if colInfo != nil {
// 			colInfo.SetSelectivity(sel)
// 		}
// 	}

// 	return sel, nil
// }

func (sc *sqlContext) GetColumnStats(schema string, table string, columns []string) (*collections.Map[string, *columnInfoStats], error) {

	td, err := sc.GetSchemaTable(schema, table)
	if err != nil {
		return nil, err
	}

	stats := collections.NewMap[string, *columnInfoStats]()
	plainCols := []string{}
	for _, col := range columns {
		stat := td.GetColStats(col)
		if !stat.IsNull() {
			stats.Set(col, stat)
		} else {
			plainCols = append(plainCols, col)
		}
	}

	if len(plainCols) == 0 {
		return stats, nil
	}

	// index?
	indexNames := []string{}
	indexCols := []string{}
	for i := 0; i < len(plainCols); {
		indexes := td.GetIndexCol(plainCols[i])
		matched := false
		for _, index := range indexes {
			if index != nil && !index.CompositeIndex() {
				car, row := index.GetCardinarlity()
				if car > 0 {
					stats.Set(plainCols[i], newColumnInfoStats(car, row, true))
				} else {
					indexCols = append(indexCols, plainCols[i])
					indexNames = append(indexNames, index.cons.Name)
				}
				plainCols = append(plainCols[:i], plainCols[i+1:]...)
				matched = true
				break
			}
		}
		if !matched {
			i++
		}
	}

	// index
	if len(indexCols) > 0 {
		for i, col := range indexCols {
			idx := td.GetIndexStats(indexNames[i])
			if idx != nil && len(idx.Cols) == 1 && idx.Cardinality > 0 {
				stats.Set(col, newColumnInfoStats(idx.Cardinality, idx.TableRows, true))
			} else {
				plainCols = append(plainCols, col)
			}
		}
	}

	// plain
	if len(plainCols) > 0 {
		cards, rows, err := sc.calColumnCardinality(td, plainCols, 20000)
		if err != nil {
			return nil, err
		}
		if len(cards) == len(plainCols) {
			for i := 0; i < len(cards); i++ {
				stats.Set(plainCols[i], newColumnInfoStats(cards[i], rows, false))
			}
		}
	}

	stats.Each(func(key string, value *columnInfoStats) {
		colInfo := td.GetColumn(key)
		if colInfo != nil {
			colInfo.SetStats(value)
		}
	})

	return stats, nil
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
	query := "SELECT TABLE_ROWS,AVG_ROW_LENGTH,DATA_LENGTH,MAX_DATA_LENGTH FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?"
	rows, err := sc.mysql.QueryContext(sc.Context, query, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	if rows.Next() {
		stats := &tableInfoStats{
			UpdatedTime:                time.Now(),
			prefixJoinColCardinalities: make(map[string]int64),
		}
		err = rows.Scan(&stats.TableRows, &stats.AvgRowLen, &stats.DataLen, &stats.MaxDataLen)
		if err != nil {
			return nil, err
		}
		return stats, nil
	}
	return nil, nil
}

func (sc *sqlContext) getTableIndexStatsByStats(schema, table string, tableInfo *tableInfo) ([]*tableIndexStats, error) {

	// [information_schema]> select INDEX_NAME, SEQ_IN_INDEX, COLUMN_NAME, CARDINALITY from STATISTICS where table_name='users';
	// +-------------------+--------------+--------------+-------------+
	// | INDEX_NAME        | SEQ_IN_INDEX | COLUMN_NAME  | CARDINALITY |
	// +-------------------+--------------+--------------+-------------+
	// | PRIMARY           |            1 | id           |       12165 |
	// | idx_age           |            1 | age          |         202 |
	// | idx_firstname_age |            1 | firstname    |       12165 |
	// | idx_firstname_age |            2 | age          |       12165 |
	// | idx_firstname     |            1 | firstname    |       12165 |
	// | idx_age_idx       |            1 | age          |         202 |
	// | idx_age_idx       |            2 | id           |       12165 |
	// +-------------------+--------------+--------------+-------------+
	tableStats := tableInfo.GetStats()
	if tableStats == nil || tableStats.TableRows == 0 {
		return nil, nil
	}

	// @TODO SUB_PART column
	rows, err := sc.mysql.QueryContext(sc.Context, "SELECT INDEX_NAME, SEQ_IN_INDEX, COLUMN_NAME, CARDINALITY FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?", schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type StatsRow struct {
		idxName  string
		colName  string
		seqInIdx int
		card     sql.NullInt64
	}

	type Stats struct {
		idxName    string
		DistPrefix []*StatsRow
	}

	idxStat := make(map[string]*Stats)

	indexStats := collections.NewMap[string, *tableIndexStats]()
	for rows.Next() {
		row := StatsRow{}
		err = rows.Scan(&row.idxName, &row.seqInIdx, &row.colName, &row.card)
		if err != nil {
			slog.Error(err.Error())
			continue
		}

		idx, ok := idxStat[row.idxName]
		if !ok {
			idx = &Stats{
				idxName: row.idxName,
			}
			idxStat[row.idxName] = idx
		}

		idx.DistPrefix = append(idx.DistPrefix, &row)
	}

	for k, v := range idxStat {
		sort.Slice(v.DistPrefix, func(i, j int) bool {
			return v.DistPrefix[i].seqInIdx < v.DistPrefix[j].seqInIdx
		})

		idx := &tableIndexStats{
			Name:        k,
			TableRows:   tableStats.TableRows,
			UpdatedTime: time.Now(),
			//PrefixColsCadinarlity: make(map[string]int64),
		}

		for col := range v.DistPrefix {
			idx.Cols = append(idx.Cols, v.DistPrefix[col].colName)
			cardinality := v.DistPrefix[col].card.Int64
			if cardinality > tableStats.TableRows {
				cardinality = tableStats.TableRows
			}

			if len(idx.Cols) <= 6 {
				// Calculate all permutations
				perm := util.Permute(idx.Cols)
				for _, p := range perm {
					key := strings.Join(p, ",")
					// Actually should compare sample_size, different indexes may have different sampling rates
					tableStats.prefixJoinColCardinalities[key] = cardinality
					//idx.PrefixColsCadinarlity[key] = cardinality
				}
			}

			idx.SeqInIndex = append(idx.SeqInIndex, v.DistPrefix[col].seqInIdx)
			idx.Cardinalities = append(idx.Cardinalities, cardinality)
			if cardinality > idx.Cardinality {
				idx.Cardinality = cardinality
				idx.Selectivity = float32(cardinality) / float32(tableStats.TableRows)
			}
		}
		indexStats.Set(k, idx)

	}

	return indexStats.Values(), nil
}

func (sc *sqlContext) getTableIndexStatsByInnonDB(schema, table string, tableInfo *tableInfo) ([]*tableIndexStats, error) {
	// [information_schema]> SELECT index_name,stat_name,stat_value,sample_size,stat_description FROM mysql.innodb_index_stats where table_name='users';
	// +-------------------+--------------+------------+-------------+-----------------------------------+
	// | index_name        | stat_name    | stat_value | sample_size | stat_description                  |
	// +-------------------+--------------+------------+-------------+-----------------------------------+
	// | PRIMARY           | n_diff_pfx01 |      12165 |          20 | id                                |
	// | PRIMARY           | n_leaf_pages |        100 |        NULL | Number of leaf pages in the index |
	// | PRIMARY           | size         |        161 |        NULL | Number of pages in the index      |
	// | idx_age           | n_diff_pfx01 |        100 |          15 | age                               |
	// | idx_age           | n_diff_pfx02 |      12116 |          15 | age,id                            |
	// | idx_age           | n_leaf_pages |          1 |        NULL | Number of leaf pages in the index |
	// | idx_age           | size         |         16 |        NULL | Number of pages in the index      |
	// | idx_firstname     | n_diff_pfx01 |      12116 |          24 | firstname                         |
	// | idx_firstname     | n_diff_pfx02 |      12116 |          24 | firstname,id                      |
	// | idx_firstname     | n_leaf_pages |          1 |        NULL | Number of leaf pages in the index |
	// | idx_firstname     | size         |         25 |        NULL | Number of pages in the index      |
	// | idx_firstname_age | n_diff_pfx01 |      12116 |          28 | firstname                         |
	// | idx_firstname_age | n_diff_pfx02 |      12116 |          28 | firstname,age                     |
	// | idx_firstname_age | n_diff_pfx03 |      12116 |          28 | firstname,age,id                  |
	// | idx_firstname_age | n_leaf_pages |          1 |        NULL | Number of leaf pages in the index |
	// | idx_firstname_age | size         |         29 |        NULL | Number of pages in the index      |
	// | idx_age_idx       | n_diff_pfx01 |        100 |          13 | age                               |
	// | idx_age_idx       | n_diff_pfx02 |      12116 |          13 | age,id                            |
	// | idx_age_idx       | n_leaf_pages |          1 |        NULL | Number of leaf pages in the index |
	// | idx_age_idx       | size         |         14 |        NULL | Number of pages in the index      |
	// +-------------------+--------------+------------+-------------+-----------------------------------+

	tableStats := tableInfo.GetStats()
	if tableStats == nil || tableStats.TableRows == 0 {
		return nil, nil
	}

	rows, err := sc.mysql.QueryContext(sc.Context, "SELECT index_name,stat_name,stat_value,sample_size,stat_description FROM mysql.innodb_index_stats where database_name = ? AND table_name = ?", schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type StatsRow struct {
		idxName    string
		statName   string
		statVal    int64
		sampleSize sql.NullInt64
		statDesc   string
		prefixIdx  int
	}

	indexStats := collections.NewMap[string, *tableIndexStats]()

	type Stats struct {
		idxName    string
		DistPrefix []*StatsRow // n_diff_pfx, number of distinct values in the prefix
		LeafPage   *StatsRow
		Size       *StatsRow
	}
	idxStat := make(map[string]*Stats)

	for rows.Next() {
		sRow := StatsRow{}
		err = rows.Scan(&sRow.idxName, &sRow.statName, &sRow.statVal, &sRow.sampleSize, &sRow.statDesc)
		if err != nil {
			slog.Error(err.Error())
			continue
		}
		idx, ok := idxStat[sRow.idxName]
		if !ok {
			idx = &Stats{
				idxName: sRow.idxName,
			}
			idxStat[sRow.idxName] = idx
		}

		if sRow.statName == "n_leaf_pages" {
			idx.LeafPage = &sRow
		} else if sRow.statName == "size" {
			idx.Size = &sRow
		} else if strings.HasPrefix(sRow.statName, "n_diff_pfx") {
			idx.DistPrefix = append(idx.DistPrefix, &sRow)
			no, _ := strings.CutPrefix(sRow.statName, "n_diff_pfx")
			idx, err := strconv.Atoi(no)
			if err != nil {
				slog.Error(err.Error())
				continue
			}
			sRow.prefixIdx = idx
		}
	}

	for k, v := range idxStat {
		if len(v.DistPrefix) != 0 {
			idxInfo := tableInfo.GetIndexByName(k)
			if idxInfo == nil {
				continue
			}

			sort.Slice(v.DistPrefix, func(i, j int) bool {
				return v.DistPrefix[i].prefixIdx < v.DistPrefix[j].prefixIdx
			})

			idx := &tableIndexStats{
				Name:          k,
				Cols:          []string{},
				SeqInIndex:    []int{},
				Cardinalities: []int64{},
				TableRows:     tableStats.TableRows,
				//PrefixColsCadinarlity: make(map[string]int64),
				UpdatedTime: time.Now(),
			}

			for i := 0; i < len(v.DistPrefix); i++ {
				colName := "id"
				for j := 0; j < len(idxInfo.cons.Keys); j++ {
					if v.DistPrefix[i].prefixIdx == j+1 {
						colName = idxInfo.cons.Keys[j].Column.Name.O
						break
					}
				}

				idx.Cols = append(idx.Cols, colName)
				cardinality := v.DistPrefix[i].statVal
				if cardinality > tableStats.TableRows {
					cardinality = tableStats.TableRows
				}

				if len(idx.Cols) <= 6 {
					// Calculate all permutations
					perm := util.Permute(idx.Cols)
					for _, p := range perm {
						key := strings.Join(p, ",")
						// Actually should compare sample_size, different indexes may have different sampling rates
						tableStats.prefixJoinColCardinalities[key] = cardinality
						//idx.PrefixColsCadinarlity[key] = cardinality
					}
				}

				idx.SeqInIndex = append(idx.SeqInIndex, v.DistPrefix[i].prefixIdx)
				idx.Cardinalities = append(idx.Cardinalities, cardinality)
				if len(idxInfo.cons.Keys) == len(idx.SeqInIndex) {
					idx.Cardinality = cardinality
					idx.Selectivity = float32(cardinality) / float32(tableStats.TableRows)
				}
			}
			indexStats.Set(k, idx)
		}
	}

	return indexStats.Values(), nil
}

func (sc *sqlContext) updateTableIndexStats(schema, table string, tableInfo *tableInfo) error {
	persist := false
	val, err := sc.GetSystemVariable(sysVarInnonDBStatsPersist)
	if err == nil && val == "ON" {
		persist = true
	}

	var idxStats []*tableIndexStats
	if persist {
		idxStats, err = sc.getTableIndexStatsByInnonDB(schema, table, tableInfo)
	} else {
		idxStats, err = sc.getTableIndexStatsByStats(schema, table, tableInfo)
	}

	for _, idx := range idxStats {
		tableInfo.SetIndexStats(idx)
		idxInfo := tableInfo.GetIndexByName(idx.Name)
		if idxInfo != nil {
			if !idxInfo.CompositeIndex() {
				if len(idx.Cols) > 0 && len(idx.Cardinalities) > 0 {
					col := idx.Cols[0]
					car := idx.Cardinalities[0]
					ci := tableInfo.GetColumnByName(col)
					if ci != nil {
						ci.SetStats(newColumnInfoStats(car, idx.TableRows, true))
					}
				}
			} else {
				if len(idx.Cols) > 0 && len(idx.Cardinalities) > 0 && len(idx.SeqInIndex) > 0 {
					for i := range idx.Cols {
						if idx.SeqInIndex[i] == 1 {
							col := idx.Cols[i]
							car := idx.Cardinalities[i]
							ci := tableInfo.GetColumnByName(col)
							if ci != nil {
								ci.SetStats(newColumnInfoStats(car, idx.TableRows, true))
							}
							break
						}
					}
				}
			}
		}
	}
	return err
}

func (sc *sqlContext) calCombinedColumnSelectivity(td *tableInfo, columns [][]string) ([]float32, error) {

	joinColSet := collections.NewSet[string]()
	colSet := collections.NewSet[string]()
	joinCols := make([]string, 0, len(columns))
	for _, cols := range columns {
		if len(cols) == 0 {
			joinCols = append(joinCols, "")
			continue
		}
		for _, col := range cols {
			colSet.Add(col)
		}
		if len(cols) == 1 {
			joinColSet.Add(cols[0])
			joinCols = append(joinCols, cols[0])
		} else {
			sortCol := make([]string, len(cols))
			copy(sortCol, cols)
			sort.Strings(sortCol)
			joinCol := strings.Join(sortCol, ",")
			joinColSet.Add(joinCol)
			joinCols = append(joinCols, joinCol)
		}
	}

	// @TODO
	// "COUNT(DISTINCT CONCAT(`floor,thread_id,type,uuid`)) / COUNT(*)"
	// "COUNT(DISTINCT CONCAT(`thread_id,type`)) / COUNT(*)"
	// "COUNT(DISTINCT CONCAT(`floor,thread_id,type`)) / COUNT(*)"

	values := joinColSet.Values()
	distCol := []string{}
	sels := make([]interface{}, 0, len(values))
	for _, val := range values {
		sels = append(sels, new(float32))
		distCol = append(distCol, fmt.Sprintf(`COUNT(DISTINCT concat_ws(",", %s)) / COUNT(*)`, val))
	}
	sql := fmt.Sprintf(
		"SELECT %s FROM (SELECT %s FROM `%s`.`%s` LIMIT 20000) t;",
		strings.Join(distCol, ","), strings.Join(colSet.Values(), ","),
		td.Schema, td.Table.Name.O,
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

	colSelMap := collections.NewMap[string, float32]()
	for i, v := range sels {
		colSelMap.Set(values[i], *v.(*float32))
	}

	res := make([]float32, len(joinCols))
	for i, col := range joinCols {
		if col == "" {
			continue
		}
		if s, ok := colSelMap.Get(col); ok {
			res[i] = s
		}
	}
	return res, nil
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

func (sc *sqlContext) calColumnCardinality(td *tableDefInfo, columns []string, limit int) ([]int64, int64, error) {

	sels := make([]interface{}, 0, len(columns))
	distCol := []string{}
	for _, col := range columns {
		sels = append(sels, new(int64))
		distCol = append(distCol, fmt.Sprintf("COUNT(DISTINCT (`%s`)) AS `%s`", col, col))
	}
	sels = append(sels, new(int64))
	distCol = append(distCol, "COUNT(*) AS `test_cardinality_total_rows`")

	sql := fmt.Sprintf(
		"SELECT %s FROM (SELECT %s FROM `%s`.`%s` LIMIT %d) t;",
		strings.Join(distCol, ","), strings.Join(columns, ","),
		td.SchemaName, td.TableNameO, limit,
	)

	rows, err := sc.mysql.QueryContext(sc.Context, sql)
	if err != nil {
		return nil, 0, err
	}

	defer rows.Close()

	if rows.Next() {
		err = rows.Scan(sels...)
		if err != nil {
			return nil, 0, err
		}
	}

	res := make([]int64, 0, len(sels)-1)
	for i := 0; i < len(sels)-1; i++ {
		res = append(res, *(sels[i]).(*int64))
	}
	total := *(sels[len(sels)-1]).(*int64)

	return res, total, nil
}

const sqlCtxKVMySQLVersionKey = "mysql_version"

func (sc *sqlContext) getMySQLVersion() *util.MySQLVersion {

	if mv, ok := sc.kvCache.Get(sqlCtxKVMySQLVersionKey); ok && mv != nil {
		return mv.(*util.MySQLVersion)
	}

	if sc.mysql == nil {
		return nil
	}

	rows, err := sc.mysql.QueryContext(sc.Context, "SELECT VERSION()")
	if err != nil {
		slog.Error("get mysql version failed", "err", err)
		return nil
	}
	defer rows.Close()

	var versionString string
	if rows.Next() {
		err = rows.Scan(&versionString)
		if err != nil {
			slog.Error("get mysql version failed, scan result", "err", err)
			return nil
		}
	}

	version := util.ParseVersion(versionString)
	if version.IsValid() {
		sc.kvCache.Set(sqlCtxKVMySQLVersionKey, &version)
	}
	return &version
}

const sqlCtxKVExplainKey = "explain_rows"

func (sc *sqlContext) setExplainRows(rows []ExplainRow) {
	sc.kvCache.Set(sqlCtxKVExplainKey, rows)
}

func (sc *sqlContext) getExplainRows() []ExplainRow {
	if rows, ok := sc.kvCache.Get(sqlCtxKVExplainKey); ok && rows != nil {
		return rows.([]ExplainRow)
	}
	return nil
}
