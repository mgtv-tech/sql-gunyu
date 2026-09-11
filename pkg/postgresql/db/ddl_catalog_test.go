package db

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestCollectDDLCatalogEmptyRequestsDoNotQuery(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	catalog, err := CollectDDLCatalog(context.Background(), database, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if catalog == nil || len(catalog.Relations) != 0 || catalog.Relation(0) != nil {
		t.Fatalf("catalog=%#v", catalog)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCollectDDLCatalogDecodesConstraintsColumnsAndDependencies(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	oids := "{10}"
	mock.ExpectQuery(regexp.QuoteMeta(ddlRelationsSQL)).WithArgs(sqlmock.AnyArg()).WillReturnRows(
		sqlmock.NewRows([]string{"ordinal", "oid", "nspname", "relname", "relkind", "relpersistence", "reltuples"}).
			AddRow(0, 10, "public", "accounts", "r", "p", 1000.0),
	)
	mock.ExpectQuery(regexp.QuoteMeta(ddlColumnsSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{"attrelid", "attnum", "attname", "atttypid", "type_name", "atttypmod", "attnotnull", "dependent_objects", "dependencies"}).
			AddRow(10, 1, "email", 25, "text", -1, false, 1, `["view reports"]`),
	)
	mock.ExpectQuery(regexp.QuoteMeta(ddlConstraintsSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{"conrelid", "oid", "conname", "contype", "columns", "backing_index", "dependent_objects", "dependencies"}).
			AddRow(10, 99, "accounts_pkey", "p", `["id"]`, "accounts_pkey", 3, `["view reports"]`),
	)
	mock.ExpectQuery(regexp.QuoteMeta(ddlPartitionKeysSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{"partrelid", "keys"}),
	)
	mock.ExpectQuery(regexp.QuoteMeta(ddlRowSecurityPoliciesSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{"polrelid", "count"}),
	)
	mock.ExpectQuery(regexp.QuoteMeta(ddlRelationDependenciesSQL)).WithArgs(oids).WillReturnRows(
		sqlmock.NewRows([]string{"oid", "dependencies", "descriptions"}).AddRow(10, 2, `["view reports"]`),
	)
	catalog, err := CollectDDLCatalog(context.Background(), database, []DDLRelationRequest{{Ordinal: 0, Schema: "public", Name: "accounts"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	relation := catalog.Relation(0)
	if relation == nil || relation.OID != 10 || relation.Schema != "public" || relation.Name != "accounts" || relation.Kind != "r" || relation.DependentObjects != 2 {
		t.Fatalf("relation=%#v", relation)
	}
	if len(relation.Columns) != 1 || relation.Columns[0].Name != "email" || relation.Columns[0].NotNull || relation.Columns[0].DependentObjects != 1 {
		t.Fatalf("columns=%#v", relation.Columns)
	}
	if len(relation.Constraints) != 1 || relation.Constraints[0].Kind != "p" || relation.Constraints[0].Name != "accounts_pkey" {
		t.Fatalf("constraints=%#v", relation.Constraints)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCollectDDLCatalogMissingRelationLeavesOrdinalEmpty(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	mock.ExpectQuery(regexp.QuoteMeta(ddlRelationsSQL)).WithArgs(sqlmock.AnyArg()).WillReturnRows(
		sqlmock.NewRows([]string{"ordinal", "oid", "nspname", "relname", "relkind", "relpersistence", "reltuples"}),
	)
	catalog, err := CollectDDLCatalog(context.Background(), database, []DDLRelationRequest{{Ordinal: 4, Name: "missing"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if catalog.Relation(4) != nil || len(catalog.Relations) != 0 {
		t.Fatalf("catalog=%#v", catalog)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDDLCatalogSQLSelectsSearchPathBeforeRelkind(t *testing.T) {
	join := strings.Index(ddlRelationsSQL, "JOIN pg_catalog.pg_class")
	filter := strings.LastIndex(ddlRelationsSQL, "relkind IN")
	if join < 0 || filter < 0 || filter < join {
		t.Fatal("relkind must be applied after search_path priority, not in the join")
	}
	candidatesStart := strings.Index(ddlRelationsSQL, "candidates AS")
	candidatesEnd := strings.LastIndex(ddlRelationsSQL, "SELECT ordinal")
	if candidatesStart < 0 || candidatesEnd <= candidatesStart {
		t.Fatal("candidates CTE missing")
	}
	if strings.Contains(ddlRelationsSQL[candidatesStart:candidatesEnd], "relkind IN") {
		t.Fatal("filtering relkind before search_path ranking would skip a leading view and land on a later table")
	}
}

func TestDDLCatalogSQLDedupsDependencyDescriptions(t *testing.T) {
	for _, query := range []string{ddlColumnsSQL, ddlConstraintsSQL, ddlRelationDependenciesSQL} {
		if !strings.Contains(query, "SELECT DISTINCT d.classid, d.objid, d.objsubid") || !strings.Contains(query, "count(*) AS dependent_objects") || !strings.Contains(query, "FROM dependent_addresses") {
			t.Fatalf("dependency count/list must share DISTINCT classid/objid/objsubid addresses:\n%s", query)
		}
	}
}

func TestDDLCatalogSQLReadsConstraintBackingIndex(t *testing.T) {
	if !strings.Contains(ddlConstraintsSQL, "con.conindid") {
		t.Fatal("PRIMARY KEY backing index must come from conindid, not internal pg_depend rows")
	}
}

func TestCollectDDLCatalogResolvesQuotedTargetTypeAndBinaryCast(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	quoted := `"App"."Qty"`
	mock.ExpectQuery(regexp.QuoteMeta(ddlTargetTypesSQL)).WithArgs(sqlmock.AnyArg()).WillReturnRows(
		sqlmock.NewRows([]string{"type_name", "oid", "format_type"}).AddRow(quoted, 90001, quoted),
	)
	mock.ExpectQuery(regexp.QuoteMeta(ddlRelationsSQL)).WithArgs(sqlmock.AnyArg()).WillReturnRows(
		sqlmock.NewRows([]string{"ordinal", "oid", "nspname", "relname", "relkind", "relpersistence", "reltuples"}).
			AddRow(0, 10, "public", "accounts", "r", "p", 1000.0),
	)
	mock.ExpectQuery(regexp.QuoteMeta(ddlColumnsSQL)).WithArgs("{10}").WillReturnRows(
		sqlmock.NewRows([]string{"attrelid", "attnum", "attname", "atttypid", "type_name", "atttypmod", "attnotnull", "dependent_objects", "dependencies"}).
			AddRow(10, 2, "amount", 1700, "numeric", -1, true, 0, `[]`),
	)
	mock.ExpectQuery(regexp.QuoteMeta(ddlConstraintsSQL)).WithArgs("{10}").WillReturnRows(
		sqlmock.NewRows([]string{"conrelid", "oid", "conname", "contype", "columns", "backing_index", "dependent_objects", "dependencies"}).
			AddRow(10, 99, "accounts_pkey", "p", `["id"]`, "accounts_pkey", 1, `["index accounts_pkey"]`),
	)
	mock.ExpectQuery(regexp.QuoteMeta(ddlPartitionKeysSQL)).WithArgs("{10}").WillReturnRows(
		sqlmock.NewRows([]string{"partrelid", "keys"}),
	)
	mock.ExpectQuery(regexp.QuoteMeta(ddlRowSecurityPoliciesSQL)).WithArgs("{10}").WillReturnRows(
		sqlmock.NewRows([]string{"polrelid", "count"}),
	)
	mock.ExpectQuery(regexp.QuoteMeta(ddlRelationDependenciesSQL)).WithArgs("{10}").WillReturnRows(
		sqlmock.NewRows([]string{"oid", "dependencies", "descriptions"}).AddRow(10, 0, `[]`),
	)
	mock.ExpectQuery(regexp.QuoteMeta(ddlBinaryCastsSQL)).WithArgs("{1700}", "{90001}").WillReturnRows(
		sqlmock.NewRows([]string{"castsource", "casttarget"}).AddRow(1700, 90001),
	)
	catalog, err := CollectDDLCatalog(context.Background(), database, []DDLRelationRequest{{Ordinal: 0, Schema: "public", Name: "accounts"}}, []string{quoted})
	if err != nil {
		t.Fatal(err)
	}
	if catalog.TargetTypes[quoted].OID != 90001 {
		t.Fatalf("target types=%#v", catalog.TargetTypes)
	}
	if !catalog.BinaryCasts[[2]uint32{1700, 90001}] {
		t.Fatalf("binary casts=%#v", catalog.BinaryCasts)
	}
	pk := catalog.Relation(0).Constraints[0]
	if pk.BackingIndex != "accounts_pkey" || pk.Kind != "p" {
		t.Fatalf("pk=%#v", pk)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCollectDDLCatalogSortsTargetTypeRequests(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	payload, err := json.Marshal([]struct {
		Name string `json:"type_name"`
	}{{Name: `"App"."Qty"`}, {Name: "numeric"}})
	if err != nil {
		t.Fatal(err)
	}
	mock.ExpectQuery(regexp.QuoteMeta(ddlTargetTypesSQL)).WithArgs(string(payload)).WillReturnRows(
		sqlmock.NewRows([]string{"type_name", "oid", "format_type"}).
			AddRow(`"App"."Qty"`, 90001, `"App"."Qty"`).
			AddRow("numeric", 1700, "numeric"),
	)
	catalog, err := CollectDDLCatalog(context.Background(), database, nil, []string{"numeric", `"App"."Qty"`, "numeric"})
	if err != nil {
		t.Fatal(err)
	}
	if catalog.TargetTypes[`"App"."Qty"`].OID != 90001 || catalog.TargetTypes["numeric"].OID != 1700 {
		t.Fatalf("target types=%#v", catalog.TargetTypes)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCollectDDLCatalogFansOutSameOIDToMultipleOrdinals(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	mock.ExpectQuery(regexp.QuoteMeta(ddlRelationsSQL)).WithArgs(sqlmock.AnyArg()).WillReturnRows(
		sqlmock.NewRows([]string{"ordinal", "oid", "nspname", "relname", "relkind", "relpersistence", "reltuples"}).
			AddRow(0, 10, "public", "accounts", "r", "p", 1000.0).
			AddRow(1, 10, "public", "accounts", "r", "p", 1000.0),
	)
	mock.ExpectQuery(regexp.QuoteMeta(ddlColumnsSQL)).WithArgs("{10}").WillReturnRows(
		sqlmock.NewRows([]string{"attrelid", "attnum", "attname", "atttypid", "type_name", "atttypmod", "attnotnull", "dependent_objects", "dependencies"}).
			AddRow(10, 1, "email", 25, "text", -1, false, 1, `["view reports"]`),
	)
	mock.ExpectQuery(regexp.QuoteMeta(ddlConstraintsSQL)).WithArgs("{10}").WillReturnRows(
		sqlmock.NewRows([]string{"conrelid", "oid", "conname", "contype", "columns", "backing_index", "dependent_objects", "dependencies"}).
			AddRow(10, 99, "accounts_pkey", "p", `["id"]`, "accounts_pkey", 3, `["view reports"]`),
	)
	mock.ExpectQuery(regexp.QuoteMeta(ddlPartitionKeysSQL)).WithArgs("{10}").WillReturnRows(
		sqlmock.NewRows([]string{"partrelid", "keys"}),
	)
	mock.ExpectQuery(regexp.QuoteMeta(ddlRowSecurityPoliciesSQL)).WithArgs("{10}").WillReturnRows(
		sqlmock.NewRows([]string{"polrelid", "count"}),
	)
	mock.ExpectQuery(regexp.QuoteMeta(ddlRelationDependenciesSQL)).WithArgs("{10}").WillReturnRows(
		sqlmock.NewRows([]string{"oid", "dependencies", "descriptions"}).AddRow(10, 2, `["view reports"]`),
	)
	catalog, err := CollectDDLCatalog(context.Background(), database, []DDLRelationRequest{
		{Ordinal: 0, Schema: "public", Name: "accounts"},
		{Ordinal: 1, Schema: "public", Name: "accounts"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	first, second := catalog.Relation(0), catalog.Relation(1)
	if first == nil || second == nil || first == second {
		t.Fatalf("fan-out relations=%#v %#v", first, second)
	}
	if len(first.Columns) != 1 || len(second.Columns) != 1 || first.Columns[0].Name != "email" || second.Columns[0].Name != "email" {
		t.Fatalf("columns not copied to both ordinals first=%#v second=%#v", first.Columns, second.Columns)
	}
	if len(first.Constraints) != 1 || len(second.Constraints) != 1 || first.DependentObjects != 2 || second.DependentObjects != 2 {
		t.Fatalf("constraints/deps first=%#v second=%#v", first, second)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
