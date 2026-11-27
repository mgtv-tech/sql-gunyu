package db

import "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"

// NotInSubqueryOutputNotNull proves each output non-null using syntax evidence
// or bound physical relation identities and attnotnull catalog snapshots. Direct
// CTE projections can retain that proof. Missing/ambiguous identities,
// outer-scope outputs and null-extending shapes are unproven. Statistics are never
// non-null evidence. This function does not query or mutate the catalog.
func NotInSubqueryOutputNotNull(bound *parser.BoundStatement, condition parser.Condition, relations []*Relation) bool {
	if bound == nil || bound.Statement == nil {
		return false
	}
	columns, ok := bound.Statement.NotInSubqueryNonNullInputs(condition)
	if !ok {
		return false
	}
	for _, ref := range columns {
		if physical, ok := localCTEOutputOrigin(bound, ref); ok {
			ref = physical
		}
		if !boundOutputColumnNotNull(bound, ref, relations) {
			return false
		}
	}
	return true
}

// Only a locally bound CTE may transfer its projection proof. In particular a
// qualified outer reference must not gain non-null proof via correlation.
func localCTEOutputOrigin(bound *parser.BoundStatement, ref parser.ColumnReference) (parser.ColumnReference, bool) {
	var local *parser.RelationBinding
	for i := range bound.Relations {
		binding := &bound.Relations[i]
		if binding.Reference.QueryBlockID != ref.QueryBlockID {
			continue
		}
		name := binding.Reference.Alias.Value
		if name == "" {
			name = binding.Reference.Name.Value
		}
		if ref.Relation.Value != "" && ref.Relation.Value != name {
			continue
		}
		if local != nil {
			return parser.ColumnReference{}, false
		}
		local = binding
	}
	if local == nil || !local.IsCTE {
		return parser.ColumnReference{}, false
	}
	return bound.Statement.DirectColumnProvenance(ref)
}

func boundOutputColumnNotNull(bound *parser.BoundStatement, ref parser.ColumnReference, relations []*Relation) bool {
	var found *Column
	qualifiedMatches := 0
	for _, binding := range bound.Relations {
		source := binding.Reference
		if source.QueryBlockID != ref.QueryBlockID {
			continue
		}
		name := source.Alias.Value
		if name == "" {
			name = source.Name.Value
		}
		if ref.Relation.Value != "" && name != ref.Relation.Value {
			continue
		}
		if ref.Schema.Value != "" && source.Alias.Value != "" {
			continue
		}
		// Relation OIDs do not prove a source's explicit database qualifier.
		if binding.IsCTE || binding.OID == 0 || source.Catalog.Value != "" {
			return false
		}
		var relation *Relation
		for _, candidate := range relations {
			if candidate == nil || candidate.OID != binding.OID {
				continue
			}
			if relation != nil || candidate.Name != source.Name.Value || candidate.Schema == "" ||
				(source.Schema.Value != "" && candidate.Schema != source.Schema.Value) ||
				(binding.NamespaceOID != 0 && candidate.NamespaceOID != binding.NamespaceOID) {
				return false
			}
			relation = candidate
		}
		if relation == nil || len(relation.Columns) == 0 {
			return false
		}
		if ref.Schema.Value != "" && ref.Schema.Value != relation.Schema {
			continue
		}
		if relation.Kind != "r" && relation.Kind != "p" && relation.Kind != "m" {
			return false
		}
		if ref.Relation.Value != "" {
			qualifiedMatches++
			if qualifiedMatches > 1 {
				return false
			}
		}
		for i := range relation.Columns {
			column := &relation.Columns[i]
			if column.Name != ref.Column.Value {
				continue
			}
			if found != nil || column.AttributeNumber <= 0 {
				return false
			}
			found = column
		}
	}
	return found != nil && !found.Nullable
}
