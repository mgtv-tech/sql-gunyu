package explain

import (
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	tidbparser "github.com/pingcap/tidb/pkg/parser"
	_ "github.com/pingcap/tidb/pkg/parser/test_driver"
)

// parseSQLForTest 解析 SQL 语句用于测试
func parseSQLForTest(t *testing.T, sql string) parser.StmtNode {
	p := tidbparser.New()
	stmts, _, err := p.Parse(sql, "", "")
	if err != nil {
		t.Fatalf("Failed to parse SQL: %v\nQuery: %s", err, sql)
	}
	if len(stmts) == 0 {
		t.Fatalf("No statement parsed from query: %s", sql)
	}
	return parser.ConvertTiDBStmtToCustom(stmts[0])
}

// mockColumnProvider 测试用的列提供器
type mockColumnProvider struct {
	tables map[string][]string
}

func newMockColumnProvider() *mockColumnProvider {
	return &mockColumnProvider{
		tables: map[string][]string{
			"users":  {"id", "name", "age", "city", "email"},
			"orders": {"id", "user_id", "amount", "created_at"},
			"t1":     {"a", "b", "c"},
			"t2":     {"x", "y", "z"},
			"t3":     {"d", "e"},
		},
	}
}

func (p *mockColumnProvider) GetTableColumns(schema, tableName string) []string {
	return p.tables[tableName]
}

func (p *mockColumnProvider) GetPrimaryKeyColumns(schema, tableName string) []string {
	return nil
}

func TestBuildVirtualTable_SimpleSelect(t *testing.T) {
	sql := "SELECT id, name FROM users WHERE age > 18"
	stmt := parseSQLForTest(t, sql)

	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider())

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// 验证基本结构
	if vt.Type != VTablePhysical {
		t.Errorf("expected VTablePhysical, got %v", vt.Type)
	}
	if vt.GetRealNameL() != "users" {
		t.Errorf("expected RealName 'users', got %s", vt.RealName)
	}

	// 验证 SELECT 字段
	if vt.SelectFields.Len() != 2 {
		t.Errorf("expected 2 select fields, got %d", vt.SelectFields.Len())
	}

	// 验证 WHERE 字段
	if vt.WhereFields.Len() != 1 {
		t.Errorf("expected 1 where field, got %d", vt.WhereFields.Len())
	}

	// 验证 WHERE DNF
	if vt.WhereDNF == nil {
		t.Error("expected WhereDNF not nil")
	}
}

func TestBuildVirtualTable_SelectStar(t *testing.T) {
	sql := "SELECT * FROM users"
	stmt := parseSQLForTest(t, sql)

	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider())

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// SELECT * 应该被展开为所有列
	if vt.SelectFields.Len() != 5 {
		t.Errorf("expected 5 select fields after * expansion, got %d", vt.SelectFields.Len())
	}
}

func TestBuildVirtualTable_Join(t *testing.T) {
	sql := "SELECT u.id, o.amount FROM users u LEFT JOIN orders o ON u.id = o.user_id WHERE u.age > 18"
	stmt := parseSQLForTest(t, sql)

	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider())

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// 验证是 JOIN 类型
	if vt.Type != VTableJoin {
		t.Errorf("expected VTableJoin, got %v", vt.Type)
	}

	// 验证 JOIN 信息
	if vt.JoinInfo == nil {
		t.Fatal("expected JoinInfo not nil")
	}
	if vt.JoinInfo.JoinType != parser.LeftJoin {
		t.Errorf("expected LeftJoin, got %v", vt.JoinInfo.JoinType)
	}

	// 验证子表数量
	if len(vt.Children) != 2 {
		t.Errorf("expected 2 children, got %d", len(vt.Children))
	}

	// 验证 JOIN 字段
	if vt.JoinFields.IsEmpty() {
		t.Error("expected JoinFields not empty")
	}
}

