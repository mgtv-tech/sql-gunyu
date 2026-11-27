package db

import (
	"context"
	"reflect"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	pgtestenv "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestenv"
)

// PostgreSQL identifies types by OID and typmod, not by stripping MySQL display
// widths or UNSIGNED from strings. Exercise the production catalog decoder.
func TestNativeColumnTypeIdentity(t *testing.T) {
	want := []Column{
		{Name: "small", TypeOID: 21, TypeName: "int2", TypeModifier: -1},
		{Name: "id", TypeOID: 23, TypeName: "int4", TypeModifier: -1},
		{Name: "large", TypeOID: 20, TypeName: "int8", TypeModifier: -1},
		{Name: "single", TypeOID: 700, TypeName: "float4", TypeModifier: -1},
		{Name: "double", TypeOID: 701, TypeName: "float8", TypeModifier: -1},
		{Name: "decimal", TypeOID: 1700, TypeName: "numeric", TypeModifier: (10 << 16) + 2 + 4},
		{Name: "varying", TypeOID: 1043, TypeName: "varchar", TypeModifier: 255 + 4},
		{Name: "fixed", TypeOID: 1042, TypeName: "bpchar", TypeModifier: 10 + 4},
		{Name: "text", TypeOID: 25, TypeName: "text", TypeModifier: -1},
		{Name: "time", TypeOID: 1114, TypeName: "timestamp", TypeModifier: -1},
		{Name: "bytes", TypeOID: 17, TypeName: "bytea", TypeModifier: -1},
		{Name: "document", TypeOID: 3802, TypeName: "jsonb", TypeModifier: -1},
		{Name: "enum", TypeOID: 70001, TypeName: "fixture_state", TypeModifier: -1},
		{Name: "unknown_width", TypeOID: 1043, TypeName: "varchar", TypeModifier: -1},
	}
	recorder := pgtestenv.NewRecordingDB(t)
	database, mock := recorder.DB, recorder.Mock
	rows := sqlmock.NewRows([]string{"relation_oid", "attnum", "name", "type_oid", "type_name", "typmod", "not_null", "collation_oid", "collation_name", "statistics_target", "identity", "generated", "default_expression", "sequence_backed"})
	for i := range want {
		want[i].AttributeNumber = int16(i + 1)
		want[i].Nullable = true
		want[i].StatisticsTarget = -1
		c := want[i]
		rows.AddRow(42, c.AttributeNumber, c.Name, c.TypeOID, c.TypeName, c.TypeModifier, false, 0, "", nil, "", "", "", false)
	}
	mock.ExpectQuery(columnsSQL).WithArgs("{42}").WillReturnRows(rows).RowsWillBeClosed()
	relations := map[uint32]*Relation{42: {OID: 42, Schema: "fixture", Name: "types"}}
	if err := NewCollector(database).collectColumns(context.Background(), "{42}", relations); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(relations[42].Columns, want) {
		t.Fatalf("native type identity changed: %+v", relations[42].Columns)
	}
	if err := recorder.Verify(); err != nil {
		t.Fatal(err)
	}
	if recorder.Calls() != 1 {
		t.Fatal("column lookup exceeded its request budget")
	}
}

func TestCatalogIndexNameDoesNotInventFlags(t *testing.T) {
	for _, withIndex := range []bool{false, true} {
		name := "base"
		if withIndex {
			name = "named_primary_without_flags"
		}
		t.Run(name, func(t *testing.T) {
			recorder := pgtestenv.NewRecordingDB(t)
			rows := sqlmock.NewRows([]string{"relation_oid", "index_oid", "name", "access_method", "unique", "primary", "valid", "ready", "live", "clustered", "nulls_not_distinct", "pages", "tuples", "key_columns", "include_columns", "directions", "null_ordering", "operator_classes", "collations", "expression", "predicate", "builtin_default", "collation_oids", "unique_immediate"})
			if withIndex {
				rows.AddRow(42, 99, "PRIMARY", "btree", false, false, true, true, true, false, false, 4, 1000, `["id"]`, `[]`, `["ASC"]`, `["NULLS LAST"]`, `["int8_ops"]`, `[""]`, "", "", `[true]`, `[0]`, false)
			}
			recorder.Mock.ExpectQuery(indexesSQL).WithArgs("{42}").WillReturnRows(rows).RowsWillBeClosed()
			relations := map[uint32]*Relation{42: {OID: 42, Schema: "fixture", Name: "orders"}}
			if err := NewCollector(recorder.DB).collectIndexes(context.Background(), "{42}", relations); err != nil {
				t.Fatal(err)
			}
			want := 0
			if withIndex {
				want = 1
			}
			if len(relations[42].Indexes) != want {
				t.Fatal("variant index count changed")
			}
			if withIndex {
				index := relations[42].Indexes[0]
				if index.Name != "PRIMARY" || index.Primary || index.Unique || index.UniqueImmediate || !reflect.DeepEqual(index.KeyColumns, []string{"id"}) {
					t.Fatalf("name invented primary/unique metadata: %+v", index)
				}
			}
			if err := recorder.Verify(); err != nil {
				t.Fatal(err)
			}
			if recorder.Calls() != 1 {
				t.Fatal("index lookup exceeded request budget")
			}
		})
	}
}
