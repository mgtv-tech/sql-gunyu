package locale

import "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	SQLRuleTypeDMLConvention = &i18n.Message{ID: "SQLRuleTypeDMLConvention", Other: "DML Convention"}
	SQLRuleTypeSQLConvention = &i18n.Message{ID: "SQLRuleTypeSQLConvention", Other: "SQL Convention"}
)

var (
	ErrSQLParse = &i18n.Message{ID: "SQLParse", Other: "SQL parse failed"}
	ErrNoSchema = &i18n.Message{ID: "SQLNoSchema", Other: "No schema specified"}
	ErrNoTable  = &i18n.Message{ID: "SQLNoTable", Other: "No table specified"}
)

var (
	SQLRuleLengthDesc       = &i18n.Message{ID: "SQLRuleLengthDesc", Other: "SQL length exceeds threshold"}
	SQLRuleLengthAnnotation = &i18n.Message{ID: "SQLRuleLengthAnnotation", Other: "SQL length exceeds threshold"}
	SQLRuleLengthMessage    = &i18n.Message{ID: "SQLRuleLengthMessage", Other: "SQL length is {{.Length}} characters, exceeds threshold of {{.MaxLength}} characters, please split into multiple SQL statements"}
	SQLRuleLengthParamDesc  = &i18n.Message{ID: "SQLRuleLengthParamDesc", Other: "Maximum allowed SQL length"}
)

var (
	SQLRuleLimitDesc       = &i18n.Message{ID: "SQLRuleLimitDesc", Other: "LIMIT clause check"}
	SQLRuleLimitAnnotation = &i18n.Message{ID: "SQLRuleLimitAnnotation", Other: "LIMIT clause check"}

	SQLRuleLimitExceedMaxLimitDesc       = &i18n.Message{ID: "SQLRuleLimitExceedMaxLimitDesc", Other: "LIMIT value exceeds threshold"}
	SQLRuleLimitExceedMaxLimitAnnotation = &i18n.Message{ID: "SQLRuleLimitExceedMaxLimitAnnotation", Other: "LIMIT value exceeds threshold"}
	SQLRuleLimitExceedMaxLimitMessage    = &i18n.Message{ID: "SQLRuleLimitExceedMaxLimitMessage", Other: "LIMIT value {{.LimitValue}} exceeds DBA recommended maximum {{.MaxLimitValue}}. Large scan rows may cause the optimizer to choose wrong indexes or skip indexes entirely. LIMIT ensures the database processes manageable data chunks and improves query execution speed. The threshold can be adjusted based on business requirements."}
	SQLRuleLimitExceedMaxLimitParamDesc  = &i18n.Message{ID: "SQLRuleLimitExceedMaxLimitParamDesc", Other: "Maximum allowed LIMIT value"}

	SQLRuleLimitNoUseOffsetDesc       = &i18n.Message{ID: "SQLRuleLimitNoUseOffsetDesc", Other: "Using OFFSET for pagination is not recommended as it may cause performance degradation and index invalidation"}
	SQLRuleLimitNoUseOffsetAnnotation = &i18n.Message{ID: "SQLRuleLimitNoUseOffsetAnnotation", Other: "Using OFFSET for pagination is not recommended as it may cause performance degradation and index invalidation"}
	SQLRuleLimitNoUseOffsetMessage    = &i18n.Message{ID: "SQLRuleLimitNoUseOffsetMessage", Other: "Using OFFSET for pagination is not recommended as it may cause performance degradation and index invalidation. Please use unique indexes or cursors for pagination instead."}

	SQLRuleLimitOffsetExceedMaxOffsetDesc       = &i18n.Message{ID: "SQLRuleLimitOffsetExceedMaxOffsetDesc", Other: "OFFSET value exceeds threshold"}
	SQLRuleLimitOffsetExceedMaxOffsetAnnotation = &i18n.Message{ID: "SQLRuleLimitOffsetExceedMaxOffsetAnnotation", Other: "OFFSET value exceeds threshold, large OFFSET values cause query performance degradation."}
	SQLRuleLimitOffsetExceedMaxOffsetMessage    = &i18n.Message{ID: "SQLRuleLimitOffsetExceedMaxOffsetMessage", Other: "OFFSET value {{.OffsetValue}} exceeds DBA recommended maximum {{.MaxOffsetValue}}, large OFFSET values cause query performance degradation."}
	SQLRuleLimitOffsetExceedMaxOffsetParamDesc  = &i18n.Message{ID: "SQLRuleLimitOffsetExceedMaxOffsetParamDesc", Other: "Maximum allowed OFFSET value"}
	SQLRuleLimitOffsetExceedMaxOffsetParamWarn  = &i18n.Message{ID: "SQLRuleLimitOffsetExceedMaxOffsetParamWarn", Other: "Maximum allowed OFFSET value, exceeding this triggers a warning"}
	SQLRuleLimitOffsetExceedMaxOffsetParamError = &i18n.Message{ID: "SQLRuleLimitOffsetExceedMaxOffsetParamError", Other: "Maximum allowed OFFSET value, exceeding this triggers an error"}

	SQLRuleForbidFuncDesc       = &i18n.Message{ID: "SQLRuleForbidFuncDesc", Other: "Forbidden functions"}
	SQLRuleForbidFuncAnnotation = &i18n.Message{ID: "SQLRuleForbidFuncAnnotation", Other: "Forbidden functions (use lowercase function names)"}
	SQLRuleForbidFuncMessage    = &i18n.Message{ID: "SQLRuleForbidFuncMessage", Other: "Function {{.Function}} is forbidden"}

	SQLRuleValueExprStringSpaceDesc       = &i18n.Message{ID: "SQLRuleValueExprStringSpaceDesc", Other: "String constant has leading or trailing spaces"}
	SQLRuleValueExprStringSpaceAnnotation = &i18n.Message{ID: "SQLRuleValueExprStringSpaceAnnotation", Other: "String constant has leading or trailing spaces"}
	SQLRuleValueExprStringSpaceMessage    = &i18n.Message{ID: "SQLRuleValueExprStringSpaceMessage", Other: "String constant {{.Value}} has leading or trailing spaces, consider removing them"}
)

