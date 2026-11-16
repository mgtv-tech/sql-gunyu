package db

import (
	"context"
	"errors"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestCollectorDecodesOfflineCatalogRows(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	oids := "{42}"

	mock.ExpectQuery(regexp.QuoteMeta(relationsSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{"oid", "namespace_oid", "schema", "name", "kind", "pages", "tuples", "all_visible", "has_subclasses"}).
			AddRow(42, 2200, "public", "orders", "r", 20, 1000, 15, false),
	)
	mock.ExpectQuery(regexp.QuoteMeta(columnsSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{"relation_oid", "attnum", "name", "type_oid", "type_name", "typmod", "not_null", "collation_oid", "collation_name", "statistics_target", "identity", "generated", "default_expression", "sequence_backed"}).
			AddRow(42, 1, "id", 23, "int4", -1, true, 0, "", -1, "d", "", "", true).
			AddRow(42, 2, "status", 25, "text", -1, false, 100, "default", 250, "", "", "'new'::text", false).
			AddRow(42, 3, "inherited_status", 25, "text", -1, false, 100, "default", nil, "", "", "", false),
	)
	mock.ExpectQuery(regexp.QuoteMeta(indexesSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{
			"relation_oid", "index_oid", "name", "access_method", "is_unique", "is_primary",
			"is_valid", "is_ready", "is_live", "is_clustered", "nulls_not_distinct", "pages", "tuples", "key_columns",
			"include_columns", "directions", "null_ordering", "operator_classes", "collations", "expression", "predicate", "builtin_default", "collation_oids", "unique_immediate",
		}).AddRow(42, 99, "orders_status_idx", "btree", false, false, true, true, true, false, false, 7, 1000,
			`["status"]`, `["id"]`, `["ASC"]`, `["NULLS LAST"]`, `["text_ops"]`, `["default"]`, "", "", `[true]`, `[100]`, true),
	)
	mock.ExpectQuery(regexp.QuoteMeta(statisticsPrivilegesSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{"relation_oid", "can_read_statistics"}).AddRow(42, true),
	)
	analyzedAt := time.Date(2026, 7, 25, 12, 0, 0, 0, time.UTC)
	mock.ExpectQuery(regexp.QuoteMeta(statisticsMaintenanceSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{
			"relation_oid", "last_analyze", "last_autoanalyze", "n_mod_since_analyze", "n_live_tup",
			"default_statistics_target", "analyze_threshold", "auto_analyze_enabled", "child_statistics_changed",
		}).AddRow(42, analyzedAt, nil, 25, 1000, 100, 250, true, false),
	)
	mock.ExpectQuery(regexp.QuoteMeta(columnStatisticsSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{"schema", "table", "column", "inherited", "null_fraction", "average_width", "n_distinct", "mcv", "has_mcv", "mcv_frequencies", "histogram", "has_histogram", "correlation", "has_correlation"}).
			AddRow("public", "orders", "id", false, 0.0, 4, -1.0, `[1,2]`, true, `[0.01,0.01]`, `[1,500,1000]`, true, 1.0, true).
			AddRow("public", "orders", "status", false, 0.1, 8, 4.0, `["new","paid"]`, true, `[0.6,0.3]`, `[]`, false, 0.0, false),
	)
	mock.ExpectQuery(regexp.QuoteMeta(extendedStatisticsSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{"relation_oid", "name", "columns", "kinds", "definition", "n_distinct", "dependencies", "mcv", "mcv_frequencies", "mcv_base_frequencies"}).
			AddRow(42, "orders_status_id_stats", `["status","id"]`, `["d","f","m"]`, "status, id", `{"1, 2": 900}`, `{"1 => 2": 0.95}`, `[["paid",1]]`, `[0.3]`, `[0.1]`),
	)
	mock.ExpectQuery(regexp.QuoteMeta(partitionsSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{"root_oid", "relation_oid", "schema", "name", "parent_oid", "strategy", "key_definition", "bound"}).
			AddRow(42, 42, "public", "orders", 41, "r", "created_at", "FOR VALUES FROM ('2026-01-01') TO ('2027-01-01')").
			AddRow(42, 43, "public", "orders_2026_01", 42, "", "", "FOR VALUES FROM ('2026-01-01') TO ('2026-02-01')"),
	)
	mock.ExpectQuery(regexp.QuoteMeta(publicationsSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{"oid", "relreplident", "publications"}).AddRow(42, "d", `[]`),
	)

	collector := NewCollector(database)
	got, err := collector.Collect(context.Background(), []uint32{42}, MetadataStats)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("relations=%#v", got)
	}
	relation := got[0]
	if relation.OID != 42 || relation.Pages != 20 || relation.Tuples != 1000 || relation.AllVisiblePages != 15 {
		t.Fatalf("relation=%#v", relation)
	}
	if len(relation.Columns) != 3 || relation.Columns[1].Nullable != true || relation.Columns[1].StatisticsTarget != 250 || relation.Columns[2].StatisticsTarget != -1 || relation.Columns[0].Identity != "d" || !relation.Columns[0].SequenceBacked || relation.Columns[1].DefaultExpression != "'new'::text" {
		t.Fatalf("columns=%#v", relation.Columns)
	}
	if relation.Columns[0].Nullable || !relation.Columns[2].Nullable {
		t.Fatal("attnotnull must decode independently of statistics and defaults")
	}
	if relation.StatisticsMaintenance.LastAnalyze != analyzedAt || relation.StatisticsMaintenance.ModificationsSinceAnalyze != 25 || relation.StatisticsMaintenance.AnalyzeThreshold != 250 {
		t.Fatalf("statistics maintenance=%#v", relation.StatisticsMaintenance)
	}
	if len(relation.Indexes) != 1 || relation.Indexes[0].Pages != 7 || relation.Indexes[0].Tuples != 1000 ||
		!reflect.DeepEqual(relation.Indexes[0].IncludeColumns, []string{"id"}) || relation.Indexes[0].Directions[0] != "ASC" ||
		!reflect.DeepEqual(relation.Indexes[0].OperatorClassBuiltinDefault, []bool{true}) || !reflect.DeepEqual(relation.Indexes[0].CollationOIDs, []uint32{100}) {
		t.Fatalf("indexes=%#v", relation.Indexes)
	}
	if len(relation.Statistics) != 2 || relation.Statistics[1].NDistinct != 4 || relation.Statistics[1].NullFraction != 0.1 {
		t.Fatalf("statistics=%#v", relation.Statistics)
	}
	if !reflect.DeepEqual(relation.Statistics[0].MostCommonValues, []string{"1", "2"}) ||
		!reflect.DeepEqual(relation.Statistics[0].HistogramBounds, []string{"1", "500", "1000"}) {
		t.Fatalf("numeric statistics were not retained as text: %#v", relation.Statistics[0])
	}
	if len(relation.ExtendedStatistics) != 1 || len(relation.Partitions) != 1 || len(relation.PartitionInventory) != 2 || relation.Partitions[0].RelationOID != 42 || relation.Partitions[0].Name != "orders" || relation.PartitionInventory[1].ParentOID != 42 {
		t.Fatalf("extended/partitions missing: %#v", relation)
	}
	extended := relation.ExtendedStatistics[0]
	if !reflect.DeepEqual(extended.Columns, []string{"status", "id"}) || extended.NDistinct == "" || extended.Dependencies == "" || !reflect.DeepEqual(extended.MostCommonFrequencies, []float64{0.3}) || !reflect.DeepEqual(extended.MostCommonBaseFrequencies, []float64{0.1}) {
		t.Fatalf("extended statistics data missing: %#v", extended)
	}
	if !relation.Statistics[0].HasMostCommonValues || !relation.Statistics[0].HasHistogram || relation.Statistics[1].HasHistogram || relation.Statistics[1].HasCorrelation {
		t.Fatalf("statistics presence flags missing: %#v", relation.Statistics)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCollectorReturnsTypedErrorWhenStatisticsAreNotVisible(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	oids := "{42}"
	mock.ExpectQuery(regexp.QuoteMeta(relationsSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{"oid", "namespace_oid", "schema", "name", "kind", "pages", "tuples", "all_visible", "has_subclasses"}).
			AddRow(42, 2200, "private", "orders", "r", 20, 1000, 15, false),
	)
	mock.ExpectQuery(regexp.QuoteMeta(columnsSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{"relation_oid", "attnum", "name", "type_oid", "type_name", "typmod", "not_null", "collation_oid", "collation_name", "statistics_target", "identity", "generated", "default_expression", "sequence_backed"}),
	)
	mock.ExpectQuery(regexp.QuoteMeta(indexesSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{"relation_oid", "index_oid", "name", "access_method", "is_unique", "is_primary", "is_valid", "is_ready", "is_live", "is_clustered", "nulls_not_distinct", "pages", "tuples", "key_columns", "include_columns", "directions", "null_ordering", "operator_classes", "collations", "expression", "predicate", "builtin_default", "collation_oids", "unique_immediate"}),
	)
	mock.ExpectQuery(regexp.QuoteMeta(statisticsPrivilegesSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{"relation_oid", "can_read_statistics"}).AddRow(42, false),
	)

	_, err = NewCollector(database).Collect(context.Background(), []uint32{42}, MetadataStats)
	var permissionErr *StatisticsPermissionError
	if !errors.As(err, &permissionErr) || permissionErr.Schema != "private" || permissionErr.Relation != "orders" {
		t.Fatalf("permission error=%#v", err)
	}
	var partial interface{ BaseRelations() []*Relation }
	if !errors.As(err, &partial) {
		t.Fatal("statistics denial discarded completed structure")
	}
	base := partial.BaseRelations()
	if len(base) != 1 || base[0].OID != 42 || base[0].Schema != "private" || len(base[0].Statistics) != 0 {
		t.Fatalf("partial=%+v", base)
	}
	base[0].Name = "mutated"
	if partial.BaseRelations()[0].Name != "orders" {
		t.Fatal("partial evidence aliases mutable caller")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeStatisticTextValues(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    []string
		wantErr bool
	}{
		{name: "empty", raw: `[]`, want: []string{}},
		{name: "typed values", raw: `["open",42,true,null,[1,2],{"k":"v"}]`, want: []string{"open", "42", "true", "null", "[1,2]", `{"k":"v"}`}},
		{name: "escaped text", raw: `["a\"b"]`, want: []string{`a"b`}},
		{name: "invalid root", raw: `{}`, wantErr: true},
		{name: "invalid JSON", raw: `[`, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := decodeStatisticTextValues(test.raw)
			if (err != nil) != test.wantErr {
				t.Fatalf("error=%v wantErr=%v", err, test.wantErr)
			}
			if !test.wantErr && !reflect.DeepEqual(got, test.want) {
				t.Fatalf("values=%#v want=%#v", got, test.want)
			}
		})
	}
}

func TestCollectorBaseLevelDoesNotReadStatisticsOrUserData(t *testing.T) {
	allSQL := []string{relationsSQL, columnsSQL, indexesSQL, statisticsPrivilegesSQL, statisticsMaintenanceSQL, columnStatisticsSQL, extendedStatisticsSQL, partitionsSQL}
	for _, query := range allSQL {
		lower := strings.ToLower(query)
		if strings.Contains(lower, "tablesample") || strings.Contains(lower, "explain") {
			t.Fatalf("collector query reads user data or explains: %s", query)
		}
	}
	if strings.Contains(strings.ToLower(relationsSQL), "information_schema") {
		t.Fatal("PostgreSQL collector should use pg_catalog")
	}
}
