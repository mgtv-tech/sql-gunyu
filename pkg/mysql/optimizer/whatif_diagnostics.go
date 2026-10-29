package optimizer

import (
	"regexp"

	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
)

// What-if diagnostics stay English inside the cost model. These templates are
// the optimizer-owned localization contract for the same text.
var (
	OptWhatIfCardinalityHeuristic = &goi18n.Message{
		ID:    "OptWhatIfCardinalityHeuristic",
		Other: "cardinality confidence is based on table statistics and heuristic predicate estimates",
	}
	OptWhatIfTableCardinalityHeuristic = &goi18n.Message{
		ID:    "OptWhatIfTableCardinalityHeuristic",
		Other: "table {{.Table}} cardinality uses heuristic predicate estimates",
	}
	OptWhatIfNonEqualityJoinSelectivity = &goi18n.Message{
		ID:    "OptWhatIfNonEqualityJoinSelectivity",
		Other: "non-equality JOIN predicate {{.Predicate}} uses heuristic selectivity",
	}
	OptWhatIfPredicateDNFLimit = &goi18n.Message{
		ID:    "OptWhatIfPredicateDNFLimit",
		Other: "predicate DNF exceeded enumeration limits; predicate index paths were skipped conservatively",
	}
	OptWhatIfRecursiveCTENoBound = &goi18n.Message{
		ID:    "OptWhatIfRecursiveCTENoBound",
		Other: "recursive CTE has no statically provable termination bound; cost is capped at cte_max_recursion_depth={{.Depth}}",
	}
	OptWhatIfRecursiveCTECapped = &goi18n.Message{
		ID:    "OptWhatIfRecursiveCTECapped",
		Other: "estimated recursion exceeds cte_max_recursion_depth={{.Depth}} and was capped",
	}
	OptWhatIfRecursiveCTERowCap = &goi18n.Message{
		ID:    "OptWhatIfRecursiveCTERowCap",
		Other: "recursive CTE cardinality reached the safety cap of {{.Rows}} rows",
	}
	OptWhatIfRecursiveMemberHeuristic = &goi18n.Message{
		ID:    "OptWhatIfRecursiveMemberHeuristic",
		Other: "recursive member cardinality uses a heuristic growth estimate",
	}
	OptWhatIfRecursiveNonEqualityJoin = &goi18n.Message{
		ID:    "OptWhatIfRecursiveNonEqualityJoin",
		Other: "recursive non-equality JOIN predicate {{.Predicate}} uses heuristic selectivity",
	}
	OptWhatIfPartitionPruningHeuristic = &goi18n.Message{
		ID:    "OptWhatIfPartitionPruningHeuristic",
		Other: "partition pruning uses information_schema boundary and cardinality estimates",
	}
	OptWhatIfPartitionCardinalityEstimate = &goi18n.Message{
		ID:    "OptWhatIfPartitionCardinalityEstimate",
		Other: "partition cardinalities come from information_schema estimates",
	}
	OptWhatIfPartitionNativeSet = &goi18n.Message{
		ID:    "OptWhatIfPartitionNativeSet",
		Other: "partition pruning reuses the exact native EXPLAIN partition set",
	}
	OptWhatIfCartesianJoinHeuristic = &goi18n.Message{
		ID:    "OptWhatIfCartesianJoinHeuristic",
		Other: "cartesian JOIN cardinality uses heuristic estimate",
	}
	OptWhatIfNotInNullDiscard = &goi18n.Message{
		ID:    "OptWhatIfNotInNullDiscard",
		Other: "NOT IN subquery output is estimated to contain NULL; the model predicts that WHERE discards all UNKNOWN results",
	}
	OptWhatIfNotInNullable = &goi18n.Message{
		ID:    "OptWhatIfNotInNullable",
		Other: "NOT IN subquery output is nullable; result cardinality depends on whether the filtered subquery contains NULL",
	}
	OptWhatIfDMLWriteHeuristic = &goi18n.Message{
		ID:    "OptWhatIfDMLWriteHeuristic",
		Other: "DML write cost uses page, index-height, locking, and logging heuristics",
	}
	OptWhatIfMultiTableDMLRows = &goi18n.Message{
		ID:    "OptWhatIfMultiTableDMLRows",
		Other: "multi-table DML affected rows are estimated as distinct target rows bounded by join output",
	}
	OptWhatIfColumnStatsUnavailable = &goi18n.Message{
		ID:    "OptWhatIfColumnStatsUnavailable",
		Other: "statistics for {{.Table}}.{{.Column}} are unavailable",
	}
	OptWhatIfColumnNDVFallback = &goi18n.Message{
		ID:    "OptWhatIfColumnNDVFallback",
		Other: "NDV for {{.Table}}.{{.Column}} uses sqrt(rows) fallback",
	}
	OptWhatIfJoinNoParameterizedPath = &goi18n.Message{
		ID:    "OptWhatIfJoinNoParameterizedPath",
		Other: "JOIN inner table {{.Table}} has no parameterized index path",
	}
	OptWhatIfJoinNoEqualityLookup = &goi18n.Message{
		ID:    "OptWhatIfJoinNoEqualityLookup",
		Other: "JOIN inner table {{.Table}} has no equality predicate for parameterized lookup",
	}
	OptWhatIfBaselineWorseRetained = &goi18n.Message{
		ID:    "OptWhatIfBaselineWorseRetained",
		Other: "candidate search returned a plan worse than baseline; baseline plan was retained",
	}
	OptWhatIfEnumerationStopped = &goi18n.Message{
		ID:    "OptWhatIfEnumerationStopped",
		Other: "candidate enumeration stopped at {{.Limit}} physical designs",
	}
	OptWhatIfGreedySearch = &goi18n.Message{
		ID:    "OptWhatIfGreedySearch",
		Other: "candidate count exceeded exhaustive-search limit; marginal-gain greedy search was used",
	}
	OptWhatIfCandidateRelationSkipped = &goi18n.Message{
		ID:    "OptWhatIfCandidateRelationSkipped",
		Other: "candidate {{.Candidate}} skipped: relation {{.Database}}.{{.Table}} is unresolved or ambiguous",
	}
	OptWhatIfCandidateMetadataSkipped = &goi18n.Message{
		ID:    "OptWhatIfCandidateMetadataSkipped",
		Other: "candidate {{.Candidate}} skipped: metadata for table {{.Table}} is unavailable",
	}
	OptWhatIfCandidateHintSkipped = &goi18n.Message{
		ID:    "OptWhatIfCandidateHintSkipped",
		Other: "candidate {{.Candidate}} skipped: structured hint mutation is unavailable",
	}
	OptWhatIfCandidateSkipped = &goi18n.Message{
		ID:    "OptWhatIfCandidateSkipped",
		Other: "candidate {{.Candidate}} skipped: {{.Detail}}",
	}
	OptWhatIfNativeBaselineUnavailable = &goi18n.Message{
		ID:    "OptWhatIfNativeBaselineUnavailable",
		Other: "native MySQL baseline is unavailable; costs are reported in internal model units",
	}
	OptWhatIfJoinBaselineStructureUnavailable = &goi18n.Message{
		ID:    "OptWhatIfJoinBaselineStructureUnavailable",
		Other: "native EXPLAIN structure is unavailable for JOIN baseline validation; costs are reported in internal model units",
	}
	OptWhatIfBaselineAccessMethodDiffers = &goi18n.Message{
		ID:    "OptWhatIfBaselineAccessMethodDiffers",
		Other: "internal baseline access method {{.Internal}} differs from MySQL {{.MySQL}}",
	}
	OptWhatIfBaselineIndexDiffers = &goi18n.Message{
		ID:    "OptWhatIfBaselineIndexDiffers",
		Other: "internal baseline index {{.Internal}} differs from MySQL {{.MySQL}}",
	}
	OptWhatIfBaselineRowsDiffer = &goi18n.Message{
		ID:    "OptWhatIfBaselineRowsDiffer",
		Other: "internal baseline rows estimate {{.Internal}} differs materially from MySQL {{.MySQL}}",
	}
	OptWhatIfStructuredAccessesUnavailable = &goi18n.Message{
		ID:    "OptWhatIfStructuredAccessesUnavailable",
		Other: "structured baseline table accesses are unavailable",
	}
	OptWhatIfBaselineAccessCountDiffers = &goi18n.Message{
		ID:    "OptWhatIfBaselineAccessCountDiffers",
		Other: "internal baseline has {{.Internal}} table accesses while MySQL has {{.MySQL}}",
	}
	OptWhatIfBaselineJoinOrderDiffers = &goi18n.Message{
		ID:    "OptWhatIfBaselineJoinOrderDiffers",
		Other: "baseline join order differs at position {{.Position}}: internal={{.Internal}} MySQL={{.MySQL}}",
	}
	OptWhatIfBaselineTableAccessDiffers = &goi18n.Message{
		ID:    "OptWhatIfBaselineTableAccessDiffers",
		Other: "baseline access method differs for table {{.Table}}: internal={{.Internal}} MySQL={{.MySQL}}",
	}
	OptWhatIfBaselineTableIndexDiffers = &goi18n.Message{
		ID:    "OptWhatIfBaselineTableIndexDiffers",
		Other: "baseline index differs for table {{.Table}}: internal={{.Internal}} MySQL={{.MySQL}}",
	}
	OptWhatIfBaselineTableRowsDiffer = &goi18n.Message{
		ID:    "OptWhatIfBaselineTableRowsDiffer",
		Other: "baseline rows estimate differs for table {{.Table}}: internal={{.Internal}} MySQL={{.MySQL}}",
	}
	OptWhatIfBaselineJoinAlgorithmsDiffer = &goi18n.Message{
		ID:    "OptWhatIfBaselineJoinAlgorithmsDiffer",
		Other: "baseline JOIN algorithms differ: internal={{.Internal}} MySQL={{.MySQL}}",
	}
	OptWhatIfExtendedAccessUnmatched = &goi18n.Message{
		ID:    "OptWhatIfExtendedAccessUnmatched",
		Other: "extended baseline access could not be matched: table={{.Table}} method={{.Method}} indexes={{.Indexes}}",
	}
	OptWhatIfExtendedRowsDiffer = &goi18n.Message{
		ID:    "OptWhatIfExtendedRowsDiffer",
		Other: "extended baseline rows differ for table {{.Table}}: internal={{.Internal}} MySQL={{.MySQL}}",
	}
	OptWhatIfBaselineOperatorMissing = &goi18n.Message{
		ID:    "OptWhatIfBaselineOperatorMissing",
		Other: "internal baseline contains {{.Operator}} but native EXPLAIN does not",
	}
	OptWhatIfBaselineUpdateShape = &goi18n.Message{
		ID:    "OptWhatIfBaselineUpdateShape",
		Other: "native statement is UPDATE but internal baseline root differs",
	}
	OptWhatIfBaselineDeleteShape = &goi18n.Message{
		ID:    "OptWhatIfBaselineDeleteShape",
		Other: "native statement is DELETE but internal baseline root differs",
	}
	OptWhatIfBaselineInsertShape = &goi18n.Message{
		ID:    "OptWhatIfBaselineInsertShape",
		Other: "native statement is INSERT/REPLACE but internal baseline root differs",
	}
	OptWhatIfUnsupportedInnerJoinEmpty = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedInnerJoinEmpty",
		Other: "INNER JOIN graph is empty",
	}
	OptWhatIfUnsupportedEstimateTable = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedEstimateTable",
		Other: "could not estimate table {{.Table}}",
	}
	OptWhatIfUnsupportedInnerJoinPlan = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedInnerJoinPlan",
		Other: "no connected INNER JOIN plan could be constructed",
	}
	OptWhatIfUnsupportedCTEDefinition = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedCTEDefinition",
		Other: "CTE definition is unavailable",
	}
	OptWhatIfUnsupportedCTEOptimize = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedCTEOptimize",
		Other: "CTE {{.Name}} definition could not be optimized",
	}
	OptWhatIfUnsupportedRecursiveCTE = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedRecursiveCTE",
		Other: "recursive CTE definition is unavailable",
	}
	OptWhatIfUnsupportedRecursiveAnchor = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedRecursiveAnchor",
		Other: "recursive CTE anchor member {{.Member}} could not be optimized",
	}
	OptWhatIfUnsupportedRecursiveMember = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedRecursiveMember",
		Other: "recursive CTE member {{.Member}} could not be optimized",
	}
	OptWhatIfUnsupportedDMLPlan = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedDMLPlan",
		Other: "DML logical plan is incomplete",
	}
	OptWhatIfUnsupportedDMLRead = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedDMLRead",
		Other: "DML read plan is unavailable",
	}
	OptWhatIfUnsupportedDMLStats = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedDMLStats",
		Other: "target table statistics are unavailable for {{.Table}}",
	}
	OptWhatIfUnsupportedSetBranches = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedSetBranches",
		Other: "set operation branches are incomplete",
	}
	OptWhatIfUnsupportedSetBranch = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedSetBranch",
		Other: "set operation branch {{.Branch}} could not be optimized",
	}
	OptWhatIfUnsupportedDerived = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedDerived",
		Other: "derived relation is unavailable",
	}
	OptWhatIfUnsupportedDerivedOptimize = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedDerivedOptimize",
		Other: "derived relation could not be optimized",
	}
	OptWhatIfUnsupportedTableStats = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedTableStats",
		Other: "table statistics are unavailable",
	}
	OptWhatIfUnsupportedAccessPath = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedAccessPath",
		Other: "cost model could not enumerate an access path",
	}
	OptWhatIfUnsupportedTablePlan = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedTablePlan",
		Other: "cost model could not build a complete table plan",
	}
	OptWhatIfUnsupportedOuterJoin = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedOuterJoin",
		Other: "OUTER JOIN structure is incomplete",
	}
	OptWhatIfUnsupportedOuterJoinTree = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedOuterJoinTree",
		Other: "OUTER JOIN tree could not be planned",
	}
	OptWhatIfUnsupportedOuterJoinStats = &goi18n.Message{
		ID:    "OptWhatIfUnsupportedOuterJoinStats",
		Other: "OUTER JOIN relation statistics are unavailable",
	}
	OptWhatIfPartitionAbsent = &goi18n.Message{
		ID:    "OptWhatIfPartitionAbsent",
		Other: "partition {{.Partition}} is absent from metadata",
	}
	OptWhatIfPartitionMetadataRequired = &goi18n.Message{
		ID:    "OptWhatIfPartitionMetadataRequired",
		Other: "explicit partition selection requires partition metadata",
	}
	OptWhatIfPartitionNoneSelected = &goi18n.Message{
		ID:    "OptWhatIfPartitionNoneSelected",
		Other: "partition pruning selected no known partition",
	}
	OptWhatIfPartitionRowsUnavailable = &goi18n.Message{
		ID:    "OptWhatIfPartitionRowsUnavailable",
		Other: "partition row estimates are unavailable",
	}
	OptWhatIfCartesianJoinUnsupported = &goi18n.Message{
		ID:    "OptWhatIfCartesianJoinUnsupported",
		Other: "cartesian JOIN without an ON predicate is not supported",
	}
	OptWhatIfDisconnectedJoinUnsupported = &goi18n.Message{
		ID:    "OptWhatIfDisconnectedJoinUnsupported",
		Other: "disconnected JOIN graph and cartesian products are not supported",
	}
	OptWhatIfNoJoinPredicates = &goi18n.Message{
		ID:    "OptWhatIfNoJoinPredicates",
		Other: "INNER JOIN graph has no supported join predicates",
	}
	OptWhatIfDerivedNotSupported = &goi18n.Message{
		ID:    "OptWhatIfDerivedNotSupported",
		Other: "derived tables, set operations, and recursive queries are not supported yet",
	}
	OptWhatIfStatementUnsupported = &goi18n.Message{
		ID:    "OptWhatIfStatementUnsupported",
		Other: "statement type {{.Type}} is not supported by the internal what-if model",
	}
	OptWhatIfConnectedStatementUnsupported = &goi18n.Message{
		ID:    "OptWhatIfConnectedStatementUnsupported",
		Other: "statement type {{.Type}} does not support connected whole-query what-if analysis",
	}
	OptWhatIfJoinRelationCount = &goi18n.Message{
		ID:    "OptWhatIfJoinRelationCount",
		Other: "INNER JOIN phase supports two to five physical/CTE relations, got {{.Count}}",
	}
	OptWhatIfInnerHashWork = &goi18n.Message{
		ID:    "OptWhatIfInnerHashWork",
		Other: "inner equijoin hash work assumes memory residency; hash coefficients, collisions and spill are not calibrated to runtime",
	}
	OptWhatIfWholeQueryCoefficients = &goi18n.Message{
		ID:    "OptWhatIfWholeQueryCoefficients",
		Other: "whole-query work uses existing operator coefficients; added materialization, deduplication and aggregation work is not calibrated to wall time",
	}
	OptWhatIfMarginalSelectivity = &goi18n.Message{
		ID:    "OptWhatIfMarginalSelectivity",
		Other: "selectivity uses available marginal statistics; uniformity, predicate independence, range and overlap fallbacks do not represent observed joint statistics",
	}
	OptWhatIfDerivedMaterialization = &goi18n.Message{
		ID:    "OptWhatIfDerivedMaterialization",
		Other: "derived materialization assumes memory residency; spill and row-width costs are not calibrated",
	}
	OptWhatIfHavingCardinality = &goi18n.Message{
		ID:    "OptWhatIfHavingCardinality",
		Other: "whole-query work does not yet model HAVING cardinality",
	}
	OptWhatIfAggregateOrderAlias = &goi18n.Message{
		ID:    "OptWhatIfAggregateOrderAlias",
		Other: "whole-query work requires aggregate ORDER BY to reference a projected alias",
	}
	OptWhatIfAggregateProjection = &goi18n.Message{
		ID:    "OptWhatIfAggregateProjection",
		Other: "whole-query work currently requires direct aggregate projections",
	}
	OptWhatIfDistinctAggregate = &goi18n.Message{
		ID:    "OptWhatIfDistinctAggregate",
		Other: "whole-query work does not yet model DISTINCT aggregate state",
	}
	OptWhatIfAggregateFunction = &goi18n.Message{
		ID:    "OptWhatIfAggregateFunction",
		Other: "whole-query work does not yet model this aggregate function",
	}
	OptWhatIfRepeatedDerivedJoin = &goi18n.Message{
		ID:    "OptWhatIfRepeatedDerivedJoin",
		Other: "whole-query work does not yet model repeated derived JOIN materialization",
	}
	OptWhatIfDiagnosticLiteral = &goi18n.Message{
		ID:    "OptWhatIfDiagnosticLiteral",
		Other: "{{.Detail}}",
	}
)

