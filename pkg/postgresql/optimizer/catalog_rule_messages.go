package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	orderByWideValueDescriptionMessage       = &goi18n.Message{ID: "PGOrderByWideValueDescription", Other: "A native sort estimates {{.Rows}} rows on {{.Column}}, whose catalog average width is {{.Width}} bytes. Review sort memory and the required ordering; width alone does not prove an index would help."}
	joinColumnTypeMismatchDescriptionMessage = &goi18n.Message{ID: "PGJoinColumnTypeMismatchDescription", Other: "The direct join comparison uses columns from different built-in type families ({{.LeftType}} and {{.RightType}}). Review operator and conversion semantics before changing either column or the comparison."}
	selectWithoutFilterDescriptionMessage    = &goi18n.Message{ID: "PGSelectWithoutFilterDescription", Other: "The root SELECT has no WHERE clause and a native sequential scan estimates {{.Rows}} rows from {{.Table}}. Confirm that this broad input is intentional; adding a filter changes results."}
	joinColumnWithoutIndexDescriptionMessage = &goi18n.Message{ID: "PGJoinColumnWithoutIndexDescription", Other: "A nested loop repeatedly scans the inner relation {{.Table}} for direct join key {{.Column}}, with estimated pair work {{.Work}} and no usable full B-tree prefix on that key. Review an index and the native plan; no speedup or plan choice is guaranteed."}
	jsonbGINCandidateDescriptionMessage      = &goi18n.Message{ID: "PGJSONBGINCandidateDescription", Other: "A large native sequential scan filters jsonb column {{.Column}} with {{.Operator}}, without a known usable matching GIN index. Review GIN operator-class support, selectivity, and write overhead; this diagnostic does not generate DDL or promise index use."}
	collationMismatchDescriptionMessage      = &goi18n.Message{ID: "PGCollationMismatchDescription", Other: "The directly compared columns have different nonzero catalog collation identities. Review comparison semantics and collation derivation; no automatic COLLATE change or rewrite is safe from these facts alone."}
)
