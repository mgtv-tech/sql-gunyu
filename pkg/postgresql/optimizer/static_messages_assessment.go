package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

// These messages describe AST evidence only; no executable rewrite or index
// failure is inferred from the SQL shape.
var assessmentMessages = map[string][3]*goi18n.Message{
	"GROUP_BY_WITHOUT_ORDER": {
		{ID: "PGGroupByWithoutOrderDescription", Other: "GROUP BY does not guarantee output ordering; this query block has no ORDER BY."},
		{ID: "PGGroupByWithoutOrderSummary", Other: "Specify ORDER BY when consumers require a stable order."},
		{ID: "PGGroupByWithoutOrderReason", Other: "Aggregation strategies may return groups in different orders. No ordering requirement can be inferred from SQL alone."},
	},
	"UNQUALIFIED_WHERE_COLUMN": {
		{ID: "PGUnqualifiedWhereColumnDescription", Other: "The multi-relation WHERE clause contains an unqualified column reference."},
		{ID: "PGUnqualifiedWhereColumnSummary", Other: "Review the column's binding and qualify it with the intended relation alias."},
		{ID: "PGUnqualifiedWhereColumnReason", Other: "Explicit qualification improves maintainability; the AST alone does not prove ambiguity or identify the owning table."},
	},
	"UNQUALIFIED_PROJECTION_COLUMN": {
		{ID: "PGUnqualifiedProjectionColumnDescription", Other: "The multi-relation SELECT projection contains an unqualified column reference."},
		{ID: "PGUnqualifiedProjectionColumnSummary", Other: "Review the column's binding and qualify it with the intended relation alias."},
		{ID: "PGUnqualifiedProjectionColumnReason", Other: "Explicit qualification makes the projection contract clearer; merged USING and NATURAL join columns are excluded."},
	},
	"NEGATIVE_PREDICATE": {
		{ID: "PGNegativePredicateDescription", Other: "The predicate uses {{.Operator}}; its selectivity and index suitability require plan and statistics evidence."},
		{ID: "PGNegativePredicateSummary", Other: "Review the native access path and expected matching fraction."},
		{ID: "PGNegativePredicateReason", Other: "Negative predicates can match a large fraction of rows, but do not inherently disable indexes. Preserve NULL, collation, and three-valued logic when considering alternatives."},
	},
	"RECURSIVE_CTE_WITHOUT_GUARD": {
		{ID: "PGRecursiveCTEWithoutGuardDescription", Other: "The recursive CTE has no recognizable numeric bound in its recursive WHERE clause and no CYCLE clause."},
		{ID: "PGRecursiveCTEWithoutGuardSummary", Other: "Review termination and cycle handling in the recursive term."},
		{ID: "PGRecursiveCTEWithoutGuardReason", Other: "This is a syntax-based review signal, not proof of nontermination. UNION deduplication and an outer LIMIT do not guarantee termination; joins, sorting, or aggregation may consume all recursive rows."},
	},
	"SCALAR_SUBQUERY_PROJECTION": {
		{ID: "PGScalarSubqueryProjectionDescription", Other: "The SELECT projection contains a scalar subquery."},
		{ID: "PGScalarSubqueryProjectionSummary", Other: "Review whether the native plan uses an InitPlan or repeatedly evaluated SubPlan."},
		{ID: "PGScalarSubqueryProjectionReason", Other: "SQL syntax alone does not prove per-row execution. Any alternative must preserve the scalar empty-result NULL and multiple-row error semantics."},
	},
	"IMPLICIT_CROSS_JOIN": {
		{ID: "PGImplicitCrossJoinDescription", Other: "The comma-separated relation list has no WHERE or HAVING condition and forms an unconditional relation product."},
		{ID: "PGImplicitCrossJoinSummary", Other: "Confirm that all combinations of input rows are intended."},
		{ID: "PGImplicitCrossJoinReason", Other: "The product is proven by the FROM structure, not inferred from aggregate function names. Adding a condition would change results and requires application intent."},
	},
	"SUBQUERY_TO_JOIN_CANDIDATE": {
		{ID: "PGSubqueryToJoinCandidateDescription", Other: "Review native semi-join planning for this positive IN filter; unqualified inner columns may still be correlated and their ownership is unresolved."},
		{ID: "PGSubqueryToJoinCandidateSummary", Other: "Inspect EXPLAIN for an existing semi-join strategy before considering any change."},
		{ID: "PGSubqueryToJoinCandidateReason", Other: "PostgreSQL may already transform this predicate. Only semi-join filtering preserves outer duplicates and treats NULL comparisons as nonmatches here; an ordinary JOIN can multiply rows. This advisory supplies no executable rewrite or performance guarantee."},
	},
}
