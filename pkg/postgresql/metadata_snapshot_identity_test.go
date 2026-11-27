package postgresql

import (
	"reflect"
	"testing"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
)

func TestMetadataNamesPrimaryAndIdentity(t *testing.T) {
	relation := &pgdb.Relation{OID: 42, Schema: "fixture", Name: "users", Columns: []pgdb.Column{
		{AttributeNumber: 1, Name: "ID", TypeOID: 20, TypeName: "int8", Identity: "d"},
		{AttributeNumber: 2, Name: "UserName", TypeOID: 25, TypeName: "text", Nullable: true},
	}, Indexes: []pgdb.Index{{Name: "users_pkey", AccessMethod: "btree", Primary: true, Unique: true, KeyColumns: []string{"ID"}}}}
	tables := buildPostgreSQLTableSnapshots(nil, []*pgdb.Relation{relation})
	if len(tables) != 1 || len(tables[0].Structure.Columns) != 2 || len(tables[0].Structure.Indexes) != 1 {
		t.Fatalf("metadata missing: %+v", tables)
	}
	columns, index := tables[0].Structure.Columns, tables[0].Structure.Indexes[0]
	if !reflect.DeepEqual([]string{columns[0].Name, columns[1].Name}, []string{"ID", "UserName"}) || columns[0].Identity == nil || !*columns[0].Identity || columns[1].Identity == nil || *columns[1].Identity || index.Primary == nil || !*index.Primary || index.Keys[0].Column != "ID" {
		t.Fatalf("names/primary/identity changed: %+v %+v", columns, index)
	}
	// PostgreSQL quoted mixed-case names have no lowercase alias. The source's
	// GetColumnNamesL convenience is adapted to preserving exact SQL identity.
	columns[0].Name = "mutated"
	index.Keys[0].Column = "mutated"
	again := buildPostgreSQLTableSnapshots(nil, []*pgdb.Relation{relation})
	if again[0].Structure.Columns[0].Name != "ID" || again[0].Structure.Indexes[0].Keys[0].Column != "ID" {
		t.Fatal("observation mutated source metadata")
	}
}
