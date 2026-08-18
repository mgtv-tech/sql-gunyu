package facts

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStatementFactsSupportPhase3Fields(t *testing.T) {
	stmt := StatementFacts{
		Kind: StmtSelect,
		Tables: []TableRef{
			{Schema: "public", Name: "users", Alias: "u"},
			{Schema: "public", Name: "orders", Alias: "o"},
		},
		SelectStars: []SelectStarRef{{Table: "u"}},
		HasWhere:    true,
		WhereCols: []ColumnRef{
			{Table: "u", Name: "city"},
		},
		InPredicates: []InPredicateFact{
			{Column: ColumnRef{Table: "u", Name: "status"}, ValueCount: 3},
		},
		Joins: []JoinFact{
			{
				Type:       JoinInner,
				LeftTable:  "u",
				RightTable: "o",
				Columns: []JoinColumnPair{
					{
						Left:  ColumnRef{Table: "u", Name: "id"},
						Right: ColumnRef{Table: "o", Name: "user_id"},
					},
				},
				HasOn: true,
			},
		},
		OrderBy:      []ColumnRef{{Table: "u", Name: "created_at"}},
		OrderByItems: []SortGroupItemFact{{Kind: ExprColumn, Column: ColumnRef{Table: "u", Name: "created_at"}, Tables: []string{"u"}}},
		GroupBy:      []ColumnRef{{Table: "u", Name: "city"}},
		GroupByItems: []SortGroupItemFact{{Kind: ExprColumn, Column: ColumnRef{Table: "u", Name: "city"}, Tables: []string{"u"}}},
		Limit:        &LimitFact{Limit: 10, Offset: 20, HasLimit: true, HasOffset: true},
		CTEs:         []CTEFact{{Name: "recent", Recursive: true}},
	}

	if stmt.Tables[0].EffectiveName() != "u" {
		t.Fatalf("expected alias as effective name, got %q", stmt.Tables[0].EffectiveName())
	}
	if !stmt.Joins[0].HasCondition() {
		t.Fatal("expected join condition to be detected")
	}
	if stmt.Limit == nil || !stmt.Limit.HasLimit || !stmt.Limit.HasOffset {
		t.Fatalf("expected limit and offset facts, got %#v", stmt.Limit)
	}
	if stmt.InPredicates[0].ValueCount != 3 {
		t.Fatalf("expected IN predicate value count, got %d", stmt.InPredicates[0].ValueCount)
	}
	if len(stmt.OrderByItems) != 1 || stmt.OrderByItems[0].Kind != ExprColumn {
		t.Fatalf("expected ORDER BY item fact, got %#v", stmt.OrderByItems)
	}
}

func TestFactsPackageHasNoDialectImports(t *testing.T) {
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
					t.Fatalf("facts package must not import dialect parser %q in %s", path, name)
				}
			}
		}
	}
}
