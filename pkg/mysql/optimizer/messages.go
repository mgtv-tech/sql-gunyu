package optimizer

import "github.com/nicksnyder/go-i18n/v2/i18n"

// ==================== AST Index Analyzer Messages ====================

var (
	OptForceIndexMessage = &i18n.Message{
		ID:    "OptForceIndexMessage",
		Other: "Using FORCE INDEX({{.Indexes}}), may prevent optimizer from choosing a better index",
	}
	OptForceIndexDetail = &i18n.Message{
		ID:    "OptForceIndexDetail",
		Other: "Using FORCE INDEX({{.Indexes}})",
	}
	OptForceIndexDetailScanRows = &i18n.Message{
		ID:    "OptForceIndexDetailScanRows",
		Other: "Using FORCE INDEX({{.Indexes}}), estimated {{.Rows}} rows scanned",
	}
	OptIgnoreIndexMessage = &i18n.Message{
		ID:    "OptIgnoreIndexMessage",
		Other: "Using IGNORE INDEX({{.Indexes}}), may prevent using the optimal index",
	}
	OptIgnoreIndexDetail = &i18n.Message{
		ID:    "OptIgnoreIndexDetail",
		Other: "Using IGNORE INDEX({{.Indexes}})",
	}
	OptIgnoreIndexDetailFullScan = &i18n.Message{
		ID:    "OptIgnoreIndexDetailFullScan",
		Other: "Using IGNORE INDEX({{.Indexes}}), current plan is full table scan, the ignored index may be effective",
	}
	OptFuncOnColMessage = &i18n.Message{
		ID:    "OptFuncOnColMessage",
		Other: "Function {{.Func}}() wrapping indexed column {{.Column}} will invalidate the index",
	}
	OptFuncOnColDetail = &i18n.Message{
		ID:    "OptFuncOnColDetail",
		Other: "WHERE condition uses function {{.Func}}() on column {{.Column}}, may invalidate the index",
	}
	OptFuncOnColDetailConfirmed = &i18n.Message{
		ID:    "OptFuncOnColDetailConfirmed",
		Other: "WHERE condition uses function {{.Func}}() on column {{.Column}}, may invalidate the index (EXPLAIN confirmed: full table scan)",
	}
	OptArithOnColMessage = &i18n.Message{
		ID:    "OptArithOnColMessage",
		Other: "Arithmetic operation on indexed column {{.Column}} will invalidate the index",
	}
	OptArithOnColDetail = &i18n.Message{
		ID:    "OptArithOnColDetail",
		Other: "WHERE condition performs arithmetic on column {{.Column}}, move the operation to the value side",
	}
	OptLikeWildcardMessage = &i18n.Message{
		ID:    "OptLikeWildcardMessage",
		Other: "LIKE pattern starts with wildcard, cannot use index on column {{.Column}}",
	}
	OptLikeWildcardDetail = &i18n.Message{
		ID:    "OptLikeWildcardDetail",
		Other: "Leading-wildcard LIKE cannot form a B-tree prefix range. Evaluate indexes on other filters and join keys while retaining LIKE as a residual predicate. Full-text search and prefix matching are not equivalent replacements; verify search semantics before rewriting.",
	}
	OptImplicitConvMessage = &i18n.Message{
		ID:    "OptImplicitConvMessage",
		Other: "Implicit type conversion on column {{.Table}}.{{.Column}} may invalidate the index",
	}
	OptImplicitConvDetail = &i18n.Message{
		ID:    "OptImplicitConvDetail",
		Other: "Column type is {{.DataType}}, value type mismatch, recommend unifying data types",
	}
)

// ==================== AST SQL Style Analyzer Messages ====================

var (
	OptSelectStarMessage = &i18n.Message{
		ID:    "OptSelectStarMessage",
		Other: "SELECT * may read unnecessary columns",
	}
	OptSelectStarDetail = &i18n.Message{
		ID:    "OptSelectStarDetail",
		Other: "Specify only needed columns to reduce network transfer and IO overhead, and enable covering index usage",
	}
	OptLimitNoOrderByMessage = &i18n.Message{
		ID:    "OptLimitNoOrderByMessage",
		Other: "Using LIMIT without ORDER BY, result set order is indeterminate",
	}
	OptLimitNoOrderByDetail = &i18n.Message{
		ID:    "OptLimitNoOrderByDetail",
		Other: "LIMIT queries without ORDER BY may return different results under different execution plans",
	}
)

// ==================== EXPLAIN Index Analyzer Messages ====================

var (
	OptFullTableScanMessage = &i18n.Message{
		ID:    "OptFullTableScanMessage",
		Other: "Table {{.Table}} performing full table scan, estimated {{.Rows}} rows",
	}
	OptFullTableScanDetail = &i18n.Message{
		ID:    "OptFullTableScanDetail",
		Other: "Full table scan reads every row in the table, severely impacts performance for large tables",
	}
	OptIndexNotUsedMessage = &i18n.Message{
		ID:    "OptIndexNotUsedMessage",
		Other: "Table {{.Table}} has candidate indexes but none are used",
	}
	OptIndexNotUsedDetail = &i18n.Message{
		ID:    "OptIndexNotUsedDetail",
		Other: "Candidate indexes: {{.PossibleKeys}}, but the optimizer chose a full table scan",
	}
	OptPoorSelectivityMessage = &i18n.Message{
		ID:    "OptPoorSelectivityMessage",
		Other: "Table {{.Table}} uses index {{.Key}} but selectivity is poor (scanning {{.Ratio}}% of rows)",
	}
	OptPoorSelectivityDetail = &i18n.Message{
		ID:    "OptPoorSelectivityDetail",
		Other: "Index {{.Key}} estimated {{.Rows}} rows / total {{.TotalRows}} = {{.Ratio}}%, insufficient selectivity",
	}
	OptCoveringIndexMissedMessage = &i18n.Message{
		ID:    "OptCoveringIndexMissedMessage",
		Other: "Table {{.Table}} index {{.Key}} does not cover query columns, needs {{.MissingCount}} additional column lookups",
	}
	OptCoveringIndexMissedDetail = &i18n.Message{
		ID:    "OptCoveringIndexMissedDetail",
		Other: "Missing columns: {{.MissingCols}}, extending index can avoid table lookups",
	}
	OptLeftPrefixMessage = &i18n.Message{
		ID:    "OptLeftPrefixMessage",
		Other: "Composite index {{.Index}} violates leftmost prefix rule",
	}
	OptLeftPrefixDetail = &i18n.Message{
		ID:    "OptLeftPrefixDetail",
		Other: "Index {{.Index}}({{.IndexCols}}) prefix column {{.FirstCol}} is not used in WHERE condition",
	}
)

// ==================== EXPLAIN Join Analyzer Messages ====================

var (
	OptJoinFullScanMessage = &i18n.Message{
		ID:    "OptJoinFullScanMessage",
		Other: "Table {{.Table}} uses {{.AccessType}} access method in JOIN, estimated {{.Rows}} rows",
	}
	OptJoinFullScanDetail = &i18n.Message{
		ID:    "OptJoinFullScanDetail",
		Other: "Table uses full table scan or full index scan, indicating JOIN condition column may lack an index",
	}
	OptBadDriverTableMessage = &i18n.Message{
		ID:    "OptBadDriverTableMessage",
		Other: "Driver table {{.Driver}}({{.DriverRows}} rows) is much larger than driven table {{.Inner}}({{.InnerRows}} rows), consider swapping JOIN order",
	}
	OptBadDriverTableDetail = &i18n.Message{
		ID:    "OptBadDriverTableDetail",
		Other: "Driver table rows / driven table rows = {{.Ratio}}, recommend using smaller table as driver",
	}
	OptJoinBufferMessage = &i18n.Message{
		ID:    "OptJoinBufferMessage",
		Other: "Table {{.Table}} JOIN uses join buffer ({{.Buffer}})",
	}
	OptJoinBufferDetail = &i18n.Message{
		ID:    "OptJoinBufferDetail",
		Other: "EXPLAIN reports buffered join processing. Its behavior and cost depend on the join algorithm and input sizes; buffer use alone does not prove missing indexes or a full scan for every input row.",
	}
	OptJoinNoIndexMessage = &i18n.Message{
		ID:    "OptJoinNoIndexMessage",
		Other: "Table {{.Table}} JOIN columns ({{.Columns}}) lack index coverage",
	}
	OptJoinNoIndexDetail = &i18n.Message{
		ID:    "OptJoinNoIndexDetail",
		Other: "Missing index coverage limits index lookup alternatives for this join. Whether an index helps depends on the join algorithm, join order, and selectivity; it does not imply a full scan for every input row.",
	}
	OptJoinCTEFullScanMessage = &i18n.Message{
		ID:    "OptJoinCTEFullScanMessage",
		Other: "CTE {{.CTE}} is full-scanned in JOIN ({{.AccessType}}), estimated {{.Rows}} rows",
	}
	OptJoinCTEFullScanDetail = &i18n.Message{
		ID:    "OptJoinCTEFullScanDetail",
		Other: "CTE materialized table lacks auto-generated index for the JOIN condition. Consider: 1) rewrite CTE as derived table to allow MySQL merge optimization; 2) ensure JOIN column types match; 3) reduce CTE result set size",
	}
)

