package explain

import (
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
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
			"users":       {"id", "name", "age", "city", "email"},
			"orders":      {"id", "user_id", "amount", "created_at"},
			"order_items": {"id", "order_id", "sku", "qty", "price", "created_at"},
			"t1":          {"a", "b", "c"},
			"t2":          {"x", "y", "z"},
			"t3":          {"d", "e"},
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
	// postProcess 会将 WHERE 中缺失但可下推的列补充到 SelectFields
	if vt.SelectFields.Len() != 3 {
		t.Errorf("expected 3 select fields (id,name + where column), got %d", vt.SelectFields.Len())
	}

	// 验证 WHERE 字段
	if vt.WhereFields.Len() != 1 {
		t.Errorf("expected 1 where field, got %d", vt.WhereFields.Len())
	}
	whereField := vt.WhereFields.All()[0]
	if whereField.Column == nil || whereField.Column.ResolvedName.L == "" {
		t.Error("expected WHERE column to have resolved name")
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

func TestBuildVirtualTable_OrderByAggregateAliasKeepsOnlyPhysicalDependencies(t *testing.T) {
	sql := "SELECT sku, SUM(qty * price) AS item_total FROM order_items WHERE qty >= 2 AND price >= 10 GROUP BY sku ORDER BY item_total DESC"
	stmt := parseSQLForTest(t, sql)

	vt, err := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider()).
		BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	if vt.OrderFields.Len() != 1 {
		t.Fatalf("expected one ORDER BY field, got %d", vt.OrderFields.Len())
	}
	orderField := vt.OrderFields.All()[0]
	if orderField.Column != nil || !orderField.IsExpr {
		t.Fatalf("aggregate alias must remain an expression, got %#v", orderField)
	}
	if vt.AllColumns.Contains("item_total") {
		t.Fatal("aggregate alias item_total must not be recorded as a physical column")
	}
	for _, column := range []string{"sku", "qty", "price"} {
		if !vt.AllColumns.Contains(column) {
			t.Fatalf("expected physical dependency %q in AllColumns", column)
		}
	}
}

func TestBuildVirtualTable_OrderBySimpleAliasResolvesPhysicalColumn(t *testing.T) {
	stmt := parseSQLForTest(t, "SELECT sku AS item_sku FROM order_items ORDER BY item_sku")

	vt, err := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider()).
		BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	orderField := vt.OrderFields.All()[0]
	if orderField.Column == nil || orderField.Name() != "sku" {
		t.Fatalf("simple alias must resolve to sku, got %#v", orderField)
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

func TestVirtualFieldSet_Add_DedupJoinFields(t *testing.T) {
	set := NewVirtualFieldSet()

	col := &parser.ColumnName{
		Table:         parser.NewCIStr("users"),
		Name:          parser.NewCIStr("id"),
		ResolvedTable: parser.NewCIStr("users"),
		ResolvedName:  parser.NewCIStr("id"),
	}

	set.Add(NewVirtualField(col, VFieldJoinOn))
	set.Add(NewVirtualField(col, VFieldJoinOn))
	if set.Len() != 1 {
		t.Fatalf("expected join-on duplicate to be deduplicated, got %d", set.Len())
	}

	// 不同 Join 类型不去重
	set.Add(NewVirtualField(col, VFieldUsing))
	if set.Len() != 2 {
		t.Fatalf("expected different join field type to keep both, got %d", set.Len())
	}
}

func TestVirtualFieldSet_Add_KeepDuplicateSelectFields(t *testing.T) {
	set := NewVirtualFieldSet()

	col := &parser.ColumnName{
		Table:         parser.NewCIStr("users"),
		Name:          parser.NewCIStr("id"),
		ResolvedTable: parser.NewCIStr("users"),
		ResolvedName:  parser.NewCIStr("id"),
	}

	set.Add(NewVirtualField(col, VFieldSelect))
	set.Add(NewVirtualField(col, VFieldSelect))
	if set.Len() != 2 {
		t.Fatalf("expected select duplicates to be preserved, got %d", set.Len())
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
	// 子表应该收到下推的 DNF 条件
	if child.WhereDNF == nil || len(child.WhereDNF.Conjuncts) == 0 {
		t.Error("expected child WhereDNF not empty after pushdown")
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
	if leftChild.WhereDNF == nil || len(leftChild.WhereDNF.Conjuncts) == 0 {
		t.Error("expected left child (users) WhereDNF not empty")
	}

	// 检查右表（orders）的下推条件
	rightChild := vt.Children[1]
	if rightChild.WhereDNF == nil || len(rightChild.WhereDNF.Conjuncts) == 0 {
		t.Error("expected right child (orders) WhereDNF not empty")
	}
}

func TestPushdownChecker_WhereDNFPushdown_NestedJoin(t *testing.T) {
	// 测试 3 表嵌套 JOIN 场景：WHERE 条件应能穿透内层 JOIN 节点下推到物理表
	// 树结构: root(join_2) -> [inner_join(join_1) -> [t1, t2], t3]
	sql := "SELECT * FROM t1 JOIN t2 ON t1.a = t2.x JOIN t3 ON t1.a = t3.d WHERE t1.b = 1 AND t3.e = 2"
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

	// 验证父表有 WhereDNF
	if vt.WhereDNF == nil {
		t.Fatal("expected WhereDNF not nil")
	}

	if len(vt.Children) != 2 {
		t.Fatalf("expected 2 children, got %d", len(vt.Children))
	}

	// 左子表应该是内层 JOIN（包含 t1 和 t2）
	innerJoin := vt.Children[0]
	if innerJoin.Type != VTableJoin {
		t.Errorf("expected inner child to be VTableJoin, got %v", innerJoin.Type)
	}

	// 右子表应该是 t3
	t3 := vt.Children[1]
	if !t3.IsTable("t3") {
		t.Errorf("expected right child to be t3, got %s", t3.GetNameL())
	}

	// 验证 t3 收到了 WhereDNF 下推条件 (t3.e = 2)
	if t3.WhereDNF == nil || len(t3.WhereDNF.Conjuncts) == 0 {
		t.Error("expected t3 to receive pushed WhereDNF (t3.e = 2)")
	}

	// 验证内层 JOIN 收到了 WhereDNF 下推条件 (t1.b = 1)
	// columnBelongsToChild 递归后，t1.b = 1 应能穿透 inner_join 到达
	if innerJoin.WhereDNF == nil || len(innerJoin.WhereDNF.Conjuncts) == 0 {
		t.Error("expected inner join to receive pushed WhereDNF (t1.b = 1)")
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
	if leftChild.WhereDNF == nil || len(leftChild.WhereDNF.Conjuncts) == 0 {
		t.Error("expected left child WhereDNF not empty in LEFT JOIN")
	}
}

func TestPushdownChecker_WhereDNFPushdown_NestedLeftJoinToPhysical(t *testing.T) {
	// 测试嵌套 LEFT JOIN 场景：
	// root(left join) -> [inner join(t1,t2), t3]
	// WHERE t1.b 条件应继续下推到 t1 物理表，不应停留在 inner join 节点
	sql := "SELECT * FROM t1 JOIN t2 ON t1.a = t2.x LEFT JOIN t3 ON t2.x = t3.d WHERE t1.b > 1 AND t1.b < 10"
	stmt := parseSQLForTest(t, sql)

	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider())

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	if vt.Type != VTableJoin {
		t.Fatalf("expected root VTableJoin, got %v", vt.Type)
	}
	if len(vt.Children) != 2 {
		t.Fatalf("expected root has 2 children, got %d", len(vt.Children))
	}

	innerJoin := vt.Children[0]
	if innerJoin.Type != VTableJoin {
		t.Fatalf("expected left child to be inner join, got %v", innerJoin.Type)
	}
	if len(innerJoin.Children) != 2 {
		t.Fatalf("expected inner join has 2 children, got %d", len(innerJoin.Children))
	}

	t1 := innerJoin.Children[0]
	if !t1.IsTable("t1") {
		t.Fatalf("expected inner left child t1, got %s", t1.GetNameL())
	}

	if t1.WhereDNF == nil || len(t1.WhereDNF.Conjuncts) == 0 {
		t.Fatal("expected t1 to receive pushed WhereDNF")
	}

	foundT1B := false
	for _, conj := range t1.WhereDNF.Conjuncts {
		for _, cond := range conj.OpConditions.Data() {
			if cond.ColumnL == "b" {
				foundT1B = true
				break
			}
		}
		if foundT1B {
			break
		}
	}
	if !foundT1B {
		t.Error("expected pushed WhereDNF on t1 contains condition on column b")
	}
}

func TestBuildVirtualTable_JoinFieldsSeparateLookupKeysFromResidualPredicates(t *testing.T) {
	sql := `SELECT *
FROM users u
JOIN orders o
  ON u.id = o.user_id
 AND o.created_at BETWEEN DATE_SUB(o.created_at, INTERVAL 5 MINUTE)
                     AND DATE_ADD(o.created_at, INTERVAL 5 MINUTE)`
	stmt := parseSQLForTest(t, sql)

	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider())

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}
	if vt.Type != VTableJoin {
		t.Fatalf("expected VTableJoin, got %v", vt.Type)
	}

	var joinColumns []string
	for _, f := range vt.JoinFields.All() {
		if f.Column != nil {
			joinColumns = append(joinColumns, f.Column.GetTableNameL()+"."+f.Column.GetColumnNameL())
		}
	}
	if !reflect.DeepEqual(joinColumns, []string{"users.id", "orders.user_id", "orders.created_at"}) {
		t.Fatalf("join fields = %v, want complete ON references", joinColumns)
	}

	var lookupColumns []string
	for _, f := range vt.JoinLookupFields.All() {
		if f.Column != nil {
			lookupColumns = append(lookupColumns, f.Column.GetTableNameL()+"."+f.Column.GetColumnNameL())
		}
	}
	if !reflect.DeepEqual(lookupColumns, []string{"users.id", "orders.user_id"}) {
		t.Fatalf("lookup fields = %v, want only cross-relation equality columns", lookupColumns)
	}
}

func TestBuildVirtualTable_JoinLookupFieldsRejectNonLookupComparisons(t *testing.T) {
	for _, test := range []struct {
		name string
		sql  string
	}{
		{name: "same relation equality", sql: "SELECT * FROM users u JOIN orders o ON o.amount = o.tax"},
		{name: "column and constant", sql: "SELECT * FROM users u JOIN orders o ON o.status = 1"},
		{name: "cross relation inequality", sql: "SELECT * FROM users u JOIN orders o ON u.id > o.user_id"},
		{name: "disjunction", sql: "SELECT * FROM users u JOIN orders o ON u.id = o.user_id OR u.id = o.owner_id"},
	} {
		t.Run(test.name, func(t *testing.T) {
			stmt := parseSQLForTest(t, test.sql)
			vt, err := NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
			if err != nil {
				t.Fatalf("build failed: %v", err)
			}
			if vt.JoinFields.IsEmpty() {
				t.Fatal("expected complete JOIN evidence to retain non-lookup references")
			}
			if vt.JoinLookupFields == nil || !vt.JoinLookupFields.IsEmpty() {
				t.Fatalf("lookup fields = %v, want no lookup keys", vt.JoinLookupFields.GetColumnNames())
			}
		})
	}
}

func TestBuildVirtualTable_JoinLookupFieldsKeepBothSidesOfFunctionalEquality(t *testing.T) {
	stmt := parseSQLForTest(t, "SELECT * FROM users u JOIN orders o ON DATE(o.created_at) = u.created_at")
	vt, err := NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	var lookupColumns []string
	for _, field := range vt.JoinLookupFields.All() {
		if field.Column != nil {
			lookupColumns = append(lookupColumns, field.Column.GetTableNameL()+"."+field.Column.GetColumnNameL())
		}
	}
	if !reflect.DeepEqual(lookupColumns, []string{"orders.created_at", "users.created_at"}) {
		t.Fatalf("lookup fields = %v, want both cross-relation equality dependencies", lookupColumns)
	}
}

func TestBuildVirtualTable_SelfJoinLookupFieldsKeepOccurrences(t *testing.T) {
	columns := newMockColumnProvider()
	columns.tables["events"] = []string{"id", "tenant_id", "user_id", "event_type", "occurred_at"}
	sql := `SELECT p.id, v.id FROM events p JOIN events v
		ON v.tenant_id = p.tenant_id AND p.user_id = v.user_id AND p.tenant_id = v.tenant_id
		WHERE p.event_type = 'purchase' AND v.occurred_at >= '2026-01-01'`
	vt, err := NewVirtualTableBuilder().WithColumnProvider(columns).BuildVirtualTable(parseSQLForTest(t, sql))
	if err != nil {
		t.Fatal(err)
	}
	if len(vt.Children) != 2 {
		t.Fatalf("expected two self-join inputs, got %d", len(vt.Children))
	}
	for i, alias := range []string{"p", "v"} {
		child := vt.Children[i]
		if child.GetNameL() != alias || child.GetRealNameL() != "events" || child.QueryBlockID != vt.QueryBlockID {
			t.Fatalf("unexpected relation occurrence for %s: %s, %s, query block %d", alias, child.GetNameL(), child.GetRealNameL(), child.QueryBlockID)
		}
		var got []string
		for _, field := range child.JoinLookupFields.All() {
			got = append(got, field.Column.GetOriginalTableNameL()+"."+field.Name())
		}
		want := []string{alias + ".tenant_id", alias + ".user_id"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s lookup fields = %v, want %v", alias, got, want)
		}
	}

	t.Run("qualified_schema", func(t *testing.T) {
		sql := `SELECT First.events.id, Second.events.id FROM First.events JOIN Second.events
			ON First.events.user_id = Second.events.user_id`
		vt, err := NewVirtualTableBuilder().WithLowerCase(false).WithColumnProvider(columns).BuildVirtualTable(parseSQLForTest(t, sql))
		if err != nil {
			t.Fatal(err)
		}
		if len(vt.Children) != 2 {
			t.Fatalf("expected two inputs, got %d", len(vt.Children))
		}
		for i, schema := range []string{"First", "Second"} {
			fields := vt.Children[i].JoinLookupFields
			if fields.Len() != 1 || fields.Get(0).Column.Schema.O != schema || fields.Get(0).Name() != "user_id" {
				t.Errorf("%s.events does not own exactly its schema-qualified user_id lookup field", schema)
			}
		}
	})
}

func TestBuildVirtualTable_JoinFieldsDedupInNestedPropagation(t *testing.T) {
	sql := "SELECT * FROM t1 JOIN t2 ON t1.a = t2.x JOIN t3 ON t1.a = t3.d"
	stmt := parseSQLForTest(t, sql)

	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider())

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}
	if vt.Type != VTableJoin || len(vt.Children) != 2 {
		t.Fatalf("expected root join with 2 children")
	}

	innerJoin := vt.Children[0]
	if innerJoin.Type != VTableJoin {
		t.Fatalf("expected left child to be inner join, got %v", innerJoin.Type)
	}

	// t1.a 出现在两个不同的 JOIN 子句中（JoinID 不同），不应被去重
	// JoinID=1: t1 JOIN t2 ON t1.a = t2.x
	// JoinID=2: ... JOIN t3 ON t1.a = t3.d（由外层 JOIN 传播下来）
	countT1A := 0
	for _, f := range innerJoin.JoinFields.All() {
		if f.Column != nil &&
			f.Column.GetTableNameL() == "t1" &&
			f.Column.GetColumnNameL() == "a" {
			countT1A++
		}
	}
	if countT1A != 2 {
		t.Fatalf("expected t1.a appears twice in inner join JoinFields (from 2 different JoinIDs), got %d", countT1A)
	}
}

