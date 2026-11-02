package optimizer

import (
	"database/sql"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"github.com/nicksnyder/go-i18n/v2/i18n"
)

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

type explainHeaderCacheKey struct {
	catalog  *sqli18n.Catalog
	language string
}

var explainRowHeadersMap sync.Map
var explainMessageJoin = &i18n.Message{ID: "IndexSuggestionMessageJoin", Other: ", "}

// ExplainRowIssue represents an issue found on a single explain row.
type ExplainRowIssue struct {
	Severity   analysis.Severity `json:"severity"`
	Message    string            `json:"message"`
	MessageRef *MessageRef       `json:"message_ref,omitempty"`
}

// ExplainRow single explain row
type ExplainRow struct {
	ID           int           `json:"id"`
	SelectType   ExplainString `json:"selectType"`
	TableName    string        `json:"tableName"`
	Partitions   string        `json:"partitions"`
	AccessType   ExplainString `json:"accessType"`
	PossibleKeys []string      `json:"possibleKeys"`
	Key          string        `json:"key"`
	keys         []string
	KeyLen       string             `json:"keyLen"`
	Ref          []string           `json:"ref"`
	Rows         ExplainInt64       `json:"rows"`
	Filtered     float64            `json:"filtered"`
	Scalability  string             `json:"scalability"`
	Extra        ExplainString      `json:"extra"`
	Issues       []*ExplainRowIssue `json:"issues,omitempty"`
}

func (er *ExplainRow) hasKeys() bool {
	return len(er.keys) > 0 && er.keys[0] != "NULL"
}

// ExplainFloat64 explain float wrapper
type ExplainFloat64 struct {
	RawValue float64              `json:"rawValue"`
	ToolTip  string               `json:"toolTip"`
	Results  []*ExplainRuleResult `json:"results"`
}

// ExplainInt64 explain int wrapper
type ExplainInt64 struct {
	RawValue int64                `json:"rawValue"`
	ToolTip  string               `json:"toolTip"`
	Results  []*ExplainRuleResult `json:"results"`
}

// ExplainString explain string wrapper
type ExplainString struct {
	ToolTipRefs      []MessageRef         `json:"tool_tip_refs,omitempty"`
	ToolTipSeparator *MessageRef          `json:"tool_tip_separator,omitempty"`
	RawValue         string               `json:"rawValue"`
	ToolTip          string               `json:"toolTip"`
	Results          []*ExplainRuleResult `json:"results"`
}

// ExplainRuleLevel explain rule level
type ExplainRuleLevel int

const (
	ExplainRuleLevelNormal ExplainRuleLevel = 0
	ExplainRuleLevelNotice ExplainRuleLevel = 1
	ExplainRuleLevelWarn   ExplainRuleLevel = 2
	ExplainRuleLevelError  ExplainRuleLevel = 3
	ExplainRuleLevelPanic  ExplainRuleLevel = 4
)

// ExplainRule explain rule
type ExplainRule struct {
	Key           string
	ExplainHeader string
	Msg           *i18n.Message
	Level         ExplainRuleLevel
	Params        map[string]any
}

// ExplainRuleResult explain rule result
type ExplainRuleResult struct {
	Msg        string           `json:"msg"`
	MessageRef *MessageRef      `json:"message_ref,omitempty"`
	Level      ExplainRuleLevel `json:"level"`
}

const (
	explainAccessTypeAll   = "ALL"
	explainAccessTypeIndex = "index"
)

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

var explainSelectType = map[string]*i18n.Message{
	"SIMPLE":             {ID: "SQLExplainSelectTypeSimple", Other: "Simple SELECT (not using UNION or subqueries)."},
	"PRIMARY":            {ID: "SQLExplainSelectTypePrimary", Other: "Outermost SELECT."},
	"UNION":              {ID: "SQLExplainSelectTypeUnion", Other: "Second or later SELECT in a UNION, not dependent on outer query result set."},
	"DEPENDENT":          {ID: "SQLExplainSelectTypeDependent", Other: "Second or later SELECT in a UNION, dependent on outer query result set."},
	"UNION RESULT":       {ID: "SQLExplainSelectTypeUnionResult", Other: "Result set of a UNION query."},
	"SUBQUERY":           {ID: "SQLExplainSelectTypeSubquery", Other: "First SELECT in a subquery, not dependent on outer query result set."},
	"DEPENDENT SUBQUERY": {ID: "SQLExplainSelectTypeDependentSubquery", Other: "First SELECT in a subquery, dependent on outer query result set."},
	"DERIVED":            {ID: "SQLExplainSelectTypeDerived", Other: "Derived table (subquery in FROM clause)."},
	"MATERIALIZED":       {ID: "SQLExplainSelectTypeMaterialized", Other: "Materialized subquery."},
}

