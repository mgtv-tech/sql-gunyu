package optimizer

import (
	"strings"
	"testing"
)

func TestIndexSuggestionSQLIsQualifiedAndQuoted(t *testing.T) {
	ctx := &AnalyzeContext{Language: "en", Schema: "db_a", OptimizationConfig: DefaultOptimizationConfig()}
	issue := &Issue{ID: "EXP001", Table: "users", Columns: []string{"id"}}
	sugs := simpleIndexSuggestion(ctx, "users", issue)
	if len(sugs) != 1 || len(sugs[0].Actions) != 1 {
		t.Fatalf("suggestion = %#v", sugs)
	}

	got := sugs[0].Actions[0].SQL
	want := "CREATE INDEX `idx_users_id` ON `db_a`.`users` (`id`)"
	if got != want {
		t.Fatalf("action SQL = %q, want %q", got, want)
	}
	if sugs[0].Index == nil || sugs[0].Index.Schema != "db_a" || sugs[0].Index.Table != "users" {
		t.Fatalf("IndexSpec = %#v, want schema=db_a table=users", sugs[0].Index)
	}
}

func TestIndexSuggestionSQLQuotesReservedAndBacktickNames(t *testing.T) {
	ctx := &AnalyzeContext{Language: "en", Schema: "db-a", OptimizationConfig: DefaultOptimizationConfig()}
	issue := &Issue{ID: "EXP001", Table: "Order", Columns: []string{"select"}}
	sugs := simpleIndexSuggestion(ctx, "Order", issue)
	if len(sugs) != 1 || len(sugs[0].Actions) != 1 {
		t.Fatalf("suggestion = %#v", sugs)
	}
	got := sugs[0].Actions[0].SQL
	if !strings.Contains(got, " ON `db-a`.`Order` ") {
		t.Fatalf("qualified quoted table missing: %q", got)
	}
	if !strings.Contains(got, "(`select`)") {
		t.Fatalf("quoted column missing: %q", got)
	}
	if strings.Contains(got, " ON Order ") || strings.Contains(got, " ON db-a.Order ") {
		t.Fatalf("unquoted identifier leaked into DDL: %q", got)
	}

	issue = &Issue{ID: "EXP002", Table: "we`ird", Columns: []string{"id"}}
	sugs = simpleIndexSuggestion(ctx, "we`ird", issue)
	if len(sugs) != 1 {
		t.Fatalf("backtick table suggestion = %#v", sugs)
	}
	got = sugs[0].Actions[0].SQL
	if !strings.Contains(got, " ON `db-a`.`we``ird` ") {
		t.Fatalf("escaped backtick table missing: %q", got)
	}
}
