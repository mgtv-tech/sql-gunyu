package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var queryDMLMessages = map[string][3]*goi18n.Message{
	"WINDOW_ORDER_REQUIRED": {
		{ID: "PGWindowOrderRequiredDescription", Other: "Window function {{.Function}} has no window ORDER BY, so its result can change with the plan."},
		{ID: "PGWindowOrderRequiredSummary", Other: "Add an explicit window ORDER BY that matches the intended ranking or offset semantics."},
		{ID: "PGWindowOrderRequiredReason", Other: "The auditor cannot infer a business ordering key and does not emit a rewrite."},
	},
	"WINDOW_FRAME_SURPRISE": {
		{ID: "PGWindowFrameSurpriseDescription", Other: "Window function {{.Function}} uses the default frame, which ends at the current peer group rather than the whole partition."},
		{ID: "PGWindowFrameSurpriseSummary", Other: "Specify an explicit frame after confirming peer and NULL semantics."},
		{ID: "PGWindowFrameSurpriseReason", Other: "Changing the frame can change which rows last_value and nth_value return, so no automatic frame is generated."},
	},
	"WINDOW_PARTITION_TOO_LARGE": {
		{ID: "PGWindowPartitionTooLargeDescription", Other: "WindowAgg input is estimated at {{.Rows}} rows, so each window partition may be large."},
		{ID: "PGWindowPartitionTooLargeSummary", Other: "Review PARTITION BY cardinality and whether the window must consume this much input."},
		{ID: "PGWindowPartitionTooLargeReason", Other: "Missing PARTITION BY is not itself an error. The estimate is WindowAgg input cardinality, not runtime spill or elapsed time."},
	},
	"LATERAL_HIGH_FREQUENCY": {
		{ID: "PGLateralHighFrequencyDescription", Other: "A LATERAL subquery or function is planned as a Nested Loop whose outer input is estimated at {{.Rows}} rows."},
		{ID: "PGLateralHighFrequencySummary", Other: "Review whether the LATERAL work is parameterized, decorrelated, or executed per outer row."},
		{ID: "PGLateralHighFrequencyReason", Other: "An estimated Nested Loop does not prove the planner cannot decorrelate the LATERAL. No rewrite is generated."},
	},
	"DATA_MODIFYING_CTE": {
		{ID: "PGDataModifyingCTEDescription", Other: "WITH clause {{.Name}} contains {{.Operation}} and runs once against the same snapshot as the main statement."},
		{ID: "PGDataModifyingCTESummary", Other: "Review RETURNING, target overlap, and whether the write should remain in the same statement."},
		{ID: "PGDataModifyingCTEReason", Other: "Data-modifying CTEs execute even when unused as sources. Splitting them can change snapshot, lock, and failure semantics, so no rewrite is generated."},
	},
	"REUSED_MATERIALIZED_CTE": {
		{ID: "PGReusedMaterializedCTEDescription", Other: "MATERIALIZED CTE {{.Name}} is referenced more than once and a CTE Scan still applies a Filter."},
		{ID: "PGReusedMaterializedCTESummary", Other: "Review whether the filter belongs inside the CTE or whether materialization is still useful."},
		{ID: "PGReusedMaterializedCTEReason", Other: "NOT MATERIALIZED can recompute expensive or volatile work. The auditor does not remove MATERIALIZED automatically."},
	},
	"NOT_MATERIALIZED_RECOMPUTATION": {
		{ID: "PGNotMaterializedRecomputationDescription", Other: "NOT MATERIALIZED CTE {{.Name}} is referenced more than once and the plan repeats CTE Scan work."},
		{ID: "PGNotMaterializedRecomputationSummary", Other: "Review whether materializing the CTE would avoid repeated work without blocking needed predicate pushdown."},
		{ID: "PGNotMaterializedRecomputationReason", Other: "Repeated CTE Scan nodes are required before this diagnostic fires. MATERIALIZED can also prevent pushdown, so no rewrite is generated."},
	},
	"VOLATILE_FUNCTION_FILTER": {
		{ID: "PGVolatileFunctionFilterDescription", Other: "Filter clause {{.Clause}} calls VOLATILE function {{.Function}}, which PostgreSQL will not cache or fold."},
		{ID: "PGVolatileFunctionFilterSummary", Other: "Review whether the function must be VOLATILE in this predicate or join qualification."},
		{ID: "PGVolatileFunctionFilterReason", Other: "STABLE functions are not reported. Unknown or shadowable functions are ignored without catalog proof, and no rewrite is generated."},
	},
	"CTID_REFERENCE": {
		{ID: "PGCTIDReferenceDescription", Other: "This statement uses ctid as if it were a durable row identity."},
		{ID: "PGCTIDReferenceSummary", Other: "Use a primary key or another durable unique key unless this is a controlled batch that accepts ctid changes."},
		{ID: "PGCTIDReferenceReason", Other: "UPDATE, VACUUM FULL, and similar operations can change ctid. The auditor does not rewrite ctid predicates to a primary key."},
	},
	"INSERT_SELECT_ROWS_EXCEEDS": {
		{ID: "PGInsertSelectRowsExceedsDescription", Other: "INSERT SELECT is estimated to write {{.Rows}} rows, which exceeds the threshold {{.Maximum}}."},
		{ID: "PGInsertSelectRowsExceedsSummary", Other: "Review WAL volume, triggers, constraints, and transaction size before running this INSERT."},
		{ID: "PGInsertSelectRowsExceedsReason", Other: "The figure is a native EXPLAIN estimate, not an executed row count. The analyzer does not run INSERT."},
	},
	"UPDATE_KEY_COLUMN": {
		{ID: "PGUpdateKeyColumnDescription", Other: "UPDATE assigns {{.Column}}, which is a key of index {{.Index}}."},
		{ID: "PGUpdateKeyColumnSummary", Other: "Review HOT eligibility, foreign-key actions, and replica identity impact."},
		{ID: "PGUpdateKeyColumnReason", Other: "Updating an index key can prevent HOT updates and enlarge write and lock work. This is not proof of deadlock, and no rewrite is generated."},
	},
}
