package explain

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// 1. 多层嵌套派生表 + 别名映射与重命名：验证外层 WHERE 别名条件穿透下推到最底层物理表
func TestNestedDerivedTable_PushdownWithAliasMapping(t *testing.T) {
	sql := "SELECT sub2.user_id, sub2.user_age FROM (SELECT sub1.uid AS user_id, sub1.u_age AS user_age FROM (SELECT u.id AS uid, u.age AS u_age FROM users u) AS sub1) AS sub2 WHERE sub2.user_age > 18"
	stmt := parseSQLForTest(t, sql)
	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider()).
		WithDefaultDatabase("db_a").
		WithCanonicalizer(relation.MustCanonicalizer(1))

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	var physUser *VirtualTable
	vt.Walk(func(node *VirtualTable) bool {
		if node != nil && node.IsPhysical() && node.GetRealNameL() == "users" {
			physUser = node
		}
		return true
	})
	if physUser == nil {
		t.Fatal("must find physical users table")
	}
	if physUser.GetAsNameL() != "u" {
		t.Fatalf("expected alias u, got %s", physUser.GetAsNameL())
	}
	if physUser.RelationKey().Database != "db_a" {
		t.Fatalf("expected database db_a, got %s", physUser.RelationKey().Database)
	}

	if physUser.WhereDNF == nil || len(physUser.WhereDNF.Conjuncts) == 0 {
		t.Fatal("physical users should receive pushed WhereDNF")
	}

	foundAgeCond := false
	for _, conj := range physUser.WhereDNF.Conjuncts {
		for _, cond := range conj.OpConditions.Data() {
			if cond.ColumnL == "age" && cond.Code == OpConditionCodeRange {
				foundAgeCond = true
				break
			}
		}
	}
	if !foundAgeCond {
		t.Error("expected pushed condition on users.age")
	}
}

// 2. 嵌套 JOIN 派生表 + 混杂别名：外层 WHERE 条件分别属于不同分支的派生表，下推到各自分支物理表
func TestNestedJoinDerived_PushdownToRespectiveBranches(t *testing.T) {
	sql := "SELECT * FROM (SELECT u.id AS uid, u.name AS uname FROM users u) AS d_u JOIN (SELECT o.id AS oid, o.user_id AS ouid, o.amount AS oamount FROM orders o) AS d_o ON d_u.uid = d_o.ouid WHERE d_u.uname = 'alice' AND d_o.oamount > 100"
	stmt := parseSQLForTest(t, sql)
	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider()).
		WithDefaultDatabase("db_test").
		WithCanonicalizer(relation.MustCanonicalizer(1))

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	var physU, physO *VirtualTable
	vt.Walk(func(node *VirtualTable) bool {
		if node != nil && node.IsPhysical() {
			if node.GetRealNameL() == "users" {
				physU = node
			}
			if node.GetRealNameL() == "orders" {
				physO = node
			}
		}
		return true
	})
	if physU == nil || physO == nil {
		t.Fatal("expected both physical users and orders")
	}

	if physU.WhereDNF == nil {
		t.Fatal("expected WhereDNF on users")
	}
	foundUName := false
	for _, conj := range physU.WhereDNF.Conjuncts {
		for _, cond := range conj.OpConditions.Data() {
			if cond.ColumnL == "name" && cond.Code == OpConditionCodeEq {
				foundUName = true
			}
		}
	}
	if !foundUName {
		t.Error("expected users received name = alice")
	}

	if physO.WhereDNF == nil {
		t.Fatal("expected WhereDNF on orders")
	}
	foundOAmount := false
	for _, conj := range physO.WhereDNF.Conjuncts {
		for _, cond := range conj.OpConditions.Data() {
			if cond.ColumnL == "amount" && cond.Code == OpConditionCodeRange {
				foundOAmount = true
			}
		}
	}
	if !foundOAmount {
		t.Error("expected orders received amount > 100")
	}
}

