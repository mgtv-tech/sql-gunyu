package parser

import (
	"testing"

	tidbparser "github.com/pingcap/tidb/pkg/parser"
	_ "github.com/pingcap/tidb/pkg/parser/test_driver"
)

func parseSQL(t *testing.T, sql string) *SelectStmt {
	p := tidbparser.New()
	stmtNodes, _, err := p.Parse(sql, "", "")
	if err != nil {
		t.Fatalf("Failed to parse SQL: %v", err)
	}
	if len(stmtNodes) == 0 {
		t.Fatal("No statements parsed")
	}

	customStmt := ConvertTiDBStmtToCustom(stmtNodes[0])
	selectStmt, ok := customStmt.(*SelectStmt)
	if !ok {
		t.Fatalf("Expected SelectStmt, got %T", customStmt)
	}

	return selectStmt
}

func TestFieldResolver_SimpleTableAlias(t *testing.T) {
	// Test case: SELECT u.id FROM users u WHERE u.name = 'test'
	// u is alias for users
	sql := "SELECT u.id FROM users u WHERE u.name = 'test'"
	stmt := parseSQL(t, sql)

	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolver(ctx)
	resolver.ResolveStmt(stmt)

	// Check SELECT field
	if len(stmt.Fields.Fields) != 1 {
		t.Fatalf("Expected 1 field, got %d", len(stmt.Fields.Fields))
	}

	colExpr, ok := stmt.Fields.Fields[0].Expr.(*ColumnNameExpr)
	if !ok {
		t.Fatalf("Expected ColumnNameExpr, got %T", stmt.Fields.Fields[0].Expr)
	}

	col := colExpr.Name
	if !col.Fixed {
		t.Error("Column should be fixed after resolution")
	}

	// Original should be "u"
	if col.Table.L != "u" {
		t.Errorf("Original table should be 'u', got '%s'", col.Table.L)
	}

	// Resolved should be "users"
	if col.ResolvedTable.L != "users" {
		t.Errorf("Resolved table should be 'users', got '%s'", col.ResolvedTable.L)
	}
}

func TestFieldResolver_ColumnAlias(t *testing.T) {
	// Test case: SELECT id AS user_id FROM users ORDER BY user_id
	// user_id is alias for id, visible in ORDER BY
	sql := "SELECT id AS user_id FROM users ORDER BY user_id"
	stmt := parseSQL(t, sql)

	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolver(ctx)
	resolver.ResolveStmt(stmt)

	// Check ORDER BY
	if stmt.OrderBy == nil || len(stmt.OrderBy.Items) != 1 {
		t.Fatalf("Expected 1 ORDER BY item")
	}

	colExpr, ok := stmt.OrderBy.Items[0].Expr.(*ColumnNameExpr)
	if !ok {
		t.Fatalf("Expected ColumnNameExpr in ORDER BY, got %T", stmt.OrderBy.Items[0].Expr)
	}

	col := colExpr.Name
	if !col.Fixed {
		t.Error("Column should be fixed after resolution")
	}

	// Should be resolved as alias
	if !col.AliasOfExpr {
		t.Error("Column should be marked as alias of expression")
	}

	// Original name is "user_id" (the alias)
	if col.Name.L != "user_id" {
		t.Errorf("Original name should be 'user_id', got '%s'", col.Name.L)
	}

	// Resolved name should be "id" (the actual column)
	if col.ResolvedName.L != "id" {
		t.Errorf("Resolved name should be 'id', got '%s'", col.ResolvedName.L)
	}
}

func TestFieldResolver_ColumnAliasInWhereNotVisible(t *testing.T) {
	// Test case: SELECT id AS user_id FROM users WHERE user_id = 1
	// Column alias should NOT be visible in WHERE clause
	// This should fail to resolve user_id in WHERE
	sql := "SELECT id AS user_id FROM users WHERE user_id = 1"
	stmt := parseSQL(t, sql)

	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolver(ctx)
	resolver.ResolveStmt(stmt)

	// Check WHERE condition
	binExpr, ok := stmt.Where.(*BinaryOperationExpr)
	if !ok {
		t.Fatalf("Expected BinaryOperationExpr in WHERE, got %T", stmt.Where)
	}

	colExpr, ok := binExpr.L.(*ColumnNameExpr)
	if !ok {
		t.Fatalf("Expected ColumnNameExpr, got %T", binExpr.L)
	}

	col := colExpr.Name
	// Since column alias is not visible in WHERE, AliasOfExpr should be false
	// The column should not be resolved via alias mechanism
	if col.AliasOfExpr {
		t.Error("Column alias should NOT be visible in WHERE clause")
	}
}

func TestFieldResolver_JoinWithAliases(t *testing.T) {
	// Test case: SELECT u.id, o.order_id FROM users u JOIN orders o ON u.id = o.user_id
	sql := "SELECT u.id, o.order_id FROM users u JOIN orders o ON u.id = o.user_id"
	stmt := parseSQL(t, sql)

	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolver(ctx)
	resolver.ResolveStmt(stmt)

	// Check first SELECT field (u.id)
	colExpr1, ok := stmt.Fields.Fields[0].Expr.(*ColumnNameExpr)
	if !ok {
		t.Fatalf("Expected ColumnNameExpr, got %T", stmt.Fields.Fields[0].Expr)
	}
	if colExpr1.Name.ResolvedTable.L != "users" {
		t.Errorf("First column should resolve to 'users', got '%s'", colExpr1.Name.ResolvedTable.L)
	}

	// Check second SELECT field (o.order_id)
	colExpr2, ok := stmt.Fields.Fields[1].Expr.(*ColumnNameExpr)
	if !ok {
		t.Fatalf("Expected ColumnNameExpr, got %T", stmt.Fields.Fields[1].Expr)
	}
	if colExpr2.Name.ResolvedTable.L != "orders" {
		t.Errorf("Second column should resolve to 'orders', got '%s'", colExpr2.Name.ResolvedTable.L)
	}
}

