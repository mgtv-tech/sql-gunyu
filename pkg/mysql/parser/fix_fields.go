package parser

import "strings"

// TableInfoProvider is an interface for obtaining information for base tables.
type TableInfoProvider interface {
	GetTableColumns(schema, tableName string) []string
	GetPrimaryKeyColumns(schema, tableName string) []string
}

type NoOpTableProvider struct{}

func (*NoOpTableProvider) GetTableColumns(schema, tableName string) []string {
	return nil
}

func (*NoOpTableProvider) GetPrimaryKeyColumns(schema, tableName string) []string {
	return nil
}

// FieldResolver handles field resolution similar to MySQL's fix_fields mechanism.
// This corresponds to MySQL's field resolution logic in sql/item.cc and sql/sql_base.cc.
//
// MySQL's resolution process:
//  1. Item_field::fix_fields() is called
//  2. find_field_in_tables() searches tables in the FROM clause
//  3. If not found and is_item_list_lookup is true, search in SELECT list for column aliases
//  4. If not found and there's an outer_context, search in outer queries (fix_outer_field)
type FieldResolver struct {
	// Context is the current name resolution context.
	Context *NameResolutionContext

	// QueryType indicates which part of the query is being resolved.
	QueryType QueryContextType

	// LowerCase indicates if names should be compared case-insensitively.
	// Default is true (MySQL default behavior).
	LowerCase bool

	ColumnProvider TableInfoProvider
}

// NewFieldResolver creates a new field resolver.
func NewFieldResolver(ctx *NameResolutionContext) *FieldResolver {
	return &FieldResolver{
		Context:   ctx,
		LowerCase: true,
	}
}

// FixFields resolves a column name expression.
// Corresponds to MySQL's Item_field::fix_fields() (sql/item.cc:5715).
//
// Resolution order (following MySQL):
//  1. For unqualified columns in ORDER BY/GROUP BY/HAVING, check SELECT aliases first
//  2. Search in FROM clause tables (find_field_in_tables)
//  3. If not found and SELECT list lookup is enabled, search for column aliases
//  4. If not found and there's an outer context, search in outer queries
func (r *FieldResolver) FixFields(col *ColumnName) bool {
	if col == nil || col.Fixed {
		return true
	}

	var found bool

	// For unqualified columns (no table prefix) in ORDER BY/GROUP BY/HAVING,
	// MySQL checks SELECT aliases first. This is because "ORDER BY alias" is
	// more common than "ORDER BY column_from_table".
	// See MySQL's resolve_ref_in_select_and_group().
	if col.Table.L == "" && r.shouldResolveInSelectList() {
		found = r.findInSelectList(col)
		if found {
			col.AliasOfExpr = true
		}
	}

	// 1. Search in FROM clause tables (corresponds to find_field_in_tables)
	if !found {
		found = r.findFieldInTables(col)
	}

	// 2. If still not found and SELECT list lookup is enabled, search for column aliases
	// This handles qualified column names that might also be aliases
	if !found && r.Context != nil && r.Context.SelectStmt != nil &&
		r.shouldResolveInSelectList() && col.Table.L != "" {
		found = r.findInSelectList(col)
		if found {
			col.AliasOfExpr = true
		}
	}

	// 3. If not found, search in outer contexts (corresponds to fix_outer_field)
	if !found && r.Context != nil && r.Context.OuterContext != nil {
		found = r.fixOuterField(col)
	}

	if found {
		col.Fixed = true
	}
	return found
}

// shouldResolveInSelectList determines if column aliases should be visible.
// MySQL rules:
//   - SELECT list / WHERE / JOIN ON clauses: column aliases NOT visible
//   - HAVING/ORDER BY/GROUP BY: column aliases visible
func (r *FieldResolver) shouldResolveInSelectList() bool {
	if r.Context == nil || !r.Context.ResolveInSelectList {
		return false
	}
	switch r.QueryType {
	case QueryContextGroupBy, QueryContextHaving, QueryContextOrderBy:
		return true
	default:
		return false
	}
}

