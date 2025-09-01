package mysql

import (
	"database/sql"
	"log/slog"
	"strconv"
	"strings"
	"sync"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
	"github.com/nicksnyder/go-i18n/v2/i18n"
)

// https://dev.mysql.com/doc/refman/5.7/en/explain-output.html
// https://dev.mysql.com/doc/workbench/en/wb-tutorial-visual-explain-dbt3.html

var explainRowHeaders = []*i18n.Message{
	{ID: "SQLExplainHeaderID", Other: "ID"},
	{ID: "SQLExplainHeaderSelectType", Other: "Select Type"},
	{ID: "SQLExplainHeaderTable", Other: "Table"},
	{ID: "SQLExplainHeaderPartitions", Other: "Partitions"},
	{ID: "SQLExplainHeaderAccessType", Other: "AccessType"},
	{ID: "SQLExplainHeaderPossibleKeys", Other: "Possible Keys"},
	{ID: "SQLExplainHeaderKey", Other: "Key"},
	{ID: "SQLExplainHeaderKeyLen", Other: "Key Length"},
	{ID: "SQLExplainHeaderRef", Other: "Ref"},
	{ID: "SQLExplainHeaderRows", Other: "Rows"},
	{ID: "SQLExplainHeaderFiltered", Other: "Filtered"},
	{ID: "SQLExplainHeaderScalability", Other: "Scalability"},
	{ID: "SQLExplainHeaderExtra", Other: "Extra"},
}

var explainRowHeadersMap sync.Map

// ExplainRow single explain row
type ExplainRow struct {
	ID           int           `json:"id"`
	SelectType   ExplainString `json:"selectType"`
	TableName    string        `json:"tableName"`
	Partitions   string        `json:"partitions"` // explain partitions
	AccessType   ExplainString `json:"accessType"`
	PossibleKeys []string      `json:"possibleKeys"`
	Key          string        `json:"key"`
	keys         []string
	KeyLen       string        `json:"keyLen"` // index length, if index_merge occurs, KeyLen is N,N, so it cannot be defined as an integer
	Ref          []string      `json:"ref"`
	Rows         ExplainInt64  `json:"rows"`
	Filtered     float64       `json:"filtered"`    // 5.6 JSON, 5.7+, 5.5 EXTENDED 存储引擎返回的数据在server层过滤后剩余的比例
	Scalability  string        `json:"scalability"` // O(1), O(n), O(log n), O(log n)+
	Extra        ExplainString `json:"extra"`
}

func (er *ExplainRow) accessTypeIsAll() bool {
	return er.AccessType.RawValue == explainAccessTypeAll
}

func (er *ExplainRow) hasPossibleKeys() bool {
	return len(er.PossibleKeys) > 0 || er.PossibleKeys[0] != "NULL"
}

func (er *ExplainRow) hasKey() bool {
	return er.Key != "NULL"
}

func (er *ExplainRow) hasKeys() bool {
	return len(er.keys) > 0 && er.keys[0] != "NULL"
}

func (er *ExplainRow) getKeys() []string {
	return er.keys
}

func (er *ExplainRow) noPossibleIndex() bool {
	return len(er.PossibleKeys) == 0 || er.PossibleKeys[0] == "NULL"
}

type ExplainFloat64 struct {
	RawValue float64              `json:"rawValue"`
	ToolTip  string               `json:"toolTip"`
	Results  []*ExplainRuleResult `json:"results"`
}

type ExplainInt64 struct {
	RawValue int64                `json:"rawValue"`
	ToolTip  string               `json:"toolTip"`
	Results  []*ExplainRuleResult `json:"results"`
}

type ExplainString struct {
	RawValue string               `json:"rawValue"`
	ToolTip  string               `json:"toolTip"`
	Results  []*ExplainRuleResult `json:"results"`
}