func TestBuildVirtualTable_Subquery(t *testing.T) {
	sql := "SELECT * FROM (SELECT id, name FROM users WHERE age > 18) sub WHERE sub.name = 'test'"
	stmt := parseSQLForTest(t, sql)

	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider())

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// 验证有子表
	if len(vt.Children) != 1 {
		t.Errorf("expected 1 child, got %d", len(vt.Children))
	}

	// 子表应该是子查询
	child := vt.Children[0]
	if child.Type != VTablePhysical {
		t.Errorf("expected child to be VTablePhysical (from users), got %v", child.Type)
	}
}

func TestBuildVirtualTable_Union(t *testing.T) {
	sql := "SELECT id, name FROM users UNION SELECT id, name FROM orders"
	stmt := parseSQLForTest(t, sql)

	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider())

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// 验证是 UNION 类型
	if vt.Type != VTableUnion {
		t.Errorf("expected VTableUnion, got %v", vt.Type)
	}

	// 验证子表数量
	if len(vt.Children) != 2 {
		t.Errorf("expected 2 children, got %d", len(vt.Children))
	}
}

func TestBuildVirtualTable_WhereSubquery(t *testing.T) {
	sql := "SELECT * FROM users WHERE id IN (SELECT user_id FROM orders WHERE amount > 100)"
	stmt := parseSQLForTest(t, sql)

	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider())

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// 验证 WHERE 子查询
	if len(vt.WhereSubs) != 1 {
		t.Errorf("expected 1 where subquery, got %d", len(vt.WhereSubs))
	}
}

func TestBuildVirtualTable_OrderGroupBy(t *testing.T) {
	sql := "SELECT age, COUNT(*) as cnt FROM users GROUP BY age ORDER BY cnt DESC"
	stmt := parseSQLForTest(t, sql)

	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider())

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// 验证 GROUP BY 字段
	if vt.GroupFields.Len() != 1 {
		t.Errorf("expected 1 group field, got %d", vt.GroupFields.Len())
	}

	// 验证 ORDER BY 字段
	if vt.OrderFields.Len() != 1 {
		t.Errorf("expected 1 order field, got %d", vt.OrderFields.Len())
	}

	// 验证阻止下推标志
	if !vt.BlockPushdown.HasFlag(VBlockGroupBy) {
		t.Error("expected VBlockGroupBy flag")
	}
	if !vt.BlockPushdown.HasFlag(VBlockAggregate) {
		t.Error("expected VBlockAggregate flag")
	}
}

func TestVirtualFieldSet_FindByTableCol(t *testing.T) {
	set := NewVirtualFieldSet()

	col1 := &parser.ColumnName{
		Table:         parser.NewCIStr("users"),
		Name:          parser.NewCIStr("id"),
		ResolvedTable: parser.NewCIStr("users"),
		ResolvedName:  parser.NewCIStr("id"),
	}
	col2 := &parser.ColumnName{
		Table:         parser.NewCIStr("users"),
		Name:          parser.NewCIStr("name"),
		ResolvedTable: parser.NewCIStr("users"),
		ResolvedName:  parser.NewCIStr("name"),
	}

	set.Add(NewVirtualField(col1, VFieldSelect))
	set.Add(NewVirtualField(col2, VFieldSelect))

	// 测试按 table.col 查找
	f := set.FindByTableCol("users", "id")
	if f == nil {
		t.Error("expected to find users.id")
	}
	if f.Name() != "id" {
		t.Errorf("expected name 'id', got %s", f.Name())
	}

	// 测试不存在的列
	f = set.FindByTableCol("users", "email")
	if f != nil {
		t.Error("expected nil for non-existent column")
	}
}

func TestVirtualFieldSet_FilterByType(t *testing.T) {
	set := NewVirtualFieldSet()

	col := &parser.ColumnName{
		Name:         parser.NewCIStr("id"),
		ResolvedName: parser.NewCIStr("id"),
	}

	f1 := NewVirtualField(col, VFieldSelect)
	f2 := NewVirtualField(col, VFieldWhere)
	f3 := NewVirtualField(col, VFieldOrder)

	set.Add(f1)
	set.Add(f2)
	set.Add(f3)

	// 过滤 SELECT 字段
	filtered := set.FilterByType(VFieldSelect)
	if filtered.Len() != 1 {
		t.Errorf("expected 1 select field, got %d", filtered.Len())
	}

	// 过滤 WHERE 字段
	filtered = set.FilterByType(VFieldWhere)
	if filtered.Len() != 1 {
		t.Errorf("expected 1 where field, got %d", filtered.Len())
	}
}