var (
	SQLRuleDDLCreateTempTableDesc       = &i18n.Message{ID: "SQLRuleDDLCreateTempTableDesc", Other: "Creating temporary tables is forbidden"}
	SQLRuleDDLCreateTempTableAnnotation = &i18n.Message{ID: "SQLRuleDDLCreateTempTableAnnotation", Other: "Creating temporary tables is forbidden"}
	SQLRuleDDLCreateTempTableMessage    = &i18n.Message{ID: "SQLRuleDDLCreateTempTableMessage", Other: "Creating temporary tables is forbidden"}
)

var (
	SQLRuleDMLNotAllowInsertAutoincrementDesc       = &i18n.Message{ID: "SQLRuleDMLNotAllowInsertAutoincrementDesc", Other: "Manually modifying auto-increment field values is forbidden"}
	SQLRuleDMLNotAllowInsertAutoincrementAnnotation = &i18n.Message{ID: "SQLRuleDMLNotAllowInsertAutoincrementAnnotation", Other: "Manual assignment may cause data gaps and primary key conflicts"}
	SQLRuleDMLNotAllowInsertAutoincrementMessage    = &i18n.Message{ID: "SQLRuleDMLNotAllowInsertAutoincrementMessage", Other: "Manually modifying auto-increment field {{.Column}} is forbidden"}
)

var (
	SQLRuleNoWhereDesc       = &i18n.Message{ID: "SQLRuleNoWhereDesc", Other: "No WHERE clause used"}
	SQLRuleNoWhereAnnotation = &i18n.Message{ID: "SQLRuleNoWhereAnnotation", Other: "Missing WHERE clause will cause full table scan"}
	SQLRuleNoWhereMessage    = &i18n.Message{ID: "SQLRuleNoWhereMessage", Other: "Missing WHERE clause will cause full table scan, please add a WHERE clause"}
)

var (
	SQLRuleWhereFuzzyMatchDesc       = &i18n.Message{ID: "SQLRuleWhereFuzzyMatchDesc", Other: "Fuzzy matching found in WHERE clause"}
	SQLRuleWhereFuzzyMatchAnnotation = &i18n.Message{ID: "SQLRuleWhereFuzzyMatchAnnotation", Other: "Fuzzy matching found in WHERE clause"}
	SQLRuleWhereFuzzyMatchMessage    = &i18n.Message{ID: "SQLRuleWhereFuzzyMatchMessage", Other: "Fuzzy matching found in WHERE clause"}

	SQLRuleWhereLikeNoWildcardDesc       = &i18n.Message{ID: "SQLRuleWhereLikeNoWildcardDesc", Other: "LIKE in WHERE clause without wildcards"}
	SQLRuleWhereLikeNoWildcardAnnotation = &i18n.Message{ID: "SQLRuleWhereLikeNoWildcardAnnotation", Other: "LIKE in WHERE clause without wildcards"}
	SQLRuleWhereLikeNoWildcardMessage    = &i18n.Message{ID: "SQLRuleWhereLikeNoWildcardMessage", Other: "LIKE in WHERE clause has no wildcards, consider using equals (=) instead"}
)

