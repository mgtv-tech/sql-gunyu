package parser

import (
	"sort"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

type columnProvenanceFacts struct {
	blocks         map[int]columnProvenanceBlock
	parents        map[int]QueryBlock
	lateralAliases map[int]map[string]bool
	using          []Predicate
}

type columnProvenanceBlock struct {
	sources     []columnProvenanceSource
	outputs     []columnProvenanceOutput
	transparent bool
}

type columnProvenanceOutput struct {
	name   string
	column ColumnReference
}
type columnProvenanceSource struct {
	alias, schema string
	physical      *RelationRef
	cte           *RelationRef
	block         int
	columns       []string
	unknown       bool
}

// ColumnOrigin identifies a proven physical column and the CTE references
// traversed to reach it, starting with the innermost reference.
type ColumnOrigin struct {
	Physical   ColumnReference
	CTEPath    []RelationRef
	Correlated bool
}

// DirectColumnProvenance proves a column's physical query-block origin through
// direct SELECT projections. It rejects ambiguous names, expressions and
// materialization, cardinality or null-extension barriers; it does not prove
// predicate pushdown or index applicability. The returned reference is a value
// copy, and none of this conversion-only evidence enters Statement JSON.
func (statement *Statement) DirectColumnProvenance(ref ColumnReference) (ColumnReference, bool) {
	if statement == nil || statement.columnProvenance == nil || ref.Column.Value == "" {
		return ColumnReference{}, false
	}
	return statement.columnProvenance.resolve(ref, len(statement.columnProvenance.blocks)+1, nil)
}

// DirectColumnOrigin extends DirectColumnProvenance with the individual CTE
// references and whether resolution entered an enclosing lexical namespace.
func (statement *Statement) DirectColumnOrigin(ref ColumnReference) (ColumnOrigin, bool) {
	if statement == nil || statement.columnProvenance == nil || ref.Column.Value == "" {
		return ColumnOrigin{}, false
	}
	var origin ColumnOrigin
	facts := statement.columnProvenance
	physical, ok := facts.resolve(ref, len(facts.blocks)+1, &origin)
	if !ok {
		return ColumnOrigin{}, false
	}
	origin.Physical = physical
	return origin, true
}

func (facts *columnProvenanceFacts) resolve(ref ColumnReference, remaining int, origin *ColumnOrigin) (ColumnReference, bool) {
	if remaining <= 0 {
		return ColumnReference{}, false
	}
	block, exists := facts.blocks[ref.QueryBlockID]
	if !exists {
		return ColumnReference{}, false
	}
	var match *columnProvenanceSource
	for i := range block.sources {
		source := &block.sources[i]
		// An unmodeled source with no retained name may hide the requested
		// alias. Absence of provenance is not absence from the local namespace.
		if source.unknown && source.alias == "" {
			return ColumnReference{}, false
		}
		if ref.Relation.Value != "" && source.alias != ref.Relation.Value {
			continue
		}
		if ref.Schema.Value != "" && source.schema != ref.Schema.Value {
			continue
		}
		if match != nil || source.unknown {
			return ColumnReference{}, false
		}
		match = source
	}
	if match == nil {
		// Only a qualified correlation may seek an enclosing namespace. A
		// local derived/CTE source that failed proof above still shadows it.
		// Non-LATERAL derived and CTE bodies do not inherit FROM namespaces.
		if parent, ok := facts.parents[ref.QueryBlockID]; ok && ref.Relation.Value != "" && parent.ParentID >= 0 && (parent.Origin == QueryBlockSubLink || facts.lateralAliases[ref.QueryBlockID][ref.Relation.Value]) {
			ref.QueryBlockID = parent.ParentID
			if origin != nil {
				origin.Correlated = true
			}
			return facts.resolve(ref, remaining-1, origin)
		}
		return ColumnReference{}, false
	}
	if match.physical != nil {
		if match.physical.HasColumnAliases {
			return ColumnReference{}, false
		}
		ref.Relation = match.physical.Alias
		if ref.Relation.Value == "" {
			ref.Relation = match.physical.Name
			ref.Schema = match.physical.Schema
		} else {
			ref.Schema = Identifier{}
		}
		return ref, true
	}
	inner, exists := facts.blocks[match.block]
	if !exists || !inner.transparent {
		return ColumnReference{}, false
	}
	var next *ColumnReference
	for i, output := range inner.outputs {
		name := output.name
		if i < len(match.columns) {
			name = match.columns[i]
		}
		if name != ref.Column.Value {
			continue
		}
		if next != nil {
			return ColumnReference{}, false
		}
		copy := output.column
		next = &copy
	}
	if next == nil {
		return ColumnReference{}, false
	}
	physical, ok := facts.resolve(*next, remaining-1, origin)
	if ok && origin != nil && match.cte != nil {
		origin.CTEPath = append(origin.CTEPath, *match.cte)
	}
	return physical, ok
}

// DirectUsingComparisons returns independent equality operands for INNER JOIN
// USING with two directly named sources. It does not infer merged output
// columns, NATURAL joins, join aliases, or outer-join row preservation.
func (statement *Statement) DirectUsingComparisons() []Predicate {
	if statement == nil || statement.columnProvenance == nil {
		return nil
	}
	return append([]Predicate(nil), statement.columnProvenance.using...)
}

func collectColumnProvenance(statement *Statement, selections map[*pgquery.SelectStmt]int, cteNodes map[int]*pgquery.CommonTableExpr) {
	facts := &columnProvenanceFacts{blocks: make(map[int]columnProvenanceBlock), parents: make(map[int]QueryBlock), lateralAliases: make(map[int]map[string]bool)}
	for _, block := range statement.QueryBlocks {
		facts.parents[block.ID] = block
	}
	cteRefs := ResolveCTEReferences(statement)
	cteCounts := make(map[int]int)
	for _, definition := range cteRefs {
		if definition >= 0 {
			cteCounts[definition]++
		}
	}
	var source func(*pgquery.Node, int) ([]columnProvenanceSource, bool)
	source = func(node *pgquery.Node, block int) ([]columnProvenanceSource, bool) {
		if relation := node.GetRangeVar(); relation != nil {
			ref := convertRangeVar(statement.SQL, relation)
			ref.QueryBlockID = block
			item := columnProvenanceSource{alias: ref.Alias.Value, block: -1}
			if item.alias == "" {
				item.alias = ref.Name.Value
				item.schema = ref.Schema.Value
			}
			for i, existing := range statement.Relations {
				if existing.QueryBlockID != block || existing.Location.StartOffset != ref.Location.StartOffset {
					continue
				}
				if definition := cteRefs[i]; definition >= 0 {
					cte := statement.CTEDefinitions[definition]
					item.block = cte.DefinitionQueryBlockID
					item.cte = &ref
					item.unknown = cte.WithRecursive || cte.Kind != StatementSelect || cte.Materialization == "MATERIALIZED" || (cteCounts[definition] > 1 && cte.Materialization != "NOT MATERIALIZED")
					item.columns = cteColumnAliases(cteNodes[definition], relation)
					return []columnProvenanceSource{item}, !item.unknown
				}
			}
			item.physical = &ref
			return []columnProvenanceSource{item}, !ref.HasColumnAliases
		}
		if derived := node.GetRangeSubselect(); derived != nil {
			child, exists := selections[derived.GetSubquery().GetSelectStmt()]
			item := columnProvenanceSource{alias: derived.GetAlias().GetAliasname(), block: child, columns: provenanceAliases(derived.GetAlias().GetColnames()), unknown: !exists || derived.GetLateral()}
			return []columnProvenanceSource{item}, !item.unknown
		}
		if function := node.GetRangeFunction(); function != nil {
			return []columnProvenanceSource{{alias: function.GetAlias().GetAliasname(), unknown: true}}, false
		}
		if tableFunction := node.GetRangeTableFunc(); tableFunction != nil {
			return []columnProvenanceSource{{alias: tableFunction.GetAlias().GetAliasname(), unknown: true}}, false
		}
		if join := node.GetJoinExpr(); join != nil {
			left, leftSafe := source(join.GetLarg(), block)
			right, rightSafe := source(join.GetRarg(), block)
			plain := join.GetJointype() == pgquery.JoinType_JOIN_INNER && !join.GetIsNatural() && join.GetAlias() == nil
			if plain && len(left) == 1 && len(right) == 1 && leftSafe && rightSafe && left[0].alias != "" && right[0].alias != "" && left[0].alias != right[0].alias {
				for _, column := range join.GetUsingClause() {
					name := column.GetString_().GetSval()
					if name == "" {
						continue
					}
					// pg_query's USING String nodes have no byte location. Attribute
					// the implicit comparison to its JOIN source, as JoinClause does.
					location := convertJoinClause(statement.SQL, join, block).Location
					l := ColumnReference{Relation: Identifier{Value: left[0].alias}, Column: Identifier{Value: name}, QueryBlockID: block, Location: location}
					r := l
					r.Relation.Value = right[0].alias
					facts.using = append(facts.using, Predicate{Column: l, RightColumn: r, Operator: "=", Kind: PredicateEquality, ColumnComparison: true, Location: location})
				}
			}
			if join.GetAlias() != nil {
				return []columnProvenanceSource{{alias: join.GetAlias().GetAliasname(), unknown: true}}, false
			}
			return append(left, right...), plain && len(join.GetUsingClause()) == 0 && leftSafe && rightSafe
		}
		return []columnProvenanceSource{{unknown: true}}, false
	}
	// Iterate in query-block order so USING evidence is deterministic.
	byID := make(map[int]*pgquery.SelectStmt)
	var ids []int
	for selection, id := range selections {
		byID[id] = selection
		ids = append(ids, id)
	}
	sort.Ints(ids)
	for _, id := range ids {
		selection := byID[id]
		visible := map[string]bool{}
		for _, from := range selection.GetFromClause() {
			for alias := range provenanceLateralScopes(from, visible, selections, facts.lateralAliases) {
				visible[alias] = true
			}
		}
		block := columnProvenanceBlock{transparent: selection.GetOp() == pgquery.SetOperation_SETOP_NONE && len(selection.GetDistinctClause()) == 0 && len(selection.GetGroupClause()) == 0 && selection.GetHavingClause() == nil && len(selection.GetWindowClause()) == 0 && selection.GetLimitCount() == nil && selection.GetLimitOffset() == nil && len(selection.GetLockingClause()) == 0 && len(selection.GetValuesLists()) == 0}
		for _, target := range selection.GetTargetList() {
			item := target.GetResTarget()
			ref, direct := convertColumnReference(statement.SQL, item.GetVal().GetColumnRef())
			if !direct {
				block.transparent = false
				continue
			}
			ref.QueryBlockID = id
			name := item.GetName()
			if name == "" {
				name = ref.Column.Value
			}
			block.outputs = append(block.outputs, columnProvenanceOutput{name: name, column: ref})
		}
		for _, from := range selection.GetFromClause() {
			items, safe := source(from, id)
			block.sources = append(block.sources, items...)
			block.transparent = block.transparent && safe
		}
		facts.blocks[id] = block
	}
	statement.columnProvenance = facts
}

// A LATERAL source sees only preceding FROM sources and the permitted left
// input of its JOIN. Never grant access to a later sibling or RIGHT/FULL input.
func provenanceLateralScopes(node *pgquery.Node, visible map[string]bool, selections map[*pgquery.SelectStmt]int, result map[int]map[string]bool) map[string]bool {
	if relation := node.GetRangeVar(); relation != nil {
		name := relation.GetRelname()
		if relation.GetAlias() != nil {
			name = relation.GetAlias().GetAliasname()
		}
		return map[string]bool{name: true}
	}
	if derived := node.GetRangeSubselect(); derived != nil {
		if block, ok := selections[derived.GetSubquery().GetSelectStmt()]; ok && derived.GetLateral() {
			copy := map[string]bool{}
			for name := range visible {
				copy[name] = true
			}
			result[block] = copy
		}
		return map[string]bool{derived.GetAlias().GetAliasname(): true}
	}
	if join := node.GetJoinExpr(); join != nil {
		left := provenanceLateralScopes(join.GetLarg(), visible, selections, result)
		rightVisible := map[string]bool{}
		for name := range visible {
			rightVisible[name] = true
		}
		if join.GetJointype() == pgquery.JoinType_JOIN_INNER || join.GetJointype() == pgquery.JoinType_JOIN_LEFT {
			for name := range left {
				rightVisible[name] = true
			}
		}
		right := provenanceLateralScopes(join.GetRarg(), rightVisible, selections, result)
		if join.GetAlias() != nil {
			return map[string]bool{join.GetAlias().GetAliasname(): true}
		}
		for name := range right {
			left[name] = true
		}
		return left
	}
	return nil
}

func provenanceAliases(nodes []*pgquery.Node) []string {
	var names []string
	for _, node := range nodes {
		names = append(names, node.GetString_().GetSval())
	}
	return names
}

// A reference's column alias list renames only its leading output columns.
// Any remaining CTE declaration aliases still apply.
func cteColumnAliases(cte *pgquery.CommonTableExpr, reference *pgquery.RangeVar) []string {
	declared := provenanceAliases(cte.GetAliascolnames())
	overrides := provenanceAliases(reference.GetAlias().GetColnames())
	if len(overrides) >= len(declared) {
		return overrides
	}
	copy(declared, overrides)
	return declared
}
