package postgresqltestenv

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestRecordingDBTracksSwallowedCalls(t *testing.T) {
	for _, pinned := range []bool{false, true} {
		name := "pool"
		if pinned {
			name = "pinned"
		}
		t.Run(name, func(t *testing.T) {
			r := NewRecordingDB(t)
			r.Mock.ExpectQuery("SELECT current_setting('server_version_num')").WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow("170000"))
			var query interface {
				QueryRowContext(context.Context, string, ...any) *sql.Row
			} = r.DB
			if pinned {
				conn, err := r.DB.Conn(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				query = conn
			}
			var version string
			if err := query.QueryRowContext(context.Background(), "SELECT current_setting('server_version_num')").Scan(&version); err != nil || version != "170000" {
				t.Fatalf("version=%q error=%v", version, err)
			}
			if err := r.Verify(); err != nil {
				t.Fatal(err)
			}
			_ = query.QueryRowContext(context.Background(), "SELECT unexpected").Scan(&version)
			if r.Verify() == nil || r.Calls() != 2 {
				t.Fatalf("swallowed IO accepted: calls=%d", r.Calls())
			}
		})
	}
}

func TestRecordingDBRejectsForbiddenAndMissing(t *testing.T) {
	for _, query := range []string{"DELETE FROM users", "CREATE INDEX idx ON users(id)", "EXPLAIN ANALYZE SELECT 1", "EXPLAIN (ANALYZE TRUE,FORMAT JSON) DELETE FROM users", "WITH x AS (DELETE FROM users RETURNING id) SELECT * FROM x", "SELECT 1 INTO users", "SELECT * FROM users FOR UPDATE", "SELECT 1; DELETE FROM users"} {
		t.Run(query, func(t *testing.T) {
			r := NewRecordingDB(t)
			_, _ = r.DB.ExecContext(context.Background(), query)
			_ = r.DB.QueryRowContext(context.Background(), query).Scan(new(any))
			if r.Verify() == nil || r.Calls() != 2 {
				t.Fatal("forbidden statement escaped recorder")
			}
		})
	}
	r := NewRecordingDB(t)
	r.Mock.ExpectQuery("SELECT 1").WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(1))
	if r.Verify() == nil {
		t.Fatal("missing required request accepted")
	}
}

func TestRecordingDBPreservesTypedFaultsAndNull(t *testing.T) {
	permission := &pgconn.PgError{Code: "42501", Message: "synthetic permission fault"}
	r := NewRecordingDB(t, permission)
	r.Mock.ExpectQuery("SELECT secret FROM fixture.users").WillReturnError(permission)
	if err := r.DB.QueryRowContext(context.Background(), "SELECT secret FROM fixture.users").Scan(new(any)); !errors.Is(err, permission) {
		t.Fatalf("typed cause lost: %v", err)
	}
	r.Mock.ExpectQuery("SELECT 'value',NULL").WillReturnRows(sqlmock.NewRows([]string{"value", "optional"}).AddRow("value", nil))
	var value string
	var optional any
	if err := r.DB.QueryRowContext(context.Background(), "SELECT 'value',NULL").Scan(&value, &optional); err != nil || value != "value" || optional != nil {
		t.Fatalf("typed values changed: %q/%v/%v", value, optional, err)
	}
	r.Mock.ExpectQuery("EXPLAIN (FORMAT JSON) DELETE FROM fixture.users").WillReturnRows(sqlmock.NewRows([]string{"plan"}).AddRow("[]"))
	if err := r.DB.QueryRowContext(context.Background(), "EXPLAIN (FORMAT JSON) DELETE FROM fixture.users").Scan(new(string)); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(); err != nil {
		t.Fatal(err)
	}
	if r.Calls() != 3 {
		t.Fatal("wrong request budget")
	}
}
