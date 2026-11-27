package mysqlfixture

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/testkit"
)

func TestBaseToSamplesPreservesScanPageEvidence(t *testing.T) {
	input := testkit.Input{Database: "fixture", Version: "8.0.45", CatalogRef: "catalogs/sampled-commerce-v1.json", StatisticsRef: "statistics/commerce-sampled-v1.json", Relations: []string{"fixture.users"}}
	data, err := testkit.Resolve(testkit.Root(), input)
	if err != nil {
		t.Fatal(err)
	}
	// The byte totals represent allocated clustered pages, independently of
	// the converged synthetic sample windows and of the table row estimate.
	for _, tc := range []struct {
		name, rowFormat              string
		rows, avgRowBytes, dataBytes int64
		pageSize, wantPages          int64
		wantRowsPerPage              int64
		readStorageSettings          bool
		hasAllocatedPages            bool
	}{
		{name: "wide_orders", rowFormat: "Dynamic", rows: 229400, avgRowBytes: 739, dataBytes: 169574400, pageSize: 16384, wantPages: 10350, wantRowsPerPage: 20, readStorageSettings: true, hasAllocatedPages: true},
		{name: "narrow_items", rowFormat: "Compact", rows: 488592, avgRowBytes: 52, dataBytes: 12877824, pageSize: 8192, wantPages: 1572, wantRowsPerPage: 146, readStorageSettings: true, hasAllocatedPages: true},
		{name: "missing_data_length", rowFormat: "Dynamic", rows: 229400, avgRowBytes: 739, wantPages: 11470, wantRowsPerPage: 20},
		{name: "missing_page_size", rowFormat: "Dynamic", rows: 229400, avgRowBytes: 739, dataBytes: 169574400, wantPages: 11470, wantRowsPerPage: 20, readStorageSettings: true},
		{name: "compressed", rowFormat: "Compressed", rows: 488592, avgRowBytes: 52, dataBytes: 12877824, wantPages: 1662, wantRowsPerPage: 294},
		{name: "non_integral_pages", rowFormat: "Dynamic", rows: 229400, avgRowBytes: 739, dataBytes: 169574399, pageSize: 16384, wantPages: 11470, wantRowsPerPage: 20, readStorageSettings: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			table := data.Catalog.Tables[0]
			table.Name = tc.name
			stats := data.Statistics.Tables["fixture.users"]
			sample := *stats.Sample
			sample.Rows = slices.Clone(sample.Rows)
			for i := range sample.Rows {
				sample.Rows[i].Count = 1
			}
			stats.Sample = &sample
			io := NewIO(t)
			expectSchema(io.Mock, table.Database)
			catalog := func() *sqlmock.Rows {
				return sqlmock.NewRows([]string{"table_catalog", "table_schema", "table_name", "table_type", "engine", "row_format", "table_rows", "avg_row_length", "data_length", "table_collation"}).
					AddRow("def", table.Database, table.Name, "BASE TABLE", "InnoDB", tc.rowFormat, tc.rows, tc.avgRowBytes, tc.dataBytes, "utf8mb4_bin")
			}
			expectMetadataWithTableRow(io.Mock, table, catalog(), true)
			if tc.readStorageSettings {
				expectSampledStatisticsWithBufferRequest(io.Mock, table, stats, func() {
					settings := sqlmock.NewRows([]string{"Variable_name", "Value"}).AddRow("innodb_buffer_pool_size", "134217728")
					if tc.pageSize > 0 {
						settings.AddRow("innodb_page_size", fmt.Sprint(tc.pageSize))
					}
					io.Mock.ExpectQuery("SHOW GLOBAL VARIABLES WHERE Variable_name IN ('innodb_buffer_pool_size', 'innodb_page_size')").
						WillReturnRows(settings).RowsWillBeClosed()
				})
			} else {
				expectSampledStatistics(io.Mock, table, stats)
			}
			cache := db.NewTableInfoLayeredCache(db.DefaultTableInfoCacheConfig())
			t.Cleanup(cache.Close)
			version := util.ParseVersion(input.Version)
			canon := relation.MustCanonicalizer(1)
			dbCtx := db.NewDBContextForRequestWithVersion(ctx, io.DB, table.Database, canon, cache, version)
			base, err := dbCtx.GetTableInfoBase(table.Database, table.Name)
			if err != nil {
				t.Fatal(err)
			}
			if io.Calls() != 6 || base.Meta.DataLength != tc.dataBytes || base.Meta.RowFormat != tc.rowFormat || base.Stats != nil || base.PageConfig != nil {
				t.Fatalf("Base evidence or requests changed: bytes=%d format=%q requests=%d", base.Meta.DataLength, base.Meta.RowFormat, io.Calls())
			}
			info, err := dbCtx.GetTableInfoWithSamples(table.Database, table.Name)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.GetTotalPages(); got != tc.wantPages {
				t.Errorf("scan pages=%d, want %d for %d bytes and page size %d", got, tc.wantPages, tc.dataBytes, tc.pageSize)
			}
			if tc.hasAllocatedPages {
				if info.PageConfig == nil || info.PageConfig.GetPageSize() != tc.pageSize {
					t.Errorf("lost observed storage page size: %+v", info.PageConfig)
				}
			} else if info.PageConfig == nil || info.PageConfig.GetPageSize() != db.DefaultPageSize ||
				info.PageConfig.RowsPerPage != tc.wantRowsPerPage || info.PageConfig.EstimatedPages != tc.wantPages {
				t.Errorf("unexpected derived page geometry with incomplete allocated-page evidence: %+v", info.PageConfig)
			}
			if info.GetPageSampleCount() != 2 || info.GetRowsPerPage() != float64(tc.wantRowsPerPage) || info.GetBufferPoolSize() != 134217728 {
				t.Errorf("scan page evidence altered sample population or buffer input: samples=%d, rows per sample page=%g (want %d), buffer=%d",
					info.GetPageSampleCount(), info.GetRowsPerPage(), tc.wantRowsPerPage, info.GetBufferPoolSize())
			}
			if base.PageConfig != nil || base.Stats != nil || base.Meta.DataLength != tc.dataBytes {
				t.Error("upgrade mutated the cached Base snapshot")
			}
			other := db.NewDBContextForRequestWithVersion(ctx, io.DB, table.Database, canon, cache, version)
			cached, err := other.GetTableInfoWithSamples(table.Database, table.Name)
			if err != nil || cached == nil || cached.GetTotalPages() != info.GetTotalPages() ||
				cached.GetPageConfig().GetPageSize() != info.GetPageConfig().GetPageSize() {
				t.Fatalf("shared Samples snapshot lost page evidence: %v", err)
			}
			if got := io.Calls(); got != 14 {
				t.Errorf("request count=%d, want 6 Base + 8 Samples + 0 cache hit", got)
			}
			if err := io.Verify(); err != nil {
				t.Fatal(err)
			}
			t.Logf("pages=%d, Base + Samples + shared hit requests=%d", info.GetTotalPages(), io.Calls())

			if tc.hasAllocatedPages {
				direct := NewIO(t)
				expectMetadataWithTableRow(direct.Mock, table, catalog(), false)
				direct.Mock.ExpectQuery("SELECT @@innodb_page_size").WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(tc.pageSize)).RowsWillBeClosed()
				direct.Mock.ExpectQuery("SELECT @@innodb_fill_factor").WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(100)).RowsWillBeClosed()
				direct.Mock.ExpectQuery(metricsQuery).WithArgs(table.Database, table.Name).
					WillReturnRows(sqlmock.NewRows([]string{"AVG_ROW_LENGTH", "DATA_LENGTH", "TABLE_ROWS"}).AddRow(tc.avgRowBytes, tc.dataBytes, tc.rows)).RowsWillBeClosed()
				expectSampledStatistics(direct.Mock, table, stats)
				qualified := "`" + table.Database + "`.`" + table.Name + "`"
				direct.Mock.ExpectQuery("SHOW CREATE TABLE " + qualified).
					WillReturnRows(sqlmock.NewRows([]string{"Table", "Create Table"}).AddRow(table.Name, "CREATE TABLE "+qualified+" (id BIGINT NOT NULL)")).RowsWillBeClosed()
				full, err := db.CollectTableInfoWithVersion(ctx, direct.DB, table.Database, table.Name, version)
				if err != nil {
					t.Fatal(err)
				}
				if full.GetTotalPages() != tc.wantPages || full.GetPageSampleCount() != 2 || full.GetPageConfig().GetPageSize() != tc.pageSize {
					t.Errorf("direct collection lost page evidence: pages=%d, size=%d, samples=%d",
						full.GetTotalPages(), full.GetPageConfig().GetPageSize(), full.GetPageSampleCount())
				}
				if got := direct.Calls(); got != 16 {
					t.Errorf("direct collection requests=%d, want 16", got)
				}
				if err := direct.Verify(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestSampledResponseMappingUsesProductionCollector(t *testing.T) {
	input := testkit.Input{Database: "fixture", Version: "8.0.45", CatalogRef: "catalogs/sampled-commerce-v1.json", StatisticsRef: "statistics/commerce-sampled-v1.json", Relations: []string{"fixture.users"}}
	d, err := testkit.Resolve(testkit.Root(), input)
	if err != nil {
		t.Fatal(err)
	}
	r := NewIO(t)
	table := d.Catalog.Tables[0]
	nonunique := false
	table.Indexes = append(table.Indexes, testkit.Index{
		Name: "idx_id_city", Columns: []string{"id", "city"}, Unique: &nonunique,
	})
	s := d.Statistics.Tables["fixture.users"]
	expectMetadata(r.Mock, table, *s.RowEstimate, true)
	base, err := db.CollectTableInfoWithoutStats(context.Background(), r.DB, "fixture", "users")
	if err != nil {
		t.Fatal(err)
	}
	expectSampledStatistics(r.Mock, table, s)
	info, err := db.CollectTableStatsByTableMetaWithHistogramConfig(context.Background(), r.DB, base, util.MySQLVersion{MySQLDBType: 1, Major: 8, Minor: 0, Patch: 45}, db.SamplingMethodRandom, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(); err != nil {
		t.Fatal(err)
	}
	if r.Calls() != 13 {
		t.Fatalf("collector requests=%d, want 13", r.Calls())
	}
	if info.Stats == nil || info.Stats.TotalRows != 100000 || len(info.Stats.Columns) != 2 || len(info.Stats.Indexes) != len(table.Indexes) {
		t.Fatalf("lost sampled statistics: %+v", info.Stats)
	}
	if info.Stats.SampledPages != 2 || info.GetPageSampleCount() != 2 {
		t.Errorf("lost raw samples: sampled pages=%d, retained pages=%d", info.Stats.SampledPages, info.GetPageSampleCount())
	}
	for _, col := range info.Stats.Columns {
		if col.DistinctCount != 2 {
			t.Fatalf("%s NDV=%d, want 2", col.Name, col.DistinctCount)
		}
		// 1% NULL across the 100000-row table estimate scales to round(0.01 * 100000) = 1000
		// without page-capacity rounding overshoot (715 * 140 = 100100).
		if col.Name == "city" && col.NullCount != 1000 {
			t.Fatalf("city null count=%d, want 1000", col.NullCount)
		}
	}
	if base.Stats != nil {
		t.Fatal("statistics upgrade modified the base snapshot")
	}
	for _, index := range base.Indexes {
		if index.Stats != nil {
			t.Fatalf("statistics upgrade modified base index %s", index.Meta.Name)
		}
	}
	// The raw rows contain four distinct (id, city) pairs, including (2, NULL).
	wantPrefixes := map[string][]int64{"idx_id": {2}, "idx_id_city": {2, 4}}
	for _, index := range info.GetVirtualIndexes() {
		want, ok := wantPrefixes[index.Name]
		if !ok || !index.Exist || index.Statistics == nil {
			t.Fatalf("upgraded index %s lost its identity or statistics", index.Name)
		}
		if got := index.Statistics.PrefixCardinalities; !slices.Equal(got, want) {
			t.Errorf("upgraded index %s has prefix cardinalities %v, want %v", index.Name, got, want)
		}
		candidate, err := info.BuildVirtualIndex(table.Name, index.ColumnsO, false)
		if err != nil || !slices.Equal(candidate.Statistics.PrefixCardinalities, want) {
			t.Fatalf("candidate for %v: %v, error=%v", index.ColumnsO, candidate, err)
		}
		delete(wantPrefixes, index.Name)
	}
	if len(wantPrefixes) != 0 {
		t.Fatalf("missing upgraded indexes: %v", wantPrefixes)
	}
	if h := info.Stats.Histograms["city"]; h == nil || db.EstimateSelectivityWithHistogram(h, "=", "North") >= db.EstimateSelectivityWithHistogram(h, "=", "South") {
		t.Fatal("rare and common sample values lost their distribution")
	}
	t.Run("plan cache separates full and unproven index part widths", func(t *testing.T) {
		const sql = "SELECT id FROM users WHERE city = 'North'"
		parsed, err := parser.ParseOneStmt(sql)
		require.NoError(t, err)
		stmt := parser.ConvertTiDBStmtToCustom(parsed)
		stmt.SetText(sql)
		tableRoot, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(table.Database).BuildVirtualTable(stmt)
		require.NoError(t, err)
		query, err := cost.BuildLogicalQuery(stmt, tableRoot)
		require.NoError(t, err)
		key := relation.Key{Database: table.Database, Table: table.Name}
		infos := map[relation.Key]*db.TableInfo{key: info}
		backend := cost.NewInternalWhatIfBackend(nil, infos)
		full := cost.NewPhysicalDesign(infos)
		unknown := full.Clone()
		indexes := unknown.Tables[key].ExistingIndexes
		pos := slices.IndexFunc(indexes, func(idx *db.VirtualIndex) bool { return idx.Name == "idx_id_city" })
		require.NotEqual(t, -1, pos)
		index := *indexes[pos]
		require.True(t, info.IndexPartCoversValue(&index, 1))
		statistics := *index.Statistics
		statistics.Columns = slices.Clone(statistics.Columns)
		// Historical snapshots contain the same column identity without
		// the catalog proof that SUB_PART was NULL.
		city := statistics.Columns[1]
		statistics.Columns[1] = &db.IndexColumn{Name: city.Name, NameL: city.NameL, Position: city.Position}
		index.Statistics = &statistics
		require.True(t, info.IndexPartCoversValue(&index, 1), "the live catalog still proves full width")
		historical := db.NewVirtualIndex(index.TableO, index.Name, index.ColumnsO, &statistics)
		historical.Exist = true
		indexes[pos] = historical
		require.False(t, info.IndexPartCoversValue(historical, 1))
		require.Equal(t, full.Fingerprint(), unknown.Fingerprint())
		options := cost.RecommendationOptimizeOptions()
		for _, design := range []*cost.PhysicalDesign{full, unknown, unknown, full} {
			plan, err := backend.Optimize(context.Background(), query, design, options)
			require.NoError(t, err)
			require.True(t, plan.Valid)
		}
		cache := backend.CacheStats()
		require.EqualValues(t, 2, cache.PlanEntries)
		require.EqualValues(t, 2, cache.PlanHits)
	})

}

func TestSampledStatisticsUpgradeDoesNotInventMissingEvidence(t *testing.T) {
	input := testkit.Input{Database: "fixture", Version: "8.0.45", CatalogRef: "catalogs/sampled-commerce-v1.json", StatisticsRef: "statistics/commerce-sampled-v1.json", Relations: []string{"fixture.users"}}
	data, err := testkit.Resolve(testkit.Root(), input)
	if err != nil {
		t.Fatal(err)
	}
	table := data.Catalog.Tables[0]
	nonunique := false
	table.Indexes = append(table.Indexes, testkit.Index{
		Name: "idx_id_city", Columns: []string{"id", "city"}, Unique: &nonunique,
	})
	frozen := data.Statistics.Tables["fixture.users"]
	unique := true
	table.Indexes = append(table.Indexes,
		testkit.Index{Name: "PRIMARY", Columns: []string{"id"}, Unique: &unique},
		testkit.Index{Name: "uk_nullable", Columns: []string{"city"}, Unique: &unique},
	)
	for _, tc := range []struct {
		name string
		rows int64
	}{
		{name: "empty table"},
		{name: "sampling returned no rows", rows: *frozen.RowEstimate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			io := NewIO(t)
			expectMetadata(io.Mock, table, tc.rows, true)
			base, err := db.CollectTableInfoWithoutStats(ctx, io.DB, table.Database, table.Name)
			if err != nil {
				t.Fatal(err)
			}
			if tc.rows == 0 {
				expectPostSamplingStatistics(io.Mock, table, func() {
					io.Mock.ExpectQuery("SELECT @@innodb_buffer_pool_size").WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(134217728)).RowsWillBeClosed()
				})
			} else {
				// Catalog estimates for individual prefixes are independent of the sampled reads.
				for _, idx := range base.Indexes {
					if idx.Meta.Name == "idx_id_city" {
						idx.Meta.Columns[0].Cardinality = 17
					}
				}
				// Catalog row count is positive, but none of the reads produced a sample.
				sample := *frozen.Sample
				sample.Rows = nil
				stats := frozen
				stats.Sample = &sample
				expectSampledStatistics(io.Mock, table, stats)
			}
			info, err := db.CollectTableStatsByTableMetaWithHistogramConfig(ctx, io.DB, base, util.ParseVersion(input.Version), db.SamplingMethodRandom, nil)
			if err != nil {
				t.Fatal(err)
			}
			if info.GetPageSampleCount() != 0 || len(info.GetVirtualIndexes()) != len(table.Indexes) {
				t.Fatal("missing samples changed index visibility or were treated as collected")
			}
			for _, index := range info.GetVirtualIndexes() {
				if !index.Exist || index.Statistics == nil {
					t.Fatalf("lost catalog identity for %s", index.Name)
				}
				var prefixes []int64
				var cardinality int64
				if tc.rows > 0 {
					switch index.Name {
					case "PRIMARY":
						prefixes, cardinality = []int64{tc.rows}, tc.rows
					case "idx_id_city":
						prefixes = []int64{17}
					}
				}
				if !slices.Equal(index.Statistics.PrefixCardinalities, prefixes) || index.Statistics.Cardinality != cardinality {
					t.Errorf("index %s has prefix cardinalities %v and cardinality %d without sampled rows",
						index.Name, index.Statistics.PrefixCardinalities, index.Statistics.Cardinality)
				}
			}
			if info.GetColumnStats("city") != nil || info.GetColumn("city") == nil || len(info.Columns) != len(table.Columns) {
				t.Error("missing samples must leave column statistics unknown and retain catalog columns")
			}
			if base.Stats != nil {
				t.Fatal("upgrade modified the base snapshot")
			}
			if err := io.Verify(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
