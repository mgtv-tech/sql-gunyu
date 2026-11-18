package mysqlfixture

import (
	"database/sql/driver"
	"encoding/json"
	"io"
	"strings"

	"github.com/DATA-DOG/go-sqlmock"
)

// ExpectCachedIndexMatrix declares the exact protocol responses for a warm
// catalog. The plan is synthetic ALL evidence, not a recorded MySQL result or
// an expected what-if winner. Any cache miss or unexpected I/O fails Verify.
func ExpectCachedIndexMatrix(r *IO, database, version, sql, table string, rows int64) {
	access := map[string]any{"table_name": table, "access_type": "ALL", "rows_examined_per_scan": rows,
		"rows_produced_per_join": rows / 10, "filtered": "10.00"}
	block := map[string]any{"select_id": 1, "cost_info": map[string]any{"query_cost": "1000.00"}}
	if strings.Contains(sql, " ORDER BY ") {
		block["ordering_operation"] = map[string]any{"using_filesort": true, "table": access}
	} else {
		block["table"] = access
	}
	expectIndexMatrixPlan(r, database, version, sql, block,
		[]IndexMatrixExplainRow{{ID: 1, Type: "SIMPLE", Alias: table, Method: "ALL"}})
	r.indexMatrixReads = 128
}

// IndexMatrixExplainRow is one synthetic tabular EXPLAIN access.
type IndexMatrixExplainRow struct {
	ID                         int
	Type, Alias, Method, Extra string
}

// ExpectIndexMatrixPlan serves reviewed synthetic EXPLAIN topology and the
// ordinary connection setup. It only substitutes the database I/O.
func ExpectIndexMatrixPlan(r *IO, database, version, sql string, block map[string]any, accesses []IndexMatrixExplainRow) {
	expectIndexMatrixPlan(r, database, version, sql, block, accesses)
	r.indexPlanReads = true
}

func expectIndexMatrixPlan(r *IO, database, version, sql string, block map[string]any, accesses []IndexMatrixExplainRow) {
	m := r.Mock
	m.MatchExpectationsInOrder(false)
	m.ExpectQuery("SELECT VERSION()").WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow(version)).RowsWillBeClosed()
	m.ExpectExec("USE `" + database + "`").WillReturnResult(sqlmock.NewResult(0, 0))
	expectSchema(m, database)
	tabular := sqlmock.NewRows([]string{"id", "select_type", "table", "type", "Extra"})
	for _, row := range accesses {
		tabular.AddRow(row.ID, row.Type, row.Alias, row.Method, row.Extra)
	}
	m.ExpectQuery("EXPLAIN " + sql).WillReturnRows(tabular).RowsWillBeClosed()
	wire, err := json.Marshal(map[string]any{"query_block": block})
	if err != nil {
		panic(err)
	}
	m.ExpectQuery("EXPLAIN FORMAT=JSON " + sql).
		WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(string(wire))).RowsWillBeClosed()
}

// Exact, bounded, read-only requests whose count depends on how many
// designs production discovers and costs. A change in candidate search must
// not require resetting mock expectations before checking its behavior.
func (r *IO) expectIndexMatrixRead(query string, args []driver.NamedValue) {
	if len(args) != 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.indexMatrixReads <= 0 {
		return
	}
	switch query {
	case serverCostQuery:
		r.Mock.ExpectQuery(query).WillReturnRows(sqlmock.NewRows([]string{"cost_name", "cost_value", "default_value"})).RowsWillBeClosed()
	case engineCostQuery:
		r.Mock.ExpectQuery(query).WillReturnRows(sqlmock.NewRows([]string{"engine_name", "cost_name", "cost_value", "default_value"})).RowsWillBeClosed()
	case "SHOW GLOBAL VARIABLES LIKE 'sort_buffer_size'":
		r.Mock.ExpectQuery(query).WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).AddRow("sort_buffer_size", "262144")).RowsWillBeClosed()
	default:
		return
	}
	r.indexMatrixReads--
}

// Complex plan search can read the same built-in cost settings many times.
// Keep exact query matching without adding a per-call sqlmock expectation.
func indexMatrixPlanRead(query string) driver.Rows {
	switch query {
	case serverCostQuery:
		return &indexMatrixRows{columns: []string{"cost_name", "cost_value", "default_value"}}
	case engineCostQuery:
		return &indexMatrixRows{columns: []string{"engine_name", "cost_name", "cost_value", "default_value"}}
	case "SHOW GLOBAL VARIABLES LIKE 'sort_buffer_size'":
		return &indexMatrixRows{columns: []string{"Variable_name", "Value"}, row: []driver.Value{"sort_buffer_size", "262144"}}
	default:
		return nil
	}
}

type indexMatrixRows struct {
	columns []string
	row     []driver.Value
}

func (r *indexMatrixRows) Columns() []string { return r.columns }
func (r *indexMatrixRows) Close() error      { return nil }
func (r *indexMatrixRows) Next(dest []driver.Value) error {
	if r.row == nil {
		return io.EOF
	}
	copy(dest, r.row)
	r.row = nil
	return nil
}
