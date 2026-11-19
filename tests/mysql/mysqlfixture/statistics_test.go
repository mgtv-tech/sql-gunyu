package mysqlfixture

import (
	"context"
	"slices"
	"strings"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/util"
	"git.imgo.tv/ft/sql-gunyu/tests/mysql/testkit"
)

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
	if r.Calls() != 112 {
		t.Fatalf("collector requests=%d, want 112", r.Calls())
	}
	if info.Stats == nil || info.Stats.TotalRows != 100000 || len(info.Stats.Columns) != 2 || len(info.Stats.Indexes) != len(table.Indexes) {
		t.Fatalf("lost sampled statistics: %+v", info.Stats)
	}
	if info.Stats.SampledPages != 100 || info.GetPageSampleCount() != 100 {
		t.Errorf("lost raw samples: sampled pages=%d, retained pages=%d", info.Stats.SampledPages, info.GetPageSampleCount())
	}
	for _, col := range info.Stats.Columns {
		if col.DistinctCount != 2 {
			t.Fatalf("%s NDV=%d, want 2", col.Name, col.DistinctCount)
		}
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
			if tc.rows > 0 {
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
			if tc.rows == 0 {
				if err == nil || !strings.Contains(err.Error(), "table is empty") || info != nil {
					t.Fatalf("empty upgrade: info=%v, error=%v", info, err)
				}
			} else {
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
					switch index.Name {
					case "PRIMARY":
						prefixes, cardinality = []int64{tc.rows}, tc.rows
					case "idx_id_city":
						prefixes = []int64{17}
					}
					if !slices.Equal(index.Statistics.PrefixCardinalities, prefixes) || index.Statistics.Cardinality != cardinality {
						t.Errorf("index %s has prefix cardinalities %v and cardinality %d without sampled rows",
							index.Name, index.Statistics.PrefixCardinalities, index.Statistics.Cardinality)
					}
				}
				if info.GetColumnStats("city") != nil || info.GetColumn("city") == nil || len(info.Columns) != len(table.Columns) {
					t.Error("missing samples must leave column statistics unknown and retain catalog columns")
				}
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
