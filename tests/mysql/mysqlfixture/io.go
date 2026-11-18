// Package mysqlfixture adapts shared evidence at MySQL's external I/O boundary.
package mysqlfixture

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	gomysql "github.com/go-sql-driver/mysql"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// IO records failures even when production code deliberately degrades on them.
type IO struct {
	DB               *gorm.DB
	Mock             sqlmock.Sqlmock
	inner            *sql.DB
	mu               sync.Mutex
	calls            int
	unexpected       []error
	allowed          []error
	indexMatrixReads int
	indexPlanReads   bool
}

// PermissionDenied is synthetic and contains no server or account identity.
var PermissionDenied = &gomysql.MySQLError{Number: 1142, Message: "fixture permission denied"}

// NewIO uses sqlmock through a recording driver so pinned connections stay guarded.
func NewIO(t *testing.T) *IO {
	t.Helper()
	inner, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	record := &IO{inner: inner, Mock: mock, allowed: []error{PermissionDenied, context.Canceled, context.DeadlineExceeded}}
	outer := sql.OpenDB(connector{record})
	t.Cleanup(func() { _ = outer.Close(); _ = inner.Close() })
	db, err := gorm.Open(mysql.New(mysql.Config{Conn: outer, SkipInitializeWithVersion: true}), &gorm.Config{Logger: logger.Discard, DisableAutomaticPing: true})
	if err != nil {
		t.Fatal(err)
	}
	record.DB = db
	return record
}

// Calls returns the number of executed requests, including modeled failures.
func (r *IO) Calls() int { r.mu.Lock(); defer r.mu.Unlock(); return r.calls }

// Verify rejects both unfulfilled expectations and swallowed unexpected calls.
func (r *IO) Verify() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return errors.Join(append(append([]error{}, r.unexpected...), r.Mock.ExpectationsWereMet())...)
}

func (r *IO) record(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if err == nil {
		return
	}
	for _, allowed := range r.allowed {
		if errors.Is(err, allowed) {
			return
		}
	}
	r.unexpected = append(r.unexpected, err)
}

type connector struct{ r *IO }

func (c connector) Connect(context.Context) (driver.Conn, error) { return connection{c.r}, nil }
func (c connector) Driver() driver.Driver                        { return fixtureDriver{c.r} }

type fixtureDriver struct{ r *IO }

func (d fixtureDriver) Open(string) (driver.Conn, error) { return connection{d.r}, nil }

type connection struct{ r *IO }

func (c connection) Close() error { return nil }
func (c connection) Prepare(string) (driver.Stmt, error) {
	err := fmt.Errorf("unexpected prepare")
	c.r.record(err)
	return nil, err
}
func (c connection) Begin() (driver.Tx, error) {
	err := fmt.Errorf("unexpected transaction")
	c.r.record(err)
	return nil, err
}
func values(args []driver.NamedValue) []any {
	out := make([]any, len(args))
	for i, v := range args {
		out[i] = v.Value
	}
	return out
}
func (c connection) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if !strings.HasPrefix(query, "USE `") {
		err := fmt.Errorf("forbidden execution: %s", query)
		c.r.record(err)
		return nil, err
	}
	result, err := c.r.inner.ExecContext(ctx, query, values(args)...)
	c.r.record(err)
	return result, err
}
func (c connection) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	normalized := strings.ToUpper(strings.Join(strings.Fields(query), " "))
	if strings.HasPrefix(normalized, "EXPLAIN ANALYZE") || !(strings.HasPrefix(normalized, "SELECT ") || strings.HasPrefix(normalized, "SHOW ") || strings.HasPrefix(normalized, "EXPLAIN ")) {
		err := fmt.Errorf("forbidden query: %s", query)
		c.r.record(err)
		return nil, err
	}
	if c.r.indexPlanReads && len(args) == 0 {
		if rows := indexMatrixPlanRead(query); rows != nil {
			err := ctx.Err()
			c.r.record(err)
			if err != nil {
				return nil, err
			}
			return rows, nil
		}
	}
	c.r.expectIndexMatrixRead(query, args)
	rows, err := c.r.inner.QueryContext(ctx, query, values(args)...)
	c.r.record(err)
	if err != nil {
		return nil, err
	}
	columns, err := rows.Columns()
	if err != nil {
		_ = rows.Close()
		return nil, err
	}
	return &forwardRows{rows: rows, columns: columns}, nil
}

type forwardRows struct {
	rows    *sql.Rows
	columns []string
}

func (r *forwardRows) Columns() []string { return r.columns }
func (r *forwardRows) Close() error      { return r.rows.Close() }
func (r *forwardRows) Next(dest []driver.Value) error {
	if !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return err
		}
		return io.EOF
	}
	scan := make([]any, len(dest))
	values := make([]any, len(dest))
	for i := range dest {
		scan[i] = &values[i]
	}
	if err := r.rows.Scan(scan...); err != nil {
		return err
	}
	for i := range dest {
		dest[i] = values[i]
	}
	return nil
}
