package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var queryExpressionMessages = map[string][3]*goi18n.Message{
	"OR_TO_SCALAR_ARRAY_CANDIDATE": {
		{ID: "PGORToScalarArrayCandidateDescription", Other: "The OR chain repeats = comparison syntax for built-in-typed column {{.Column}}."},
		{ID: "PGORToScalarArrayCandidateSummary", Other: "Consider expressing the repeated values with IN or = ANY after validating the resolved types."},
		{ID: "PGORToScalarArrayCandidateReason", Other: "This is a style candidate only. Preserve NULL behavior, value coercion, and operator resolution; no performance improvement or automatic rewrite is claimed."},
	},
	"MIXED_JOIN_SYNTAX": {
		{ID: "PGMixedJoinSyntaxDescription", Other: "This query block mixes comma-separated FROM items with explicit JOIN syntax."},
		{ID: "PGMixedJoinSyntaxSummary", Other: "Review join binding and express the intended join structure consistently."},
		{ID: "PGMixedJoinSyntaxReason", Other: "Explicit JOIN binds more tightly than comma-separated items. Changing syntax can move predicate ownership or alter join order semantics, so no rewrite is emitted."},
	},
	"DUPLICATE_OUTPUT_ALIAS": {
		{ID: "PGDuplicateOutputAliasDescription", Other: "The SELECT list repeats output alias {{.Alias}} in the same query block."},
		{ID: "PGDuplicateOutputAliasSummary", Other: "Give each projected field a distinct output label when consumers address fields by name."},
		{ID: "PGDuplicateOutputAliasReason", Other: "PostgreSQL permits duplicate output labels in some contexts, but downstream name-based access is ambiguous. The intended public field name cannot be inferred."},
	},
	"DATE_LITERAL_IMPLICIT_CAST": {
		{ID: "PGDateLiteralImplicitCastDescription", Other: "The comparison of {{.Column}} uses an untyped string literal that PostgreSQL must resolve as {{.Type}}."},
		{ID: "PGDateLiteralImplicitCastSummary", Other: "Use an explicitly typed ISO value or a typed parameter after confirming the intended temporal type."},
		{ID: "PGDateLiteralImplicitCastReason", Other: "DateStyle, TimeZone, and the difference between date, timestamp, and timestamptz can affect interpretation. No literal or cast is generated automatically."},
	},
	"COUNT_NULLABLE_COLUMN": {
		{ID: "PGCountNullableColumnDescription", Other: "pg_catalog.count({{.Column}}) ignores NULL values that this column expression can produce."},
		{ID: "PGCountNullableColumnSummary", Other: "Confirm whether the result should count non-NULL values or input rows."},
		{ID: "PGCountNullableColumnReason", Other: "Replacing count(column) with count(*) changes semantics when the column is NULL, so the auditor does not rewrite it automatically."},
	},
	"NULLABLE_SUM_RESULT": {
		{ID: "PGNullableSumResultDescription", Other: "pg_catalog.sum({{.Column}}) returns NULL for empty input or input containing only NULL values."},
		{ID: "PGNullableSumResultSummary", Other: "Confirm whether callers distinguish NULL from a numeric zero."},
		{ID: "PGNullableSumResultReason", Other: "Wrapping SUM in coalesce changes the result value and may affect result type expectations, so no automatic rewrite is emitted."},
	},
}