// 3. CTE 嵌套引用 + 别名：验证阻断标志 (BlockPushdown) 正确继承与下推限制
func TestCTE_NestedAliasAndBlockPushdown(t *testing.T) {
	sql := "WITH cte_agg AS (SELECT u.department_id AS dept_id, COUNT(*) AS cnt FROM users u GROUP BY u.department_id), cte_filter AS (SELECT dept_id, cnt FROM cte_agg) SELECT * FROM cte_filter f WHERE f.cnt > 5"
	stmt := parseSQLForTest(t, sql)
	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider()).
		WithDefaultDatabase("db_a").
		WithCanonicalizer(relation.MustCanonicalizer(1))

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	var cteRefAgg, cteRefFilter *VirtualTable
	vt.Walk(func(node *VirtualTable) bool {
		if node != nil && node.IsCTERef() {
			if node.GetRealNameL() == "cte_agg" {
				cteRefAgg = node
			}
			if node.GetRealNameL() == "cte_filter" {
				cteRefFilter = node
			}
		}
		return true
	})
	if cteRefAgg == nil || cteRefFilter == nil {
		t.Fatal("expected both CTE references")
	}

	if !cteRefAgg.BlockPushdown.HasFlag(VBlockGroupBy) {
		t.Error("cte_agg must block pushdown due to GROUP BY")
	}
	if !cteRefFilter.BlockPushdown.HasFlag(VBlockGroupBy) {
		t.Error("cte_filter must inherit block pushdown")
	}

	var physUser *VirtualTable
	vt.Walk(func(node *VirtualTable) bool {
		if node != nil && node.IsPhysical() && node.GetRealNameL() == "users" {
			physUser = node
		}
		return true
	})
	if physUser == nil {
		t.Fatal("expected physical user")
	}
	if physUser.WhereDNF != nil {
		for _, conj := range physUser.WhereDNF.Conjuncts {
			for _, cond := range conj.OpConditions.Data() {
				if cond.ColumnL == "cnt" {
					t.Error("cnt condition should not pushdown past group by barrier")
				}
			}
		}
	}
}

// 4. CTE 透传查询（无屏障）下推测试
func TestCTE_PassThroughPushdown(t *testing.T) {
	sql := "WITH cte_users AS (SELECT u.id AS uid, u.age AS uage FROM users u) SELECT c.uid, c.uage FROM cte_users c WHERE c.uage = 20"
	stmt := parseSQLForTest(t, sql)
	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider()).
		WithDefaultDatabase("db_a").
		WithCanonicalizer(relation.MustCanonicalizer(1))

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	var cteRef *VirtualTable
	vt.Walk(func(node *VirtualTable) bool {
		if node != nil && node.IsCTERef() && node.GetRealNameL() == "cte_users" {
			cteRef = node
		}
		return true
	})
	if cteRef == nil {
		t.Fatal("expected CTE ref cte_users")
	}
	if cteRef.BlockPushdown != VBlockNone {
		t.Fatalf("simple CTE should have VBlockNone, got %v", cteRef.BlockPushdown)
	}
}

// 5. 跨库物理表在嵌套 Derived 深度别名下的身份与下推验证
func TestNestedCrossDatabaseDerivedWithAlias(t *testing.T) {
	sql := "SELECT * FROM (SELECT a.id, a.name FROM db_a.users a) AS da JOIN (SELECT b.id, b.status FROM db_b.orders b) AS db ON da.id = db.id WHERE da.name = 'bob' AND db.status = 'paid'"
	stmt := parseSQLForTest(t, sql)
	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider()).
		WithDefaultDatabase("db_default").
		WithCanonicalizer(relation.MustCanonicalizer(1))

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	phys := vt.AllPhysicalTables()
	if len(phys) != 2 {
		t.Fatalf("expected 2 physical tables, got %d", len(phys))
	}

	var pa, pb *VirtualTable
	for _, p := range phys {
		if p.RelationKey().Database == "db_a" {
			pa = p
		}
		if p.RelationKey().Database == "db_b" {
			pb = p
		}
	}
	if pa == nil || pb == nil {
		t.Fatal("both cross-database tables must be resolved")
	}
	if pa.WhereDNF == nil || pb.WhereDNF == nil {
		t.Fatal("both physical tables should receive pushed WhereDNF")
	}
}