// ==================== AST Join Static Analyzer Messages ====================

var (
	OptJoinMaxTableMessage = &i18n.Message{
		ID:    "OptJoinMaxTableMessage",
		Other: "JOIN involves {{.JoinTableCount}} tables, exceeding the maximum of {{.MaxJoinTableCount}}",
	}
	OptJoinMaxTableDetail = &i18n.Message{
		ID:    "OptJoinMaxTableDetail",
		Other: "Too many JOIN tables increases query complexity and execution cost, recommend splitting the query or reducing JOIN count",
	}
	OptJoinNoConditionMessage = &i18n.Message{
		ID:    "OptJoinNoConditionMessage",
		Other: "JOIN without ON condition, may produce Cartesian product",
	}
	OptJoinNoConditionDetail = &i18n.Message{
		ID:    "OptJoinNoConditionDetail",
		Other: "JOIN without ON condition generates Cartesian product of all rows from both tables, severely impacting performance",
	}
	OptJoinWhereColNoAliasMessage = &i18n.Message{
		ID:    "OptJoinWhereColNoAliasMessage",
		Other: "JOIN ON condition column lacks table alias prefix",
	}
	OptJoinWhereColNoAliasDetail = &i18n.Message{
		ID:    "OptJoinWhereColNoAliasDetail",
		Other: "In JOIN queries, ON condition columns should use table alias prefix to avoid ambiguity",
	}
	OptJoinFieldNoAliasMessage = &i18n.Message{
		ID:    "OptJoinFieldNoAliasMessage",
		Other: "JOIN SELECT field lacks table alias prefix",
	}
	OptJoinFieldNoAliasDetail = &i18n.Message{
		ID:    "OptJoinFieldNoAliasDetail",
		Other: "In JOIN queries, SELECT fields should use table alias prefix to avoid ambiguity and improve readability",
	}
	OptJoinFieldWildcardMessage = &i18n.Message{
		ID:    "OptJoinFieldWildcardMessage",
		Other: "JOIN query uses SELECT *, recommend specifying columns explicitly",
	}
	OptJoinFieldWildcardDetail = &i18n.Message{
		ID:    "OptJoinFieldWildcardDetail",
		Other: "SELECT * in JOIN queries reads all columns from all joined tables, increasing IO and network overhead",
	}
	OptJoinOnOpColMessage = &i18n.Message{
		ID:    "OptJoinOnOpColMessage",
		Other: "JOIN ON condition has function or arithmetic operation on column, may prevent index usage",
	}
	OptJoinOnOpColDetail = &i18n.Message{
		ID:    "OptJoinOnOpColDetail",
		Other: "Function or arithmetic on JOIN ON column invalidates the index, recommend moving operations to the value side",
	}
	OptJoinBlockedExistingIndexDetail = &i18n.Message{
		ID:    "OptJoinBlockedExistingIndexDetail",
		Other: "`{{.Expression}}` prevents `{{.Index}}` from serving this JOIN side",
	}
	OptJoinOnNotIndexASTMessage = &i18n.Message{
		ID:    "OptJoinOnNotIndexASTMessage",
		Other: "JOIN ON column {{.Table}}.{{.Column}} lacks an index",
	}
	OptJoinOnNotIndexASTDetail = &i18n.Message{
		ID:    "OptJoinOnNotIndexASTDetail",
		Other: "JOIN ON column without index causes full table scan for each driver table row, recommend creating index",
	}
	OptJoinOnColTypeMismatchMessage = &i18n.Message{
		ID:    "OptJoinOnColTypeMismatchMessage",
		Other: "JOIN ON columns {{.Columns}} have different data types ({{.LeftType}} vs {{.RightType}}), may cause implicit conversion",
	}
	OptJoinOnColTypeMismatchDetail = &i18n.Message{
		ID:    "OptJoinOnColTypeMismatchDetail",
		Other: "JOIN ON columns with different data types trigger implicit conversion, preventing index usage and degrading performance",
	}
	OptJoinOnColCharsetMismatchMessage = &i18n.Message{
		ID:    "OptJoinOnColCharsetMismatchMessage",
		Other: "JOIN ON columns {{.Columns}} have different character sets ({{.LeftCharset}} vs {{.RightCharset}})",
	}
	OptJoinOnColCharsetMismatchDetail = &i18n.Message{
		ID:    "OptJoinOnColCharsetMismatchDetail",
		Other: "JOIN ON columns with different character sets trigger implicit conversion, preventing index usage, recommend unifying character sets",
	}
	OptJoinCrossSchemaMessage = &i18n.Message{
		ID:    "OptJoinCrossSchemaMessage",
		Other: "JOIN references tables across databases ({{.Schemas}}), cross-database JOIN is forbidden",
	}
	OptJoinCrossSchemaDetail = &i18n.Message{
		ID:    "OptJoinCrossSchemaDetail",
		Other: "Cross-database JOIN increases coupling and operational risk, recommend querying within one database or syncing data before joining",
	}
)

// ==================== EXPLAIN Sort/Group Analyzer Messages ====================

var (
	OptFilesortMessage = &i18n.Message{
		ID:    "OptFilesortMessage",
		Other: "Query on table {{.Table}} triggered filesort, estimated {{.Rows}} rows to sort",
	}
	OptFilesortDetail = &i18n.Message{
		ID:    "OptFilesortDetail",
		Other: "Filesort requires extra memory and CPU to sort result set, recommend avoiding via index",
	}
	OptTempTableMessage = &i18n.Message{
		ID:    "OptTempTableMessage",
		Other: "Query on table {{.Table}} uses a temporary table",
	}
	OptTempTableDetail = &i18n.Message{
		ID:    "OptTempTableDetail",
		Other: "Temporary tables typically occur with GROUP BY, DISTINCT, or certain ORDER BY scenarios, increasing memory and IO overhead",
	}
	OptSortGroupNoIndexMessage = &i18n.Message{
		ID:    "OptSortGroupNoIndexMessage",
		Other: "{{.Type}} columns ({{.Columns}}) not covered by index, causing {{.Effect}}",
	}
	OptSortGroupNoIndexDetail = &i18n.Message{
		ID:    "OptSortGroupNoIndexDetail",
		Other: "Recommend creating composite index with WHERE equality columns + {{.Type}} columns",
	}
)

// ==================== GROUP BY / ORDER BY Rule Messages ====================

