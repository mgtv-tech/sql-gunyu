package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var predicateExistingBTreeMessage = &goi18n.Message{
	ID:    "PGPredicateExpressionExistingBTree",
	Other: "Column {{.Column}} has an existing ordinary B-tree search key, but this predicate applies an expression to the column. The direct-column key does not establish support for that expression. Review EXPLAIN and a semantically equivalent predicate or a verified expression index; this is not proof that PostgreSQL cannot use an index.",
}
var whereColumnWithoutIndexMessage = &goi18n.Message{
	ID:    "PGWhereColumnWithoutIndexDescription",
	Other: "The catalog has no valid, ready, live index search key for WHERE column {{.Column}}; INCLUDE columns do not provide search keys. Review selectivity, table size, other predicates and EXPLAIN before considering a B-tree index. This is not proof that the query needs an index or must scan the whole table.",
}
var compositeIndexLeadingColumnMessage = &goi18n.Message{
	ID:    "PGCompositeIndexLeadingColumnDescription",
	Other: "WHERE column {{.Column}} occurs after the leading key in an existing ordinary multi-column B-tree index, but no supported direct WHERE/JOIN predicate constrains its leading column(s) {{.Leading}} for this relation reference. Review index order and EXPLAIN; non-leading-key scans, bitmap paths and version-dependent skip scans may still be useful. Do not add predicates or reorder indexes automatically.",
}