// findFieldInTables searches for a field in the table list.
// Corresponds to MySQL's find_field_in_tables() (sql/sql_base.cc:7917).
func (r *FieldResolver) findFieldInTables(col *ColumnName) bool {
	if r.Context == nil {
		return false
	}

	tableName := col.Table.L

	// Traverse the name resolution table list
	// (corresponds to the loop in find_field_in_tables)
	for table := r.Context.FirstNameResolutionTable; table != nil; table = table.NextNameResolutionTable {
		// Stop at LastNameResolutionTable
		if r.Context.LastNameResolutionTable != nil && table == r.Context.LastNameResolutionTable {
			break
		}

		// If table name/alias is specified, check if it matches
		if tableName != "" {
			tableAlias := table.Alias().L
			if r.LowerCase {
				tableAlias = strings.ToLower(tableAlias)
			}
			if tableAlias != tableName {
				continue
			}
		}

		// Check if this is a derived table with field_translation
		// (corresponds to MySQL's Table_ref::field_translation check)
		if table.IsDerivedTable && len(table.FieldTranslation) > 0 {
			if r.findFieldInView(col, table) {
				return true
			}
			continue
		}

		// Found matching table, set resolved names
		col.ResolvedTable = table.ActualTableName
		col.ResolvedSchema = table.DBName
		col.ResolvedName = col.Name // Column name doesn't change for base tables
		col.CachedTableRef = table
		return true
	}

	return false
}

// findFieldInView searches for a field in a derived table/view.
// Corresponds to MySQL's find_field_in_view() (sql/sql_base.cc:7470).
func (r *FieldResolver) findFieldInView(col *ColumnName, table *TableSource) bool {
	colName := col.GetColumnNameL()
	if r.LowerCase {
		colName = strings.ToLower(colName)
	}

	for _, ft := range table.FieldTranslation {
		ftName := ft.Name.L
		if r.LowerCase {
			ftName = strings.ToLower(ftName)
		}

		if ftName == colName {
			// Found the column in the derived table
			// Set up the reference chain (like MySQL's Item_view_ref)
			col.ResolvedTable = table.ActualTableName
			col.ResolvedSchema = table.DBName
			col.ResolvedName = ft.Name
			col.CachedTableRef = table

			// Link to the underlying expression for tracing back
			// This is the key for multi-layer derived table resolution
			col.RefItem = ft.Item

			return true
		}
	}

	return false
}

// findInSelectList searches for a column alias in SELECT list.
// Corresponds to MySQL's find_item_in_list() with RESOLVED_AGAINST_ALIAS.
func (r *FieldResolver) findInSelectList(col *ColumnName) bool {
	if col == nil || r.Context == nil || r.Context.SelectStmt == nil ||
		r.Context.SelectStmt.Fields == nil {
		return false
	}

	colName := col.GetColumnNameL()
	if r.LowerCase {
		colName = strings.ToLower(colName)
	}

	for _, field := range r.Context.SelectStmt.Fields.Fields {
		if field == nil {
			continue
		}
		// Check if there's a matching alias
		asName := field.AsName.L
		if r.LowerCase {
			asName = strings.ToLower(asName)
		}

		if asName == colName {
			// Found alias, resolve the original column
			if colExpr, ok := field.Expr.(*ColumnNameExpr); ok && colExpr.Name != nil {
				origCol := colExpr.Name
				// Never link a column to itself or form a RefItem cycle.
				if origCol == col || columnRefReaches(origCol, col) {
					continue
				}
				col.ResolvedTable = origCol.ActualTable()
				col.ResolvedSchema = origCol.ActualSchema()
				col.ResolvedName = origCol.ActualName()
				col.CachedTableRef = origCol.CachedTableRef

				// Set RefItem to trace back through derived tables
				col.RefItem = field.Expr
			}
			return true
		}
	}
	return false
}

// columnRefReaches reports whether tracing start's RefItem chain reaches target.
func columnRefReaches(start, target *ColumnName) bool {
	if start == nil || target == nil {
		return false
	}
	var seenInline [8]*ColumnName
	seenCount := 0
	var seenMap map[*ColumnName]struct{}

	for curr := start; curr != nil; {
		if curr == target {
			return true
		}
		if seenMap != nil {
			if _, exists := seenMap[curr]; exists {
				return false
			}
			seenMap[curr] = struct{}{}
		} else {
			for i := 0; i < seenCount; i++ {
				if seenInline[i] == curr {
					return false
				}
			}
			if seenCount < len(seenInline) {
				seenInline[seenCount] = curr
				seenCount++
			} else {
				seenMap = make(map[*ColumnName]struct{}, len(seenInline)+1)
				for i := 0; i < seenCount; i++ {
					seenMap[seenInline[i]] = struct{}{}
				}
				seenMap[curr] = struct{}{}
			}
		}
		colExpr, ok := curr.RefItem.(*ColumnNameExpr)
		if !ok || colExpr == nil || colExpr.Name == nil {
			return false
		}
		curr = colExpr.Name
	}
	return false
}

