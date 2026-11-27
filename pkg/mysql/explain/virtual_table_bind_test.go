package explain

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestPhysicalTableBindsExplicitSchemaOverRequestDefault(t *testing.T) {
	vt := buildBoundVirtualTable(t, "SELECT id FROM db_b.users", "db_a", 1)
	pt := mustSinglePhysical(t, vt, "users")
	assertPhysicalIdentity(t, pt, relation.Key{Database: "db_b", Table: "users"}, "db_b", "users")
}

func TestUnqualifiedPhysicalTableBindsRequestDefault(t *testing.T) {
	vt := buildBoundVirtualTable(t, "SELECT id FROM users", "db_a", 1)
	pt := mustSinglePhysical(t, vt, "users")
	assertPhysicalIdentity(t, pt, relation.Key{Database: "db_a", Table: "users"}, "db_a", "users")
}

func TestExplicitSchemaOnlyCoversThatRelation(t *testing.T) {
	vt := buildBoundVirtualTable(t, "SELECT u.id FROM db_b.users u JOIN orders o ON u.id = o.user_id", "db_a", 1)

	users := mustPhysicalByKey(t, vt, relation.Key{Database: "db_b", Table: "users"})
	orders := mustPhysicalByKey(t, vt, relation.Key{Database: "db_a", Table: "orders"})
	assertPhysicalIdentity(t, users, relation.Key{Database: "db_b", Table: "users"}, "db_b", "users")
	assertPhysicalIdentity(t, orders, relation.Key{Database: "db_a", Table: "orders"}, "db_a", "orders")
}

func TestUnqualifiedPhysicalTableStaysUnresolvedWithoutDefault(t *testing.T) {
	vt := buildBoundVirtualTable(t, "SELECT id FROM users", "", 1)
	pt := mustSinglePhysical(t, vt, "users")
	if !pt.IsPhysical() {
		t.Fatal("users must remain a physical table")
	}
	if got := pt.RelationKey(); got.Database != "" || got.Table != "users" {
		t.Fatalf("unresolved key = %+v, want empty database", got)
	}
	id := pt.RelationIdentity()
	if id.DisplayDatabase != "" || id.DisplayTable != "users" {
		t.Fatalf("unresolved display = %+v", id)
	}
}

func TestCTEAndDerivedAreNotBoundAsPhysicalDatabases(t *testing.T) {
	vt := buildBoundVirtualTable(t, "WITH active AS (SELECT id FROM db_b.users) SELECT id FROM active", "db_a", 1)

	phys := vt.AllPhysicalTables()
	if len(phys) != 1 {
		t.Fatalf("physical tables = %d, want 1 underlying users table", len(phys))
	}
	assertPhysicalIdentity(t, phys[0], relation.Key{Database: "db_b", Table: "users"}, "db_b", "users")

	vt.Walk(func(node *VirtualTable) bool {
		switch {
		case node.IsCTE(), node.IsCTERef(), node.IsSubquery(), node.IsUnion():
			if node.Schema.O != "" || node.GetSchemaL() != "" {
				t.Fatalf("non-physical %v %q must not inherit request default, schema=%q", node.Type, node.GetNameO(), node.Schema.O)
			}
			if got := node.RelationKey(); got.Database != "" {
				t.Fatalf("non-physical relation key leaked database %+v", got)
			}
		}
		return true
	})
}

func TestDerivedTableDoesNotStealDefaultDatabaseFromInnerPhysical(t *testing.T) {
	vt := buildBoundVirtualTable(t, "SELECT d.id FROM (SELECT id FROM users) AS d", "db_a", 1)
	inner := mustSinglePhysical(t, vt, "users")
	assertPhysicalIdentity(t, inner, relation.Key{Database: "db_a", Table: "users"}, "db_a", "users")

	var derived *VirtualTable
	vt.Walk(func(node *VirtualTable) bool {
		if node.IsSubquery() || (!node.IsPhysical() && node.GetNameL() == "d") {
			derived = node
		}
		return true
	})
	if derived == nil {
		t.Fatal("missing derived table")
	}
	if derived.IsPhysical() {
		t.Fatal("derived table must not be classified as physical")
	}
	if derived.Schema.O != "" || derived.RelationKey().Database != "" {
		t.Fatalf("derived table must not bind default database: schema=%q key=%+v", derived.Schema.O, derived.RelationKey())
	}
}

func TestCTENameDoesNotBindAsPhysicalTable(t *testing.T) {
	vt := buildBoundVirtualTable(t, "WITH users AS (SELECT id FROM orders) SELECT id FROM users", "db_a", 1)
	phys := vt.AllPhysicalTables()
	if len(phys) != 1 {
		t.Fatalf("physical tables = %d, want only orders", len(phys))
	}
	assertPhysicalIdentity(t, phys[0], relation.Key{Database: "db_a", Table: "orders"}, "db_a", "orders")
	for _, pt := range phys {
		if pt.GetRealNameL() == "users" {
			t.Fatal("CTE name users must not be bound as a physical table")
		}
	}
}