var (
	OptGroupByTooManyItemsMessage = &i18n.Message{
		ID:    "OptGroupByTooManyItemsMessage",
		Other: "GROUP BY has {{.Count}} columns, too many items may impact performance",
	}
	OptGroupByTooManyItemsDetail = &i18n.Message{
		ID:    "OptGroupByTooManyItemsDetail",
		Other: "GROUP BY columns exceed threshold (max {{.Max}}), recommend reducing GROUP BY columns or restructuring the query",
	}
	OptGroupByOpOnItemMessage = &i18n.Message{
		ID:    "OptGroupByOpOnItemMessage",
		Other: "GROUP BY item uses function or arithmetic operation, may prevent index usage",
	}
	OptGroupByOpOnItemDetail = &i18n.Message{
		ID:    "OptGroupByOpOnItemDetail",
		Other: "GROUP BY with function/arithmetic expressions cannot leverage index for grouping, recommend using plain columns",
	}
	OptGroupByDiffTableMessage = &i18n.Message{
		ID:    "OptGroupByDiffTableMessage",
		Other: "GROUP BY columns reference multiple tables",
	}
	OptGroupByDiffTableDetail = &i18n.Message{
		ID:    "OptGroupByDiffTableDetail",
		Other: "GROUP BY columns from different tables typically requires temporary table, recommend grouping by columns from a single table",
	}
	OptGroupByConstOrOrdinalMessage = &i18n.Message{
		ID:    "OptGroupByConstOrOrdinalMessage",
		Other: "GROUP BY item uses constant or ordinal position",
	}
	OptGroupByConstOrOrdinalDetail = &i18n.Message{
		ID:    "OptGroupByConstOrOrdinalDetail",
		Other: "GROUP BY should use explicit column references; constants or ordinal positions reduce readability and may cause unstable semantics",
	}
	OptGroupByNoOrderByMessage = &i18n.Message{
		ID:    "OptGroupByNoOrderByMessage",
		Other: "GROUP BY query has no ORDER BY clause",
	}
	OptGroupByNoOrderByDetail = &i18n.Message{
		ID:    "OptGroupByNoOrderByDetail",
		Other: "If result order matters, add explicit ORDER BY (typically using GROUP BY columns) to ensure deterministic output order",
	}
	OptGroupByNondeterministicMessage = &i18n.Message{
		ID:    "OptGroupByNondeterministicMessage",
		Other: "Non-deterministic GROUP BY: non-aggregated columns not in GROUP BY ({{.Columns}})",
	}
	OptGroupByNondeterministicDetail = &i18n.Message{
		ID:    "OptGroupByNondeterministicDetail",
		Other: "SELECT list contains columns that are neither aggregated nor listed in GROUP BY, which can produce unstable row values",
	}
	OptOrderByTooManyItemsMessage = &i18n.Message{
		ID:    "OptOrderByTooManyItemsMessage",
		Other: "ORDER BY has {{.Count}} columns, too many items may impact performance",
	}
	OptOrderByTooManyItemsDetail = &i18n.Message{
		ID:    "OptOrderByTooManyItemsDetail",
		Other: "ORDER BY columns exceed threshold (max {{.Max}}), recommend reducing ORDER BY columns",
	}
	OptOrderByOpOnItemMessage = &i18n.Message{
		ID:    "OptOrderByOpOnItemMessage",
		Other: "ORDER BY item uses function or arithmetic operation, may prevent index usage",
	}
	OptOrderByOpOnItemDetail = &i18n.Message{
		ID:    "OptOrderByOpOnItemDetail",
		Other: "ORDER BY with function/arithmetic expressions cannot leverage index for sorting, recommend using plain columns",
	}
	OptOrderByConstItemMessage = &i18n.Message{
		ID:    "OptOrderByConstItemMessage",
		Other: "ORDER BY item uses constant value",
	}
	OptOrderByConstItemDetail = &i18n.Message{
		ID:    "OptOrderByConstItemDetail",
		Other: "ORDER BY constants are not allowed, recommend sorting by explicit columns",
	}
	OptOrderByNotColumnMessage = &i18n.Message{
		ID:    "OptOrderByNotColumnMessage",
		Other: "ORDER BY item is not a column reference",
	}
	OptOrderByNotColumnDetail = &i18n.Message{
		ID:    "OptOrderByNotColumnDetail",
		Other: "ORDER BY with non-column expressions (constants, subqueries, etc.) may produce unexpected results",
	}
	OptOrderByMixedAscDescMessage = &i18n.Message{
		ID:    "OptOrderByMixedAscDescMessage",
		Other: "ORDER BY mixes ASC and DESC directions",
	}
	OptOrderByMixedAscDescDetail = &i18n.Message{
		ID:    "OptOrderByMixedAscDescDetail",
		Other: "Mixed ORDER BY directions may prevent index-ordered scan on older MySQL versions, consider consistent sort direction or matching composite index",
	}
	OptOrderByColumnLengthMessage = &i18n.Message{
		ID:    "OptOrderByColumnLengthMessage",
		Other: "ORDER BY column {{.Column}} has character length {{.Length}}, sorting on long columns is inefficient",
	}
	OptOrderByColumnLengthDetail = &i18n.Message{
		ID:    "OptOrderByColumnLengthDetail",
		Other: "Column character length exceeds threshold (max {{.Max}}), sorting on long string columns increases memory and CPU overhead",
	}
)

// ==================== Subquery Analyzer Messages ====================

var (
	OptDependentSubqueryMessage = &i18n.Message{
		ID:    "OptDependentSubqueryMessage",
		Other: "Dependent subquery (DEPENDENT SUBQUERY) detected, executes once per outer row",
	}
	OptDependentSubqueryDetail = &i18n.Message{
		ID:    "OptDependentSubqueryDetail",
		Other: "Dependent subquery cost = outer rows × subquery cost, recommend rewriting as JOIN",
	}
	OptExpensiveMaterializeMessage = &i18n.Message{
		ID:    "OptExpensiveMaterializeMessage",
		Other: "Materialized subquery has high cost ({{.Cost}})",
	}
	OptExpensiveMaterializeDetail = &i18n.Message{
		ID:    "OptExpensiveMaterializeDetail",
		Other: "Materialized subquery caches results to a temporary table, significant overhead for large result sets",
	}
	OptSelectListDependentSubqueryMessage = &i18n.Message{
		ID:    "OptSelectListDependentSubqueryMessage",
		Other: "Dependent subquery in SELECT list, executes once per outer row",
	}
	OptSelectListDependentSubqueryDetail = &i18n.Message{
		ID:    "OptSelectListDependentSubqueryDetail",
		Other: "Recommend rewriting as JOIN or extracting as independent query",
	}
	OptSubqueryToJoinMessage = &i18n.Message{
		ID:    "OptSubqueryToJoinMessage",
		Other: "IN subquery can be rewritten as JOIN (column: {{.Table}}.{{.Column}})",
	}
	OptSubqueryToJoinDetail = &i18n.Message{
		ID:    "OptSubqueryToJoinDetail",
		Other: "Rewriting IN (SELECT ...) as JOIN or EXISTS can utilize indexes for optimization",
	}
)

// ==================== Subquery Audit Rule Messages ====================

