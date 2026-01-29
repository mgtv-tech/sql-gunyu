package parser

// NameResolutionContext represents a name resolution context for a query block.
// Mirrors MySQL's Name_resolution_context structure (sql/item.h:398-482).
//
// MySQL's Name_resolution_context contains:
//   - outer_context: context of outer select for subqueries
//   - table_list: tables used to resolve items
//   - first/last_name_resolution_table: range of tables for resolution
//   - query_block: the Query_block this context belongs to
//   - resolve_in_select_list: whether to resolve in SELECT list (for column aliases)
type NameResolutionContext struct {
	// OuterContext is the context to search in when an Item cannot be
	// resolved in this context (the context of an outer select).
	// Corresponds to MySQL's Name_resolution_context::outer_context.
	OuterContext *NameResolutionContext

	// TableList is the list of tables used to resolve the items of this context.
	// Usually these are tables from the FROM clause of SELECT statement.
	// Corresponds to MySQL's Name_resolution_context::table_list.
	TableList *TableSource

	// FirstNameResolutionTable is the first table to search in for name resolution.
	// Corresponds to MySQL's Name_resolution_context::first_name_resolution_table.
	FirstNameResolutionTable *TableSource

	// LastNameResolutionTable is the last table to search in for name resolution.
	// Corresponds to MySQL's Name_resolution_context::last_name_resolution_table.
	LastNameResolutionTable *TableSource

	// SelectStmt is the SELECT statement this context belongs to.
	// Corresponds to MySQL's Name_resolution_context::query_block.
	SelectStmt *SelectStmt

	// ResolveInSelectList indicates whether to resolve items against
	// the SELECT list (for column alias resolution).
	// Corresponds to MySQL's Name_resolution_context::resolve_in_select_list.
	//
	// MySQL rules for column alias visibility:
	//   - WHERE clause: column aliases NOT visible
	//   - HAVING clause: column aliases visible
	//   - ORDER BY clause: column aliases visible
	//   - GROUP BY clause: column aliases visible (MySQL extension)
	ResolveInSelectList bool

	// ContextID is used for debugging and tracking (similar to how MySQL
	// uses DBUG_PRINT for outer_field tracking).
	ContextID int
}

// QueryContextType indicates which part of the query is being resolved.
// Used to determine column alias visibility.
type QueryContextType int

const (
	// QueryContextSelect is for SELECT field list.
	QueryContextSelect QueryContextType = iota
	// QueryContextWhere is for WHERE clause (column aliases NOT visible).
	QueryContextWhere
	// QueryContextHaving is for HAVING clause (column aliases visible).
	QueryContextHaving
	// QueryContextOrderBy is for ORDER BY clause (column aliases visible).
	QueryContextOrderBy
	// QueryContextGroupBy is for GROUP BY clause (column aliases visible).
	QueryContextGroupBy
	// QueryContextOn is for JOIN ON clause.
	QueryContextOn
)

// NewNameResolutionContext creates a new name resolution context.
func NewNameResolutionContext(outer *NameResolutionContext) *NameResolutionContext {
	ctx := &NameResolutionContext{
		OuterContext: outer,
	}
	if outer != nil {
		ctx.ContextID = outer.ContextID + 1
	}
	return ctx
}

// Init initializes a name resolution context.
// Corresponds to MySQL's Name_resolution_context::init().
func (ctx *NameResolutionContext) Init() {
	ctx.ResolveInSelectList = false
	ctx.FirstNameResolutionTable = nil
	ctx.LastNameResolutionTable = nil
}

// ResolveInTableListOnly sets up context to resolve only in table list.
// Corresponds to MySQL's Name_resolution_context::resolve_in_table_list_only().
func (ctx *NameResolutionContext) ResolveInTableListOnly(tables *TableSource) {
	ctx.TableList = tables
	ctx.FirstNameResolutionTable = tables
	ctx.ResolveInSelectList = false
}

// NameResolutionContextState is used to save and restore context state.
// Corresponds to MySQL's Name_resolution_context_state (sql/item.h:519-553).
type NameResolutionContextState struct {
	saveTableList               *TableSource
	saveFirstNameResolutionTable *TableSource
	saveResolveInSelectList      bool
	saveNextLocal                *TableSource
	saveNextNameResolutionTable  *TableSource
}

// SaveState saves the state of a name resolution context.
func (s *NameResolutionContextState) SaveState(ctx *NameResolutionContext, tableList *TableSource) {
	s.saveTableList = ctx.TableList
	s.saveFirstNameResolutionTable = ctx.FirstNameResolutionTable
	s.saveResolveInSelectList = ctx.ResolveInSelectList
	if tableList != nil {
		s.saveNextNameResolutionTable = tableList.NextNameResolutionTable
	}
}

// RestoreState restores a name resolution context from saved state.
func (s *NameResolutionContextState) RestoreState(ctx *NameResolutionContext, tableList *TableSource) {
	if tableList != nil {
		tableList.NextNameResolutionTable = s.saveNextNameResolutionTable
	}
	ctx.TableList = s.saveTableList
	ctx.FirstNameResolutionTable = s.saveFirstNameResolutionTable
	ctx.ResolveInSelectList = s.saveResolveInSelectList
}