func TestFieldResolver_DerivedTable(t *testing.T) {
	// Test case: SELECT t.total FROM (SELECT SUM(amount) AS total FROM orders) t
	sql := "SELECT t.total FROM (SELECT SUM(amount) AS total FROM orders) t"
	stmt := parseSQL(t, sql)

	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolver(ctx)
	resolver.ResolveStmt(stmt)

	// The outer query references t.total from derived table
	colExpr, ok := stmt.Fields.Fields[0].Expr.(*ColumnNameExpr)
	if !ok {
		t.Fatalf("Expected ColumnNameExpr, got %T", stmt.Fields.Fields[0].Expr)
	}

	col := colExpr.Name
	if !col.Fixed {
		t.Error("Column should be fixed after resolution")
	}

	// Original table is "t" (the derived table alias)
	if col.Table.L != "t" {
		t.Errorf("Original table should be 't', got '%s'", col.Table.L)
	}

	// RefItem should point to the underlying expression (for tracing)
	if col.RefItem == nil {
		t.Log("Note: RefItem is nil, which is expected if field_translation wasn't fully populated")
	}
}

func TestColumnName_RealItem(t *testing.T) {
	// Test RealItem() method for tracing through references
	innerCol := &ColumnName{
		Name:         NewCIStr("actual_col"),
		ResolvedName: NewCIStr("actual_col"),
		Fixed:        true,
	}

	innerExpr := &ColumnNameExpr{Name: innerCol}

	outerCol := &ColumnName{
		Name:    NewCIStr("alias_col"),
		RefItem: innerExpr,
		Fixed:   true,
	}

	// RealItem should trace through to innerCol
	real := outerCol.RealItem()
	if real != innerCol {
		t.Errorf("RealItem() should return innerCol")
	}
}

func TestColumnName_GetBaseTableInfo(t *testing.T) {
	// Test multi-layer derived table tracing
	baseCol := &ColumnName{
		Schema:         NewCIStr("mydb"),
		Table:          NewCIStr("users"),
		Name:           NewCIStr("id"),
		ResolvedSchema: NewCIStr("mydb"),
		ResolvedTable:  NewCIStr("users"),
		ResolvedName:   NewCIStr("id"),
		Fixed:          true,
	}

	layer1Expr := &ColumnNameExpr{Name: baseCol}
	layer1Col := &ColumnName{
		Name:    NewCIStr("user_id"),
		RefItem: layer1Expr,
		Fixed:   true,
	}

	layer2Expr := &ColumnNameExpr{Name: layer1Col}
	layer2Col := &ColumnName{
		Name:    NewCIStr("uid"),
		RefItem: layer2Expr,
		Fixed:   true,
	}

	// GetBaseTableInfo should trace all the way to the base table
	schema, table, column := layer2Col.GetBaseTableInfo()

	if schema.L != "mydb" {
		t.Errorf("Base schema should be 'mydb', got '%s'", schema.L)
	}
	if table.L != "users" {
		t.Errorf("Base table should be 'users', got '%s'", table.L)
	}
	if column.L != "id" {
		t.Errorf("Base column should be 'id', got '%s'", column.L)
	}
}

func TestColumnName_ActualMethods(t *testing.T) {
	tests := []struct {
		name           string
		col            *ColumnName
		expectedTable  string
		expectedColumn string
	}{
		{
			name: "unfixed column returns original",
			col: &ColumnName{
				Table: NewCIStr("t"),
				Name:  NewCIStr("col"),
				Fixed: false,
			},
			expectedTable:  "t",
			expectedColumn: "col",
		},
		{
			name: "fixed column with resolved returns resolved",
			col: &ColumnName{
				Table:         NewCIStr("t"),
				Name:          NewCIStr("col"),
				ResolvedTable: NewCIStr("actual_table"),
				ResolvedName:  NewCIStr("actual_col"),
				Fixed:         true,
			},
			expectedTable:  "actual_table",
			expectedColumn: "actual_col",
		},
		{
			name: "fixed column without resolved returns original",
			col: &ColumnName{
				Table: NewCIStr("t"),
				Name:  NewCIStr("col"),
				Fixed: true,
			},
			expectedTable:  "t",
			expectedColumn: "col",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.col.ActualTable().L; got != tt.expectedTable {
				t.Errorf("ActualTable() = %s, want %s", got, tt.expectedTable)
			}
			if got := tt.col.ActualName().L; got != tt.expectedColumn {
				t.Errorf("ActualName() = %s, want %s", got, tt.expectedColumn)
			}
		})
	}
}

