package main

import (
	"context"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	gomysql "github.com/go-sql-driver/mysql"

	"github.com/mgtv-tech/sql-gunyu/internal/mysqltestenv"
	gunyudb "github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

func TestIsLocalMySQLConfig(t *testing.T) {
	tests := []struct {
		config *gomysql.Config
		want   bool
	}{
		{&gomysql.Config{Net: "tcp", Addr: "127.0.0.1:3306"}, true},
		{&gomysql.Config{Net: "tcp", Addr: "[::1]:3306"}, true},
		{&gomysql.Config{Net: "tcp", Addr: "localhost:3306"}, true},
		{&gomysql.Config{Net: "unix", Addr: "/tmp/mysql.sock"}, true},
		{&gomysql.Config{Net: "tcp", Addr: "10.0.0.8:3306"}, false},
	}
	for _, test := range tests {
		if got := mysqltestenv.IsLocalConfig(test.config); got != test.want {
			t.Fatalf("config=%+v local=%t, want %t", test.config, got, test.want)
		}
	}
}

func TestDisposableSchemaRecognitionIsConservative(t *testing.T) {
	for _, schema := range []string{"test_gunyu_cost", "globalcost_bench", "shadow_mysql", "tmp_cost"} {
		if !mysqltestenv.IsDisposableSchema(schema) {
			t.Fatalf("schema %s should be recognized as disposable", schema)
		}
	}
	for _, schema := range []string{"production", "orders", "customer_data", "contest", "latest"} {
		if mysqltestenv.IsDisposableSchema(schema) {
			t.Fatalf("schema %s should require explicit authorization", schema)
		}
	}
}

func TestDDLHelpersQualifyDisposableSchema(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	caseDef := benchCase{
		SQL:              "SELECT id FROM gc_users WHERE city = 'x'",
		CandidateIndexes: []benchIndex{{Table: "gc_users", Name: "idx_gc_city", Columns: []string{"city"}}},
	}
	mock.ExpectQuery(regexp.QuoteMeta("ANALYZE TABLE `test_schema`.`gc_users`")).
		WillReturnRows(sqlmock.NewRows([]string{"Table", "Op", "Msg_type", "Msg_text"}).
			AddRow("test_schema.gc_users", "analyze", "status", "OK"))
	if err := analyzeTables(context.Background(), db, "test_schema", caseDef); err != nil {
		t.Fatal(err)
	}
	mock.ExpectExec(regexp.QuoteMeta("CREATE INDEX `idx_gc_city` ON `test_schema`.`gc_users` (`city`)")).WillReturnResult(sqlmock.NewResult(0, 0))
	if err := createIndex(context.Background(), db, "test_schema", caseDef.CandidateIndexes[0]); err != nil {
		t.Fatal(err)
	}
	mock.ExpectQuery("SELECT COUNT\\(\\*\\) FROM information_schema.statistics").
		WithArgs("test_schema", "gc_users", "idx_gc_city").
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))
	present, err := existingCandidateIndexes(context.Background(), db, "test_schema", caseDef.CandidateIndexes)
	if err != nil {
		t.Fatal(err)
	}
	if len(present) != 0 {
		t.Fatalf("unexpected candidate indexes: %v", present)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestExistingSupportingIndexesRejectsEquivalentBaselinePrefix(t *testing.T) {
	info := replayTestTableInfo()
	info.Indexes = append(info.Indexes, &gunyudb.TableIndexInfo{
		Meta: &gunyudb.TableIndexMeta{Table: "gc_users", Name: "legacy_city_status", Columns: []*gunyudb.IndexColMeta{
			{IndexName: "legacy_city_status", ColumnName: "city", ColumnNameL: "city", SeqInIndex: 1},
			{IndexName: "legacy_city_status", ColumnName: "status", ColumnNameL: "status", SeqInIndex: 2},
		}},
		Stats: &gunyudb.IndexStats{Name: "legacy_city_status", Columns: []*gunyudb.IndexColumn{
			{Name: "city", NameL: "city", Position: 1}, {Name: "status", NameL: "status", Position: 2},
		}},
	})
	caseDef := benchCase{CandidateIndexes: []benchIndex{{Table: "gc_users", Name: "idx_gc_city", Columns: []string{"city"}}}}
	got := existingSupportingIndexes(caseDef, relationTableInfosFromBare(map[string]*gunyudb.TableInfo{"gc_users": info}))
	want := []string{"gc_users.legacy_city_status"}
	if !equalStrings(got, want) {
		t.Fatalf("supporting indexes=%v, want %v", got, want)
	}
}
