package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	identityColumnExplicitValueDescriptionMessage = &goi18n.Message{
		ID: "PGIdentityColumnExplicitValueDescription", Other: "The statement explicitly supplies a value for a {{.Kind}} column.",
	}
	identityColumnExplicitValueSummaryMessage = &goi18n.Message{
		ID: "PGIdentityColumnExplicitValueSummary", Other: "Review whether the generated value should be omitted or supplied with DEFAULT.",
	}
	identityColumnExplicitValueReasonMessage = &goi18n.Message{
		ID: "PGIdentityColumnExplicitValueReason", Other: "Explicit values can conflict with generated values or require deliberate OVERRIDING semantics; the auditor does not remove an assignment automatically.",
	}
)