// fixOuterField searches for a field in outer query contexts.
// Corresponds to MySQL's Item_field::fix_outer_field() (sql/item.cc:5276).
//
// This handles correlated subqueries where inner query references outer query columns.
func (r *FieldResolver) fixOuterField(col *ColumnName) bool {
	for outerCtx := r.Context.OuterContext; outerCtx != nil; outerCtx = outerCtx.OuterContext {
		outerResolver := &FieldResolver{
			Context:   outerCtx,
			QueryType: r.QueryType,
			LowerCase: r.LowerCase,
		}

		// First search in outer FROM clause
		if outerResolver.findFieldInTables(col) {
			// Mark as outer reference (correlated)
			// The caller can use this to mark the subquery as correlated
			return true
		}

		// Then search in outer SELECT list if allowed
		if outerCtx.ResolveInSelectList && outerResolver.findInSelectList(col) {
			col.AliasOfExpr = true
			return true
		}
	}
	return false
}

// ResolveStmt resolves all column references in a statement.
// This sets up the resolution context and traverses the AST.
func (r *FieldResolver) ResolveStmt(stmt *SelectStmt) {
	if stmt == nil {
		return
	}

	// Set up the context for this statement
	r.Context.SelectStmt = stmt

	// Build the table list from FROM clause
	if stmt.From != nil && stmt.From.TableRefs != nil {
		r.buildTableList(stmt.From.TableRefs)
	}

	// SELECT list and WHERE clauses cannot reference SELECT column aliases.
	// Keeping ResolveInSelectList false here also prevents nested subqueries in
	// SELECT or WHERE from binding to outer SELECT aliases via fixOuterField.
	r.Context.ResolveInSelectList = false

	// Resolve SELECT fields first (so aliases are resolved before GROUP BY/HAVING/ORDER BY)
	if stmt.Fields != nil {
		r.QueryType = QueryContextSelect
		for _, field := range stmt.Fields.Fields {
			if field.Expr != nil {
				r.resolveExpr(field.Expr)
			}
		}
	}

	// Resolve WHERE (column aliases NOT visible)
	if stmt.Where != nil {
		r.QueryType = QueryContextWhere
		r.resolveExpr(stmt.Where)
	}

	// Enable SELECT list alias lookup for GROUP BY/HAVING/ORDER BY.
	r.Context.ResolveInSelectList = true

	// Resolve GROUP BY (column aliases visible)
	if stmt.GroupBy != nil {
		r.QueryType = QueryContextGroupBy
		for _, item := range stmt.GroupBy.Items {
			r.resolveExpr(item.Expr)
		}
	}

	// Resolve HAVING (column aliases visible)
	if stmt.Having != nil {
		r.QueryType = QueryContextHaving
		r.resolveExpr(stmt.Having.Expr)
	}

	// Resolve ORDER BY (column aliases visible)
	if stmt.OrderBy != nil {
		r.QueryType = QueryContextOrderBy
		for _, item := range stmt.OrderBy.Items {
			r.resolveExpr(item.Expr)
		}
	}
}

// buildTableList builds the name resolution table list from a Join node.
// This links tables via NextNameResolutionTable for traversal.
func (r *FieldResolver) buildTableList(join *Join) {
	if join == nil {
		return
	}

	var tables []*TableSource
	r.collectTables(join, &tables)

	// Link tables for name resolution traversal
	for i := 0; i < len(tables)-1; i++ {
		tables[i].NextNameResolutionTable = tables[i+1]
	}

	if len(tables) > 0 {
		r.Context.TableList = tables[0]
		r.Context.FirstNameResolutionTable = tables[0]
	}
}

