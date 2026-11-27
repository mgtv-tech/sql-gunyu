package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/internal/analysisctx"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func TestPrecomputedSnapshotFingerprintZeroLockConcurrentReads(t *testing.T) {
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)

	seed := buildTestTableInfoWithSamples(4)
	wantFP, wantCacheable := ComputeTableInfoFingerprint(context.Background(), seed)
	require.True(t, wantCacheable)
	require.NotEmpty(t, wantFP)

	cache.SetTableInfo("test", "users", seed)
	key := cache.relationKey("test", "users")

	const callers = 8
	dbCtxs := make([]*DBContext, callers)
	infos := make([]*TableInfo, callers)
	var expectedRev uint64
	for i := 0; i < callers; i++ {
		reqCtx := NewDBContextForRequestWithVersion(
			analysisctx.WithSharedSamples(context.Background()),
			nil, "test", cache.Canonicalizer(), cache, util.MySQLVersion{},
		)
		info, err := reqCtx.GetTableInfoForAnalysis("test", "users")
		require.NoError(t, err)
		require.NotNil(t, info)
		require.NotZero(t, info.sampleRevision)
		if i == 0 {
			expectedRev = info.sampleRevision
		} else {
			require.Equal(t, expectedRev, info.sampleRevision, "all callers must borrow the same sampleRevision")
		}
		dbCtxs[i] = reqCtx
		infos[i] = info
	}

	results := make([]string, callers)
	cacheables := make([]bool, callers)
	oks := make([]bool, callers)
	var ready sync.WaitGroup
	ready.Add(callers)
	start := make(chan struct{})

	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ready.Done()
			<-start
			results[idx], cacheables[idx], oks[idx] = dbCtxs[idx].PrecomputedSnapshotFingerprint(key, infos[idx])
		}(i)
	}
	ready.Wait()
	close(start)
	wg.Wait()

	for i := 0; i < callers; i++ {
		require.True(t, oks[i], "caller %d must hit precomputed snapshot fingerprint", i)
		require.True(t, cacheables[i], "caller %d must observe cacheable=true", i)
		require.Equal(t, wantFP, results[i], "caller %d got unexpected fingerprint", i)
	}

	// Counterexample: an ordinary non-shared request context gets an owned copy
	// and must not use precomputed fingerprints.
	ordinary := NewDBContextForRequestWithVersion(
		context.Background(), nil, "test", cache.Canonicalizer(), cache, util.MySQLVersion{},
	)
	owned, err := ordinary.GetTableInfoForAnalysis("test", "users")
	require.NoError(t, err)
	_, _, ok := ordinary.PrecomputedSnapshotFingerprint(key, owned)
	require.False(t, ok, "non-shared ordinary context must not expose precomputed snapshot fingerprint")
}

type cancelOnQueryConnector struct {
	onQuery func(ctx context.Context, query string) (driver.Rows, error)
}

func (c *cancelOnQueryConnector) Connect(context.Context) (driver.Conn, error) {
	return &cancelOnQueryConn{onQuery: c.onQuery}, nil
}

func (c *cancelOnQueryConnector) Driver() driver.Driver {
	return &cancelOnQueryDriver{onQuery: c.onQuery}
}

type cancelOnQueryDriver struct {
	onQuery func(ctx context.Context, query string) (driver.Rows, error)
}

func (d *cancelOnQueryDriver) Open(string) (driver.Conn, error) {
	return &cancelOnQueryConn{onQuery: d.onQuery}, nil
}

type cancelOnQueryConn struct {
	onQuery func(ctx context.Context, query string) (driver.Rows, error)
}

var (
	_ driver.Conn           = (*cancelOnQueryConn)(nil)
	_ driver.QueryerContext = (*cancelOnQueryConn)(nil)
)

func (c *cancelOnQueryConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected prepare")
}

func (c *cancelOnQueryConn) Close() error { return nil }

func (c *cancelOnQueryConn) Begin() (driver.Tx, error) {
	return nil, errors.New("unexpected begin")
}

func (c *cancelOnQueryConn) QueryContext(ctx context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	return c.onQuery(ctx, query)
}

