package mysql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	gomysql "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

type sessionRetryDriverState struct {
	base *quantifyDriverState

	connectCount         atomic.Int64
	useAttempts          atomic.Int64
	explainPlainAttempts atomic.Int64
	explainJSONAttempts  atomic.Int64

	mu                 sync.Mutex
	useConnIDs         []int64
	explainJSONConnIDs []int64

	onUse          func(ctx context.Context, attempt int64) error
	onExplainPlain func(ctx context.Context, attempt int64) error
	onExplainJSON  func(ctx context.Context, attempt int64) error
}

func (s *sessionRetryDriverState) openGormDB(t *testing.T, maxOpen int) *gorm.DB {
	t.Helper()
	sqlDB := sql.OpenDB(&sessionRetryConnector{state: s})
	sqlDB.SetMaxOpenConns(maxOpen)
	sqlDB.SetMaxIdleConns(maxOpen)
	t.Cleanup(func() { _ = sqlDB.Close() })
	gdb, err := gorm.Open(gormmysql.New(gormmysql.Config{
		Conn:                      sqlDB,
		SkipInitializeWithVersion: true,
	}), &gorm.Config{
		Logger:                 logger.Discard,
		DisableAutomaticPing:   true,
		SkipDefaultTransaction: true,
	})
	require.NoError(t, err)
	return gdb
}

func (s *sessionRetryDriverState) recordedUseConnIDs() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int64(nil), s.useConnIDs...)
}

func (s *sessionRetryDriverState) recordedExplainJSONConnIDs() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int64(nil), s.explainJSONConnIDs...)
}

type sessionRetryConnector struct {
	state *sessionRetryDriverState
}

func (c *sessionRetryConnector) Connect(context.Context) (driver.Conn, error) {
	return &sessionRetryConn{
		inner:  &quantifyConn{state: c.state.base},
		state:  c.state,
		connID: c.state.connectCount.Add(1),
	}, nil
}

func (c *sessionRetryConnector) Driver() driver.Driver {
	return &sessionRetryDriver{state: c.state}
}

type sessionRetryDriver struct {
	state *sessionRetryDriverState
}

func (d *sessionRetryDriver) Open(string) (driver.Conn, error) {
	return &sessionRetryConn{
		inner:  &quantifyConn{state: d.state.base},
		state:  d.state,
		connID: d.state.connectCount.Add(1),
	}, nil
}

type sessionRetryConn struct {
	inner  *quantifyConn
	state  *sessionRetryDriverState
	connID int64
	broken atomic.Bool
}

var (
	_ driver.Conn            = (*sessionRetryConn)(nil)
	_ driver.ExecerContext   = (*sessionRetryConn)(nil)
	_ driver.QueryerContext  = (*sessionRetryConn)(nil)
	_ driver.Validator       = (*sessionRetryConn)(nil)
	_ driver.SessionResetter = (*sessionRetryConn)(nil)
)

func (c *sessionRetryConn) Close() error                          { return c.inner.Close() }
func (c *sessionRetryConn) Prepare(q string) (driver.Stmt, error) { return c.inner.Prepare(q) }
func (c *sessionRetryConn) Begin() (driver.Tx, error)             { return c.inner.Begin() }
func (c *sessionRetryConn) IsValid() bool                         { return !c.broken.Load() }

func (c *sessionRetryConn) ResetSession(context.Context) error {
	if c.broken.Load() {
		return driver.ErrBadConn
	}
	return nil
}

func isSimulatedBrokenConnErr(err error) bool {
	return errors.Is(err, driver.ErrBadConn) ||
		errors.Is(err, gomysql.ErrInvalidConn) ||
		errors.Is(err, io.EOF)
}

func (c *sessionRetryConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "USE ") {
		attempt := c.state.useAttempts.Add(1)
		c.state.mu.Lock()
		c.state.useConnIDs = append(c.state.useConnIDs, c.connID)
		c.state.mu.Unlock()
		if c.state.onUse != nil {
			if err := c.state.onUse(ctx, attempt); err != nil {
				if isSimulatedBrokenConnErr(err) {
					c.broken.Store(true)
				}
				return nil, err
			}
		}
	}
	return c.inner.ExecContext(ctx, query, args)
}

func (c *sessionRetryConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	q := strings.TrimSpace(query)
	switch {
	case strings.HasPrefix(q, "EXPLAIN FORMAT=JSON "):
		attempt := c.state.explainJSONAttempts.Add(1)
		c.state.mu.Lock()
		c.state.explainJSONConnIDs = append(c.state.explainJSONConnIDs, c.connID)
		c.state.mu.Unlock()
		if c.state.onExplainJSON != nil {
			if err := c.state.onExplainJSON(ctx, attempt); err != nil {
				if isSimulatedBrokenConnErr(err) {
					c.broken.Store(true)
				}
				return nil, err
			}
		}
	case strings.HasPrefix(q, "EXPLAIN "):
		attempt := c.state.explainPlainAttempts.Add(1)
		if c.state.onExplainPlain != nil {
			if err := c.state.onExplainPlain(ctx, attempt); err != nil {
				if isSimulatedBrokenConnErr(err) {
					c.broken.Store(true)
				}
				return nil, err
			}
		}
	}
	return c.inner.QueryContext(ctx, query, args)
}

