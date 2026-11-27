package explain

import (
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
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

func TestExplainBindingTableAttachedSubqueryIsMapped(t *testing.T) {
	const sql = "SELECT e.id, e.first_name, e.department, e.score FROM employees e WHERE e.score > (SELECT AVG(e2.score) FROM employees e2 WHERE e2.department = e.department) LIMIT 20"
	const explainJSON = `{
  "query_block": {
    "select_id": 1,
    "table": {
      "table_name": "e",
      "access_type": "ALL",
      "rows_examined_per_scan": 299443,
      "attached_subqueries": [
        {
          "dependent": true,
          "cacheable": false,
          "query_block": {
            "select_id": 2,
            "table": {
              "table_name": "e2",
              "access_type": "ALL",
              "rows_examined_per_scan": 299443,
              "filtered": "10.00"
            }
          }
        }
      ]
    }
  }
}`

	result := parseExplainJSON(t, explainJSON)
	if result.QueryBlock == nil || len(result.QueryBlock.AttachedSubqueries) != 1 {
		t.Fatalf("attached subqueries = %#v, want one promoted table-level subquery", result.QueryBlock)
	}

	accesses := GetAllExplainTableAccesses(&result)
	if len(accesses) != 2 {
		t.Fatalf("all table accesses = %#v, want outer and correlated subquery accesses", accesses)
	}
	accessByAlias := make(map[string]*ExplainTableAccess, len(accesses))
	for _, access := range accesses {
		accessByAlias[access.TableName] = access
	}
	if accessByAlias["e"] == nil || accessByAlias["e2"] == nil {
		t.Fatalf("table accesses = %#v, want aliases e and e2", accessByAlias)
	}
	if accessByAlias["e2"].RowsExaminedPerScan != 299443 {
		t.Fatalf("e2 rows examined = %d, want 299443", accessByAlias["e2"].RowsExaminedPerScan)
	}

	stmt := parseSQLForTest(t, sql)
	provider := &mockColumnProvider{tables: map[string][]string{
		"employees": {"id", "first_name", "department", "score"},
	}}
	vt, err := NewVirtualTableBuilder().WithColumnProvider(provider).BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("BuildVirtualTable(%q): %v", sql, err)
	}
	bindings := vt.MapToExplain(result)
	if len(bindings) != 2 {
		t.Fatalf("bindings = %#v, want two physical aliases", bindings)
	}
	for _, binding := range bindings {
		if binding.Status != ExplainRelationMapped || binding.Relation == nil || binding.TableAccess == nil {
			t.Fatalf("binding = %+v, want mapped relation and table access", binding)
		}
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
