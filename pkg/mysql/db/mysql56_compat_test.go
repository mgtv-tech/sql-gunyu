package db

import (
	"context"
	"errors"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func mysql56Version() util.MySQLVersion {
	return util.MySQLVersion{MySQLDBType: 1, Major: 5, Minor: 6, Patch: 23}
}

func TestMySQL56OptimizerSwitchBaseline(t *testing.T) {
	version := mysql56Version()
	switches := DefaultOptimizerSwitchesFor(&version)
	require.True(t, switches.IndexMerge)
	require.True(t, switches.IndexMergeUnion)
	require.True(t, switches.IndexMergeSort)
	require.True(t, switches.IndexMergeIntersection)
	require.True(t, switches.IndexConditionPushdown)
	require.True(t, switches.EngineConditionPushdown)
	require.True(t, switches.MRR)
	require.True(t, switches.MRRCostBased)
	require.True(t, switches.BlockNestedLoop)
	require.True(t, switches.Subquery)
	require.False(t, switches.BatchedKeyAccess)
	require.False(t, switches.ConditionFanoutFilter)
	require.False(t, switches.DerivedMerge)
	require.False(t, switches.HashJoin)
	require.False(t, switches.SkipScan)
	require.False(t, switches.PreferOrderingIndex)
	require.False(t, switches.UseInvisibleIndexes)

	parsed := ParseOptimizerSwitchFor("index_merge=off", &version)
	require.False(t, parsed.IndexMerge)
	require.False(t, parsed.HashJoin)
	require.False(t, parsed.ConditionFanoutFilter)
	require.True(t, parsed.MRR)

	// Flags absent from the string must not turn on 5.6-unsupported switches.
	require.False(t, ParseOptimizerSwitchFor("mrr=off", &version).HashJoin)
	require.False(t, ParseOptimizerSwitchFor("mrr=off", &version).SkipScan)
}

func TestParseOptimizerSwitchKeepsMySQL80Baseline(t *testing.T) {
	parsed := ParseOptimizerSwitch("mrr=off")
	require.False(t, parsed.MRR)
	require.False(t, parsed.UsesIndexExtensions())
	require.True(t, ParseOptimizerSwitch("use_index_extensions=on").UsesIndexExtensions())
	require.False(t, ParseOptimizerSwitch("use_index_extensions=off").UsesIndexExtensions())
	require.True(t, parsed.HashJoin)
	require.True(t, parsed.SkipScan)
	require.True(t, parsed.ConditionFanoutFilter)
	require.True(t, parsed.DerivedMerge)
	require.True(t, parsed.PreferOrderingIndex)
	require.False(t, parsed.BatchedKeyAccess)

	require.True(t, DefaultOptimizerSwitchesFor(nil).HashJoin)
	maria := util.MySQLVersion{MySQLDBType: 2, Major: 10, Minor: 6, Patch: 18}
	require.True(t, DefaultOptimizerSwitchesFor(&maria).HashJoin)
	mysql57 := util.ParseVersion("5.7.44")
	sw57 := DefaultOptimizerSwitchesFor(&mysql57)
	require.True(t, sw57.DerivedMerge)
	require.True(t, sw57.ConditionFanoutFilter)
	require.False(t, sw57.HashJoin, "MySQL 5.7 does not support hash_join")
	require.False(t, sw57.SkipScan, "MySQL 5.7 does not support skip_scan")
	require.False(t, sw57.PreferOrderingIndex, "MySQL 5.7 does not support prefer_ordering_index")
	require.False(t, DefaultOptimizerSwitches().ConditionFanoutFilter == false)

	mysql8012 := util.ParseVersion("8.0.12")
	require.False(t, DefaultOptimizerSwitchesFor(&mysql8012).SkipScan)
	require.False(t, DefaultOptimizerSwitchesFor(&mysql8012).HashJoin)
	mysql8017 := util.ParseVersion("8.0.17")
	require.True(t, DefaultOptimizerSwitchesFor(&mysql8017).SkipScan)
	require.False(t, DefaultOptimizerSwitchesFor(&mysql8017).HashJoin)
	mysql8020 := util.ParseVersion("8.0.20")
	require.True(t, DefaultOptimizerSwitchesFor(&mysql8020).HashJoin)
	require.False(t, DefaultOptimizerSwitchesFor(&mysql8020).PreferOrderingIndex)
	mysql8036 := util.ParseVersion("8.0.36")
	require.True(t, DefaultOptimizerSwitchesFor(&mysql8036).HashJoin)
	require.True(t, DefaultOptimizerSwitchesFor(&mysql8036).SkipScan)
	require.True(t, DefaultOptimizerSwitchesFor(&mysql8036).PreferOrderingIndex)

	// Case-insensitive and whitespace-trimmed parsing of ON/OFF values.
	upper := ParseOptimizerSwitch("SEMIJOIN=ON, loosescan = On , hash_join = OFF , use_index_extensions=ON , mrr=INVALID")
	require.True(t, upper.SemijoinKnown&SemijoinTransform != 0)
	require.True(t, upper.SemijoinEnabled&SemijoinTransform != 0)
	require.True(t, upper.SemijoinKnown&SemijoinLooseScan != 0)
	require.True(t, upper.SemijoinEnabled&SemijoinLooseScan != 0)
	require.False(t, upper.HashJoin)
	require.True(t, upper.UsesIndexExtensions())
	require.True(t, upper.MRR, "invalid switch value must not silently toggle baseline ON to OFF")
}

func TestEqRangeIndexDiveLimitFallbacks(t *testing.T) {
	ctx := context.Background()
	version56 := mysql56Version()
	version57 := util.ParseVersion("5.7.44")
	require.Equal(t, EqRangeIndexDiveLimit56, eqRangeIndexDiveLimit(ctx, nil, &version56))
	require.Equal(t, EqRangeIndexDiveLimit, eqRangeIndexDiveLimit(ctx, nil, &version57))
	require.Equal(t, EqRangeIndexDiveLimit, eqRangeIndexDiveLimit(ctx, nil, nil))

	gormDB, mock := newMockDB(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT @@eq_range_index_dive_limit")).
		WillReturnRows(sqlmock.NewRows([]string{"@@eq_range_index_dive_limit"}).AddRow(int64(7)))
	require.Equal(t, 7, eqRangeIndexDiveLimit(ctx, gormDB, &version56))
	require.NoError(t, mock.ExpectationsWereMet())

	gormDB, mock = newMockDB(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT @@eq_range_index_dive_limit")).
		WillReturnError(errors.New("unknown system variable"))
	require.Equal(t, EqRangeIndexDiveLimit56, eqRangeIndexDiveLimit(ctx, gormDB, &version56))
	require.NoError(t, mock.ExpectationsWereMet())

	gormDB, mock = newMockDB(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT @@eq_range_index_dive_limit")).
		WillReturnError(errors.New("unknown system variable"))
	require.Equal(t, EqRangeIndexDiveLimit, eqRangeIndexDiveLimit(ctx, gormDB, nil))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestIndexDiveEstimatorUsesMySQL56Limit(t *testing.T) {
	version := mysql56Version()
	info := &TableInfo{Stats: &TableStats{
		MySQLVersion:          version,
		EqRangeIndexDiveLimit: EqRangeIndexDiveLimit56,
		PageSamples:           []*PageSample{{Rows: []map[string]any{{"id": 1}}}},
	}}
	estimator := NewIndexDiveEstimator(info)
	require.False(t, estimator.ShouldUseIndexDive(10))
	require.True(t, estimator.ShouldUseIndexDive(9))

	fallback := &TableInfo{Stats: &TableStats{
		MySQLVersion: version,
		PageSamples:  []*PageSample{{Rows: []map[string]any{{"id": 1}}}},
	}}
	require.Equal(t, EqRangeIndexDiveLimit56, IndexDiveLimit(fallback))
	require.Equal(t, EqRangeIndexDiveLimit, IndexDiveLimit(&TableInfo{}))
}

func TestGetPageConfigSkipsFillFactorBeforeMySQL57(t *testing.T) {
	ctx := context.Background()
	version := mysql56Version()
	gormDB, mock := newMockDB(t)
	expectPageSize(mock, 16384)
	expectTableMetrics(mock)
	config, pageSize, err := getPageConfig(ctx, gormDB, "app", "orders", 100, &version)
	require.NoError(t, err)
	require.Equal(t, DefaultFillFactor, config.FillFactor)
	require.Equal(t, int64(16384), config.PageSize)
	require.Equal(t, int64(16384), pageSize)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetPageConfigReadsFillFactorWhenVersionIsUnknown(t *testing.T) {
	ctx := context.Background()
	gormDB, mock := newMockDB(t)
	expectPageSize(mock, 16384)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT @@innodb_fill_factor")).
		WillReturnRows(sqlmock.NewRows([]string{"@@innodb_fill_factor"}).AddRow(int64(90)))
	expectTableMetrics(mock)
	config, err := GetPageConfig(ctx, gormDB, "app", "orders", 100)
	require.NoError(t, err)
	require.InDelta(t, 0.90, config.FillFactor, 1e-9)
	require.NoError(t, mock.ExpectationsWereMet())
}

func expectPageSize(mock sqlmock.Sqlmock, pageSize int64) {
	mock.ExpectQuery(regexp.QuoteMeta("SELECT @@innodb_page_size")).
		WillReturnRows(sqlmock.NewRows([]string{"@@innodb_page_size"}).AddRow(pageSize))
}

func expectTableMetrics(mock sqlmock.Sqlmock) {
	query := `
		SELECT
			AVG_ROW_LENGTH,
			DATA_LENGTH,
			TABLE_ROWS
		FROM INFORMATION_SCHEMA.TABLES
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
	`
	mock.ExpectQuery(regexp.QuoteMeta(query)).
		WithArgs("app", "orders").
		WillReturnRows(sqlmock.NewRows([]string{"AVG_ROW_LENGTH", "DATA_LENGTH", "TABLE_ROWS"}).
			AddRow(int64(100), int64(10000), int64(100)))
}
