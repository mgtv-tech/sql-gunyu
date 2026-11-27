package mysql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Cancel exactly after the successful traditional result is consumed, without timers.
type cancelAfterExplainConnector struct{ cancel context.CancelFunc }

func (c cancelAfterExplainConnector) Connect(context.Context) (driver.Conn, error) {
	return cancelAfterExplainConn{c.cancel}, nil
}
func (c cancelAfterExplainConnector) Driver() driver.Driver { return cancelAfterExplainDriver{} }

type cancelAfterExplainDriver struct{}

func (cancelAfterExplainDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("use connector")
}

type cancelAfterExplainConn struct{ cancel context.CancelFunc }

func (cancelAfterExplainConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected prepare")
}
func (cancelAfterExplainConn) Close() error { return nil }
func (cancelAfterExplainConn) Begin() (driver.Tx, error) {
	return nil, errors.New("unexpected transaction")
}
func (cancelAfterExplainConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if strings.HasPrefix(query, "USE ") {
		return driver.RowsAffected(0), nil
	}
	return nil, fmt.Errorf("unexpected execution: %s", query)
}
func (c cancelAfterExplainConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if query == "SELECT VERSION()" {
		return &cancelAfterExplainRows{columns: []string{"version"}, values: []driver.Value{"8.0.36"}}, nil
	}
	if strings.HasPrefix(query, "EXPLAIN SELECT") {
		return &cancelAfterExplainRows{columns: []string{"id", "select_type", "type"}, values: []driver.Value{int64(1), "SIMPLE", "ALL"}, cancel: c.cancel}, nil
	}
	return nil, fmt.Errorf("unexpected query after traditional EXPLAIN: %s", query)
}

type cancelAfterExplainRows struct {
	columns  []string
	values   []driver.Value
	consumed bool
	cancel   context.CancelFunc
}

func (r *cancelAfterExplainRows) Columns() []string { return r.columns }
func (r *cancelAfterExplainRows) Close() error {
	if r.cancel != nil {
		r.cancel()
	}
	return nil
}
func (r *cancelAfterExplainRows) Next(dest []driver.Value) error {
	if r.consumed {
		return io.EOF
	}
	copy(dest, r.values)
	r.consumed = true
	return nil
}

func TestUnifiedCancellationRetainsEvidenceWithoutStaleBindings(t *testing.T) {
	for _, mode := range []int{1, 2} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			pool := sql.OpenDB(cancelAfterExplainConnector{cancel: cancel})
			defer pool.Close()
			conn, err := gorm.Open(gormmysql.New(gormmysql.Config{Conn: pool, SkipInitializeWithVersion: true}), &gorm.Config{DisableAutomaticPing: true, Logger: logger.Discard})
			if err != nil {
				t.Fatal(err)
			}
			a, err := NewAgent(context.Background(), "", WithSchema("Demo"))
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			a.opts.charset, a.opts.collation = "utf8mb4", "utf8mb4_bin"
			a.openResources = func(context.Context, string) (*onlineResources, error) {
				return &onlineResources{db: conn, canonicalizer: relation.MustCanonicalizer(mode), server: analysis.ServerVersion{Major: 8, Raw: "8.0.36"}}, nil
			}
			r, err := a.Analyze(ctx, "SELECT a.id FROM Demo.Orders a JOIN demo.orders b ON a.id=b.id WHERE a.id = NULL")
			if !errors.Is(err, context.Canceled) || r == nil {
				t.Fatalf("result=%+v error=%v", r, err)
			}
			if r.Explain == nil || len(r.Explain.Rows) != 1 {
				t.Fatal("completed EXPLAIN evidence lost")
			}
			if err := r.Explain.ValidateEvidence(); err != nil {
				t.Fatal(err)
			}
			stage := r.Execution.Stages[3]
			if stage.Status != analysis.ExecutionStatusPartial || stage.ReasonCode != "CANCELLED" {
				t.Errorf("native stage=%+v", stage)
			}
			if r.Execution.Stages[4].Status != analysis.ExecutionStatusSkipped {
				t.Errorf("unstarted dynamic checks were not skipped: %+v", r.Execution.Stages[4])
			}
			if len(r.Tables) != 0 {
				t.Errorf("static fallback fabricated rebound tables: %+v", r.Tables)
			}
			if len(r.Issues) == 0 {
				t.Fatal("static evidence lost")
			}
			for _, issue := range r.Issues {
				for _, target := range issue.Targets {
					if target.BindingStatus != "UNRESOLVED" || target.TableID != "" {
						t.Errorf("stale binding: %+v", target)
					}
				}
			}
			if err := r.ValidateResult(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
