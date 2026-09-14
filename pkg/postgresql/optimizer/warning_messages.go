package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var extraRuntimeMessages = map[string][3]*goi18n.Message{
	"ROWS_REMOVED_BY_FILTER": {
		{ID: "PGRowsRemovedByFilterDescription", Other: "{{.Node}} at plan node {{.Path}} discarded approximately {{.Removed}} rows by Filter across {{.Loops}} loops."},
		{ID: "PGRowsRemovedByFilterSummary", Other: "Review residual filters and whether a more selective access path exists."},
		{ID: "PGRowsRemovedByFilterReason", Other: "Small-table filtering is ignored. This does not prove an index must be created."},
	},
	"JOIN_FILTER_DISCARDS_MANY": {
		{ID: "PGJoinFilterDiscardsManyDescription", Other: "{{.Node}} at plan node {{.Path}} discarded approximately {{.Removed}} candidate row pairs by Join Filter across {{.Loops}} loops."},
		{ID: "PGJoinFilterDiscardsManySummary", Other: "Review join keys and Join Filter predicates."},
		{ID: "PGJoinFilterDiscardsManyReason", Other: "Outer-join Rows Removed fields are not treated as inner-join discards. No join rewrite is generated."},
	},
	"CTE_SCAN_HIGH_LOOPS": {
		{ID: "PGCTEScanHighLoopsDescription", Other: "{{.Node}} at plan node {{.Path}} executed {{.Loops}} loops with about {{.Rows}} rows per loop."},
		{ID: "PGCTEScanHighLoopsSummary", Other: "Review whether materialization is useful caching or repeated rereading."},
		{ID: "PGCTEScanHighLoopsReason", Other: "Materialize can be beneficial. The diagnostic shows repeated reads, not that the CTE should be inlined."},
	},
	"PARTITION_FANOUT": {
		{ID: "PGPartitionFanoutDescription", Other: "{{.Node}} at plan node {{.Path}} has {{.Children}} child subplans."},
		{ID: "PGPartitionFanoutSummary", Other: "Review partition pruning, partition count, and planning cost."},
		{ID: "PGPartitionFanoutReason", Other: "Many Append children are not automatically a reason to merge partitions."},
	},
	"GATHER_SINGLE_NODE_BOTTLENECK": {
		{ID: "PGGatherSingleNodeBottleneckDescription", Other: "{{.Node}} after Gather at plan node {{.Path}} processes about {{.Rows}} rows in a single process."},
		{ID: "PGGatherSingleNodeBottleneckSummary", Other: "Review whether the sort or aggregate can stay parallel-safe."},
		{ID: "PGGatherSingleNodeBottleneckReason", Other: "The auditor does not change planner GUCs."},
	},
	"HIGH_TEMP_IO": {
		{ID: "PGHighTempIODescription", Other: "{{.Node}} at plan node {{.Path}} reported {{.Blocks}} temp read/write blocks."},
		{ID: "PGHighTempIOSummary", Other: "Review sort/hash/materialize memory pressure for this node."},
		{ID: "PGHighTempIOReason", Other: "Buffer counts are access counts, not unique pages or elapsed time."},
	},
	"HIGH_SHARED_BUFFER_READS": {
		{ID: "PGHighSharedBufferReadsDescription", Other: "{{.Node}} at plan node {{.Path}} accessed {{.Blocks}} shared/local buffers relative to {{.Rows}} output rows."},
		{ID: "PGHighSharedBufferReadsSummary", Other: "Review repeated buffer access, especially under Nested Loop."},
		{ID: "PGHighSharedBufferReadsReason", Other: "Nested Loop recounts buffers. This is an I/O proxy, not disk time."},
	},
	"TRIGGER_EXECUTION_OVERHEAD": {
		{ID: "PGTriggerExecutionOverheadDescription", Other: "Trigger {{.Node}} accumulated about {{.TimeMS}} ms and {{.Calls}} calls in EXPLAIN ANALYZE."},
		{ID: "PGTriggerExecutionOverheadSummary", Other: "Review trigger work for this statement."},
		{ID: "PGTriggerExecutionOverheadReason", Other: "The auditor only consumes plan Trigger statistics and never executes trigger functions."},
	},
}