var explainAccessType = map[string]*i18n.Message{
	"system":               {ID: "SQLExplainAccessTypeSystem", Other: "Special case of const join type, the table has only one row (= system table)."},
	"const":                {ID: "SQLExplainAccessTypeConst", Other: "Used when comparing PRIMARY KEY with a constant value."},
	"eq_ref":               {ID: "SQLExplainAccessTypeEqRef", Other: "Best possible join type after const."},
	"ref":                  {ID: "SQLExplainAccessTypeRef", Other: "Join cannot select a single row based on key, may find multiple matching rows."},
	"fulltext":             {ID: "SQLExplainAccessTypeFulltext", Other: "The query uses a FULLTEXT index."},
	"ref_or_null":          {ID: "SQLExplainAccessTypeRefOrNull", Other: "Like ref, but MySQL must search for null entries in the initial result."},
	"index_merge":          {ID: "SQLExplainAccessTypeIndexMerge", Other: "Indicates index merge optimization is used."},
	"unique_subquery":      {ID: "SQLExplainAccessTypeUniqueSubquery", Other: "Used in certain IN queries instead of regular ref."},
	"index_subquery":       {ID: "SQLExplainAccessTypeIndexSubquery", Other: "Used in certain IN queries, similar to unique_subquery."},
	"range":                {ID: "SQLExplainAccessTypeRange", Other: "Only retrieves rows in a given range, using an index to select rows."},
	explainAccessTypeIndex: {ID: "SQLExplainAccessTypeIndex", Other: "Full table scan, but scans the table in index order instead of row order."},
	explainAccessTypeAll:   {ID: "SQLExplainAccessTypeAll", Other: "Worst case scenario, full table scan from start to end."},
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
	SQLExplainHeaderKeyExtra     = "Extra"
	SQLExplainRuleExtraTemporary = "sql_explain_rule_extra_using_temporary"
	SQLExplainRuleExtraFileSort  = "sql_explain_rule_extra_using_filesort"
	SQLExplainHeaderKeyRows      = "rows"
	SQLExplainRuleRowsMax        = "sql_explain_rule_rows_max"
	SQLExplainHeaderKeyFilter    = "filtered"
	SQLExplainRuleFilterMin      = "sql_explain_rule_filter_min"
)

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
		Params: map[string]any{
			"value": "Using temporary",
		},
		Msg: &i18n.Message{ID: "SQLExplainExtraWarningUsingTemporary", Other: "Using temporary table will severely impact database performance."},
	}

	explainRuleMap[SQLExplainRuleExtraFileSort] = &ExplainRule{
		Key:           SQLExplainRuleExtraFileSort,
		ExplainHeader: SQLExplainHeaderKeyExtra,
		Level:         ExplainRuleLevelError,
		Params: map[string]any{
			"value": "Using filesort",
		},
		Msg: &i18n.Message{ID: "SQLExplainExtraWarningUsingFilesort", Other: "Using external sorting will severely impact database performance."},
	}

	explainRuleMap[SQLExplainRuleRowsMax] = &ExplainRule{
		Key:           SQLExplainRuleRowsMax,
		ExplainHeader: SQLExplainHeaderKeyRows,
		Level:         ExplainRuleLevelWarn,
		Params: map[string]any{
			"max_rows": int64(100000),
		},
		Msg: &i18n.Message{ID: "SQLExplainRowsTooManyRows", Other: "Estimated number of rows to scan is too high."},
	}

	explainRuleMap[SQLExplainRuleFilterMin] = &ExplainRule{
		Key:           SQLExplainRuleFilterMin,
		ExplainHeader: SQLExplainHeaderKeyFilter,
		Level:         ExplainRuleLevelWarn,
		Params: map[string]any{
			"max_rows":     int64(100000),
			"min_filtered": float64(20),
		},
		Msg: &i18n.Message{ID: "SQLExplainFilteredTooLow", Other: "Storage engine returned {{.rows}} rows, but only {{.filtered}}% match the WHERE condition."},
	}
}