type whatIfDiagnosticPattern struct {
	matches func(string) (map[string]any, bool)
	message *goi18n.Message
}

func exactWhatIfDiagnostic(text string) func(string) (map[string]any, bool) {
	return func(got string) (map[string]any, bool) {
		return nil, got == text
	}
}

func captureWhatIfDiagnostic(pattern string, names ...string) func(string) (map[string]any, bool) {
	expression := regexp.MustCompile(pattern)
	return func(got string) (map[string]any, bool) {
		match := expression.FindStringSubmatch(got)
		if match == nil {
			return nil, false
		}
		if len(names) == 0 {
			return nil, true
		}
		args := make(map[string]any, len(names))
		for i, name := range names {
			args[name] = match[i+1]
		}
		return args, true
	}
}

// Specific patterns stay ahead of the generic candidate-skip and literal
// fallbacks. The English text remains the cost-model contract.
var whatIfDiagnosticPatterns = []whatIfDiagnosticPattern{
	{exactWhatIfDiagnostic(OptWhatIfCardinalityHeuristic.Other), OptWhatIfCardinalityHeuristic},
	{captureWhatIfDiagnostic(`^table (.+) cardinality uses heuristic predicate estimates$`, "Table"), OptWhatIfTableCardinalityHeuristic},
	{captureWhatIfDiagnostic(`^non-equality JOIN predicate (.+) uses heuristic selectivity$`, "Predicate"), OptWhatIfNonEqualityJoinSelectivity},
	{exactWhatIfDiagnostic(OptWhatIfPredicateDNFLimit.Other), OptWhatIfPredicateDNFLimit},
	{captureWhatIfDiagnostic(`^recursive CTE has no statically provable termination bound; cost is capped at cte_max_recursion_depth=(\d+)$`, "Depth"), OptWhatIfRecursiveCTENoBound},
	{captureWhatIfDiagnostic(`^estimated recursion exceeds cte_max_recursion_depth=(\d+) and was capped$`, "Depth"), OptWhatIfRecursiveCTECapped},
	{captureWhatIfDiagnostic(`^recursive CTE cardinality reached the safety cap of (\d+) rows$`, "Rows"), OptWhatIfRecursiveCTERowCap},
	{exactWhatIfDiagnostic(OptWhatIfRecursiveMemberHeuristic.Other), OptWhatIfRecursiveMemberHeuristic},
	{captureWhatIfDiagnostic(`^recursive non-equality JOIN predicate (.+) uses heuristic selectivity$`, "Predicate"), OptWhatIfRecursiveNonEqualityJoin},
	{exactWhatIfDiagnostic(OptWhatIfPartitionPruningHeuristic.Other), OptWhatIfPartitionPruningHeuristic},
	{exactWhatIfDiagnostic(OptWhatIfPartitionCardinalityEstimate.Other), OptWhatIfPartitionCardinalityEstimate},
	{exactWhatIfDiagnostic(OptWhatIfPartitionNativeSet.Other), OptWhatIfPartitionNativeSet},
	{exactWhatIfDiagnostic(OptWhatIfCartesianJoinHeuristic.Other), OptWhatIfCartesianJoinHeuristic},
	{exactWhatIfDiagnostic(OptWhatIfNotInNullDiscard.Other), OptWhatIfNotInNullDiscard},
	{exactWhatIfDiagnostic(OptWhatIfNotInNullable.Other), OptWhatIfNotInNullable},
	{exactWhatIfDiagnostic(OptWhatIfDMLWriteHeuristic.Other), OptWhatIfDMLWriteHeuristic},
	{exactWhatIfDiagnostic(OptWhatIfMultiTableDMLRows.Other), OptWhatIfMultiTableDMLRows},
	{captureWhatIfDiagnostic(`^statistics for ([^.]+)\.([^.]+) are unavailable$`, "Table", "Column"), OptWhatIfColumnStatsUnavailable},
	{captureWhatIfDiagnostic(`^NDV for ([^.]+)\.([^.]+) uses sqrt\(rows\) fallback$`, "Table", "Column"), OptWhatIfColumnNDVFallback},
	{captureWhatIfDiagnostic(`^JOIN inner table (.+) has no parameterized index path$`, "Table"), OptWhatIfJoinNoParameterizedPath},
	{captureWhatIfDiagnostic(`^JOIN inner table (.+) has no equality predicate for parameterized lookup$`, "Table"), OptWhatIfJoinNoEqualityLookup},
	{exactWhatIfDiagnostic(OptWhatIfBaselineWorseRetained.Other), OptWhatIfBaselineWorseRetained},
	{captureWhatIfDiagnostic(`^candidate enumeration stopped at (\d+) physical designs$`, "Limit"), OptWhatIfEnumerationStopped},
	{exactWhatIfDiagnostic(OptWhatIfGreedySearch.Other), OptWhatIfGreedySearch},
	{captureWhatIfDiagnostic(`^candidate (\S+) skipped: relation ([^.]*)\.(.+) is unresolved or ambiguous$`, "Candidate", "Database", "Table"), OptWhatIfCandidateRelationSkipped},
	{captureWhatIfDiagnostic(`^candidate (\S+) skipped: metadata for table (.+) is unavailable$`, "Candidate", "Table"), OptWhatIfCandidateMetadataSkipped},
	{captureWhatIfDiagnostic(`^candidate (\S+) skipped: structured hint mutation is unavailable$`, "Candidate"), OptWhatIfCandidateHintSkipped},
	{captureWhatIfDiagnostic(`^candidate (\S+) skipped: (.+)$`, "Candidate", "Detail"), OptWhatIfCandidateSkipped},
	{exactWhatIfDiagnostic(OptWhatIfNativeBaselineUnavailable.Other), OptWhatIfNativeBaselineUnavailable},
	{exactWhatIfDiagnostic(OptWhatIfJoinBaselineStructureUnavailable.Other), OptWhatIfJoinBaselineStructureUnavailable},
	{captureWhatIfDiagnostic(`^internal baseline access method (.+) differs from MySQL (.+)$`, "Internal", "MySQL"), OptWhatIfBaselineAccessMethodDiffers},
	{captureWhatIfDiagnostic(`^internal baseline index (.+) differs from MySQL (.+)$`, "Internal", "MySQL"), OptWhatIfBaselineIndexDiffers},
	{captureWhatIfDiagnostic(`^internal baseline rows estimate (\d+) differs materially from MySQL (\d+)$`, "Internal", "MySQL"), OptWhatIfBaselineRowsDiffer},
	{exactWhatIfDiagnostic(OptWhatIfStructuredAccessesUnavailable.Other), OptWhatIfStructuredAccessesUnavailable},
	{captureWhatIfDiagnostic(`^internal baseline has (\d+) table accesses while MySQL has (\d+)$`, "Internal", "MySQL"), OptWhatIfBaselineAccessCountDiffers},
	{captureWhatIfDiagnostic(`^baseline join order differs at position (\d+): internal=(.+) MySQL=(.+)$`, "Position", "Internal", "MySQL"), OptWhatIfBaselineJoinOrderDiffers},
	{captureWhatIfDiagnostic(`^baseline access method differs for table (.+): internal=(.+) MySQL=(.+)$`, "Table", "Internal", "MySQL"), OptWhatIfBaselineTableAccessDiffers},
	{captureWhatIfDiagnostic(`^baseline index differs for table (.+): internal=(.+) MySQL=(.+)$`, "Table", "Internal", "MySQL"), OptWhatIfBaselineTableIndexDiffers},
	{captureWhatIfDiagnostic(`^baseline rows estimate differs for table (.+): internal=(\d+) MySQL=(\d+)$`, "Table", "Internal", "MySQL"), OptWhatIfBaselineTableRowsDiffer},
	{captureWhatIfDiagnostic(`^baseline JOIN algorithms differ: internal=(.+) MySQL=(.+)$`, "Internal", "MySQL"), OptWhatIfBaselineJoinAlgorithmsDiffer},
	{captureWhatIfDiagnostic(`^extended baseline access could not be matched: table=(.+) method=(.+) indexes=(.+)$`, "Table", "Method", "Indexes"), OptWhatIfExtendedAccessUnmatched},
	{captureWhatIfDiagnostic(`^extended baseline rows differ for table (.+): internal=(\d+) MySQL=(\d+)$`, "Table", "Internal", "MySQL"), OptWhatIfExtendedRowsDiffer},
	{captureWhatIfDiagnostic(`^internal baseline contains (.+) but native EXPLAIN does not$`, "Operator"), OptWhatIfBaselineOperatorMissing},
	{exactWhatIfDiagnostic(OptWhatIfBaselineUpdateShape.Other), OptWhatIfBaselineUpdateShape},
	{exactWhatIfDiagnostic(OptWhatIfBaselineDeleteShape.Other), OptWhatIfBaselineDeleteShape},
	{exactWhatIfDiagnostic(OptWhatIfBaselineInsertShape.Other), OptWhatIfBaselineInsertShape},
	{exactWhatIfDiagnostic(OptWhatIfUnsupportedInnerJoinEmpty.Other), OptWhatIfUnsupportedInnerJoinEmpty},
	{captureWhatIfDiagnostic(`^could not estimate table (.+)$`, "Table"), OptWhatIfUnsupportedEstimateTable},
	{exactWhatIfDiagnostic(OptWhatIfUnsupportedInnerJoinPlan.Other), OptWhatIfUnsupportedInnerJoinPlan},
	{exactWhatIfDiagnostic(OptWhatIfUnsupportedCTEDefinition.Other), OptWhatIfUnsupportedCTEDefinition},
	{captureWhatIfDiagnostic(`^CTE (.+) definition could not be optimized$`, "Name"), OptWhatIfUnsupportedCTEOptimize},
	{exactWhatIfDiagnostic(OptWhatIfUnsupportedRecursiveCTE.Other), OptWhatIfUnsupportedRecursiveCTE},
	{captureWhatIfDiagnostic(`^recursive CTE anchor member (\d+) could not be optimized$`, "Member"), OptWhatIfUnsupportedRecursiveAnchor},
	{captureWhatIfDiagnostic(`^recursive CTE member (\d+) could not be optimized$`, "Member"), OptWhatIfUnsupportedRecursiveMember},
	{exactWhatIfDiagnostic(OptWhatIfUnsupportedDMLPlan.Other), OptWhatIfUnsupportedDMLPlan},
	{exactWhatIfDiagnostic(OptWhatIfUnsupportedDMLRead.Other), OptWhatIfUnsupportedDMLRead},
	{captureWhatIfDiagnostic(`^target table statistics are unavailable for (.+)$`, "Table"), OptWhatIfUnsupportedDMLStats},
	{exactWhatIfDiagnostic(OptWhatIfUnsupportedSetBranches.Other), OptWhatIfUnsupportedSetBranches},
	{captureWhatIfDiagnostic(`^set operation branch (\d+) could not be optimized$`, "Branch"), OptWhatIfUnsupportedSetBranch},
	{exactWhatIfDiagnostic(OptWhatIfUnsupportedDerived.Other), OptWhatIfUnsupportedDerived},
	{exactWhatIfDiagnostic(OptWhatIfUnsupportedDerivedOptimize.Other), OptWhatIfUnsupportedDerivedOptimize},
	{exactWhatIfDiagnostic(OptWhatIfUnsupportedTableStats.Other), OptWhatIfUnsupportedTableStats},
	{exactWhatIfDiagnostic(OptWhatIfUnsupportedAccessPath.Other), OptWhatIfUnsupportedAccessPath},
	{exactWhatIfDiagnostic(OptWhatIfUnsupportedTablePlan.Other), OptWhatIfUnsupportedTablePlan},
	{exactWhatIfDiagnostic(OptWhatIfUnsupportedOuterJoin.Other), OptWhatIfUnsupportedOuterJoin},
	{exactWhatIfDiagnostic(OptWhatIfUnsupportedOuterJoinTree.Other), OptWhatIfUnsupportedOuterJoinTree},
	{exactWhatIfDiagnostic(OptWhatIfUnsupportedOuterJoinStats.Other), OptWhatIfUnsupportedOuterJoinStats},
	{captureWhatIfDiagnostic(`^partition (.+) is absent from metadata$`, "Partition"), OptWhatIfPartitionAbsent},
	{exactWhatIfDiagnostic(OptWhatIfPartitionMetadataRequired.Other), OptWhatIfPartitionMetadataRequired},
	{exactWhatIfDiagnostic(OptWhatIfPartitionNoneSelected.Other), OptWhatIfPartitionNoneSelected},
	{exactWhatIfDiagnostic(OptWhatIfPartitionRowsUnavailable.Other), OptWhatIfPartitionRowsUnavailable},
	{exactWhatIfDiagnostic(OptWhatIfCartesianJoinUnsupported.Other), OptWhatIfCartesianJoinUnsupported},
	{exactWhatIfDiagnostic(OptWhatIfDisconnectedJoinUnsupported.Other), OptWhatIfDisconnectedJoinUnsupported},
	{exactWhatIfDiagnostic(OptWhatIfNoJoinPredicates.Other), OptWhatIfNoJoinPredicates},
	{exactWhatIfDiagnostic(OptWhatIfDerivedNotSupported.Other), OptWhatIfDerivedNotSupported},
	{captureWhatIfDiagnostic(`^statement type (.+) is not supported by the internal what-if model$`, "Type"), OptWhatIfStatementUnsupported},
	{captureWhatIfDiagnostic(`^statement type (.+) does not support connected whole-query what-if analysis$`, "Type"), OptWhatIfConnectedStatementUnsupported},
	{captureWhatIfDiagnostic(`^INNER JOIN phase supports two to five physical/CTE relations, got (\d+)$`, "Count"), OptWhatIfJoinRelationCount},
	{exactWhatIfDiagnostic(OptWhatIfInnerHashWork.Other), OptWhatIfInnerHashWork},
	{exactWhatIfDiagnostic(OptWhatIfWholeQueryCoefficients.Other), OptWhatIfWholeQueryCoefficients},
	{exactWhatIfDiagnostic(OptWhatIfMarginalSelectivity.Other), OptWhatIfMarginalSelectivity},
	{exactWhatIfDiagnostic(OptWhatIfDerivedMaterialization.Other), OptWhatIfDerivedMaterialization},
	{exactWhatIfDiagnostic(OptWhatIfHavingCardinality.Other), OptWhatIfHavingCardinality},
	{exactWhatIfDiagnostic(OptWhatIfAggregateOrderAlias.Other), OptWhatIfAggregateOrderAlias},
	{exactWhatIfDiagnostic(OptWhatIfAggregateProjection.Other), OptWhatIfAggregateProjection},
	{exactWhatIfDiagnostic(OptWhatIfDistinctAggregate.Other), OptWhatIfDistinctAggregate},
	{exactWhatIfDiagnostic(OptWhatIfAggregateFunction.Other), OptWhatIfAggregateFunction},
	{exactWhatIfDiagnostic(OptWhatIfRepeatedDerivedJoin.Other), OptWhatIfRepeatedDerivedJoin},
}

