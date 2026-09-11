package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var predicateTypeMismatchDescriptionMessage = &goi18n.Message{
	ID: "PGPredicateTypeMismatchDescription", Other: "The direct predicate compares a {{.ColumnType}} column with a {{.ValueType}} value. Review the PostgreSQL operator and cast direction; changing either side can alter errors, precision, collation, and index use.",
}
