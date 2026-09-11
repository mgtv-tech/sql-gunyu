package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	outerJoinFilterRejectsNullsDescriptionMessage = &goi18n.Message{ID: "PGOuterJoinFilterRejectsNullsDescription", Other: "The WHERE predicate on {{.Column}} rejects NULL-extended rows from the nullable side of this {{.JoinType}} join and changes its effective row-preservation behavior. Confirm that the filter and outer join are intentional."}
	outerJoinFilterRejectsNullsSummaryMessage     = &goi18n.Message{ID: "PGOuterJoinFilterRejectsNullsSummary", Other: "Review the outer join and filter placement"}
	outerJoinFilterRejectsNullsReasonMessage      = &goi18n.Message{ID: "PGOuterJoinFilterRejectsNullsReason", Other: "Moving a predicate or changing the join can alter preserved-row and NULL semantics, so no automatic rewrite is provided."}

	naturalJoinSchemaCouplingDescriptionMessage = &goi18n.Message{ID: "PGNaturalJoinSchemaCouplingDescription", Other: "This NATURAL {{.JoinType}} join currently derives its implicit key from exactly these common catalog columns: {{.Keys}}. Adding or renaming a same-named column can silently change join semantics."}
	naturalJoinSchemaCouplingSummaryMessage     = &goi18n.Message{ID: "PGNaturalJoinSchemaCouplingSummary", Other: "Review the implicit NATURAL JOIN keys"}
	naturalJoinSchemaCouplingReasonMessage      = &goi18n.Message{ID: "PGNaturalJoinSchemaCouplingReason", Other: "An explicit USING or ON clause is easier to audit, but generating one automatically would discard future schema-coupling semantics."}

	unusedOuterJoinUnprovenDescriptionMessage = &goi18n.Message{ID: "PGUnusedOuterJoinUnprovenDescription", Other: "The nullable relation {{.Table}} is not referenced outside its own outer-join condition, but the join may multiply preserved rows because catalog uniqueness compatible with the equality keys was not proved."}
	unusedOuterJoinProvenDescriptionMessage   = &goi18n.Message{ID: "PGUnusedOuterJoinProvenDescription", Other: "The nullable relation {{.Table}} is not referenced outside its own outer-join condition, and compatible catalog uniqueness proves at most one match per preserved row. Review whether the join is still required."}
	unusedOuterJoinSummaryMessage             = &goi18n.Message{ID: "PGUnusedOuterJoinSummary", Other: "Review the unused outer-join relation"}
	unusedOuterJoinReasonMessage              = &goi18n.Message{ID: "PGUnusedOuterJoinReason", Other: "The relation contributes no referenced value or filter outside the join, but removal is not emitted as executable SQL because join and locking intent remain application concerns."}

	limitOrderNotUniqueDescriptionMessage = &goi18n.Message{ID: "PGLimitOrderNotUniqueDescription", Other: "The query block paginates with ORDER BY columns that do not contain a catalog-proven, NULL-safe unique key for the result. Rows tied on these keys can move between pages as plans or concurrent data change."}
	limitOrderNotUniqueSummaryMessage     = &goi18n.Message{ID: "PGLimitOrderNotUniqueSummary", Other: "Add an appropriate stable unique tie-breaker"}
	limitOrderNotUniqueReasonMessage      = &goi18n.Message{ID: "PGLimitOrderNotUniqueReason", Other: "A tie-breaker must preserve the intended direction and NULL ordering; the analyzer cannot choose a business key automatically."}

	redundantDistinctDescriptionMessage = &goi18n.Message{ID: "PGRedundantDistinctDescription", Other: "The projected columns contain the catalog-proven, NULL-safe unique key {{.Keys}} for {{.Table}}, so DISTINCT cannot remove rows in this single-relation query block."}
	redundantDistinctSummaryMessage     = &goi18n.Message{ID: "PGRedundantDistinctSummary", Other: "Review whether DISTINCT is necessary"}
	redundantDistinctReasonMessage      = &goi18n.Message{ID: "PGRedundantDistinctReason", Other: "The proof is limited to this physical relation and compatible catalog uniqueness; no automatic rewrite is emitted."}
)
