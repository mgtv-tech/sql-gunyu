package db

import (
	"context"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func TestEmptyTableSamplingDegradesGracefullyWithoutError(t *testing.T) {
	intIndex := &SamplingIndex{
		Name:    "PRIMARY",
		Columns: []string{"id"},
		Column1: &TableColumnMeta{Name: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt},
	}

	for _, rows := range []int64{0, -1} {
		meta := &TableMeta{Schema: "testdb", Name: "empty_tbl", Rows: rows}
		for _, tc := range []struct {
			name string
			fn   func(context.Context, *gorm.DB) ([]*PageSample, error)
		}{
			{"mysql57_random", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return sampleTablePagesWithMethod(ctx, gdb, meta, intIndex, SamplingMethodRandom)
			}},
			{"mysql57_systematic", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return sampleTablePagesWithMethod(ctx, gdb, meta, intIndex, SamplingMethodSystematic)
			}},
			{"mysql80_random", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return sampleTablePages80WithMethod(ctx, gdb, meta, intIndex, SamplingMethodRandom)
			}},
			{"mysql80_systematic", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return sampleTablePages80WithMethod(ctx, gdb, meta, intIndex, SamplingMethodSystematic)
			}},
			{"offset_random", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return randomSamplingOffset(ctx, gdb, "`testdb`.`empty_tbl`", rows, DefaultSamplePages)
			}},
			{"offset_systematic", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return systematicSamplingOffset(ctx, gdb, "`testdb`.`empty_tbl`", rows, DefaultSamplePages)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				gormDB, mock := newMockDB(t)
				pages, err := tc.fn(context.Background(), gormDB)
				require.NoError(t, err)
				assert.Nil(t, pages)
				require.NoError(t, mock.ExpectationsWereMet(), "empty table sampling must issue zero SQL queries")
			})
		}
	}
}

