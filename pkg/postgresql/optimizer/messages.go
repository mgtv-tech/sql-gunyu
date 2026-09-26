package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	selectStarDescriptionMessage = &goi18n.Message{
		ID: "PGSelectStarDescription", Other: "Avoid selecting every column when only a subset is needed.",
	}
	selectStarSummaryMessage = &goi18n.Message{
		ID: "PGSelectStarSummary", Other: "List the required columns explicitly.",
	}
	selectStarReasonMessage = &goi18n.Message{
		ID: "PGSelectStarReason", Other: "A narrower projection makes the query contract explicit.",
	}
	dmlWithoutWhereDescriptionMessage = &goi18n.Message{
		ID: "PGDMLWithoutWhereDescription", Other: "UPDATE or DELETE without WHERE affects every visible target row and may hold broad row locks.",
	}
	dmlWithoutWhereSummaryMessage = &goi18n.Message{
		ID: "PGDMLWithoutWhereSummary", Other: "Add a predicate that identifies the intended target rows.",
	}
	dmlWithoutWhereReasonMessage = &goi18n.Message{
		ID: "PGDMLWithoutWhereReason", Other: "The SQL text does not prove a safe target-row scope.",
	}
	nullComparisonDescriptionMessage = &goi18n.Message{
		ID: "PGNullComparisonDescription", Other: "Comparing a value to NULL with {{.Operator}} evaluates to unknown, not true or false.",
	}
	nullComparisonSummaryMessage = &goi18n.Message{
		ID: "PGNullComparisonSummary", Other: "Review whether the intended predicate is IS NULL or IS NOT NULL.",
	}
	nullComparisonReasonMessage = &goi18n.Message{
		ID: "PGNullComparisonReason", Other: "PostgreSQL uses three-valued logic for NULL; changing the predicate requires confirming the intended result set.",
	}
	limitWithoutOrderDescriptionMessage = &goi18n.Message{
		ID: "PGLimitWithoutOrderDescription", Other: "LIMIT, OFFSET, or FETCH without ORDER BY does not define which rows are selected or their order.",
	}
	limitWithoutOrderSummaryMessage = &goi18n.Message{
		ID: "PGLimitWithoutOrderSummary", Other: "Add a deterministic ORDER BY when stable row selection is required.",
	}
	limitWithoutOrderReasonMessage = &goi18n.Message{
		ID: "PGLimitWithoutOrderReason", Other: "PostgreSQL may return a different subset when the plan or concurrent data changes.",
	}
	limitExceedsDescriptionMessage = &goi18n.Message{
		ID: "PGLimitExceedsDescription", Other: "LIMIT/FETCH count {{.Count}} exceeds the default audit threshold {{.Maximum}}.",
	}
	limitExceedsSummaryMessage = &goi18n.Message{
		ID: "PGLimitExceedsSummary", Other: "Review whether the result bound can be reduced.",
	}
	limitExceedsReasonMessage = &goi18n.Message{
		ID: "PGLimitExceedsReason", Other: "A large result bound may increase executor, memory, and network work; actual impact depends on the native plan and row width.",
	}
	largeOffsetDescriptionMessage = &goi18n.Message{
		ID: "PGLargeOffsetDescription", Other: "OFFSET {{.Offset}} exceeds the audit threshold {{.Threshold}} and may require PostgreSQL to discard many rows.",
	}
	largeOffsetSummaryMessage = &goi18n.Message{
		ID: "PGLargeOffsetSummary", Other: "Consider keyset pagination with a deterministic unique order.",
	}
	largeOffsetReasonMessage = &goi18n.Message{
		ID: "PGLargeOffsetReason", Other: "Keyset pagination can avoid repeatedly scanning and discarding preceding rows, but the key and NULL ordering must preserve pagination semantics.",
	}
	rowLockingDescriptionMessage = &goi18n.Message{
		ID: "PGRowLockingDescription", Other: "The query uses {{.Strength}} row locking, which can wait, fail immediately, or skip locked rows and therefore affects concurrency semantics.",
	}
	rowLockingSummaryMessage = &goi18n.Message{
		ID: "PGRowLockingSummary", Other: "Review the lock scope, transaction duration, access path, and contention behavior.",
	}
	rowLockingReasonMessage = &goi18n.Message{
		ID: "PGRowLockingReason", Other: "Removing or changing the clause may alter correctness, so the auditor does not emit an automatic rewrite.",
	}
	insertWithoutColumnsDescriptionMessage = &goi18n.Message{
		ID: "PGInsertWithoutColumnsDescription", Other: "INSERT supplies row values without an explicit target-column list.",
	}
	insertWithoutColumnsSummaryMessage = &goi18n.Message{
		ID: "PGInsertWithoutColumnsSummary", Other: "List the intended target columns explicitly.",
	}
	insertWithoutColumnsReasonMessage = &goi18n.Message{
		ID: "PGInsertWithoutColumnsReason", Other: "Positional INSERT depends on the table's current column order; metadata is required before rendering a safe rewrite.",
	}
	inListTooLargeDescriptionMessage = &goi18n.Message{
		ID: "PGINListTooLargeDescription", Other: "The IN list contains {{.Count}} items, exceeding the default audit threshold {{.Maximum}}.",
	}
	inListTooLargeSummaryMessage = &goi18n.Message{
		ID: "PGINListTooLargeSummary", Other: "Review whether the value set can be reduced or supplied as relational data.",
	}
	inListTooLargeReasonMessage = &goi18n.Message{
		ID: "PGINListTooLargeReason", Other: "Large literal lists increase parse and planning work; the best alternative depends on reuse, types, permissions, and transaction scope.",
	}
	inSubqueryWithoutWhereDescriptionMessage = &goi18n.Message{
		ID: "PGINSubqueryWithoutWhereDescription", Other: "The quantified subquery reads from a relation but has no WHERE predicate in its query block.",
	}
	inSubqueryWithoutWhereSummaryMessage = &goi18n.Message{
		ID: "PGINSubqueryWithoutWhereSummary", Other: "Confirm that the subquery intentionally considers its full relational input.",
	}
	inSubqueryWithoutWhereReasonMessage = &goi18n.Message{
		ID: "PGINSubqueryWithoutWhereReason", Other: "The SQL text proves only the missing filter; actual scan cost and safe predicates require plan and business context.",
	}
	leadingWildcardLikeDescriptionMessage = &goi18n.Message{
		ID: "PGLeadingWildcardLikeDescription", Other: "The {{.Operator}} pattern begins with a wildcard, so an ordinary prefix B-tree access path cannot be assumed.",
	}
	leadingWildcardLikeSummaryMessage = &goi18n.Message{
		ID: "PGLeadingWildcardLikeSummary", Other: "Review the search requirement and PostgreSQL-appropriate indexing strategy.",
	}
	leadingWildcardLikeReasonMessage = &goi18n.Message{
		ID: "PGLeadingWildcardLikeReason", Other: "Removing the wildcard changes results; trigram or other operator-class advice requires extension, type, collation, and workload evidence.",
	}
	likeWithoutWildcardDescriptionMessage = &goi18n.Message{
		ID: "PGLikeWithoutWildcardDescription", Other: "The {{.Operator}} pattern contains no percent or underscore wildcard.",
	}
	likeWithoutWildcardSummaryMessage = &goi18n.Message{
		ID: "PGLikeWithoutWildcardSummary", Other: "Review whether an equality predicate expresses the intended comparison.",
	}
	likeWithoutWildcardReasonMessage = &goi18n.Message{
		ID: "PGLikeWithoutWildcardReason", Other: "LIKE, ILIKE, equality, collation, and case-folding semantics can differ, so no automatic rewrite is emitted.",
	}
	constantPredicateDescriptionMessage = &goi18n.Message{
		ID: "PGConstantPredicateDescription", Other: "This predicate comparison is provably {{.Truth}} from SQL literals.",
	}
	constantPredicateSummaryMessage = &goi18n.Message{
		ID: "PGConstantPredicateSummary", Other: "Confirm the constant predicate is intentional before changing it.",
	}
	constantPredicateReasonMessage = &goi18n.Message{
		ID: "PGConstantPredicateReason", Other: "Removing an always-true predicate may be cosmetic, while changing an always-false predicate or a DML filter can alter affected rows.",
	}
	stringLiteralPaddingDescriptionMessage = &goi18n.Message{
		ID: "PGStringLiteralPaddingDescription", Other: "A predicate string literal has leading or trailing whitespace.",
	}
	stringLiteralPaddingSummaryMessage = &goi18n.Message{
		ID: "PGStringLiteralPaddingSummary", Other: "Confirm that the boundary whitespace is part of the intended value.",
	}
	stringLiteralPaddingReasonMessage = &goi18n.Message{
		ID: "PGStringLiteralPaddingReason", Other: "The auditor reports the source fact without exposing the literal or removing whitespace automatically.",
	}
	sqlTooLongDescriptionMessage = &goi18n.Message{
		ID: "PGSQLTooLongDescription", Other: "The SQL text is {{.Length}} bytes, exceeding the default audit threshold {{.Maximum}}.",
	}
	sqlTooLongSummaryMessage = &goi18n.Message{
		ID: "PGSQLTooLongSummary", Other: "Review generated repetition and whether the statement can be simplified safely.",
	}
	sqlTooLongReasonMessage = &goi18n.Message{
		ID: "PGSQLTooLongReason", Other: "Long SQL can increase parse, planning, logging, and maintenance overhead; splitting it may change transaction semantics and is not automatic.",
	}
	groupByTooManyDescriptionMessage = &goi18n.Message{
		ID: "PGGroupByTooManyDescription", Other: "GROUP BY contains {{.Count}} terms, meeting or exceeding audit threshold {{.Threshold}}.",
	}
	groupByTooManySummaryMessage = &goi18n.Message{
		ID: "PGGroupByTooManySummary", Other: "Review whether every grouping key is required by the result contract.",
	}
	groupByTooManyReasonMessage = &goi18n.Message{
		ID: "PGGroupByTooManyReason", Other: "More grouping keys can increase comparison, hashing, and memory work; actual impact depends on cardinality, types, work_mem, and the native plan.",
	}
	orderByTooManyDescriptionMessage = &goi18n.Message{
		ID: "PGOrderByTooManyDescription", Other: "ORDER BY contains {{.Count}} terms, meeting or exceeding audit threshold {{.Threshold}}.",
	}
	orderByTooManySummaryMessage = &goi18n.Message{
		ID: "PGOrderByTooManySummary", Other: "Review whether every ordering key is required, including deterministic tie breakers.",
	}
	orderByTooManyReasonMessage = &goi18n.Message{
		ID: "PGOrderByTooManyReason", Other: "Removing keys can change row order; actual sort and index cost requires metadata and the native plan.",
	}
	groupByExpressionDescriptionMessage = &goi18n.Message{
		ID: "PGGroupByExpressionDescription", Other: "GROUP BY computes a function or expression for a grouping term.",
	}
	groupByExpressionSummaryMessage = &goi18n.Message{
		ID: "PGGroupByExpressionSummary", Other: "Review expression cost and whether a proven expression index or stored value is appropriate.",
	}
	groupByExpressionReasonMessage = &goi18n.Message{
		ID: "PGGroupByExpressionReason", Other: "An expression index recommendation requires exact expression identity, volatility, operator class, collation, metadata, and workload evidence.",
	}
	orderByExpressionDescriptionMessage = &goi18n.Message{
		ID: "PGOrderByExpressionDescription", Other: "ORDER BY computes a function or expression for an ordering term.",
	}
	orderByExpressionSummaryMessage = &goi18n.Message{
		ID: "PGOrderByExpressionSummary", Other: "Review expression cost and whether a proven expression index is appropriate.",
	}
	orderByExpressionReasonMessage = &goi18n.Message{
		ID: "PGOrderByExpressionReason", Other: "The SQL text proves computation only; index usability and sort cost require exact PostgreSQL expression and plan evidence.",
	}
	orderByRandomDescriptionMessage = &goi18n.Message{
		ID: "PGOrderByRandomDescription", Other: "ORDER BY random() assigns and sorts a volatile value for candidate rows.",
	}
	orderByRandomSummaryMessage = &goi18n.Message{
		ID: "PGOrderByRandomSummary", Other: "Review whether the workload needs exact uniform sampling or can use another sampling design.",
	}
	orderByRandomReasonMessage = &goi18n.Message{
		ID: "PGOrderByRandomReason", Other: "TABLESAMPLE, precomputed random keys, and application sampling have different distributions and repeatability, so no automatic rewrite is safe.",
	}
	groupByConstantDescriptionMessage = &goi18n.Message{
		ID: "PGGroupByConstantDescription", Other: "GROUP BY uses a constant or positional ordinal, which is fragile when the projection changes.",
	}
	groupByConstantSummaryMessage = &goi18n.Message{
		ID: "PGGroupByConstantSummary", Other: "Use the intended grouping expression explicitly after confirming result semantics.",
	}
	groupByConstantReasonMessage = &goi18n.Message{
		ID: "PGGroupByConstantReason", Other: "Resolving a positional reference against the projection is required before a semantics-preserving rewrite can be rendered.",
	}
	subqueryCountDescriptionMessage = &goi18n.Message{
		ID: "PGSubqueryCountDescription", Other: "The statement contains {{.Count}} CTE, derived-table, or SubLink query blocks, exceeding threshold {{.Maximum}}.",
	}
	subqueryCountSummaryMessage = &goi18n.Message{
		ID: "PGSubqueryCountSummary", Other: "Review repeated query blocks and whether the statement structure can be simplified.",
	}
	subqueryCountReasonMessage = &goi18n.Message{
		ID: "PGSubqueryCountReason", Other: "Query-block count is a complexity signal only; inlining, joining, or materializing can change duplicates, NULL behavior, evaluation count, and locking.",
	}
	subqueryDepthDescriptionMessage = &goi18n.Message{
		ID: "PGSubqueryDepthDescription", Other: "Nested subquery depth {{.Depth}} exceeds the default audit threshold {{.Maximum}}.",
	}
	subqueryDepthSummaryMessage = &goi18n.Message{
		ID: "PGSubqueryDepthSummary", Other: "Review whether deeply nested query blocks can be made easier to reason about.",
	}
	subqueryDepthReasonMessage = &goi18n.Message{
		ID: "PGSubqueryDepthReason", Other: "Flattening query blocks is not automatically safe across correlation, aggregation, LIMIT, set operations, and CTE materialization boundaries.",
	}
	scalarSubqueryDescriptionMessage = &goi18n.Message{
		ID: "PGScalarSubqueryDescription", Other: "A predicate contains a scalar subquery whose evaluation strategy depends on correlation and the PostgreSQL plan.",
	}
	scalarSubquerySummaryMessage = &goi18n.Message{
		ID: "PGScalarSubquerySummary", Other: "Inspect correlation, scalar cardinality, and native plan execution frequency.",
	}
	scalarSubqueryReasonMessage = &goi18n.Message{
		ID: "PGScalarSubqueryReason", Other: "A JOIN rewrite can change errors, duplicates, NULLs, and row counts, so AST evidence alone cannot produce one safely.",
	}
	notInSubqueryDescriptionMessage = &goi18n.Message{
		ID: "PGNotInSubqueryDescription", Other: "NOT IN with a subquery is NULL-sensitive: one NULL subquery result can make the predicate unknown for otherwise unmatched rows.",
	}
	notInSubquerySummaryMessage = &goi18n.Message{
		ID: "PGNotInSubquerySummary", Other: "Verify subquery output nullability and the intended three-valued logic.",
	}
	notInSubqueryReasonMessage = &goi18n.Message{
		ID: "PGNotInSubqueryReason", Other: "NOT EXISTS is not an unconditional replacement; correlation and NULL handling must be proven with metadata and query semantics.",
	}
	tooManyRelationsDescriptionMessage = &goi18n.Message{
		ID: "PGTooManyRelationsDescription", Other: "One query block references {{.Count}} relations, exceeding the default audit threshold {{.Maximum}}.",
	}
	tooManyRelationsSummaryMessage = &goi18n.Message{
		ID: "PGTooManyRelationsSummary", Other: "Review join predicates, query-block ownership, and whether every relation is required.",
	}
	tooManyRelationsReasonMessage = &goi18n.Message{
		ID: "PGTooManyRelationsReason", Other: "More relation references enlarge the potential join search and semantic review surface; actual planning impact depends on join_collapse_limit and the native plan.",
	}
	repeatedRelationDescriptionMessage = &goi18n.Message{
		ID: "PGRepeatedRelationDescription", Other: "Relation {{.Table}} is referenced more than once in the same query block.",
	}
	repeatedRelationSummaryMessage = &goi18n.Message{
		ID: "PGRepeatedRelationSummary", Other: "Confirm that the self-join or repeated reference is intentional and correctly aliased.",
	}
	repeatedRelationReasonMessage = &goi18n.Message{
		ID: "PGRepeatedRelationReason", Other: "Repeated references can be semantically necessary, so the auditor does not remove or merge them automatically.",
	}
	multiRelationDMLDescriptionMessage = &goi18n.Message{
		ID: "PGMultiRelationDMLDescription", Other: "{{.Kind}} reads additional relations through FROM or USING while modifying its target relation.",
	}
	multiRelationDMLSummaryMessage = &goi18n.Message{
		ID: "PGMultiRelationDMLSummary", Other: "Review source uniqueness, target-row scope, access paths, and concurrent locking behavior.",
	}
	multiRelationDMLReasonMessage = &goi18n.Message{
		ID: "PGMultiRelationDMLReason", Other: "Changing a multi-relation DML statement can alter which source row supplies values and which target rows are locked or modified.",
	}
	notInListNullDescriptionMessage = &goi18n.Message{
		ID: "PGNotInListNullDescription", Other: "NOT IN contains a NULL list item, so the predicate cannot evaluate true for any non-matching non-NULL value.",
	}
	notInListNullSummaryMessage = &goi18n.Message{
		ID: "PGNotInListNullSummary", Other: "Confirm the intended NULL semantics and correct the value set deliberately.",
	}
	notInListNullReasonMessage = &goi18n.Message{
		ID: "PGNotInListNullReason", Other: "Removing NULL changes results for NULL left-hand values and may hide an input-generation defect, so no automatic rewrite is emitted.",
	}
	insertValueCountDescriptionMessage = &goi18n.Message{
		ID: "PGInsertValueCountDescription", Other: "An INSERT row supplies {{.Values}} values for {{.Columns}} explicit target columns.",
	}
	insertValueCountSummaryMessage = &goi18n.Message{
		ID: "PGInsertValueCountSummary", Other: "Make every VALUES row match the explicit target-column list.",
	}
	insertValueCountReasonMessage = &goi18n.Message{
		ID: "PGInsertValueCountReason", Other: "The intended missing or extra value cannot be inferred safely from SQL structure alone.",
	}
	insertTooManyRowsDescriptionMessage = &goi18n.Message{
		ID: "PGInsertTooManyRowsDescription", Other: "The INSERT contains {{.Rows}} VALUES rows, exceeding the default audit threshold {{.Maximum}}.",
	}
	insertTooManyRowsSummaryMessage = &goi18n.Message{
		ID: "PGInsertTooManyRowsSummary", Other: "Review batch size against statement, WAL, memory, latency, and atomicity requirements.",
	}
	insertTooManyRowsReasonMessage = &goi18n.Message{
		ID: "PGInsertTooManyRowsReason", Other: "Splitting a batch changes atomicity, trigger execution grouping, and failure handling, so the auditor does not rewrite it automatically.",
	}
	onConflictUpdateDescriptionMessage = &goi18n.Message{
		ID: "PGOnConflictUpdateDescription", Other: "INSERT uses ON CONFLICT DO UPDATE, which may lock and update an existing conflicting row.",
	}
	onConflictUpdateSummaryMessage = &goi18n.Message{
		ID: "PGOnConflictUpdateSummary", Other: "Review conflict-key distribution, update predicates, write amplification, and concurrent behavior.",
	}
	onConflictUpdateReasonMessage = &goi18n.Message{
		ID: "PGOnConflictUpdateReason", Other: "DO NOTHING, separate UPDATE, and MERGE have different results and concurrency semantics; no automatic replacement is safe.",
	}
	mergeStatementDescriptionMessage = &goi18n.Message{
		ID: "PGMergeStatementDescription", Other: "MERGE can select different INSERT, UPDATE, DELETE, or DO NOTHING actions while locking or modifying target rows.",
	}
	mergeStatementSummaryMessage = &goi18n.Message{
		ID: "PGMergeStatementSummary", Other: "Review source uniqueness, action order and predicates, target-row scope, and concurrent changes.",
	}
	mergeStatementReasonMessage = &goi18n.Message{
		ID: "PGMergeStatementReason", Other: "Splitting or reordering MERGE actions can change cardinality errors, affected rows, returned rows, and locking behavior.",
	}
	setOperationDedupDescriptionMessage = &goi18n.Message{
		ID: "PGSetOperationDedupDescription", Other: "{{.Operation}} without ALL applies duplicate-elimination semantics to its inputs.",
	}
	setOperationDedupSummaryMessage = &goi18n.Message{
		ID: "PGSetOperationDedupSummary", Other: "Confirm that duplicate elimination is required by the result contract.",
	}
	setOperationDedupReasonMessage = &goi18n.Message{
		ID: "PGSetOperationDedupReason", Other: "Adding ALL changes result multiplicities; the auditor reports potential blocking work but never performs that rewrite automatically.",
	}
	predicateExpressionDescriptionMessage = &goi18n.Message{
		ID: "PGPredicateExpressionDescription", Other: "A predicate applies a function or expression to a column-bearing operand; an ordinary direct-column access path cannot be assumed.",
	}
	predicateExpressionSummaryMessage = &goi18n.Message{
		ID: "PGPredicateExpressionSummary", Other: "Review the expression cost and the native access path.",
	}
	predicateExpressionReasonMessage = &goi18n.Message{
		ID: "PGPredicateExpressionReason", Other: "Expression-index advice requires exact expression identity, volatility, operator class, collation, metadata, and workload evidence.",
	}
	orDifferentRelationsDescriptionMessage = &goi18n.Message{
		ID: "PGORDifferentRelationsDescription", Other: "An OR expression references multiple qualified relations: {{.Relations}}.",
	}
	orDifferentRelationsSummaryMessage = &goi18n.Message{
		ID: "PGORDifferentRelationsSummary", Other: "Inspect branch selectivity and the native join and access plan.",
	}
	orDifferentRelationsReasonMessage = &goi18n.Message{
		ID: "PGORDifferentRelationsReason", Other: "Rewriting OR as UNION can change duplicates, NULL behavior, outer-join preservation, ordering, and locking, so no automatic rewrite is emitted.",
	}
	duplicateRelationAliasDescriptionMessage = &goi18n.Message{
		ID: "PGDuplicateRelationAliasDescription", Other: "Relation alias {{.Alias}} is declared more than once in the same query block.",
	}
	duplicateRelationAliasSummaryMessage = &goi18n.Message{
		ID: "PGDuplicateRelationAliasSummary", Other: "Assign a unique alias to every relation reference in this query block.",
	}
	duplicateRelationAliasReasonMessage = &goi18n.Message{
		ID: "PGDuplicateRelationAliasReason", Other: "Duplicate aliases make qualified references ambiguous or invalid; the intended reference mapping cannot be inferred automatically.",
	}
	redundantRelationAliasDescriptionMessage = &goi18n.Message{
		ID: "PGRedundantRelationAliasDescription", Other: "Relation alias {{.Alias}} repeats the relation name exactly.",
	}
	redundantRelationAliasSummaryMessage = &goi18n.Message{
		ID: "PGRedundantRelationAliasSummary", Other: "Consider omitting the redundant alias when it is not required by generated-SQL conventions.",
	}
	redundantRelationAliasReasonMessage = &goi18n.Message{
		ID: "PGRedundantRelationAliasReason", Other: "The alias adds no distinct namespace name; removing it is a maintainability suggestion, not a performance claim.",
	}
	offsetPaginationDescriptionMessage = &goi18n.Message{
		ID: "PGOffsetPaginationDescription", Other: "The query uses OFFSET {{.Offset}} pagination, which requires discarding preceding rows before returning the page.",
	}
	offsetPaginationSummaryMessage = &goi18n.Message{
		ID: "PGOffsetPaginationSummary", Other: "Review whether deterministic keyset pagination fits this access pattern.",
	}
	offsetPaginationReasonMessage = &goi18n.Message{
		ID: "PGOffsetPaginationReason", Other: "A safe keyset rewrite requires a stable unique order and equivalent direction and NULL ordering; OFFSET also has different random-page semantics.",
	}
	crossJoinDescriptionMessage = &goi18n.Message{
		ID: "PGCrossJoinDescription", Other: "The query explicitly forms a cross product between relational inputs.",
	}
	crossJoinSummaryMessage = &goi18n.Message{
		ID: "PGCrossJoinSummary", Other: "Confirm that every combination of the joined rows is required.",
	}
	crossJoinReasonMessage = &goi18n.Message{
		ID: "PGCrossJoinReason", Other: "Adding a join predicate changes the result set; actual product size and cost require metadata and the native plan.",
	}
	unqualifiedJoinColumnDescriptionMessage = &goi18n.Message{
		ID: "PGUnqualifiedJoinColumnDescription", Other: "JOIN ON references column {{.Column}} without a relation qualifier.",
	}
	unqualifiedJoinColumnSummaryMessage = &goi18n.Message{
		ID: "PGUnqualifiedJoinColumnSummary", Other: "Qualify the column with its intended relation alias after confirming ownership.",
	}
	unqualifiedJoinColumnReasonMessage = &goi18n.Message{
		ID: "PGUnqualifiedJoinColumnReason", Other: "An unqualified reference can become ambiguous when schemas or joined inputs change; the auditor cannot infer its intended owner safely.",
	}
	groupByDifferentRelationsDescriptionMessage = &goi18n.Message{
		ID: "PGGroupByDifferentRelationsDescription", Other: "GROUP BY contains qualified columns from multiple relations: {{.Relations}}.",
	}
	groupByDifferentRelationsSummaryMessage = &goi18n.Message{
		ID: "PGGroupByDifferentRelationsSummary", Other: "Review join cardinality and the native aggregation plan.",
	}
	groupByDifferentRelationsReasonMessage = &goi18n.Message{
		ID: "PGGroupByDifferentRelationsReason", Other: "The SQL text proves cross-relation grouping only; hash, sort, and pre-aggregation alternatives depend on uniqueness, row counts, and the native plan.",
	}
	orderByConstantDescriptionMessage = &goi18n.Message{
		ID: "PGOrderByConstantDescription", Other: "ORDER BY contains a literal constant that cannot distinguish row order.",
	}
	orderByConstantSummaryMessage = &goi18n.Message{
		ID: "PGOrderByConstantSummary", Other: "Confirm whether the term should reference a column or can be removed.",
	}
	orderByConstantReasonMessage = &goi18n.Message{
		ID: "PGOrderByConstantReason", Other: "The auditor excludes integer positional ordinals and does not guess the intended ordering expression.",
	}
	mixedOrderDirectionsDescriptionMessage = &goi18n.Message{
		ID: "PGMixedOrderDirectionsDescription", Other: "ORDER BY mixes ascending and descending directions in one query block.",
	}
	mixedOrderDirectionsSummaryMessage = &goi18n.Message{
		ID: "PGMixedOrderDirectionsSummary", Other: "Confirm the direction and NULL ordering of every key against the result contract.",
	}
	mixedOrderDirectionsReasonMessage = &goi18n.Message{
		ID: "PGMixedOrderDirectionsReason", Other: "PostgreSQL B-tree indexes can define per-column directions; index usability requires exact metadata and plan evidence, so this is only a review signal.",
	}
	subqueryLimitDescriptionMessage = &goi18n.Message{
		ID: "PGSubqueryLimitDescription", Other: "A nested query block uses LIMIT, OFFSET, or FETCH and therefore restricts which rows are visible to its outer query.",
	}
	subqueryLimitSummaryMessage = &goi18n.Message{
		ID: "PGSubqueryLimitSummary", Other: "Confirm the row-selection and ordering contract at the subquery boundary.",
	}
	subqueryLimitReasonMessage = &goi18n.Message{
		ID: "PGSubqueryLimitReason", Other: "Removing, moving, or flattening the limit can change cardinality, duplicates, ordering, and DML target rows; no automatic rewrite is safe.",
	}
	dmlSubqueryDescriptionMessage = &goi18n.Message{
		ID: "PGDMLSubqueryDescription", Other: "{{.Kind}} contains a nested query block while selecting rows to modify.",
	}
	dmlSubquerySummaryMessage = &goi18n.Message{
		ID: "PGDMLSubquerySummary", Other: "Review correlation, execution frequency, target-row scope, and locking in the native plan.",
	}
	dmlSubqueryReasonMessage = &goi18n.Message{
		ID: "PGDMLSubqueryReason", Other: "Rewriting a DML subquery can change NULL logic, duplicates, affected rows, evaluation snapshots, and locks.",
	}
	insertSelectDescriptionMessage = &goi18n.Message{
		ID: "PGInsertSelectDescription", Other: "INSERT obtains its rows from a SELECT query block.",
	}
	insertSelectSummaryMessage = &goi18n.Message{
		ID: "PGInsertSelectSummary", Other: "Review source cardinality, target constraints, write volume, WAL, and transaction duration.",
	}
	insertSelectReasonMessage = &goi18n.Message{
		ID: "PGInsertSelectReason", Other: "The SQL structure does not prove row count or contention, and batching or separating reads from writes changes snapshot and atomicity semantics.",
	}
	selectDistinctDescriptionMessage = &goi18n.Message{
		ID: "PGSelectDistinctDescription", Other: "SELECT DISTINCT applies duplicate elimination to the projected rows.",
	}
	selectDistinctSummaryMessage = &goi18n.Message{
		ID: "PGSelectDistinctSummary", Other: "Confirm that duplicate elimination is required by the result contract.",
	}
	selectDistinctReasonMessage = &goi18n.Message{
		ID: "PGSelectDistinctReason", Other: "Removing DISTINCT changes result multiplicities; actual hash or sort work depends on cardinality, row width, memory, and the native plan.",
	}
	distinctOnWithoutOrderDescriptionMessage = &goi18n.Message{
		ID: "PGDistinctOnWithoutOrderDescription", Other: "DISTINCT ON has no ORDER BY, so PostgreSQL does not define which row is kept from each peer group.",
	}
	distinctOnWithoutOrderSummaryMessage = &goi18n.Message{
		ID: "PGDistinctOnWithoutOrderSummary", Other: "Add an ORDER BY whose leading expressions match DISTINCT ON and whose remaining keys choose the intended row.",
	}
	distinctOnWithoutOrderReasonMessage = &goi18n.Message{
		ID: "PGDistinctOnWithoutOrderReason", Other: "The auditor cannot infer the desired row or tie breakers, so it reports the nondeterminism without rendering SQL.",
	}
	distinctOnOrderMismatchDescriptionMessage = &goi18n.Message{
		ID: "PGDistinctOnOrderMismatchDescription", Other: "DISTINCT ON expressions do not match the leftmost ORDER BY expressions, so PostgreSQL will reject the statement or keep an unintended peer row.",
	}
	distinctOnOrderMismatchSummaryMessage = &goi18n.Message{
		ID: "PGDistinctOnOrderMismatchSummary", Other: "Make the leading ORDER BY expressions identical to DISTINCT ON, then add tie-breakers.",
	}
	distinctOnOrderMismatchReasonMessage = &goi18n.Message{
		ID: "PGDistinctOnOrderMismatchReason", Other: "The auditor does not infer a replacement ORDER BY list because the intended retained row is not in the SQL text.",
	}
	invalidIndexDescriptionMessage = &goi18n.Message{
		ID: "PGInvalidIndexDescription", Other: "Index {{.Index}} on {{.Table}} is invalid or not ready, often after a failed CREATE INDEX CONCURRENTLY. Recovery depends on indisvalid/indisready and constraint ownership; the analyzer does not drop or rebuild it.",
	}
	invalidIndexSummaryMessage = &goi18n.Message{
		ID: "PGInvalidIndexSummary", Other: "Inspect pg_index for this index and rebuild or drop it outside the audited statement.",
	}
	invalidIndexReasonMessage = &goi18n.Message{
		ID: "PGInvalidIndexReason", Other: "An invalid index is catalog evidence, not a rewrite. Automatic DROP INDEX would change availability and constraint backing.",
	}
	sameColumnComparisonDescriptionMessage = &goi18n.Message{
		ID: "PGSameColumnComparisonDescription", Other: "A predicate compares the same column reference to itself with {{.Operator}}.",
	}
	sameColumnComparisonSummaryMessage = &goi18n.Message{
		ID: "PGSameColumnComparisonSummary", Other: "Confirm that both operands reference the intended columns.",
	}
	sameColumnComparisonReasonMessage = &goi18n.Message{
		ID: "PGSameColumnComparisonReason", Other: "Self-comparisons can be accidental and remain NULL-sensitive; replacing or removing them without intent can change results and DML scope.",
	}
	sequentialScanDescriptionMessage = &goi18n.Message{
		ID: "PGSequentialScanDescription", Other: "The PostgreSQL plan estimates a sequential scan of {{.Rows}} rows on {{.Table}}.",
	}
	explicitSortDescriptionMessage = &goi18n.Message{
		ID: "PGExplicitSortDescription", Other: "The PostgreSQL plan sorts approximately {{.Rows}} rows explicitly.",
	}
	highNestedLoopDescriptionMessage = &goi18n.Message{
		ID: "PGHighNestedLoopDescription", Other: "The PostgreSQL plan estimates a high-row nested loop; verify join selectivity and inner access paths.",
	}
	largeAggregationDescriptionMessage = &goi18n.Message{
		ID: "PGLargeAggregationDescription", Other: "The PostgreSQL plan estimates that an aggregation node consumes approximately {{.Rows}} input rows.",
	}
	largeMaterializationDescriptionMessage = &goi18n.Message{
		ID: "PGLargeMaterializationDescription", Other: "The PostgreSQL plan estimates materializing approximately {{.Rows}} rows for reuse or rescanning.",
	}
	highCostSubplanDescriptionMessage = &goi18n.Message{
		ID: "PGHighCostSubplanDescription", Other: "The PostgreSQL plan assigns this SubPlan or InitPlan an estimated total cost of {{.Cost}}.",
	}
	largeCTEScanDescriptionMessage = &goi18n.Message{
		ID: "PGLargeCTEScanDescription", Other: "The PostgreSQL plan estimates scanning approximately {{.Rows}} rows from a CTE result.",
	}
	btreeIndexSummaryMessage = &goi18n.Message{
		ID: "PGBtreeIndexSummary", Other: "Consider the structured PostgreSQL B-tree index.",
	}
	btreeIndexReasonMessage = &goi18n.Message{
		ID: "PGBtreeIndexReason", Other: "Equality keys precede range/order keys; projected non-key columns use INCLUDE. Validate read benefit against index storage and write-maintenance cost.",
	}
	btreeIndexActionMessage = &goi18n.Message{
		ID: "PGBtreeIndexAction", Other: "Create only after native EXPLAIN and workload validation.",
	}
	unsafeIndexSummaryMessage = &goi18n.Message{
		ID: "PGUnsafeIndexSummary", Other: "Index design requires additional PostgreSQL semantic evidence.",
	}
	unsafeIndexReasonMessage = &goi18n.Message{
		ID: "PGUnsafeIndexReason", Other: "{{.Reason}}",
	}
	indexRecommendationDescriptionMessage = &goi18n.Message{
		ID: "PGIndexRecommendationDescription", Other: "A structured PostgreSQL index candidate matches the query shape and current sequential access.",
	}
)