// collectTables recursively collects all TableSource nodes from a Join tree.
// It also resolves subqueries first (bottom-up) before building field translations.
func (r *FieldResolver) collectTables(node ResultSetNode, tables *[]*TableSource) {
	if node == nil {
		return
	}

	switch n := node.(type) {
	case *TableSource:
		// Extract actual table name from source
		if tableName, ok := n.Source.(*TableName); ok {
			n.ActualTableName = tableName.Name
			n.DBName = tableName.Schema
		} else if subSelect, ok := n.Source.(*SelectStmt); ok {
			// Derived table (subquery in FROM)
			n.IsDerivedTable = true

			// IMPORTANT: Resolve the subquery FIRST (bottom-up resolution)
			// This ensures that columns in the subquery's SELECT list are resolved
			// before we build the field translation for the derived table.
			// This is similar to MySQL's approach where derived tables are
			// materialized/resolved before the outer query references them.
			subCtx := NewNameResolutionContext(r.Context)
			subResolver := NewFieldResolver(subCtx)
			subResolver.ResolveStmt(subSelect)

			// Now build field translation from the RESOLVED subquery's SELECT list
			r.buildFieldTranslation(n)
		} else if setOpr, ok := n.Source.(*SetOprStmt); ok {
			// UNION/INTERSECT/EXCEPT in FROM
			n.IsDerivedTable = true
			// Resolve each SELECT in the set operation
			r.resolveSetOprStmt(setOpr)
			r.buildFieldTranslation(n)
		}
		*tables = append(*tables, n)

	case *Join:
		r.collectTables(n.Left, tables)
		r.collectTables(n.Right, tables)
	}
}

// resolveSetOprStmt resolves all SELECT statements in a set operation (UNION/INTERSECT/EXCEPT).
func (r *FieldResolver) resolveSetOprStmt(stmt *SetOprStmt) {
	if stmt == nil || stmt.SelectList == nil {
		return
	}

	for _, sel := range stmt.SelectList.Selects {
		if selectStmt, ok := sel.(*SelectStmt); ok {
			subCtx := NewNameResolutionContext(r.Context)
			subResolver := NewFieldResolver(subCtx)
			subResolver.ResolveStmt(selectStmt)
		}
	}
}

// buildFieldTranslation builds field_translation for a derived table.
// This corresponds to MySQL's Table_ref::create_field_translation().
// It handles wildcard (*) expansion for subqueries.
func (r *FieldResolver) buildFieldTranslation(ts *TableSource) {
	if ts == nil || ts.Source == nil {
		return
	}

	var selectStmt *SelectStmt

	switch src := ts.Source.(type) {
	case *SelectStmt:
		selectStmt = src
	case *SetOprStmt:
		// For UNION, use first SELECT's fields
		if src.SelectList != nil && len(src.SelectList.Selects) > 0 {
			if firstSel, ok := src.SelectList.Selects[0].(*SelectStmt); ok {
				selectStmt = firstSel
			}
		}
	}

	if selectStmt == nil || selectStmt.Fields == nil || len(selectStmt.Fields.Fields) == 0 {
		return
	}

	ts.FieldTranslation = make([]*FieldTranslator, 0)

	// Create a sub-resolver to handle wildcard expansion within the subquery
	// This uses the subquery's own context which was already set up during ResolveStmt
	subCtx := NewNameResolutionContext(nil)
	subCtx.SelectStmt = selectStmt

	// Build table list for the subquery's FROM clause
	if selectStmt.From != nil && selectStmt.From.TableRefs != nil {
		subResolver := NewFieldResolver(subCtx)
		subResolver.ColumnProvider = r.ColumnProvider
		subResolver.buildTableList(selectStmt.From.TableRefs)
	}

	for _, field := range selectStmt.Fields.Fields {
		if field.WildCard != nil {
			// Wildcard field - expand it using the subquery's table context
			r.expandWildcardToFieldTranslation(ts, field, subCtx)
		} else {
			// Regular field
			ft := &FieldTranslator{
				Item: field.Expr,
			}

			// Use alias if present, otherwise derive name from expression
			if field.AsName.L != "" {
				ft.Name = field.AsName
			} else if colExpr, ok := field.Expr.(*ColumnNameExpr); ok {
				ft.Name = colExpr.Name.Name
			}

			ts.FieldTranslation = append(ts.FieldTranslation, ft)
		}
	}
}

