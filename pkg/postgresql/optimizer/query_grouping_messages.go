package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	redundantGroupByEqualityDescriptionMessage = &goi18n.Message{
		ID: "PGRedundantGroupByEqualityDescription", Other: "GROUP BY column {{.Column}} is fixed by a same-query-block WHERE equality with a proven built-in PostgreSQL operator signature.",
	}
	redundantGroupByEqualitySummaryMessage = &goi18n.Message{
		ID: "PGRedundantGroupByEqualitySummary", Other: "Review whether this fixed grouping key is necessary.",
	}
	redundantGroupByEqualityReasonMessage = &goi18n.Message{
		ID: "PGRedundantGroupByEqualityReason", Other: "The query retains at least one other direct grouping key, but empty-input, NULL, grouping-set, and operator semantics still require review; no SQL rewrite is generated.",
	}
	havingRowFilterCandidateDescriptionMessage = &goi18n.Message{
		ID: "PGHavingRowFilterCandidateDescription", Other: "HAVING compares direct grouping column {{.Column}} without depending on an aggregate.",
	}
	havingRowFilterCandidateSummaryMessage = &goi18n.Message{
		ID: "PGHavingRowFilterCandidateSummary", Other: "Review whether this grouped-column predicate belongs in WHERE.",
	}
	havingRowFilterCandidateReasonMessage = &goi18n.Message{
		ID: "PGHavingRowFilterCandidateReason", Other: "Catalog and operator-visibility evidence limit this candidate to exact supported built-in comparison signatures in an ordinary grouping block; no SQL rewrite is generated.",
	}
)
