package mysqlfixture

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"gorm.io/gorm"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/testkit"
)

func TestIORecordsSwallowedAndExtraRequests(t *testing.T) {
	for _, pinned := range []bool{false, true} {
		t.Run(map[bool]string{false: "pool", true: "pinned connection"}[pinned], func(t *testing.T) {
			recorder := NewIO(t)
			recorder.Mock.ExpectQuery("SELECT VERSION()").WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("8.0.45"))
			run := func(conn *gorm.DB) error {
				var version string
				if err := conn.Raw("SELECT VERSION()").Row().Scan(&version); err != nil {
					return err
				}
				if version != "8.0.45" {
					t.Fatalf("version=%q", version)
				}
				_ = conn.Raw("SELECT unexpected").Row().Scan(&version)
				return nil
			}
			if pinned {
				if err := recorder.DB.Connection(run); err != nil {
					t.Fatal(err)
				}
			} else if err := run(recorder.DB); err != nil {
				t.Fatal(err)
			}
			if err := recorder.Verify(); err == nil {
				t.Fatal("swallowed unexpected request accepted")
			}
			if recorder.Calls() != 2 {
				t.Fatalf("calls=%d, want 2", recorder.Calls())
			}
		})
	}
}

func TestIORejectsForbiddenExecutionAndMissingCalls(t *testing.T) {
	for _, query := range []string{"DELETE FROM users", "CREATE INDEX idx_city ON users(city)", "EXPLAIN ANALYZE SELECT 1"} {
		t.Run(query, func(t *testing.T) {
			recorder := NewIO(t)
			_ = recorder.DB.Exec(query).Error
			_ = recorder.DB.Raw(query).Row().Scan(new(any))
			if err := recorder.Verify(); err == nil {
				t.Fatal("forbidden statement accepted")
			}
		})
	}
	recorder := NewIO(t)
	recorder.Mock.ExpectQuery("SELECT 1").WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(1))
	if err := recorder.Verify(); err == nil {
		t.Fatal("missing required request accepted")
	}
}

func TestIOPreservesTypedFaultsAndNullValues(t *testing.T) {
	recorder := NewIO(t)
	recorder.Mock.ExpectExec("USE `fixture`").WillReturnError(PermissionDenied)
	if err := recorder.DB.Exec("USE `fixture`").Error; !errors.Is(err, PermissionDenied) {
		t.Fatalf("typed permission fault lost: %v", err)
	}
	recorder.Mock.ExpectQuery("SELECT value, optional").WillReturnRows(sqlmock.NewRows([]string{"value", "optional"}).AddRow("text", nil))
	var value string
	var optional any
	if err := recorder.DB.Raw("SELECT value, optional").Row().Scan(&value, &optional); err != nil {
		t.Fatal(err)
	}
	if value != "text" || optional != nil {
		t.Fatalf("values changed: %q %#v", value, optional)
	}
	if err := recorder.Verify(); err != nil {
		t.Fatal(err)
	}
}

func TestMetadataResponseMappingAndVariant(t *testing.T) {
	cases, err := testkit.Load(testkit.Root(), "dynamic", "metadata.projection.city")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range cases {
		t.Run(s.ID, func(t *testing.T) {
			data, err := testkit.Resolve(testkit.Root(), s.Input)
			if err != nil {
				t.Fatal(err)
			}
			recorder := NewIO(t)
			table := data.Catalog.Tables[0]
			expectMetadata(recorder.Mock, table, 1000, true)
			info, err := db.CollectTableInfoWithoutStats(context.Background(), recorder.DB, table.Database, table.Name)
			if err != nil {
				t.Fatal(err)
			}
			if err := recorder.Verify(); err != nil {
				t.Fatal(err)
			}
			if info.Meta.Schema != "fixture" || info.Meta.Name != "users" || info.Meta.Rows != 1000 || info.Stats != nil || info.CreateTableSQL == "" {
				t.Fatalf("metadata mapping changed: %#v", info)
			}
			if len(info.Columns) != 2 || info.Columns[0].Meta.Name != "id" || info.Columns[0].Meta.IsNullable || !info.Columns[0].Meta.PrimaryKey || info.Columns[1].Meta.ColumnType != "varchar(64)" || !info.Columns[1].Meta.IsNullable {
				t.Fatalf("column mapping changed: %#v", info.Columns)
			}
			if len(info.Indexes) != len(table.Indexes) {
				t.Fatalf("indexes=%d, want %d", len(info.Indexes), len(table.Indexes))
			}
			for _, want := range table.Indexes {
				got := info.Meta.Indexes.Get(want.Name)
				if got == nil || len(got.Columns) != len(want.Columns) {
					t.Fatalf("missing index %s", want.Name)
				}
				for i, c := range got.Columns {
					if c.ColumnName != want.Columns[i] || c.SeqInIndex != i+1 {
						t.Fatalf("index order changed: %#v", got)
					}
				}
			}
		})
	}
}

func TestInputViewsKeepObservedFieldsAndRejectNilIssues(t *testing.T) {
	if _, err := InternalIssues([]*optimizer.Issue{nil}); err == nil {
		t.Fatal("nil internal issue accepted")
	}
	if _, err := PublicIssues([]*analysis.Issue{nil}); err == nil {
		t.Fatal("nil public issue accepted")
	}
	internal, err := InternalIssues([]*optimizer.Issue{{Rule: "sql_style", Type: optimizer.IssueSelectStar, Message: "observed title", Detail: "observed detail", TableAlias: "u", QueryBlockID: 2}})
	if err != nil {
		t.Fatal(err)
	}
	if internal[0]["title"] != "observed title" || internal[0]["description"] != "observed detail" || internal[0]["alias"] != "u" || internal[0]["query_block"] != "2" {
		t.Fatalf("internal fields changed: %v", internal)
	}
	public, err := PublicIssues([]*analysis.Issue{{Code: "SELECT_STAR", Title: analysis.Message{Text: "public title"}, Description: analysis.Message{Text: "public detail"}, Targets: []analysis.SQLTarget{{QueryBlockID: "qb-2", Columns: []string{"city"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if public[0]["title"] != "public title" || public[0]["description"] != "public detail" || public[0]["query_block"] != "qb-2" {
		t.Fatalf("public fields changed: %v", public)
	}
}