// expandWildcardToFieldTranslation expands a wildcard field into FieldTranslation entries.
func (r *FieldResolver) expandWildcardToFieldTranslation(ts *TableSource, field *SelectField, subCtx *NameResolutionContext) {
	if field == nil || field.WildCard == nil {
		return
	}

	wc := field.WildCard
	targetTable := wc.Table.L

	// Iterate through all tables in the subquery's context
	for table := subCtx.FirstNameResolutionTable; table != nil; table = table.NextNameResolutionTable {
		if subCtx.LastNameResolutionTable != nil && table == subCtx.LastNameResolutionTable {
			break
		}

		// Check if we should expand this table
		tableAlias := table.Alias().L
		if r.LowerCase {
			tableAlias = strings.ToLower(tableAlias)
		}

		if targetTable != "" && tableAlias != targetTable {
			continue
		}

		// Expand columns from this table
		if table.IsDerivedTable && len(table.FieldTranslation) > 0 {
			// For nested derived tables, use their FieldTranslation
			for _, innerFt := range table.FieldTranslation {
				ft := &FieldTranslator{
					Name: innerFt.Name,
					Item: innerFt.Item,
				}
				ts.FieldTranslation = append(ts.FieldTranslation, ft)
			}
		} else if r.ColumnProvider != nil {
			// For base tables, use the column provider
			columns := r.ColumnProvider.GetTableColumns(table.DBName.O, table.ActualTableName.O)
			for _, colName := range columns {
				col := &ColumnName{
					Table:          table.Alias(),
					Name:           NewCIStr(colName),
					ResolvedTable:  table.ActualTableName,
					ResolvedSchema: table.DBName,
					ResolvedName:   NewCIStr(colName),
					CachedTableRef: table,
					Fixed:          true,
				}
				colExpr := &ColumnNameExpr{
					Name:    col,
					Context: subCtx,
				}
				ft := &FieldTranslator{
					Name: NewCIStr(colName),
					Item: colExpr,
				}
				ts.FieldTranslation = append(ts.FieldTranslation, ft)
			}
		}
	}
}

// resolveExpr resolves column references in an expression.
func (r *FieldResolver) resolveExpr(expr ExprNode) {
	if expr == nil {
		return
	}

	// Use a visitor to traverse the expression tree
	visitor := &resolveVisitor{resolver: r}
	expr.Accept(visitor)
}

// resolveVisitor is a Visitor implementation for resolving column references.
type resolveVisitor struct {
	resolver *FieldResolver
}

func (v *resolveVisitor) Enter(node Node) (Node, bool) {
	switch n := node.(type) {
	case *ColumnNameExpr:
		// Set the context for this column expression
		n.Context = v.resolver.Context
		// Resolve the column
		v.resolver.FixFields(n.Name)
	case *SelectStmt:
		// For subqueries, create a new context and resolve recursively
		if v.resolver.Context != nil {
			subCtx := NewNameResolutionContext(v.resolver.Context)
			subResolver := NewFieldResolver(subCtx)
			subResolver.ResolveStmt(n)
			return n, true // Skip children since we handled them
		}
	}
	return node, false
}

func (v *resolveVisitor) Leave(node Node) (Node, bool) {
	return node, true
}

// ExpandWildcards expands all wildcard (*) fields in a SELECT statement's field list.
// This creates a ResolvedFieldList with all columns expanded.
// Processing order:
//  1. First resolve subqueries from innermost to outermost (already done by ResolveStmt)
//  2. Then expand wildcards using column information from resolved tables
//
// For derived tables (subqueries in FROM), columns come from FieldTranslation.
// For base tables, columns come from the ColumnProvider.
func (r *FieldResolver) ExpandWildcards(stmt *SelectStmt) *ResolvedFieldList {
	if stmt == nil || stmt.Fields == nil {
		return nil
	}

	result := &ResolvedFieldList{
		OriginalFields: stmt.Fields,
		Fields:         make([]*ResolvedField, 0),
	}

	for _, field := range stmt.Fields.Fields {
		if field.WildCard != nil {
			// This is a wildcard field - expand it
			expanded := r.expandWildcardField(field)
			result.Fields = append(result.Fields, expanded...)
		} else {
			// Regular field - convert to ResolvedField
			resolved := r.convertToResolvedField(field)
			result.Fields = append(result.Fields, resolved)
		}
	}

	return result
}

// expandWildcardField expands a single wildcard field (SELECT * or SELECT t.*)
// Returns a slice of ResolvedField for each expanded column.
func (r *FieldResolver) expandWildcardField(field *SelectField) []*ResolvedField {
	if field == nil || field.WildCard == nil {
		return nil
	}

	wc := field.WildCard
	var result []*ResolvedField

	// Determine which tables to expand from
	// If table is specified (t.*), only expand from that table
	// If no table specified (*), expand from all tables in FROM clause
	targetTable := wc.Table.L

	// Iterate through all tables in the name resolution context
	for table := r.Context.FirstNameResolutionTable; table != nil; table = table.NextNameResolutionTable {
		if r.Context.LastNameResolutionTable != nil && table == r.Context.LastNameResolutionTable {
			break
		}

		// Check if we should expand this table
		tableAlias := table.Alias().L
		if r.LowerCase {
			tableAlias = strings.ToLower(tableAlias)
		}

		// If a specific table is requested, only expand that one
		if targetTable != "" && tableAlias != targetTable {
			continue
		}

		// Expand columns from this table
		expanded := r.expandColumnsFromTable(table, field)
		result = append(result, expanded...)
	}

	return result
}

