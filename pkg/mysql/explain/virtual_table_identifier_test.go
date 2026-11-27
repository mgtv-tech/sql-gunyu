package explain

import (
	"errors"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func qualifiedSelectAST(database, table string) *parser.SelectStmt {
	return &parser.SelectStmt{
		Fields: &parser.FieldList{},
		From: &parser.TableRefsClause{
			TableRefs: &parser.Join{
				Left: &parser.TableSource{
					Source: &parser.TableName{
						Schema: parser.NewCIStr(database),
						Name:   parser.NewCIStr(table),
					},
				},
			},
		},
	}
}

func TestBuildVirtualTableRejectsInvalidExplicitDatabaseDespiteDefault(t *testing.T) {
	tests := []struct {
		name     string
		database string
	}{
		{name: "nul", database: "bad\x00name"},
		{name: "too long", database: strings.Repeat("x", 65)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := NewVirtualTableBuilder().
				WithColumnProvider(newMockColumnProvider()).
				WithDefaultDatabase("db_a").
				WithCanonicalizer(relation.MustCanonicalizer(1)).
				BuildVirtualTable(qualifiedSelectAST(test.database, "users"))
			if err == nil {
				t.Fatal("BuildVirtualTable() error = nil, want invalid explicit database")
			}
			if !errors.Is(err, relation.ErrInvalidIdentifier) {
				t.Fatalf("error = %v, want ErrInvalidIdentifier", err)
			}
		})
	}
}

func TestBuildVirtualTableKeepsLegalBacktickDatabaseDisplay(t *testing.T) {
	stmt := parseSQLForTest(t, "SELECT id FROM `we``ird`.users")
	vt, err := NewVirtualTableBuilder().
		WithColumnProvider(newMockColumnProvider()).
		WithDefaultDatabase("db_a").
		WithCanonicalizer(relation.MustCanonicalizer(1)).
		BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("BuildVirtualTable: %v", err)
	}
	pt := mustSinglePhysical(t, vt, "users")
	id := pt.RelationIdentity()
	if id.DisplayDatabase != "we`ird" {
		t.Fatalf("DisplayDatabase = %q, want we`ird", id.DisplayDatabase)
	}
	quoted, err := relation.QuoteIdentifier(id.DisplayDatabase)
	if err != nil {
		t.Fatalf("QuoteIdentifier: %v", err)
	}
	if quoted != "`we``ird`" {
		t.Fatalf("quoted display = %q, want `we``ird`", quoted)
	}
	if id.Key.Database != "we`ird" {
		t.Fatalf("Key.Database = %q, want we`ird", id.Key.Database)
	}
	if id.Key.Table != "users" {
		t.Fatalf("Key.Table = %q, want users", id.Key.Table)
	}
}
