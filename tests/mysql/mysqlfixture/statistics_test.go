package mysqlfixture

import (
	"context"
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
	if info.Stats == nil || info.Stats.TotalRows != 100000 || len(info.Stats.Columns) != 2 || len(info.Stats.Indexes) != 1 {
		t.Fatalf("lost sampled statistics: %+v", info.Stats)
	}
	for _, col := range info.Stats.Columns {
		if col.DistinctCount != 2 {
			t.Fatalf("%s NDV=%d, want 2", col.Name, col.DistinctCount)
		}
		if col.Name == "city" && col.NullCount != 1000 {
			t.Fatalf("city null count=%d, want 1000", col.NullCount)
		}
	}
	if h := info.Stats.Histograms["city"]; h == nil || db.EstimateSelectivityWithHistogram(h, "=", "North") >= db.EstimateSelectivityWithHistogram(h, "=", "South") {
		t.Fatal("rare and common sample values lost their distribution")
	}
}
