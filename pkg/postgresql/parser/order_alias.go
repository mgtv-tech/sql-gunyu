package parser

import pgquery "github.com/pganalyze/pg_query_go/v6"

// resolveOrderOutputColumn applies the ORDER BY output-name namespace only.
// Expressions, duplicate output names, and unknown wildcard output cannot
// establish a physical ordering key. The clause terms retain the original SQL.
func resolveOrderOutputColumn(sql string, selection *pgquery.SelectStmt, reference ColumnReference) (ColumnReference, bool) {
	if reference.Relation.Value != "" || reference.Schema.Value != "" {
		return reference, true
	}
	var output *ColumnReference
	matches, unknownWildcard, unknownOutput := 0, false, false
	for _, node := range selection.GetTargetList() {
		target := node.GetResTarget()
		if target == nil {
			continue
		}
		column := target.GetVal().GetColumnRef()
		if columnHasStar(column) {
			unknownWildcard = true
		}
		physical, direct := convertColumnReference(sql, column)
		name := target.GetName()
		if name == "" && !direct && !columnHasStar(column) {
			// Native implicit labels such as sum, row_number, coalesce and
			// case can hide a physical column or duplicate another output.
			unknownOutput = true
		}
		if name == "" && direct {
			name = physical.Column.Value
		}
		if name != reference.Column.Value {
			continue
		}
		matches++
		if direct {
			copy := physical
			output = &copy
		}
	}
	if unknownOutput {
		return ColumnReference{}, false
	}
	if matches == 0 {
		return reference, true
	}
	if matches != 1 || output == nil || unknownWildcard {
		return ColumnReference{}, false
	}
	// A proof reference still points to the ORDER BY occurrence for diagnostics.
	output.Location = reference.Location
	return *output, true
}
