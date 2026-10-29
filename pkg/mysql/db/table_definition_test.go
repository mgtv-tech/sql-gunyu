package db

import (
	"context"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestCollectCreateTableDefinitionStoresServerDDL(t *testing.T) {
	gormDB, mock := newMockDB(t)
	query := "SHOW CREATE TABLE `app`.`orders`"
	mock.ExpectQuery(regexp.QuoteMeta(query)).
		WillReturnRows(sqlmock.NewRows([]string{"Table", "Create Table"}).
			AddRow("orders", "CREATE TABLE `orders` (`id` bigint NOT NULL)"))
	info := &TableInfo{}

	collectCreateTableDefinition(context.Background(), gormDB, "app", "orders", info)

	if info.CreateTableSQL == "" || info.CreateTableError != "" {
		t.Fatalf("definition = %q error = %q", info.CreateTableSQL, info.CreateTableError)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("SHOW CREATE TABLE expectation: %v", err)
	}
}

func TestCloneTableInfoPreservesCreateTableDefinition(t *testing.T) {
	source := &TableInfo{
		Meta:             &TableMeta{Schema: "app", Name: "orders"},
		CreateTableSQL:   "CREATE TABLE `orders` (`id` bigint NOT NULL)",
		CreateTableError: "",
	}

	cloned := cloneTableInfo(source)
	if cloned == nil || cloned.CreateTableSQL != source.CreateTableSQL || cloned.CreateTableError != source.CreateTableError {
		t.Fatalf("cloned definition = %#v, want %#v", cloned, source)
	}
}
