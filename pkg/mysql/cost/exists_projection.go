package cost

import (
	"slices"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func canStripExistsProjection(inner *LogicalQuery, stmt *parser.SelectStmt) bool {
	if inner == nil || stmt == nil || len(inner.Windows) > 0 || inner.SetOp != nil ||
		inner.CTE != nil || stmt.LockInfo != nil || queryAggregateCount(inner) > 0 {
		return false
	}
	if (stmt.GroupBy != nil && byItemsContainOrdinal(stmt.GroupBy.Items)) ||
		(stmt.OrderBy != nil && byItemsContainOrdinal(stmt.OrderBy.Items)) {
		return false
	}
	for _, sub := range inner.Subqueries {
		if sub != nil && sub.Location == "SELECT" {
			return false
		}
	}
	return true
}

func byItemsContainOrdinal(items []*parser.ByItem) bool {
	for _, item := range items {
		if item != nil && isOrdinalByExpr(item.Expr) {
			return true
		}
	}
	return false
}

func isOrdinalByExpr(expr parser.ExprNode) bool {
	switch e := expr.(type) {
	case *parser.PositionExpr:
		return true
	case *parser.ValueExpr:
		switch v := e.GetValue().(type) {
		case int:
			return v > 0
		case int64:
			return v > 0
		case uint64:
			return v > 0
		}
	}
	return false
}

func syntheticLogicalTableForNode(node *explain.VirtualTable) *LogicalTable {
	if node == nil {
		return nil
	}
	return &LogicalTable{
		Alias:    node.GetNameO(),
		RealName: node.GetRealNameO(),
		Relation: physicalRelationKey(node),
		CaseMode: node.Canonicalizer().Mode(),
		Node:     node,
	}
}

func existsHasIgnorableProjectionColumns(inner *LogicalQuery, stmt *parser.SelectStmt) bool {
	hasPhysicalSelectField := func(fields *explain.VirtualFieldSet) bool {
		if fields == nil || fields.IsEmpty() {
			return false
		}
		for _, f := range fields.All() {
			if f != nil && (f.Column != nil || len(f.Columns) > 0) {
				return true
			}
		}
		return false
	}
	checkTable := func(tbl *LogicalTable) bool {
		if tbl == nil || tbl.Node == nil || !tbl.Node.IsPhysical() {
			return false
		}
		if tbl.Node.HasWildcardProjection ||
			hasPhysicalSelectField(tbl.Node.SelectFields) ||
			(tbl.Node.ProjectedColumns != nil && tbl.Node.ProjectedColumns.Len() > 0) {
			return true
		}
		if tbl.Node.HasOrderBy() {
			return true
		}
		required := existsRequiredTableColumns(inner, stmt, tbl)
		if tbl.Node.AllColumns != nil {
			for _, col := range tbl.Node.AllColumns.Items() {
				if !required.Contains(col) {
					return true
				}
			}
		}
		return false
	}
	for _, tbl := range inner.Tables {
		if checkTable(tbl) {
			return true
		}
	}
	if inner.Table != nil && len(inner.Tables) == 0 && inner.Table.IsPhysical() {
		return checkTable(syntheticLogicalTableForNode(inner.Table))
	}
	return false
}

func normalizeExistsQueryNodes(dst, src *LogicalQuery, stripModifiers, normalizeProjection bool) {
	stmt, _ := src.Statement.(*parser.SelectStmt)
	clonedNodes := make(map[*explain.VirtualTable]*explain.VirtualTable)
	cloneVT := func(orig *explain.VirtualTable) *explain.VirtualTable {
		if orig == nil {
			return nil
		}
		if existing, ok := clonedNodes[orig]; ok {
			return existing
		}
		vtCopy := *orig
		if stripModifiers {
			vtCopy.Distinct = false
			vtCopy.OrderFields = explain.NewVirtualFieldSet()
			vtCopy.BlockPushdown &^= explain.VBlockDistinct
		}
		clonedNodes[orig] = &vtCopy
		return &vtCopy
	}
	applyTableProjection := func(vtCopy *explain.VirtualTable, tbl *LogicalTable) {
		if !normalizeProjection || vtCopy == nil || !vtCopy.IsPhysical() || stmt == nil {
			return
		}
		vtCopy.AllColumns = existsRequiredTableColumns(src, stmt, tbl)
		vtCopy.ProjectedColumns = collections.NewSortedSet[string]()
		vtCopy.HasWildcardProjection = false
		vtCopy.SelectFields = keepClauseReferencedSelectFields(stmt, tbl.Node.SelectFields)
	}
	if stripModifiers && src.Root != nil {
		dst.Root = cloneVT(src.Root)
	}
	if stripModifiers && src.Table != nil {
		dst.Table = cloneVT(src.Table)
	}
	if len(src.Tables) > 0 {
		tablesCopy := slices.Clone(src.Tables)
		changed := false
		for i, tbl := range src.Tables {
			if tbl == nil || tbl.Node == nil {
				continue
			}
			needsClone := clonedNodes[tbl.Node] != nil ||
				(stripModifiers && (tbl.Node == src.Table || tbl.Node == src.Root || tbl.Node.Distinct || tbl.Node.HasOrderBy())) ||
				(normalizeProjection && tbl.Node.IsPhysical())
			if !needsClone {
				continue
			}
			vtCopy := cloneVT(tbl.Node)
			applyTableProjection(vtCopy, tbl)
			tCopy := *tbl
			tCopy.Node = vtCopy
			tablesCopy[i] = &tCopy
			changed = true
			if tbl.Node == src.Table {
				dst.Table = vtCopy
			}
			if tbl.Node == src.Root {
				dst.Root = vtCopy
			}
		}
		if changed {
			dst.Tables = tablesCopy
		}
	} else if normalizeProjection && src.Table != nil && src.Table.IsPhysical() && stmt != nil {
		vtCopy := cloneVT(src.Table)
		applyTableProjection(vtCopy, syntheticLogicalTableForNode(src.Table))
		dst.Table = vtCopy
		if src.Table == src.Root {
			dst.Root = vtCopy
		}
	}
	if normalizeProjection && dst.Root != nil && dst.Root != dst.Table && stmt != nil {
		rootCopy := cloneVT(src.Root)
		rootCopy.SelectFields = keepClauseReferencedSelectFields(stmt, src.Root.SelectFields)
		rootCopy.ProjectedColumns = collections.NewSortedSet[string]()
		rootCopy.HasWildcardProjection = false
		dst.Root = rootCopy
	}
}

// keepClauseReferencedSelectFields retains only SELECT list entries whose
// alias is referenced by GROUP BY or HAVING in the same query block.
func keepClauseReferencedSelectFields(stmt *parser.SelectStmt, fields *explain.VirtualFieldSet) *explain.VirtualFieldSet {
	kept := explain.NewVirtualFieldSet()
	if stmt == nil || fields == nil || fields.IsEmpty() || (stmt.GroupBy == nil && stmt.Having == nil) {
		return kept
	}
	referencedAliases := make(map[string]bool)
	collectAliases := func(expr parser.ExprNode) {
		parser.WalkExprColumnsScopedReadOnly(expr, func(col *parser.ColumnName, inNested bool) {
			if !inNested && col != nil && col.Table.L == "" && col.Schema.L == "" && col.Name.L != "" {
				referencedAliases[col.Name.L] = true
			}
		})
	}
	if stmt.GroupBy != nil {
		for _, item := range stmt.GroupBy.Items {
			if item != nil {
				collectAliases(item.Expr)
			}
		}
	}
	if stmt.Having != nil && stmt.Having.Expr != nil {
		collectAliases(stmt.Having.Expr)
	}
	if len(referencedAliases) == 0 {
		return kept
	}
	for _, f := range fields.All() {
		if f != nil && f.SelectAlias != "" && referencedAliases[strings.ToLower(f.SelectAlias)] {
			kept.Add(f)
		}
	}
	return kept
}

// existsRequiredTableColumns computes the physical columns of tbl needed to
// evaluate an EXISTS query block (WHERE, JOIN ON/USING, GROUP BY, HAVING, and
// correlated references inside nested subqueries), excluding ignored SELECT
// and ORDER BY projections.
func existsRequiredTableColumns(query *LogicalQuery, stmt *parser.SelectStmt, tbl *LogicalTable) *collections.SortedSet[string] {
	required := collections.NewSortedSet[string]()
	if tbl == nil || tbl.Node == nil {
		return required
	}
	singleTable := len(query.Tables) <= 1
	addCol := func(col *parser.ColumnName, inNested bool) {
		if col == nil || col.GetColumnNameL() == "" {
			return
		}
		if inNested {
			if columnExplicitlyBelongsTo(col, tbl) {
				required.Add(col.GetColumnNameL())
				return
			}
			if col.CachedTableRef == nil && col.Table.O == "" &&
				tbl.Node.AllColumns != nil && tbl.Node.AllColumns.Contains(col.GetColumnNameL()) {
				required.Add(col.GetColumnNameL())
			}
			return
		}
		if !columnBelongsToOrAmbiguous(col, tbl) {
			return
		}
		if col.CachedTableRef != nil || col.Table.O != "" {
			required.Add(col.GetColumnNameL())
			return
		}
		if tbl.Node.AllColumns == nil || tbl.Node.AllColumns.Len() == 0 || tbl.Node.AllColumns.Contains(col.GetColumnNameL()) {
			if singleTable || (tbl.Node.AllColumns != nil && tbl.Node.AllColumns.Contains(col.GetColumnNameL())) {
				required.Add(col.GetColumnNameL())
			}
		}
	}
	addFieldSet := func(fields *explain.VirtualFieldSet) {
		if fields == nil || fields.IsEmpty() {
			return
		}
		for _, f := range fields.All() {
			if f == nil {
				continue
			}
			addCol(f.Column, false)
			for _, col := range f.Columns {
				addCol(col, false)
			}
		}
	}
	addFieldSet(tbl.Node.WhereFields)
	addFieldSet(tbl.Node.JoinFields)
	addFieldSet(tbl.Node.GroupFields)
	if query.Root != nil && query.Root != tbl.Node {
		addFieldSet(query.Root.WhereFields)
		addFieldSet(query.Root.JoinFields)
		addFieldSet(query.Root.GroupFields)
	}
	if stmt != nil {
		if stmt.Where != nil {
			parser.WalkExprColumnsScopedReadOnly(stmt.Where, addCol)
		}
		if stmt.From != nil {
			parser.WalkJoinColumnsScopedReadOnly(stmt.From.TableRefs, addCol)
		}
		if stmt.GroupBy != nil {
			for _, item := range stmt.GroupBy.Items {
				if item != nil {
					walkClauseColumnsWithSelectAliases(item.Expr, query.Root, addCol)
				}
			}
		}
		if stmt.Having != nil && stmt.Having.Expr != nil {
			walkClauseColumnsWithSelectAliases(stmt.Having.Expr, query.Root, addCol)
		}
	}
	return required
}

func walkClauseColumnsWithSelectAliases(expr parser.ExprNode, root *explain.VirtualTable, addCol func(*parser.ColumnName, bool)) {
	parser.WalkExprColumnsScopedReadOnly(expr, func(col *parser.ColumnName, inNested bool) {
		if col == nil || col.Name.L == "" {
			return
		}
		if !inNested && col.Table.L == "" && col.Schema.L == "" && root != nil && root.SelectFields != nil {
			if selected := findSelectFieldByAliasFold(root.SelectFields, col.Name.L); selected != nil {
				if selected.Column != nil {
					addCol(selected.Column, false)
				}
				for _, dep := range selected.Columns {
					addCol(dep, false)
				}
				return
			}
		}
		addCol(col, inNested)
	})
}

func findSelectFieldByAliasFold(fields *explain.VirtualFieldSet, alias string) *explain.VirtualField {
	if fields == nil || alias == "" {
		return nil
	}
	if exact := fields.FindByAlias(alias); exact != nil {
		return exact
	}
	for _, f := range fields.All() {
		if f != nil && f.SelectAlias != "" && strings.EqualFold(f.SelectAlias, alias) {
			return f
		}
	}
	return nil
}

func columnExplicitlyBelongsTo(col *parser.ColumnName, tbl *LogicalTable) bool {
	if col == nil || tbl == nil || tbl.Node == nil {
		return false
	}
	if col.CachedTableRef != nil {
		return col.CachedTableRef.Source == tbl.Node.GetTable()
	}
	if col.Table.O != "" {
		return existenceColumnBelongsTo(col, tbl)
	}
	return false
}

func columnBelongsToOrAmbiguous(col *parser.ColumnName, tbl *LogicalTable) bool {
	if col == nil || tbl == nil || tbl.Node == nil {
		return false
	}
	if col.CachedTableRef != nil {
		return col.CachedTableRef.Source == tbl.Node.GetTable()
	}
	if col.Table.O != "" {
		return existenceColumnBelongsTo(col, tbl)
	}
	return true
}