var (
	OptWhereHasSubqueryMessage = &i18n.Message{
		ID:    "OptWhereHasSubqueryMessage",
		Other: "Subqueries in WHERE clause are not recommended",
	}
	OptWhereHasSubqueryDetail = &i18n.Message{
		ID:    "OptWhereHasSubqueryDetail",
		Other: "Subqueries in WHERE clause may degrade performance, consider rewriting as JOIN",
	}
	OptWhereScalarSubqueryMessage = &i18n.Message{
		ID:    "OptWhereScalarSubqueryMessage",
		Other: "Scalar subquery in WHERE: ... {{.Op}} ({{.Subquery}})",
	}
	OptWhereScalarSubqueryDetail = &i18n.Message{
		ID:    "OptWhereScalarSubqueryDetail",
		Other: "Scalar subquery as comparison operand ({{.Op}}) is evaluated row-by-row. Consider: 1) rewrite as JOIN; 2) use EXISTS/IN instead; 3) cache subquery result in a variable if it returns a constant value",
	}
	OptSelectScalarSubqueryMessage = &i18n.Message{
		ID:    "OptSelectScalarSubqueryMessage",
		Other: "Scalar subquery in SELECT list: ({{.Subquery}})",
	}
	OptSelectScalarSubqueryDetail = &i18n.Message{
		ID:    "OptSelectScalarSubqueryDetail",
		Other: "Scalar subquery in SELECT is evaluated for each row of the outer query. Consider: 1) rewrite as LEFT JOIN; 2) move subquery to a CTE (WITH clause) if MySQL 8.0+",
	}
	OptMaxNestedSubqueryMessage = &i18n.Message{
		ID:    "OptMaxNestedSubqueryMessage",
		Other: "Nested subquery depth {{.Layer}} exceeds maximum {{.MaxLayer}}",
	}
	OptMaxNestedSubqueryDetail = &i18n.Message{
		ID:    "OptMaxNestedSubqueryDetail",
		Other: "Deeply nested subqueries increase query complexity and optimizer overhead, recommend flattening or rewriting as JOIN",
	}
	OptMaxSubqueryCountMessage = &i18n.Message{
		ID:    "OptMaxSubqueryCountMessage",
		Other: "Subquery count {{.Count}} exceeds maximum {{.MaxCount}}",
	}
	OptMaxSubqueryCountDetail = &i18n.Message{
		ID:    "OptMaxSubqueryCountDetail",
		Other: "Too many subqueries increase query complexity, recommend splitting or rewriting as JOIN",
	}
	OptNotInNullableColumnMessage = &i18n.Message{
		ID:    "OptNotInNullableColumnMessage",
		Other: "NOT IN subquery column {{.Column}} may contain NULL, which may cause empty result",
	}
	OptNotInNullableColumnDetail = &i18n.Message{
		ID:    "OptNotInNullableColumnDetail",
		Other: "When NOT IN subquery column contains NULL, the NOT IN condition evaluates to UNKNOWN for all rows, recommend using NOT EXISTS or adding IS NOT NULL filter",
	}

	OptSugWhereScalarSubqueryMessage = &i18n.Message{
		ID:    "OptSugWhereScalarSubqueryMessage",
		Other: "Rewrite WHERE scalar subquery as JOIN or variable",
	}
	OptSugWhereScalarSubqueryReason = &i18n.Message{
		ID:    "OptSugWhereScalarSubqueryReason",
		Other: "Scalar subquery as comparison operand ({{.Op}}) is evaluated row-by-row; rewriting as JOIN or caching into a variable can leverage indexes",
	}
	OptSugWhereScalarSubqueryActionMessage = &i18n.Message{
		ID:    "OptSugWhereScalarSubqueryActionMessage",
		Other: "Rewrite scalar subquery in WHERE as JOIN or cache in variable",
	}
	OptSugWhereScalarSubqueryActionSQL = &i18n.Message{
		ID: "OptSugWhereScalarSubqueryActionSQL",
		Other: "-- Original: ... {{.Op}} ({{.Subquery}})\n" +
			"-- Option 1: Rewrite as JOIN\n" +
			"SELECT t.* FROM <table> t\n" +
			"INNER JOIN ({{.Subquery}}) AS sub ON t.<col> {{.Op}} sub.<result_col>\n" +
			"\n" +
			"-- Option 2: Cache constant subquery in variable\n" +
			"SET @val = ({{.Subquery}});\n" +
			"SELECT * FROM <table> WHERE <col> {{.Op}} @val;",
	}

	OptSugSelectScalarSubqueryMessage = &i18n.Message{
		ID:    "OptSugSelectScalarSubqueryMessage",
		Other: "Rewrite SELECT scalar subquery as LEFT JOIN",
	}
	OptSugSelectScalarSubqueryReason = &i18n.Message{
		ID:    "OptSugSelectScalarSubqueryReason",
		Other: "Scalar subquery in SELECT is evaluated per row; rewriting as LEFT JOIN or CTE reduces execution count",
	}
	OptSugSelectScalarSubqueryActionMessage = &i18n.Message{
		ID:    "OptSugSelectScalarSubqueryActionMessage",
		Other: "Rewrite scalar subquery in SELECT as LEFT JOIN or CTE",
	}
	OptSugSelectScalarSubqueryActionSQL = &i18n.Message{
		ID: "OptSugSelectScalarSubqueryActionSQL",
		Other: "-- Original: SELECT ({{.Subquery}}) ...\n" +
			"-- Option 1: Rewrite as LEFT JOIN\n" +
			"SELECT sub.<col> FROM <table> t\n" +
			"LEFT JOIN (<subquery>) AS sub ON t.<key> = sub.<key>\n" +
			"\n" +
			"-- Option 2: MySQL 8.0+ use CTE\n" +
			"WITH sub AS ({{.Subquery}})\n" +
			"SELECT sub.<col> FROM <table> t\n" +
			"LEFT JOIN sub ON t.<key> = sub.<key>",
	}
	OptSugSelectScalarSubqueryActionMessage56 = &i18n.Message{
		ID:    "OptSugSelectScalarSubqueryActionMessage56",
		Other: "Rewrite scalar subquery in SELECT as LEFT JOIN",
	}
	OptSugSelectScalarSubqueryReason56 = &i18n.Message{
		ID:    "OptSugSelectScalarSubqueryReason56",
		Other: "Scalar subquery in SELECT is evaluated per row; rewriting as LEFT JOIN reduces execution count",
	}
	OptSugSelectScalarSubqueryActionSQL56 = &i18n.Message{
		ID: "OptSugSelectScalarSubqueryActionSQL56",
		Other: "-- Original: SELECT ({{.Subquery}}) ...\n" +
			"-- Rewrite as LEFT JOIN\n" +
			"SELECT sub.<col> FROM <table> t\n" +
			"LEFT JOIN (<subquery>) AS sub ON t.<key> = sub.<key>",
	}
)

// ==================== Index Advisor Messages ====================

var (
	OptSugCreateIndexMessage = &i18n.Message{
		ID:    "OptSugCreateIndexMessage",
		Other: "Create index to cover query conditions",
	}
	OptSugCreateIndexActionMessage = &i18n.Message{
		ID:    "OptSugCreateIndexActionMessage",
		Other: "Create index {{.IndexName}} on table {{.Table}}",
	}
	OptSugCoveringIndexMessage = &i18n.Message{
		ID:    "OptSugCoveringIndexMessage",
		Other: "Extend index to cover SELECT columns, avoiding table lookups",
	}
	OptSugCoveringIndexReason = &i18n.Message{
		ID:    "OptSugCoveringIndexReason",
		Other: "Extend existing index {{.Key}} by adding columns {{.Columns}} to achieve covering index",
	}
	OptSugSortGroupIndexMessage = &i18n.Message{
		ID:    "OptSugSortGroupIndexMessage",
		Other: "Create composite index including sort/group columns",
	}
	OptSugSortGroupIndexReason = &i18n.Message{
		ID:    "OptSugSortGroupIndexReason",
		Other: "Composite index containing WHERE equality columns + ORDER BY/GROUP BY columns eliminates filesort",
	}
	OptSugSimpleIndexMessage = &i18n.Message{
		ID:    "OptSugSimpleIndexMessage",
		Other: "Create index for columns {{.Columns}}",
	}
	OptSugSimpleIndexReason = &i18n.Message{
		ID:    "OptSugSimpleIndexReason",
		Other: "Create index for columns lacking index to improve query performance",
	}
	OptIndexBasisTableRows = &i18n.Message{
		ID:    "OptIndexBasisTableRows",
		Other: "table rows={{.Rows}}",
	}
	OptIndexBasisColumns = &i18n.Message{
		ID:    "OptIndexBasisColumns",
		Other: "columns=[{{.Columns}}]",
	}
	OptIndexBasisColumnStats = &i18n.Message{
		ID:    "OptIndexBasisColumnStats",
		Other: "{{.Column}} (cardinality={{.Cardinality}}, selectivity={{.Selectivity}})",
	}
	OptIndexBasisSeparator = &i18n.Message{
		ID:    "OptIndexBasisSeparator",
		Other: "; ",
	}
	OptIndexBasisSummary = &i18n.Message{
		ID: "OptIndexBasisSummary",
		Other: "table rows={{.Rows}}{{if .Columns}}; columns=[{{range $index, $column := .Columns}}{{if $index}}, {{end}}{{$column.Column}} " +
			"(cardinality={{$column.Cardinality}}, selectivity={{printf \"%.2f\" $column.Selectivity}}%){{end}}]{{end}}",
	}
	OptSugTooManyIndexesRisk = &i18n.Message{
		ID:    "OptSugTooManyIndexesRisk",
		Other: "Table currently has {{.Count}} indexes, adding indexes increases write overhead",
	}
	OptSugIndexReasonEq = &i18n.Message{
		ID:    "OptSugIndexReasonEq",
		Other: "{{.Column}} (equality condition, selectivity {{.Selectivity}})",
	}
	OptSugIndexReasonRange = &i18n.Message{
		ID:    "OptSugIndexReasonRange",
		Other: "{{.Column}} (range condition)",
	}
	OptSugIndexReasonOrder = &i18n.Message{
		ID:    "OptSugIndexReasonOrder",
		Other: "{{.Column}} (sort)",
	}
	OptSugIndexReasonGroup = &i18n.Message{
		ID:    "OptSugIndexReasonGroup",
		Other: "{{.Column}} (group)",
	}
	OptSugIndexReasonPushdown = &i18n.Message{
		ID:    "OptSugIndexReasonPushdown",
		Other: "{{.Column}} (pushdown condition)",
	}
	OptSugIndexReasonPrefix = &i18n.Message{
		ID:    "OptSugIndexReasonPrefix",
		Other: "Index column selection: ",
	}

	// 低效索引建议
	OptSugIndexLowImprovementMessage = &i18n.Message{
		ID:    "OptSugIndexLowImprovementMessage",
		Other: "Index suggested but expected performance improvement is marginal; evaluate based on actual workload",
	}
	OptSugIndexNoImprovementMessage = &i18n.Message{
		ID:    "OptSugIndexNoImprovementMessage",
		Other: "Adding this index may have no positive effect; the estimated cost after indexing is not better than before",
	}
	OptSugIndexLowImprovementReason = &i18n.Message{
		ID:    "OptSugIndexLowImprovementReason",
		Other: "Cost improvement is only ~{{.Improvement}}%, below threshold {{.Threshold}}%",
	}
	OptSugIndexNoImprovementReason = &i18n.Message{
		ID:    "OptSugIndexNoImprovementReason",
		Other: "Estimated cost after adding index is ~{{.Improvement}}% worse than before; the index may not be beneficial",
	}
	OptSugIndexAccessMethodUnchanged = &i18n.Message{
		ID:    "OptSugIndexAccessMethodUnchanged",
		Other: "Access method remains {{.Method}} after adding index, no qualitative change",
	}
	OptSugIndexRowsNotReduced = &i18n.Message{
		ID:    "OptSugIndexRowsNotReduced",
		Other: "Row scan reduced by only ~{{.RowsReduced}}%, not significant",
	}
	OptSugIndexStillNeedsSorting = &i18n.Message{
		ID:    "OptSugIndexStillNeedsSorting",
		Other: "Filesort is still required after adding index",
	}
)

