package parser

import (
	"sort"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

// ColumnMetadata supplies catalog column order and physical attribute identity.
// Dropped/system attributes must be excluded by the catalog adapter.
type ColumnMetadata struct {
	Name   string
	Number int16
}

// BoundColumn separates original spelling from proven catalog identity. Fixed
// may identify a derived expression without proving any physical column.
type BoundColumn struct {
	Original               ColumnReference
	Fixed                  bool
	OID                    uint32
	Schema, Relation, Name string
	AttributeNumber        int16
}

// ActualName returns the resolved physical name when known, otherwise the
// original exposed name, including a fixed derived expression's output name.
func (column BoundColumn) ActualName() string {
	if column.Fixed && column.Name != "" {
		return column.Name
	}
	return column.Original.Column.Value
}

// BoundOutputField identifies a SELECT output and the target that produced it.
// SourceField follows derived/CTE output identity, not predicate pushdown safety.
// OriginField points to immutable syntax; callers must not modify that object.
type BoundOutputField struct {
	Name         string
	QueryBlockID int
	Column       *BoundColumn
	FromWildcard bool
	OriginField  *Expression
	SourceField  *BoundOutputField
}

// OutputBinding preserves output order and whether every output is known.
// Unknown wildcard sources and ambiguous column names make Complete false.
type OutputBinding struct {
	Fields   []*BoundOutputField
	Complete bool
}

type outputBindingSyntax struct {
	selects map[int]*pgquery.SelectStmt
	ctes    map[int]*pgquery.CommonTableExpr
}

func newOutputBindingSyntax(selections map[*pgquery.SelectStmt]int, ctes map[int]*pgquery.CommonTableExpr) *outputBindingSyntax {
	syntax := &outputBindingSyntax{selects: make(map[int]*pgquery.SelectStmt, len(selections)), ctes: ctes}
	for selection, id := range selections {
		syntax.selects[id] = selection
	}
	return syntax
}

// QueryBlockSQL restores a complete SELECT block from its immutable native
// syntax, including correlation predicates. It normalizes formatting and does
// not claim byte-for-byte source preservation or execute/reparse the SQL.
func (statement *Statement) QueryBlockSQL(block int) (string, bool) {
	if statement == nil || statement.outputSyntax == nil {
		return "", false
	}
	selection := statement.outputSyntax.selects[block]
	if selection == nil {
		return "", false
	}
	result, err := pgquery.Deparse(&pgquery.ParseResult{Stmts: []*pgquery.RawStmt{{Stmt: &pgquery.Node{Node: &pgquery.Node_SelectStmt{SelectStmt: selection}}}}})
	return result, err == nil
}

type outputNamespace struct {
	alias, schema string
	fields        []*BoundOutputField
	complete      bool
	// unknownColumns permits explicit output labels without claiming a catalog
	// attribute when callers supplied only relation identities.
	unknownColumns bool
}
type outputBinder struct {
	bound         *BoundStatement
	catalog       map[uint32]RelationMetadata
	syntax        *outputBindingSyntax
	outputs       map[int]OutputBinding
	visiting      map[int]bool
	cteReferences []int
}

func bindStatementOutputs(bound *BoundStatement, catalog []RelationMetadata) map[int]OutputBinding {
	if bound.Statement.outputSyntax == nil {
		return nil
	}
	b := &outputBinder{bound: bound, catalog: make(map[uint32]RelationMetadata), syntax: bound.Statement.outputSyntax, outputs: make(map[int]OutputBinding), visiting: make(map[int]bool), cteReferences: ResolveCTEReferences(bound.Statement)}
	for _, relation := range catalog {
		b.catalog[relation.OID] = relation
	}
	ids := make([]int, 0, len(b.syntax.selects))
	for id := range b.syntax.selects {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	for _, id := range ids {
		b.bindBlock(id)
	}
	return b.outputs
}
func (b *outputBinder) bindBlock(id int) OutputBinding {
	if output, ok := b.outputs[id]; ok {
		return output
	}
	if b.visiting[id] {
		return OutputBinding{}
	}
	b.visiting[id] = true
	defer delete(b.visiting, id)
	selection := b.syntax.selects[id]
	if selection == nil {
		return OutputBinding{}
	}
	// Recursive and set-operation type/name reconciliation needs a separate
	// binding proof. Retaining native syntax does not establish that proof.
	if selection.GetOp() != pgquery.SetOperation_SETOP_NONE || len(selection.GetValuesLists()) > 0 {
		return OutputBinding{}
	}
	namespaces := []outputNamespace{}
	for _, node := range selection.GetFromClause() {
		namespaces = append(namespaces, b.source(node, id)...)
	}
	output := OutputBinding{Complete: true}
	for _, node := range selection.GetTargetList() {
		target := node.GetResTarget()
		if target == nil {
			output.Complete = false
			continue
		}
		expressions := convertTargets(b.bound.Statement.SQL, []*pgquery.Node{node}, "SELECT")
		origin := &expressions[0]
		// Reuse the actual immutable projection descriptor whenever present.
		for i := range b.bound.Statement.Projection {
			actual := &b.bound.Statement.Projection[i]
			if actual.Location == origin.Location && actual.Kind == origin.Kind {
				origin = actual
				break
			}
		}
		column := target.GetVal().GetColumnRef()
		if column != nil && columnHasStar(column) {
			qualifier := columnQualifier(b.bound.Statement.SQL, column)
			matched := 0
			for _, source := range namespaces {
				if len(qualifier) > 0 && source.alias != qualifier[len(qualifier)-1].Value {
					continue
				}
				if len(qualifier) > 1 && source.schema != qualifier[len(qualifier)-2].Value {
					continue
				}
				matched++
				if !source.complete {
					output.Complete = false
				}
				for _, field := range source.fields {
					copy := *field
					copy.FromWildcard = true
					copy.OriginField = origin
					copy.QueryBlockID = id
					copy.SourceField = field.SourceField
					output.Fields = append(output.Fields, &copy)
				}
			}
			if matched == 0 || (len(qualifier) > 0 && matched > 1) {
				output.Complete = false
			}
			continue
		}
		field := &BoundOutputField{Name: target.GetName(), QueryBlockID: id, OriginField: origin}
		if reference, ok := convertColumnReference(b.bound.Statement.SQL, column); ok {
			reference.QueryBlockID = id
			if field.Name == "" {
				field.Name = reference.Column.Value
			}
			resolved, source, ok := b.resolve(reference, namespaces)
			field.Column = resolved
			field.SourceField = source
			if !ok {
				output.Complete = false
			}
		} else if field.Name == "" {
			field.Name = outputExpressionName(target.GetVal())
		}
		output.Fields = append(output.Fields, field)
	}
	b.outputs[id] = output
	return output
}
func outputExpressionName(node *pgquery.Node) string {
	if call := node.GetFuncCall(); call != nil && len(call.GetFuncname()) > 0 {
		return call.GetFuncname()[len(call.GetFuncname())-1].GetString_().GetSval()
	}
	if cast := node.GetTypeCast(); cast != nil {
		if name := outputExpressionName(cast.GetArg()); name != "?column?" {
			return name
		}
		names := cast.GetTypeName().GetNames()
		if len(names) > 0 {
			return names[len(names)-1].GetString_().GetSval()
		}
	}
	return "?column?"
}
func (b *outputBinder) source(node *pgquery.Node, block int) []outputNamespace {
	if relation := node.GetRangeVar(); relation != nil {
		alias := relation.GetAlias().GetAliasname()
		schema := relation.GetSchemaname()
		if alias == "" {
			alias = relation.GetRelname()
		} else {
			schema = ""
		}
		ns := outputNamespace{alias: alias, schema: schema}
		for index, ref := range b.bound.Statement.Relations {
			if ref.QueryBlockID != block || ref.Location.StartOffset != int(relation.GetLocation()) {
				continue
			}
			if definition := b.cteReferences[index]; definition >= 0 {
				cte := b.bound.Statement.CTEDefinitions[definition]
				if cte.WithRecursive {
					return []outputNamespace{ns}
				}
				output := b.bindBlock(cte.DefinitionQueryBlockID)
				ns.complete = output.Complete
				aliases := cteColumnAliases(b.syntax.ctes[definition], relation)
				ns.fields = b.expose(output.Fields, alias, schema, block, aliases)
				return []outputNamespace{ns}
			}
			for _, binding := range b.bound.Relations {
				if binding.Reference.Location != ref.Location || binding.Reference.QueryBlockID != block {
					continue
				}
				metadata, exists := b.catalog[binding.OID]
				if !exists {
					return []outputNamespace{ns}
				}
				ns.complete = metadata.Columns != nil
				ns.unknownColumns = metadata.Columns == nil
				aliases := provenanceAliases(relation.GetAlias().GetColnames())
				for i, column := range metadata.Columns {
					name := column.Name
					if i < len(aliases) {
						name = aliases[i]
					}
					ns.fields = append(ns.fields, &BoundOutputField{Name: name, QueryBlockID: block, Column: &BoundColumn{Original: ColumnReference{Schema: Identifier{Value: schema}, Relation: Identifier{Value: alias}, Column: Identifier{Value: name}, QueryBlockID: block}, Fixed: true, OID: binding.OID, Schema: metadata.Schema, Relation: metadata.Name, Name: column.Name, AttributeNumber: column.Number}})
				}
				if len(aliases) > len(metadata.Columns) && metadata.Columns != nil {
					ns.complete = false
				}
				return []outputNamespace{ns}
			}
		}
		return []outputNamespace{ns}
	}
	if derived := node.GetRangeSubselect(); derived != nil {
		id, ok := 0, false
		for candidateID, selection := range b.syntax.selects {
			if selection == derived.GetSubquery().GetSelectStmt() {
				id, ok = candidateID, true
				break
			}
		}
		ns := outputNamespace{alias: derived.GetAlias().GetAliasname()}
		if !ok {
			return []outputNamespace{ns}
		}
		output := b.bindBlock(id)
		ns.complete = output.Complete
		ns.fields = b.expose(output.Fields, ns.alias, "", block, provenanceAliases(derived.GetAlias().GetColnames()))
		return []outputNamespace{ns}
	}
	if join := node.GetJoinExpr(); join != nil {
		// USING/NATURAL merge output columns and FULL JOIN may coalesce values.
		// They are deliberately incomplete until that namespace is modeled.
		if join.GetIsNatural() || len(join.GetUsingClause()) > 0 || join.GetAlias() != nil {
			return []outputNamespace{{}}
		}
		return append(b.source(join.GetLarg(), block), b.source(join.GetRarg(), block)...)
	}
	return []outputNamespace{{}}
}
func (b *outputBinder) expose(fields []*BoundOutputField, alias, schema string, block int, aliases []string) []*BoundOutputField {
	result := make([]*BoundOutputField, 0, len(fields))
	for i, field := range fields {
		name := field.Name
		if i < len(aliases) {
			name = aliases[i]
		}
		column := &BoundColumn{Fixed: true}
		if field.Column != nil {
			*column = *field.Column
		}
		column.Original = ColumnReference{Schema: Identifier{Value: schema}, Relation: Identifier{Value: alias}, Column: Identifier{Value: name}, QueryBlockID: block}
		// A derived output is fixed even if its internal column metadata is absent;
		// it still must not acquire a fabricated physical OID/name.
		column.Fixed = true
		result = append(result, &BoundOutputField{Name: name, QueryBlockID: block, Column: column, SourceField: field})
	}
	return result
}
func (b *outputBinder) resolve(ref ColumnReference, sources []outputNamespace) (*BoundColumn, *BoundOutputField, bool) {
	matches := []*BoundOutputField{}
	unknown := 0
	for _, source := range sources {
		if ref.Relation.Value != "" && source.alias != ref.Relation.Value {
			continue
		}
		if ref.Schema.Value != "" && source.schema != ref.Schema.Value {
			continue
		}
		if !source.complete {
			unknown++
		}
		for _, field := range source.fields {
			if field.Name == ref.Column.Value {
				matches = append(matches, field)
			}
		}
	}
	unresolved := &BoundColumn{Original: ref}
	if len(matches) != 1 || unknown > 0 {
		// A single physical namespace with unavailable metadata can preserve an
		// explicit projection's label, but cannot prove that attribute exists.
		if len(matches) == 0 && len(sources) == 1 && sources[0].unknownColumns && (ref.Relation.Value == "" || ref.Relation.Value == sources[0].alias) {
			return unresolved, nil, true
		}
		return unresolved, nil, false
	}
	field := matches[0]
	if field.Column != nil {
		*unresolved = *field.Column
	}
	unresolved.Original = ref
	unresolved.Fixed = true
	return unresolved, field.SourceField, true
}