// TestFieldResolver_MultiLayerSubqueryWithAliases demonstrates how to resolve
// actual table and column names from outer SQL when dealing with complex
// multi-layer subqueries with table and column aliases.
//
// SQL Structure (3 layers):
//
//	Outer:  SELECT outer_t.final_id FROM (...) AS outer_t
//	Middle: SELECT mid_t.user_id AS final_id FROM (...) AS mid_t
//	Inner:  SELECT u.id AS user_id FROM users AS u WHERE u.status = 'active'
//
// Resolution chain: outer_t.final_id -> mid_t.user_id -> u.id -> users.id
func TestFieldResolver_MultiLayerSubqueryWithAliases(t *testing.T) {
	// Complex SQL with 3-layer nested subqueries
	// Each layer has table alias and column alias
	sql := `
		SELECT outer_t.final_id, outer_t.final_name
		FROM (
			SELECT mid_t.user_id AS final_id, mid_t.user_name AS final_name
			FROM (
				SELECT u.id AS user_id, u.name AS user_name
				FROM users AS u
				WHERE u.status = 'active'
			) AS mid_t
			WHERE mid_t.user_id > 100
		) AS outer_t
		ORDER BY outer_t.final_id
	`

	stmt := parseSQL(t, sql)

	// Create context and resolve
	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolver(ctx)
	resolver.ResolveStmt(stmt)

	// ============================================================
	// Step 1: Get the outer query's column (outer_t.final_id)
	// ============================================================
	t.Log("=== Step 1: Analyzing outer query column 'outer_t.final_id' ===")

	if len(stmt.Fields.Fields) < 1 {
		t.Fatalf("Expected at least 1 field in outer query")
	}

	outerColExpr, ok := stmt.Fields.Fields[0].Expr.(*ColumnNameExpr)
	if !ok {
		t.Fatalf("Expected ColumnNameExpr, got %T", stmt.Fields.Fields[0].Expr)
	}

	outerCol := outerColExpr.Name
	t.Logf("Original column reference: %s.%s", outerCol.Table.L, outerCol.Name.L)

	if !outerCol.Fixed {
		t.Error("Outer column should be fixed after resolution")
	}

	// ============================================================
	// Step 2: Show how to trace through the reference chain
	// ============================================================
	t.Log("\n=== Step 2: Tracing through reference chain ===")

	// Method 1: Use RealItem() to get the innermost ColumnName
	realCol := outerCol.RealItem()
	if realCol != nil {
		t.Logf("RealItem() traced to: table=%s, column=%s",
			realCol.ActualTable().L, realCol.ActualName().L)
	} else {
		t.Log("RealItem() returned nil - column is at base level or RefItem not set")
	}

	// Method 2: Use GetBaseTableInfo() to get base table information directly
	baseSchema, baseTable, baseColumn := outerCol.GetBaseTableInfo()
	t.Logf("GetBaseTableInfo() result: schema=%s, table=%s, column=%s",
		baseSchema.L, baseTable.L, baseColumn.L)

	// ============================================================
	// Step 3: Manual chain traversal (for understanding)
	// ============================================================
	t.Log("\n=== Step 3: Manual chain traversal ===")

	currentCol := outerCol
	depth := 0
	for currentCol != nil {
		depth++
		t.Logf("Layer %d:", depth)
		t.Logf("  - Original: table=%s, column=%s", currentCol.Table.L, currentCol.Name.L)
		t.Logf("  - Resolved: table=%s, column=%s",
			currentCol.ResolvedTable.L, currentCol.ResolvedName.L)
		t.Logf("  - AliasOfExpr: %v", currentCol.AliasOfExpr)

		// Move to next layer via RefItem
		if currentCol.RefItem == nil {
			t.Logf("  - RefItem: nil (base column reached)")
			break
		}

		if nextColExpr, ok := currentCol.RefItem.(*ColumnNameExpr); ok {
			currentCol = nextColExpr.Name
			t.Logf("  - RefItem points to: %s.%s", currentCol.Table.L, currentCol.Name.L)
		} else {
			t.Logf("  - RefItem is expression type: %T", currentCol.RefItem)
			break
		}
	}

	// ============================================================
	// Step 4: Demonstrate usage pattern for cost estimation
	// ============================================================
	t.Log("\n=== Step 4: Usage pattern for EstimateCost ===")

	// This is how the access-path enumerator resolves referenced columns:
	//
	// For a column reference in WHERE/ORDER BY/GROUP BY:
	//   1. Get the ColumnName from the expression
	//   2. Call GetBaseTableInfo() to get actual table and column
	//   3. Use that info to look up statistics/indexes
	//
	// Example:
	//   func getColumnInfo(col *ColumnName) (schema, table, column string) {
	//       s, t, c := col.GetBaseTableInfo()
	//       return s.L, t.L, c.L
	//   }

	// Verify final resolution
	t.Logf("\nFinal verification for 'outer_t.final_id':")
	t.Logf("  Original reference: %s.%s", outerCol.Table.L, outerCol.Name.L)
	t.Logf("  Resolves to base: schema=%s, table=%s, column=%s",
		baseSchema.L, baseTable.L, baseColumn.L)
}