// ==================== Rewrite Advisor Messages ====================

var (
	OptSugRemoveForceMessage = &i18n.Message{
		ID:    "OptSugRemoveForceMessage",
		Other: "Remove FORCE INDEX and let optimizer choose the index",
	}
	OptSugRemoveForceActionMessage = &i18n.Message{
		ID:    "OptSugRemoveForceActionMessage",
		Other: "Remove FORCE INDEX hint",
	}
	OptSugRemoveForceReason = &i18n.Message{
		ID:    "OptSugRemoveForceReason",
		Other: "FORCE INDEX({{.Indexes}}) may prevent optimizer from choosing a better index",
	}
	OptSugRemoveForceRisk = &i18n.Message{
		ID:    "OptSugRemoveForceRisk",
		Other: "After removing FORCE INDEX, optimizer may choose different indexes under certain data distributions",
	}
	OptSugRemoveIgnoreMessage = &i18n.Message{
		ID:    "OptSugRemoveIgnoreMessage",
		Other: "Remove IGNORE INDEX and allow optimizer to use the ignored index",
	}
	OptSugRemoveIgnoreActionMessage = &i18n.Message{
		ID:    "OptSugRemoveIgnoreActionMessage",
		Other: "Remove IGNORE INDEX hint",
	}
	OptSugRemoveIgnoreReason = &i18n.Message{
		ID:    "OptSugRemoveIgnoreReason",
		Other: "IGNORE INDEX({{.Indexes}}) blocks potentially effective indexes",
	}
	OptSugDeferredJoinMessage = &i18n.Message{
		ID:    "OptSugDeferredJoinMessage",
		Other: "Use deferred join to optimize large offset pagination",
	}
	OptSugDeferredJoinActionMessage = &i18n.Message{
		ID:    "OptSugDeferredJoinActionMessage",
		Other: "Rewrite as deferred join pattern",
	}
	OptSugDeferredJoinReason = &i18n.Message{
		ID:    "OptSugDeferredJoinReason",
		Other: "Subquery only scans index for primary key, reducing table lookups",
	}
	OptSugCursorPageMessage = &i18n.Message{
		ID:    "OptSugCursorPageMessage",
		Other: "Use cursor-based pagination instead of large offset",
	}
	OptSugCursorPageActionMessage = &i18n.Message{
		ID:    "OptSugCursorPageActionMessage",
		Other: "Rewrite as cursor-based pagination",
	}
	OptSugCursorPageReason = &i18n.Message{
		ID:    "OptSugCursorPageReason",
		Other: "Position by last query's last value, avoiding scanning rows before offset",
	}
	OptSugCursorPageRisk = &i18n.Message{
		ID:    "OptSugCursorPageRisk",
		Other: "Requires client to maintain cursor state, does not support page jumping",
	}
	OptSugSubqueryToJoinMessage = &i18n.Message{
		ID:    "OptSugSubqueryToJoinMessage",
		Other: "Rewrite IN subquery as JOIN",
	}
	OptSugSubqueryToJoinActionMessage = &i18n.Message{
		ID:    "OptSugSubqueryToJoinActionMessage",
		Other: "Rewrite IN subquery as JOIN or EXISTS",
	}
	OptSugSubqueryToJoinReason = &i18n.Message{
		ID:    "OptSugSubqueryToJoinReason",
		Other: "JOIN and EXISTS are usually more efficient than IN subquery and can utilize indexes",
	}
	OptSugFuncRewriteMessage = &i18n.Message{
		ID:    "OptSugFuncRewriteMessage",
		Other: "Rewrite WHERE condition to avoid using function on column {{.Column}}",
	}
	OptSugFuncRewriteActionMessage = &i18n.Message{
		ID:    "OptSugFuncRewriteActionMessage",
		Other: "Move function/operation from column side to value side",
	}
	OptSugFuncRewriteReason = &i18n.Message{
		ID:    "OptSugFuncRewriteReason",
		Other: "Moving function/operation from column side to value side allows optimizer to use indexes",
	}
)

// ==================== Index Optimization Scenario Messages ====================

