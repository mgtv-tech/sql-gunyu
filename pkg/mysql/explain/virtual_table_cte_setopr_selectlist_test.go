package explain

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestSetOprTopLevelWITHDoesNotBindCTEAsDefaultPhysical(t *testing.T) {
	sql := `
WITH cte AS (SELECT id FROM orders)
SELECT id FROM cte
UNION
SELECT id FROM users`
	vt := buildBoundVirtualTable(t, sql, "db_a", 1)
	if _, ok := parseSQLForTest(t, sql).(*parser.SetOprStmt); !ok {
		t.Fatalf("want SetOprStmt for UNION WITH, got %T", parseSQLForTest(t, sql))
	}
	assertNoCTEBoundAsPhysical(t, vt, "cte")
	mustPhysicalByKey(t, vt, relation.Key{Database: "db_a", Table: "orders"})
	mustPhysicalByKey(t, vt, relation.Key{Database: "db_a", Table: "users"})
}

func TestSetOprNestedWITHDoesNotBindInnerCTEAsPhysical(t *testing.T) {
	sql := `
SELECT id FROM users
UNION
SELECT id FROM (
	WITH inner_cte AS (SELECT id FROM orders)
	SELECT id FROM inner_cte
) AS nested`
	vt := buildBoundVirtualTable(t, sql, "db_a", 1)
	assertNoCTEBoundAsPhysical(t, vt, "inner_cte")
	mustPhysicalByKey(t, vt, relation.Key{Database: "db_a", Table: "users"})
	mustPhysicalByKey(t, vt, relation.Key{Database: "db_a", Table: "orders"})
}

func TestSetOprWITHShadowsPhysicalNameInOneBranchOnly(t *testing.T) {
	sql := `
SELECT id FROM (
	WITH users AS (SELECT 1 AS id)
	SELECT id FROM users
) AS shadowed
UNION
SELECT id FROM users`
	vt := buildBoundVirtualTable(t, sql, "db_a", 1)
	var cteUsers, physicalUsers []*VirtualTable
	vt.Walk(func(node *VirtualTable) bool {
		if node == nil {
			return true
		}
		if node.IsCTERef() && node.GetRealNameL() == "users" {
			cteUsers = append(cteUsers, node)
		}
		if node.IsPhysical() && node.GetRealNameL() == "users" {
			physicalUsers = append(physicalUsers, node)
		}
		return true
	})
	if len(cteUsers) != 1 {
		t.Fatalf("shadowed branch CTE ref users=%d, want 1", len(cteUsers))
	}
	if cteUsers[0].RelationKey().Database != "" {
		t.Fatalf("CTE users must not inherit default database: %+v", cteUsers[0].RelationKey())
	}
	if len(physicalUsers) != 1 {
		t.Fatalf("sibling UNION users physical=%d, want 1", len(physicalUsers))
	}
	assertPhysicalIdentity(t, physicalUsers[0], relation.Key{Database: "db_a", Table: "users"}, "db_a", "users")
}

func TestSetOprSiblingBranchesDoNotShareWITHScope(t *testing.T) {
	sql := `
SELECT id FROM (
	WITH shadow AS (SELECT id FROM orders)
	SELECT id FROM shadow
) AS left_branch
UNION
SELECT id FROM shadow`
	vt := buildBoundVirtualTable(t, sql, "db_a", 1)
	var cteShadow, physicalShadow []*VirtualTable
	vt.Walk(func(node *VirtualTable) bool {
		if node == nil {
			return true
		}
		if node.IsCTERef() && node.GetRealNameL() == "shadow" {
			cteShadow = append(cteShadow, node)
		}
		if node.IsPhysical() && node.GetRealNameL() == "shadow" {
			physicalShadow = append(physicalShadow, node)
		}
		return true
	})
	if len(cteShadow) != 1 {
		t.Fatalf("left branch CTE shadow=%d, want 1", len(cteShadow))
	}
	if cteShadow[0].RelationKey().Database != "" {
		t.Fatalf("CTE shadow leaked default database: %+v", cteShadow[0].RelationKey())
	}
	if len(physicalShadow) != 1 {
		t.Fatalf("right UNION shadow after leaving WITH must be physical, got %d", len(physicalShadow))
	}
	assertPhysicalIdentity(t, physicalShadow[0], relation.Key{Database: "db_a", Table: "shadow"}, "db_a", "shadow")
	mustPhysicalByKey(t, vt, relation.Key{Database: "db_a", Table: "orders"})
}

func TestSelectListWITHDoesNotBindCTEAsDefaultPhysical(t *testing.T) {
	sql := `SELECT (WITH cte AS (SELECT id FROM orders) SELECT id FROM cte) AS x FROM users`
	vt := buildBoundVirtualTable(t, sql, "db_a", 1)
	assertNoCTEBoundAsPhysical(t, vt, "cte")
	mustPhysicalByKey(t, vt, relation.Key{Database: "db_a", Table: "orders"})
	mustPhysicalByKey(t, vt, relation.Key{Database: "db_a", Table: "users"})
}

func assertNoCTEBoundAsPhysical(t *testing.T, root *VirtualTable, cteName string) {
	t.Helper()
	var cteNodes []*VirtualTable
	root.Walk(func(node *VirtualTable) bool {
		if node == nil {
			return true
		}
		if (node.IsCTE() || node.IsCTERef()) && (node.GetRealNameL() == cteName || node.GetNameL() == cteName) {
			cteNodes = append(cteNodes, node)
			if node.IsPhysical() {
				t.Fatalf("CTE %q classified as physical: %+v", cteName, node.RelationKey())
			}
			if node.RelationKey().Database != "" || node.Schema.O != "" {
				t.Fatalf("CTE %q bound default database: schema=%q key=%+v", cteName, node.Schema.O, node.RelationKey())
			}
		}
		if node.IsPhysical() && (node.GetRealNameL() == cteName || node.GetRealNameO() == cteName) && node.RelationKey().Database != "" {
			// physical table with the same name as a CTE is allowed only when it is a real table, not the CTE itself
		}
		return true
	})
	if len(cteNodes) == 0 {
		t.Fatalf("expected CTE or CTE ref %q", cteName)
	}
	for _, pt := range root.AllPhysicalTables() {
		if pt.IsCTE() || pt.IsCTERef() {
			t.Fatalf("AllPhysicalTables included CTE %q key=%+v", cteName, pt.RelationKey())
		}
	}
}
