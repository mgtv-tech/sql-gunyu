package db

import (
	"context"
	"reflect"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestResolveRelationOIDsBatchesExplicitAndSearchPathNames(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	requests := []RelationRequest{
		{Position: 20, Schema: "", Name: "events"},
		{Position: 4, Schema: "public", Name: "accounts"},
	}
	argument := `[{"position":4,"schema_name":"public","relation_name":"accounts"},{"position":20,"schema_name":"","relation_name":"events"}]`
	mock.ExpectQuery(regexp.QuoteMeta(resolveRelationsSQL)).WithArgs(argument).WillReturnRows(
		sqlmock.NewRows([]string{"position", "oid", "namespace_oid", "schema", "name"}).
			AddRow(4, 10, 2200, "public", "accounts").
			AddRow(20, 12, 16384, "audit", "events"),
	)

	got, err := ResolveRelationOIDs(context.Background(), database, requests)
	if err != nil {
		t.Fatalf("ResolveRelationOIDs: %v", err)
	}
	want := []ResolvedRelation{
		{Position: 4, OID: 10, NamespaceOID: 2200, Schema: "public", Name: "accounts"},
		{Position: 20, OID: 12, NamespaceOID: 16384, Schema: "audit", Name: "events"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resolved relations\nwant: %#v\ngot:  %#v", want, got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