func resolveExplainThresholds(config *RulePolicy) ExplainThresholdConfig {
	defaults := DefaultExplainThresholdConfig()
	thresholds := *defaults
	if config == nil || config.ExplainThresholds == nil {
		return thresholds
	}

	cfg := config.ExplainThresholds
	if cfg.RowsMax > 0 {
		thresholds.RowsMax = cfg.RowsMax
	}
	if cfg.FilterMaxRows > 0 {
		thresholds.FilterMaxRows = cfg.FilterMaxRows
	}
	if cfg.FilterMinRatio > 0 && cfg.FilterMinRatio <= 100 {
		thresholds.FilterMinRatio = cfg.FilterMinRatio
	}
	return thresholds
}

// ExplainRowHeaders returns localized explain row headers.
func ExplainRowHeaders(ctx *db.DBContext) []string {
	key := explainHeaderCacheKey{
		catalog:  ctx.GetLocaleCatalog(),
		language: ctx.GetLanguage(),
	}

	header, ok := explainRowHeadersMap.Load(key)
	if !ok {
		hs := make([]string, 0, len(explainRowHeaders))
		for _, h := range explainRowHeaders {
			hs = append(hs, ctx.Localize(h, nil))
		}
		explainRowHeadersMap.Store(key, hs)
		header = hs
	}
	hs := header.([]string)
	cp := make([]string, len(hs))
	copy(cp, hs)
	return cp
}

func executeExplainPlain(dbCtx *db.DBContext, sql string, config *RulePolicy) ([]ExplainRow, error) {
	explainSQL := fmt.Sprintf("EXPLAIN %s", sql)
	resRows, err := dbCtx.GetDB().Raw(explainSQL).Rows()
	if err != nil {
		return nil, fmt.Errorf("execute EXPLAIN failed: %w", err)
	}
	defer resRows.Close()

	rows, err := parseExplainRows(dbCtx, resRows, config)
	if err != nil {
		return nil, fmt.Errorf("parse EXPLAIN rows failed: %w", err)
	}

	for i := range rows {
		analyzeIndexUsage(dbCtx, &rows[i])
	}

	return rows, nil
}