func (mg *MysqlGroup) queryExplain(ctx *sqlContext, rawSQL string) (*SQLExplainResult, error) {

	resRows, err := mg.instance.mysql.QueryContext(ctx.Context, "EXPLAIN "+rawSQL)
	if err != nil {
		return nil, err
	}
	defer resRows.Close()

	// explain
	explainRows, err := parseExplainRows(ctx, resRows)
	if err != nil {
		return nil, err
	}

	queryCost, err := mg.lastQueryCost(ctx)
	if err != nil {
		slog.Error("get last query cost failed", "error", err)
	}

	header, ok := explainRowHeadersMap.Load(ctx.GetLanguage())
	if !ok {
		hs := []string{}
		for _, h := range explainRowHeaders {
			hs = append(hs, locale.Localize(ctx.GetLanguage(), h, nil))
		}
		header = hs
		explainRowHeadersMap.Store(ctx.GetLanguage(), hs)
	}

	return &SQLExplainResult{
		SQL:               rawSQL,
		ExplainRowHeaders: header.([]string),
		ExplainRows:       explainRows,
		QueryCost:         queryCost,
	}, nil
}

//	explain extended select * from users where age > 90 and id > 10000 limit 1;
//
// +------+-------------+-------+-------+-----------------------------+---------+---------+------+------+----------+-------------+
// | id   | select_type | table | type  | possible_keys               | key     | key_len | ref  | rows | filtered | Extra       |
// +------+-------------+-------+-------+-----------------------------+---------+---------+------+------+----------+-------------+
// |    1 | SIMPLE      | users | range | PRIMARY,idx_age,idx_age_idx | PRIMARY | 4       | NULL | 4332 |     8.56 | Using where |
// +------+-------------+-------+-------+-----------------------------+---------+---------+------+------+----------+-------------+
//
// rows : 根据表达式匹配出的数据量
// filtered : 估算存储引擎输出的数据量，经过WHERE条件过滤后的过滤率
func parseExplainRows(ctx *sqlContext, resRows *sql.Rows) ([]ExplainRow, error) {

	// Different MySQL version has different columns define
	var selectType, table, partitions, accessType, possibleKeys, key, keyLen, ref, extra, rows, filtered []byte
	expRow := ExplainRow{}
	explainFields := make([]interface{}, 0)
	fields := map[string]interface{}{
		"id":            &expRow.ID,
		"select_type":   &selectType,
		"table":         &table,
		"partitions":    &partitions,
		"type":          &accessType,
		"possible_keys": &possibleKeys,
		"key":           &key,
		"key_len":       &keyLen,
		"ref":           &ref,
		"rows":          &rows,
		"filtered":      &filtered,
		"Extra":         &extra,
	}
	cols, err := resRows.Columns()
	if err != nil {
		slog.Error("get explain columns failed", "error", err)
		return nil, err
	}

	var colByPass []byte
	for _, col := range cols {
		if _, ok := fields[col]; ok {
			explainFields = append(explainFields, fields[col])
		} else {
			explainFields = append(explainFields, &colByPass)
		}
	}

	// parse the ExplainRows
	var explainRows []ExplainRow
	for resRows.Next() {
		err := resRows.Scan(explainFields...)
		if err != nil {
			slog.Error("scan explain rows failed", "error", err)
		}
		expRow.SelectType.RawValue = nullString(selectType)
		expRow.TableName = nullString(table)
		expRow.Partitions = nullString(partitions)
		expRow.AccessType.RawValue = nullString(accessType)
		expRow.PossibleKeys = strings.Split(nullString(possibleKeys), ",")
		expRow.Key = nullString(key)
		expRow.keys = strings.Split(nullString(key), ",")
		expRow.KeyLen = nullString(keyLen)
		expRow.Ref = strings.Split(nullString(ref), ",")
		expRow.Rows.RawValue = nullInt(rows)
		expRow.Filtered = nullFloat(filtered)
		expRow.Extra.RawValue = nullString(extra)

		// MySQL bug: https://bugs.mysql.com/bug.php?id=34124
		if expRow.Filtered > 100.00 {
			expRow.Filtered = 100.00
		}

		expRow.Scalability = explainScalability[expRow.AccessType.RawValue]
		explainRows = append(explainRows, expRow)
	}

	return analyzeExplainRows(ctx, explainRows), nil
}