func TestBuildVirtualTable_UsingFieldsDistributedToBothChildren(t *testing.T) {
	sql := "SELECT * FROM users JOIN orders USING(id)"
	stmt := parseSQLForTest(t, sql)

	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider())

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}
	if vt.Type != VTableJoin || len(vt.Children) != 2 {
		t.Fatalf("expected root join with 2 children")
	}

	countUsingA := func(fields *VirtualFieldSet) int {
		c := 0
		for _, f := range fields.All() {
			if f.FieldType == VFieldUsing && f.Name() == "id" {
				c++
			}
		}
		return c
	}

	leftCnt := countUsingA(vt.Children[0].JoinFields)
	rightCnt := countUsingA(vt.Children[1].JoinFields)
	if leftCnt != 1 || rightCnt != 1 {
		t.Fatalf("expected USING(id) distributed once to each child, got left=%d right=%d", leftCnt, rightCnt)
	}
	leftLookupCnt := countUsingA(vt.Children[0].JoinLookupFields)
	rightLookupCnt := countUsingA(vt.Children[1].JoinLookupFields)
	if leftLookupCnt != 1 || rightLookupCnt != 1 {
		t.Fatalf("expected USING(id) classified once for each child, got left=%d right=%d", leftLookupCnt, rightLookupCnt)
	}
}
