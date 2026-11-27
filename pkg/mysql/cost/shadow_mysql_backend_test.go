package cost

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestShadowMySQLBackendRequiresExplicitDDLPermission(t *testing.T) {
	backend := NewShadowMySQLWhatIfBackend(nil, ShadowMySQLBackendConfig{Enabled: true, ShadowSchema: "shadow"})
	plan, err := backend.Optimize(context.Background(), &LogicalQuery{}, &PhysicalDesign{}, DefaultGlobalOptimizeOptions())
	if err != nil {
		t.Fatal(err)
	}
	if plan == nil || plan.Valid || len(plan.Unsupported) == 0 {
		t.Fatalf("plan=%#v, want explicit disabled result", plan)
	}
}

func TestShadowMySQLBackendCreatesExplainsAndDropsInvisibleIndex(t *testing.T) {
	gormDB, mock, cleanup := newShadowMockDB(t)
	defer cleanup()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT VERSION()")).
		WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("8.4.0"))
	dbCtx := db.NewDBContext(context.Background(), gormDB)

	stmt := parseShadowStatement(t, "SELECT id FROM orders WHERE user_id = 42")
	query := &LogicalQuery{Statement: stmt}
	index := &db.VirtualIndex{TableL: "orders", TableO: "orders", Name: "idx_orders_user_id", ColumnsL: []string{"user_id"}}
	design := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		tableKey("orders"): {AddedIndexes: []*db.VirtualIndex{index}, RemovedIndexes: map[string]bool{}},
	}}
	backend := NewShadowMySQLWhatIfBackend(dbCtx, ShadowMySQLBackendConfig{
		Enabled: true, AllowShadowDDL: true, ShadowSchema: "shadow", IndexNamePrefix: "_test_", RefreshStatistics: true,
	})

	expectShadowSessionCapture(mock, "app")
	mock.ExpectExec(regexp.QuoteMeta("USE `shadow`")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SET SESSION optimizer_switch='use_invisible_indexes=on'")).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("CREATE INDEX `_test_[0-9a-f]+` ON `shadow`\\.`orders` \\(`user_id`\\) INVISIBLE").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("ANALYZE TABLE `shadow`.`orders`")).
		WillReturnResult(sqlmock.NewResult(0, 0))
	explainJSON := `{"query_block":{"select_id":1,"cost_info":{"query_cost":"12.5"},"table":{"table_name":"orders","access_type":"ALL","rows_examined_per_scan":1000,"rows_produced_per_join":10,"filtered":"1.0","cost_info":{"read_cost":"10","eval_cost":"2.5"}}}}`
	mock.ExpectQuery(regexp.QuoteMeta("EXPLAIN FORMAT=JSON SELECT id FROM orders WHERE user_id = 42")).
		WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(explainJSON))
	mock.ExpectExec("DROP INDEX `_test_[0-9a-f]+` ON `shadow`\\.`orders`").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("ANALYZE TABLE `shadow`.`orders`")).
		WillReturnResult(sqlmock.NewResult(0, 0))
	expectShadowSessionRestore(mock, "app")

	plan, err := backend.Optimize(context.Background(), query, design, DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	if plan.TotalCost != 12.5 || plan.Root.Operator != PlanTableScan || plan.Root.Details["source"] != "SHADOW_MYSQL" {
		t.Fatalf("plan=%#v", plan)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestShadowExplainMapsTemporaryIndexBackToCandidate(t *testing.T) {
	result := &explain.ExplainResult{QueryBlock: &explain.ExplainQueryBlock{
		CostInfo: &explain.ExplainCostInfo{QueryCost: 4},
		Table: &explain.ExplainTableAccess{
			TableName: "orders", AccessType: "ref", Keys: []string{"_sg_temp"},
			RowsExaminedPerScan: 2, RowsProducedPerJoin: 2,
			CostInfo: &explain.ExplainCostInfo{ReadCost: 3, EvalCost: 1},
		},
	}}
	plan := shadowExplainToPlan(result, map[string]IndexRef{"_sg_temp": {Table: "orders", Name: "idx_orders_user_id"}})
	if plan == nil || !plan.Valid || len(plan.UsedIndexes) != 1 || plan.UsedIndexes[0].Name != "idx_orders_user_id" {
		t.Fatalf("plan=%#v", plan)
	}
}

func TestShadowMySQLBackendCleansUpIndexWhenExplainFails(t *testing.T) {
	gormDB, mock, cleanup := newShadowMockDB(t)
	defer cleanup()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT VERSION()")).
		WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("8.4.0"))
	dbCtx := db.NewDBContext(context.Background(), gormDB)
	stmt := parseShadowStatement(t, "SELECT id FROM orders")
	index := &db.VirtualIndex{TableL: "orders", Name: "idx_orders_id", ColumnsL: []string{"id"}}
	design := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		tableKey("orders"): {AddedIndexes: []*db.VirtualIndex{index}, RemovedIndexes: map[string]bool{}},
	}}
	backend := NewShadowMySQLWhatIfBackend(dbCtx, ShadowMySQLBackendConfig{
		Enabled: true, AllowShadowDDL: true, ShadowSchema: "shadow", IndexNamePrefix: "_fail_",
	})
	expectShadowSessionCapture(mock, "app")
	mock.ExpectExec(regexp.QuoteMeta("USE `shadow`")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SET SESSION optimizer_switch='use_invisible_indexes=on'")).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("CREATE INDEX `_fail_[0-9a-f]+` ON `shadow`\\.`orders` \\(`id`\\) INVISIBLE").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(regexp.QuoteMeta("EXPLAIN FORMAT=JSON SELECT id FROM orders")).
		WillReturnError(errors.New("explain failed"))
	mock.ExpectExec("DROP INDEX `_fail_[0-9a-f]+` ON `shadow`\\.`orders`").
		WillReturnResult(sqlmock.NewResult(0, 0))
	expectShadowSessionRestore(mock, "app")

	if _, err := backend.Optimize(context.Background(), &LogicalQuery{Statement: stmt}, design, DefaultGlobalOptimizeOptions()); err == nil {
		t.Fatal("expected EXPLAIN failure")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestShadowMySQLBackendSurfacesExplainAndCleanupFailures(t *testing.T) {
	gormDB, mock, cleanup := newShadowMockDB(t)
	defer cleanup()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT VERSION()")).
		WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("8.4.0"))
	dbCtx := db.NewDBContext(context.Background(), gormDB)
	stmt := parseShadowStatement(t, "SELECT id FROM orders")
	index := &db.VirtualIndex{TableL: "orders", Name: "idx_orders_id", ColumnsL: []string{"id"}}
	design := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		tableKey("orders"): {AddedIndexes: []*db.VirtualIndex{index}, RemovedIndexes: map[string]bool{}},
	}}
	backend := NewShadowMySQLWhatIfBackend(dbCtx, ShadowMySQLBackendConfig{
		Enabled: true, AllowShadowDDL: true, ShadowSchema: "shadow", IndexNamePrefix: "_fail_",
	})
	expectShadowSessionCapture(mock, "app")
	mock.ExpectExec(regexp.QuoteMeta("USE `shadow`")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SET SESSION optimizer_switch='use_invisible_indexes=on'")).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("CREATE INDEX `_fail_[0-9a-f]+` ON `shadow`\\.`orders` \\(`id`\\) INVISIBLE").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(regexp.QuoteMeta("EXPLAIN FORMAT=JSON SELECT id FROM orders")).
		WillReturnError(errors.New("explain failed"))
	mock.ExpectExec("DROP INDEX `_fail_[0-9a-f]+` ON `shadow`\\.`orders`").
		WillReturnError(errors.New("drop failed"))
	expectShadowSessionRestore(mock, "app")

	_, err := backend.Optimize(context.Background(), &LogicalQuery{Statement: stmt}, design, DefaultGlobalOptimizeOptions())
	if err == nil || !strings.Contains(err.Error(), "explain failed") || !strings.Contains(err.Error(), "shadow cleanup failed") {
		t.Fatalf("combined failure=%v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestShadowMySQLBackendRestoresSessionWhenSetupFails(t *testing.T) {
	gormDB, mock, cleanup := newShadowMockDB(t)
	defer cleanup()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT VERSION()")).
		WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("8.4.0"))
	dbCtx := db.NewDBContext(context.Background(), gormDB)
	stmt := parseShadowStatement(t, "SELECT id FROM orders")
	backend := NewShadowMySQLWhatIfBackend(dbCtx, ShadowMySQLBackendConfig{
		Enabled: true, AllowShadowDDL: true, ShadowSchema: "shadow",
	})

	expectShadowSessionCapture(mock, "app")
	mock.ExpectExec(regexp.QuoteMeta("USE `shadow`")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SET SESSION optimizer_switch='use_invisible_indexes=on'")).
		WillReturnError(errors.New("set optimizer switch failed"))
	expectShadowSessionRestore(mock, "app")

	_, err := backend.Optimize(context.Background(), &LogicalQuery{Statement: stmt}, &PhysicalDesign{}, DefaultGlobalOptimizeOptions())
	if err == nil || !strings.Contains(err.Error(), "set optimizer switch failed") {
		t.Fatalf("setup failure=%v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestShadowMySQLBackendDiscardsConnectionWithoutOriginalSchema(t *testing.T) {
	gormDB, mock, cleanup := newShadowMockDB(t)
	defer cleanup()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT VERSION()")).
		WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("8.4.0"))
	dbCtx := db.NewDBContext(context.Background(), gormDB)
	stmt := parseShadowStatement(t, "SELECT 1")
	backend := NewShadowMySQLWhatIfBackend(dbCtx, ShadowMySQLBackendConfig{
		Enabled: true, AllowShadowDDL: true, ShadowSchema: "shadow",
	})

	expectShadowSessionCapture(mock, nil)
	mock.ExpectExec(regexp.QuoteMeta("USE `shadow`")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SET SESSION optimizer_switch='use_invisible_indexes=on'")).
		WillReturnResult(sqlmock.NewResult(0, 0))
	explainJSON := `{"query_block":{"select_id":1,"cost_info":{"query_cost":"1"}}}`
	mock.ExpectQuery(regexp.QuoteMeta("EXPLAIN FORMAT=JSON SELECT 1")).
		WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(explainJSON))
	mock.ExpectExec(regexp.QuoteMeta("SET SESSION optimizer_switch = ?")).
		WithArgs(shadowOriginalOptimizerSwitch).
		WillReturnResult(sqlmock.NewResult(0, 0))

	plan, err := backend.Optimize(context.Background(), &LogicalQuery{Statement: stmt}, &PhysicalDesign{}, DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	sqlDB, err := gormDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	if open := sqlDB.Stats().OpenConnections; open != 0 {
		t.Fatalf("open connections=%d, want discarded session", open)
	}
}

const shadowOriginalOptimizerSwitch = "index_merge=on,use_invisible_indexes=off"

func expectShadowSessionCapture(mock sqlmock.Sqlmock, schema any) {
	mock.ExpectQuery(regexp.QuoteMeta("SELECT DATABASE(), @@SESSION.optimizer_switch")).
		WillReturnRows(sqlmock.NewRows([]string{"DATABASE()", "@@SESSION.optimizer_switch"}).
			AddRow(schema, shadowOriginalOptimizerSwitch))
}

func expectShadowSessionRestore(mock sqlmock.Sqlmock, schema string) {
	mock.ExpectExec(regexp.QuoteMeta("SET SESSION optimizer_switch = ?")).
		WithArgs(shadowOriginalOptimizerSwitch).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("USE `" + schema + "`")).
		WillReturnResult(sqlmock.NewResult(0, 0))
}

func newShadowMockDB(t *testing.T) (*gorm.DB, sqlmock.Sqlmock, func()) {
	t.Helper()
	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	gormDB, err := gorm.Open(mysql.New(mysql.Config{Conn: sqlDB, SkipInitializeWithVersion: true}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	return gormDB, mock, func() { _ = sqlDB.Close() }
}

func parseShadowStatement(t *testing.T, sql string) parser.StmtNode {
	t.Helper()
	stmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatal(err)
	}
	return parser.ConvertTiDBStmtToCustom(stmt)
}

func TestShadowMySQLBackendRejectsUnsafeExplainSQLBeforeDatabaseAccess(t *testing.T) {
	for _, query := range []string{
		"/*M!100500 ANALYZE */ SELECT id FROM orders",
		"SELECT /*!80045 id */ FROM orders",
	} {
		gormDB, mock, cleanup := newShadowMockDB(t)
		mock.ExpectQuery(regexp.QuoteMeta("SELECT VERSION()")).
			WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("8.4.0"))
		dbCtx := db.NewDBContext(context.Background(), gormDB)
		stmt := parseShadowStatement(t, query)
		backend := NewShadowMySQLWhatIfBackend(dbCtx, ShadowMySQLBackendConfig{
			Enabled: true, AllowShadowDDL: true, ShadowSchema: "shadow",
		})

		estimate, err := backend.Optimize(context.Background(), &LogicalQuery{Statement: stmt}, &PhysicalDesign{}, DefaultGlobalOptimizeOptions())
		if err != nil {
			cleanup()
			t.Fatalf("Optimize(%q) error = %v, want unsupported estimate without DB execution", query, err)
		}
		if estimate == nil || estimate.Valid || len(estimate.Unsupported) == 0 {
			cleanup()
			t.Fatalf("Optimize(%q) estimate = %+v, want invalid unsupported estimate", query, estimate)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			cleanup()
			t.Fatalf("unexpected shadow DB execution for %q: %v", query, err)
		}
		cleanup()
	}
}
