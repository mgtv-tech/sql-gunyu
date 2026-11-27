package optimizer

import (
	"slices"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

type coveringIndexColumnProvider struct {
	columns map[string][]string
	primary map[string][]string
}

func (p coveringIndexColumnProvider) GetTableColumns(_, table string) []string {
	return p.columns[table]
}

func (p coveringIndexColumnProvider) GetPrimaryKeyColumns(_, table string) []string {
	return p.primary[table]
}

func TestGetCoveringColumnsUsesOnlyExplicitProjectionDependencies(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		base []string
		want []string
	}{
		{
			name: "or sibling predicate is not a covering column",
			sql:  "SELECT id FROM orders WHERE user_id = 11 OR customer_id = 22",
			base: []string{"user_id"},
			want: nil,
		},
		{
			name: "select star does not create a wide covering index",
			sql:  "SELECT * FROM orders WHERE user_id = 11",
			base: []string{"user_id"},
			want: nil,
		},
		{
			name: "explicit projection can be covered",
			sql:  "SELECT status FROM orders WHERE user_id = 11",
			base: []string{"user_id"},
			want: []string{"status"},
		},
		{
			name: "expression projection includes physical dependencies",
			sql:  "SELECT price * quantity AS total FROM orders WHERE user_id = 11",
			base: []string{"user_id"},
			want: []string{"price", "quantity"},
		},
	}

	provider := coveringIndexColumnProvider{
		columns: map[string][]string{
			"orders": {"id", "user_id", "customer_id", "status", "price", "quantity", "created_at"},
		},
		primary: map[string][]string{"orders": {"id"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stmt, err := parser.ParseOneStmt(tt.sql)
			if err != nil {
				t.Fatalf("parse SQL: %v", err)
			}
			vtable, err := explain.NewVirtualTableBuilder().
				WithColumnProvider(provider).
				WithDefaultDatabase(testRelationDatabase()).
				BuildVirtualTable(parser.ConvertTiDBStmtToCustom(stmt))
			if err != nil {
				t.Fatalf("build virtual table: %v", err)
			}
			physical := vtable.AllPhysicalTables()
			if len(physical) != 1 {
				t.Fatalf("physical tables = %d, want 1", len(physical))
			}

			got := getCoveringColumns(tt.base, physical[0], nil, 10)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("getCoveringColumns(%v) = %v, want %v", tt.base, got, tt.want)
			}
		})
	}
}

func TestORIndexSuggestionsDoNotAppendSiblingPredicateColumns(t *testing.T) {
	const sqlText = "SELECT id FROM users WHERE no_index_col_a = 123 OR no_index_col_b = 23"
	pt, ctx, info := buildORIndexMergeContext(t, sqlText)
	pt.PKColumns.Add("id")

	issues := indexIssuesAfterDedup(t, ctx, pt, info)
	got := suggestionColumns(issues)
	slices.Sort(got)
	want := []string{"no_index_col_a", "no_index_col_b"}
	if !slices.Equal(got, want) {
		t.Fatalf("suggestion columns = %v, want %v", got, want)
	}
}

func TestWouldBeCoveringChecksProjectedColumnIdentity(t *testing.T) {
	stmt, err := parser.ParseOneStmt("SELECT status FROM orders WHERE user_id = 11")
	if err != nil {
		t.Fatalf("parse SQL: %v", err)
	}
	provider := coveringIndexColumnProvider{
		columns: map[string][]string{"orders": {"id", "user_id", "customer_id", "status"}},
		primary: map[string][]string{"orders": {"id"}},
	}
	vtable, err := explain.NewVirtualTableBuilder().
		WithColumnProvider(provider).
		WithDefaultDatabase(testRelationDatabase()).
		BuildVirtualTable(parser.ConvertTiDBStmtToCustom(stmt))
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}
	physical := vtable.AllPhysicalTables()
	if len(physical) != 1 {
		t.Fatalf("physical tables = %d, want 1", len(physical))
	}

	if wouldBeCovering([]string{"user_id", "customer_id"}, physical[0]) {
		t.Fatal("equal column count must not be treated as covering when status is absent")
	}
	if !wouldBeCovering([]string{"user_id", "status"}, physical[0]) {
		t.Fatal("index containing the projected status column should be covering")
	}
}