func whatIfDiagnosticRef(text string) *MessageRef {
	for _, pattern := range whatIfDiagnosticPatterns {
		args, ok := pattern.matches(text)
		if !ok {
			continue
		}
		return NewMessageRef(pattern.message, args)
	}
	return NewMessageRef(OptWhatIfDiagnosticLiteral, map[string]any{"Detail": text})
}

func whatIfDiagnosticRefs(texts []string) []*MessageRef {
	if len(texts) == 0 {
		return nil
	}
	refs := make([]*MessageRef, 0, len(texts))
	for _, text := range texts {
		refs = append(refs, whatIfDiagnosticRef(text))
	}
	return refs
}

func attachWhatIfDiagnosticRefs(ctx *AnalyzeContext, evaluation *WhatIfEvaluation) {
	if evaluation == nil {
		return
	}
	evaluation.WarningRefs = whatIfDiagnosticRefs(evaluation.Warnings)
	evaluation.UnsupportedRefs = whatIfDiagnosticRefs(evaluation.Unsupported)
	lang := "en"
	var catalog *sqli18n.Catalog
	if ctx != nil {
		if ctx.Language != "" {
			lang = ctx.Language
		}
		catalog = ctx.Catalog
	}
	evaluation.Warnings = renderDiagnosticTexts(catalog, lang, evaluation.Warnings, evaluation.WarningRefs)
	evaluation.Unsupported = renderDiagnosticTexts(catalog, lang, evaluation.Unsupported, evaluation.UnsupportedRefs)
}

func renderDiagnosticTexts(catalog *sqli18n.Catalog, lang string, texts []string, refs []*MessageRef) []string {
	if len(texts) == 0 || len(refs) == 0 {
		return texts
	}
	rendered := append([]string(nil), texts...)
	limit := len(rendered)
	if len(refs) < limit {
		limit = len(refs)
	}
	for i := 0; i < limit; i++ {
		if text := RenderMessage(catalog, lang, refs[i]); text != "" {
			rendered[i] = text
		}
	}
	return rendered
}
