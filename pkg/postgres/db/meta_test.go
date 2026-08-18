package db

import (
	"context"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestGetSchemaMeta(t *testing.T) {
	conn, mock, cleanup := newMockPostgresDB(t)
	defer cleanup()

	mock.ExpectQuery(regexp.QuoteMeta("FROM pg_namespace")).
		WithArgs("public").
		WillReturnRows(sqlmock.NewRows([]string{"name"}).AddRow("public"))

	meta, err := GetSchemaMeta(context.Background(), conn, "")
	if err != nil {
		t.Fatalf("GetSchemaMeta() error = %v", err)
	}
	if meta.Name != "public" {
		t.Fatalf("unexpected schema meta: %#v", meta)
	}
	assertExpectations(t, mock)
}

func TestGetTableColumnMeta(t *testing.T) {
	conn, mock, cleanup := newMockPostgresDB(t)
	defer cleanup()

	expectColumnRows(mock)

	columns, err := GetTableColumnMeta(context.Background(), conn, "public", "users")
	if err != nil {
		t.Fatalf("GetTableColumnMeta() error = %v", err)
	}
	if len(columns) != 2 {
		t.Fatalf("expected two columns, got %#v", columns)
	}
	if columns[0].Name != "id" || !columns[0].PrimaryKey || columns[0].Nullable {
		t.Fatalf("unexpected id column: %#v", columns[0])
	}
	if columns[1].Name != "city" || !columns[1].Unique || columns[1].DataType != "text" {
		t.Fatalf("unexpected city column: %#v", columns[1])
	}
	assertExpectations(t, mock)
}

func TestGetIndexMetaGroupsColumns(t *testing.T) {
	conn, mock, cleanup := newMockPostgresDB(t)
	defer cleanup()

	expectIndexRows(mock)

	indexes, err := GetIndexMeta(context.Background(), conn, "public", "users")
	if err != nil {
		t.Fatalf("GetIndexMeta() error = %v", err)
	}
	if len(indexes) != 2 {
		t.Fatalf("expected two indexes, got %#v", indexes)
	}
	if indexes[0].Name != "idx_users_city_status" || indexes[0].IndexType != "btree" || len(indexes[0].Columns) != 2 {
		t.Fatalf("unexpected composite index: %#v", indexes[0])
	}
	if indexes[1].Name != "users_pkey" || !indexes[1].Primary || indexes[1].Columns[0].Name != "id" {
		t.Fatalf("unexpected primary index: %#v", indexes[1])
	}
	assertExpectations(t, mock)
}

func TestCollectTableInfoWithStats(t *testing.T) {
	conn, mock, cleanup := newMockPostgresDB(t)
	defer cleanup()

	expectTableRow(mock)
	expectColumnRows(mock)
	expectIndexRows(mock)
	expectStatsRows(mock)

	info, err := CollectTableInfoWithStats(context.Background(), conn, "public", "users")
	if err != nil {
		t.Fatalf("CollectTableInfoWithStats() error = %v", err)
	}
	if info.GetSchemaName() != "public" || info.GetTableName() != "users" {
		t.Fatalf("unexpected table info: %#v", info)
	}
	if info.GetTableRows() != 1235 {
		t.Fatalf("expected rounded row estimate 1235, got %d", info.GetTableRows())
	}
	if !info.HasBtreeIndexOnColumn("city") {
		t.Fatalf("expected city to have a btree index")
	}
	cityStats := info.GetColumnStats("city")
	if cityStats == nil {
		t.Fatalf("expected city stats")
	}
	if got := cityStats.EstimatedDistinctRows(info.GetTableRows()); got != 618 {
		t.Fatalf("expected rounded distinct estimate 618, got %d", got)
	}
	assertExpectations(t, mock)
}

func newMockPostgresDB(t *testing.T) (*gorm.DB, sqlmock.Sqlmock, func()) {
	t.Helper()

	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New() error = %v", err)
	}

	conn, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{
		DisableAutomaticPing: true,
	})
	if err != nil {
		_ = sqlDB.Close()
		t.Fatalf("gorm.Open() error = %v", err)
	}

	return conn, mock, func() {
		_ = sqlDB.Close()
	}
}

func expectTableRow(mock sqlmock.Sqlmock) {
	mock.ExpectQuery("FROM pg_class").
		WithArgs("public", "users").
		WillReturnRows(sqlmock.NewRows([]string{
			"schema_name",
			"table_name",
			"table_kind",
			"estimated_rows",
			"pages",
		}).AddRow("public", "users", "r", 1234.6, 42))
}

func expectColumnRows(mock sqlmock.Sqlmock) {
	mock.ExpectQuery("WITH primary_key_columns").
		WithArgs("public", "users").
		WillReturnRows(sqlmock.NewRows([]string{
			"schema_name",
			"table_name",
			"column_name",
			"ordinal_position",
			"data_type",
			"nullable",
			"primary_key",
			"unique_key",
			"column_default",
			"identity_column",
			"collation_name",
		}).
			AddRow("public", "users", "id", 1, "bigint", false, true, false, "nextval('users_id_seq'::regclass)", false, "").
			AddRow("public", "users", "city", 2, "text", true, false, true, "", false, ""))
}

func expectIndexRows(mock sqlmock.Sqlmock) {
	mock.ExpectQuery("FROM pg_index").
		WithArgs("public", "users").
		WillReturnRows(sqlmock.NewRows([]string{
			"schema_name",
			"table_name",
			"index_name",
			"index_type",
			"is_unique",
			"is_primary",
			"ordinal_position",
			"column_name",
			"op_class",
			"predicate",
			"expression",
		}).
			AddRow("public", "users", "idx_users_city_status", "btree", false, false, 1, "city", "text_ops", "", "").
			AddRow("public", "users", "idx_users_city_status", "btree", false, false, 2, "status", "text_ops", "", "").
			AddRow("public", "users", "users_pkey", "btree", true, true, 1, "id", "int8_ops", "", ""))
}

func expectStatsRows(mock sqlmock.Sqlmock) {
	mock.ExpectQuery("FROM pg_stat_all_tables").
		WithArgs("public", "users").
		WillReturnRows(sqlmock.NewRows([]string{
			"last_analyze",
			"last_auto_analyze",
			"n_mod_since_analyze",
		}).AddRow(nil, nil, 0))

	mock.ExpectQuery("FROM pg_stats").
		WithArgs("public", "users").
		WillReturnRows(sqlmock.NewRows([]string{
			"schema_name",
			"table_name",
			"column_name",
			"null_fraction",
			"avg_width",
			"n_distinct",
		}).
			AddRow("public", "users", "city", 0.1, 16, -0.5).
			AddRow("public", "users", "id", 0.0, 8, -1.0))
}

func assertExpectations(t *testing.T, mock sqlmock.Sqlmock) {
	t.Helper()
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sql expectations: %v", err)
	}
}
