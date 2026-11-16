package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

// The PostgreSQL equivalent of SHOW CREATE identifier quoting is a fixed
// catalog query with bound names. No identifier is interpolated into SQL.
func TestCatalogIdentifierBinding(t *testing.T) {
	for _, tc := range []struct{ schema, name string }{
		{"select", "order"}, {`we"ird`, `ta"ble`}, {`db"; DROP SCHEMA public; --`, `users"; GRANT ALL ON DATABASE x TO y; --`}, {"MixedCase", "mixedcase"},
	} {
		t.Run(tc.schema+"/"+tc.name, func(t *testing.T) {
			database, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close()
			requests := []RelationRequest{{Position: 4, Schema: tc.schema, Name: tc.name}}
			payload, err := json.Marshal(requests)
			if err != nil {
				t.Fatal(err)
			}
			mock.ExpectQuery(resolveRelationsSQL).WithArgs(string(payload)).WillReturnRows(sqlmock.NewRows([]string{"position", "oid", "namespace_oid", "schema", "name"}).AddRow(4, 42, 2200, tc.schema, tc.name)).RowsWillBeClosed()
			got, err := ResolveRelationOIDs(context.Background(), database, requests)
			if err != nil || !reflect.DeepEqual(got, []ResolvedRelation{{Position: 4, OID: 42, NamespaceOID: 2200, Schema: tc.schema, Name: tc.name}}) {
				t.Fatalf("resolved=%+v error=%v", got, err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPlanningFailureDoesNotLogPrivateDetails(t *testing.T) {
	database, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	cause := errors.New("synthetic private role and host detail")
	mock.ExpectQuery(planningContextSQL).WillReturnError(cause)
	got, err := CapturePlanningContext(context.Background(), database)
	if !errors.Is(err, cause) || !reflect.DeepEqual(got, PlanningContext{}) {
		t.Fatalf("partial/fabricated planning context=%+v error=%v", got, err)
	}
	if logs.Len() != 0 {
		t.Fatal("read-only version lookup logged driver details")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCatalogResolverFaultBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rows  *sqlmock.Rows
		cause error
	}{
		{"missing", sqlmock.NewRows([]string{"position", "oid", "namespace_oid", "schema", "name"}), nil},
		{"scan", sqlmock.NewRows([]string{"position", "oid", "namespace_oid", "schema", "name"}).AddRow(1, "invalid", 1, "public", "orders"), nil},
		{"iteration", sqlmock.NewRows([]string{"position", "oid", "namespace_oid", "schema", "name"}).AddRow(1, 42, 1, "public", "orders").RowError(0, context.Canceled), nil},
		{"deadline", nil, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close()
			expectation := mock.ExpectQuery(resolveRelationsSQL)
			if tc.rows != nil {
				expectation.WillReturnRows(tc.rows).RowsWillBeClosed()
			} else {
				expectation.WillReturnError(tc.cause)
			}
			got, err := ResolveRelationOIDs(context.Background(), database, []RelationRequest{{Position: 1, Name: "orders"}})
			if err == nil || got != nil {
				t.Fatalf("incomplete catalog became evidence: %+v %v", got, err)
			}
			if tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Fatal("lost failure cause")
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBaseMetadataPreservesStructuralFacts(t *testing.T) {
	database, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	mock.ExpectQuery(relationsSQL).WithArgs("{42}").WillReturnRows(sqlmock.NewRows([]string{"oid", "namespace_oid", "schema", "name", "kind", "pages", "tuples", "all_visible", "subclasses"}).AddRow(42, 2200, "public", "orders", "r", 20, 1000, 0, false)).RowsWillBeClosed()
	mock.ExpectQuery(columnsSQL).WithArgs("{42}").WillReturnRows(sqlmock.NewRows([]string{"relation_oid", "attnum", "name", "type_oid", "type_name", "typmod", "not_null", "collation_oid", "collation_name", "statistics_target", "identity", "generated", "default_expression", "sequence_backed"}).AddRow(42, 1, "id", 20, "int8", -1, true, 0, "", nil, "d", "", "", true).AddRow(42, 2, "city", 25, "text", -1, false, 100, "default", nil, "", "s", "lower('UNKNOWN'::text)", false)).RowsWillBeClosed()
	mock.ExpectQuery(indexesSQL).WithArgs("{42}").WillReturnRows(sqlmock.NewRows([]string{"relation_oid", "index_oid", "name", "access_method", "unique", "primary", "valid", "ready", "live", "clustered", "nulls_not_distinct", "pages", "tuples", "key_columns", "include_columns", "directions", "null_ordering", "operator_classes", "collations", "expression", "predicate", "builtin_default", "collation_oids", "unique_immediate"}).AddRow(42, 99, "orders_pkey", "btree", true, true, true, true, true, false, false, 4, 1000, `["id"]`, `["city"]`, `["ASC"]`, `["NULLS LAST"]`, `["int8_ops"]`, `[""]`, "", "", `[true]`, `[0]`, true)).RowsWillBeClosed()
	mock.ExpectQuery(partitionsSQL).WithArgs("{42}").WillReturnRows(sqlmock.NewRows([]string{"root_oid", "relation_oid", "schema", "name", "parent_oid", "strategy", "key_definition", "bound"})).RowsWillBeClosed()
	mock.ExpectQuery(publicationsSQL).WithArgs("{42}").WillReturnRows(sqlmock.NewRows([]string{"oid", "replica_identity", "publications"}).AddRow(42, "d", `[]`)).RowsWillBeClosed()
	relations, err := NewCollector(database).Collect(context.Background(), []uint32{42}, MetadataBase)
	if err != nil || len(relations) != 1 {
		t.Fatalf("metadata=%+v error=%v", relations, err)
	}
	relation := relations[0]
	if relation.Schema != "public" || relation.Name != "orders" || relation.Pages != 20 || relation.Tuples != 1000 || len(relation.Statistics) != 0 || len(relation.ExtendedStatistics) != 0 || len(relation.Columns) != 2 || len(relation.Indexes) != 1 {
		t.Fatalf("base=%+v", relation)
	}
	id, city := relation.Columns[0], relation.Columns[1]
	if id.Name != "id" || id.AttributeNumber != 1 || id.TypeOID != 20 || id.TypeName != "int8" || id.Nullable || id.Identity != "d" || !id.SequenceBacked || id.StatisticsTarget != -1 || city.Name != "city" || city.AttributeNumber != 2 || city.TypeOID != 25 || city.TypeName != "text" || !city.Nullable || city.Generated != "s" || city.DefaultExpression != "lower('UNKNOWN'::text)" {
		t.Fatalf("columns=%+v", relation.Columns)
	}
	index := relation.Indexes[0]
	if !index.Primary || !index.Unique || !index.UniqueImmediate || !index.Valid || !index.Ready || !index.Live || !reflect.DeepEqual(index.KeyColumns, []string{"id"}) || !reflect.DeepEqual(index.IncludeColumns, []string{"city"}) {
		t.Fatalf("index lost metadata without stats=%+v", index)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCacheCaseSensitiveRelationIsolation(t *testing.T) {
	cache := NewMetadataCache()
	upper := MetadataCacheKey{RelationOID: 42, Level: MetadataBase}
	lower := upper
	lower.RelationOID = 43
	cache.Put(upper, &Relation{OID: 42, Schema: "public", Name: "Orders", Columns: []Column{{Name: "Upper"}}})
	cache.Put(lower, &Relation{OID: 43, Schema: "public", Name: "orders", Columns: []Column{{Name: "lower"}}})
	for _, tc := range []struct {
		key          MetadataCacheKey
		name, column string
	}{{upper, "Orders", "Upper"}, {lower, "orders", "lower"}} {
		got, ok := cache.Get(tc.key)
		if !ok || got.Name != tc.name || got.Columns[0].Name != tc.column {
			t.Fatalf("case-distinct relation collision: %+v", got)
		}
	}
	cache.InvalidateName("public", "Orders")
	if _, ok := cache.Get(upper); ok {
		t.Fatal("upper-case name not invalidated")
	}
	if got, ok := cache.Get(lower); !ok || got.Name != "orders" {
		t.Fatal("case-distinct lower name invalidated")
	}
}