var (
	OptWhatIfRecommendedReason = &i18n.Message{
		ID:    "OptWhatIfRecommendedReason",
		Other: "The selected design improved modeled whole-query efficiency by {{.ImprovementPercent}}%, meeting the {{.ThresholdPercent}}% recommendation threshold, so this candidate was made actionable.",
	}
	OptWhatIfBelowRecommendationThresholdReason = &i18n.Message{
		ID:    "OptWhatIfBelowRecommendationThresholdReason",
		Other: "The estimated benefit is below the recommendation target: modeled whole-query efficiency improves by about {{formatPercent .ImprovementPercent}}%, compared with the configured threshold of {{.ThresholdPercent}}%. Adding this index on its own is not recommended at this time. This is a model estimate, not measured query performance.",
	}
	OptWhatIfCandidateIndexNotUsedReason = &i18n.Message{
		ID:    "OptWhatIfCandidateIndexNotUsedReason",
		Other: "The candidate index was not used by a retained Logical IR plan under the current metadata, statistics, and model coverage, so it was not selected.",
	}
	OptWhatIfCandidateEvaluationFailedReason = &i18n.Message{
		ID:    "OptWhatIfCandidateEvaluationFailedReason",
		Other: "The candidate design could not be reliably evaluated with the available plan evidence. No conclusion about index benefit or lack of benefit is established.",
	}
	OptWhatIfCandidateEvaluationUnsupportedReason = &i18n.Message{
		ID:    "OptWhatIfCandidateEvaluationUnsupportedReason",
		Other: "The candidate design could not be reliably evaluated. Recorded model limitation: {{.Reason}}. This does not establish that the index has no benefit.",
	}
	OptWhatIfCandidateUnusedInCombinationReason = &i18n.Message{
		ID:    "OptWhatIfCandidateUnusedInCombinationReason",
		Other: "The recorded multi-candidate design did not use this index. This observation does not establish its independent benefit or lack of benefit; the combination cost must not be attributed to this index alone.",
	}
	OptWhatIfCandidateNotSelectedReason = &i18n.Message{
		ID:    "OptWhatIfCandidateNotSelectedReason",
		Other: "This candidate was not selected for the final recommendation. Its recorded design evaluation does not establish that its independent benefit is absent; inspect the exact action set before attributing a cost change.",
	}
	OptWhatIfCombinationBelowThresholdReason = &i18n.Message{
		ID:    "OptWhatIfCombinationBelowThresholdReason",
		Other: "The evaluated combination including this candidate improved modeled whole-query efficiency by {{.ImprovementPercent}}%, below the {{.ThresholdPercent}}% recommendation threshold. This is the combination benefit, not this candidate's independent benefit.",
	}
	OptWhatIfCandidateIndexNotUsedSamePlanReason = &i18n.Message{
		ID:    "OptWhatIfCandidateIndexNotUsedSamePlanReason",
		Other: "The candidate index was added to the virtual design and evaluated for the whole query, but the resulting plan is identical to the baseline (plan digest {{.PlanDigest}}) and does not use the index. Candidate cost {{.CandidateCost}}, baseline cost {{.BaselineCost}}, cost ratio {{.CostRatio}}, and modeled rows examined {{.RowsExamined}}. This recorded scenario did not select the candidate index; it does not prove that the index has no benefit outside this model and statistics.",
	}
	OptWhatIfCandidateIndexNotUsedDifferentPlanReason = &i18n.Message{
		ID:    "OptWhatIfCandidateIndexNotUsedDifferentPlanReason",
		Other: "The candidate index was added to the virtual design and evaluated for the whole query, but the resulting plan differs from the baseline (plan digest {{.PlanDigest}}) and still does not use the index. Candidate cost {{.CandidateCost}}, baseline cost {{.BaselineCost}}, cost ratio {{.CostRatio}}, and modeled rows examined {{.RowsExamined}}. This recorded scenario did not select the candidate index; the plan difference alone does not establish its independent benefit or lack of benefit.",
	}
	OptWhatIfLowCardinalityCandidateIndexNotUsedReason = &i18n.Message{
		ID:    "OptWhatIfLowCardinalityCandidateIndexNotUsedReason",
		Other: "The candidate index was not used by the retained Logical IR plan. Current statistics show low cardinality for {{.Column}} ({{.Cardinality}} distinct value(s) across {{.Rows}} rows, {{.SelectivityPercent}}% distinctness), so the model retained the baseline access path.",
	}
	OptWhatIfBaselineCostNotImprovedReason = &i18n.Message{
		ID:    "OptWhatIfBaselineCostNotImprovedReason",
		Other: "The candidate index was used by an evaluated Logical IR plan, but its modeled whole-query cost did not improve on the baseline cost, so it was not selected.",
	}

	OptMissingIndexMessage = &i18n.Message{
		ID:    "OptMissingIndexMessage",
		Other: "Conditions on table {{.Table}}{{if .Columns}} involving columns {{.Columns}}{{end}} lack a usable index search path in this analysis",
	}
	OptMissingIndexDetail = &i18n.Message{
		ID:    "OptMissingIndexDetail",
		Other: "{{.Count}} predicate group(s) lack a usable index search path. Candidate keys may also include JOIN or covering columns; review the candidate evaluations. Model benefits are not measured runtime improvements.",
	}
	OptMissingIndexBlockedMessage = &i18n.Message{
		ID:    "OptMissingIndexBlockedMessage",
		Other: "WHERE conditions on table {{.Table}} lack index coverage, but no actionable index recommendation can be generated currently",
	}
	OptMissingIndexBlockedDetail = &i18n.Message{
		ID:    "OptMissingIndexBlockedDetail",
		Other: "{{.Count}} uncovered condition group(s), related columns: {{.Columns}}; blocked reasons: {{.Reasons}}",
	}
	OptMissingIndexBlockedReasonNoCandidate = &i18n.Message{
		ID:    "OptMissingIndexBlockedReasonNoCandidate",
		Other: "No index candidate can be generated from current predicates",
	}
	OptMissingIndexBlockedReasonQuickRejected = &i18n.Message{
		ID:    "OptMissingIndexBlockedReasonQuickRejected",
		Other: "All generated candidates were rejected in quick validation (covered by existing indexes or insufficient gain)",
	}
	OptMissingIndexBlockedReasonCostEvaluate = &i18n.Message{
		ID:    "OptMissingIndexBlockedReasonCostEvaluate",
		Other: "Combined cost evaluation for generated candidates failed",
	}
	OptMissingIndexBlockedReasonNoSuggestion = &i18n.Message{
		ID:    "OptMissingIndexBlockedReasonNoSuggestion",
		Other: "Unable to build executable index suggestion from validated candidates",
	}
	OptCandidateSuggestionIncomplete = &i18n.Message{
		ID:    "OptCandidateSuggestionIncomplete",
		Other: "Candidate suggestion has no target table or executable action",
	}
	OptCandidateUnsupportedSuggestionAction = &i18n.Message{
		ID:    "OptCandidateUnsupportedSuggestionAction",
		Other: "Candidate suggestion contains no supported index or hint mutation",
	}
	OptCandidateDeduplicatedEquivalent = &i18n.Message{
		ID:    "OptCandidateDeduplicatedEquivalent",
		Other: "An equivalent candidate was already submitted to whole-query search",
	}
	OptCandidateVirtualIndexBuildFailed = &i18n.Message{
		ID:    "OptCandidateVirtualIndexBuildFailed",
		Other: "Failed to build virtual index for candidate table {{.Table}}",
	}
	OptCandidateNoIndexable = &i18n.Message{
		ID:    "OptCandidateNoIndexable",
		Other: "No supported index or hint opportunity was found",
	}
	OptCandidateRuleNotEnabled = &i18n.Message{
		ID:    "OptCandidateRuleNotEnabled",
		Other: "The table_index rule was not enabled for this analysis",
	}
	OptCandidateExistingIndexCovers = &i18n.Message{
		ID:    "OptCandidateExistingIndexCovers",
		Other: "An existing index already covers candidate columns {{.Columns}} on table {{.Table}}",
	}
	OptCandidateExistingIndexCostEffective = &i18n.Message{
		ID:    "OptCandidateExistingIndexCostEffective",
		Other: "Existing access paths on table {{.Table}} remain cost-effective; candidate index columns {{.Columns}} produce a {{.ImprovementPercent}}% modeled fast-cost change, below the {{.ThresholdPercent}}% improvement threshold",
	}
	OptCandidateRelationUnresolved = &i18n.Message{
		ID:    "OptCandidateRelationUnresolved",
		Other: "Candidate relation {{.Table}} cannot be resolved uniquely",
	}
	OptCandidateMetadataUnavailable = &i18n.Message{
		ID:    "OptCandidateMetadataUnavailable",
		Other: "Metadata for candidate table {{.Table}} is unavailable",
	}
	OptCandidateColumnsInvalid = &i18n.Message{
		ID:    "OptCandidateColumnsInvalid",
		Other: "The candidate index has no valid key columns",
	}
	OptCandidateHintMutationUnavailable = &i18n.Message{
		ID:    "OptCandidateHintMutationUnavailable",
		Other: "The structured index-hint mutation is unavailable",
	}
	OptCandidatePrimaryKeyServes = &i18n.Message{
		ID:    "OptCandidatePrimaryKeyServes",
		Other: "The primary key already serves the indexable predicates on table {{.Table}}",
	}
	OptCandidateScanBelowThreshold = &i18n.Message{
		ID:    "OptCandidateScanBelowThreshold",
		Other: "Estimated scan rows {{.Rows}} are below the index recommendation threshold {{.Threshold}}",
	}
	OptUnsupportedColTypeMessage = &i18n.Message{
		ID:    "OptUnsupportedColTypeMessage",
		Other: "Column {{.Table}}.{{.Column}} type is {{.DataType}}, not suitable for B+Tree index",
	}
	OptLowSelectivityColMessage = &i18n.Message{
		ID:    "OptLowSelectivityColMessage",
		Other: "Column {{.Table}}.{{.Column}} has low selectivity ({{.Selectivity}}), may not benefit from indexing",
	}
	OptBetterIndexFoundMessage = &i18n.Message{
		ID:    "OptBetterIndexFoundMessage",
		Other: "Found a candidate index for table {{.Table}}; whole-query benefit is reported in what_if",
	}
	OptESRSelectedReason = &i18n.Message{
		ID:    "OptESRSelectedReason",
		Other: "ESR (Equality-Sort-Range) key ordering is a candidate design, not proof of sort elimination or index condition pushdown. Aggregate-result ordering still requires separate evaluation.",
	}
	OptERSSelectedReason = &i18n.Message{
		ID:    "OptERSSelectedReason",
		Other: "ERS (Equality-Range-Sort) key ordering prioritizes range access; actual filtering and sorting benefits require whole-query plan evaluation.",
	}
	OptHintKeepForceMessage = &i18n.Message{
		ID:    "OptHintKeepForceMessage",
		Other: "FORCE INDEX({{.Indexes}}) is using the optimal index, keep current hint",
	}
	OptHintRemoveForceNewIndexMessage = &i18n.Message{
		ID:    "OptHintRemoveForceNewIndexMessage",
		Other: "Remove FORCE INDEX({{.Indexes}}) and create a better index",
	}
	OptHintRemoveForceUseExistingMessage = &i18n.Message{
		ID:    "OptHintRemoveForceUseExistingMessage",
		Other: "Remove FORCE INDEX({{.Indexes}}), existing index {{.BetterIndex}} performs better",
	}
	OptHintRemoveIgnoreMessage = &i18n.Message{
		ID:    "OptHintRemoveIgnoreMessage",
		Other: "Remove IGNORE INDEX({{.Indexes}}), the ignored index is effective for this query",
	}
	OptHintKeepIgnoreMessage = &i18n.Message{
		ID:    "OptHintKeepIgnoreMessage",
		Other: "IGNORE INDEX({{.Indexes}}) is correct, other indexes perform better",
	}
	OptHintKeepIgnoreNewIndexMessage = &i18n.Message{
		ID:    "OptHintKeepIgnoreNewIndexMessage",
		Other: "Keep IGNORE INDEX({{.Indexes}}) and create a better index",
	}
	OptHintRemoveForceLetOptimizerMessage = &i18n.Message{
		ID:    "OptHintRemoveForceLetOptimizerMessage",
		Other: "Remove FORCE INDEX({{.Indexes}}), optimizer can choose a better plan without it",
	}
	OptSmallTableWarning = &i18n.Message{
		ID:    "OptSmallTableWarning",
		Other: "Table {{.Table}} has only {{.Rows}} rows, indexing benefit is limited",
	}
	OptNoImprovementMessage = &i18n.Message{
		ID:    "OptNoImprovementMessage",
		Other: "Existing indexes on table {{.Table}} are already optimal for this query",
	}
	OptPrefixVariantSelected = &i18n.Message{
		ID:    "OptPrefixVariantSelected",
		Other: "Prefix variant ({{.Columns}}) selected as optimal with {{.Count}} columns",
	}
	OptSugCoveringColsReason = &i18n.Message{
		ID:    "OptSugCoveringColsReason",
		Other: "Columns [{{.Columns}}] are included to enable covering index and avoid table lookups",
	}
)

