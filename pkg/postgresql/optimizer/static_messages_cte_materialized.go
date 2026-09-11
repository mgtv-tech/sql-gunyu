package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	cteMaterializedSingleRefDescriptionMessage = &goi18n.Message{ID: "PGCTEMaterializedSingleRefDescription", Other: "An explicitly MATERIALIZED CTE has one visible reference in this statement."}
	cteMaterializedSingleRefSummaryMessage     = &goi18n.Message{ID: "PGCTEMaterializedSingleRefSummary", Other: "Review whether the explicit materialization fence is required."}
	cteMaterializedSingleRefReasonMessage      = &goi18n.Message{ID: "PGCTEMaterializedSingleRefReason", Other: "Removing MATERIALIZED may allow inlining and predicate pushdown, but can change evaluation timing for volatile, locking, or data-modifying work; no automatic rewrite is emitted."}
)