func newSessionRetryAgent(t *testing.T, schema string, retryState *sessionRetryDriverState) *Agent {
	t.Helper()
	users := buildSyntheticSoakUsersTable(schema, 2, 50)
	if retryState.base == nil {
		retryState.base = &quantifyDriverState{
			version:        "8.0.46",
			schema:         schema,
			explainJSON:    makeUsersAllExplainJSON("u", false),
			explainTabular: []quantifyExplainRow{{id: 1, selectType: "SIMPLE", table: "u", accessType: "ALL", extra: "Using where"}},
			tables:         map[string]*db.TableInfo{"gc_users": users},
		}
	}
	gdb := retryState.openGormDB(t, 4)

	cfg := db.DefaultTableInfoCacheConfig()
	cfg.SweepInterval = 0
	cache := db.NewTableInfoLayeredCache(cfg)
	t.Cleanup(cache.Close)
	cache.SetTableInfo(schema, "gc_users", users)

	catalog, err := buildLocaleCatalog(nil)
	require.NoError(t, err)
	agent := &Agent{
		opts:             &agentOptions{language: "en", schema: schema},
		db:               gdb,
		optimizer:        optimizer.NewOptimizer(),
		catalog:          catalog,
		defaultDatabase:  schema,
		canonicalizer:    relation.MustCanonicalizer(1),
		canonicalizerSet: true,
		tableCache:       cache,
	}
	agent.initializeServerVersion(context.Background())
	return agent
}