var catalogWarningMessages = map[string][3]*goi18n.Message{
	"DUPLICATE_INDEX": {
		{ID: "PGDuplicateIndexDescription", Other: "Indexes {{.Left}} and {{.Right}} on {{.Table}} have the same keys, INCLUDE, predicate, opclass, and uniqueness."},
		{ID: "PGDuplicateIndexSummary", Other: "Review whether both indexes are required for constraints or workloads."},
		{ID: "PGDuplicateIndexReason", Other: "Names alone are not compared. The auditor never drops an index."},
	},
	"INDEX_COUNT_EXCEEDS": {
		{ID: "PGIndexCountExceedsDescription", Other: "Relation {{.Table}} has {{.Count}} indexes, above the threshold {{.Maximum}}."},
		{ID: "PGIndexCountExceedsSummary", Other: "Review write amplification and storage cost of extra indexes."},
		{ID: "PGIndexCountExceedsReason", Other: "Constraint indexes and low-write tables need separate review. No index is dropped."},
	},
	"INDEX_KEY_COUNT_EXCEEDS": {
		{ID: "PGIndexKeyCountExceedsDescription", Other: "Index {{.Index}} on {{.Table}} has {{.Keys}} key columns and {{.Includes}} INCLUDE columns."},
		{ID: "PGIndexKeyCountExceedsSummary", Other: "Review index tuple width and whether INCLUDE columns belong in the key."},
		{ID: "PGIndexKeyCountExceedsReason", Other: "PostgreSQL hard limits still apply. No index is rewritten."},
	},
	"NULLABLE_UNIQUE_SEMANTICS": {
		{ID: "PGNullableUniqueSemanticsDescription", Other: "Unique index {{.Index}} on {{.Table}} allows multiple NULL values in {{.Column}}."},
		{ID: "PGNullableUniqueSemanticsSummary", Other: "Review whether business uniqueness requires NOT NULL or NULLS NOT DISTINCT."},
		{ID: "PGNullableUniqueSemanticsReason", Other: "PostgreSQL 15+ can use NULLS NOT DISTINCT. The auditor does not add NOT NULL."},
	},
	"REPLICA_IDENTITY_FULL_COST": {
		{ID: "PGReplicaIdentityFullCostDescription", Other: "Relation {{.Table}} uses REPLICA IDENTITY FULL with about {{.Rows}} estimated rows."},
		{ID: "PGReplicaIdentityFullCostSummary", Other: "Review WAL and lookup cost, or whether a unique replica identity is available."},
		{ID: "PGReplicaIdentityFullCostReason", Other: "FULL can be required when no suitable unique key exists. No replica identity is changed."},
	},
	"PARTITION_COUNT_EXCEEDS": {
		{ID: "PGPartitionCountExceedsDescription", Other: "Partitioned relation {{.Table}} has {{.Count}} inventoried leaf partitions, above {{.Maximum}}."},
		{ID: "PGPartitionCountExceedsSummary", Other: "Review planning time, pruning, and partition management cost."},
		{ID: "PGPartitionCountExceedsReason", Other: "The count is catalog inventory, not a version-independent hard limit."},
	},
	"DEFAULT_PARTITION_GROWTH": {
		{ID: "PGDefaultPartitionGrowthDescription", Other: "Default partition {{.Partition}} holds about {{.Rows}} rows of parent {{.Table}}."},
		{ID: "PGDefaultPartitionGrowthSummary", Other: "Review unexpected values landing in the default partition and later ATTACH cost."},
		{ID: "PGDefaultPartitionGrowthReason", Other: "A default partition is not itself an error."},
	},
	"IDENTITY_RANGE_TOO_SMALL": {
		{ID: "PGIdentityRangeTooSmallDescription", Other: "Identity/sequence-backed column {{.Column}} on {{.Table}} uses {{.Type}} while the relation is estimated at {{.Rows}} rows."},
		{ID: "PGIdentityRangeTooSmallSummary", Other: "Review remaining type capacity against growth."},
		{ID: "PGIdentityRangeTooSmallReason", Other: "This uses relation tuples as a capacity proxy when sequence last_value is unavailable. The type alone is not an error."},
	},
}

var identifierWarningMessages = map[string][3]*goi18n.Message{
	"QUOTED_MIXED_CASE_IDENTIFIER": {
		{ID: "PGQuotedMixedCaseIdentifierDescription", Other: "Quoted identifier {{.Name}} is permanently case-sensitive."},
		{ID: "PGQuotedMixedCaseIdentifierSummary", Other: "Review whether unquoted lowercase names would be clearer."},
		{ID: "PGQuotedMixedCaseIdentifierReason", Other: "PostgreSQL folds unquoted identifiers to lowercase. Public object names are not renamed."},
	},
	"IDENTIFIER_TOO_LONG": {
		{ID: "PGIdentifierTooLongDescription", Other: "Identifier {{.Name}} is {{.Bytes}} bytes, exceeding PostgreSQL's {{.Maximum}}-byte identifier limit."},
		{ID: "PGIdentifierTooLongSummary", Other: "Shorten the name to avoid truncation collisions."},
		{ID: "PGIdentifierTooLongReason", Other: "The default limit is 63 bytes unless the server reports another max_identifier_length."},
	},
	"TIME_WITH_TIME_ZONE": {
		{ID: "PGTimeWithTimeZoneDescription", Other: "This statement uses time with time zone (timetz)."},
		{ID: "PGTimeWithTimeZoneSummary", Other: "Review whether date plus time, or timestamptz, matches the business clock."},
		{ID: "PGTimeWithTimeZoneReason", Other: "PostgreSQL documents timetz as having limited usefulness. The type is not rewritten."},
	},
	"MONEY_TYPE": {
		{ID: "PGMoneyTypeDescription", Other: "This statement uses the locale-sensitive money type."},
		{ID: "PGMoneyTypeSummary", Other: "Review lc_monetary, precision, and whether numeric is required."},
		{ID: "PGMoneyTypeReason", Other: "money is not converted to numeric automatically."},
	},
}
