package optimizer

import "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	pgSeqScanLargeTableMessage = &i18n.Message{
		ID:    "PGSeqScanLargeTableMessage",
		Other: "PostgreSQL plans a sequential scan on a large table.",
	}
	pgSeqScanLargeTableDetail = &i18n.Message{
		ID:    "PGSeqScanLargeTableDetail",
		Other: "A Seq Scan reads table pages without using an index. For selective predicates on large tables, a B-tree index can reduce heap reads.",
	}
	pgSortLargeRowsMessage = &i18n.Message{
		ID:    "PGSortLargeRowsMessage",
		Other: "PostgreSQL plans a Sort over many rows.",
	}
	pgSortLargeRowsDetail = &i18n.Message{
		ID:    "PGSortLargeRowsDetail",
		Other: "A large Sort node can consume memory and spill to temporary files. A matching B-tree index can let PostgreSQL read rows in order.",
	}
	pgExternalSortSpillMessage = &i18n.Message{
		ID:    "PGExternalSortSpillMessage",
		Other: "PostgreSQL Sort spilled to temporary disk space.",
	}
	pgExternalSortSpillDetail = &i18n.Message{
		ID:    "PGExternalSortSpillDetail",
		Other: "External sort or temp block evidence means the sort exceeded available memory. Reduce input rows, add a matching ORDER BY or GROUP BY index, or validate work_mem for this workload.",
	}
	pgHashSpillMessage = &i18n.Message{
		ID:    "PGHashSpillMessage",
		Other: "PostgreSQL hash operation spilled or used multiple batches.",
	}
	pgHashSpillDetail = &i18n.Message{
		ID:    "PGHashSpillDetail",
		Other: "Hash, Hash Join, or HashAggregate nodes with multiple batches or temp blocks indicate memory pressure. Reduce the build side, add selective indexes, or validate work_mem after measuring concurrency.",
	}
	pgHashAggregateLargeMessage = &i18n.Message{
		ID:    "PGHashAggregateLargeMessage",
		Other: "PostgreSQL plans a large HashAggregate.",
	}
	pgHashAggregateLargeDetail = &i18n.Message{
		ID:    "PGHashAggregateLargeDetail",
		Other: "Large hash aggregation can consume substantial memory, and spill evidence raises confidence. Filter earlier, reduce GROUP BY cardinality, use a covering index, or consider pre-aggregation/materialized summaries.",
	}
	pgMaterializeLargeRowsMessage = &i18n.Message{
		ID:    "PGMaterializeLargeRowsMessage",
		Other: "PostgreSQL plans a large or repeated Materialize node.",
	}
	pgMaterializeLargeRowsDetail = &i18n.Message{
		ID:    "PGMaterializeLargeRowsDetail",
		Other: "Materialize can be useful caching, but high rows, repeated loops, or temp blocks can add memory and I/O cost. Push filters lower, avoid unnecessary optimization fences, or index reusable intermediate results.",
	}
	pgWindowSortLargeMessage = &i18n.Message{
		ID:    "PGWindowSortLargeMessage",
		Other: "PostgreSQL plans a large sort feeding a window function.",
	}
	pgWindowSortLargeDetail = &i18n.Message{
		ID:    "PGWindowSortLargeDetail",
		Other: "WindowAgg often needs input ordered by PARTITION BY and ORDER BY keys. A matching composite index or reducing input rows can avoid large window sorts.",
	}
	pgPartitionPruningMissedMessage = &i18n.Message{
		ID:    "PGPartitionPruningMissedMessage",
		Other: "PostgreSQL scans many partitions under an Append plan.",
	}
	pgPartitionPruningMissedDetail = &i18n.Message{
		ID:    "PGPartitionPruningMissedDetail",
		Other: "Append or Merge Append over many partitions can mean partition pruning did not narrow the scan enough. Add predicates on the partition key, avoid functions or casts on that key, and verify partition constraints and statistics.",
	}
	pgNestedLoopInnerLargeScanMessage = &i18n.Message{
		ID:    "PGNestedLoopInnerLargeScanMessage",
		Other: "PostgreSQL Nested Loop repeatedly scans a large inner input.",
	}
	pgNestedLoopInnerLargeScanDetail = &i18n.Message{
		ID:    "PGNestedLoopInnerLargeScanDetail",
		Other: "A large Seq Scan or Bitmap Heap Scan on the inner side of a Nested Loop can amplify join cost. High-loop index scans can also be expensive. Add an index on the inner join key, reduce outer rows, or rewrite the join predicate.",
	}
	pgHashJoinBuildSideLargeMessage = &i18n.Message{
		ID:    "PGHashJoinBuildSideLargeMessage",
		Other: "PostgreSQL Hash Join builds a large hash side.",
	}
	pgHashJoinBuildSideLargeDetail = &i18n.Message{
		ID:    "PGHashJoinBuildSideLargeDetail",
		Other: "A large or wide hash build side can consume work_mem and spill to temporary files. Push filters into the build side, adjust join order, or add selective indexes after checking the plan.",
	}
	pgJoinRowEstimationSkewMessage = &i18n.Message{
		ID:    "PGJoinRowEstimationSkewMessage",
		Other: "PostgreSQL join row estimate differs greatly from actual rows.",
	}
	pgJoinRowEstimationSkewDetail = &i18n.Message{
		ID:    "PGJoinRowEstimationSkewDetail",
		Other: "Large actual-vs-planned row skew can lead PostgreSQL to choose the wrong join algorithm or order. Run ANALYZE, raise statistics targets, create extended statistics for correlated columns, or review predicate selectivity.",
	}
	pgJoinMissingIndexMessage = &i18n.Message{
		ID:    "PGJoinMissingIndexMessage",
		Other: "PostgreSQL join condition uses a column without a B-tree index.",
	}
	pgJoinMissingIndexDetail = &i18n.Message{
		ID:    "PGJoinMissingIndexDetail",
		Other: "Join columns without indexes can make Nested Loop, Hash Join, or Merge Join plans scan more rows than needed.",
	}
	pgJoinColumnTypeMismatchMessage = &i18n.Message{
		ID:    "PGJoinColumnTypeMismatchMessage",
		Other: "JOIN columns {{.LeftColumn}} and {{.RightColumn}} have different PostgreSQL data types.",
	}
	pgJoinColumnTypeMismatchDetail = &i18n.Message{
		ID:    "PGJoinColumnTypeMismatchDetail",
		Other: "Implicit casts in JOIN conditions can change comparison semantics or prevent indexes from being used directly. Align column types or cast explicitly on the lower-cost side.",
	}
	pgFilterAfterIndexScanMessage = &i18n.Message{
		ID:    "PGFilterAfterIndexScanMessage",
		Other: "PostgreSQL uses an index scan but still applies a Filter to many rows.",
	}
	pgFilterAfterIndexScanDetail = &i18n.Message{
		ID:    "PGFilterAfterIndexScanDetail",
		Other: "A Filter above an index scan means PostgreSQL still evaluates predicates after fetching index matches. Extending the index can reduce filtered rows.",
	}
	pgBitmapHeapScanHeavyMessage = &i18n.Message{
		ID:    "PGBitmapHeapScanHeavyMessage",
		Other: "PostgreSQL plans a Bitmap Heap Scan over many rows.",
	}
	pgBitmapHeapScanHeavyDetail = &i18n.Message{
		ID:    "PGBitmapHeapScanHeavyDetail",
		Other: "A heavy Bitmap Heap Scan can require many heap page visits. More selective or better ordered B-tree indexes can reduce heap rechecks.",
	}
	pgIndexPoorSelectivityMessage = &i18n.Message{
		ID:    "PGIndexPoorSelectivityMessage",
		Other: "PostgreSQL uses an index access path with poor selectivity.",
	}
	pgIndexPoorSelectivityDetail = &i18n.Message{
		ID:    "PGIndexPoorSelectivityDetail",
		Other: "An index scan that still returns a large fraction of the table, or removes many rows after filtering, may cost close to a full scan. Consider a more selective predicate, a better composite index, or updated statistics.",
	}
	pgIndexImplicitConversionMessage = &i18n.Message{
		ID:    "PGIndexImplicitConversionMessage",
		Other: "Filter casts indexed column {{.Column}} outside the index condition.",
	}
	pgIndexImplicitConversionDetail = &i18n.Message{
		ID:    "PGIndexImplicitConversionDetail",
		Other: "A cast on the column side can prevent PostgreSQL from applying a plain B-tree index directly. Prefer matching parameter types, cast the value side explicitly, or add a matching expression index after validation.",
	}
	pgExpressionIndexCandidateMessage = &i18n.Message{
		ID:    "PGExpressionIndexCandidateMessage",
		Other: "PostgreSQL can use an expression index for computed predicate on column {{.Column}}.",
	}
	pgExpressionIndexCandidateDetail = &i18n.Message{
		ID:    "PGExpressionIndexCandidateDetail",
		Other: "Functions, casts, or operators around a column usually cannot use a plain B-tree index on the base column. A matching expression index can support the exact expression when rewriting is not practical.",
	}
	pgPartialIndexCandidateMessage = &i18n.Message{
		ID:    "PGPartialIndexCandidateMessage",
		Other: "Predicate on column {{.Column}} may be a PostgreSQL partial-index candidate.",
	}
	pgPartialIndexCandidateDetail = &i18n.Message{
		ID:    "PGPartialIndexCandidateDetail",
		Other: "Stable and selective predicates on large tables can be served by a smaller partial index. Validate that the predicate is common enough and safe for the workload before creating it.",
	}
	pgTrgmLikeCandidateMessage = &i18n.Message{
		ID:    "PGTrgmLikeCandidateMessage",
		Other: "Leading-wildcard LIKE/ILIKE on {{.Column}} can use a pg_trgm index.",
	}
	pgTrgmLikeCandidateDetail = &i18n.Message{
		ID:    "PGTrgmLikeCandidateDetail",
		Other: "B-tree indexes cannot support substring LIKE patterns efficiently. PostgreSQL pg_trgm with a GIN or GiST index can accelerate LIKE, ILIKE, and similarity searches; the pg_trgm extension must be installed first.",
	}
	pgJSONBGINCandidateMessage = &i18n.Message{
		ID:    "PGJSONBGINCandidateMessage",
		Other: "JSONB operator on {{.Column}} may need a PostgreSQL GIN index.",
	}
	pgJSONBGINCandidateDetail = &i18n.Message{
		ID:    "PGJSONBGINCandidateDetail",
		Other: "JSONB containment, key-existence, and path operators usually need a GIN index for large tables. jsonb_ops supports more operators; jsonb_path_ops is smaller and focused on containment/path workloads.",
	}
	pgCollationMismatchMessage = &i18n.Message{
		ID:    "PGCollationMismatchMessage",
		Other: "PostgreSQL collation handling around {{.Column}} may prevent direct index use.",
	}
	pgCollationMismatchDetail = &i18n.Message{
		ID:    "PGCollationMismatchDetail",
		Other: "Comparing differently collated columns, or applying COLLATE in the query, can change comparison semantics and require a matching collation index. Prefer consistent column collations or create an index with the required collation.",
	}
	pgStaleStatisticsMessage = &i18n.Message{
		ID:    "PGStaleStatisticsMessage",
		Other: "PostgreSQL statistics for table {{.Table}} look stale or incomplete.",
	}
	pgStaleStatisticsDetail = &i18n.Message{
		ID:    "PGStaleStatisticsDetail",
		Other: "Missing pg_stats rows, no recent ANALYZE, or many modifications since analyze can mislead the planner. Run ANALYZE, tune autovacuum analyze thresholds, or raise statistics targets for skewed columns.",
	}
	pgCTERecursiveNoLimitMessage = &i18n.Message{
		ID:    "PGCTERecursiveNoLimitMessage",
		Other: "Recursive CTE {{.CTEName}} has no obvious termination guard.",
	}
	pgCTERecursiveNoLimitDetail = &i18n.Message{
		ID:    "PGCTERecursiveNoLimitDetail",
		Other: "A PostgreSQL recursive CTE should have a clear stop condition in the recursive member, such as a depth predicate, or a deliberately bounded LIMIT. Add a conservative termination condition and validate the plan.",
	}
	pgCTEScanLargeRowsMessage = &i18n.Message{
		ID:    "PGCTEScanLargeRowsMessage",
		Other: "PostgreSQL plans a costly CTE Scan for {{.CTEName}}.",
	}
	pgCTEScanLargeRowsDetail = &i18n.Message{
		ID:    "PGCTEScanLargeRowsDetail",
		Other: "A visible CTE Scan means the CTE was not fully inlined. Large or repeated scans can block predicate pushdown; consider NOT MATERIALIZED, moving filters into the CTE, or using a temporary/materialized table with indexes when reuse is intentional.",
	}
	pgCTEMaterializedSingleRefMessage = &i18n.Message{
		ID:    "PGCTEMaterializedSingleRefMessage",
		Other: "CTE {{.CTEName}} is referenced once but planned as a materialized CTE scan.",
	}
	pgCTEMaterializedSingleRefDetail = &i18n.Message{
		ID:    "PGCTEMaterializedSingleRefDetail",
		Other: "In PostgreSQL 12 and later, a single-use CTE can often be inlined so predicates are pushed down. Remove MATERIALIZED or use NOT MATERIALIZED unless the optimization fence is intentional.",
	}
	pgCorrelatedSubplanLoopsMessage = &i18n.Message{
		ID:    "PGCorrelatedSubplanLoopsMessage",
		Other: "PostgreSQL plan contains a SubPlan that may execute repeatedly.",
	}
	pgCorrelatedSubplanLoopsDetail = &i18n.Message{
		ID:    "PGCorrelatedSubplanLoopsDetail",
		Other: "SubPlan nodes under an outer loop can behave like correlated subqueries. Rewrite to JOIN, LATERAL JOIN, EXISTS/NOT EXISTS, or pre-aggregate when repeated loops are visible in EXPLAIN ANALYZE.",
	}
	pgSubqueryNotInNullMessage = &i18n.Message{
		ID:    "PGSubqueryNotInNullMessage",
		Other: "NOT IN subquery output column {{.Column}} may contain NULL.",
	}
	pgSubqueryNotInNullDetail = &i18n.Message{
		ID:    "PGSubqueryNotInNullDetail",
		Other: "If a NOT IN subquery returns NULL, SQL three-valued logic can make the predicate match no rows. Prefer NOT EXISTS or add IS NOT NULL unless metadata proves the subquery column is NOT NULL.",
	}
	pgInsertAutoIncrementMessage = &i18n.Message{
		ID:    "PGInsertAutoIncrementMessage",
		Other: "INSERT or UPDATE explicitly writes generated identity column {{.Column}}.",
	}
	pgInsertAutoIncrementDetail = &i18n.Message{
		ID:    "PGInsertAutoIncrementDetail",
		Other: "PostgreSQL identity and serial columns should normally be generated by the database. Omit the column from DML or use DEFAULT when an explicit target list is required.",
	}
	pgOrderByColumnLengthMessage = &i18n.Message{
		ID:    "PGOrderByColumnLengthMessage",
		Other: "ORDER BY column {{.Column}} is wide and may increase sort memory.",
	}
	pgOrderByColumnLengthDetail = &i18n.Message{
		ID:    "PGOrderByColumnLengthDetail",
		Other: "Wide sort keys can consume memory or spill to temporary files. Consider sorting by a narrower key, adding a suitable index, or reducing rows before sorting; threshold is {{.Threshold}} bytes.",
	}
	pgWhereIndexInvalidOpMessage = &i18n.Message{
		ID:    "PGWhereIndexInvalidOpMessage",
		Other: "WHERE expression applies an operation to indexed column {{.Column}}.",
	}
	pgWhereIndexInvalidOpDetail = &i18n.Message{
		ID:    "PGWhereIndexInvalidOpDetail",
		Other: "A plain B-tree index on the base column cannot directly match arbitrary expressions. Rewrite the predicate or add a matching PostgreSQL expression index after plan validation.",
	}
	pgWhereCheckHasIndexMessage = &i18n.Message{
		ID:    "PGWhereCheckHasIndexMessage",
		Other: "WHERE filter column {{.Column}} has no leading B-tree index.",
	}
	pgWhereCheckHasIndexDetail = &i18n.Message{
		ID:    "PGWhereCheckHasIndexDetail",
		Other: "Selective predicates on large tables usually need a B-tree index whose first column matches the filter column. Existing plan rules can confirm whether PostgreSQL falls back to Seq Scan or post-index filtering.",
	}
	pgWhereCheckIndexValTypeMessage = &i18n.Message{
		ID:    "PGWhereCheckIndexValTypeMessage",
		Other: "WHERE compares column {{.Column}} to a value with a different type.",
	}
	pgWhereCheckIndexValTypeDetail = &i18n.Message{
		ID:    "PGWhereCheckIndexValTypeDetail",
		Other: "Implicit casts can change comparison semantics or prevent a B-tree index from being used directly. Prefer matching parameter types or explicit casts on the value side.",
	}
	pgWhereCombineIndexLeftmostMessage = &i18n.Message{
		ID:    "PGWhereCombineIndexLeftmostMessage",
		Other: "WHERE uses non-leading column {{.Column}} of composite index {{.Index}}.",
	}
	pgWhereCombineIndexLeftmostDetail = &i18n.Message{
		ID:    "PGWhereCombineIndexLeftmostDetail",
		Other: "PostgreSQL B-tree composite indexes are most effective when predicates include the leftmost columns. Bitmap scans or newer planner behavior may still help, so validate with EXPLAIN.",
	}
	pgCreateIndexSuggestionMessage = &i18n.Message{
		ID:    "PGCreateIndexSuggestionMessage",
		Other: "Create a PostgreSQL B-tree index for the planned predicate or ordering columns.",
	}
	pgCreateIndexSuggestionBasis = &i18n.Message{
		ID:    "PGCreateIndexSuggestionBasis",
		Other: "PostgreSQL planner metadata shows no matching B-tree index for the columns used by this plan.",
	}
	pgCreateIndexSuggestionReason = &i18n.Message{
		ID:    "PGCreateIndexSuggestionReason",
		Other: "A B-tree index can support equality predicates, join keys, and ORDER BY keys in PostgreSQL.",
	}
	pgCreateIndexSuggestionRisk = &i18n.Message{
		ID:    "PGCreateIndexSuggestionRisk",
		Other: "Run CREATE INDEX CONCURRENTLY in production if write availability matters; verify selectivity before applying.",
	}
	pgExpressionIndexSuggestionMessage = &i18n.Message{
		ID:    "PGExpressionIndexSuggestionMessage",
		Other: "Create a PostgreSQL expression index matching the computed predicate.",
	}
	pgExpressionIndexSuggestionBasis = &i18n.Message{
		ID:    "PGExpressionIndexSuggestionBasis",
		Other: "Metadata shows no existing expression index matching this column expression.",
	}
	pgExpressionIndexSuggestionReason = &i18n.Message{
		ID:    "PGExpressionIndexSuggestionReason",
		Other: "Expression indexes let PostgreSQL index the result of a function, cast, or immutable expression used in predicates or ordering.",
	}
	pgPartialIndexSuggestionMessage = &i18n.Message{
		ID:    "PGPartialIndexSuggestionMessage",
		Other: "Create a PostgreSQL partial index for the stable predicate.",
	}
	pgPartialIndexSuggestionBasis = &i18n.Message{
		ID:    "PGPartialIndexSuggestionBasis",
		Other: "The predicate appears selective on a large table and no existing partial index covers it.",
	}
	pgPartialIndexSuggestionReason = &i18n.Message{
		ID:    "PGPartialIndexSuggestionReason",
		Other: "A partial index can be smaller and cheaper to maintain than a full-table index when queries repeatedly use the same predicate.",
	}
	pgPartialIndexSuggestionRisk = &i18n.Message{
		ID:    "PGPartialIndexSuggestionRisk",
		Other: "Only queries whose WHERE clause implies the partial-index predicate can use it; validate predicate stability before applying.",
	}
	pgTrgmIndexSuggestionMessage = &i18n.Message{
		ID:    "PGTrgmIndexSuggestionMessage",
		Other: "Install pg_trgm and create a GIN trigram index.",
	}
	pgTrgmIndexSuggestionBasis = &i18n.Message{
		ID:    "PGTrgmIndexSuggestionBasis",
		Other: "The query uses a leading-wildcard LIKE/ILIKE predicate and metadata shows no trigram index on the column.",
	}
	pgTrgmIndexSuggestionReason = &i18n.Message{
		ID:    "PGTrgmIndexSuggestionReason",
		Other: "GIN trigram indexes can accelerate substring search patterns that ordinary B-tree indexes cannot support.",
	}
	pgTrgmIndexSuggestionRisk = &i18n.Message{
		ID:    "PGTrgmIndexSuggestionRisk",
		Other: "Trigram indexes can be large and add write overhead; measure pattern selectivity and update cost.",
	}
	pgJSONBGINIndexSuggestionMessage = &i18n.Message{
		ID:    "PGJSONBGINIndexSuggestionMessage",
		Other: "Create a PostgreSQL GIN index for the JSONB predicate.",
	}
	pgJSONBGINIndexSuggestionBasis = &i18n.Message{
		ID:    "PGJSONBGINIndexSuggestionBasis",
		Other: "The query uses a JSONB search operator and metadata shows no matching GIN index.",
	}
	pgJSONBGINIndexSuggestionReason = &i18n.Message{
		ID:    "PGJSONBGINIndexSuggestionReason",
		Other: "GIN indexes are the standard PostgreSQL access path for JSONB containment, key-existence, and path predicates.",
	}
	pgAnalyzeTableSuggestionMessage = &i18n.Message{
		ID:    "PGAnalyzeTableSuggestionMessage",
		Other: "Refresh PostgreSQL planner statistics for the table.",
	}
	pgAnalyzeTableSuggestionBasis = &i18n.Message{
		ID:    "PGAnalyzeTableSuggestionBasis",
		Other: "Table metadata indicates missing or stale statistics.",
	}
	pgAnalyzeTableSuggestionReason = &i18n.Message{
		ID:    "PGAnalyzeTableSuggestionReason",
		Other: "ANALYZE refreshes row count, null fraction, width, and distinct-value estimates used by the planner.",
	}
	pgAnalyzeTableSuggestionRisk = &i18n.Message{
		ID:    "PGAnalyzeTableSuggestionRisk",
		Other: "ANALYZE is usually online but consumes I/O; schedule carefully for very large or busy tables.",
	}
)