var (
	SQLRuleWhereIndexInvalidOpIndexDesc       = &i18n.Message{ID: "SQLRuleWhereIndexInvalidOpIndexDesc", Other: "Function operation on indexed column"}
	SQLRuleWhereIndexInvalidOpIndexAnnotation = &i18n.Message{ID: "SQLRuleWhereIndexInvalidOpIndexAnnotation", Other: "Function operation on indexed column"}
	SQLRuleWhereIndexInvalidOpIndexMessage    = &i18n.Message{ID: "SQLRuleWhereIndexInvalidOpIndexMessage", Other: "Function operation on indexed column {{.Column}} will cause index invalidation"}
)

var (
	SQLRuleWhereIndexInvalidOpNotIndexDesc       = &i18n.Message{ID: "SQLRuleWhereIndexInvalidOpNotIndexDesc", Other: "Negation queries cannot use indexes"}
	SQLRuleWhereIndexInvalidOpNotIndexAnnotation = &i18n.Message{ID: "SQLRuleWhereIndexInvalidOpNotIndexAnnotation", Other: "Negation queries cannot use indexes"}
	SQLRuleWhereIndexInvalidOpNotIndexMessage    = &i18n.Message{ID: "SQLRuleWhereIndexInvalidOpNotIndexMessage", Other: "Negation queries cannot use indexes, use LEFT JOIN instead of NOT IN or NOT EXISTS"}
)

var (
	SQLRuleWhereOpColumnDesc       = &i18n.Message{ID: "SQLRuleWhereOpColumnDesc", Other: "Avoid using functions or index-invalidating operators on condition columns"}
	SQLRuleWhereOpColumnAnnotation = &i18n.Message{ID: "SQLRuleWhereOpColumnAnnotation", Other: "Avoid using functions or index-invalidating operators on condition columns"}
	SQLRuleWhereOpColumnMessage    = &i18n.Message{ID: "SQLRuleWhereOpColumnMessage", Other: "Avoid using functions or index-invalidating operators on condition column {{.Column}}"}
)

var (
	SQLRuleWhereOrDiffTableDesc       = &i18n.Message{ID: "SQLRuleWhereOrDiffTableDesc", Other: "OR condition with columns from different tables in multi-table join"}
	SQLRuleWhereOrDiffTableAnnotation = &i18n.Message{ID: "SQLRuleWhereOrDiffTableAnnotation", Other: "OR condition with columns from different tables in multi-table join"}
	SQLRuleWhereOrDiffTableMessage    = &i18n.Message{ID: "SQLRuleWhereOrDiffTableMessage", Other: "When OR conditions involve columns from different tables, the database cannot effectively use indexes and may produce Cartesian products. Consider rewriting with UNION."}
)

var (
	SQLRuleWhereCompareNullDesc       = &i18n.Message{ID: "SQLRuleWhereCompareNullDesc", Other: "NULL value comparison in WHERE clause is forbidden"}
	SQLRuleWhereCompareNullAnnotation = &i18n.Message{ID: "SQLRuleWhereCompareNullAnnotation", Other: "NULL value comparison in WHERE clause is forbidden"}
	SQLRuleWhereCompareNullMessage    = &i18n.Message{ID: "SQLRuleWhereCompareNullMessage", Other: "NULL is a special value in databases and cannot be compared with regular values"}
)

var (
	SQLRuleWhereCheckHasIndexColumnDesc       = &i18n.Message{ID: "SQLRuleWhereCheckHasIndexColumnDesc", Other: "WHERE clause must use primary key or indexed columns"}
	SQLRuleWhereCheckHasIndexColumnAnnotation = &i18n.Message{ID: "SQLRuleWhereCheckHasIndexColumnAnnotation", Other: "WHERE clause must use primary key or indexed columns"}
	SQLRuleWhereCheckHasIndexColumnMessage    = &i18n.Message{ID: "SQLRuleWhereCheckHasIndexColumnMessage", Other: "Using primary key or indexed columns in WHERE clause enables index usage for the query"}
)

var (
	SQLRuleWhereCheckIndexColValTypeDesc       = &i18n.Message{ID: "SQLRuleWhereCheckIndexColValTypeDesc", Other: "Column and value type mismatch in WHERE clause may cause index invalidation"}
	SQLRuleWhereCheckIndexColValTypeAnnotation = &i18n.Message{ID: "SQLRuleWhereCheckIndexColValTypeAnnotation", Other: "Column and value type mismatch in WHERE clause may cause index invalidation"}
	SQLRuleWhereCheckIndexColValTypeMessage    = &i18n.Message{ID: "SQLRuleWhereCheckIndexColValTypeMessage", Other: "Column type mismatch in WHERE clause may cause index invalidation, please check types of ({{.ColumnName}}, {{.ColumnType}}) and ({{.ValueName}}, {{.ValueType}})"}
)