func TestEmptySamplingBoundsDegradesGracefullyAcrossTypesAndVersions(t *testing.T) {
	table, err := relation.QuoteQualified("testdb", "nullable_tbl")
	require.NoError(t, err)

	for _, colCase := range []struct {
		name     string
		col      string
		dataType string
		class    ColumnDataTypeClass
	}{
		{name: "nullable_int_all_null_or_stale_delete", col: "parent_id", dataType: "bigint", class: ColumnDataTypeInt},
		{name: "nullable_float_all_null", col: "score", dataType: "decimal", class: ColumnDataTypeFloat},
	} {
		colQuoted, err := relation.QuoteIdentifier(colCase.col)
		require.NoError(t, err)
		boundSQL := "SELECT MIN(" + colQuoted + ") as min_val, MAX(" + colQuoted + ") as max_val FROM " + table
		meta := &TableMeta{Schema: "testdb", Name: "nullable_tbl", Rows: 5000}
		idx := &SamplingIndex{
			Name:    "idx_" + colCase.col,
			Columns: []string{colCase.col},
			Column1: &TableColumnMeta{Name: colCase.col, DataType: colCase.dataType, DataTypeClass: colCase.class, IsNullable: true},
		}

		for _, verCase := range []struct {
			name string
			fn   func(context.Context, *gorm.DB) ([]*PageSample, error)
		}{
			{"mysql57", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return sampleTablePagesWithMethod(ctx, gdb, meta, idx, SamplingMethodRandom)
			}},
			{"mysql80", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return sampleTablePages80WithMethod(ctx, gdb, meta, idx, SamplingMethodSystematic)
			}},
		} {
			t.Run(colCase.name+"/"+verCase.name, func(t *testing.T) {
				gormDB, mock := newMockDB(t)
				mock.ExpectQuery(regexp.QuoteMeta(boundSQL)).
					WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(nil, nil))

				pages, err := verCase.fn(context.Background(), gormDB)
				require.NoError(t, err)
				assert.Nil(t, pages)
				require.NoError(t, mock.ExpectationsWereMet(), "empty MIN/MAX bounds must not issue range scan queries")
			})
		}

		// Counterexample: real DB error on MIN/MAX must still propagate, not degrade silently.
		t.Run(colCase.name+"/real_db_error_propagates", func(t *testing.T) {
			gormDB, mock := newMockDB(t)
			permErr := &mysqldriver.MySQLError{Number: 1142, Message: "SELECT command denied"}
			mock.ExpectQuery(regexp.QuoteMeta(boundSQL)).WillReturnError(permErr)

			pages, err := sampleTablePages80WithMethod(context.Background(), gormDB, meta, idx, SamplingMethodRandom)
			require.Error(t, err)
			var driverErr *mysqldriver.MySQLError
			require.ErrorAs(t, err, &driverErr)
			assert.Equal(t, uint16(1142), driverErr.Number)
			assert.Nil(t, pages)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestDBContextEmptyTableAndAllNullBoundsCacheWithoutDuplicateQueries(t *testing.T) {
	for _, tc := range []struct {
		name         string
		rows         int64
		expectMinMax bool
	}{
		{name: "empty_table_zero_rows", rows: 0, expectMinMax: false},
		{name: "stale_rows_or_all_null_min_max", rows: 5000, expectMinMax: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gormDB, mock := newMockDB(t)
			shared := NewTableInfoLayeredCache(&TableInfoCacheConfig{
				BaseTTL:                30 * time.Minute,
				MaxBaseEntries:         8,
				EnableSampleLayer:      true,
				SampleTTL:              10 * time.Minute,
				MaxSampleEntries:       8,
				MaxSampledRowsPerEntry: DefaultMaxSampledRows,
			})
			t.Cleanup(shared.Close)

			base := buildColdUpgradeBaseTableInfo("test_db", "events", tc.rows, 100, tc.rows*100)
			if tc.rows > 0 {
				base.Indexes[0].Meta.Columns[0].Cardinality = 5000
			}
			shared.SetTableInfo("test_db", "events", base)

			if tc.expectMinMax {
				mock.ExpectQuery(`SELECT MIN\(\x60id\x60\) as min_val, MAX\(\x60id\x60\) as max_val FROM \x60test_db\x60\.\x60events\x60`).
					WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(nil, nil))
			}
			mock.ExpectQuery(`FROM information_schema\.column_statistics`).
				WithArgs("test_db", "events").
				WillReturnRows(sqlmock.NewRows([]string{"buckets_specified", "buckets_created"}))
			if tc.rows > 0 {
				mock.ExpectQuery(`SHOW GLOBAL VARIABLES WHERE Variable_name IN`).
					WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).
						AddRow("innodb_buffer_pool_size", "268435456").
						AddRow("innodb_page_size", "16384"))
			} else {
				mock.ExpectQuery(`SELECT @@innodb_buffer_pool_size`).
					WillReturnRows(sqlmock.NewRows([]string{"@@innodb_buffer_pool_size"}).AddRow(int64(268435456)))
			}
			mock.ExpectQuery(`SELECT @@join_buffer_size`).
				WillReturnRows(sqlmock.NewRows([]string{"join_buffer_size", "read_rnd_buffer_size"}).AddRow(int64(262144), int64(262144)))
			mock.ExpectQuery(`SELECT @@eq_range_index_dive_limit`).
				WillReturnRows(sqlmock.NewRows([]string{"@@eq_range_index_dive_limit"}).AddRow(int64(200)))
			mock.ExpectQuery(`SELECT @@optimizer_switch`).
				WillReturnRows(sqlmock.NewRows([]string{"optimizer_switch", "max_heap_table_size"}).AddRow("semijoin=on", uint64(16777216)))

			dbCtx := NewDBContextForRequestWithVersion(
				context.Background(), gormDB, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"),
			)
			seedLocalSchema(dbCtx, "test_db")

			first, err := dbCtx.GetTableInfoWithSamples("test_db", "events")
			require.NoError(t, err)
			require.NotNil(t, first)
			require.NotNil(t, first.Stats)
			assert.Equal(t, tc.rows, first.Stats.TotalRows)
			assert.Nil(t, first.Stats.PageSamples)
			assert.True(t, first.Stats.samplesCollected)
			assert.Len(t, first.Indexes, 1, "catalog indexes must be preserved")
			require.NoError(t, mock.ExpectationsWereMet())

			// Second request in the same DBContext and a fresh DBContext sharing tableCache
			// must both hit cache with zero additional DB queries.
			second, err := dbCtx.GetTableInfoWithSamples("test_db", "events")
			require.NoError(t, err)
			require.NotNil(t, second)
			assert.Equal(t, tc.rows, second.Stats.TotalRows)

			dbCtx2 := NewDBContextForRequestWithVersion(
				context.Background(), gormDB, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"),
			)
			seedLocalSchema(dbCtx2, "test_db")
			third, err := dbCtx2.GetTableInfoWithSamples("test_db", "events")
			require.NoError(t, err)
			require.NotNil(t, third)
			assert.Equal(t, tc.rows, third.Stats.TotalRows)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestColdStatsUpgradeFallbackDoesNotAmplifyNonStaleErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{
			name: "permission_denied_1142",
			err:  &mysqldriver.MySQLError{Number: 1142, Message: "SELECT command denied to user 'audit'@'%' for table 'events'"},
		},
		{
			name: "query_timeout_3024",
			err:  &mysqldriver.MySQLError{Number: 3024, Message: "Query execution was interrupted, maximum statement execution time exceeded"},
		},
		{
			name: "generic_db_error",
			err:  errors.New("driver: bad connection"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gormDB, mock := newMockDB(t)
			base := buildColdUpgradeBaseTableInfo("test_db", "events", 5000, 100, 500000)

			// Expect ONLY the single MIN/MAX probe on baseHint; no fallback
			// information_schema.tables / pageConfig / second sampling pass.
			mock.ExpectQuery(`SELECT MIN\(\x60id\x60\) as min_val, MAX\(\x60id\x60\) as max_val FROM \x60test_db\x60\.\x60events\x60`).
				WillReturnError(tc.err)

			dbCtx := &DBContext{
				Context:     context.Background(),
				db:          gormDB,
				schemaCache: collections.NewMap[string, *schemaCachedInfo](),
				Version:     util.ParseVersion("8.0.36"),
			}
			seedLocalSchema(dbCtx, "test_db")
			key := dbCtx.RelationKey("test_db", "events")
			dbCtx.setLocalTableInfoIfSchemaCached(key, base, time.Now())

			info, err := dbCtx.GetTableInfoWithSamples("test_db", "events")
			require.Error(t, err)
			assert.ErrorIs(t, err, tc.err)
			assert.Nil(t, info)
			require.NoError(t, mock.ExpectationsWereMet(), "must not fall back to CollectTableInfoWithVersion on non-stale error")
		})
	}
}

