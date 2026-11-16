package postgresqltestenv

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	pgquery "github.com/pganalyze/pg_query_go/v6"
)

// RecordingDB guards offline PostgreSQL fixture IO, including errors swallowed
// by a production fallback. DB is backed by sqlmock and never opens a network.
type RecordingDB struct {
	DB         *sql.DB
	Mock       sqlmock.Sqlmock
	inner      *sql.DB
	mu         sync.Mutex
	calls      int
	unexpected []error
	allowed    []error
}

// NewRecordingDB returns a query-only fixture with explicit modeled faults.
func NewRecordingDB(t testing.TB, allowed ...error) *RecordingDB {
	t.Helper()
	inner, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	r := &RecordingDB{inner: inner, Mock: mock, allowed: append([]error{context.Canceled, context.DeadlineExceeded}, allowed...)}
	r.DB = sql.OpenDB(recordingConnector{r})
	t.Cleanup(func() {
		if err := r.DB.Close(); err != nil {
			t.Error(err)
		}
		// A negative recorder self-test may intentionally leave a query unmet.
		// Close still has its own explicit expectation and must succeed.
		mock.MatchExpectationsInOrder(false)
		mock.ExpectClose()
		if err := inner.Close(); err != nil {
			t.Error(err)
		}
	})
	return r
}

// Calls counts all attempted statements, including modeled failures.
func (r *RecordingDB) Calls() int { r.mu.Lock(); defer r.mu.Unlock(); return r.calls }

// Verify rejects unexpected calls even if the caller ignored their errors.
func (r *RecordingDB) Verify() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return errors.Join(append(append([]error{}, r.unexpected...), r.Mock.ExpectationsWereMet())...)
}

func (r *RecordingDB) record(err error) {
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

type recordingConnector struct{ r *RecordingDB }

func (c recordingConnector) Connect(context.Context) (driver.Conn, error) {
	return recordingConnection{c.r}, nil
}
func (c recordingConnector) Driver() driver.Driver { return recordingDriver{c.r} }

type recordingDriver struct{ r *RecordingDB }

func (d recordingDriver) Open(string) (driver.Conn, error) { return recordingConnection{d.r}, nil }

type recordingConnection struct{ r *RecordingDB }

func (c recordingConnection) Close() error { return nil }
func (c recordingConnection) Prepare(string) (driver.Stmt, error) {
	err := fmt.Errorf("fixture forbids prepared execution")
	c.r.record(err)
	return nil, err
}
func (c recordingConnection) Begin() (driver.Tx, error) {
	err := fmt.Errorf("fixture forbids transactions")
	c.r.record(err)
	return nil, err
}
func (c recordingConnection) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	err := fmt.Errorf("fixture forbids Exec")
	c.r.record(err)
	return nil, err
}
func (c recordingConnection) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if !recordingQueryAllowed(query) {
		err := fmt.Errorf("fixture forbids non-read-only query")
		c.r.record(err)
		return nil, err
	}
	values := make([]any, len(args))
	for i, a := range args {
		values[i] = a.Value
	}
	rows, err := c.r.inner.QueryContext(ctx, query, values...)
	c.r.record(err)
	if err != nil {
		return nil, err
	}
	columns, err := rows.Columns()
	if err != nil {
		_ = rows.Close()
		return nil, err
	}
	return &recordingRows{rows: rows, columns: columns}, nil
}

func recordingQueryAllowed(query string) bool {
	tree, err := pgquery.Parse(query)
	if err != nil || len(tree.GetStmts()) != 1 {
		return false
	}
	node := tree.GetStmts()[0].GetStmt()
	if node.GetVariableShowStmt() != nil {
		return true
	}
	if explain := node.GetExplainStmt(); explain != nil {
		for _, option := range explain.GetOptions() {
			if def := option.GetDefElem(); def != nil && def.GetDefname() == "analyze" {
				return false
			}
		}
		return explain.GetQuery() != nil
	}
	return recordingSelectAllowed(node)
}

func recordingSelectAllowed(node *pgquery.Node) bool {
	statement := node.GetSelectStmt()
	if statement == nil || statement.GetIntoClause() != nil || len(statement.GetLockingClause()) != 0 {
		return false
	}
	for _, item := range statement.GetWithClause().GetCtes() {
		if cte := item.GetCommonTableExpr(); cte == nil || !recordingSelectAllowed(cte.GetCtequery()) {
			return false
		}
	}
	return (statement.GetLarg() == nil || recordingSelectAllowed(&pgquery.Node{Node: &pgquery.Node_SelectStmt{SelectStmt: statement.GetLarg()}})) && (statement.GetRarg() == nil || recordingSelectAllowed(&pgquery.Node{Node: &pgquery.Node_SelectStmt{SelectStmt: statement.GetRarg()}}))
}

type recordingRows struct {
	rows    *sql.Rows
	columns []string
}

func (r *recordingRows) Columns() []string { return r.columns }
func (r *recordingRows) Close() error      { return r.rows.Close() }
func (r *recordingRows) Next(dest []driver.Value) error {
	if !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return err
		}
		return io.EOF
	}
	values := make([]any, len(dest))
	scan := make([]any, len(dest))
	for i := range values {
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