var (
	SQLRuleWhereMeaninglessConditionDesc       = &i18n.Message{ID: "SQLRuleWhereMeaninglessConditionDesc", Other: "Meaningless condition found"}
	SQLRuleWhereMeaninglessConditionAnnotation = &i18n.Message{ID: "SQLRuleWhereMeaninglessConditionAnnotation", Other: "Meaningless condition found"}
	SQLRuleWhereMeaninglessConditionMessage    = &i18n.Message{ID: "SQLRuleWhereMeaninglessConditionMessage", Other: "Meaningless condition: {{.Condition}}"}
)

var (
	SQLRuleWhereCombineIndexDesc       = &i18n.Message{ID: "SQLRuleWhereCombineIndexDesc", Other: "Composite index used in WHERE clause"}
	SQLRuleWhereCombineIndexAnnotation = &i18n.Message{ID: "SQLRuleWhereCombineIndexAnnotation", Other: "Composite index used in WHERE clause"}
	SQLRuleWhereCombineIndexMessage    = &i18n.Message{ID: "SQLRuleWhereCombineIndexMessage", Other: "Composite index {{.Index}} used in WHERE clause"}

	SQLRuleWhereCombineIndexLeftMostDesc       = &i18n.Message{ID: "SQLRuleWhereCombineIndexLeftMostDesc", Other: "Composite index in WHERE clause must use leftmost column"}
	SQLRuleWhereCombineIndexLeftMostAnnotation = &i18n.Message{ID: "SQLRuleWhereCombineIndexLeftMostAnnotation", Other: "Composite index in WHERE clause must use leftmost column"}
	SQLRuleWhereCombineIndexLeftMostMessage    = &i18n.Message{ID: "SQLRuleWhereCombineIndexLeftMostMessage", Other: "Indexes follow the leftmost prefix matching principle. Not using the first column of a composite index will cause index invalidation."}

	SQLRuleWhereCombineIndexLeftMostNotEqDesc       = &i18n.Message{ID: "SQLRuleWhereCombineIndexLeftMostNotEqDesc", Other: "Leftmost column of composite index in WHERE clause is not an equality operation"}
	SQLRuleWhereCombineIndexLeftMostNotEqAnnotation = &i18n.Message{ID: "SQLRuleWhereCombineIndexLeftMostNotEqAnnotation", Other: "Leftmost column of composite index in WHERE clause is not an equality operation"}
	SQLRuleWhereCombineIndexLeftMostNotEqMessage    = &i18n.Message{ID: "SQLRuleWhereCombineIndexLeftMostNotEqMessage", Other: "Leftmost column of composite index in WHERE clause is not an equality operation, which will cause index invalidation"}
)

var (
	SQLRuleWhereNoSubQueryDesc       = &i18n.Message{ID: "SQLRuleWhereNoSubQueryDesc", Other: "Subqueries in WHERE clause are not recommended"}
	SQLRuleWhereNoSubQueryAnnotation = &i18n.Message{ID: "SQLRuleWhereNoSubQueryAnnotation", Other: "Subqueries in WHERE clause are not recommended"}
	SQLRuleWhereNoSubQueryMessage    = &i18n.Message{ID: "SQLRuleWhereNoSubQueryMessage", Other: "Subqueries in WHERE clause are not recommended"}
)

var (
	SQLRuleWhereNoScalarSubqueryDesc       = &i18n.Message{ID: "SQLRuleWhereNoScalarSubqueryDesc", Other: "Scalar subqueries in WHERE clause are not recommended"}
	SQLRuleWhereNoScalarSubqueryAnnotation = &i18n.Message{ID: "SQLRuleWhereNoScalarSubqueryAnnotation", Other: "Scalar subqueries in WHERE clause are not recommended"}
	SQLRuleWhereNoScalarSubqueryMessage    = &i18n.Message{ID: "SQLRuleWhereNoScalarSubqueryMessage", Other: "Scalar subqueries in WHERE clause are not recommended"}
)

var (
	SQLRuleMaxNestedSubqueryDesc       = &i18n.Message{ID: "SQLRuleMaxNestedSubqueryDesc", Other: "Nested subquery depth exceeds threshold"}
	SQLRuleMaxNestedSubqueryAnnotation = &i18n.Message{ID: "SQLRuleMaxNestedSubqueryAnnotation", Other: "Nested subquery depth exceeds threshold"}
	SQLRuleMaxNestedSubqueryMessage    = &i18n.Message{ID: "SQLRuleMaxNestedSubqueryMessage", Other: "Nested subquery depth exceeds {{.Layer}} levels"}
	SQLRuleMaxNestedSubqueryParamDesc  = &i18n.Message{ID: "SQLRuleMaxNestedSubqueryParamDesc", Other: "Maximum allowed nested subquery depth"}
)