func analyzeExplainRows(ctx *sqlContext, explainRows []ExplainRow) []ExplainRow {
	// translate
	// SelectType
	for i := range explainRows {
		row := &explainRows[i]
		if ex, ok := explainSelectType[row.SelectType.RawValue]; ok {
			row.SelectType.ToolTip = locale.Localize(ctx.GetLanguage(), ex, nil)
		}

		// access type
		if ex, ok := explainAccessType[row.AccessType.RawValue]; ok {
			row.AccessType.ToolTip = locale.Localize(ctx.GetLanguage(), ex, nil)
		}
		if ex, ok := explainAccessTypeRule[row.AccessType.RawValue]; ok {
			row.AccessType.Results = append(row.AccessType.Results, &ExplainRuleResult{
				Level: ex.Level,
				Msg:   locale.Localize(ctx.GetLanguage(), ex.Msg, nil),
			})
		}

		// extra
		tips := []string{}
		for k, v := range explainExtra {
			if strings.Contains(row.Extra.RawValue, k) {
				tips = append(tips, locale.Localize(ctx.GetLanguage(), v, nil))
			}
		}
		if len(tips) > 0 {
			joinChar := locale.Localize(ctx.GetLanguage(), IndexSuggestionMessageJoin, nil)
			row.Extra.ToolTip = strings.Join(tips, joinChar)
		}

		for _, v := range getSQLExplainRuleByHeader(SQLExplainHeaderKeyExtra) {
			if matchKey, ok := v.Params["value"]; ok {
				if strings.Contains(row.Extra.RawValue, matchKey.(string)) {
					row.Extra.Results = append(row.Extra.Results, &ExplainRuleResult{
						Level: v.Level,
						Msg:   locale.Localize(ctx.GetLanguage(), v.Msg, nil),
					})
				}
			}
		}

		// rows
		// 有这么多数据满足索引条件
		for _, rule := range getSQLExplainRuleByHeader(SQLExplainHeaderKeyRows) {
			maxRow, ok := rule.Params["max_rows"].(int64)
			if ok && row.Rows.RawValue > maxRow {
				row.Rows.Results = append(row.Rows.Results, &ExplainRuleResult{
					Level: rule.Level,
					Msg:   locale.Localize(ctx.GetLanguage(), rule.Msg, nil),
				})
			}
		}
		// where条件过滤后的数据
		if row.Filtered > 0 {
			qRows := int64(float64(row.Rows.RawValue) * (float64(row.Filtered) / 100.0))
			for _, rule := range getSQLExplainRuleByHeader(SQLExplainHeaderKeyFilter) {
				maxRow, maxRowOk := rule.Params["max_rows"].(int64)
				minFilter, maxFitOk := rule.Params["min_filtered"].(float64)
				if maxRowOk && maxFitOk {
					if row.hasKeys() && row.Filtered < minFilter && row.Rows.RawValue >= maxRow {
						row.Rows.Results = append(row.Rows.Results, &ExplainRuleResult{
							Level: rule.Level,
							Msg: locale.Localize(ctx.GetLanguage(), rule.Msg, map[string]interface{}{
								"rows":     row.Rows.RawValue,
								"filtered": row.Filtered,
							}),
						})
					}
				} else if maxRowOk {
					if qRows > maxRow {
						row.Rows.Results = append(row.Rows.Results, &ExplainRuleResult{
							Level: rule.Level,
							Msg:   locale.Localize(ctx.GetLanguage(), rule.Msg, nil),
						})
					}
				} else if maxFitOk {

				}
			}

		}

		// @TODO key is NULL ?
	}

	return explainRows
}

func (mg *MysqlGroup) lastQueryCost(ctx *sqlContext) (float64, error) {
	row, err := mg.instance.mysql.QueryContext(ctx.Context, "SHOW SESSION STATUS LIKE 'last_query_cost'")
	if err != nil {
		return 0, err
	}
	defer row.Close()

	var name string
	var cost float64
	if !row.Next() {
		return 0, nil
	}
	err = row.Scan(&name, &cost)
	if err != nil {
		return 0, err
	}
	return cost, nil
}