func TestUnionOutputIsNotPhysicalButBranchesBind(t *testing.T) {
	vt := buildBoundVirtualTable(t, "SELECT id FROM db_a.users UNION SELECT id FROM orders", "db_b", 1)
	if vt.IsPhysical() {
		t.Fatal("UNION output must not be a physical table")
	}
	users := mustPhysicalByKey(t, vt, relation.Key{Database: "db_a", Table: "users"})
	orders := mustPhysicalByKey(t, vt, relation.Key{Database: "db_b", Table: "orders"})
	assertPhysicalIdentity(t, users, relation.Key{Database: "db_a", Table: "users"}, "db_a", "users")
	assertPhysicalIdentity(t, orders, relation.Key{Database: "db_b", Table: "orders"}, "db_b", "orders")
}

func TestInsertTargetAndSelectSourceUseSameBinding(t *testing.T) {
	vt := buildBoundVirtualTable(t, "INSERT INTO db_b.users (id) SELECT id FROM orders", "db_a", 1)
	target := mustPhysicalByKey(t, vt, relation.Key{Database: "db_b", Table: "users"})
	source := mustPhysicalByKey(t, vt, relation.Key{Database: "db_a", Table: "orders"})
	assertPhysicalIdentity(t, target, relation.Key{Database: "db_b", Table: "users"}, "db_b", "users")
	assertPhysicalIdentity(t, source, relation.Key{Database: "db_a", Table: "orders"}, "db_a", "orders")
}

func TestUpdateTargetAndJoinSourceUseSameBinding(t *testing.T) {
	vt := buildBoundVirtualTable(t, "UPDATE db_b.users u JOIN orders o ON u.id = o.user_id SET u.name = 'x'", "db_a", 1)
	target := mustPhysicalByKey(t, vt, relation.Key{Database: "db_b", Table: "users"})
	source := mustPhysicalByKey(t, vt, relation.Key{Database: "db_a", Table: "orders"})
	assertPhysicalIdentity(t, target, relation.Key{Database: "db_b", Table: "users"}, "db_b", "users")
	assertPhysicalIdentity(t, source, relation.Key{Database: "db_a", Table: "orders"}, "db_a", "orders")
}

func TestDeleteTargetBindsLikeSelectSource(t *testing.T) {
	vt := buildBoundVirtualTable(t, "DELETE u FROM users u JOIN db_b.orders o ON u.id = o.user_id", "db_a", 1)
	target := mustPhysicalByKey(t, vt, relation.Key{Database: "db_a", Table: "users"})
	source := mustPhysicalByKey(t, vt, relation.Key{Database: "db_b", Table: "orders"})
	assertPhysicalIdentity(t, target, relation.Key{Database: "db_a", Table: "users"}, "db_a", "users")
	assertPhysicalIdentity(t, source, relation.Key{Database: "db_b", Table: "orders"}, "db_b", "orders")
}

func TestBindingHonorsLowerCaseTableNamesMode0(t *testing.T) {
	vt := buildBoundVirtualTable(t, "SELECT id FROM Foo", "Shop", 0)
	pt := mustSinglePhysical(t, vt, "Foo")
	assertPhysicalIdentity(t, pt, relation.Key{Database: "Shop", Table: "Foo"}, "Shop", "Foo")

	other := buildBoundVirtualTable(t, "SELECT id FROM foo", "Shop", 0)
	otherPT := mustSinglePhysical(t, other, "foo")
	if pt.RelationKey() == otherPT.RelationKey() {
		t.Fatalf("mode 0 Foo and foo must not share a key: %+v", pt.RelationKey())
	}
}

func TestBindingHonorsLowerCaseTableNamesMode2Display(t *testing.T) {
	vt := buildBoundVirtualTable(t, "SELECT id FROM Users", "Shop", 2)
	pt := mustSinglePhysical(t, vt, "Users")
	assertPhysicalIdentity(t, pt, relation.Key{Database: "shop", Table: "users"}, "Shop", "Users")
}

func buildBoundVirtualTable(t *testing.T, sql, defaultDatabase string, lowerCaseTableNames int) *VirtualTable {
	t.Helper()
	stmt := parseSQLForTest(t, sql)
	vt, err := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider()).
		WithDefaultDatabase(defaultDatabase).
		WithCanonicalizer(relation.MustCanonicalizer(lowerCaseTableNames)).
		BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("BuildVirtualTable(%q): %v", sql, err)
	}
	if vt == nil {
		t.Fatalf("BuildVirtualTable(%q) returned nil", sql)
	}
	return vt
}

