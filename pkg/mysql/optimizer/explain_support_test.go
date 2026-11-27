package optimizer

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	sqlgunyu "github.com/mgtv-tech/sql-gunyu"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestCheckExplainSupport(t *testing.T) {
	tests := []struct {
		name            string
		sql             string
		wantUnsupported bool
		wantOtherError  bool
	}{
		{name: "select", sql: "SELECT * FROM orders WHERE user_id = 42"},
		{name: "cte", sql: "WITH recent AS (SELECT id FROM orders) SELECT id FROM recent"},
		{name: "union", sql: "SELECT id FROM current_orders UNION ALL SELECT id FROM archived_orders"},
		{name: "update", sql: "UPDATE orders SET status = 'paid' WHERE id = 42"},
		{name: "show", sql: "SHOW TABLES", wantUnsupported: true},
		{name: "commit", sql: "COMMIT", wantUnsupported: true},
		{name: "ddl", sql: "ALTER TABLE orders ADD INDEX idx_user_id (user_id)", wantUnsupported: true},
		{name: "analyze_modifier", sql: "ANALYZE SELECT SLEEP(60)", wantUnsupported: true},
		{name: "for_connection", sql: "FOR CONNECTION 7", wantUnsupported: true},
		{name: "conditional_comment_analyze", sql: "/*!80045 ANALYZE */ SELECT 1", wantUnsupported: true},
		{name: "multi_statement", sql: "SELECT 1; DROP TABLE orders", wantUnsupported: true},
		{name: "parenthesized_union", sql: "(SELECT id FROM orders) UNION (SELECT id FROM archived_orders)"},
		{name: "optimizer_hint_and_string_literal", sql: "SELECT /*+ NO_RANGE_OPTIMIZATION(orders idx) */ 'a; /*!80045 */' FROM orders"},
		{name: "invalid", sql: "SELECT FROM", wantOtherError: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckExplainSupport(tt.sql)
			if tt.wantUnsupported {
				if !errors.Is(err, sqlgunyu.ErrExplainUnsupported) {
					t.Fatalf("CheckExplainSupport() error = %v, want sqlgunyu.ErrExplainUnsupported", err)
				}
				return
			}
			if tt.wantOtherError {
				if err == nil || errors.Is(err, sqlgunyu.ErrExplainUnsupported) {
					t.Fatalf("CheckExplainSupport() error = %v, want non-capability error", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("CheckExplainSupport() error = %v", err)
			}
		})
	}
}

func TestExplainExecutionSinksRejectUnsafeSQLBeforeDatabase(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New(): %v", err)
	}
	defer sqlDB.Close()

	gormDB, err := gorm.Open(gormmysql.New(gormmysql.Config{
		Conn:                      sqlDB,
		SkipInitializeWithVersion: true,
	}), &gorm.Config{
		DisableAutomaticPing: true,
		Logger:               logger.Discard,
	})
	if err != nil {
		t.Fatalf("gorm.Open(): %v", err)
	}
	dbCtx := db.NewDBContext(context.Background(), gormDB)
	opt := NewOptimizer()

	unsafeCases := []string{
		"ANALYZE SELECT SLEEP(60)",
		"FOR CONNECTION 1",
		"/*!90000 ANALYZE */ SELECT 1",
		"SELECT 1; DROP TABLE orders",
	}
	for _, query := range unsafeCases {
		if _, err := opt.ExplainRows(dbCtx, query); !errors.Is(err, sqlgunyu.ErrExplainUnsupported) {
			t.Fatalf("ExplainRows(%q) error = %v, want sqlgunyu.ErrExplainUnsupported", query, err)
		}
		if _, err := executeExplainJSON(dbCtx, query); !errors.Is(err, sqlgunyu.ErrExplainUnsupported) {
			t.Fatalf("executeExplainJSON(%q) error = %v, want sqlgunyu.ErrExplainUnsupported", query, err)
		}
	}

	for _, query := range []string{
		"/*M!100500 ANALYZE */ SELECT id FROM orders WHERE user_id = 1",
		"SELECT /*!80045 id */ FROM orders WHERE user_id = 1",
	} {
		result, err := opt.Analyze(dbCtx, query)
		if err != nil {
			t.Fatalf("Analyze(%q) error = %v, want AST-only unsupported fallback", query, err)
		}
		if result == nil || result.NativeExplain != nil {
			t.Fatalf("Analyze(%q) NativeExplain = %#v, want nil", query, result)
		}
		if result.WhatIf == nil || result.WhatIf.Status != StatusNotEvaluableUnsupported {
			t.Fatalf("Analyze(%q) WhatIf = %#v, want StatusNotEvaluableUnsupported", query, result.WhatIf)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unexpected database query executed: %v", err)
	}
}