var (
	SQLRuleMaxSubqueryDesc       = &i18n.Message{ID: "SQLRuleMaxSubqueryDesc", Other: "Subquery count exceeds threshold"}
	SQLRuleMaxSubqueryAnnotation = &i18n.Message{ID: "SQLRuleMaxSubqueryAnnotation", Other: "Subquery count exceeds threshold"}
	SQLRuleMaxSubqueryMessage    = &i18n.Message{ID: "SQLRuleMaxSubqueryMessage", Other: "Subquery count exceeds {{.SubqueryCount}}"}
	SQLRuleMaxSubqueryParamDesc  = &i18n.Message{ID: "SQLRuleMaxSubqueryParamDesc", Other: "Maximum allowed subquery count"}
)

var (
	SQLRuleSubqueryNotInNullDesc       = &i18n.Message{ID: "SQLRuleSubqueryNotInNullDesc", Other: "NOT IN subquery may contain NULL values"}
	SQLRuleSubqueryNotInNullAnnotation = &i18n.Message{ID: "SQLRuleSubqueryNotInNullAnnotation", Other: "NOT IN subquery may contain NULL, which may cause the result to be empty"}
	SQLRuleSubqueryNotInNullMessage    = &i18n.Message{ID: "SQLRuleSubqueryNotInNullMessage", Other: "NOT IN subquery may contain NULL ({{.Column}} may contain NULL), which may cause the result to be empty"}
)

