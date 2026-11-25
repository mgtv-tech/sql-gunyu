package main

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

const canonicalWorkloadFile = "../workloads/canonical.yaml"

func TestMySQLStatementQueryCostSumsUnionQueryBlocks(t *testing.T) {
	doc := map[string]any{
		"query_block": map[string]any{
			"union_result": map[string]any{
				"query_specifications": []any{
					map[string]any{"query_block": map[string]any{"cost_info": map[string]any{"query_cost": "20160.65"}}},
					map[string]any{"query_block": map[string]any{"cost_info": map[string]any{"query_cost": "20162.75"}}},
				},
			},
		},
	}
	if got, want := mysqlStatementQueryCost(doc), 40323.40; got != want {
		t.Fatalf("query cost=%.2f, want %.2f", got, want)
	}
}

func TestMySQLStatementQueryCostKeepsTopLevelCostForOrdinaryQuery(t *testing.T) {
	doc := map[string]any{
		"query_block": map[string]any{
			"cost_info": map[string]any{"query_cost": "3044.55"},
			"nested_loop": []any{
				map[string]any{"query_block": map[string]any{"cost_info": map[string]any{"query_cost": "843.55"}}},
			},
		},
	}
	if got, want := mysqlStatementQueryCost(doc), 3044.55; got != want {
		t.Fatalf("query cost=%.2f, want %.2f", got, want)
	}
}

func TestMySQLStatementQueryCostDoesNotPromoteNestedDerivedUnion(t *testing.T) {
	doc := map[string]any{
		"query_block": map[string]any{
			"cost_info": map[string]any{"query_cost": "1498.41"},
			"table": map[string]any{
				"materialized_from_subquery": map[string]any{
					"query_block": map[string]any{
						"union_result": map[string]any{
							"query_specifications": []any{
								map[string]any{"query_block": map[string]any{"cost_info": map[string]any{"query_cost": "20156.35"}}},
								map[string]any{"query_block": map[string]any{"cost_info": map[string]any{"query_cost": "20206.15"}}},
							},
						},
					},
				},
			},
		},
	}
	if got, want := mysqlStatementQueryCost(doc), 1498.41; got != want {
		t.Fatalf("query cost=%.2f, want top-level derived scan cost %.2f", got, want)
	}
}

func TestMySQLCostAvailabilityAllowsOnlyDMLWithoutNativeCost(t *testing.T) {
	dml := benchCase{ID: "DML", SQL: "UPDATE gc_orders SET note = 'x' WHERE id = 1"}
	unavailable, err := mysqlCostAvailability(dml, mysqlPlan{}, mysqlPlan{})
	if err != nil || !unavailable {
		t.Fatalf("DML availability=%t err=%v, want explicitly unavailable", unavailable, err)
	}
	selectCase := benchCase{ID: "SELECT", SQL: "SELECT id FROM gc_orders"}
	if _, err := mysqlCostAvailability(selectCase, mysqlPlan{}, mysqlPlan{}); err == nil {
		t.Fatal("SELECT without native cost was accepted")
	}
	if _, err := mysqlCostAvailability(dml, mysqlPlan{QueryCost: 1}, mysqlPlan{}); err == nil {
		t.Fatal("partially available DML native costs were accepted")
	}
}

func TestMySQLCostLabelDoesNotPresentUnavailableDMLCostAsZero(t *testing.T) {
	if got := mysqlCostLabel(0, true); got != "N/A" {
		t.Fatalf("unavailable MySQL cost label=%q, want N/A", got)
	}
	if got := mysqlCostLabel(12.345, false); got != "12.35" {
		t.Fatalf("available MySQL cost label=%q, want 12.35", got)
	}
}

func TestAnalyzeTablesDetectsResultSetErrorRows(t *testing.T) {
	t.Run("error_row_fails", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })

		caseDef := benchCase{Tables: []string{"gc_users"}}
		mock.ExpectQuery(regexp.QuoteMeta("ANALYZE TABLE `test_gunyu`.`gc_users`")).
			WillReturnRows(sqlmock.NewRows([]string{"Table", "Op", "Msg_type", "Msg_text"}).
				AddRow("test_gunyu.gc_users", "analyze", "Error", "Table 'test_gunyu.gc_users' doesn't exist").
				AddRow("test_gunyu.gc_users", "analyze", "status", "Operation failed"))

		err = analyzeTables(context.Background(), db, "test_gunyu", caseDef)
		if err == nil {
			t.Fatal("analyzeTables returned nil on Error result row, want error")
		}
		if !strings.Contains(err.Error(), "doesn't exist") {
			t.Fatalf("unexpected error: %v", err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("status_and_note_rows_pass", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })

		caseDef := benchCase{Tables: []string{"gc_users"}}
		mock.ExpectQuery(regexp.QuoteMeta("ANALYZE TABLE `test_gunyu`.`gc_users`")).
			WillReturnRows(sqlmock.NewRows([]string{"Table", "Op", "Msg_type", "Msg_text"}).
				AddRow("test_gunyu.gc_users", "analyze", "note", "Table is already up to date").
				AddRow("test_gunyu.gc_users", "analyze", "status", "OK"))

		if err := analyzeTables(context.Background(), db, "test_gunyu", caseDef); err != nil {
			t.Fatalf("analyzeTables returned unexpected error: %v", err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestVerifyRequiredTables(t *testing.T) {
	cases := []benchCase{
		{Tables: []string{"gc_users"}},
		{Tables: []string{"gc_orders"}, CandidateIndexes: []benchIndex{{Table: "gc_events", Name: "idx_gc_events_a", Columns: []string{"id"}}}},
	}

	t.Run("missing_tables_reports_actionable_hint", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })

		mock.ExpectQuery(regexp.QuoteMeta("SELECT TABLE_NAME FROM information_schema.tables WHERE TABLE_SCHEMA = ? AND LOWER(TABLE_NAME) IN (?, ?, ?)")).
			WithArgs("test_gunyu", "gc_events", "gc_orders", "gc_users").
			WillReturnRows(sqlmock.NewRows([]string{"TABLE_NAME"}).AddRow("gc_users"))

		err = verifyRequiredTables(context.Background(), db, "test_gunyu", cases)
		if err == nil {
			t.Fatal("verifyRequiredTables returned nil when tables were missing")
		}
		for _, want := range []string{"gc_events, gc_orders", "-prepare-local-from"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("error %q missing %q", err.Error(), want)
			}
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("all_tables_present_passes", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })

		mock.ExpectQuery(regexp.QuoteMeta("SELECT TABLE_NAME FROM information_schema.tables WHERE TABLE_SCHEMA = ? AND LOWER(TABLE_NAME) IN (?, ?, ?)")).
			WithArgs("test_gunyu", "gc_events", "gc_orders", "gc_users").
			WillReturnRows(sqlmock.NewRows([]string{"TABLE_NAME"}).
				AddRow("gc_events").
				AddRow("gc_orders").
				AddRow("gc_users"))

		if err := verifyRequiredTables(context.Background(), db, "test_gunyu", cases); err != nil {
			t.Fatalf("verifyRequiredTables returned unexpected error: %v", err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
}
