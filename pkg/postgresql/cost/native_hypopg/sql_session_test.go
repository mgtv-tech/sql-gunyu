package native_hypopg

import (
	"context"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestSQLSessionUsesVerifiedQualifiedFunctionsAndBindsDDL(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	connection, err := database.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	session := &sqlSession{connection: connection}
	probe := `SELECT n.nspname, e.extversion`
	mock.ExpectQuery(regexp.QuoteMeta(probe)).WillReturnRows(sqlmock.NewRows([]string{"nspname", "extversion", "create_ok", "reset_ok"}).AddRow(`odd"schema`, "1.4.2", true, true))
	extension, err := session.Probe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if extension.Schema != `odd"schema` {
		t.Fatalf("extension=%#v", extension)
	}
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT * FROM "odd""schema".hypopg_create_index($1)`)).WithArgs(`CREATE INDEX "idx" ON "public"."items" USING btree ("id")`).WillReturnRows(sqlmock.NewRows([]string{"indexrelid", "indexname"}).AddRow(9000, "<9000>btree_items_id"))
	if _, _, err := session.CreateIndex(context.Background(), extension, `CREATE INDEX "idx" ON "public"."items" USING btree ("id")`); err != nil {
		t.Fatal(err)
	}
	mock.ExpectExec(regexp.QuoteMeta(`SELECT "odd""schema".hypopg_reset()`)).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := session.Reset(context.Background(), extension); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
