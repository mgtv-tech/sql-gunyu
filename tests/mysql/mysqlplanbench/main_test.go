package main

import "testing"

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
