package rules

import "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	sqlRuleSelectStarMessage = &i18n.Message{
		ID:    "SQLFactsSelectStarMessage",
		Other: "SELECT * may read more columns than needed.",
	}
	sqlRuleLimitNoOrderByMessage = &i18n.Message{
		ID:    "SQLFactsLimitNoOrderByMessage",
		Other: "LIMIT without ORDER BY can return nondeterministic rows.",
	}
	sqlRuleLengthMessage = &i18n.Message{
		ID:    "SQLFactsLengthMessage",
		Other: "SQL text length {{.Length}} exceeds maximum {{.MaxLength}}.",
	}
	sqlRuleWhereInTooManyMessage = &i18n.Message{
		ID:    "SQLFactsWhereInTooManyMessage",
		Other: "WHERE IN list has {{.ValueCount}} values, exceeding maximum {{.MaxValueCount}}.",
	}
	sqlRuleWhereInNoWhereMessage = &i18n.Message{
		ID:    "SQLFactsWhereInNoWhereMessage",
		Other: "IN subquery has no WHERE condition and may scan the entire subquery table.",
	}
	sqlRuleWhereNoWhereMessage = &i18n.Message{
		ID:    "SQLFactsWhereNoWhereMessage",
		Other: "SELECT statement has no WHERE condition.",
	}
	sqlRuleWhereNoWhereDetail = &i18n.Message{
		ID:    "SQLFactsWhereNoWhereDetail",
		Other: "A SELECT without WHERE can scan all rows; verify this is intentional or add a selective predicate.",
	}
	sqlRuleWhereLikeFuzzyMatchMessage = &i18n.Message{
		ID:    "SQLFactsWhereLikeFuzzyMatchMessage",
		Other: "LIKE or ILIKE pattern starts with a wildcard.",
	}
	sqlRuleWhereLikeFuzzyMatchDetail = &i18n.Message{
		ID:    "SQLFactsWhereLikeFuzzyMatchDetail",
		Other: "Leading-wildcard pattern matching cannot use a plain B-tree prefix lookup efficiently. Consider pg_trgm, full-text search, or a more selective predicate.",
	}
	sqlRuleWhereLikeNoWildcardMessage = &i18n.Message{
		ID:    "SQLFactsWhereLikeNoWildcardMessage",
		Other: "LIKE or ILIKE pattern has no wildcard.",
	}
	sqlRuleWhereLikeNoWildcardDetail = &i18n.Message{
		ID:    "SQLFactsWhereLikeNoWildcardDetail",
		Other: "Use equality when pattern matching is not required, after checking collation and case-sensitivity semantics.",
	}
	sqlRuleWhereCompareNullMessage = &i18n.Message{
		ID:    "SQLFactsWhereCompareNullMessage",
		Other: "WHERE compares a column to NULL with a comparison operator.",
	}
	sqlRuleWhereCompareNullDetail = &i18n.Message{
		ID:    "SQLFactsWhereCompareNullDetail",
		Other: "Use IS NULL or IS NOT NULL; = NULL and <> NULL evaluate to unknown in SQL three-valued logic.",
	}
	sqlRuleWhereOrDiffTableMessage = &i18n.Message{
		ID:    "SQLFactsWhereOrDiffTableMessage",
		Other: "OR predicate references different tables.",
	}
	sqlRuleWhereOrDiffTableDetail = &i18n.Message{
		ID:    "SQLFactsWhereOrDiffTableDetail",
		Other: "OR across tables can make index usage harder for the optimizer. Consider validating the plan or splitting into UNION ALL when semantics allow.",
	}
	sqlRuleWhereOpOnColumnMessage = &i18n.Message{
		ID:    "SQLFactsWhereOpOnColumnMessage",
		Other: "WHERE applies a function, cast, or operator to a column.",
	}
	sqlRuleWhereOpOnColumnDetail = &i18n.Message{
		ID:    "SQLFactsWhereOpOnColumnDetail",
		Other: "Expressions on filter columns are not directly sargable with a plain B-tree index; consider rewriting the predicate or adding a matching expression index.",
	}
	sqlRuleWhereIndexInvalidNotMessage = &i18n.Message{
		ID:    "SQLFactsWhereIndexInvalidNotMessage",
		Other: "WHERE uses a negative predicate.",
	}
	sqlRuleWhereIndexInvalidNotDetail = &i18n.Message{
		ID:    "SQLFactsWhereIndexInvalidNotDetail",
		Other: "NOT LIKE, NOT IN, NOT BETWEEN, and other negative predicates often have low selectivity and may not benefit from ordinary indexes.",
	}
	sqlRuleLimitExceedMessage = &i18n.Message{
		ID:    "SQLFactsLimitExceedMessage",
		Other: "LIMIT value {{.Limit}} exceeds maximum {{.MaxLimit}}.",
	}
	sqlRuleLimitNoUseOffsetMessage = &i18n.Message{
		ID:    "SQLFactsLimitNoUseOffsetMessage",
		Other: "LIMIT with OFFSET is not recommended; consider keyset or cursor pagination.",
	}
	sqlRuleLimitOffsetExceedMessage = &i18n.Message{
		ID:    "SQLFactsLimitOffsetExceedMessage",
		Other: "OFFSET value {{.Offset}} exceeds threshold {{.Threshold}}.",
	}
	sqlRuleForbiddenFuncMessage = &i18n.Message{
		ID:    "SQLFactsForbiddenFuncMessage",
		Other: "Function {{.Function}} is forbidden by SQL style policy.",
	}
	sqlRuleValueStringSpaceMessage = &i18n.Message{
		ID:    "SQLFactsValueStringSpaceMessage",
		Other: "String literal has leading or trailing spaces: '{{.Value}}'.",
	}
	sqlRuleInsertRequireColumnsMessage = &i18n.Message{
		ID:    "SQLFactsInsertRequireColumnsMessage",
		Other: "INSERT statement does not specify target columns.",
	}
	sqlRuleInsertRequireColumnsDetail = &i18n.Message{
		ID:    "SQLFactsInsertRequireColumnsDetail",
		Other: "Always specify target columns in INSERT statements so table column order or schema changes do not silently change written values.",
	}
	sqlRuleLockUpdateMessage = &i18n.Message{
		ID:    "SQLFactsLockUpdateMessage",
		Other: "SELECT uses a row-locking clause.",
	}
	sqlRuleLockUpdateDetail = &i18n.Message{
		ID:    "SQLFactsLockUpdateDetail",
		Other: "FOR UPDATE, FOR NO KEY UPDATE, FOR SHARE, and FOR KEY SHARE can wait on concurrent transactions and increase deadlock risk.",
	}
	sqlRuleUpdateDeleteNoWhereMessage = &i18n.Message{
		ID:    "SQLFactsUpdateDeleteNoWhereMessage",
		Other: "UPDATE or DELETE without WHERE may affect every row.",
	}
	sqlRuleJoinMaxTableMessage = &i18n.Message{
		ID:    "SQLFactsJoinMaxTableMessage",
		Other: "JOIN involves {{.JoinTableCount}} tables, exceeding the maximum of {{.MaxJoinTableCount}}.",
	}
	sqlRuleJoinMaxTableDetail = &i18n.Message{
		ID:    "SQLFactsJoinMaxTableDetail",
		Other: "Too many joined tables increases query complexity and optimizer search cost; consider reducing join breadth, pre-aggregating, or splitting the query.",
	}
	sqlRuleJoinNoConditionMessage = &i18n.Message{
		ID:    "SQLFactsJoinNoConditionMessage",
		Other: "JOIN without an ON, USING, or NATURAL condition can create a large intermediate result.",
	}
	sqlRuleJoinWhereColNoAliasMessage = &i18n.Message{
		ID:    "SQLFactsJoinWhereColNoAliasMessage",
		Other: "WHERE column in a multi-table query lacks a table alias prefix.",
	}
	sqlRuleJoinWhereColNoAliasDetail = &i18n.Message{
		ID:    "SQLFactsJoinWhereColNoAliasDetail",
		Other: "Qualify WHERE columns in JOIN queries to avoid ambiguity and make future schema changes safer.",
	}
	sqlRuleJoinFieldNoAliasMessage = &i18n.Message{
		ID:    "SQLFactsJoinFieldNoAliasMessage",
		Other: "SELECT column in a multi-table query lacks a table alias prefix.",
	}
	sqlRuleJoinFieldNoAliasDetail = &i18n.Message{
		ID:    "SQLFactsJoinFieldNoAliasDetail",
		Other: "Qualify SELECT-list columns in JOIN queries to avoid ambiguity and improve readability.",
	}
	sqlRuleJoinFieldWildcardMessage = &i18n.Message{
		ID:    "SQLFactsJoinFieldWildcardMessage",
		Other: "Multi-table SELECT uses a wildcard column list.",
	}
	sqlRuleJoinFieldWildcardDetail = &i18n.Message{
		ID:    "SQLFactsJoinFieldWildcardDetail",
		Other: "SELECT * in JOIN queries can read unnecessary columns and introduce duplicate or unstable output column names.",
	}
	sqlRuleJoinOnOpColMessage = &i18n.Message{
		ID:    "SQLFactsJoinOnOpColMessage",
		Other: "JOIN ON condition applies a function, cast, or operator to a column.",
	}
	sqlRuleJoinOnOpColDetail = &i18n.Message{
		ID:    "SQLFactsJoinOnOpColDetail",
		Other: "Expressions on JOIN columns can prevent plain B-tree indexes from being used directly; consider rewriting the condition or adding a matching expression index.",
	}
	sqlRuleGroupByTooManyItemMessage = &i18n.Message{
		ID:    "SQLFactsGroupByTooManyItemMessage",
		Other: "GROUP BY has {{.Count}} items, which can increase aggregation cost.",
	}
	sqlRuleGroupByTooManyItemDetail = &i18n.Message{
		ID:    "SQLFactsGroupByTooManyItemDetail",
		Other: "The GROUP BY item count reaches threshold {{.Threshold}}; consider reducing grouping dimensions or pre-aggregating.",
	}
	sqlRuleGroupByOpOnItemMessage = &i18n.Message{
		ID:    "SQLFactsGroupByOpOnItemMessage",
		Other: "GROUP BY uses a function, cast, or operator expression.",
	}
	sqlRuleGroupByOpOnItemDetail = &i18n.Message{
		ID:    "SQLFactsGroupByOpOnItemDetail",
		Other: "Plain B-tree indexes cannot directly provide grouping on arbitrary expressions; consider grouping on base columns or adding a matching expression index.",
	}
	sqlRuleGroupByDiffTableMessage = &i18n.Message{
		ID:    "SQLFactsGroupByDiffTableMessage",
		Other: "GROUP BY items reference multiple tables.",
	}
	sqlRuleGroupByDiffTableDetail = &i18n.Message{
		ID:    "SQLFactsGroupByDiffTableDetail",
		Other: "Grouping columns from multiple tables can enlarge join intermediates before aggregation; consider aggregating earlier when possible.",
	}
	sqlRuleGroupByConstOrOrdinalMessage = &i18n.Message{
		ID:    "SQLFactsGroupByConstOrOrdinalMessage",
		Other: "GROUP BY uses a constant or ordinal position.",
	}
	sqlRuleGroupByConstOrOrdinalDetail = &i18n.Message{
		ID:    "SQLFactsGroupByConstOrOrdinalDetail",
		Other: "Use explicit column references in GROUP BY for readability and to avoid fragile position-based semantics.",
	}
	sqlRuleGroupByNoOrderByMessage = &i18n.Message{
		ID:    "SQLFactsGroupByNoOrderByMessage",
		Other: "GROUP BY does not guarantee output order.",
	}
	sqlRuleGroupByNoOrderByDetail = &i18n.Message{
		ID:    "SQLFactsGroupByNoOrderByDetail",
		Other: "Add an explicit ORDER BY when result order matters; PostgreSQL may choose hash or sort aggregation plans independently.",
	}
	sqlRuleOrderByTooManyItemMessage = &i18n.Message{
		ID:    "SQLFactsOrderByTooManyItemMessage",
		Other: "ORDER BY has {{.Count}} items, which can increase sort cost.",
	}
	sqlRuleOrderByTooManyItemDetail = &i18n.Message{
		ID:    "SQLFactsOrderByTooManyItemDetail",
		Other: "The ORDER BY item count reaches threshold {{.Threshold}}; consider reducing sort keys or adding a matching index.",
	}
	sqlRuleOrderByOpOnItemMessage = &i18n.Message{
		ID:    "SQLFactsOrderByOpOnItemMessage",
		Other: "ORDER BY uses a function, cast, or operator expression.",
	}
	sqlRuleOrderByOpOnItemDetail = &i18n.Message{
		ID:    "SQLFactsOrderByOpOnItemDetail",
		Other: "Plain B-tree indexes cannot directly satisfy sorting on arbitrary expressions; consider a matching expression index or materialized/generated column strategy.",
	}
	sqlRuleOrderByConstItemMessage = &i18n.Message{
		ID:    "SQLFactsOrderByConstItemMessage",
		Other: "ORDER BY uses a constant expression.",
	}
	sqlRuleOrderByConstItemDetail = &i18n.Message{
		ID:    "SQLFactsOrderByConstItemDetail",
		Other: "Sorting by a constant does not change row order and is usually unnecessary.",
	}
	sqlRuleOrderByNotColumnMessage = &i18n.Message{
		ID:    "SQLFactsOrderByNotColumnMessage",
		Other: "ORDER BY item is not a direct column reference.",
	}
	sqlRuleOrderByNotColumnDetail = &i18n.Message{
		ID:    "SQLFactsOrderByNotColumnDetail",
		Other: "Non-column ORDER BY items can reduce readability and may require expression-specific indexing to avoid a sort.",
	}
	sqlRuleSubqueryToJoinMessage = &i18n.Message{
		ID:    "SQLFactsSubqueryToJoinMessage",
		Other: "Subquery can often be represented as a semi join or anti join.",
	}
	sqlRuleSubqueryToJoinDetail = &i18n.Message{
		ID:    "SQLFactsSubqueryToJoinDetail",
		Other: "Simple IN or EXISTS subqueries are commonly optimized by PostgreSQL, but if the plan remains a SubPlan, consider rewriting to JOIN, EXISTS, NOT EXISTS, or pre-aggregation.",
	}
	sqlRuleScalarSubqueryMessage = &i18n.Message{
		ID:    "SQLFactsScalarSubqueryMessage",
		Other: "Scalar subquery appears in {{.Location}}.",
	}
	sqlRuleScalarSubqueryDetail = &i18n.Message{
		ID:    "SQLFactsScalarSubqueryDetail",
		Other: "A scalar subquery can be executed repeatedly when correlated. Consider rewriting to a JOIN, LATERAL JOIN, or a pre-aggregated relation when the plan shows repeated SubPlan loops.",
	}
	sqlRuleMaxNestedSubqueryMessage = &i18n.Message{
		ID:    "SQLFactsMaxNestedSubqueryMessage",
		Other: "Subquery nesting depth {{.Depth}} exceeds maximum {{.MaxDepth}}.",
	}
	sqlRuleMaxNestedSubqueryDetail = &i18n.Message{
		ID:    "SQLFactsMaxNestedSubqueryDetail",
		Other: "Deeply nested subqueries make SQL harder to reason about and can limit optimizer transformations. Consider flattening or factoring reusable logic into CTEs or joins.",
	}
	sqlRuleMaxSubqueryCountMessage = &i18n.Message{
		ID:    "SQLFactsMaxSubqueryCountMessage",
		Other: "Subquery count {{.Count}} exceeds maximum {{.MaxCount}}.",
	}
	sqlRuleMaxSubqueryCountDetail = &i18n.Message{
		ID:    "SQLFactsMaxSubqueryCountDetail",
		Other: "Many subqueries increase query complexity and planning risk. Consider consolidating repeated subqueries or using joins and pre-aggregated inputs.",
	}
)