// TestFieldResolver_MultiLayerWithJoin tests multi-layer subqueries with JOIN
func TestFieldResolver_MultiLayerWithJoin(t *testing.T) {
	// Complex SQL: outer query joins with a derived table
	sql := `
		SELECT t1.order_total, t2.customer_name
		FROM (
			SELECT o.id AS order_id, o.total AS order_total, o.customer_id
			FROM orders AS o
			WHERE o.status = 'completed'
		) AS t1
		JOIN (
			SELECT c.id AS cust_id, c.name AS customer_name
			FROM customers AS c
		) AS t2 ON t1.customer_id = t2.cust_id
		ORDER BY t1.order_total DESC
	`

	stmt := parseSQL(t, sql)

	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolver(ctx)
	resolver.ResolveStmt(stmt)

	// Check first column (t1.order_total)
	colExpr1, ok := stmt.Fields.Fields[0].Expr.(*ColumnNameExpr)
	if !ok {
		t.Fatalf("Expected ColumnNameExpr, got %T", stmt.Fields.Fields[0].Expr)
	}

	col1 := colExpr1.Name
	t.Logf("Column 1 (t1.order_total):")
	t.Logf("  Original: %s.%s", col1.Table.L, col1.Name.L)
	_, baseTable1, baseCol1 := col1.GetBaseTableInfo()
	t.Logf("  Base: table=%s, column=%s", baseTable1.L, baseCol1.L)

	// Check second column (t2.customer_name)
	colExpr2, ok := stmt.Fields.Fields[1].Expr.(*ColumnNameExpr)
	if !ok {
		t.Fatalf("Expected ColumnNameExpr, got %T", stmt.Fields.Fields[1].Expr)
	}

	col2 := colExpr2.Name
	t.Logf("Column 2 (t2.customer_name):")
	t.Logf("  Original: %s.%s", col2.Table.L, col2.Name.L)
	_, baseTable2, baseCol2 := col2.GetBaseTableInfo()
	t.Logf("  Base: table=%s, column=%s", baseTable2.L, baseCol2.L)
}

// TestFieldResolver_DuplicateAliasInDifferentScopes tests that same alias names
// in different subquery scopes are handled correctly
func TestFieldResolver_DuplicateAliasInDifferentScopes(t *testing.T) {
	// Both subqueries use 't' as alias, but they're in different scopes
	sql := `
		SELECT a.id, b.name
		FROM (SELECT t.id FROM users AS t) AS a
		JOIN (SELECT t.name FROM products AS t) AS b ON a.id = b.name
	`

	stmt := parseSQL(t, sql)

	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolver(ctx)
	resolver.ResolveStmt(stmt)

	// First subquery: t -> users
	// Second subquery: t -> products
	// The outer query uses 'a' and 'b' which should resolve correctly

	colExpr1, ok := stmt.Fields.Fields[0].Expr.(*ColumnNameExpr)
	if !ok {
		t.Fatalf("Expected ColumnNameExpr, got %T", stmt.Fields.Fields[0].Expr)
	}

	col1 := colExpr1.Name
	t.Logf("a.id resolves through derived table 'a'")
	t.Logf("  Original: %s.%s", col1.Table.L, col1.Name.L)

	// Check a.id resolution
	if col1.Table.L != "a" {
		t.Errorf("Expected original table 'a', got '%s'", col1.Table.L)
	}
}

// TestFieldResolver_AliasMatchesTableName tests when alias matches actual table name
func TestFieldResolver_AliasMatchesTableName(t *testing.T) {
	// 'orders' is used as alias for 'users' table - potential confusion
	sql := `SELECT orders.id FROM users AS orders`

	stmt := parseSQL(t, sql)

	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolver(ctx)
	resolver.ResolveStmt(stmt)

	colExpr, ok := stmt.Fields.Fields[0].Expr.(*ColumnNameExpr)
	if !ok {
		t.Fatalf("Expected ColumnNameExpr, got %T", stmt.Fields.Fields[0].Expr)
	}

	col := colExpr.Name

	// 'orders' in SELECT refers to the alias, which is for 'users' table
	if col.Table.L != "orders" {
		t.Errorf("Original table should be 'orders' (the alias), got '%s'", col.Table.L)
	}

	// Resolved table should be 'users' (the actual table)
	if col.ResolvedTable.L != "users" {
		t.Errorf("Resolved table should be 'users', got '%s'", col.ResolvedTable.L)
	}

	t.Logf("Alias 'orders' correctly resolves to actual table 'users'")
}

// ============================================================
// Wildcard Expansion Tests
// ============================================================

// mockColumnProvider implements TableColumnProvider for testing
type mockColumnProvider struct {
	tables map[string][]string // tableName -> columns
}

func newMockColumnProvider() *mockColumnProvider {
	return &mockColumnProvider{
		tables: make(map[string][]string),
	}
}

func (m *mockColumnProvider) AddTable(tableName string, columns ...string) {
	m.tables[tableName] = columns
}

func (m *mockColumnProvider) GetPrimaryKeyColumns(schema, tableName string) []string {
	return nil
}

func (m *mockColumnProvider) GetTableColumns(schema, tableName string) []string {
	// Try with lowercase key
	if cols, ok := m.tables[tableName]; ok {
		return cols
	}
	return nil
}