// ==================== DML Rule Messages ====================

var (
	OptInsertAutoIncrementMessage = &i18n.Message{
		ID:    "OptInsertAutoIncrementMessage",
		Other: "INSERT/UPDATE statement explicitly sets auto-increment column {{.Column}}",
	}
	OptInsertAutoIncrementDetail = &i18n.Message{
		ID:    "OptInsertAutoIncrementDetail",
		Other: "Auto-increment column {{.Column}} should not be explicitly set, let the database generate the value automatically",
	}
	OptInsertRequireColsMessage = &i18n.Message{
		ID:    "OptInsertRequireColsMessage",
		Other: "INSERT statement does not specify column list",
	}
	OptInsertRequireColsDetail = &i18n.Message{
		ID:    "OptInsertRequireColsDetail",
		Other: "Always specify target columns in INSERT to avoid breakage when table schema changes",
	}
	OptLockUpdateMessage = &i18n.Message{
		ID:    "OptLockUpdateMessage",
		Other: "SELECT statement uses FOR UPDATE lock",
	}
	OptLockUpdateDetail = &i18n.Message{
		ID:    "OptLockUpdateDetail",
		Other: "FOR UPDATE locks selected rows, may cause lock contention and deadlocks, use with caution",
	}
	OptUpdateDeleteNoWhereMessage = &i18n.Message{
		ID:    "OptUpdateDeleteNoWhereMessage",
		Other: "{{.StatementType}} statement has no WHERE clause",
	}
	OptUpdateDeleteNoWhereDetail = &i18n.Message{
		ID:    "OptUpdateDeleteNoWhereDetail",
		Other: "{{.StatementType}} without WHERE may affect all rows, add explicit filter conditions",
	}
)

// ==================== SQL Audit Rule Messages ====================

var (
	OptSQLTooLongMessage = &i18n.Message{
		ID:    "OptSQLTooLongMessage",
		Other: "SQL length {{.Length}} exceeds maximum {{.MaxLength}}",
	}
	OptSQLTooLongDetail = &i18n.Message{
		ID:    "OptSQLTooLongDetail",
		Other: "SQL statement is too long ({{.Length}} characters), recommend splitting or simplifying the query",
	}
	OptWhereInTooManyMessage = &i18n.Message{
		ID:    "OptWhereInTooManyMessage",
		Other: "WHERE {{.Column}} IN list has {{.ColumnCount}} items, exceeding maximum {{.MaxColumnCount}}",
	}
	OptWhereInTooManyDetail = &i18n.Message{
		ID:    "OptWhereInTooManyDetail",
		Other: "Too many items in IN list may degrade performance, recommend using temporary table or batch processing",
	}
	OptWhereInNoWhereMessage = &i18n.Message{
		ID:    "OptWhereInNoWhereMessage",
		Other: "IN subquery has no WHERE condition",
	}
	OptWhereInNoWhereDetail = &i18n.Message{
		ID:    "OptWhereInNoWhereDetail",
		Other: "IN subquery without WHERE condition may scan the entire table, recommend adding filter conditions",
	}
	OptLimitExceedMessage = &i18n.Message{
		ID:    "OptLimitExceedMessage",
		Other: "LIMIT value {{.LimitValue}} exceeds maximum {{.MaxLimitValue}}",
	}
	OptLimitExceedDetail = &i18n.Message{
		ID:    "OptLimitExceedDetail",
		Other: "Fetching too many rows at once may cause excessive memory usage and network overhead",
	}
	OptLimitNoUseOffsetMessage = &i18n.Message{
		ID:    "OptLimitNoUseOffsetMessage",
		Other: "LIMIT with OFFSET is not recommended, consider cursor-based pagination",
	}
	OptLimitNoUseOffsetDetail = &i18n.Message{
		ID:    "OptLimitNoUseOffsetDetail",
		Other: "OFFSET-based pagination scans and discards rows before the offset, performance degrades as offset grows",
	}
	OptLimitOffsetExceedMessage = &i18n.Message{
		ID:    "OptLimitOffsetExceedMessage",
		Other: "LIMIT OFFSET value {{.OffsetValue}} exceeds maximum {{.MaxOffsetValue}}",
	}
	OptLimitOffsetExceedDetail = &i18n.Message{
		ID:    "OptLimitOffsetExceedDetail",
		Other: "Large OFFSET scans and discards many rows, recommend using cursor-based pagination or deferred join",
	}
	OptForbiddenFuncMessage = &i18n.Message{
		ID:    "OptForbiddenFuncMessage",
		Other: "Function {{.Function}} is forbidden",
	}
	OptForbiddenFuncDetail = &i18n.Message{
		ID:    "OptForbiddenFuncDetail",
		Other: "Function {{.Function}} is not allowed by audit rules, consider using an alternative",
	}
	OptValueStringSpaceMessage = &i18n.Message{
		ID:    "OptValueStringSpaceMessage",
		Other: "String value has leading or trailing spaces: '{{.Value}}'",
	}
	OptValueStringSpaceDetail = &i18n.Message{
		ID:    "OptValueStringSpaceDetail",
		Other: "String value with leading/trailing spaces may cause unexpected matching results, recommend using TRIM() or removing spaces",
	}
)

// ==================== Cost Verify Messages ====================

var (
	OptCostTooManyIndexCols = &i18n.Message{
		ID:    "OptCostTooManyIndexCols",
		Other: "Too many index columns ({{.Count}} columns), may impact write performance",
	}
	OptCostTooManyIndexes = &i18n.Message{
		ID:    "OptCostTooManyIndexes",
		Other: "Table already has {{.Count}} indexes, add new indexes with caution",
	}
)

// ==================== WHERE Audit Rule Messages ====================

