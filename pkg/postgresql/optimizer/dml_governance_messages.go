package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	dmlAffectedRowsExceedsDescriptionMessage = &goi18n.Message{
		ID: "PGDMLAffectedRowsExceedsDescription", Other: "The native non-ANALYZE plan estimates {{.Rows}} candidate target rows for {{.Operation}}, exceeding the audit threshold {{.Maximum}}. This estimate is not the actual affected-row count, and the analyzer did not execute the statement.",
	}
	dmlAffectedRowsExceedsSummaryMessage = &goi18n.Message{
		ID: "PGDMLAffectedRowsExceedsSummary", Other: "Review the target predicate, transaction scope, locks, and operational safeguards before execution.",
	}
	dmlAffectedRowsExceedsReasonMessage = &goi18n.Message{
		ID: "PGDMLAffectedRowsExceedsReason", Other: "The estimate comes only from the validated ModifyTable input. Triggers, constraints, concurrent changes, and executor behavior can change the actual affected-row count, so no automatic rewrite or execution is performed.",
	}
)