func parseExplainRows(ctx *db.DBContext, resRows *sql.Rows, config *RulePolicy) ([]ExplainRow, error) {
	var selectType, table, partitions, accessType, possibleKeys, key, keyLen, ref, extra, rows, filtered []byte
	id := new(sql.NullInt64)
	explainFields := make([]any, 0)
	fields := map[string]any{
		"id":            id,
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

	var parsedRows []ExplainRow
	for resRows.Next() {
		if err := resRows.Scan(explainFields...); err != nil {
			return nil, err
		}

		expRow := ExplainRow{
			ID:           int(id.Int64),
			SelectType:   ExplainString{RawValue: nullString(selectType)},
			TableName:    nullString(table),
			Partitions:   nullString(partitions),
			AccessType:   ExplainString{RawValue: nullString(accessType)},
			PossibleKeys: strings.Split(nullString(possibleKeys), ","),
			Key:          nullString(key),
			keys:         strings.Split(nullString(key), ","),
			KeyLen:       nullString(keyLen),
			Ref:          strings.Split(nullString(ref), ","),
			Rows:         ExplainInt64{RawValue: nullInt(rows)},
			Filtered:     nullFloat(filtered),
			Extra:        ExplainString{RawValue: nullString(extra)},
		}

		if expRow.Filtered > 100.00 {
			expRow.Filtered = 100.00
		}
		expRow.Scalability = explainScalability[expRow.AccessType.RawValue]
		parsedRows = append(parsedRows, expRow)
	}

	if err := resRows.Err(); err != nil {
		return nil, err
	}
	return analyzeExplainRows(ctx, parsedRows, config), nil
}

func analyzeExplainRows(ctx *db.DBContext, explainRows []ExplainRow, config *RulePolicy) []ExplainRow {
	thresholds := resolveExplainThresholds(config)

	extraCheck := getSQLExplainRuleByHeader(SQLExplainHeaderKeyExtra)
	rowsCheck := getSQLExplainRuleByHeader(SQLExplainHeaderKeyRows)
	filterCheck := getSQLExplainRuleByHeader(SQLExplainHeaderKeyFilter)

	for i := range explainRows {
		row := &explainRows[i]

		if ex, ok := explainSelectType[row.SelectType.RawValue]; ok {
			row.SelectType.ToolTip = ctx.Localize(ex, nil)
			row.SelectType.ToolTipRefs = []MessageRef{*NewMessageRef(ex, nil)}
		}
		if ex, ok := explainAccessType[row.AccessType.RawValue]; ok {
			row.AccessType.ToolTip = ctx.Localize(ex, nil)
			row.AccessType.ToolTipRefs = []MessageRef{*NewMessageRef(ex, nil)}
		}
		if ex, ok := explainAccessTypeRule[row.AccessType.RawValue]; ok {
			row.AccessType.Results = append(row.AccessType.Results, &ExplainRuleResult{
				Level:      ex.Level,
				Msg:        ctx.Localize(ex.Msg, nil),
				MessageRef: NewMessageRef(ex.Msg, nil),
			})
		}

		tips := make([]string, 0)
		keys := make([]string, 0, len(explainExtra))
		for key := range explainExtra {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v := explainExtra[k]
			if strings.Contains(row.Extra.RawValue, k) {
				tips = append(tips, ctx.Localize(v, nil))
				row.Extra.ToolTipRefs = append(row.Extra.ToolTipRefs, *NewMessageRef(v, nil))
			}
		}
		if len(tips) > 0 {
			joinChar := ctx.Localize(explainMessageJoin, nil)
			row.Extra.ToolTip = strings.Join(tips, joinChar)
			row.Extra.ToolTipSeparator = NewMessageRef(explainMessageJoin, nil)
		}

		for _, v := range extraCheck {
			if matchKey, ok := v.Params["value"]; ok {
				if strings.Contains(row.Extra.RawValue, matchKey.(string)) {
					row.Extra.Results = append(row.Extra.Results, &ExplainRuleResult{
						Level:      v.Level,
						Msg:        ctx.Localize(v.Msg, nil),
						MessageRef: NewMessageRef(v.Msg, nil),
					})
				}
			}
		}

		for _, rule := range rowsCheck {
			maxRow, ok := rule.Params["max_rows"].(int64)
			if rule.Key == SQLExplainRuleRowsMax {
				maxRow = thresholds.RowsMax
				ok = true
			}
			if ok && row.Rows.RawValue > maxRow {
				row.Rows.Results = append(row.Rows.Results, &ExplainRuleResult{
					Level:      rule.Level,
					Msg:        ctx.Localize(rule.Msg, nil),
					MessageRef: NewMessageRef(rule.Msg, nil),
				})
			}
		}

		if row.Filtered > 0 {
			qRows := int64(float64(row.Rows.RawValue) * (float64(row.Filtered) / 100.0))
			for _, rule := range filterCheck {
				maxRow, maxRowOK := rule.Params["max_rows"].(int64)
				minFilter, minFilterOK := rule.Params["min_filtered"].(float64)
				if rule.Key == SQLExplainRuleFilterMin {
					maxRow = thresholds.FilterMaxRows
					minFilter = thresholds.FilterMinRatio
					maxRowOK = true
					minFilterOK = true
				}
				if maxRowOK && minFilterOK {
					if row.hasKeys() && row.Filtered < minFilter && row.Rows.RawValue >= maxRow {
						args := map[string]any{
							"rows":     row.Rows.RawValue,
							"filtered": row.Filtered,
						}
						row.Rows.Results = append(row.Rows.Results, &ExplainRuleResult{
							Level:      rule.Level,
							Msg:        ctx.Localize(rule.Msg, args),
							MessageRef: NewMessageRef(rule.Msg, args),
						})
					}
				} else if maxRowOK {
					if qRows > maxRow {
						row.Rows.Results = append(row.Rows.Results, &ExplainRuleResult{
							Level:      rule.Level,
							Msg:        ctx.Localize(rule.Msg, nil),
							MessageRef: NewMessageRef(rule.Msg, nil),
						})
					}
				}
			}
		}
	}

	return explainRows
}

// explainRowsToIssues converts raw EXPLAIN rows into Issues. It is currently
// used only in tests and is NOT called from the main analysis path.
// Before wiring it into the main path, it must be refactored to produce
// coordinated evidence (DiagnosticFact / ImpactAssessment) rather than raw
// Issues, so that it does not form a second independent Issue source that
// bypasses the diagnostic coordinator. See diagnostic_causality_design.md §11.
func explainRowsToIssues(rows []ExplainRow) []*Issue {
	issues := make([]*Issue, 0, len(rows))
	for i := range rows {
		issues = append(issues, buildExplainIssuesByRow(&rows[i])...)
	}
	return deduplicateIssues(issues)
}

func buildExplainIssuesByRow(row *ExplainRow) []*Issue {
	if row == nil {
		return nil
	}

	var issues []*Issue
	for _, r := range row.AccessType.Results {
		issues = append(issues, newIssueFromExplainRow(row, r.Msg, r.Level, IssueFullTableScan, IssueCategoryIndex, row.AccessType.ToolTip))
	}

	extraType := issueTypeFromExplainExtra(row.Extra.RawValue)
	extraCategory := IssueCategorySortGrp
	if extraType == IssueIndexNotUsed {
		extraCategory = IssueCategoryIndex
	}
	for _, r := range row.Extra.Results {
		issues = append(issues, newIssueFromExplainRow(row, r.Msg, r.Level, extraType, extraCategory, row.Extra.ToolTip))
	}

	rowsType := IssueExplainRowsTooMany
	if row.Key != "NULL" && row.Filtered > 0 && row.Filtered < 20 && row.Rows.RawValue >= 100000 {
		rowsType = IssuePoorSelectivity
	}
	for _, r := range row.Rows.Results {
		issues = append(issues, newIssueFromExplainRow(row, r.Msg, r.Level, rowsType, IssueCategoryIndex, ""))
	}

	return issues
}

func newIssueFromExplainRow(row *ExplainRow, msg string, level ExplainRuleLevel,
	issueType IssueType, category IssueCategory, detail string) *Issue {

	return &Issue{
		ID:           nextIssueID("EXP"),
		Rule:         "explain",
		Source:       SourceExplain,
		Category:     category,
		Type:         issueType,
		Severity:     explainRuleLevelToSeverity(level),
		Clause:       "PLAN",
		Table:        row.TableName,
		QueryBlockID: row.ID,
		PlanPath:     fmt.Sprintf("explain.rows[%d]", row.ID),
		ExplainLine:  row.ID,
		Message:      msg,
		Detail:       detail,
		AccessType:   row.AccessType.RawValue,
		CurrentKey:   row.Key,
		PossibleKeys: joinExplainKeys(row.PossibleKeys),
		Rows:         row.Rows.RawValue,
		Filtered:     row.Filtered,
		Extra:        row.Extra.RawValue,
		LocationKey:  "",
	}
}

func issueTypeFromExplainExtra(extra string) IssueType {
	switch {
	case strings.Contains(extra, "Using temporary"):
		return IssueTempTable
	case strings.Contains(extra, "Using filesort"):
		return IssueFilesort
	default:
		return IssueIndexNotUsed
	}
}

func explainRuleLevelToSeverity(level ExplainRuleLevel) analysis.Severity {
	switch level {
	case ExplainRuleLevelPanic:
		return analysis.SeverityCritical
	case ExplainRuleLevelError:
		return analysis.SeverityError
	case ExplainRuleLevelWarn:
		return analysis.SeverityWarning
	case ExplainRuleLevelNotice:
		return analysis.SeverityNotice
	default:
		return analysis.SeverityInfo
	}
}

func joinExplainKeys(keys []string) string {
	if len(keys) == 0 {
		return ""
	}
	filtered := make([]string, 0, len(keys))
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" || key == "NULL" {
			continue
		}
		filtered = append(filtered, key)
	}
	return strings.Join(filtered, ",")
}