func TestPushdownChecker_CanPushdownWhere(t *testing.T) {
	checker := NewPushdownChecker()

	// 创建父子虚拟表
	parent := NewVirtualTable(parser.NewCIStr("parent"), VTableSubquery, nil)
	child := NewVirtualTable(parser.NewCIStr("child"), VTableSubquery, nil)
	parent.AddChild(child)

	col := &parser.ColumnName{
		Table:         parser.NewCIStr("child"),
		Name:          parser.NewCIStr("col"),
		ResolvedTable: parser.NewCIStr("child"),
		ResolvedName:  parser.NewCIStr("col"),
	}
	field := NewVirtualField(col, VFieldWhere)

	// 无阻止标志时可以下推
	if !checker.CanPushdownWhere(parent, child, field) {
		t.Error("expected can pushdown when no block flags")
	}

	// 有 DISTINCT 时不能下推
	child.SetBlockFlag(VBlockDistinct)
	if checker.CanPushdownWhere(parent, child, field) {
		t.Error("expected cannot pushdown when child has DISTINCT")
	}

	// 清除 DISTINCT
	child.ClearBlockFlag(VBlockDistinct)

	// UNION 不能下推
	child.Type = VTableUnion
	if checker.CanPushdownWhere(parent, child, field) {
		t.Error("expected cannot pushdown to UNION")
	}
}

func TestPushdownChecker_LeftJoin(t *testing.T) {
	checker := NewPushdownChecker()

	// 创建 LEFT JOIN
	parent := NewVirtualTable(parser.NewCIStr("join"), VTableJoin, nil)
	parent.JoinInfo = &VirtualJoinInfo{
		JoinType: parser.LeftJoin,
	}

	left := NewVirtualTable(parser.NewCIStr("left"), VTablePhysical, nil)
	left.RealName = parser.NewCIStr("t1")
	right := NewVirtualTable(parser.NewCIStr("right"), VTablePhysical, nil)
	right.RealName = parser.NewCIStr("t2")

	parent.AddChild(left)
	parent.AddChild(right)

	// 左表的字段可以下推
	leftCol := &parser.ColumnName{
		Table:         parser.NewCIStr("left"),
		Name:          parser.NewCIStr("col"),
		ResolvedTable: parser.NewCIStr("t1"),
		ResolvedName:  parser.NewCIStr("col"),
	}
	leftField := NewVirtualField(leftCol, VFieldWhere)

	if !checker.CanPushdownWhere(parent, left, leftField) {
		t.Error("expected can pushdown to left table in LEFT JOIN")
	}

	// 右表的非 NULL-rejected 字段不能下推
	rightCol := &parser.ColumnName{
		Table:         parser.NewCIStr("right"),
		Name:          parser.NewCIStr("col"),
		ResolvedTable: parser.NewCIStr("t2"),
		ResolvedName:  parser.NewCIStr("col"),
	}
	rightField := NewVirtualField(rightCol, VFieldWhere)
	// 设置为非 NULL-rejected（如 IS NULL 条件）
	rightField.Expr = &parser.IsNullExpr{}

	if checker.CanPushdownWhere(parent, right, rightField) {
		t.Error("expected cannot pushdown non-null-rejected to right table in LEFT JOIN")
	}
}

func TestVirtualTable_Walk(t *testing.T) {
	// 创建嵌套结构
	root := NewVirtualTable(parser.NewCIStr("root"), VTableSubquery, nil)
	child1 := NewVirtualTable(parser.NewCIStr("child1"), VTablePhysical, nil)
	child2 := NewVirtualTable(parser.NewCIStr("child2"), VTablePhysical, nil)
	grandchild := NewVirtualTable(parser.NewCIStr("grandchild"), VTablePhysical, nil)

	child1.AddChild(grandchild)
	root.AddChild(child1)
	root.AddChild(child2)

	// 遍历计数
	count := 0
	root.Walk(func(vt *VirtualTable) bool {
		count++
		return true
	})

	if count != 4 {
		t.Errorf("expected 4 tables in walk, got %d", count)
	}
}

