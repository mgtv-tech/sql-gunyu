package optimizer

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func parseNativeExplainJSON(t *testing.T, raw string) *explain.ExplainResult {
	t.Helper()
	var doc explain.ExplainJsonResult
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("parse EXPLAIN JSON: %v", err)
	}
	return &explain.ExplainResult{QueryBlock: explain.ConvertToQueryBlock(doc.QueryBlock)}
}

func TestNativeAccessSnapshotMappedRelationKeepsDatabasePhysicalTableAliasAndStatus(t *testing.T) {
	sql := "SELECT a.id FROM db_a.users a JOIN db_b.users b ON a.id = b.id"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatal(err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	vt, err := explain.NewVirtualTableBuilder().
		WithColumnProvider(anyCaseColumnProvider{}).
		WithDefaultDatabase("db_a").
		WithCanonicalizer(relation.MustCanonicalizer(1)).
		BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("BuildVirtualTable: %v", err)
	}
	explainJSON := `{
  "query_block": {
    "select_id": 1,
    "cost_info": {"query_cost": "12.50"},
    "nested_loop": [
      {
        "table": {
          "table_name": "a",
          "access_type": "ALL",
          "rows_examined_per_scan": 10,
          "rows_produced_per_join": 10,
          "filtered": "100.00",
          "used_columns": ["id"]
        }
      },
      {
        "table": {
          "table_name": "b",
          "access_type": "ref",
          "key": "PRIMARY",
          "rows_examined_per_scan": 1,
          "rows_produced_per_join": 1,
          "filtered": "100.00",
          "used_columns": ["id"]
        }
      }
    ]
  }
}`
	plan := parseNativeExplainJSON(t, explainJSON)
	vt.MapToExplain(*plan)
	baseline := buildNativeExplainBaseline(&AnalyzeContext{VTable: vt, ExplainJSON: plan})
	if baseline == nil || len(baseline.Accesses) != 2 {
		t.Fatalf("Accesses=%#v, want 2 mapped snapshots", baseline)
	}

	byAlias := map[string]NativeAccessSnapshot{}
	for _, access := range baseline.Accesses {
		if access.Alias != "" {
			byAlias[access.Alias] = access
		}
	}
	a := byAlias["a"]
	if a.Database != "db_a" || a.PhysicalTable != "users" || a.Alias != "a" || a.BindingStatus != string(explain.ExplainRelationMapped) {
		t.Fatalf("alias a snapshot = %+v, want database/physical_table/alias/binding_status", a)
	}
	if a.AccessMethod != "ALL" {
		t.Fatalf("alias a access_method = %q", a.AccessMethod)
	}
	b := byAlias["b"]
	if b.Database != "db_b" || b.PhysicalTable != "users" || b.Alias != "b" || b.BindingStatus != string(explain.ExplainRelationMapped) {
		t.Fatalf("alias b snapshot = %+v, want database/physical_table/alias/binding_status", b)
	}
	if b.IndexUsed != "PRIMARY" {
		t.Fatalf("alias b index = %q", b.IndexUsed)
	}

	payload, err := json.Marshal(baseline.Accesses)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{`"database":"db_a"`, `"database":"db_b"`, `"physical_table":"users"`, `"alias":"a"`, `"alias":"b"`, `"binding_status":"MAPPED"`} {
		if !strings.Contains(string(payload), fragment) {
			t.Fatalf("NativeAccessSnapshot JSON missing %s: %s", fragment, payload)
		}
	}
}