// nullString null able string
func nullString(buf []byte) string {
	if buf == nil {
		return "NULL"
	}
	return string(buf)
}

// nullInt null able int
func nullInt(buf []byte) int64 {
	if buf == nil {
		return 0
	}
	i, _ := strconv.ParseInt(string(buf), 10, 64)
	return i
}

// nullFloat null able float
func nullFloat(buf []byte) float64 {
	if buf == nil {
		return 0
	}
	f, _ := strconv.ParseFloat(string(buf), 64)
	return f
}

// ExplainScalability ACCESS TYPE对应的运算复杂度 [AccessType]scalability map
var explainScalability = map[string]string{
	"NULL":            "NULL",
	"ALL":             "O(n)",
	"index":           "O(n)",
	"range":           "O(log n)+",
	"index_subquery":  "O(log n)+",
	"unique_subquery": "O(log n)+",
	"index_merge":     "O(log n)+",
	"ref_or_null":     "O(log n)+",
	"fulltext":        "O(log n)+",
	"ref":             "O(log n)",
	"eq_ref":          "O(log n)",
	"const":           "O(1)",
	"system":          "O(1)",
}

// ExplainSelectType EXPLAIN中SELECT TYPE会出现的类型

var explainSelectType = map[string]*i18n.Message{
	"SIMPLE":               {ID: "SQLExplainSelectTypeSimple", Other: "简单SELECT(不使用UNION或子查询等)."},
	"PRIMARY":              {ID: "SQLExplainSelectTypePrimary", Other: "最外层的select."},
	"UNION":                {ID: "SQLExplainSelectTypeUnion", Other: "UNION中的第二个或后面的SELECT查询, 不依赖于外部查询的结果集."},
	"DEPENDENT":            {ID: "SQLExplainSelectTypeDependent", Other: "UNION中的第二个或后面的SELECT查询, 依赖于外部查询的结果集."},
	"UNION RESULT":         {ID: "SQLExplainSelectTypeUnionResult", Other: "UNION查询的结果集."},
	"SUBQUERY":             {ID: "SQLExplainSelectTypeSubquery", Other: "子查询中的第一个SELECT查询, 不依赖于外部查询的结果集."},
	"DEPENDENT SUBQUERY":   {ID: "SQLExplainSelectTypeDependentSubquery", Other: "子查询中的第一个SELECT查询, 依赖于外部查询的结果集."},
	"DERIVED":              {ID: "SQLExplainSelectTypeDerived", Other: "用于from子句里有子查询的情况. MySQL会递归执行这些子查询, 把结果放在临时表里."},
	"MATERIALIZED":         {ID: "SQLExplainSelectTypeMaterialized", Other: "Materialized subquery."},
	"UNCACHEABLE SUBQUERY": {ID: "SQLExplainSelectTypeUncacheableSubquery", Other: "结果集不能被缓存的子查询, 必须重新为外层查询的每一行进行评估."},
	"UNCACHEABLE UNION":    {ID: "SQLExplainSelectTypeUncacheableUnion", Other: "UNION中的第二个或后面的select查询, 属于不可缓存的子查询（类似于UNCACHEABLE SUBQUERY）."},
}

const (
	explainAccessTypeAll   = "ALL"
	explainAccessTypeIndex = "index" // scan entire index
)

