package db

import (
	"context"
	"errors"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func TestPinnedSemijoinSwitchesSeparateRequestsAndUnknownCapture(t *testing.T) {
	connection, mock := newMockDB(t)
	newRequest := func() *DBContext {
		return NewDBContextForRequestWithVersion(context.Background(), connection, "test", relation.MustCanonicalizer(1), nil, util.ParseVersion("8.0.36"))
	}
	for n, state := range []string{"on", "off", "missing"} {
		limit := uint64(32768 << n)
		req := newRequest()
		exp := mock.ExpectQuery(regexp.QuoteMeta("SELECT @@optimizer_switch AS optimizer_switch, @@SESSION.max_heap_table_size AS max_heap_table_size"))
		if state == "missing" {
			exp.WillReturnError(errors.New("unavailable"))
		} else {
			exp.WillReturnRows(sqlmock.NewRows([]string{"optimizer_switch", "max_heap_table_size"}).AddRow("semijoin="+state+",materialization=off,subquery_materialization_cost_based=on", limit))
		}
		for i := 0; i < 2; i++ {
			settings, live := req.SessionSemijoinSwitches()
			require.True(t, live)
			budget, pinned := req.SessionMaxHeapTableSize()
			require.True(t, pinned)
			if state == "missing" {
				require.Zero(t, budget)
			} else {
				require.Equal(t, limit, budget)
			}
			require.Equal(t, state != "missing", settings.SemijoinKnown&SemijoinTransform != 0)
			require.Equal(t, state == "on", settings.SemijoinEnabled&SemijoinTransform != 0)
			require.Zero(t, settings.SemijoinEnabled&SemijoinMaterialize)
			require.Zero(t, settings.SemijoinKnown&SemijoinLooseScan)
		}
	}
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestReadOptimizerSessionFallsBackPerVariable(t *testing.T) {
	const combinedSQL = "SELECT @@optimizer_switch AS optimizer_switch, @@SESSION.max_heap_table_size AS max_heap_table_size"
	v80 := util.ParseVersion("8.0.36")

	t.Run("preserves optimizer_switch when max_heap_table_size is unsupported", func(t *testing.T) {
		connection, mock := newMockDB(t)
		mock.ExpectQuery(regexp.QuoteMeta(combinedSQL)).
			WillReturnError(errors.New("Unknown system variable 'max_heap_table_size'"))
		mock.ExpectQuery(regexp.QuoteMeta("SELECT @@optimizer_switch")).
			WillReturnRows(sqlmock.NewRows([]string{"@@optimizer_switch"}).AddRow("semijoin=off,firstmatch=off,materialization=on"))
		mock.ExpectQuery(regexp.QuoteMeta("SELECT @@SESSION.max_heap_table_size")).
			WillReturnError(errors.New("Unknown system variable 'max_heap_table_size'"))

		session, err := readOptimizerSessionWithErr(context.Background(), connection, &v80)
		require.NoError(t, err)
		require.Zero(t, session.heapBytes)
		require.NotZero(t, session.switches.SemijoinKnown&SemijoinTransform)
		require.Zero(t, session.switches.SemijoinEnabled&SemijoinTransform)
		require.Zero(t, session.switches.SemijoinEnabled&SemijoinFirstMatch)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("preserves max_heap_table_size when optimizer_switch query fails", func(t *testing.T) {
		connection, mock := newMockDB(t)
		mock.ExpectQuery(regexp.QuoteMeta(combinedSQL)).
			WillReturnError(errors.New("Unknown system variable 'optimizer_switch'"))
		mock.ExpectQuery(regexp.QuoteMeta("SELECT @@optimizer_switch")).
			WillReturnError(errors.New("Unknown system variable 'optimizer_switch'"))
		mock.ExpectQuery(regexp.QuoteMeta("SELECT @@SESSION.max_heap_table_size")).
			WillReturnRows(sqlmock.NewRows([]string{"@@SESSION.max_heap_table_size"}).AddRow(uint64(67108864)))

		session, err := readOptimizerSessionWithErr(context.Background(), connection, &v80)
		require.NoError(t, err)
		require.Equal(t, uint64(67108864), session.heapBytes)
		require.Zero(t, session.switches.SemijoinKnown)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("context cancellation returns error immediately without fallback", func(t *testing.T) {
		connection, mock := newMockDB(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := readOptimizerSessionWithErr(ctx, connection, &v80)
		require.ErrorIs(t, err, context.Canceled)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