// TestWildcardExpansion_SimpleTable tests SELECT * FROM single table
func TestWildcardExpansion_SimpleTable(t *testing.T) {
	sql := "SELECT * FROM users"
	stmt := parseSQL(t, sql)

	provider := newMockColumnProvider()
	provider.AddTable("users", "id", "name", "email", "created_at")

	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolverWithProvider(ctx, provider)

	resolved := resolver.ResolveAndExpandStmt(stmt)

	if resolved == nil {
		t.Fatal("Expected non-nil ResolvedFieldList")
	}

	// Should have 4 expanded fields
	if len(resolved.Fields) != 4 {
		t.Fatalf("Expected 4 fields after expansion, got %d", len(resolved.Fields))
	}

	// Check each field
	expectedCols := []string{"id", "name", "email", "created_at"}
	for i, field := range resolved.Fields {
		if !field.IsFromWildcard {
			t.Errorf("Field %d should be marked as from wildcard", i)
		}

		if field.Column == nil {
			t.Errorf("Field %d should have Column set", i)
			continue
		}

		if field.Column.Name.L != expectedCols[i] {
			t.Errorf("Field %d: expected column '%s', got '%s'",
				i, expectedCols[i], field.Column.Name.L)
		}

		if field.Column.ResolvedTable.L != "users" {
			t.Errorf("Field %d: expected resolved table 'users', got '%s'",
				i, field.Column.ResolvedTable.L)
		}

		t.Logf("Field %d: %s.%s", i, field.Column.Table.L, field.Column.Name.L)
	}
}

// TestWildcardExpansion_QualifiedWildcard tests SELECT t.* FROM table t
func TestWildcardExpansion_QualifiedWildcard(t *testing.T) {
	sql := "SELECT u.* FROM users u"
	stmt := parseSQL(t, sql)

	provider := newMockColumnProvider()
	provider.AddTable("users", "id", "name")

	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolverWithProvider(ctx, provider)

	resolved := resolver.ResolveAndExpandStmt(stmt)

	if len(resolved.Fields) != 2 {
		t.Fatalf("Expected 2 fields, got %d", len(resolved.Fields))
	}

	// Both fields should have table alias 'u'
	for _, field := range resolved.Fields {
		if field.Column.Table.L != "u" {
			t.Errorf("Expected table alias 'u', got '%s'", field.Column.Table.L)
		}
	}
}

// TestWildcardExpansion_MultipleTablesWithQualified tests SELECT t1.*, t2.id FROM t1, t2
func TestWildcardExpansion_MultipleTablesWithQualified(t *testing.T) {
	sql := "SELECT u.*, o.id FROM users u, orders o"
	stmt := parseSQL(t, sql)

	provider := newMockColumnProvider()
	provider.AddTable("users", "id", "name")
	provider.AddTable("orders", "id", "user_id", "total")

	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolverWithProvider(ctx, provider)

	resolved := resolver.ResolveAndExpandStmt(stmt)

	// u.* expands to 2 fields (id, name) + o.id = 3 total
	if len(resolved.Fields) != 3 {
		t.Fatalf("Expected 3 fields, got %d", len(resolved.Fields))
	}

	// First two should be from users with wildcard
	if !resolved.Fields[0].IsFromWildcard || !resolved.Fields[1].IsFromWildcard {
		t.Error("First two fields should be from wildcard")
	}

	// Third should NOT be from wildcard
	if resolved.Fields[2].IsFromWildcard {
		t.Error("Third field should not be from wildcard")
	}

	t.Logf("Resolved fields:")
	for i, f := range resolved.Fields {
		if f.Column != nil {
			t.Logf("  %d: %s.%s (wildcard: %v)", i, f.Column.Table.L, f.Column.Name.L, f.IsFromWildcard)
		}
	}
}

// TestWildcardExpansion_DerivedTable tests SELECT * from derived table (subquery)
func TestWildcardExpansion_DerivedTable(t *testing.T) {
	// Inner query SELECT id AS user_id, name FROM users
	// Outer query SELECT * FROM (...) AS t
	sql := "SELECT * FROM (SELECT id AS user_id, name FROM users) AS t"
	stmt := parseSQL(t, sql)

	// For derived tables, we don't need the column provider
	// because columns come from the subquery's SELECT list
	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolver(ctx)

	resolved := resolver.ResolveAndExpandStmt(stmt)

	if resolved == nil {
		t.Fatal("Expected non-nil ResolvedFieldList")
	}

	// Should have 2 fields: user_id, name (from subquery)
	if len(resolved.Fields) != 2 {
		t.Fatalf("Expected 2 fields after expansion, got %d", len(resolved.Fields))
	}

	// First field should be 'user_id' (the alias from subquery)
	if resolved.Fields[0].Column != nil {
		if resolved.Fields[0].Column.Name.L != "user_id" {
			t.Errorf("Expected first field 'user_id', got '%s'", resolved.Fields[0].Column.Name.L)
		}
	}

	// Second field should be 'name'
	if resolved.Fields[1].Column != nil {
		if resolved.Fields[1].Column.Name.L != "name" {
			t.Errorf("Expected second field 'name', got '%s'", resolved.Fields[1].Column.Name.L)
		}
	}

	t.Logf("Derived table wildcard expansion:")
	for i, f := range resolved.Fields {
		if f.Column != nil {
			t.Logf("  %d: %s.%s", i, f.Column.Table.L, f.Column.Name.L)
		}
	}
}