// expandColumnsFromTable expands all columns from a single table.
func (r *FieldResolver) expandColumnsFromTable(table *TableSource, originField *SelectField) []*ResolvedField {
	var result []*ResolvedField

	// For derived tables, use FieldTranslation
	if table.IsDerivedTable && len(table.FieldTranslation) > 0 {
		for _, ft := range table.FieldTranslation {
			resolved := r.createResolvedFieldFromTranslation(table, ft, originField)
			result = append(result, resolved)
		}
		return result
	}

	// For base tables, use ColumnProvider
	if r.ColumnProvider != nil {
		columns := r.ColumnProvider.GetTableColumns(table.DBName.O, table.ActualTableName.O)
		for _, colName := range columns {
			resolved := r.createResolvedFieldFromColumn(table, colName, originField)
			result = append(result, resolved)
		}
	}

	return result
}

// createResolvedFieldFromTranslation creates a ResolvedField from a FieldTranslator (for derived tables).
func (r *FieldResolver) createResolvedFieldFromTranslation(table *TableSource, ft *FieldTranslator, originField *SelectField) *ResolvedField {
	col := &ColumnName{
		Table:          table.Alias(),
		Name:           ft.Name,
		ResolvedTable:  table.ActualTableName,
		ResolvedName:   ft.Name,
		CachedTableRef: table,
		RefItem:        ft.Item,
		Fixed:          true,
	}

	colExpr := &ColumnNameExpr{
		Name:    col,
		Context: r.Context,
	}

	return &ResolvedField{
		OriginField:    originField,
		Column:         col,
		Expr:           colExpr,
		TableSource:    table,
		IsFromWildcard: true,
	}
}

// createResolvedFieldFromColumn creates a ResolvedField from a column name (for base tables).
func (r *FieldResolver) createResolvedFieldFromColumn(table *TableSource, colName string, originField *SelectField) *ResolvedField {
	col := &ColumnName{
		Table:          table.Alias(),
		Name:           NewCIStr(colName),
		ResolvedTable:  table.ActualTableName,
		ResolvedSchema: table.DBName,
		ResolvedName:   NewCIStr(colName),
		CachedTableRef: table,
		Fixed:          true,
	}

	colExpr := &ColumnNameExpr{
		Name:    col,
		Context: r.Context,
	}

	return &ResolvedField{
		OriginField:    originField,
		Column:         col,
		Expr:           colExpr,
		TableSource:    table,
		IsFromWildcard: true,
	}
}

// convertToResolvedField converts a regular SelectField to ResolvedField.
func (r *FieldResolver) convertToResolvedField(field *SelectField) *ResolvedField {
	resolved := &ResolvedField{
		OriginField:    field,
		Expr:           field.Expr,
		AsName:         field.AsName,
		IsFromWildcard: false,
	}

	// If the expression is a column reference, extract the ColumnName
	if colExpr, ok := field.Expr.(*ColumnNameExpr); ok && colExpr.Name != nil {
		resolved.Column = colExpr.Name
		resolved.TableSource = colExpr.Name.CachedTableRef
	}

	return resolved
}

// ResolveAndExpandStmt resolves all column references and expands wildcards.
// This is a convenience method that combines ResolveStmt and ExpandWildcards.
// It processes from innermost subqueries outward, then expands wildcards.
func (r *FieldResolver) ResolveAndExpandStmt(stmt *SelectStmt) *ResolvedFieldList {
	if stmt == nil {
		return nil
	}

	// First resolve all column references (this handles subqueries bottom-up)
	r.ResolveStmt(stmt)

	// Then expand wildcards using the resolved information
	return r.ExpandWildcards(stmt)
}

// NewFieldResolverWithProvider creates a new field resolver with a column provider.
func NewFieldResolverWithProvider(ctx *NameResolutionContext, provider TableInfoProvider) *FieldResolver {
	return &FieldResolver{
		Context:        ctx,
		LowerCase:      true,
		ColumnProvider: provider,
	}
}