func TestAnalyzeRetriesTransientBadConnDuringOnlineSession(t *testing.T) {
	const (
		schema   = "retry_test"
		querySQL = "SELECT u.id, u.city FROM gc_users u WHERE u.city = 'city_0042'"
	)

	transientErrs := []struct {
		name string
		err  error
	}{
		{name: "driver_ErrBadConn", err: driver.ErrBadConn},
		{name: "gomysql_ErrInvalidConn", err: gomysql.ErrInvalidConn},
		{name: "io_EOF", err: io.EOF},
	}

	t.Run("use_transient_retry", func(t *testing.T) {
		for _, tc := range transientErrs {
			t.Run(tc.name, func(t *testing.T) {
				state := &sessionRetryDriverState{
					onUse: func(_ context.Context, attempt int64) error {
						if attempt == 1 {
							return tc.err
						}
						return nil
					},
				}
				agent := newSessionRetryAgent(t, schema, state)

				report, err := agent.Analyze(context.Background(), querySQL)
				require.NoError(t, err)
				require.NotNil(t, report)
				require.NotNil(t, report.Execution)
				require.Equal(t, analysis.ExecutionStatusCompleted, report.Execution.Status)
				require.Equal(t, analysis.ReportStatusAvailable, report.Execution.ReportStatus)
				require.NotNil(t, report.Explain)
				require.NoError(t, report.ValidateReferences())

				require.Equal(t, int64(2), state.useAttempts.Load(), "Analyze must retry USE once after transient error %v", tc.err)
				require.Equal(t, int64(1), state.explainJSONAttempts.Load())
				connIDs := state.recordedUseConnIDs()
				require.Len(t, connIDs, 2)
				require.NotEqual(t, connIDs[0], connIDs[1], "retry must run on a fresh connection")
			})
		}
	})

	t.Run("explain_json_transient_retry", func(t *testing.T) {
		for _, tc := range transientErrs {
			t.Run(tc.name, func(t *testing.T) {
				state := &sessionRetryDriverState{
					onExplainJSON: func(_ context.Context, attempt int64) error {
						if attempt == 1 {
							return tc.err
						}
						return nil
					},
				}
				agent := newSessionRetryAgent(t, schema, state)

				report, err := agent.Analyze(context.Background(), querySQL)
				require.NoError(t, err)
				require.NotNil(t, report)
				require.NotNil(t, report.Execution)
				require.Equal(t, analysis.ExecutionStatusCompleted, report.Execution.Status)
				require.Equal(t, analysis.ReportStatusAvailable, report.Execution.ReportStatus)
				require.NotNil(t, report.Explain)
				require.NoError(t, report.ValidateReferences())

				require.Equal(t, int64(2), state.useAttempts.Load(), "Analyze must re-establish pinned session once after EXPLAIN FORMAT=JSON transient error %v", tc.err)
				require.Equal(t, int64(2), state.explainJSONAttempts.Load(), "Analyze must retry EXPLAIN FORMAT=JSON once after transient error %v", tc.err)
				connIDs := state.recordedExplainJSONConnIDs()
				require.Len(t, connIDs, 2)
				require.NotEqual(t, connIDs[0], connIDs[1], "EXPLAIN FORMAT=JSON retry must run on a fresh connection")
			})
		}
	})

	t.Run("counterexample_mysql_1146_no_retry_on_use", func(t *testing.T) {
		mysqlErr := &gomysql.MySQLError{Number: 1146, Message: "Table doesn't exist"}
		state := &sessionRetryDriverState{
			onUse: func(_ context.Context, _ int64) error {
				return mysqlErr
			},
		}
		agent := newSessionRetryAgent(t, schema, state)

		_, err := agent.Analyze(context.Background(), querySQL)
		require.Error(t, err)
		var analysisErr *analysis.AnalysisError
		require.ErrorAs(t, err, &analysisErr)
		require.Equal(t, int64(1), state.useAttempts.Load(), "non-transient MySQL 1146 error must not be retried")
	})

	t.Run("counterexample_mysql_1146_no_retry_on_explain_json", func(t *testing.T) {
		mysqlErr := &gomysql.MySQLError{Number: 1146, Message: "Table doesn't exist"}
		state := &sessionRetryDriverState{
			onExplainJSON: func(_ context.Context, _ int64) error {
				return mysqlErr
			},
		}
		agent := newSessionRetryAgent(t, schema, state)

		_, err := agent.Analyze(context.Background(), querySQL)
		require.Error(t, err)
		var analysisErr *analysis.AnalysisError
		require.ErrorAs(t, err, &analysisErr)
		require.Equal(t, int64(1), state.useAttempts.Load(), "non-transient MySQL 1146 error must not retry USE")
		require.Equal(t, int64(1), state.explainJSONAttempts.Load(), "non-transient MySQL 1146 error must not retry EXPLAIN FORMAT=JSON")
	})

	t.Run("counterexample_canceled_ctx_no_retry_on_use", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		state := &sessionRetryDriverState{
			onUse: func(_ context.Context, _ int64) error {
				cancel()
				return io.EOF
			},
		}
		agent := newSessionRetryAgent(t, schema, state)

		_, err := agent.Analyze(ctx, querySQL)
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, int64(1), state.useAttempts.Load(), "canceled context must not retry USE")
	})

	t.Run("counterexample_canceled_ctx_no_retry_on_explain_json", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		state := &sessionRetryDriverState{
			onExplainJSON: func(_ context.Context, _ int64) error {
				cancel()
				return gomysql.ErrInvalidConn
			},
		}
		agent := newSessionRetryAgent(t, schema, state)

		_, err := agent.Analyze(ctx, querySQL)
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, int64(1), state.useAttempts.Load(), "canceled context must not retry online session")
		require.Equal(t, int64(1), state.explainJSONAttempts.Load(), "canceled context must not retry EXPLAIN FORMAT=JSON")
	})

	t.Run("counterexample_persistent_eof_stops_after_one_retry_on_use", func(t *testing.T) {
		state := &sessionRetryDriverState{
			onUse: func(_ context.Context, _ int64) error {
				return io.EOF
			},
		}
		agent := newSessionRetryAgent(t, schema, state)

		_, err := agent.Analyze(context.Background(), querySQL)
		require.Error(t, err)
		var analysisErr *analysis.AnalysisError
		require.ErrorAs(t, err, &analysisErr)
		require.Equal(t, int64(2), state.useAttempts.Load(), "Analyze must stop after exactly 1 retry (2 total attempts)")
	})

	t.Run("counterexample_persistent_eof_stops_after_one_retry_on_explain_json", func(t *testing.T) {
		state := &sessionRetryDriverState{
			onExplainJSON: func(_ context.Context, _ int64) error {
				return io.EOF
			},
		}
		agent := newSessionRetryAgent(t, schema, state)

		_, err := agent.Analyze(context.Background(), querySQL)
		require.Error(t, err)
		var analysisErr *analysis.AnalysisError
		require.ErrorAs(t, err, &analysisErr)
		require.Equal(t, int64(2), state.useAttempts.Load(), "Analyze must stop after exactly 1 retry (2 total attempts)")
		require.Equal(t, int64(2), state.explainJSONAttempts.Load(), "Analyze must stop after exactly 1 retry on EXPLAIN FORMAT=JSON (2 total attempts)")
	})
}

func TestAnalyzeCompletesWhenWhatIfHasNoCandidate(t *testing.T) {
	a := newSessionRetryAgent(t, "retry_test", &sessionRetryDriverState{})
	report, err := a.Analyze(context.Background(), "SELECT u.id FROM gc_users u")
	require.NoError(t, err)
	require.NotNil(t, report.Explain)
	require.Empty(t, report.Recommendations)
	require.Equal(t, analysis.ExecutionStatusNotApplicable, report.Execution.Stages[5].Status)
	require.Equal(t, "NO_CANDIDATES", report.Execution.Stages[5].ReasonCode)
	require.Equal(t, analysis.ExecutionStatusCompleted, report.Execution.Status)
}
