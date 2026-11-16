package parser

import (
	pgquery "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// ScalarSubquerySQL restores a complete scalar SELECT at its recorded location
// in the owning query block. Formatting is normalized; correlation and nested
// SQL remain intact. The native syntax is read-only and no SQL is reparsed.
func (statement *Statement) ScalarSubquerySQL(block int, location Location) (string, bool) {
	if statement == nil || statement.outputSyntax == nil {
		return "", false
	}
	selection := statement.outputSyntax.selects[block]
	if selection == nil {
		return "", false
	}
	var found *pgquery.SubLink
	visit := func(message protoreflect.Message, _ bool) {
		if link, ok := message.Interface().(*pgquery.SubLink); ok && link.GetSubLinkType() == pgquery.SubLinkType_EXPR_SUBLINK && int(link.GetLocation()) == location.StartOffset {
			found = link
		}
	}
	// Walk only this SELECT's children: walkConditionMessage stops at every
	// nested SELECT, preventing a sibling or inner block from borrowing a fact.
	selection.ProtoReflect().Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Kind() != protoreflect.MessageKind {
			return true
		}
		if field.IsList() {
			list := value.List()
			for i := 0; i < list.Len(); i++ {
				walkConditionMessage(list.Get(i).Message(), false, visit)
			}
		} else {
			walkConditionMessage(value.Message(), false, visit)
		}
		return true
	})
	if found == nil {
		return "", false
	}
	query := found.GetSubselect()
	if query.GetSelectStmt() == nil {
		return "", false
	}
	sql, err := pgquery.Deparse(&pgquery.ParseResult{Stmts: []*pgquery.RawStmt{{Stmt: query}}})
	return sql, err == nil
}