// 6. 复杂嵌套子查询：WHERE 中的 IN / EXISTS 子查询 + 别名与外层引用
func TestNestedSubqueryInWhere_PushdownIsolation(t *testing.T) {
	// 主查询有 WHERE o.amount > 100，子查询有 WHERE u.status = 1
	// 验证：o.amount > 100 只下推给 orders，u.status = 1 只下推给 users
	sql := "SELECT o.id, o.amount FROM orders o WHERE o.amount > 100 AND o.user_id IN (SELECT u.id FROM users u WHERE u.status = 1)"
	stmt := parseSQLForTest(t, sql)
	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider()).
		WithDefaultDatabase("db_a").
		WithCanonicalizer(relation.MustCanonicalizer(1))

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	var physOrders, physUsers *VirtualTable
	vt.Walk(func(node *VirtualTable) bool {
		if node != nil && node.IsPhysical() {
			if node.GetRealNameL() == "orders" {
				physOrders = node
			}
			if node.GetRealNameL() == "users" {
				physUsers = node
			}
		}
		return true
	})
	if physOrders == nil || physUsers == nil {
		t.Fatal("expected both physical orders and users")
	}

	// 验证 orders 收到 amount > 100
	if physOrders.WhereDNF == nil {
		t.Fatal("orders must receive WhereDNF")
	}
	foundAmount := false
	for _, conj := range physOrders.WhereDNF.Conjuncts {
		for _, cond := range conj.OpConditions.Data() {
			if cond.ColumnL == "amount" && cond.Code == OpConditionCodeRange {
				foundAmount = true
			}
		}
	}
	if !foundAmount {
		t.Error("expected orders received amount condition")
	}

	// 验证 users 收到 status = 1
	if physUsers.WhereDNF == nil {
		t.Fatal("users must receive WhereDNF")
	}
	foundStatus := false
	for _, conj := range physUsers.WhereDNF.Conjuncts {
		for _, cond := range conj.OpConditions.Data() {
			if cond.ColumnL == "status" && cond.Code == OpConditionCodeEq {
				foundStatus = true
			}
		}
	}
	if !foundStatus {
		t.Error("expected users received status condition")
	}
}

// 7. 嵌套 LEFT JOIN + 别名：非 NULL-rejected 条件下推受阻，NULL-rejected 条件允许下推
func TestNestedLeftJoinAlias_NullRejectionPushdown(t *testing.T) {
	// 主查询对右侧派生表 d_o 的字段应用等值比较 (d_o.o_amount > 50 是 NULL-rejected)
	sql := "SELECT * FROM users u LEFT JOIN (SELECT o.id AS oid, o.user_id AS ouid, o.amount AS o_amount FROM orders o) AS d_o ON u.id = d_o.ouid WHERE d_o.o_amount > 50"
	stmt := parseSQLForTest(t, sql)
	builder := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider()).
		WithDefaultDatabase("db_a").
		WithCanonicalizer(relation.MustCanonicalizer(1))

	vt, err := builder.BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}

	var physOrders *VirtualTable
	vt.Walk(func(node *VirtualTable) bool {
		if node != nil && node.IsPhysical() && node.GetRealNameL() == "orders" {
			physOrders = node
		}
		return true
	})
	if physOrders == nil {
		t.Fatal("expected physical orders")
	}

	// o_amount > 50 是 NULL-rejected，因此允许下推到 LEFT JOIN 右表的底层物理表
	if physOrders.WhereDNF == nil {
		t.Fatal("expected orders to receive pushed NULL-rejected condition")
	}
	foundAmount := false
	for _, conj := range physOrders.WhereDNF.Conjuncts {
		for _, cond := range conj.OpConditions.Data() {
			if cond.ColumnL == "amount" && cond.Code == OpConditionCodeRange {
				foundAmount = true
			}
		}
	}
	if !foundAmount {
		t.Error("expected orders received amount condition")
	}
}
