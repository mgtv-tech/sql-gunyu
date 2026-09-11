package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	inefficientIndexFilterRuntimeMessage = &goi18n.Message{
		ID:    "PGInefficientIndexFilterDescription",
		Other: "{{.Node}} at plan node {{.Path}} removed approximately {{.Removed}} rows by residual filtering across {{.Loops}} actual loops, at least 90% of observed output plus filtered rows. Review the access conditions and residual predicate; this does not establish table-relative index selectivity or a safe index definition.",
	}
	lossyBitmapRecheckRuntimeMessage = &goi18n.Message{
		ID:    "PGLossyBitmapRecheckDescription",
		Other: "{{.Node}} at plan node {{.Path}} reported lossy heap blocks and removed approximately {{.Rechecked}} rows by index recheck across {{.Loops}} actual loops. Review bitmap precision, predicates, and memory pressure; recheck removals are not necessarily all caused by lossy pages.",
	}
	sortDiskSpillRuntimeMessage = &goi18n.Message{
		ID:    "PGSortDiskSpillDescription",
		Other: "Sort at plan node {{.Path}} reported an external sort method or positive disk sort space during execution. Review sort input, row width, and memory limits; increasing work_mem is not automatically safe under concurrent load.",
	}
	hashBatchSpillRuntimeMessage = &goi18n.Message{
		ID:    "PGHashBatchSpillDescription",
		Other: "{{.Node}} at plan node {{.Path}} reported multiple runtime hash batches or positive hash-aggregate disk usage. Review hash input, row width, and memory pressure; batching does not by itself quantify elapsed-time impact.",
	}
	cardinalityMisestimateRuntimeMessage = &goi18n.Message{
		ID:    "PGCardinalityMisestimateDescription",
		Other: "{{.Node}} at plan node {{.Path}} estimated {{.EstimatedRows}} rows per execution but reported approximately {{.Rows}} actual rows per loop across {{.Loops}} loops. The per-loop discrepancy meets the 10x ratio and 1000-row gap thresholds (ratio denominator floored at one). Review statistics and predicate assumptions; this observation alone does not identify the cause.",
	}
	nestedLoopRepeatedScanRuntimeMessage = &goi18n.Message{
		ID:    "PGNestedLoopRepeatedScanDescription",
		Other: "{{.Node}} at plan node {{.Path}}, beneath a Nested Loop inner branch, executed {{.Loops}} actual loops with at least 1000 observed rows examined per loop. Review repeated scan work and access paths; actual loops prove repetition, not subquery correlation or the safety of a join rewrite.",
	}
	subplanHighLoopsRuntimeMessage = &goi18n.Message{
		ID:    "PGSubplanHighLoopsDescription",
		Other: "The subplan at plan node {{.Path}} executed {{.Loops}} actual loops with approximately {{.TimeMS}} ms cumulative inclusive node time (per-loop time multiplied by loops). This is repeated execution, not proof of correlation, and the cumulative value is not whole-query wall-clock time. Review the repeated work before considering any semantics-preserving rewrite.",
	}
)