var (
	OptWhereNoWhereMessage = &i18n.Message{
		ID:    "OptWhereNoWhereMessage",
		Other: "SELECT statement has no WHERE clause",
	}
	OptWhereNoWhereDetail = &i18n.Message{
		ID:    "OptWhereNoWhereDetail",
		Other: "SELECT without WHERE clause will scan the entire table, recommend adding filter conditions",
	}
	OptWhereNoWhereLargeTableDetail = &i18n.Message{
		ID:    "OptWhereNoWhereLargeTableDetail",
		Other: "Table {{.Table}} has {{.Rows}} rows, SELECT without WHERE will cause full table scan with significant performance impact",
	}
	OptWhereNoWhereSmallTableDetail = &i18n.Message{
		ID:    "OptWhereNoWhereSmallTableDetail",
		Other: "Table {{.Table}} has {{.Rows}} rows, full table scan impact is minor but adding WHERE is recommended",
	}
	OptWhereLikeFuzzyMatchMessage = &i18n.Message{
		ID:    "OptWhereLikeFuzzyMatchMessage",
		Other: "LIKE pattern starts with wildcard character, cannot use index",
	}
	OptWhereLikeFuzzyMatchDetail = &i18n.Message{
		ID:    "OptWhereLikeFuzzyMatchDetail",
		Other: "LIKE '%...' or LIKE '_...' pattern invalidates the index, consider using fulltext index or rewriting the query",
	}
	OptWhereLikeNoWildcardMessage = &i18n.Message{
		ID:    "OptWhereLikeNoWildcardMessage",
		Other: "LIKE pattern has no wildcard character, consider using = operator",
	}
	OptWhereLikeNoWildcardDetail = &i18n.Message{
		ID:    "OptWhereLikeNoWildcardDetail",
		Other: "LIKE pattern without wildcard (% or _) is equivalent to = comparison, recommend using = for clarity and performance",
	}
	OptWhereCompareNullMessage = &i18n.Message{
		ID:    "OptWhereCompareNullMessage",
		Other: "Comparing column with NULL using = or != operator",
	}
	OptWhereCompareNullDetail = &i18n.Message{
		ID:    "OptWhereCompareNullDetail",
		Other: "NULL comparison with = or != always returns NULL, use IS NULL or IS NOT NULL instead",
	}
	OptWhereOrDiffTableMessage = &i18n.Message{
		ID:    "OptWhereOrDiffTableMessage",
		Other: "OR condition branches reference different tables",
	}
	OptWhereOrDiffTableDetail = &i18n.Message{
		ID:    "OptWhereOrDiffTableDetail",
		Other: "OR condition with columns from different tables may prevent index usage and cause full table scan",
	}
	OptWhereOpOnColumnMessage = &i18n.Message{
		ID:    "OptWhereOpOnColumnMessage",
		Other: "Function or operation on WHERE condition column {{.Column}}",
	}
	OptWhereOpOnColumnDetail = &i18n.Message{
		ID:    "OptWhereOpOnColumnDetail",
		Other: "Function or arithmetic operation on column {{.Column}} in WHERE condition may prevent index usage, recommend moving operation to value side",
	}
	OptWhereIndexInvalidNotMessage = &i18n.Message{
		ID:    "OptWhereIndexInvalidNotMessage",
		Other: "NOT operator used in WHERE condition, may prevent index usage",
	}
	OptWhereIndexInvalidNotDetail = &i18n.Message{
		ID:    "OptWhereIndexInvalidNotDetail",
		Other: "NOT BETWEEN, NOT IN, NOT LIKE, NOT EXISTS, NOT REGEXP may prevent the optimizer from using indexes",
	}
	OptWhereIndexInvalidOpMessage = &i18n.Message{
		ID:    "OptWhereIndexInvalidOpMessage",
		Other: "Function or operation on indexed column {{.Column}} will invalidate the index",
	}
	OptWhereIndexInvalidOpDetail = &i18n.Message{
		ID:    "OptWhereIndexInvalidOpDetail",
		Other: "Column {{.Column}} has index, but function or arithmetic operation on it prevents index usage",
	}
	OptWhereBlockedExistingIndexDetail = &i18n.Message{
		ID:    "OptWhereBlockedExistingIndexDetail",
		Other: "`{{.Expression}}` prevents `{{.Index}}` from serving this condition",
	}
	OptWhereServedIndexDetail = &i18n.Message{
		ID:    "OptWhereServedIndexDetail",
		Other: "Existing index `{{.Index}}` already serves this condition; the expression remains a residual filter",
	}
	OptWhereCheckHasIndexMessage = &i18n.Message{
		ID:    "OptWhereCheckHasIndexMessage",
		Other: "WHERE conditions on table {{.Table}} do not hit any index, columns without index: {{.Columns}}",
	}
	OptWhereCheckHasIndexDetail = &i18n.Message{
		ID:    "OptWhereCheckHasIndexDetail",
		Other: "No index column found in WHERE conditions for table {{.Table}}, columns without index: {{.Columns}}, may cause full table scan, recommend creating appropriate index",
	}
	OptWhereCheckIndexValTypeMessage = &i18n.Message{
		ID:    "OptWhereCheckIndexValTypeMessage",
		Other: "Index column {{.ColumnName}} (type {{.ColumnType}}) compared with mismatched value type {{.ValueType}}",
	}
	OptWhereCheckIndexValTypeDetail = &i18n.Message{
		ID:    "OptWhereCheckIndexValTypeDetail",
		Other: "Type mismatch between column {{.ColumnName}} and comparison value may cause implicit conversion and invalidate the index",
	}
	OptWhereCombineIndexLeftMessage = &i18n.Message{
		ID:    "OptWhereCombineIndexLeftMessage",
		Other: "Composite index leftmost prefix column not used in WHERE condition",
	}
	OptWhereCombineIndexLeftDetail = &i18n.Message{
		ID:    "OptWhereCombineIndexLeftDetail",
		Other: "Composite index requires the leftmost column to be present in WHERE condition to be effective",
	}
	OptWhereCombineIndexLeftNotEqMessage = &i18n.Message{
		ID:    "OptWhereCombineIndexLeftNotEqMessage",
		Other: "Composite index leftmost prefix column uses inequality condition, index effectiveness is limited",
	}
	OptWhereCombineIndexLeftNotEqDetail = &i18n.Message{
		ID:    "OptWhereCombineIndexLeftNotEqDetail",
		Other: "Composite index leftmost column with inequality (!=, NOT, LIKE '%...') limits index range scan effectiveness",
	}

	// ==================== CTE Rule Messages ====================

	OptCTESingleRefMaterializeMessage = &i18n.Message{
		ID:    "OptCTESingleRefMaterializeMessage",
		Other: "CTE '{{.CTEName}}' is referenced only once but materialized; consider rewriting as a derived table (subquery) to avoid materialization overhead",
	}
	OptCTESingleRefMaterializeDetail = &i18n.Message{
		ID:    "OptCTESingleRefMaterializeDetail",
		Other: "CTE '{{.CTEName}}' is referenced only once in the query. MySQL materializes CTEs into temporary tables by default. For single-use CTEs, using a derived table (inline subquery) allows the optimizer to merge it into the outer query, potentially improving performance",
	}
	OptCTERecursiveNoLimitMessage = &i18n.Message{
		ID:    "OptCTERecursiveNoLimitMessage",
		Other: "Recursive CTE '{{.CTEName}}' has no LIMIT or termination depth control, risk of infinite recursion",
	}
	OptCTERecursiveNoLimitDetail = &i18n.Message{
		ID:    "OptCTERecursiveNoLimitDetail",
		Other: "Recursive CTE '{{.CTEName}}' does not have a LIMIT clause or explicit depth limit in the recursive member's WHERE condition. This may cause infinite recursion and excessive resource consumption. Consider adding a depth counter column with a WHERE limit, or set cte_max_recursion_depth",
	}
)

var OptCandidateSuperseded = &i18n.Message{ID: "OptCandidateSuperseded", Other: "This candidate has an independently evaluated model benefit, but a cheaper evaluated design was selected. It is superseded, not proven ineffective."}
var OptCandidateSearchIncomplete = &i18n.Message{ID: "OptCandidateSearchIncomplete", Other: "This candidate was not evaluated within the available search budget or before cancellation. Its benefit is unknown, not zero."}

// ReportIndexImprovementTitle names an evaluation-derived, model-only finding.
var ReportIndexImprovementTitle = &i18n.Message{ID: "report.mysql.index_design_improvement.title", Other: "Better index design found"}

// ReportIndexImprovementSingle qualifies the estimate and the recorded policy metric.
var ReportIndexImprovementSingle = &i18n.Message{ID: "report.mysql.index_design_improvement.single", Other: "Compared with the current index design, the internal cost model estimates that the recommended index {{.IndexDefinition}} on {{.QualifiedTable}} reduces the whole-query modeled cost from {{.BaselineCost}} to {{.CandidateCost}} ({{.ImprovementPercent}}% lower), meeting the recorded model efficiency-gain threshold of {{.ThresholdPercent}}%. The alternative is used by the selected model plan. This indicates index optimization potential for this SQL; it does not establish that the existing indexes are invalid."}

// ReportIndexImprovementCombined attributes benefit to the complete selected design.
var ReportIndexImprovementCombined = &i18n.Message{ID: "report.mysql.index_design_improvement.combined", Other: "Compared with the current index design and plan constraints, the selected design involving {{.TargetSummary}} reduces the estimated whole-query model cost from {{.BaselineCost}} to {{.CandidateCost}} ({{.ImprovementPercent}}% lower), meeting the recorded model efficiency-gain threshold of {{.ThresholdPercent}}%. This estimate applies to the complete recommended action set, including any recorded hint changes; it is not the independent benefit of any single index."}

// ReportIndexImprovementValidation keeps model comparisons distinct from live evidence.
var ReportIndexImprovementValidation = &i18n.Message{ID: "report.mysql.index_design_improvement.validation", Other: "This is an internal-model estimate, not a measured runtime improvement or a guarantee that MySQL will choose the modeled plan. Validate the proposed design with representative workload and native plan evidence, and review write overhead, storage cost, and other queries before applying it. Do not remove an existing index solely on this comparison."}