func mustSinglePhysical(t *testing.T, root *VirtualTable, table string) *VirtualTable {
	t.Helper()
	var matches []*VirtualTable
	for _, pt := range root.AllPhysicalTables() {
		if pt.GetRealNameO() == table || pt.GetRealNameL() == table {
			matches = append(matches, pt)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("want 1 physical table %q, got %d", table, len(matches))
	}
	return matches[0]
}

func mustPhysicalByKey(t *testing.T, root *VirtualTable, key relation.Key) *VirtualTable {
	t.Helper()
	var matches []*VirtualTable
	for _, pt := range root.AllPhysicalTables() {
		if pt.RelationKey() == key {
			matches = append(matches, pt)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("want 1 physical table %+v, got %d from %#v", key, len(matches), physicalKeys(root))
	}
	return matches[0]
}

func assertPhysicalIdentity(t *testing.T, pt *VirtualTable, key relation.Key, displayDB, displayTable string) {
	t.Helper()
	if pt == nil {
		t.Fatal("physical table is nil")
	}
	if !pt.IsPhysical() {
		t.Fatalf("type=%v, want physical", pt.Type)
	}
	if got := pt.RelationKey(); got != key {
		t.Fatalf("RelationKey=%+v, want %+v", got, key)
	}
	id := pt.RelationIdentity()
	if id.Key != key {
		t.Fatalf("Identity.Key=%+v, want %+v", id.Key, key)
	}
	if id.DisplayDatabase != displayDB || id.DisplayTable != displayTable {
		t.Fatalf("Identity display={%q %q}, want {%q %q}", id.DisplayDatabase, id.DisplayTable, displayDB, displayTable)
	}
	if pt.Schema.O != "" && pt.Schema.O != displayDB {
		t.Fatalf("Schema.O=%q, want display database %q", pt.Schema.O, displayDB)
	}
	if pt.GetRealNameO() != displayTable {
		t.Fatalf("RealName.O=%q, want display table %q", pt.GetRealNameO(), displayTable)
	}
}

func physicalKeys(root *VirtualTable) []relation.Key {
	var keys []relation.Key
	for _, pt := range root.AllPhysicalTables() {
		keys = append(keys, pt.RelationKey())
	}
	return keys
}

type anyNameColumnProvider struct{}

func (anyNameColumnProvider) GetTableColumns(_, _ string) []string {
	return []string{"id", "name", "x"}
}

func (anyNameColumnProvider) GetPrimaryKeyColumns(_, _ string) []string {
	return []string{"id"}
}

func buildCaseBoundVirtualTable(t *testing.T, sql, defaultDatabase string, mode int) *VirtualTable {
	t.Helper()
	vt, err := NewVirtualTableBuilder().
		WithColumnProvider(anyNameColumnProvider{}).
		WithDefaultDatabase(defaultDatabase).
		WithCanonicalizer(relation.MustCanonicalizer(mode)).
		BuildVirtualTable(parseSQLForTest(t, sql))
	if err != nil {
		t.Fatalf("BuildVirtualTable(%q): %v", sql, err)
	}
	return vt
}

func TestMode0FooAndFooStayDistinctPhysicalTables(t *testing.T) {
	vt := buildCaseBoundVirtualTable(t, "SELECT Foo.id, foo.id FROM Foo JOIN foo ON Foo.id = foo.id", "Shop", 0)
	foo := mustPhysicalByKey(t, vt, relation.Key{Database: "Shop", Table: "Foo"})
	bar := mustPhysicalByKey(t, vt, relation.Key{Database: "Shop", Table: "foo"})
	assertPhysicalIdentity(t, foo, relation.Key{Database: "Shop", Table: "Foo"}, "Shop", "Foo")
	assertPhysicalIdentity(t, bar, relation.Key{Database: "Shop", Table: "foo"}, "Shop", "foo")
	if foo.RelationKey() == bar.RelationKey() {
		t.Fatal("lower_case_table_names=0 must not collapse Foo and foo")
	}
}

func TestMode0DMLTargetDoesNotCollapseOntoCTEName(t *testing.T) {
	sql := "WITH foo AS (SELECT id FROM Bar) UPDATE Foo SET name = 'x' WHERE id IN (SELECT id FROM foo)"
	vt := buildCaseBoundVirtualTable(t, sql, "Shop", 0)
	target := mustPhysicalByKey(t, vt, relation.Key{Database: "Shop", Table: "Foo"})
	lineage := mustPhysicalByKey(t, vt, relation.Key{Database: "Shop", Table: "Bar"})
	assertPhysicalIdentity(t, target, relation.Key{Database: "Shop", Table: "Foo"}, "Shop", "Foo")
	assertPhysicalIdentity(t, lineage, relation.Key{Database: "Shop", Table: "Bar"}, "Shop", "Bar")
	var cteRefs []*VirtualTable
	vt.Walk(func(node *VirtualTable) bool {
		if node != nil && node.IsCTERef() && node.GetRealNameO() == "foo" {
			cteRefs = append(cteRefs, node)
		}
		return true
	})
	if len(cteRefs) == 0 {
		t.Fatal("expected CTE ref foo")
	}
	for _, ref := range cteRefs {
		if ref.IsPhysical() || ref.RelationKey().Database != "" {
			t.Fatalf("CTE foo leaked physical identity %+v", ref.RelationKey())
		}
		if ref.RelationKey() == target.RelationKey() {
			t.Fatal("CTE name foo collapsed onto DML target Foo")
		}
	}
}
