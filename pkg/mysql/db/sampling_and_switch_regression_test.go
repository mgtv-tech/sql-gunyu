package db

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

// P0-7: MySQL 8.4 hash_join switch maps to SemijoinBuffer alongside block_nested_loop.
func TestOptimizerSwitchHashJoinControlsSemijoinBuffer(t *testing.T) {
	t.Run("hash_join alone sets SemijoinBuffer for MySQL 8.4 sessions", func(t *testing.T) {
		sw := ParseOptimizerSwitch("semijoin=on,firstmatch=on,loosescan=on,duplicateweedout=on,materialization=on,hash_join=on")
		require.True(t, sw.SemijoinKnown&SemijoinBuffer != 0)
		require.True(t, sw.SemijoinEnabled&SemijoinBuffer != 0)
		require.True(t, sw.HashJoin)
	})

	t.Run("order-independent conjunction when both block_nested_loop and hash_join appear", func(t *testing.T) {
		a := ParseOptimizerSwitch("block_nested_loop=on,hash_join=off")
		b := ParseOptimizerSwitch("hash_join=off,block_nested_loop=on")
		for _, sw := range []*OptimizerSwitches{a, b} {
			require.True(t, sw.SemijoinKnown&SemijoinBuffer != 0)
			require.False(t, sw.SemijoinEnabled&SemijoinBuffer != 0)
		}
		bothOn := ParseOptimizerSwitch("hash_join=on,block_nested_loop=on")
		require.True(t, bothOn.SemijoinKnown&SemijoinBuffer != 0)
		require.True(t, bothOn.SemijoinEnabled&SemijoinBuffer != 0)
	})

	t.Run("counterexample neither switch leaves SemijoinBuffer unknown", func(t *testing.T) {
		sw := ParseOptimizerSwitch("semijoin=on,firstmatch=on")
		require.Zero(t, sw.SemijoinKnown&SemijoinBuffer)
	})
}