// ExplainAccessType EXPLAIN中ACCESS TYPE会出现的类型
var explainAccessType = map[string]*i18n.Message{
	"system":               {ID: "SQLExplainAccessTypeSystem", Other: "这是const连接类型的一种特例, 该表仅有一行数据(=系统表)."},
	"const":                {ID: "SQLExplainAccessTypeConst", Other: `const用于使用常数值比较PRIMARY KEY时, 当查询的表仅有一行时, 使用system. 例:SELECT * FROM tbl WHERE col = 1.`},
	"eq_ref":               {ID: "SQLExplainAccessTypeEqRef", Other: `除const类型外最好的可能实现的连接类型. 它用在一个索引的所有部分被连接使用并且索引是UNIQUE或PRIMARY KEY, 对于每个索引键, 表中只有一条记录与之匹配. 例: 'SELECT * FROM RefTbl, tbl WHERE RefTbl.col=tbl.col;'.`},
	"ref":                  {ID: "SQLExplainAccessTypeRef", Other: `连接不能基于关键字选择单个行, 可能查找到多个符合条件的行. 叫做ref是因为索引要跟某个参考值相比较. 这个参考值或者是一个数, 或者是来自一个表里的多表查询的结果值. 例:'SELECT * FROM tbl WHERE idx_col=expr;'.`},
	"fulltext":             {ID: "SQLExplainAccessTypeFulltext", Other: "查询时使用 FULLTEXT 索引."},
	"ref_or_null":          {ID: "SQLExplainAccessTypeRefOrNull", Other: "如同ref, 但是MySQL必须在初次查找的结果里找出null条目, 然后进行二次查找."},
	"index_merge":          {ID: "SQLExplainAccessTypeIndexMerge", Other: `表示使用了索引合并优化方法. 在这种情况下. key列包含了使用的索引的清单, key_len包含了使用的索引的最长的关键元素. 详情请见 8.2.1.4, “Index Merge Optimization”.`},
	"unique_subquery":      {ID: "SQLExplainAccessTypeUniqueSubquery", Other: `在某些IN查询中使用此种类型，而不是常规的ref:'value IN (SELECT PrimaryKey FROM SingleTable WHERE SomeExpr)'`},
	"index_subquery":       {ID: "SQLExplainAccessTypeIndexSubquery", Other: "在某些IN查询中使用此种类型, 与 unique_subquery 类似, 但是查询的是非唯一索引性索引."},
	"range":                {ID: "SQLExplainAccessTypeRange", Other: `只检索给定范围的行, 使用一个索引来选择行. key列显示使用了哪个索引. key_len包含所使用索引的最长关键元素.`},
	explainAccessTypeIndex: {ID: "SQLExplainAccessTypeIndex", Other: "全表扫描, 只是扫描表的时候按照索引次序进行而不是行. 主要优点就是避免了排序, 但是开销仍然非常大."},
	explainAccessTypeAll:   {ID: "SQLExplainAccessTypeAll", Other: `最坏的情况, 从头到尾全表扫描.`},
}

var explainAccessTypeRule = map[string]*ExplainRule{
	explainAccessTypeAll: {
		Level: ExplainRuleLevelError,
		Msg:   &i18n.Message{ID: "SQLExplainAccessTypeWarningUsingIndex", Other: "全表扫描，将严重影响数据库性能，请添加索引过滤条件"},
	},
	explainAccessTypeIndex: {
		Level: ExplainRuleLevelError,
		Msg:   &i18n.Message{ID: "SQLExplainAccessTypeWarningUsingIndex", Other: "需要扫描整个索引，将严重影响数据库性能，请添加索引过滤条件"},
	},
}