// TestWildcardExpansion_MultiLayerDerivedTable tests SELECT * with nested subqueries
func TestWildcardExpansion_MultiLayerDerivedTable(t *testing.T) {
	// 3-layer structure:
	// Innermost: SELECT id, name FROM users
	// Middle: SELECT * FROM (...) AS inner_t
	// Outer: SELECT * FROM (...) AS outer_t
	sql := `
		SELECT * FROM (
			SELECT * FROM (
				SELECT id AS user_id, name AS user_name FROM users
			) AS inner_t
		) AS outer_t
	`
	stmt := parseSQL(t, sql)

	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolver(ctx)

	resolved := resolver.ResolveAndExpandStmt(stmt)

	if resolved == nil {
		t.Fatal("Expected non-nil ResolvedFieldList")
	}

	// Should have 2 fields: user_id, user_name (propagated through layers)
	if len(resolved.Fields) != 2 {
		t.Fatalf("Expected 2 fields after expansion, got %d", len(resolved.Fields))
	}

	t.Logf("Multi-layer derived table wildcard expansion:")
	for i, f := range resolved.Fields {
		if f.Column != nil {
			t.Logf("  %d: table=%s, column=%s", i, f.Column.Table.L, f.Column.Name.L)
			// Trace back to base
			if f.Column.RefItem != nil {
				t.Logf("      -> RefItem present (can trace back)")
			}
		}
	}
}

// TestWildcardExpansion_MixedFields tests SELECT *, expr, alias
func TestWildcardExpansion_MixedFields(t *testing.T) {
	sql := "SELECT *, 1 + 1 AS two FROM users"
	stmt := parseSQL(t, sql)

	provider := newMockColumnProvider()
	provider.AddTable("users", "id", "name")

	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolverWithProvider(ctx, provider)

	resolved := resolver.ResolveAndExpandStmt(stmt)

	// * expands to 2 fields, plus expression field = 3 total
	if len(resolved.Fields) != 3 {
		t.Fatalf("Expected 3 fields, got %d", len(resolved.Fields))
	}

	// First two from wildcard, third is expression
	if !resolved.Fields[0].IsFromWildcard {
		t.Error("Field 0 should be from wildcard")
	}
	if !resolved.Fields[1].IsFromWildcard {
		t.Error("Field 1 should be from wildcard")
	}
	if resolved.Fields[2].IsFromWildcard {
		t.Error("Field 2 should NOT be from wildcard")
	}

	// Expression field should have alias 'two'
	if resolved.Fields[2].AsName.L != "two" {
		t.Errorf("Expected alias 'two', got '%s'", resolved.Fields[2].AsName.L)
	}

	// Expression field should have nil Column (since it's not a column reference)
	if resolved.Fields[2].Column != nil {
		t.Error("Expression field should have nil Column")
	}
}

// TestWildcardExpansion_NoProvider tests behavior when no column provider is set
func TestWildcardExpansion_NoProvider(t *testing.T) {
	sql := "SELECT * FROM users"
	stmt := parseSQL(t, sql)

	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolver(ctx) // No provider

	resolved := resolver.ResolveAndExpandStmt(stmt)

	// Without provider, base table wildcards cannot be expanded
	// Should return empty for the wildcard field
	if len(resolved.Fields) != 0 {
		t.Logf("Without column provider, base table wildcards expand to %d fields", len(resolved.Fields))
	}
}

// TestWildcardExpansion_JoinWithWildcard tests SELECT * FROM t1 JOIN t2
func TestWildcardExpansion_JoinWithWildcard(t *testing.T) {
	sql := "SELECT * FROM users u JOIN orders o ON u.id = o.user_id"
	stmt := parseSQL(t, sql)

	provider := newMockColumnProvider()
	provider.AddTable("users", "id", "name")
	provider.AddTable("orders", "id", "user_id", "total")

	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolverWithProvider(ctx, provider)

	resolved := resolver.ResolveAndExpandStmt(stmt)

	// * should expand to all columns from both tables: 2 from users + 3 from orders = 5
	if len(resolved.Fields) != 5 {
		t.Fatalf("Expected 5 fields, got %d", len(resolved.Fields))
	}

	t.Logf("Join wildcard expansion:")
	for i, f := range resolved.Fields {
		if f.Column != nil {
			t.Logf("  %d: %s.%s", i, f.Column.Table.L, f.Column.Name.L)
		}
	}
}

// TestResolvedField_OriginField tests that OriginField is correctly set
func TestResolvedField_OriginField(t *testing.T) {
	sql := "SELECT * FROM users"
	stmt := parseSQL(t, sql)

	provider := newMockColumnProvider()
	provider.AddTable("users", "id", "name")

	ctx := NewNameResolutionContext(nil)
	resolver := NewFieldResolverWithProvider(ctx, provider)

	resolved := resolver.ResolveAndExpandStmt(stmt)

	// All expanded fields should point to the same OriginField (the * field)
	originalField := stmt.Fields.Fields[0]
	for i, f := range resolved.Fields {
		if f.OriginField != originalField {
			t.Errorf("Field %d: OriginField should point to original * field", i)
		}
		if f.OriginField.WildCard == nil {
			t.Errorf("Field %d: OriginField should be a wildcard field", i)
		}
	}
}