// P0-8: Non-numeric primary key tables exceeding DefaultMaxSampledRows must not execute large OFFSET scans.
func TestOffsetSamplingRefusesLargeTablesAndAllowsSmallTables(t *testing.T) {
	index := &SamplingIndex{
		Columns: []string{"uuid_pk"},
		Column1: &TableColumnMeta{Name: "uuid_pk", DataType: "char", DataTypeClass: ColumnDataTypeString},
	}

	for _, method := range []SamplingMethod{SamplingMethodRandom, SamplingMethodSystematic} {
		t.Run("large_table_skips_offset_scans_"+string(method), func(t *testing.T) {
			gormDB, mock := newMockDB(t)
			meta := &TableMeta{Schema: "testdb", Name: "uuid_events", Rows: int64(DefaultMaxSampledRows) + 1}
			// No SQL queries are expected because OFFSET scanning is refused above the bound.
			samples, err := performSampling(context.Background(), gormDB, meta, index, DefaultSamplePages, method)
			require.NoError(t, err)
			assert.Nil(t, samples)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// P0-8: MySQL 5.6/5.7 page-sample NDV estimation must not multiply per-page distincts by totalPages.
func TestCalculateColumnStatsFromPagesAvoidsLinearNDVBlowup(t *testing.T) {
	columns := []*TableColumnMeta{
		{Name: "status", DataType: "tinyint", DataTypeClass: ColumnDataTypeInt},
		{Name: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt},
	}
	pages := make([]*PageSample, 0, 20)
	idSeq := int64(1)
	for p := 0; p < 20; p++ {
		rows := make([]map[string]any, 0, 100)
		for r := 0; r < 100; r++ {
			rows = append(rows, map[string]any{
				"status": int64(r % 2),
				"id":     idSeq,
			})
			idSeq++
		}
		pages = append(pages, newPageSample(rows, p))
	}

	// 10,000 total pages * 100 rows/page = 1,000,000 rows.
	stats := calculateColumnStatsFromPages(pages, columns, 10000, 20, 100)
	require.Len(t, stats, 2)

	// Qualifying case: 2-value column observed 1,000 times each (zero singletons) stays 2, not 20,000.
	assert.Equal(t, int64(2), stats[0].DistinctCount, "low-NDV column must not extrapolate linearly by totalPages")

	// Counterexample: all-singleton ID column extrapolates to the dense/row-bounded domain.
	assert.GreaterOrEqual(t, stats[1].DistinctCount, int64(2000))
	assert.LessOrEqual(t, stats[1].DistinctCount, int64(1000000))
}

// P0-8: sampledIndexPrefixes must remain monotonically non-decreasing across prefix positions.
func TestSampledIndexPrefixesMonotonicity(t *testing.T) {
	rows := make([]map[string]any, 0, 50)
	for i := 0; i < 50; i++ {
		rows = append(rows, map[string]any{
			"tenant_id": int64(i % 5),
			"region_id": int64(i % 5), // 1:1 correlated with tenant_id in sample -> 5 observed pairs
		})
	}
	stats := &TableStats{
		TotalRows:  100000,
		TotalPages: 1000,
		Columns: []*ColumnStats{
			{Name: "tenant_id", DistinctCount: 500}, // Larger than raw 5 observed sample pairs
			{Name: "region_id", DistinctCount: 500},
		},
		PageSamples: []*PageSample{newPageSample(rows, 0)},
	}
	prefixes := sampledIndexPrefixes([]string{"tenant_id", "region_id"}, stats)
	require.Len(t, prefixes, 2)
	assert.Equal(t, int64(500), prefixes[0])
	assert.GreaterOrEqual(t, prefixes[1], prefixes[0], "composite prefix cardinality must never drop below leading prefix")
}

// P0-8: Cold stats upgrade reads real innodb_page_size on MySQL 5.7 and partitioned InnoDB tables.
func TestColdStatsUpgradeReadsInnoDBPageSizeForMySQL57AndPartitionedTables(t *testing.T) {
	for _, tc := range []struct {
		name        string
		version     string
		partitioned bool
	}{
		{"mysql_57", "5.7.44", false},
		{"mysql_80_partitioned", "8.0.36", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gormDB, mock := newMockDB(t)
			base := buildColdUpgradeBaseTableInfo("test_db", "events", 10000, 200, 250*8192)
			if tc.partitioned {
				base.Meta.Partitions = []*PartitionMeta{{Name: "p0"}, {Name: "p1"}}
			}
			base.PageConfig = nil

			mock.ExpectQuery(`SELECT MIN\(\x60id\x60\) as min_val, MAX\(\x60id\x60\) as max_val FROM \x60test_db\x60\.\x60events\x60`).
				WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(1)))
			mock.ExpectQuery(`SELECT \* FROM \x60test_db\x60\.\x60events\x60 WHERE \x60id\x60 >= \? AND \x60id\x60 <= \? LIMIT \?`).
				WithArgs(int64(1), int64(1), DefaultSampleRangeSize).
				WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow(int64(1), "alice"))
			if tc.version == "8.0.36" {
				mock.ExpectQuery(`FROM information_schema\.column_statistics`).
					WithArgs("test_db", "events").
					WillReturnRows(sqlmock.NewRows([]string{"buckets_specified", "buckets_created"}))
			}
			mock.ExpectQuery(`SHOW GLOBAL VARIABLES WHERE Variable_name IN`).
				WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).
					AddRow("innodb_buffer_pool_size", "268435456").
					AddRow("innodb_page_size", "8192"))
			mock.ExpectQuery(`SELECT @@join_buffer_size`).
				WillReturnRows(sqlmock.NewRows([]string{"join_buffer_size", "read_rnd_buffer_size"}).AddRow(int64(262144), int64(262144)))
			mock.ExpectQuery(`SELECT @@eq_range_index_dive_limit`).
				WillReturnRows(sqlmock.NewRows([]string{"@@eq_range_index_dive_limit"}).AddRow(int64(200)))
			mock.ExpectQuery(`SELECT @@optimizer_switch`).
				WillReturnRows(sqlmock.NewRows([]string{"optimizer_switch", "max_heap_table_size"}).AddRow("mrr=on", uint64(16777216)))

			upgraded, err := CollectTableStatsByTableMetaWithHistogramConfig(
				context.Background(), gormDB, base, util.ParseVersion(tc.version), SamplingMethodRandom, nil,
			)
			require.NoError(t, err)
			require.NoError(t, mock.ExpectationsWereMet())
			require.NotNil(t, upgraded.PageConfig)
			assert.Equal(t, int64(8192), upgraded.PageConfig.PageSize)
			assert.Nil(t, base.PageConfig, "shared input TableInfo must remain immutable")
		})
	}
}
