package db

import (
	"context"
	"reflect"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	pgtestenv "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestenv"
)

func TestStatisticsResponsesUseProductionCollector(t *testing.T) {
	recorder := pgtestenv.NewRecordingDB(t)
	mock := recorder.Mock
	const oids = "{42}"
	mock.ExpectQuery(relationsSQL).WithArgs(oids).WillReturnRows(sqlmock.NewRows([]string{"oid", "namespace_oid", "schema", "name", "kind", "pages", "tuples", "all_visible", "subclasses"}).AddRow(42, 2200, "fixture", "users", "r", 1000, 100000, 0, false)).RowsWillBeClosed()
	mock.ExpectQuery(columnsSQL).WithArgs(oids).WillReturnRows(sqlmock.NewRows([]string{"relation_oid", "attnum", "name", "type_oid", "type_name", "typmod", "not_null", "collation_oid", "collation_name", "statistics_target", "identity", "generated", "default_expression", "sequence_backed"}).AddRow(42, 1, "id", 20, "int8", -1, true, 0, "", -1, "", "", "", false).AddRow(42, 2, "city", 25, "text", -1, false, 100, "default", -1, "", "", "", false)).RowsWillBeClosed()
	mock.ExpectQuery(indexesSQL).WithArgs(oids).WillReturnRows(sqlmock.NewRows([]string{"relation_oid", "index_oid", "name", "access_method", "unique", "primary", "valid", "ready", "live", "clustered", "nulls_not_distinct", "pages", "tuples", "key_columns", "include_columns", "directions", "null_ordering", "operator_classes", "collations", "expression", "predicate", "builtin_default", "collation_oids", "unique_immediate"}).AddRow(42, 99, "idx_id", "btree", false, false, true, true, true, false, false, 100, 100000, `["id"]`, `[]`, `["ASC"]`, `["NULLS LAST"]`, `["int8_ops"]`, `[""]`, "", "", `[true]`, `[0]`, false)).RowsWillBeClosed()
	mock.ExpectQuery(statisticsPrivilegesSQL).WithArgs(oids).WillReturnRows(sqlmock.NewRows([]string{"oid", "readable"}).AddRow(42, true)).RowsWillBeClosed()
	mock.ExpectQuery(statisticsMaintenanceSQL).WithArgs(oids).WillReturnRows(sqlmock.NewRows([]string{"oid", "last_analyze", "last_autoanalyze", "modified", "live", "target", "threshold", "auto", "child_changed"}).AddRow(42, nil, nil, 0, 100000, 100, 20050, true, false)).RowsWillBeClosed()
	mock.ExpectQuery(columnStatisticsSQL).WithArgs(oids).WillReturnRows(sqlmock.NewRows([]string{"schema", "table", "column", "inherited", "null_fraction", "average_width", "ndv", "mcv", "has_mcv", "freqs", "histogram", "has_histogram", "correlation", "has_correlation"}).AddRow("fixture", "users", "id", false, 0, 8, 2, `[1,2]`, true, `[0.5,0.5]`, `[]`, false, 0, false).AddRow("fixture", "users", "city", false, .01, 5, 2, `["North","South"]`, true, `[0.001,0.989]`, `[]`, false, 0, false)).RowsWillBeClosed()
	mock.ExpectQuery(extendedStatisticsSQL).WithArgs(oids).WillReturnRows(sqlmock.NewRows([]string{"oid", "name", "columns", "kinds", "definition", "ndv", "deps", "mcv", "freqs", "base_freqs"})).RowsWillBeClosed()
	mock.ExpectQuery(partitionsSQL).WithArgs(oids).WillReturnRows(sqlmock.NewRows([]string{"root_oid", "relation_oid", "schema", "name", "parent_oid", "strategy", "key_definition", "bound"})).RowsWillBeClosed()
	mock.ExpectQuery(publicationsSQL).WithArgs(oids).WillReturnRows(sqlmock.NewRows([]string{"oid", "identity", "publications"}).AddRow(42, "d", `[]`)).RowsWillBeClosed()
	relations, err := NewCollector(recorder.DB).Collect(context.Background(), []uint32{42}, MetadataStats)
	if err != nil || len(relations) != 1 {
		t.Fatalf("collector=%+v error=%v", relations, err)
	}
	r := relations[0]
	if r.Tuples != 100000 || len(r.Columns) != 2 || len(r.Indexes) != 1 || len(r.Statistics) != 2 {
		t.Fatalf("population/structure lost: %+v", r)
	}
	for _, column := range r.Statistics {
		if column.NDistinct != 2 {
			t.Fatalf("%s NDV=%g", column.Column, column.NDistinct)
		}
	}
	city := r.Statistics[1]
	if city.Column != "city" || city.NullFraction*r.Tuples != 1000 || !city.HasMostCommonValues || !reflect.DeepEqual(city.MostCommonValues, []string{"North", "South"}) || !reflect.DeepEqual(city.MostCommonFreqs, []float64{.001, .989}) || city.MostCommonFreqs[0] >= city.MostCommonFreqs[1] || city.HasHistogram {
		t.Fatalf("native distribution changed: %+v", city)
	}
	// A full low-NDV population belongs in native MCV evidence. PostgreSQL
	// correctly has no separate residual histogram when MCVs cover the domain.
	if err := recorder.Verify(); err != nil {
		t.Fatal(err)
	}
	if recorder.Calls() != 9 {
		t.Fatalf("collector requests=%d want=9 catalog-only queries", recorder.Calls())
	}
}
