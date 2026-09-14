package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	forbiddenFunctionDescriptionMessage = &goi18n.Message{
		ID: "PGForbiddenFunctionDescription", Other: "Function {{.Function}} is disallowed by the configured PostgreSQL audit policy.",
	}
	forbiddenFunctionSummaryMessage = &goi18n.Message{
		ID: "PGForbiddenFunctionSummary", Other: "Use an approved operation after confirming equivalent PostgreSQL semantics.",
	}
	forbiddenFunctionReasonMessage = &goi18n.Message{
		ID: "PGForbiddenFunctionReason", Other: "The policy match is exact after PostgreSQL identifier normalization; the auditor does not guess a replacement function.",
	}
)