func TestVirtualTable_AllPhysicalTables(t *testing.T) {
	// 创建混合结构
	root := NewVirtualTable(parser.NewCIStr("root"), VTableJoin, nil)
	phys1 := NewVirtualTable(parser.NewCIStr("t1"), VTablePhysical, nil)
	phys2 := NewVirtualTable(parser.NewCIStr("t2"), VTablePhysical, nil)
	sub := NewVirtualTable(parser.NewCIStr("sub"), VTableSubquery, nil)
	phys3 := NewVirtualTable(parser.NewCIStr("t3"), VTablePhysical, nil)

	sub.AddChild(phys3)
	root.AddChild(phys1)
	root.AddChild(phys2)
	root.AddChild(sub)

	physTables := root.AllPhysicalTables()
	if len(physTables) != 3 {
		t.Errorf("expected 3 physical tables, got %d", len(physTables))
	}
}

func TestPushdownChecker_WhereDNFPushdown(t *testing.T) {
	sql := "SELECT * FROM (SELECT * FROM users u1 where u1.age > 18) u WHERE u.name = 'test'"
	stmt := parseSQLForTest(t, sql)

	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider())

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// 验证父表有 WhereDNF
	if vt.WhereDNF == nil {
		t.Fatal("expected parent WhereDNF not nil")
	}
	if len(vt.WhereDNF.Conjuncts) == 0 {
		t.Fatal("expected parent WhereDNF has conjuncts")
	}

	// 验证子表收到了下推的 WhereDNF
	if len(vt.Children) == 0 {
		t.Fatal("expected children")
	}

	child := vt.Children[0]
	// 子表应该收到下推的条件
	if child.WhereFields.IsEmpty() {
		t.Error("expected child WhereFields not empty after pushdown")
	}
}

func TestPushdownChecker_WhereDNFPushdown_Join(t *testing.T) {
	// 测试 JOIN 场景的 DNF 下推
	sql := "SELECT * FROM users u INNER JOIN orders o ON u.id = o.user_id WHERE u.age > 18 AND o.amount > 100"
	stmt := parseSQLForTest(t, sql)

	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider())

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	// 验证是 JOIN 类型
	if vt.Type != VTableJoin {
		t.Errorf("expected VTableJoin, got %v", vt.Type)
	}

	// 验证父表有 WhereDNF
	if vt.WhereDNF == nil {
		t.Fatal("expected WhereDNF not nil")
	}

	// 验证两个子表都收到了对应的下推条件
	if len(vt.Children) != 2 {
		t.Fatalf("expected 2 children, got %d", len(vt.Children))
	}

	// 检查左表（users）的下推条件
	leftChild := vt.Children[0]
	if leftChild.WhereFields.IsEmpty() {
		t.Error("expected left child (users) WhereFields not empty")
	}

	// 检查右表（orders）的下推条件
	rightChild := vt.Children[1]
	if rightChild.WhereFields.IsEmpty() {
		t.Error("expected right child (orders) WhereFields not empty")
	}
}

func TestPushdownChecker_WhereDNFPushdown_LeftJoin(t *testing.T) {
	// 测试 LEFT JOIN 场景：只能下推到左表
	sql := "SELECT * FROM users u LEFT JOIN orders o ON u.id = o.user_id WHERE u.age > 18"
	stmt := parseSQLForTest(t, sql)

	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider())

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	if vt.Type != VTableJoin {
		t.Errorf("expected VTableJoin, got %v", vt.Type)
	}

	if len(vt.Children) != 2 {
		t.Fatalf("expected 2 children, got %d", len(vt.Children))
	}

	// 左表应该收到下推条件
	leftChild := vt.Children[0]
	if leftChild.WhereFields.IsEmpty() {
		t.Error("expected left child WhereFields not empty in LEFT JOIN")
	}
}
