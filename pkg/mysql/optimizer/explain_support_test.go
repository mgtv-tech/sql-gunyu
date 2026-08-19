package optimizer

import (
	"errors"
	"testing"

	sqlgunyu "git.imgo.tv/ft/sql-gunyu"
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