func TestColdStatsUpgradeFallbackRetriesOnStaleOrIncompleteBaseMetadata(t *testing.T) {
	t.Run("unknown_column_1054_falls_back_to_fresh_metadata", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		shared := NewTableInfoLayeredCache(DefaultTableInfoCacheConfig())
		t.Cleanup(shared.Close)

		// Cached baseHint has stale primary key column `legacy_id` that was renamed to `id`.
		staleBase := buildColdUpgradeBaseTableInfo("test_db", "events", 5000, 100, 500000)
		staleBase.Meta.Columns[0].Name = "legacy_id"
		staleBase.Meta.Columns[0].NameL = "legacy_id"
		staleBase.Columns[0].Meta.Name = "legacy_id"
		staleBase.Columns[0].Meta.NameL = "legacy_id"
		staleBase.Indexes[0].Meta.Columns[0].ColumnName = "legacy_id"
		staleBase.Indexes[0].Meta.Columns[0].ColumnNameL = "legacy_id"
		shared.SetTableInfo("test_db", "events", staleBase)

		// First attempt with stale baseHint fails with ER_BAD_FIELD_ERROR (1054).
		mock.ExpectQuery(`SELECT MIN\(\x60legacy_id\x60\) as min_val, MAX\(\x60legacy_id\x60\) as max_val FROM \x60test_db\x60\.\x60events\x60`).
			WillReturnError(&mysqldriver.MySQLError{Number: 1054, Message: "Unknown column 'legacy_id' in 'field list'"})

		// Fallback refetches fresh metadata (where PK is now `id` on an empty/small table) and succeeds.
		expectFullTableMetaQueries(mock, "test_db", "events", 0, "id", "bigint", "bigint(20)")
		expectPostSamplingStatsQueries(mock, "test_db", "events")

		dbCtx := NewDBContextForRequestWithVersion(
			context.Background(), gormDB, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"),
		)
		seedLocalSchema(dbCtx, "test_db")

		info, err := dbCtx.GetTableInfoWithSamples("test_db", "events")
		require.NoError(t, err)
		require.NotNil(t, info)
		require.NotNil(t, info.Stats)
		assert.Equal(t, []string{"id"}, info.GetColumnNamesL())
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("incomplete_base_metadata_without_sampling_index_falls_back", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		// baseHint passes tableInfoHasBaseMetadata (len(Columns) > 0) but Meta.Columns is empty,
		// so selectBestIndex returns nil -> errNoSamplingIndex.
		incompleteBase := &TableInfo{
			Meta:    &TableMeta{Schema: "test_db", Name: "events", Rows: 10},
			Columns: []*TableColumnInfo{{Meta: &TableColumnMeta{Name: "id", NameL: "id"}}},
		}

		expectFullTableMetaQueries(mock, "test_db", "events", 0, "id", "bigint", "bigint(20)")
		expectPostSamplingStatsQueries(mock, "test_db", "events")

		dbCtx := &DBContext{
			Context:     context.Background(),
			db:          gormDB,
			schemaCache: collections.NewMap[string, *schemaCachedInfo](),
			Version:     util.ParseVersion("8.0.36"),
		}
		seedLocalSchema(dbCtx, "test_db")
		key := dbCtx.RelationKey("test_db", "events")
		dbCtx.setLocalTableInfoIfSchemaCached(key, incompleteBase, time.Now())

		info, err := dbCtx.GetTableInfoWithSamples("test_db", "events")
		require.NoError(t, err)
		require.NotNil(t, info)
		assert.Equal(t, []string{"id"}, info.GetColumnNamesL())
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