func nullString(buf []byte) string {
	if buf == nil {
		return "NULL"
	}
	return string(buf)
}

func nullInt(buf []byte) int64 {
	if buf == nil {
		return 0
	}
	i, _ := strconv.ParseInt(string(buf), 10, 64)
	return i
}

func nullFloat(buf []byte) float64 {
	if buf == nil {
		return 0
	}
	f, _ := strconv.ParseFloat(string(buf), 64)
	return f
}

var explainIssueFullTableScan = &i18n.Message{ID: "ExplainIssueFullTableScan", Other: "Full table scan occurred (type=ALL, key=NULL)! No index was used."}
var explainIssueIndexScanCovering = &i18n.Message{ID: "ExplainIssueIndexScanCovering", Other: "Full index scan (type=index), but it is a covering index (Using index), so no table lookup is needed."}
var explainIssueIndexScanNoCovering = &i18n.Message{ID: "ExplainIssueIndexScanNoCovering", Other: "Full index scan (type=index) and requires table lookup, which performs poorly similar to a full table scan."}
var explainIssueGoodIndexHit = &i18n.Message{ID: "ExplainIssueGoodIndexHit", Other: "Successfully hit index! Index used: {{.Key}}, Access type: {{.AccessType}}"}
var explainIssueUsingFilesort = &i18n.Message{ID: "ExplainIssueUsingFilesort", Other: "Hit index, but cannot be used for sorting, causing Using filesort."}
var explainIssueCoveringIndex = &i18n.Message{ID: "ExplainIssueCoveringIndex", Other: "Covering index! No table lookup needed, excellent performance."}
var explainIssueIndexConditionPushdown = &i18n.Message{ID: "ExplainIssueIndexConditionPushdown", Other: "Triggered Index Condition Pushdown (ICP), reducing table lookups."}

