package db

import (
	"context"
	"errors"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func queryIndexIdentityRows(builtin, collations string) *sqlmock.Rows {
	return sqlmock.NewRows([]string{
		"relation_oid", "index_oid", "name", "access_method", "is_unique", "is_primary",
		"is_valid", "is_ready", "is_live", "is_clustered", "nulls_not_distinct", "pages", "tuples", "key_columns",
		"include_columns", "directions", "null_ordering", "operator_classes", "collations", "expression", "predicate",
		"builtin_default", "collation_oids", "unique_immediate",
	}).AddRow(42, 99, "orders_key", "btree", true, false, true, true, true, false, false, 7, 1000,
		`["status","tenant"]`, `[]`, `["ASC","ASC"]`, `["NULLS LAST","NULLS LAST"]`, `["text_ops","int4_ops"]`, `["same",""]`, "", "", builtin, collations, true)
}

func TestQueryIndexIdentityDecodeAndConservativeMissingEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, builtin, collations string
		wantBuiltin               []bool
		wantCollations            []uint32
		wantErr                   bool
	}{
		{"known identities", `[true,true]`, `[100,0]`, []bool{true, true}, []uint32{100, 0}, false},
		{"same named custom class", `[false,true]`, `[7777,0]`, []bool{false, true}, []uint32{7777, 0}, false},
		{"absent proof", `[]`, `[]`, []bool{}, []uint32{}, false},
		{"invalid boolean", `["true"]`, `[100]`, nil, nil, true},
		{"invalid oid", `[true]`, `[-1]`, nil, nil, true},
		{"overflow oid", `[true]`, `[4294967296]`, nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = database.Close() })
			mock.ExpectQuery(regexp.QuoteMeta(indexesSQL)).WithArgs("{42}").WillReturnRows(queryIndexIdentityRows(tc.builtin, tc.collations))
			relation := &Relation{OID: 42}
			err = NewCollector(database).collectIndexes(context.Background(), "{42}", map[uint32]*Relation{42: relation})
			if (err != nil) != tc.wantErr {
				t.Fatalf("error=%v wantErr=%v", err, tc.wantErr)
			}
			if !tc.wantErr {
				if len(relation.Indexes) != 1 || !relation.Indexes[0].UniqueImmediate || !reflect.DeepEqual(relation.Indexes[0].OperatorClassBuiltinDefault, tc.wantBuiltin) || !reflect.DeepEqual(relation.Indexes[0].CollationOIDs, tc.wantCollations) {
					t.Fatalf("identities=%#v", relation.Indexes)
				}
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestQueryIndexIdentityErrorAndCopyIsolation(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	cause := errors.New("catalog unavailable")
	mock.ExpectQuery(regexp.QuoteMeta(indexesSQL)).WithArgs("{42}").WillReturnError(cause)
	if err := NewCollector(database).collectIndexes(context.Background(), "{42}", nil); !errors.Is(err, cause) {
		t.Fatalf("cause lost: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	relation := &Relation{OID: 42, Indexes: []Index{{OperatorClassBuiltinDefault: []bool{true}, CollationOIDs: []uint32{100}}}}
	copyOfRelation := cloneRelation(relation)
	copyOfRelation.Indexes[0].OperatorClassBuiltinDefault[0] = false
	copyOfRelation.Indexes[0].CollationOIDs[0] = 7777
	if !relation.Indexes[0].OperatorClassBuiltinDefault[0] || relation.Indexes[0].CollationOIDs[0] != 100 {
		t.Fatal("index identity arrays alias original snapshot")
	}
}

func TestQueryIndexIdentityInheritanceCatalogEvidence(t *testing.T) {
	for _, hasSubclasses := range []bool{false, true} {
		database, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.Close() })
		mock.ExpectQuery(regexp.QuoteMeta(relationsSQL)).WithArgs("{42}").WillReturnRows(
			sqlmock.NewRows([]string{"oid", "namespace_oid", "schema", "name", "kind", "pages", "tuples", "all_visible", "has_subclasses"}).
				AddRow(42, 2200, "public", "orders", "r", 20, 1000, 15, hasSubclasses),
		)
		relations, _, err := NewCollector(database).collectRelations(context.Background(), "{42}")
		if err != nil || relations[42] == nil || relations[42].HasSubclasses != hasSubclasses {
			t.Fatalf("inheritance evidence: relations=%#v error=%v", relations, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestQueryIndexIdentitySQLUsesCatalogIdentityInExistingQuery(t *testing.T) {
	for _, required := range []string{"opc.opcnamespace = 11", "opc.opcdefault", "opc.opcmethod = idx.relam", "opc.opcintype = a.atttypid", "unnest(i.indcollation)", "i.indimmediate"} {
		if !strings.Contains(indexesSQL, required) {
			t.Fatalf("index proof missing %q", required)
		}
	}
}