func openCancelOnQueryGormDB(t *testing.T, onQuery func(ctx context.Context, query string) (driver.Rows, error)) *gorm.DB {
	t.Helper()
	sqlDB := sql.OpenDB(&cancelOnQueryConnector{onQuery: onQuery})
	t.Cleanup(func() { _ = sqlDB.Close() })
	gdb, err := gorm.Open(mysql.New(mysql.Config{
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

func TestGetTableMetaNormalizesCanceledDriverErr(t *testing.T) {
	cases := []struct {
		name      string
		driverErr error
	}{
		{name: "invalid_conn_while_ctx_canceled", driverErr: mysqldriver.ErrInvalidConn},
		{name: "eof_while_ctx_canceled", driverErr: io.EOF},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			gormDB := openCancelOnQueryGormDB(t, func(_ context.Context, _ string) (driver.Rows, error) {
				// Simulate context cancellation racing with an active driver read
				// where the driver surfaces a connection-abort error instead of ctx.Err().
				cancel()
				return nil, tc.driverErr
			})

			meta, err := GetTableMeta(ctx, gormDB, "app", "users")
			require.Nil(t, meta)
			require.Error(t, err)
			require.ErrorIs(t, err, context.Canceled, "driver error %v under canceled context must normalize to context.Canceled", tc.driverErr)
		})
	}

	t.Run("counterexample_healthy_ctx_preserves_driver_err", func(t *testing.T) {
		gormDB := openCancelOnQueryGormDB(t, func(_ context.Context, _ string) (driver.Rows, error) {
			return nil, mysqldriver.ErrInvalidConn
		})

		meta, err := GetTableMeta(context.Background(), gormDB, "app", "users")
		require.Nil(t, meta)
		require.ErrorIs(t, err, mysqldriver.ErrInvalidConn)
		require.False(t, errors.Is(err, context.Canceled))
	})
}

func TestLoadTableInfoFollowerRetriesOnTransientLeaderConnErr(t *testing.T) {
	transientCases := []struct {
		name      string
		leaderErr error
	}{
		{name: "invalid_conn", leaderErr: mysqldriver.ErrInvalidConn},
		{name: "bad_conn", leaderErr: driver.ErrBadConn},
		{name: "wrapped_eof", leaderErr: fmt.Errorf("failed to get table metadata: %w", io.EOF)},
	}

	for _, tc := range transientCases {
		t.Run(tc.name, func(t *testing.T) {
			cache := newSingleflightCache(t)
			key := relation.MustCanonicalizer(1).Key("test", "users")

			leaderStarted := make(chan struct{})
			releaseLeader := make(chan struct{})
			followerEntered := make(chan struct{})
			var loaderCalls atomic.Int32

			type loadOut struct {
				info *TableInfo
				err  error
			}
			leaderDone := make(chan loadOut, 1)
			go func() {
				info, _, err := cache.loadTableInfo(context.Background(), key, tableLoadOptions{
					detail: tableInfoDetailSamples,
					loader: func(uint64) (*TableInfo, error) {
						loaderCalls.Add(1)
						close(leaderStarted)
						<-releaseLeader
						return nil, tc.leaderErr
					},
				})
				leaderDone <- loadOut{info: info, err: err}
			}()

			waitOrTimeout(t, leaderStarted, "leader start")

			followerDone := make(chan loadOut, 1)
			go func() {
				close(followerEntered)
				info, _, err := cache.loadTableInfo(context.Background(), key, tableLoadOptions{
					detail: tableInfoDetailSamples,
					loader: func(uint64) (*TableInfo, error) {
						loaderCalls.Add(1)
						return buildTestTableInfoWithSamples(3), nil
					},
				})
				followerDone <- loadOut{info: info, err: err}
			}()

			waitOrTimeout(t, followerEntered, "follower launch")
			// Wait briefly so follower joins existing in-flight call on <-existing.done.
			time.Sleep(20 * time.Millisecond)
			close(releaseLeader)

			select {
			case out := <-leaderDone:
				require.ErrorIs(t, out.err, tc.leaderErr)
				require.Nil(t, out.info)
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for leader")
			}

			select {
			case out := <-followerDone:
				require.NoError(t, out.err, "healthy follower must retry when leader fails with transient connection error %v", tc.leaderErr)
				require.NotNil(t, out.info)
				require.NotNil(t, out.info.Stats)
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for follower")
			}

			require.Equal(t, int32(2), loaderCalls.Load(), "follower must become new leader and run loader once after transient leader failure")
		})
	}

	persistentCases := []struct {
		name      string
		leaderErr error
	}{
		{name: "table_not_found", leaderErr: ErrTableNotFound},
		{name: "mysql_1146", leaderErr: &mysqldriver.MySQLError{Number: 1146, Message: "Table 'test.users' doesn't exist"}},
	}

	for _, tc := range persistentCases {
		t.Run("counterexample_persistent_"+tc.name, func(t *testing.T) {
			cache := newSingleflightCache(t)
			key := relation.MustCanonicalizer(1).Key("test", "users")

			leaderStarted := make(chan struct{})
			releaseLeader := make(chan struct{})
			followerEntered := make(chan struct{})
			var loaderCalls atomic.Int32

			type loadOut struct {
				info *TableInfo
				err  error
			}
			leaderDone := make(chan loadOut, 1)
			go func() {
				info, _, err := cache.loadTableInfo(context.Background(), key, tableLoadOptions{
					detail: tableInfoDetailSamples,
					loader: func(uint64) (*TableInfo, error) {
						loaderCalls.Add(1)
						close(leaderStarted)
						<-releaseLeader
						return nil, tc.leaderErr
					},
				})
				leaderDone <- loadOut{info: info, err: err}
			}()

			waitOrTimeout(t, leaderStarted, "leader start")

			followerDone := make(chan loadOut, 1)
			go func() {
				close(followerEntered)
				info, _, err := cache.loadTableInfo(context.Background(), key, tableLoadOptions{
					detail: tableInfoDetailSamples,
					loader: func(uint64) (*TableInfo, error) {
						loaderCalls.Add(1)
						return buildTestTableInfoWithSamples(3), nil
					},
				})
				followerDone <- loadOut{info: info, err: err}
			}()

			waitOrTimeout(t, followerEntered, "follower launch")
			time.Sleep(20 * time.Millisecond)
			close(releaseLeader)

			select {
			case out := <-leaderDone:
				require.ErrorIs(t, out.err, tc.leaderErr)
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for leader")
			}

			select {
			case out := <-followerDone:
				require.ErrorIs(t, out.err, tc.leaderErr)
				require.Nil(t, out.info)
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for follower")
			}

			require.Equal(t, int32(1), loaderCalls.Load(), "follower must not retry persistent leader error %v", tc.leaderErr)
		})
	}
}

func TestBuildAnalysisVirtualIndexCoalescesConcurrentCallers(t *testing.T) {
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)

	seed := buildTestTableInfoWithSamples(10)
	cache.SetTableInfo("test", "users", seed)

	const callers = 8
	dbCtxs := make([]*DBContext, callers)
	infos := make([]*TableInfo, callers)
	for i := 0; i < callers; i++ {
		req := NewDBContextForRequestWithVersion(
			analysisctx.WithSharedSamples(context.Background()),
			nil, "test", cache.Canonicalizer(), cache, util.MySQLVersion{},
		)
		info, err := req.GetTableInfoForAnalysis("test", "users")
		require.NoError(t, err)
		dbCtxs[i] = req
		infos[i] = info
	}

	cols := []string{"id", "name"}
	expected, err := infos[0].BuildVirtualIndex("users", cols, false)
	require.NoError(t, err)
	require.NotEmpty(t, expected.Statistics.PrefixCardinalities)

	results := make([]*VirtualIndex, callers)
	errs := make([]error, callers)
	var ready sync.WaitGroup
	ready.Add(callers)
	start := make(chan struct{})

	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ready.Done()
			<-start
			results[idx], errs[idx] = dbCtxs[idx].BuildAnalysisVirtualIndex(infos[idx], "users", cols, false)
		}(i)
	}
	ready.Wait()
	close(start)
	wg.Wait()

	for i := 0; i < callers; i++ {
		require.NoError(t, errs[i])
		require.NotNil(t, results[i])
		require.Equal(t, expected.Statistics.PrefixCardinalities, results[i].Statistics.PrefixCardinalities)
	}
	require.Equal(t, 1, cache.virtualIndexStats.Stats().Entries)

	// Mutating one caller's returned VirtualIndex must not affect other callers
	// or subsequent memoized lookups.
	origFirst := results[0].Statistics.PrefixCardinalities[0]
	results[0].Statistics.PrefixCardinalities[0] = 999999
	for i := 1; i < callers; i++ {
		require.Equal(t, origFirst, results[i].Statistics.PrefixCardinalities[0])
	}
	fresh, err := dbCtxs[0].BuildAnalysisVirtualIndex(infos[0], "users", cols, false)
	require.NoError(t, err)
	require.Equal(t, origFirst, fresh.Statistics.PrefixCardinalities[0])

	// Canceled context on an uncached column set must return context.Canceled
	// without populating virtualIndexStats.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	canceledReq := NewDBContextForRequestWithVersion(
		analysisctx.WithSharedSamples(canceledCtx),
		nil, "test", cache.Canonicalizer(), cache, util.MySQLVersion{},
	)
	canceledInfo, err := canceledReq.GetTableInfoForAnalysis("test", "users")
	require.NoError(t, err)
	_, err = canceledReq.BuildAnalysisVirtualIndex(canceledInfo, "users", []string{"name"}, false)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, cache.virtualIndexStats.Stats().Entries)
}
