package meta

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTableInfoIndexAndStatsHelpers(t *testing.T) {
	table := &TableMeta{
		Schema: "public",
		Name:   "users",
		Rows:   1000,
		Columns: []*ColumnMeta{
			{Name: "id", PrimaryKey: true},
			{Name: "city"},
		},
		Indexes: []*IndexMeta{
			{
				Name:      "users_pkey",
				Primary:   true,
				IndexType: "btree",
				Columns:   []IndexColumn{{Name: "id", Position: 1}},
			},
			{
				Name:      "idx_users_city",
				IndexType: "btree",
				Columns:   []IndexColumn{{Name: "city", Position: 1}},
			},
		},
	}
	stats := &TableStats{
		Schema: "public",
		Table:  "users",
		Rows:   1000,
		ColumnStats: map[string]*ColumnStats{
			"city": {Name: "city", NDistinct: -0.25},
		},
	}

	info := NewTableInfo(table, stats)
	if info.GetColumn("CITY") == nil {
		t.Fatalf("expected case-insensitive column lookup")
	}
	if !info.HasBtreeIndexOnColumn("city") {
		t.Fatalf("expected city to have a btree index")
	}
	if len(info.GetIndexesByFirstCol("city")) != 1 {
		t.Fatalf("expected one first-column index on city")
	}
	stat := info.GetColumnStats("city")
	if stat == nil {
		t.Fatalf("expected city stats")
	}
	if got := stat.EstimatedDistinctRows(info.GetTableRows()); got != 250 {
		t.Fatalf("expected 250 distinct rows, got %d", got)
	}
	if got := stat.EqualitySelectivity(info.GetTableRows()); got != 0.004 {
		t.Fatalf("expected equality selectivity 0.004, got %v", got)
	}
}

func TestMetaPackageHasNoDialectImports(t *testing.T) {
	disallowed := []string{
		"git.imgo.tv/ft/sql-gunyu/pkg/mysql",
		"git.imgo.tv/ft/sql-gunyu/pkg/postgres",
		"github.com/pingcap/tidb",
		"github.com/pganalyze/pg_query_go",
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") {
			continue
		}

		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s imports: %v", name, err)
		}
		for _, imp := range file.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			for _, prefix := range disallowed {
				if strings.HasPrefix(path, prefix) {
					t.Fatalf("meta package must not import dialect package %q in %s", path, name)
				}
			}
		}
	}
}
