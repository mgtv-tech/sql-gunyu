package mysql

import (
	"database/sql"
	"log/slog"
	"strconv"
	"strings"
	"sync"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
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
	Filtered     float64       `json:"filtered"`    // 5.6 JSON, 5.7+, 5.5 EXTENDED - Percentage of data remaining after server-side filtering of data returned by the storage engine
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

func (mg *MysqlGroup) queryExplain(ctx *db.DBContext, rawSQL string) (*SQLExplainResult, error) {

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
// rows: Number of rows matched by the expression
// filtered: Estimated filter rate after WHERE condition filtering on the data output by the storage engine
func parseExplainRows(ctx *db.DBContext, resRows *sql.Rows) ([]ExplainRow, error) {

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

func analyzeExplainRows(ctx *db.DBContext, explainRows []ExplainRow) []ExplainRow {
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
		// This many rows satisfy the index condition
		for _, rule := range getSQLExplainRuleByHeader(SQLExplainHeaderKeyRows) {
			maxRow, ok := rule.Params["max_rows"].(int64)
			if ok && row.Rows.RawValue > maxRow {
				row.Rows.Results = append(row.Rows.Results, &ExplainRuleResult{
					Level: rule.Level,
					Msg:   locale.Localize(ctx.GetLanguage(), rule.Msg, nil),
				})
			}
		}
		// Data after WHERE condition filtering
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

func (mg *MysqlGroup) lastQueryCost(ctx *db.DBContext) (float64, error) {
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

// ExplainScalability Computational complexity corresponding to ACCESS TYPE [AccessType]scalability map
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

// ExplainSelectType Types that appear as SELECT TYPE in EXPLAIN output

var explainSelectType = map[string]*i18n.Message{
	"SIMPLE":               {ID: "SQLExplainSelectTypeSimple", Other: "Simple SELECT (not using UNION or subqueries)."},
	"PRIMARY":              {ID: "SQLExplainSelectTypePrimary", Other: "Outermost SELECT."},
	"UNION":                {ID: "SQLExplainSelectTypeUnion", Other: "Second or later SELECT in a UNION, not dependent on outer query result set."},
	"DEPENDENT":            {ID: "SQLExplainSelectTypeDependent", Other: "Second or later SELECT in a UNION, dependent on outer query result set."},
	"UNION RESULT":         {ID: "SQLExplainSelectTypeUnionResult", Other: "Result set of a UNION query."},
	"SUBQUERY":             {ID: "SQLExplainSelectTypeSubquery", Other: "First SELECT in a subquery, not dependent on outer query result set."},
	"DEPENDENT SUBQUERY":   {ID: "SQLExplainSelectTypeDependentSubquery", Other: "First SELECT in a subquery, dependent on outer query result set."},
	"DERIVED":              {ID: "SQLExplainSelectTypeDerived", Other: "Derived table (subquery in FROM clause). MySQL recursively executes these subqueries and puts results in a temporary table."},
	"MATERIALIZED":         {ID: "SQLExplainSelectTypeMaterialized", Other: "Materialized subquery."},
	"UNCACHEABLE SUBQUERY": {ID: "SQLExplainSelectTypeUncacheableSubquery", Other: "Subquery whose result cannot be cached and must be re-evaluated for each row of the outer query."},
	"UNCACHEABLE UNION":    {ID: "SQLExplainSelectTypeUncacheableUnion", Other: "Second or later SELECT in a UNION that belongs to an uncacheable subquery (similar to UNCACHEABLE SUBQUERY)."},
}

const (
	explainAccessTypeAll   = "ALL"
	explainAccessTypeIndex = "index" // scan entire index
)

// ExplainAccessType Types that appear as ACCESS TYPE in EXPLAIN output
var explainAccessType = map[string]*i18n.Message{
	"system":               {ID: "SQLExplainAccessTypeSystem", Other: "Special case of const join type, the table has only one row (= system table)."},
	"const":                {ID: "SQLExplainAccessTypeConst", Other: `Used when comparing PRIMARY KEY with a constant value. When the queried table has only one row, system is used. Example: SELECT * FROM tbl WHERE col = 1.`},
	"eq_ref":               {ID: "SQLExplainAccessTypeEqRef", Other: `Best possible join type after const. Used when all parts of an index are used by the join and the index is UNIQUE or PRIMARY KEY. For each index key, only one record in the table matches. Example: 'SELECT * FROM RefTbl, tbl WHERE RefTbl.col=tbl.col;'.`},
	"ref":                  {ID: "SQLExplainAccessTypeRef", Other: `Join cannot select a single row based on key, may find multiple matching rows. Called ref because the index is compared against a reference value. This reference value is either a number or a result value from a multi-table query. Example: 'SELECT * FROM tbl WHERE idx_col=expr;'.`},
	"fulltext":             {ID: "SQLExplainAccessTypeFulltext", Other: "The query uses a FULLTEXT index."},
	"ref_or_null":          {ID: "SQLExplainAccessTypeRefOrNull", Other: "Like ref, but MySQL must search for null entries in the initial result, then perform a second lookup."},
	"index_merge":          {ID: "SQLExplainAccessTypeIndexMerge", Other: `Indicates index merge optimization is used. In this case, the key column contains a list of indexes used, and key_len contains the longest key element of the indexes used. See 8.2.1.4, "Index Merge Optimization" for details.`},
	"unique_subquery":      {ID: "SQLExplainAccessTypeUniqueSubquery", Other: `Used in certain IN queries instead of regular ref: 'value IN (SELECT PrimaryKey FROM SingleTable WHERE SomeExpr)'`},
	"index_subquery":       {ID: "SQLExplainAccessTypeIndexSubquery", Other: "Used in certain IN queries, similar to unique_subquery, but queries non-unique indexes."},
	"range":                {ID: "SQLExplainAccessTypeRange", Other: `Only retrieves rows in a given range, using an index to select rows. The key column shows which index is used. key_len contains the longest key element of the index used.`},
	explainAccessTypeIndex: {ID: "SQLExplainAccessTypeIndex", Other: "Full table scan, but scans the table in index order instead of row order. Main advantage is avoiding sorting, but overhead is still very high."},
	explainAccessTypeAll:   {ID: "SQLExplainAccessTypeAll", Other: `Worst case scenario, full table scan from start to end.`},
}

var explainAccessTypeRule = map[string]*ExplainRule{
	explainAccessTypeAll: {
		Level: ExplainRuleLevelError,
		Msg:   &i18n.Message{ID: "SQLExplainAccessTypeAllWarning", Other: "Full table scan will severely impact database performance. Please add index filter conditions."},
	},
	explainAccessTypeIndex: {
		Level: ExplainRuleLevelError,
		Msg:   &i18n.Message{ID: "SQLExplainAccessTypeIndexWarning", Other: "Scanning entire index will severely impact database performance. Please add index filter conditions."},
	},
}

// ExplainExtra Interpretation of Extra information
// https://dev.mysql.com/doc/refman/8.0/en/explain-output.html
// sql/opt_explain_traditional.cc:traditional_extra_tags
var explainExtra = map[string]*i18n.Message{
	"Using temporary": {ID: "SQLExplainExtraUsingTemporary", Other: "MySQL uses a temporary table when sorting query results. Common in ORDER BY and GROUP BY queries."},
	// Even when using in-memory sorting, MySQL still marks it as filesort
	"Using filesort":                    {ID: "SQLExplainExtraUsingFilesort", Other: "MySQL uses an external index sort on the results instead of reading related content from the table in index order. Sorting may be done in memory or on disk. Sorting operations that cannot use indexes in MySQL are called 'filesort' (even when using memory sorting, MySQL still marks it as filesort)."},
	"Using index condition":             {ID: "SQLExplainExtraUsingIndexCondition", Other: "New feature added in version 5.6 (Index Condition Pushdown). Using index condition first filters the index, finds all data rows matching the index condition, then filters those rows using other conditions in the WHERE clause."},
	"Range checked for each record":     {ID: "SQLExplainExtraRangeCheckedForEachRecord", Other: "MySQL did not find a good index to use, but found that some indexes might be usable if column values from preceding tables are known."},
	"Using where with pushed condition": {ID: "SQLExplainExtraUsingWhereWithPushedCondition", Other: "This information only appears in NDBCluster storage engine when condition pushdown optimization is enabled."},
	"Using MRR":                         {ID: "SQLExplainExtraUsingMRR", Other: "MRR Optimization is used at the IO level to reduce IO overhead."},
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
	"Index dive skipped due to FORCE":                     {ID: "SQLExplainExtraIndexDiveSkippedDueToFORCE", Other: "This item applies to NDB tables only. It means that MySQL Cluster is using the Condition Pushdown optimization to improve the efficiency of a direct comparison between a nonindexed column and a constant. In such cases, the condition is 'pushed down' to the cluster's data nodes and is evaluated on all data nodes simultaneously. This eliminates the need to send nonmatching rows over the network, and can speed up such queries by a factor of 5 to 10 times over cases where Condition Pushdown could be but is not used."},
	"Impossible WHERE noticed after reading const tables": {ID: "SQLExplainExtraImpossibleWhereNoticedAfterReadingConstTables", Other: "All const (and system) tables were queried, but the WHERE condition was found to have no effect."},
	"Using where":                              {ID: "SQLExplainExtraUsingWhere", Other: "WHERE condition is used to filter data matching the next table and return it to the client. Unless doing an intentional full table scan, if the join type is ALL or index and there is no Using Where in the Extra column, the query may be problematic."},
	"Using join buffer":                        {ID: "SQLExplainExtraUsingJoinBuffer", Other: "Data read from existing connections is found in the buffer, and the join with the current table is completed through the cache."},
	"Using index":                              {ID: "SQLExplainExtraUsingIndex", Other: "Column information can be retrieved from the table using only the index, without reading actual row data. This strategy is used to optimize queries when only a portion of a simple index value is needed."},
	"const row not found":                      {ID: "SQLExplainExtraConstRowNotFound", Other: "Query operation like SELECT ... FROM tbl_name on an empty table."},
	"Distinct":                                 {ID: "SQLExplainExtraDistinct", Other: "MySQL is looking for distinct values, so it stops searching for more rows for the current row combination after it has found the first matching row."},
	"Full scan on NULL key":                    {ID: "SQLExplainExtraFullScanOnNULLKey", Other: "An optimization method in subqueries, commonly seen when null values cannot be accessed via index."},
	"Impossible HAVING":                        {ID: "SQLExplainExtraImpossibleHAVING", Other: "HAVING condition has no filtering effect, returning the existing query result set."},
	"Impossible WHERE":                         {ID: "SQLExplainExtraImpossibleWHERE", Other: "WHERE condition has no filtering effect, resulting in a full table scan."},
	"LooseScan":                                {ID: "SQLExplainExtraLooseScan", Other: "Semi-join LooseScan strategy is used."},
	"No matching min/max row":                  {ID: "SQLExplainExtraNoMatchingMinMaxRow", Other: "No rows satisfy the query condition, such as SELECT MIN(...) FROM ... WHERE condition."},
	"no matching row in const table":           {ID: "SQLExplainExtraNoMatchingRowInConstTable", Other: "For join queries, column does not satisfy unique index condition or table is empty."},
	"No matching rows after partition pruning": {ID: "SQLExplainExtraNoMatchingRowsAfterPartitionPruning", Other: "For DELETE or UPDATE, the optimizer found no content to delete or update after partition pruning. Similar to Impossible WHERE."},
	"No tables used":                           {ID: "SQLExplainExtraNoTablesUsed", Other: "Query has no FROM clause, or has a FROM DUAL clause."},
	"Not exists":                               {ID: "SQLExplainExtraNotExists", Other: "MySQL can optimize LEFT JOIN queries and stops searching for more rows after finding a row that satisfies the LEFT JOIN condition."},
	"Plan isn't ready yet":                     {ID: "SQLExplainExtraPlanIsntReadyYet", Other: "This value occurs with EXPLAIN FOR CONNECTION when the optimizer has not finished creating the execution plan for the statement executing in the named connection. If execution plan output comprises multiple lines, any or all of them could have this Extra value, depending on the progress of the optimizer in determining the full execution plan."},
	"Select tables optimized away":             {ID: "SQLExplainExtraSelectTablesOptimizedAway", Other: "Using only indexes, the optimizer may return only one row from aggregate function results. For example, optimizing MIN/MAX operations based on indexes without GROUP BY clause, or optimizing COUNT(*) for MyISAM storage engine. Calculation is completed during query plan generation without waiting for execution."},
	"Using intersect":                          {ID: "SQLExplainExtraUsingIntersect", Other: "Index merge is enabled: multiple indexes are scanned separately for conditions, then their results are merged using the index_merge_intersection algorithm."},
	"Using union":                              {ID: "SQLExplainExtraUsingUnion", Other: "Index merge is enabled: multiple indexes are scanned separately for conditions, then their results are merged using the index_merge_union algorithm."},
	"Using sort_union":                         {ID: "SQLExplainExtraUsingSortUnion", Other: "Index merge is enabled: multiple indexes are scanned separately for conditions, then their results are merged using the index_merge_sort_union algorithm."},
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
		Msg: &i18n.Message{ID: "SQLExplainExtraWarningUsingTemporary", Other: "Using temporary table will severely impact database performance."},
	}

	explainRuleMap[SQLExplainRuleExtraFileSort] = &ExplainRule{
		Key:           SQLExplainRuleExtraFileSort,
		ExplainHeader: SQLExplainHeaderKeyExtra,
		Level:         ExplainRuleLevelError,
		Params: map[string]interface{}{
			"value": "Using filesort",
		},
		Msg: &i18n.Message{ID: "SQLExplainExtraWarningUsingFilesort", Other: "Using external sorting will severely impact database performance."},
	}

	explainRuleMap[SQLExplainRuleRowsMax] = &ExplainRule{
		Key:           SQLExplainRuleRowsMax,
		ExplainHeader: SQLExplainHeaderKeyRows,
		Level:         ExplainRuleLevelWarn,
		Params: map[string]interface{}{
			"max_rows": int64(100000),
		},
		Msg: &i18n.Message{ID: "SQLExplainRowsTooManyRows", Other: "Estimated number of rows to scan is too high."},
	}

	explainRuleMap[SQLExplainRuleFilterMin] = &ExplainRule{
		Key:           SQLExplainRuleFilterMin,
		ExplainHeader: SQLExplainHeaderKeyFilter,
		Level:         ExplainRuleLevelWarn,
		Params: map[string]interface{}{
			"max_rows":     int64(100000),
			"min_filtered": float64(20),
		},
		Msg: &i18n.Message{ID: "SQLExplainFilteredTooLow", Other: "Storage engine returned {{.rows}} rows, but only {{.filtered}}% match the WHERE condition. This indicates low index selectivity, causing the storage engine to return a large amount of data that does not match the WHERE condition."},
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
