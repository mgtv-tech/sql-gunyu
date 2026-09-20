package explain

import (
	"strings"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
)

func TestExplainBindingSameNameCrossDatabaseWithoutAliasIsAmbiguous(t *testing.T) {
	sql := "SELECT db_a.users.id FROM db_a.users JOIN db_b.users ON db_a.users.id = db_b.users.id"
	explainJSON := `{
  "query_block": {
    "select_id": 1,
    "nested_loop": [
      {
        "table": {
          "table_name": "users",
          "access_type": "ALL",
          "rows_examined_per_scan": 10,
          "rows_produced_per_join": 10,
          "filtered": "100.00",
          "used_columns": ["id"]
        }
      },
      {
        "table": {
          "table_name": "users",
          "access_type": "ALL",
          "rows_examined_per_scan": 99,
          "rows_produced_per_join": 99,
          "filtered": "100.00",
          "used_columns": ["id"]
        }
      }
    ]
  }
}`
	vt := buildExplainBoundVirtualTable(t, sql, explainJSON)
	assertAllPhysicalBindings(t, vt, ExplainRelationAmbiguous)
	for _, pt := range vt.AllPhysicalTables() {
		if pt.TableAccess != nil {
			t.Fatalf("ambiguous EXPLAIN must not attach a guessed TableAccess to %s", pt.RelationKey().Encode())
		}
	}

	swappedJSON := strings.Replace(explainJSON, `"rows_examined_per_scan": 10`, `"rows_examined_per_scan": "__swap_a__"`, 1)
	swappedJSON = strings.Replace(swappedJSON, `"rows_examined_per_scan": 99`, `"rows_examined_per_scan": 10`, 1)
	swappedJSON = strings.Replace(swappedJSON, `"rows_examined_per_scan": "__swap_a__"`, `"rows_examined_per_scan": 99`, 1)
	swapped := buildExplainBoundVirtualTable(t, sql, swappedJSON)
	assertAllPhysicalBindings(t, swapped, ExplainRelationAmbiguous)
	for _, pt := range swapped.AllPhysicalTables() {
		if pt.TableAccess != nil {
			t.Fatalf("reversed nested_loop order must not guess TableAccess for %s", pt.RelationKey().Encode())
		}
	}
}

func TestExplainBindingDifferentAliasesAreMapped(t *testing.T) {
	sql := "SELECT a.id FROM db_a.users a JOIN db_b.users b ON a.id = b.id"
	explainJSON := `{
  "query_block": {
    "select_id": 1,
    "nested_loop": [
      {
        "table": {
          "table_name": "a",
          "access_type": "ALL",
          "rows_examined_per_scan": 10,
          "used_columns": ["id"]
        }
      },
      {
        "table": {
          "table_name": "b",
          "access_type": "ref",
          "rows_examined_per_scan": 1,
          "used_columns": ["id"]
        }
      }
    ]
  }
}`
	vt := buildExplainBoundVirtualTable(t, sql, explainJSON)
	bindings := vt.RelationBindings()
	if len(bindings) < 2 {
		t.Fatalf("bindings=%d, want mapped aliases", len(bindings))
	}
	byDB := map[string]ExplainRelationBinding{}
	for _, b := range bindings {
		if b.Status != ExplainRelationMapped {
			t.Fatalf("alias binding status=%s reason=%s", b.Status, b.Reason)
		}
		if b.Relation == nil || b.TableAccess == nil {
			t.Fatalf("mapped binding missing relation/access: %+v", b)
		}
		byDB[b.Relation.Key.Database] = b
	}
	if byDB["db_a"].TableAccess.TableName != "a" || byDB["db_a"].Relation.Key.Table != "users" {
		t.Fatalf("db_a.users alias a not mapped: %+v", byDB["db_a"])
	}
	if byDB["db_b"].TableAccess.TableName != "b" || byDB["db_b"].Relation.Key.Table != "users" {
		t.Fatalf("db_b.users alias b not mapped: %+v", byDB["db_b"])
	}
}

func TestExplainBindingUniqueTableNamesAreMapped(t *testing.T) {
	sql := "SELECT users.id FROM db_a.users JOIN db_b.orders ON users.id = orders.user_id"
	explainJSON := `{
  "query_block": {
    "select_id": 1,
    "nested_loop": [
      {
        "table": {
          "table_name": "users",
          "access_type": "ALL",
          "rows_examined_per_scan": 10,
          "used_columns": ["id"]
        }
      },
      {
        "table": {
          "table_name": "orders",
          "access_type": "ref",
          "rows_examined_per_scan": 2,
          "used_columns": ["user_id"]
        }
      }
    ]
  }
}`
	vt := buildExplainBoundVirtualTable(t, sql, explainJSON)
	bindings := vt.RelationBindings()
	if len(bindings) < 2 {
		t.Fatalf("bindings=%d, want unique table-name mappings", len(bindings))
	}
	byTable := map[string]ExplainRelationBinding{}
	for _, b := range bindings {
		if b.Status != ExplainRelationMapped || b.Relation == nil || b.TableAccess == nil {
			t.Fatalf("unique names must map, got %+v", b)
		}
		byTable[b.Relation.Key.Table] = b
	}
	users := byTable["users"]
	orders := byTable["orders"]
	if users.Relation.Key != (relation.Key{Database: "db_a", Table: "users"}) || users.TableAccess.TableName != "users" {
		t.Fatalf("users mapping=%+v", users)
	}
	if orders.Relation.Key != (relation.Key{Database: "db_b", Table: "orders"}) || orders.TableAccess.TableName != "orders" {
		t.Fatalf("orders mapping=%+v", orders)
	}
}

func buildExplainBoundVirtualTable(t *testing.T, sql, explainJSON string) *VirtualTable {
	t.Helper()
	stmt := parseSQLForTest(t, sql)
	if _, ok := stmt.(*parser.SelectStmt); !ok {
		t.Fatalf("expected SelectStmt, got %T", stmt)
	}
	vt, err := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider()).
		BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("BuildVirtualTable(%q): %v", sql, err)
	}
	vt.MapToExplain(parseExplainJSON(t, explainJSON))
	return vt
}

func assertAllPhysicalBindings(t *testing.T, vt *VirtualTable, want ExplainRelationBindingStatus) {
	t.Helper()
	phys := vt.AllPhysicalTables()
	if len(phys) != 2 {
		t.Fatalf("physical tables=%d, want 2", len(phys))
	}
	bindings := vt.RelationBindings()
	if len(bindings) < 2 {
		t.Fatalf("bindings=%d, want at least 2", len(bindings))
	}
	for _, b := range bindings {
		if b.Status != want {
			t.Fatalf("binding status=%s reason=%q, want %s", b.Status, b.Reason, want)
		}
	}
}