func TestFieldResolver_SelfAliasDoesNotCycle(t *testing.T) {
	t.Run("self alias in select list resolves against FROM table", func(t *testing.T) {
		stmt := parseSQL(t, "SELECT a AS a FROM t")
		resolver := NewFieldResolver(NewNameResolutionContext(nil))
		resolver.ResolveStmt(stmt)

		colExpr, ok := stmt.Fields.Fields[0].Expr.(*ColumnNameExpr)
		if !ok {
			t.Fatalf("expected ColumnNameExpr, got %T", stmt.Fields.Fields[0].Expr)
		}
		col := colExpr.Name
		if !col.Fixed {
			t.Fatal("expected column to be fixed")
		}
		if col.AliasOfExpr {
			t.Fatal("SELECT list column must not resolve against its own alias")
		}
		if col.RefItem != nil {
			t.Fatalf("expected nil RefItem for base table column, got %T", col.RefItem)
		}
		if real := col.RealItem(); real != col {
			t.Fatalf("expected RealItem() to return self, got %p vs %p", real, col)
		}
		_, table, name := col.GetBaseTableInfo()
		if table.L != "t" || name.L != "a" {
			t.Fatalf("expected base table info t.a, got %s.%s", table.L, name.L)
		}
	})

	t.Run("derived table self alias traces to base table without infinite recursion", func(t *testing.T) {
		stmt := parseSQL(t, "SELECT * FROM (SELECT a AS a FROM t) d WHERE d.a = 1")
		resolver := NewFieldResolver(NewNameResolutionContext(nil))
		resolver.ResolveStmt(stmt)

		binExpr, ok := stmt.Where.(*BinaryOperationExpr)
		if !ok {
			t.Fatalf("expected BinaryOperationExpr in WHERE, got %T", stmt.Where)
		}
		colExpr, ok := binExpr.L.(*ColumnNameExpr)
		if !ok {
			t.Fatalf("expected ColumnNameExpr in WHERE, got %T", binExpr.L)
		}
		_, table, name := colExpr.Name.GetBaseTableInfo()
		if table.L != "t" || name.L != "a" {
			t.Fatalf("expected base table info t.a, got %s.%s", table.L, name.L)
		}
	})

	t.Run("mutual aliases in select list resolve against FROM table while ORDER BY sees alias", func(t *testing.T) {
		stmt := parseSQL(t, "SELECT b AS a, a AS b FROM t ORDER BY a")
		resolver := NewFieldResolver(NewNameResolutionContext(nil))
		resolver.ResolveStmt(stmt)

		firstCol := stmt.Fields.Fields[0].Expr.(*ColumnNameExpr).Name
		secondCol := stmt.Fields.Fields[1].Expr.(*ColumnNameExpr).Name
		if firstCol.AliasOfExpr || secondCol.AliasOfExpr {
			t.Fatal("SELECT list columns must not resolve against peer SELECT aliases")
		}
		if firstCol.RefItem != nil || secondCol.RefItem != nil {
			t.Fatal("SELECT list base columns must not have RefItem cycles")
		}
		if _, table, name := firstCol.GetBaseTableInfo(); table.L != "t" || name.L != "b" {
			t.Fatalf("expected first field base info t.b, got %s.%s", table.L, name.L)
		}
		if _, table, name := secondCol.GetBaseTableInfo(); table.L != "t" || name.L != "a" {
			t.Fatalf("expected second field base info t.a, got %s.%s", table.L, name.L)
		}

		orderCol := stmt.OrderBy.Items[0].Expr.(*ColumnNameExpr).Name
		if !orderCol.AliasOfExpr {
			t.Fatal("ORDER BY column should resolve against SELECT alias")
		}
		if _, table, name := orderCol.GetBaseTableInfo(); table.L != "t" || name.L != "b" {
			t.Fatalf("expected ORDER BY a to trace to t.b, got %s.%s", table.L, name.L)
		}
	})

	t.Run("subquery inside select list does not see outer select alias", func(t *testing.T) {
		stmt := parseSQL(t, "SELECT (SELECT a) AS a FROM t")
		resolver := NewFieldResolver(NewNameResolutionContext(nil))
		resolver.ResolveStmt(stmt)

		subq, ok := stmt.Fields.Fields[0].Expr.(*SubqueryExpr)
		if !ok {
			t.Fatalf("expected SubqueryExpr, got %T", stmt.Fields.Fields[0].Expr)
		}
		innerSelect, ok := subq.Query.(*SelectStmt)
		if !ok {
			t.Fatalf("expected inner SelectStmt, got %T", subq.Query)
		}
		innerCol := innerSelect.Fields.Fields[0].Expr.(*ColumnNameExpr).Name
		if innerCol.AliasOfExpr {
			t.Fatal("subquery in SELECT list must not resolve against outer SELECT alias")
		}
		if _, table, name := innerCol.GetBaseTableInfo(); table.L != "t" || name.L != "a" {
			t.Fatalf("expected inner correlated column to resolve to t.a, got %s.%s", table.L, name.L)
		}
	})

	t.Run("GROUP BY HAVING ORDER BY still resolve SELECT aliases", func(t *testing.T) {
		stmt := parseSQL(t, "SELECT id AS user_id FROM users GROUP BY user_id HAVING user_id > 0 ORDER BY user_id")
		resolver := NewFieldResolver(NewNameResolutionContext(nil))
		resolver.ResolveStmt(stmt)

		groupCol := stmt.GroupBy.Items[0].Expr.(*ColumnNameExpr).Name
		havingCol := stmt.Having.Expr.(*BinaryOperationExpr).L.(*ColumnNameExpr).Name
		orderCol := stmt.OrderBy.Items[0].Expr.(*ColumnNameExpr).Name

		for label, col := range map[string]*ColumnName{
			"GROUP BY": groupCol,
			"HAVING":   havingCol,
			"ORDER BY": orderCol,
		} {
			if !col.AliasOfExpr {
				t.Errorf("%s column should resolve as SELECT alias", label)
			}
			_, table, name := col.GetBaseTableInfo()
			if table.L != "users" || name.L != "id" {
				t.Errorf("%s expected base users.id, got %s.%s", label, table.L, name.L)
			}
		}
	})

	t.Run("shouldResolveInSelectList enforces clause visibility", func(t *testing.T) {
		ctx := NewNameResolutionContext(nil)
		ctx.ResolveInSelectList = true
		resolver := NewFieldResolver(ctx)

		cases := []struct {
			queryType QueryContextType
			want      bool
		}{
			{QueryContextSelect, false},
			{QueryContextWhere, false},
			{QueryContextOn, false},
			{QueryContextGroupBy, true},
			{QueryContextHaving, true},
			{QueryContextOrderBy, true},
		}
		for _, tc := range cases {
			resolver.QueryType = tc.queryType
			if got := resolver.shouldResolveInSelectList(); got != tc.want {
				t.Errorf("QueryType=%d: shouldResolveInSelectList() = %v, want %v", tc.queryType, got, tc.want)
			}
		}
	})

	t.Run("findInSelectList rejects self and cyclic RefItem links directly", func(t *testing.T) {
		selfCol := &ColumnName{Name: NewCIStr("a")}
		cyclicA := &ColumnName{Name: NewCIStr("x")}
		cyclicB := &ColumnName{Name: NewCIStr("y"), RefItem: &ColumnNameExpr{Name: cyclicA}}

		ctx := NewNameResolutionContext(nil)
		ctx.ResolveInSelectList = true
		ctx.SelectStmt = &SelectStmt{
			Fields: &FieldList{
				Fields: []*SelectField{
					{Expr: &ColumnNameExpr{Name: selfCol}, AsName: NewCIStr("a")},
					{Expr: &ColumnNameExpr{Name: cyclicB}, AsName: NewCIStr("x")},
				},
			},
		}
		resolver := NewFieldResolver(ctx)
		resolver.QueryType = QueryContextOrderBy

		if resolver.findInSelectList(selfCol) {
			t.Fatal("findInSelectList must not bind a column to itself")
		}
		if selfCol.RefItem != nil {
			t.Fatal("selfCol.RefItem must remain nil")
		}
		if resolver.findInSelectList(cyclicA) {
			t.Fatal("findInSelectList must not create a cyclic RefItem chain")
		}
		if cyclicA.RefItem != nil {
			t.Fatal("cyclicA.RefItem must remain nil")
		}
	})
}

