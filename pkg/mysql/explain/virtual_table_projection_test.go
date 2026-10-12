package explain

import (
	"slices"
	"testing"
)

func TestBuildVirtualTableTracksProjectionDependenciesPerPhysicalTable(t *testing.T) {
	stmt := parseSQLForTest(t, "SELECT u.name, o.amount FROM users u JOIN orders o ON u.id = o.user_id WHERE o.created_at > '2026-01-01'")
	root, err := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider()).
		BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}

	tables := physicalTablesByName(root)
	if got, want := tables["users"].ProjectedColumns.Items(), []string{"name"}; !slices.Equal(got, want) {
		t.Fatalf("users projected columns = %v, want %v", got, want)
	}
	if got, want := tables["orders"].ProjectedColumns.Items(), []string{"amount"}; !slices.Equal(got, want) {
		t.Fatalf("orders projected columns = %v, want %v", got, want)
	}
}

func TestBuildVirtualTableTracksTableWildcardPerPhysicalTable(t *testing.T) {
	stmt := parseSQLForTest(t, "SELECT o.*, u.name FROM users u JOIN orders o ON u.id = o.user_id")
	root, err := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider()).
		BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}

	tables := physicalTablesByName(root)
	if tables["users"].HasWildcardProjection {
		t.Fatal("users must not inherit orders table wildcard")
	}
	if !tables["orders"].HasWildcardProjection {
		t.Fatal("orders table wildcard was not preserved")
	}
}

func physicalTablesByName(root *VirtualTable) map[string]*VirtualTable {
	tables := make(map[string]*VirtualTable)
	for _, table := range root.AllPhysicalTables() {
		tables[table.GetRealNameL()] = table
	}
	return tables
}
