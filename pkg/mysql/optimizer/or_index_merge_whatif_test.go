package optimizer

import (
	"strings"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// Disjunctive equality predicates need both single-column indexes before index
// merge union is legal. Those candidates are emitted as separate issues so the
// whole-query search can apply them together. Dedup must not collapse them
// just because they describe the same table scan.
func TestORIndexSuggestionsStayCombinableAfterDedup(t *testing.T) {
	const sqlText = "SELECT * FROM users WHERE no_index_col_a = 123 OR no_index_col_b = 23"
	pt, ctx, info := buildORIndexMergeContext(t, sqlText)
	issues := indexIssuesAfterDedup(t, ctx, pt, info)

	if len(issues) != 2 {
		t.Fatalf("issues after dedup = %d, want one issue per OR branch; %#v", len(issues), suggestionColumns(issues))
	}
	gotCols := suggestionColumns(issues)
	if len(gotCols) != 2 || gotCols[0] == gotCols[1] {
		t.Fatalf("suggestion columns = %v, want two different indexes", gotCols)
	}
	if issues[0].MergeKey() == issues[1].MergeKey() {
		t.Fatalf("merge key still collapses the two OR indexes: %s", issues[0].MergeKey())
	}

	ctx.OptimizationConfig.EnableOptimizationTrace = true
	evaluation := computeWhatIfEvaluation(ctx, issues)
	if evaluation == nil {
		t.Fatal("expected a what-if evaluation")
	}
	if evaluation.Status != StatusEvaluatedImproved {
		t.Fatalf("status = %s, want %s (baseline %.4f candidate %.4f access %s)",
			evaluation.Status, StatusEvaluatedImproved, evaluation.Baseline.TotalCost, evaluation.Candidate.TotalCost, evaluation.Candidate.AccessMethod)
	}
	if len(evaluation.SelectedSuggestions) != 2 {
		t.Fatalf("selected = %v, want both OR-branch indexes", evaluation.SelectedSuggestions)
	}
	if evaluation.Candidate.TotalCost >= evaluation.Baseline.TotalCost {
		t.Fatalf("candidate cost %.4f is not below baseline %.4f", evaluation.Candidate.TotalCost, evaluation.Baseline.TotalCost)
	}
	if evaluation.Candidate.AccessMethod == "ALL" {
		t.Fatalf("candidate access = %s index = %s, want index merge union", evaluation.Candidate.AccessMethod, evaluation.Candidate.IndexUsed)
	}
	used := strings.ToLower(strings.Join(evaluation.UsedSuggestedIndexes, ","))
	for _, column := range []string{"no_index_col_a", "no_index_col_b"} {
		if !strings.Contains(used, column) {
			t.Fatalf("used indexes = %v, want %s", evaluation.UsedSuggestedIndexes, column)
		}
	}
	if evaluation.Candidate.RowsExamined >= evaluation.Baseline.RowsExamined {
		t.Fatalf("candidate rows examined %d, baseline %d", evaluation.Candidate.RowsExamined, evaluation.Baseline.RowsExamined)
	}
}

// A single conjunct's alternative indexes must remain mutually exclusive.
func TestConjunctiveIndexSuggestionsStayOneAlternativeGroup(t *testing.T) {
	const sqlText = "SELECT * FROM users WHERE no_index_col_a = 123 AND no_index_col_b = 23"
	pt, ctx, info := buildORIndexMergeContext(t, sqlText)
	issues := indexIssuesAfterDedup(t, ctx, pt, info)
	if len(issues) != 1 {
		t.Fatalf("issues after dedup = %d, want one alternative group; columns=%v", len(issues), suggestionColumns(issues))
	}
	if len(issues[0].Suggestions) == 0 {
		t.Fatal("expected at least one index suggestion")
	}
}

func buildORIndexMergeContext(t *testing.T, sqlText string) (*explain.VirtualTable, *AnalyzeContext, *db.TableInfo) {
	t.Helper()
	tidbStmt, err := parser.ParseOneStmt(sqlText)
	if err != nil {
		t.Fatalf("parse SQL: %v", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	provider := globalCostColumnProvider{columns: map[string][]string{
		"users": {"id", "no_index_col_a", "no_index_col_b"},
	}}
	vtable, err := explain.NewVirtualTableBuilder().
		WithColumnProvider(provider).
		WithDefaultDatabase(testRelationDatabase()).
		BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}
	pt := vtable
	if tables := vtable.AllPhysicalTables(); len(tables) == 1 {
		pt = tables[0]
	}
	pt.TableAccess = &explain.ExplainTableAccess{AccessType: "ALL", RowsExaminedPerScan: 135316, Filtered: 19}
	if pt.WhereDNF == nil || len(pt.WhereDNF.Conjuncts) == 0 {
		t.Fatalf("where DNF conjuncts = %d", conjunctCountOf(pt))
	}

	info := globalCostTableInfo("users", 135316, map[string]int64{
		"id": 135316, "no_index_col_a": 100, "no_index_col_b": 100,
	})
	info.Meta.Schema = testRelationDatabase()
	info.Meta.Columns = []*db.TableColumnMeta{
		{Name: "id", NameL: "id", DataType: "bigint", PrimaryKey: true},
		{Name: "no_index_col_a", NameL: "no_index_col_a", DataType: "int"},
		{Name: "no_index_col_b", NameL: "no_index_col_b", DataType: "int"},
	}
	config := DefaultOptimizationConfig()
	config.MinColumnSelectivity = 0
	ctx := &AnalyzeContext{
		SQL:                sqlText,
		Stmt:               stmt,
		Language:           "en",
		Schema:             testRelationDatabase(),
		VTable:             vtable,
		AllPhyTables:       vtable.AllPhysicalTables(),
		TableInfos:         keyedTableInfos(map[string]*db.TableInfo{"users": info}),
		OptimizationConfig: config,
	}
	return pt, ctx, info
}

func indexIssuesAfterDedup(t *testing.T, ctx *AnalyzeContext, pt *explain.VirtualTable, info *db.TableInfo) []*Issue {
	t.Helper()
	advisor := &AdvisorContext{AnalyzeContext: ctx}
	raw := handleMissingIndexByNew(advisor, pt, info, pt.WhereDNF.Conjuncts, nil)
	raw = bindIssuesToVirtualTable(raw, pt)
	populateIssueRelations(ctx, raw)
	merged := deduplicateIssues(raw)
	var indexIssues []*Issue
	for _, issue := range merged {
		if issue == nil || len(issue.Suggestions) == 0 {
			continue
		}
		indexIssues = append(indexIssues, issue)
	}
	if len(indexIssues) == 0 {
		t.Fatalf("no index suggestions produced; issues=%d", len(merged))
	}
	return indexIssues
}

func suggestionColumns(issues []*Issue) []string {
	var columns []string
	for _, issue := range issues {
		for _, suggestion := range issue.Suggestions {
			if suggestion == nil {
				continue
			}
			columns = append(columns, strings.ToLower(strings.Join(suggestion.IndexColumns, ",")))
		}
	}
	return columns
}

func conjunctCountOf(table *explain.VirtualTable) int {
	if table == nil || table.WhereDNF == nil {
		return 0
	}
	return len(table.WhereDNF.Conjuncts)
}