var (
	SQLRuleJoinMaxTableDesc              = &i18n.Message{ID: "SQLRuleJoinMaxTableDesc", Other: "Table join count exceeds limit"}
	SQLRuleJoinMaxTableAnnotation        = &i18n.Message{ID: "SQLRuleJoinMaxTableAnnotation", Other: "Table join count exceeds limit"}
	SQLRuleJoinMaxTableMessage           = &i18n.Message{ID: "SQLRuleJoinMaxTableMessage", Other: "JOIN table count {{.JoinTableCount}} exceeds maximum limit {{.MaxJoinTableCount}}"}
	SQLRuleJoinMaxTableParamDesc         = &i18n.Message{ID: "SQLRuleJoinMaxTableParamDesc", Other: "Maximum allowed JOIN table count"}
	SQLRuleJoinWhereColNoAliasDesc       = &i18n.Message{ID: "SQLRuleJoinWhereColNoAliasDesc", Other: "Columns in WHERE clause should have table aliases in multi-table join"}
	SQLRuleJoinWhereColNoAliasAnnotation = &i18n.Message{ID: "SQLRuleJoinWhereColNoAliasAnnotation", Other: "Columns in WHERE clause should have table aliases in multi-table join"}
	SQLRuleJoinWhereColNoAliasMessage    = &i18n.Message{ID: "SQLRuleJoinWhereColNoAliasMessage", Other: "In multi-table joins, columns should have table aliases to avoid SQL ambiguity"}

	SQLRuleJoinFieldNoAliasDesc       = &i18n.Message{ID: "SQLRuleJoinFieldNoAliasDesc", Other: "SELECT fields should have table aliases in multi-table join"}
	SQLRuleJoinFieldNoAliasAnnotation = &i18n.Message{ID: "SQLRuleJoinFieldNoAliasAnnotation", Other: "SELECT fields should have table aliases in multi-table join"}
	SQLRuleJoinFieldNoAliasMessage    = &i18n.Message{ID: "SQLRuleJoinFieldNoAliasMessage", Other: "In table joins, fields should have table aliases to avoid SQL ambiguity"}

	SQLRuleJoinFieldHasWildcardDesc       = &i18n.Message{ID: "SQLRuleJoinFieldHasWildcardDesc", Other: "Wildcards in SELECT fields are not allowed in multi-table join"}
	SQLRuleJoinFieldHasWildcardAnnotation = &i18n.Message{ID: "SQLRuleJoinFieldHasWildcardAnnotation", Other: "Wildcards in SELECT fields are not allowed in multi-table join"}
	SQLRuleJoinFieldHasWildcardMessage    = &i18n.Message{ID: "SQLRuleJoinFieldHasWildcardMessage", Other: "Wildcards cannot be used for fields in multi-table joins"}

	SQLRuleJoinNoJoinConditionDesc       = &i18n.Message{ID: "SQLRuleJoinNoJoinConditionDesc", Other: "No join condition in WHERE clause for multi-table join"}
	SQLRuleJoinNoJoinConditionAnnotation = &i18n.Message{ID: "SQLRuleJoinNoJoinConditionAnnotation", Other: "No join condition in WHERE clause for multi-table join"}
	SQLRuleJoinNoJoinConditionMessage    = &i18n.Message{ID: "SQLRuleJoinNoJoinConditionMessage", Other: "No join condition found in WHERE clause for multi-table join"}

	SQLRuleJoinOnNotIndexDesc       = &i18n.Message{ID: "SQLRuleJoinOnNotIndexDesc", Other: "ON condition does not use indexed column in table join"}
	SQLRuleJoinOnNotIndexAnnotation = &i18n.Message{ID: "SQLRuleJoinOnNotIndexAnnotation", Other: "ON condition does not use indexed column in table join"}
	SQLRuleJoinOnNotIndexMessage    = &i18n.Message{ID: "SQLRuleJoinOnNotIndexMessage", Other: "In table join, ON condition does not use indexed column. Column {{.Column}} of table {{.Table}} is not indexed"}

	SQLRuleJoinOnNotIndexOpColDesc       = &i18n.Message{ID: "SQLRuleJoinOnNotIndexOpColDesc", Other: "Function or operation exists in ON condition of table join"}
	SQLRuleJoinOnNotIndexOpColAnnotation = &i18n.Message{ID: "SQLRuleJoinOnNotIndexOpColAnnotation", Other: "Function or operation exists in ON condition of table join"}
	SQLRuleJoinOnNotIndexOpColMessage    = &i18n.Message{ID: "SQLRuleJoinOnNotIndexOpColMessage", Other: "Function or operation exists in ON condition of table join"}

	SQLRuleJoinOnColTypeDesc       = &i18n.Message{ID: "SQLRuleJoinOnColTypeDesc", Other: "Different column types in ON condition of table join"}
	SQLRuleJoinOnColTypeAnnotation = &i18n.Message{ID: "SQLRuleJoinOnColTypeAnnotation", Other: "Different column types in ON condition of table join"}
	SQLRuleJoinOnColTypeMessage    = &i18n.Message{ID: "SQLRuleJoinOnColTypeMessage", Other: "Different column types exist in ON condition of table join"}

	SQLRuleJoinOnColCharsetDesc       = &i18n.Message{ID: "SQLRuleJoinOnColCharsetDesc", Other: "Different charset in join condition columns may cause index invalidation : columns({{.Columns}})"}
	SQLRuleJoinOnColCharsetAnnotation = &i18n.Message{ID: "SQLRuleJoinOnColCharsetAnnotation", Other: "Different charset in join condition columns may cause index invalidation"}
	SQLRuleJoinOnColCharsetMessage    = &i18n.Message{ID: "SQLRuleJoinOnColCharsetMessage", Other: "Different charsets in table join cause implicit type conversion, which may invalidate indexes or produce unexpected join results"}
)

var (
	SQLRuleGroupbyDesc       = &i18n.Message{ID: "SQLRuleGroupbyDesc", Other: "GROUP BY is not recommended"}
	SQLRuleGroupbyAnnotation = &i18n.Message{ID: "SQLRuleGroupbyAnnotation", Other: "GROUP BY affects query performance"}
	SQLRuleGroupbyMessage    = &i18n.Message{ID: "SQLRuleGroupbyMessage", Other: "GROUP BY is not recommended"}

	SQLRuleGroupbyTooManyItemDesc       = &i18n.Message{ID: "SQLRuleGroupbyTooManyItemDesc", Other: "Column count in GROUP BY clause exceeds threshold"}
	SQLRuleGroupbyTooManyItemAnnotation = &i18n.Message{ID: "SQLRuleGroupbyTooManyItemAnnotation", Other: "Column count in GROUP BY clause exceeds threshold"}
	SQLRuleGroupbyTooManyItemMessage    = &i18n.Message{ID: "SQLRuleGroupbyTooManyItemMessage", Other: "Column count in GROUP BY clause exceeds {{.ColumnCount}}"}
	SQLRuleGroupbyTooManyItemParamDesc  = &i18n.Message{ID: "SQLRuleGroupbyTooManyItemParamDesc", Other: "Maximum allowed column count in GROUP BY clause"}

	SQLRuleGroupbyOpOnItemDesc       = &i18n.Message{ID: "SQLRuleGroupbyOpOnItemDesc", Other: "Function or operation exists in GROUP BY clause"}
	SQLRuleGroupbyOpOnItemAnnotation = &i18n.Message{ID: "SQLRuleGroupbyOpOnItemAnnotation", Other: "Function or operation exists in GROUP BY clause"}
	SQLRuleGroupbyOpOnItemMessage    = &i18n.Message{ID: "SQLRuleGroupbyOpOnItemMessage", Other: "Function or operation exists in GROUP BY clause. Grouping requires calculating expression or function values, adding computational overhead. Using expressions or functions prevents effective index usage for sorting or grouping, causing full table scans or increased temporary table usage, further degrading performance."}

	SQLRuleGroupbyDiffTableDesc       = &i18n.Message{ID: "SQLRuleGroupbyDiffTableDesc", Other: "GROUP BY columns from different tables"}
	SQLRuleGroupbyDiffTableAnnotation = &i18n.Message{ID: "SQLRuleGroupbyDiffTableAnnotation", Other: "GROUP BY columns from different tables"}
	SQLRuleGroupbyDiffTableMessage    = &i18n.Message{ID: "SQLRuleGroupbyDiffTableMessage", Other: "GROUP BY columns from different tables cannot effectively use indexes, resulting in temporary file usage"}
)