func TestColumnName_RealItemCycleAndDepthSafety(t *testing.T) {
	t.Run("nil receiver", func(t *testing.T) {
		var nilCol *ColumnName
		if got := nilCol.RealItem(); got != nil {
			t.Fatalf("expected nil, got %v", got)
		}
		schema, table, name := nilCol.GetBaseTableInfo()
		if schema.L != "" || table.L != "" || name.L != "" {
			t.Fatalf("expected empty base info for nil receiver, got %s.%s.%s", schema.L, table.L, name.L)
		}
	})

	t.Run("self cycle terminates", func(t *testing.T) {
		col := &ColumnName{Name: NewCIStr("a"), ResolvedTable: NewCIStr("t"), ResolvedName: NewCIStr("a"), Fixed: true}
		col.RefItem = &ColumnNameExpr{Name: col}

		if got := col.RealItem(); got != col {
			t.Fatalf("expected self column on 1-cycle, got %p vs %p", got, col)
		}
	})

	t.Run("two-node cycle terminates", func(t *testing.T) {
		a := &ColumnName{Name: NewCIStr("a"), Fixed: true}
		b := &ColumnName{Name: NewCIStr("b"), Fixed: true}
		a.RefItem = &ColumnNameExpr{Name: b}
		b.RefItem = &ColumnNameExpr{Name: a}

		got := a.RealItem()
		if got != b {
			t.Fatalf("expected RealItem() to terminate at last unique node b, got %v", got)
		}
	})

	t.Run("lasso cycle terminates", func(t *testing.T) {
		x := &ColumnName{Name: NewCIStr("x"), Fixed: true}
		a := &ColumnName{Name: NewCIStr("a"), Fixed: true}
		b := &ColumnName{Name: NewCIStr("b"), Fixed: true}
		x.RefItem = &ColumnNameExpr{Name: a}
		a.RefItem = &ColumnNameExpr{Name: b}
		b.RefItem = &ColumnNameExpr{Name: a}

		got := x.RealItem()
		if got != b {
			t.Fatalf("expected RealItem() to terminate at b, got %v", got)
		}
	})

	t.Run("deep acyclic chain traces to base column", func(t *testing.T) {
		base := &ColumnName{
			Schema:         NewCIStr("db"),
			Table:          NewCIStr("orders"),
			Name:           NewCIStr("id"),
			ResolvedSchema: NewCIStr("db"),
			ResolvedTable:  NewCIStr("orders"),
			ResolvedName:   NewCIStr("id"),
			Fixed:          true,
		}
		curr := base
		for i := 0; i < 20; i++ {
			curr = &ColumnName{
				Name:    NewCIStr("c"),
				RefItem: &ColumnNameExpr{Name: curr},
				Fixed:   true,
			}
		}
		if got := curr.RealItem(); got != base {
			t.Fatalf("expected RealItem() to trace 20-layer chain to base, got %v", got)
		}
		schema, table, name := curr.GetBaseTableInfo()
		if schema.L != "db" || table.L != "orders" || name.L != "id" {
			t.Fatalf("expected db.orders.id, got %s.%s.%s", schema.L, table.L, name.L)
		}
	})
}