// ExplainExtra Extra信息解读
// https://dev.mysql.com/doc/refman/8.0/en/explain-output.html
// sql/opt_explain_traditional.cc:traditional_extra_tags
var explainExtra = map[string]*i18n.Message{
	"Using temporary": {ID: "SQLExplainExtraUsingTemporary", Other: "表示MySQL在对查询结果排序时使用临时表. 常见于排序order by和分组查询group by."},
	// 即使使用内存排序，MySQL仍标记为filesort
	"Using filesort":                    {ID: "SQLExplainExtraUsingFilesort", Other: "MySQL会对结果使用一个外部索引排序,而不是从表里按照索引次序读到相关内容. 可能在内存或者磁盘上进行排序. MySQL中无法利用索引完成的排序操作称为'文件排序'(即使使用内存排序，MySQL仍标记为filesort)."},
	"Using index condition":             {ID: "SQLExplainExtraUsingIndexCondition", Other: "在5.6版本后加入的新特性（Index Condition Pushdown）。Using index condition 会先条件过滤索引，过滤完索引后找到所有符合索引条件的数据行，随后用 WHERE 子句中的其他条件去过滤这些数据行。"},
	"Range checked for each record":     {ID: "SQLExplainExtraRangeCheckedForEachRecord", Other: "MySQL没有发现好的可以使用的索引,但发现如果来自前面的表的列值已知,可能部分索引可以使用。"},
	"Using where with pushed condition": {ID: "SQLExplainExtraUsingWhereWithPushedCondition", Other: "这是一个仅仅在NDBCluster存储引擎中才会出现的信息，打开condition pushdown优化功能才可能被使用。"},
	"Using MRR":                         {ID: "SQLExplainExtraUsingMRR", Other: "使用了 MRR Optimization IO 层面进行了优化，减少 IO 方面的开销。"},
	"Skip_open_table":                   {ID: "SQLExplainExtraSkipOpenTable", Other: "Tables are read using the Multi-Range Read optimization strategy."},
	"Open_frm_only":                     {ID: "SQLExplainExtraOpenFrmOnly", Other: "Table files do not need to be opened. The information is already available from the data dictionary."},
	"Open_full_table":                   {ID: "SQLExplainExtraOpenFullTable", Other: "Unoptimized information lookup. Table information must be read from the data dictionary and by reading table files."},
	"Scanned":                           {ID: "SQLExplainExtraScanned", Other: "This indicates how many directory scans the server performs when processing a query for INFORMATION_SCHEMA tables."},
	"Using index for group-by":          {ID: "SQLExplainExtraUsingIndexForGroupBy", Other: "Similar to the Using index table access method, Using index for group-by indicates that MySQL found an index that can be used to retrieve all columns of a GROUP BY or DISTINCT query without any extra disk access to the actual table. Additionally, the index is used in the most efficient way so that for each group, only a few index entries are read."},
	"Start temporary":                   {ID: "SQLExplainExtraStartTemporary", Other: "This indicates temporary table use for the semi-join Duplicate Weedout strategy.Start"},
	"End temporary":                     {ID: "SQLExplainExtraEndTemporary", Other: "This indicates temporary table use for the semi-join Duplicate Weedout strategy.End"},
	"FirstMatch":                        {ID: "SQLExplainExtraFirstMatch", Other: "The semi-join FirstMatch join shortcutting strategy is used for tbl_name."},
	"Materialize":                       {ID: "SQLExplainExtraMaterialize", Other: "Materialized subquery"},
	"Start materialize":                 {ID: "SQLExplainExtraStartMaterialize", Other: "Materialized subquery Start"},
	"End materialize":                   {ID: "SQLExplainExtraEndMaterialize", Other: "Materialized subquery End"},
	"unique row not found":              {ID: "SQLExplainExtraUniqueRowNotFound", Other: "For a query such as SELECT ... FROM tbl_name, no rows satisfy the condition for a UNIQUE index or PRIMARY KEY on the table."},
	// "Scan":                                                "",
	// "Impossible ON condition":                             "",
	// "Ft_hints:":                                           "",
	// "Backward index scan":                                 "",
	// "Recursive":                                           "",
	// "Table function:":                                     "",
	"Index dive skipped due to FORCE":                     {ID: "SQLExplainExtraIndexDiveSkippedDueToFORCE", Other: "This item applies to NDB tables only. It means that MySQL Cluster is using the Condition Pushdown optimization to improve the efficiency of a direct comparison between a nonindexed column and a constant. In such cases, the condition is “pushed down” to the cluster's data nodes and is evaluated on all data nodes simultaneously. This eliminates the need to send nonmatching rows over the network, and can speed up such queries by a factor of 5 to 10 times over cases where Condition Pushdown could be but is not used."},
	"Impossible WHERE noticed after reading const tables": {ID: "SQLExplainExtraImpossibleWhereNoticedAfterReadingConstTables", Other: "查询了所有const(和system)表, 但发现WHERE查询条件不起作用."},
	"Using where":                              {ID: "SQLExplainExtraUsingWhere", Other: "WHERE条件用于筛选出与下一个表匹配的数据然后返回给客户端. 除非故意做的全表扫描, 否则连接类型是ALL或者是index, 且在Extra列的值中没有Using Where, 则该查询可能是有问题的."},
	"Using join buffer":                        {ID: "SQLExplainExtraUsingJoinBuffer", Other: "从已有连接中找被读入缓存的数据, 并且通过缓存来完成与当前表的连接."},
	"Using index":                              {ID: "SQLExplainExtraUsingIndex", Other: "只需通过索引就可以从表中获取列的信息, 无需额外去读取真实的行数据. 如果查询使用的列值仅仅是一个简单索引的部分值, 则会使用这种策略来优化查询."},
	"const row not found":                      {ID: "SQLExplainExtraConstRowNotFound", Other: "空表做类似 SELECT ... FROM tbl_name 的查询操作."},
	"Distinct":                                 {ID: "SQLExplainExtraDistinct", Other: "MySQL is looking for distinct values, so it stops searching for more rows for the current row combination after it has found the first matching row."},
	"Full scan on NULL key":                    {ID: "SQLExplainExtraFullScanOnNULLKey", Other: "子查询中的一种优化方式, 常见于无法通过索引访问null值."},
	"Impossible HAVING":                        {ID: "SQLExplainExtraImpossibleHAVING", Other: "HAVING条件过滤没有效果, 返回已有查询的结果集."},
	"Impossible WHERE":                         {ID: "SQLExplainExtraImpossibleWHERE", Other: "WHERE条件过滤没有效果, 最终是全表扫描."},
	"LooseScan":                                {ID: "SQLExplainExtraLooseScan", Other: "使用半连接LooseScan策略."},
	"No matching min/max row":                  {ID: "SQLExplainExtraNoMatchingMinMaxRow", Other: "没有行满足查询的条件, 如 SELECT MIN(...) FROM ... WHERE condition."},
	"no matching row in const table":           {ID: "SQLExplainExtraNoMatchingRowInConstTable", Other: "对于连接查询, 列未满足唯一索引的条件或表为空."},
	"No matching rows after partition pruning": {ID: "SQLExplainExtraNoMatchingRowsAfterPartitionPruning", Other: "对于DELETE 或 UPDATE, 优化器在分区之后, 未发现任何要删除或更新的内容. 类似查询 Impossible WHERE."},
	"No tables used":                           {ID: "SQLExplainExtraNoTablesUsed", Other: "查询没有FROM子句, 或者有一个 FROM DUAL子句."},
	"Not exists":                               {ID: "SQLExplainExtraNotExists", Other: "MySQL能够对LEFT JOIN查询进行优化, 并且在查找到符合LEFT JOIN条件的行后, 则不再查找更多的行."},
	"Plan isn't ready yet":                     {ID: "SQLExplainExtraPlanIsntReadyYet", Other: "This value occurs with EXPLAIN FOR CONNECTION when the optimizer has not finished creating the execution plan for the statement executing in the named connection. If execution plan output comprises multiple lines, any or all of them could have this Extra value, depending on the progress of the optimizer in determining the full execution plan."},
	"Select tables optimized away":             {ID: "SQLExplainExtraSelectTablesOptimizedAway", Other: "仅通过使用索引，优化器可能仅从聚合函数结果中返回一行。如：在没有 GROUP BY 子句的情况下，基于索引优化 MIN/MAX 操作，或者对于 MyISAM 存储引擎优化 COUNT(*) 操作，不必等到执行阶段再进行计算，查询执行计划生成的阶段即完成优化。"},
	"Using intersect":                          {ID: "SQLExplainExtraUsingIntersect", Other: "开启了index merge，即：对多个索引分别进行条件扫描，然后将它们各自的结果进行合并，使用的算法为：index_merge_intersection"},
	"Using union":                              {ID: "SQLExplainExtraUsingUnion", Other: "开启了index merge，即：对多个索引分别进行条件扫描，然后将它们各自的结果进行合并，使用的算法为：index_merge_union"},
	"Using sort_union":                         {ID: "SQLExplainExtraUsingSortUnion", Other: "开启了index merge，即：对多个索引分别进行条件扫描，然后将它们各自的结果进行合并，使用的算法为：index_merge_sort_union"},
}