var (
	SQLRuleSelectWildcardDesc       = &i18n.Message{ID: "SQLRuleSelectWildcardDesc", Other: "SELECT * is not recommended"}
	SQLRuleSelectWildcardAnnotation = &i18n.Message{ID: "SQLRuleSelectWildcardAnnotation", Other: "When table structure changes, using * wildcard to select all columns will cause query behavior changes that don't match business expectations. Querying unnecessary fields brings unnecessary disk I/O and network overhead, significantly reducing query efficiency."}
	SQLRuleSelectWildcardMessage    = &i18n.Message{ID: "SQLRuleSelectWildcardMessage", Other: "SELECT * is not recommended"}
)

var (
	SQLRuleDMLLockUpdateDesc       = &i18n.Message{ID: "SQLRuleDMLLockUpdateDesc", Other: "Pessimistic locking (SELECT FOR UPDATE) is not recommended"}
	SQLRuleDMLLockUpdateAnnotation = &i18n.Message{ID: "SQLRuleDMLLockUpdateAnnotation", Other: "Manual locking may cause lock waits, deadlocks, and other performance issues"}
	SQLRuleDMLLockUpdateMessage    = &i18n.Message{ID: "SQLRuleDMLLockUpdateMessage", Other: "Pessimistic locking (SELECT FOR UPDATE) is not recommended. Manual locking may cause lock waits, deadlocks, and other performance issues"}
)

var (
	SQLRuleWhereInDesc       = &i18n.Message{ID: "SQLRuleWhereInDesc", Other: "IN clause check in WHERE statement"}
	SQLRuleWhereInAnnotation = &i18n.Message{ID: "SQLRuleWhereInAnnotation", Other: "IN clause check in WHERE statement"}

	SQLRuleWhereInTooManyItemDesc       = &i18n.Message{ID: "SQLRuleWhereInTooManyItemDesc", Other: "Too many items in IN clause"}
	SQLRuleWhereInTooManyItemAnnotation = &i18n.Message{ID: "SQLRuleWhereInTooManyItemAnnotation", Other: "Too many items in IN clause"}
	SQLRuleWhereInTooManyItemMessage    = &i18n.Message{ID: "SQLRuleWhereInTooManyItemMessage", Other: "IN clause contains {{.ColumnCount}} items, exceeds threshold {{.MaxColumnCount}}, which may cause full table scan"}
	SQLRuleWhereInTooManyItemParamDesc  = &i18n.Message{ID: "SQLRuleWhereInTooManyItemParamDesc", Other: "Maximum allowed item count in IN clause"}

	SQLRuleWhereInSubqueryNoWhereDesc       = &i18n.Message{ID: "SQLRuleWhereInSubqueryNoWhereDesc", Other: "Subquery in IN clause without WHERE condition"}
	SQLRuleWhereInSubqueryNoWhereAnnotation = &i18n.Message{ID: "SQLRuleWhereInSubqueryNoWhereAnnotation", Other: "Subquery in IN clause without WHERE condition"}
	SQLRuleWhereInSubqueryNoWhereMessage    = &i18n.Message{ID: "SQLRuleWhereInSubqueryNoWhereMessage", Other: "Subquery in IN clause has no WHERE condition"}
)

