package explain

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestCTEScopeDoesNotLeakFromDerivedSubqueryToSiblingJoin(t *testing.T) {
	sql := `
SELECT derived.id, users.id
FROM (
	WITH users AS (SELECT 1 AS id)
	SELECT id FROM users
) AS derived
JOIN users ON users.id = derived.id`
	vt := buildBoundVirtualTable(t, sql, "db_a", 1)

	var cteRefs, physicalUsers []*VirtualTable
	vt.Walk(func(node *VirtualTable) bool {
		if node == nil {
			return true
		}
		if node.IsCTERef() && node.GetRealNameL() == "users" {
			cteRefs = append(cteRefs, node)
		}
		if node.IsPhysical() && node.GetRealNameL() == "users" {
			physicalUsers = append(physicalUsers, node)
		}
		return true
	})
	if len(cteRefs) != 1 {
		t.Fatalf("inner CTE ref users count=%d, want 1", len(cteRefs))
	}
	if cteRefs[0].RelationKey().Database != "" {
		t.Fatalf("CTE ref must not bind request default, key=%+v", cteRefs[0].RelationKey())
	}
	if len(physicalUsers) != 1 {
		t.Fatalf("sibling JOIN users physical count=%d, want 1 (must not be captured as CTE)", len(physicalUsers))
	}
	assertPhysicalIdentity(t, physicalUsers[0], relation.Key{Database: "db_a", Table: "users"}, "db_a", "users")
}

func TestParentCTEIsVisibleToDescendantSubquery(t *testing.T) {
	sql := `
WITH parent_cte AS (SELECT id FROM orders)
SELECT d.id FROM (
	SELECT id FROM parent_cte
) AS d`
	vt := buildBoundVirtualTable(t, sql, "db_a", 1)

	var parentRefs []*VirtualTable
	vt.Walk(func(node *VirtualTable) bool {
		if node != nil && node.IsCTERef() && node.GetRealNameL() == "parent_cte" {
			parentRefs = append(parentRefs, node)
		}
		return true
	})
	if len(parentRefs) != 1 {
		t.Fatalf("descendant CTE ref count=%d, want 1", len(parentRefs))
	}
	phys := vt.AllPhysicalTables()
	if len(phys) != 1 {
		t.Fatalf("physical tables=%d, want only orders", len(phys))
	}
	assertPhysicalIdentity(t, phys[0], relation.Key{Database: "db_a", Table: "orders"}, "db_a", "orders")
}

func TestCTEScopeRestoredAfterLeavingDerivedBlock(t *testing.T) {
	sql := `
SELECT * FROM (
	WITH shadow AS (SELECT 1 AS id)
	SELECT id FROM shadow
) AS left_derived
JOIN (
	SELECT id FROM shadow
) AS right_derived`
	vt, err := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider()).
		WithDefaultDatabase("db_a").
		WithCanonicalizer(relation.MustCanonicalizer(1)).
		BuildVirtualTable(parseSQLForTest(t, sql))
	if err != nil {
		t.Fatalf("BuildVirtualTable: %v", err)
	}
	var leftCTE, rightPhysical []*VirtualTable
	if len(vt.Children) < 2 {
		// JOIN may be root
	}
	vt.Walk(func(node *VirtualTable) bool {
		if node == nil {
			return true
		}
		if node.IsCTERef() && node.GetRealNameL() == "shadow" {
			leftCTE = append(leftCTE, node)
		}
		if node.IsPhysical() && node.GetRealNameL() == "shadow" {
			rightPhysical = append(rightPhysical, node)
		}
		return true
	})
	if len(leftCTE) != 1 {
		t.Fatalf("left derived CTE ref count=%d, want 1", len(leftCTE))
	}
	if len(rightPhysical) != 1 {
		t.Fatalf("right derived shadow after leaving CTE block must be physical, got %d", len(rightPhysical))
	}
	assertPhysicalIdentity(t, rightPhysical[0], relation.Key{Database: "db_a", Table: "shadow"}, "db_a", "shadow")
}

func TestRecursiveCTECanSelfReference(t *testing.T) {
	sql := `
WITH RECURSIVE t AS (
	SELECT 1 AS n
	UNION ALL
	SELECT n + 1 FROM t WHERE n < 3
)
SELECT n FROM t`
	vt := buildBoundVirtualTable(t, sql, "db_a", 1)
	var selfRefs, physicalT []*VirtualTable
	vt.Walk(func(node *VirtualTable) bool {
		if node == nil {
			return true
		}
		if node.IsCTERef() && (node.GetRealNameL() == "t" || node.GetNameL() == "t") {
			selfRefs = append(selfRefs, node)
		}
		if node.IsPhysical() && node.GetRealNameL() == "t" {
			physicalT = append(physicalT, node)
		}
		return true
	})
	if len(selfRefs) < 2 {
		t.Fatalf("recursive CTE refs=%d, want recursive member + outer FROM t", len(selfRefs))
	}
	if len(physicalT) != 0 {
		t.Fatalf("recursive CTE name t must not bind as physical, got %#v", physicalKeys(vt))
	}
}