func analyzeIndexUsage(ctx *db.DBContext, row *ExplainRow) {
	if row.TableName == "" || row.TableName == "NULL" {
		return
	}
	if strings.HasPrefix(row.TableName, "<") && strings.HasSuffix(row.TableName, ">") {
		return
	}

	accessType := row.AccessType.RawValue
	usedKey := row.Key
	extraInfo := row.Extra.RawValue

	if usedKey == "" || usedKey == "NULL" || accessType == "ALL" {
		row.Issues = append(row.Issues, &ExplainRowIssue{
			Severity: analysis.SeverityError,
			Message:  ctx.Localize(explainIssueFullTableScan, nil),
			MessageRef: &MessageRef{
				ID:      explainIssueFullTableScan.ID,
				Default: explainIssueFullTableScan.Other,
			},
		})
		return
	}

	if accessType == "index" {
		if strings.Contains(extraInfo, "Using index") {
			row.Issues = append(row.Issues, &ExplainRowIssue{
				Severity: analysis.SeverityWarning,
				Message:  ctx.Localize(explainIssueIndexScanCovering, nil),
				MessageRef: &MessageRef{
					ID:      explainIssueIndexScanCovering.ID,
					Default: explainIssueIndexScanCovering.Other,
				},
			})
		} else {
			row.Issues = append(row.Issues, &ExplainRowIssue{
				Severity: analysis.SeverityError,
				Message:  ctx.Localize(explainIssueIndexScanNoCovering, nil),
				MessageRef: &MessageRef{
					ID:      explainIssueIndexScanNoCovering.ID,
					Default: explainIssueIndexScanNoCovering.Other,
				},
			})
		}
		return
	}

	goodTypes := map[string]bool{
		"range":       true,
		"ref":         true,
		"eq_ref":      true,
		"const":       true,
		"system":      true,
		"index_merge": true,
	}

	if goodTypes[accessType] && usedKey != "" && usedKey != "NULL" {
		args := map[string]interface{}{"Key": usedKey, "AccessType": accessType}
		msg := ctx.Localize(explainIssueGoodIndexHit, args)
		row.Issues = append(row.Issues, &ExplainRowIssue{
			Severity: analysis.SeverityInfo,
			Message:  msg,
			MessageRef: &MessageRef{
				ID:      explainIssueGoodIndexHit.ID,
				Args:    args,
				Default: explainIssueGoodIndexHit.Other,
			},
		})

		if strings.Contains(extraInfo, "Using filesort") {
			row.Issues = append(row.Issues, &ExplainRowIssue{
				Severity: analysis.SeverityWarning,
				Message:  ctx.Localize(explainIssueUsingFilesort, nil),
				MessageRef: &MessageRef{
					ID:      explainIssueUsingFilesort.ID,
					Default: explainIssueUsingFilesort.Other,
				},
			})
		}

		if strings.Contains(extraInfo, "Using index") {
			row.Issues = append(row.Issues, &ExplainRowIssue{
				Severity: analysis.SeverityInfo,
				Message:  ctx.Localize(explainIssueCoveringIndex, nil),
				MessageRef: &MessageRef{
					ID:      explainIssueCoveringIndex.ID,
					Default: explainIssueCoveringIndex.Other,
				},
			})
		}

		if strings.Contains(extraInfo, "Using index condition") {
			row.Issues = append(row.Issues, &ExplainRowIssue{
				Severity: analysis.SeverityInfo,
				Message:  ctx.Localize(explainIssueIndexConditionPushdown, nil),
				MessageRef: &MessageRef{
					ID:      explainIssueIndexConditionPushdown.ID,
					Default: explainIssueIndexConditionPushdown.Other,
				},
			})
		}
	}
}