// order by
var (
	SQLRuleOrderbyDesc       = &i18n.Message{ID: "SQLRuleOrderbyDesc", Other: "ORDER BY is not recommended"}
	SQLRuleOrderbyAnnotation = &i18n.Message{ID: "SQLRuleOrderbyAnnotation", Other: "ORDER BY affects query performance"}
	SQLRuleOrderbyMessage    = &i18n.Message{ID: "SQLRuleOrderbyMessage", Other: "ORDER BY is not recommended"}

	SQLRuleOrderbyTooManyItemDesc       = &i18n.Message{ID: "SQLRuleOrderbyTooManyItemDesc", Other: "Column count in ORDER BY clause exceeds threshold"}
	SQLRuleOrderbyTooManyItemAnnotation = &i18n.Message{ID: "SQLRuleOrderbyTooManyItemAnnotation", Other: "Column count in ORDER BY clause exceeds threshold"}
	SQLRuleOrderbyTooManyItemMessage    = &i18n.Message{ID: "SQLRuleOrderbyTooManyItemMessage", Other: "Column count in ORDER BY clause exceeds {{.ColumnCount}}"}
	SQLRuleOrderbyTooManyItemParamDesc  = &i18n.Message{ID: "SQLRuleOrderbyTooManyItemParamDesc", Other: "Maximum allowed column count in ORDER BY clause"}

	SQLRuleOrderbyOpOnItemDesc       = &i18n.Message{ID: "SQLRuleOrderbyOpOnItemDesc", Other: "Function or operation exists in ORDER BY clause"}
	SQLRuleOrderbyOpOnItemAnnotation = &i18n.Message{ID: "SQLRuleOrderbyOpOnItemAnnotation", Other: "Function or operation exists in ORDER BY clause"}
	SQLRuleOrderbyOpOnItemMessage    = &i18n.Message{ID: "SQLRuleOrderbyOpOnItemMessage", Other: "Function or operation exists in ORDER BY clause. Sorting requires calculating expression or function values, adding computational overhead. Using expressions or functions prevents effective index usage for sorting, causing full table scans or increased temporary table usage, further degrading performance."}

	SQLRuleOrderbyNotColumnDesc       = &i18n.Message{ID: "SQLRuleOrderbyNotColumnDesc", Other: "Non-column based sorting in ORDER BY"}
	SQLRuleOrderbyNotColumnAnnotation = &i18n.Message{ID: "SQLRuleOrderbyNotColumnAnnotation", Other: "Non-column based sorting in ORDER BY"}
	SQLRuleOrderbyNotColumnMessage    = &i18n.Message{ID: "SQLRuleOrderbyNotColumnMessage", Other: "Non-column based sorting in ORDER BY"}

	SQLRuleOrderbyCheckColumnLengthDesc       = &i18n.Message{ID: "SQLRuleOrderbyCheckColumnLengthDesc", Other: "Sorting on long fields is not recommended"}
	SQLRuleOrderbyCheckColumnLengthAnnotation = &i18n.Message{ID: "SQLRuleOrderbyCheckColumnLengthAnnotation", Other: "Sorting on long fields causes significant sorting overhead, increases disk I/O, may use temporary tables leading to increased memory usage, and cannot effectively use indexes"}
	SQLRuleOrderbyCheckColumnLengthMessage    = &i18n.Message{ID: "SQLRuleOrderbyCheckColumnLengthMessage", Other: "Sorting on long fields causes significant sorting overhead, increases disk I/O, may use temporary tables leading to increased memory usage, and cannot effectively use indexes"}
)

// Index Evaluation Template
var (
	IndexEvaluationTemplate = &i18n.Message{ID: "IndexEvaluationTemplate", Other: `# Index Evaluation

> **Optimization suggestions are for reference only. Developers should decide how to optimize.**

----

{{range .Suggestion}}
## Table {{.Table}} ({{.Schema}}.{{.RawTable}})


### 1. Current Analysis

{{range .Diagnosis}}- {{.}}
{{end}}



### 2. Optimization Suggestions

{{if .Optimize}}
{{range .Optimize}}
{{.Problem}}
{{range joinTextAndSQL .Text .SQL}}- {{.}}
{{end}}
{{end}}
{{else}}
No suggestions available at this time.
{{end}}

### 3. Table Basic Information
- Total rows in table: {{.TableInfo.Rows}}
- Column information:{{range .TableInfo.Columns}}
  - {{.}}{{end}}
- Index information:{{range .TableInfo.Indexes}}
  - {{.}}{{end}}

{{if .Warnings}}
### 4. Other Information
{{range .Warnings}}
- {{.}}{{end}}
{{end}}

{{end}}
----

## Notes

- Column Selectivity: Formula (` + "`" + `100 * column_cardinality / total_rows` + "`" + `). Higher selectivity means better filtering, making it more suitable for indexing.
- Logic for creating new indexes: Extract common equality columns, range columns, sorting and grouping columns from SQL, then sort them by selectivity from high to low to create new indexes.

`}
)
