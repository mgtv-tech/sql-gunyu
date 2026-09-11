package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var poorIndexScanSelectivityDescriptionMessage = &goi18n.Message{
	ID: "PGPoorIndexScanSelectivityDescription", Other: "The native index access estimates {{.Rows}} rows from a relation with about {{.TableRows}} catalog rows (approximately {{.Percent}}%). Review predicate selectivity and why the planner chose this access path; a high return fraction does not make the index globally redundant.",
}
