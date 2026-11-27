package postgresql

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
)

func TestTableSnapshotIdentity(t *testing.T) {
	_, bound, relations := sharedMigrationCatalog(t, `SELECT a.id,b.id FROM fixture.users a JOIN archive.users b ON a.id=b.id`)
	// Process-local identifiers must not collapse distinct logical identities.
	relations[1].OID = relations[0].OID
	relations[1].NamespaceOID = relations[0].NamespaceOID
	bound.Relations[1].OID = bound.Relations[0].OID
	bound.Relations[1].NamespaceOID = bound.Relations[0].NamespaceOID
	tables := buildPostgreSQLTableSnapshots(bound, append(relations, relations[0]))
	if len(tables) != 2 || tables[0].ID == tables[1].ID {
		t.Fatalf("logical identities collapsed: %+v", tables)
	}
	for i, table := range tables {
		want := []string{"a", "b"}[i]
		if len(table.References) != 1 || table.References[0].Alias != want {
			t.Fatalf("cross-schema binding leaked: %+v", table)
		}
	}
}

func TestTableSnapshotMetrics(t *testing.T) {
	for _, tc := range []struct {
		name             string
		rows, ndv, nulls float64
		available        bool
		want             float64
	}{
		{"relative_ndv", 100, -0.25, 0.2, true, 25}, {"all_distinct", 100, -1, 0, true, 100}, {"absolute_ndv", 100, 4, 0, true, 4}, {"explicit_zero", 0, 0, 0, true, 0},
		{"unknown_rows", -1, -0.5, 0, false, 0}, {"invalid_relative_ndv", 100, -2, 0, false, 0}, {"nan", 100, math.NaN(), 0, false, 0}, {"infinity", 100, math.Inf(1), 0, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &pgdb.Relation{Schema: "fixture", Name: "users", Tuples: tc.rows, Statistics: []pgdb.ColumnStatistics{{Column: "id", NDistinct: tc.ndv, NullFraction: tc.nulls}}}
			table := buildPostgreSQLTableSnapshots(nil, []*pgdb.Relation{r})[0]
			metric := table.Statistics.Columns[0].EstimatedDistinctValues
			if tc.available {
				if metric.Status != "AVAILABLE" || metric.Value == nil || *metric.Value != tc.want {
					t.Fatalf("metric=%+v want=%g", metric, tc.want)
				}
			} else if metric.Status != analysis.MetricUnavailable || metric.Value != nil {
				t.Fatalf("unknown value fabricated: %+v", metric)
			}
			if table.Statistics.DataBytes.Status != analysis.MetricUnavailable || table.Statistics.IndexBytes.Status != analysis.MetricUnavailable {
				t.Fatal("relpages is not observed bytes")
			}
			if _, err := json.Marshal(table); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, nulls := range []float64{-1, 1.1, math.NaN(), math.Inf(1)} {
		r := &pgdb.Relation{Schema: "fixture", Name: "users", Tuples: 1, Statistics: []pgdb.ColumnStatistics{{Column: "id", NullFraction: nulls}}}
		if metric := buildPostgreSQLTableSnapshots(nil, []*pgdb.Relation{r})[0].Statistics.Columns[0].NullFraction; metric.Status != analysis.MetricUnavailable || metric.Value != nil {
			t.Fatalf("invalid null fraction accepted: %+v", metric)
		}
	}
	for _, rows := range []float64{-1, math.NaN(), math.Inf(1)} {
		r := &pgdb.Relation{Schema: "fixture", Name: "users", Tuples: rows, Statistics: []pgdb.ColumnStatistics{{Column: "id", NDistinct: 4}}}
		statistics := buildPostgreSQLTableSnapshots(nil, []*pgdb.Relation{r})[0].Statistics
		if statistics.EstimatedRows.Status != analysis.MetricUnavailable || statistics.Columns[0].DistinctRatio.Status != analysis.MetricUnavailable {
			t.Fatalf("invalid row population produced usable ratio: %+v", statistics)
		}
	}
}

func TestTableSnapshotIsolationAndFingerprint(t *testing.T) {
	_, bound, relations := sharedMigrationCatalog(t, `SELECT a.id,b.id FROM fixture.users a JOIN fixture.users b ON a.id=b.id`)
	first := buildPostgreSQLTableSnapshots(bound, relations)
	encoded, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	relations[0].OID++
	relations[0].Statistics[0].MostCommonValues[0] = "different private sample"
	relations[0].Statistics[0].HistogramBounds[0] = "different private bound"
	for i := range bound.Relations {
		bound.Relations[i].OID++
	}
	second := buildPostgreSQLTableSnapshots(bound, relations)
	if !reflect.DeepEqual(first, second) {
		t.Fatal("private OID/sample changed public content identity")
	}
	second[0].Structure.Columns[0].Name = "mutated"
	*second[0].Structure.Indexes[0].Unique = false
	second[0].References[0].Location.StartOffset = -1
	*second[0].Statistics.Columns[0].EstimatedDistinctValues.Value = 999
	again, _ := json.Marshal(first)
	if string(encoded) != string(again) {
		t.Fatal("snapshot mutable state shared")
	}
	relations[0].Columns[0].Nullable = true
	third := buildPostgreSQLTableSnapshots(bound, relations)
	if first[0].Structure.SnapshotID == third[0].Structure.SnapshotID || first[0].Statistics.SnapshotID != third[0].Statistics.SnapshotID {
		t.Fatal("structure change did not affect only structure fingerprint")
	}
}