var explainRuleMap map[string]*ExplainRule

const (
	// extra
	SQLExplainHeaderKeyExtra     = "Extra"
	SQLExplainRuleExtraTemporary = "sql_explain_rule_extra_using_temporary"
	SQLExplainRuleExtraFileSort  = "sql_explain_rule_extra_using_filesort"

	// rows
	SQLExplainHeaderKeyRows    = "rows"
	SQLExplainRuleRowsMax      = "sql_explain_rule_rows_max"
	SQLExplainRuleRowsQueryMax = "sql_explain_rule_rows_query_max"

	// filter
	SQLExplainHeaderKeyFilter = "filtered"
	SQLExplainRuleFilterMin   = "sql_explain_rule_filter_min"
)

func GetSQLExplainRule(key string) *ExplainRule {
	return explainRuleMap[key]
}

func getSQLExplainRuleByHeader(header string) []*ExplainRule {
	var rules []*ExplainRule
	for _, rule := range explainRuleMap {
		if rule.ExplainHeader == header {
			rules = append(rules, rule)
		}
	}
	return rules
}

func init() {
	explainRuleMap = make(map[string]*ExplainRule)

	explainRuleMap[SQLExplainRuleExtraTemporary] = &ExplainRule{
		Key:           SQLExplainRuleExtraTemporary,
		ExplainHeader: SQLExplainHeaderKeyExtra,
		Level:         ExplainRuleLevelError,
		Params: map[string]interface{}{
			"value": "Using temporary",
		},
		Msg: &i18n.Message{ID: "SQLExplainExtraWarningUsingTemporary", Other: "产生临时表，将严重影响数据库性能"},
	}

	explainRuleMap[SQLExplainRuleExtraFileSort] = &ExplainRule{
		Key:           SQLExplainRuleExtraFileSort,
		ExplainHeader: SQLExplainHeaderKeyExtra,
		Level:         ExplainRuleLevelError,
		Params: map[string]interface{}{
			"value": "Using filesort",
		},
		Msg: &i18n.Message{ID: "SQLExplainExtraWarningUsingFilesort", Other: "产生外部排序，将严重影响数据库性能"},
	}

	explainRuleMap[SQLExplainRuleRowsMax] = &ExplainRule{
		Key:           SQLExplainRuleRowsMax,
		ExplainHeader: SQLExplainHeaderKeyRows,
		Level:         ExplainRuleLevelWarn,
		Params: map[string]interface{}{
			"max_rows": int64(100000),
		},
		Msg: &i18n.Message{ID: "SQLExplainRowsTooManyRows", Other: "估算需要扫描的行数较多"},
	}

	explainRuleMap[SQLExplainRuleFilterMin] = &ExplainRule{
		Key:           SQLExplainRuleFilterMin,
		ExplainHeader: SQLExplainHeaderKeyFilter,
		Level:         ExplainRuleLevelWarn,
		Params: map[string]interface{}{
			"max_rows":     int64(100000),
			"min_filtered": float64(20),
		},
		Msg: &i18n.Message{ID: "SQLExplainFilteredTooLow", Other: "存储引擎返回了{{.rows}}行数据，但只有{{.filtered}}%的数据符合WHERE条件，可以认为索引选择度不高，导致存储引擎返回了大量不符合WHERE条件的数据"},
	}
}

type ExplainRuleLevel int

const (
	ExplainRuleLevelNormal ExplainRuleLevel = 0
	ExplainRuleLevelNotice ExplainRuleLevel = 1
	ExplainRuleLevelWarn   ExplainRuleLevel = 2
	ExplainRuleLevelError  ExplainRuleLevel = 3
	ExplainRuleLevelPanic  ExplainRuleLevel = 4
)

type ExplainRule struct {
	Key           string
	ExplainHeader string
	Msg           *i18n.Message
	Level         ExplainRuleLevel
	Params        map[string]interface{}
}

type ExplainRuleResult struct {
	Msg   string           `json:"msg"`
	Level ExplainRuleLevel `json:"level"`
	//Params map[string]interface{}
}
