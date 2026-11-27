package optimizer

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

const correlatedScalarSubquerySQL = "SELECT e.id, e.first_name, e.department, e.score FROM employees e WHERE e.score > (SELECT AVG(e2.score) FROM employees e2 WHERE e2.department = e.department) LIMIT 20"
const selectScalarSubquerySQL = "SELECT e.id, (SELECT AVG(e2.score) FROM employees e2 WHERE e2.department = e.department) AS department_avg FROM employees e LIMIT 20"
const normalizedCorrelatedScalarSubquery = "selectavg(e2.score)fromemployeesase2wheree2.department=e.department"

func TestSubqueryRulePreservesCorrelatedScalarSubqueryText(t *testing.T) {
	stmt := parseOptimizerTestStatement(t, correlatedScalarSubquerySQL)
	issues := (&SubqueryRule{}).checkNoScalarSubquery(&AnalyzeContext{
		SQL:                correlatedScalarSubquerySQL,
		Stmt:               stmt,
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
	})

	var scalarIssue *Issue
	for _, issue := range issues {
		if issue != nil && issue.Type == IssueWhereScalarSubquery {
			scalarIssue = issue
			break
		}
	}
	if scalarIssue == nil {
		t.Fatalf("WHERE scalar subquery issue not found: %#v", issues)
	}
	normalizedExprSQL := normalizeScalarSubqueryText(scalarIssue.ExprSQL)
	if !strings.Contains(normalizedExprSQL, normalizedCorrelatedScalarSubquery) {
		t.Fatalf("scalar subquery text = %q, want complete correlated subquery SQL", scalarIssue.ExprSQL)
	}
	if strings.Contains(scalarIssue.ExprSQL, "...") {
		t.Fatalf("scalar subquery text = %q, want untruncated SQL", scalarIssue.ExprSQL)
	}
	if len(scalarIssue.Suggestions) != 1 || len(scalarIssue.Suggestions[0].Actions) != 1 {
		t.Fatalf("scalar subquery suggestions = %#v, want one rewrite action", scalarIssue.Suggestions)
	}
	actionSQL := scalarIssue.Suggestions[0].Actions[0].SQL
	normalizedActionSQL := normalizeScalarSubqueryText(actionSQL)
	if !strings.Contains(normalizedActionSQL, normalizedCorrelatedScalarSubquery) {
		t.Fatalf("rewrite action SQL = %q, want complete correlated subquery SQL", actionSQL)
	}
	if strings.Contains(normalizedActionSQL, "((select") {
		t.Fatalf("rewrite action SQL = %q, want one subquery parenthesis layer", actionSQL)
	}
}

func TestSubqueryRulePreservesSelectScalarSubqueryText(t *testing.T) {
	stmt := parseOptimizerTestStatement(t, selectScalarSubquerySQL)
	issues := (&SubqueryRule{}).checkNoScalarSubquery(&AnalyzeContext{
		SQL:                selectScalarSubquerySQL,
		Stmt:               stmt,
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
	})

	for _, issue := range issues {
		if issue == nil || issue.Type != IssueSelectScalarSubquery {
			continue
		}
		if strings.Contains(issue.ExprSQL, "...") || !strings.Contains(normalizeScalarSubqueryText(issue.ExprSQL), normalizedCorrelatedScalarSubquery) {
			t.Fatalf("SELECT scalar subquery text = %q, want complete untruncated SQL", issue.ExprSQL)
		}
		if len(issue.Suggestions) != 1 || len(issue.Suggestions[0].Actions) != 1 {
			t.Fatalf("SELECT scalar subquery suggestions = %#v, want one rewrite action", issue.Suggestions)
		}
		actionSQL := issue.Suggestions[0].Actions[0].SQL
		if !strings.Contains(normalizeScalarSubqueryText(actionSQL), normalizedCorrelatedScalarSubquery) {
			t.Fatalf("SELECT rewrite action SQL = %q, want complete correlated subquery SQL", actionSQL)
		}
		return
	}
	t.Fatalf("SELECT scalar subquery issue not found: %#v", issues)
}

func TestSubqueryRuleChineseActionUsesNewlinesAndCompleteSQL(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatalf("load Chinese translations: %v", err)
	}
	stmt := parseOptimizerTestStatement(t, correlatedScalarSubquerySQL)
	issues := (&SubqueryRule{}).checkNoScalarSubquery(&AnalyzeContext{
		SQL:                correlatedScalarSubquerySQL,
		Stmt:               stmt,
		Language:           "zh-CN",
		Catalog:            catalog,
		OptimizationConfig: DefaultOptimizationConfig(),
	})

	var actionSQL string
	for _, issue := range issues {
		if issue != nil && issue.Type == IssueWhereScalarSubquery && len(issue.Suggestions) == 1 && len(issue.Suggestions[0].Actions) == 1 {
			actionSQL = issue.Suggestions[0].Actions[0].SQL
			break
		}
	}
	if actionSQL == "" {
		t.Fatalf("Chinese rewrite action not found: %#v", issues)
	}
	if strings.Contains(actionSQL, `\n`) || !strings.Contains(actionSQL, "\n-- 方案 1") {
		t.Fatalf("Chinese rewrite action = %q, want rendered newlines and full guidance", actionSQL)
	}
	if !strings.Contains(normalizeScalarSubqueryText(actionSQL), normalizedCorrelatedScalarSubquery) {
		t.Fatalf("Chinese rewrite action = %q, want complete correlated subquery SQL", actionSQL)
	}
	selectActionSQL := catalog.Localize("zh-CN", OptSugSelectScalarSubqueryActionSQL, map[string]any{
		"Subquery": "SELECT 1",
	})
	if strings.Contains(selectActionSQL, `\n`) || !strings.Contains(selectActionSQL, "\n-- 方案 1") {
		t.Fatalf("Chinese SELECT rewrite action = %q, want rendered newlines and full guidance", selectActionSQL)
	}
}

func TestCorrelatedScalarSubqueryProducesIndexCandidateAndWhatIf(t *testing.T) {
	stmt := parseOptimizerTestStatement(t, correlatedScalarSubquerySQL)
	info := globalCostTableInfo("employees", 100000, map[string]int64{
		"id": 100000, "first_name": 50000, "department": 100, "score": 1000,
	})
	info.Meta.Schema = testRelationDatabase()
	vtable, err := explain.NewVirtualTableBuilder().
		WithColumnProvider(indexSuggestionColumnProvider{
			"employees": {"id", "first_name", "department", "score"},
		}).
		WithDefaultDatabase(testRelationDatabase()).
		BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}
	const explainJSON = `{
  "query_block": {
    "select_id": 1,
    "table": {
      "table_name": "e",
      "access_type": "ALL",
      "rows_examined_per_scan": 100000,
      "rows_produced_per_join": 100000,
      "filtered": "100.00",
      "attached_subqueries": [
        {
          "dependent": true,
          "cacheable": false,
          "query_block": {
            "select_id": 2,
            "table": {
              "table_name": "e2",
              "access_type": "ALL",
              "rows_examined_per_scan": 100000,
              "rows_produced_per_join": 10000,
              "filtered": "10.00"
            }
          }
        }
      ]
    }
  }
}`
	var native explain.ExplainJsonResult
	if err := json.Unmarshal([]byte(explainJSON), &native); err != nil {
		t.Fatalf("parse EXPLAIN JSON: %v", err)
	}
	explainResult := explain.ExplainResult{QueryBlock: explain.ConvertToQueryBlock(native.QueryBlock)}
	bindings := vtable.MapToExplain(explainResult)
	if len(bindings) != 2 {
		t.Fatalf("EXPLAIN bindings = %#v, want outer and correlated aliases", bindings)
	}
	for _, binding := range bindings {
		if binding.Status != explain.ExplainRelationMapped || binding.TableAccess == nil {
			t.Fatalf("EXPLAIN binding = %+v, want mapped table access", binding)
		}
	}
	var innerAccess *explain.ExplainTableAccess
	for _, binding := range bindings {
		if binding.TableAccess != nil && strings.EqualFold(binding.TableAccess.TableName, "e2") {
			innerAccess = binding.TableAccess
			break
		}
	}
	if innerAccess == nil || innerAccess.RowsExaminedPerScan != 100000 {
		t.Fatalf("inner EXPLAIN access = %#v, want e2 with 100000 rows examined", innerAccess)
	}
	ctx := &AnalyzeContext{
		SQL:                correlatedScalarSubquerySQL,
		Stmt:               stmt,
		Schema:             testRelationDatabase(),
		VTable:             vtable,
		AllPhyTables:       vtable.AllPhysicalTables(),
		TableInfos:         keyedTableInfos(map[string]*db.TableInfo{"employees": info}),
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
	}

	issues := (&TableIndexRule{}).Analyze(ctx).Issues
	var hasDepartmentCandidate bool
	for _, issue := range issues {
		for _, suggestion := range issue.Suggestions {
			if suggestion != nil && suggestion.Table == "employees" && len(suggestion.IndexColumns) > 0 && strings.EqualFold(suggestion.IndexColumns[0], "department") {
				hasDepartmentCandidate = true
			}
		}
	}
	if !hasDepartmentCandidate {
		t.Fatalf("index issues = %#v, want employees(department, ...) candidate", issues)
	}

	evaluation := evaluateIssueSuggestions(ctx, issues)
	if evaluation == nil || evaluation.Status == StatusNotEvaluableNoCandidate {
		t.Fatalf("what-if evaluation = %#v, want a costed candidate", evaluation)
	}
	if evaluation.Baseline.TotalCost <= 0 || evaluation.Candidate.TotalCost <= 0 {
		t.Fatalf("what-if costs = baseline:%f candidate:%f, want positive estimates", evaluation.Baseline.TotalCost, evaluation.Candidate.TotalCost)
	}
	if evaluation.Candidate.TotalCost > evaluation.Baseline.TotalCost {
		t.Fatalf("what-if costs = baseline:%f candidate:%f, want candidate no more expensive than baseline",
			evaluation.Baseline.TotalCost, evaluation.Candidate.TotalCost)
	}
	if evaluation.Baseline.RowsExamined < 6000000 || evaluation.Baseline.RowsExamined > 6200000 {
		t.Fatalf("baseline rows examined = %d, want LIMIT-aware estimate near 6.0 million",
			evaluation.Baseline.RowsExamined)
	}
	var outerBaselineAccess *ModelAccessSnapshot
	for i := range evaluation.Baseline.Accesses {
		access := &evaluation.Baseline.Accesses[i]
		if strings.EqualFold(access.Alias, "e") {
			outerBaselineAccess = access
			break
		}
	}
	if outerBaselineAccess == nil {
		t.Fatalf("baseline accesses = %#v, want outer alias e", evaluation.Baseline.Accesses)
	}
	if outerBaselineAccess.AccessMethod != "ALL" || outerBaselineAccess.IndexUsed != "" {
		t.Fatalf("outer baseline access = %#v, want ALL without a score range index", outerBaselineAccess)
	}
	if len(evaluation.CandidateIndexes) == 0 {
		t.Fatalf("candidate indexes = %#v, want cost evidence", evaluation.CandidateIndexes)
	}
	var departmentCandidateName string
	for _, candidate := range evaluation.CandidateIndexes {
		if candidate.Table == "employees" && len(candidate.Columns) > 0 && strings.EqualFold(candidate.Columns[0], "department") {
			departmentCandidateName = candidate.Name
			break
		}
	}
	if departmentCandidateName == "" {
		t.Fatalf("candidate indexes = %#v, want costed employees(department, ...) evidence", evaluation.CandidateIndexes)
	}
	var departmentIndexUsed bool
	for _, access := range evaluation.Candidate.Accesses {
		if strings.EqualFold(access.Alias, "e2") && strings.Contains(access.IndexUsed, departmentCandidateName) {
			departmentIndexUsed = true
			break
		}
	}
	if !departmentIndexUsed {
		t.Fatalf("candidate accesses = %#v, want inner alias e2 to use %s",
			evaluation.Candidate.Accesses, departmentCandidateName)
	}
}

func parseOptimizerTestStatement(t *testing.T, sqlText string) parser.StmtNode {
	t.Helper()
	tidbStmt, err := parser.ParseOneStmt(sqlText)
	if err != nil {
		t.Fatalf("parse SQL: %v", err)
	}
	return parser.ConvertTiDBStmtToCustom(tidbStmt)
}

func normalizeScalarSubqueryText(text string) string {
	replacer := strings.NewReplacer("`", "", " ", "", "\n", "", "\t", "", "\r", "")
	return replacer.Replace(strings.ToLower(text))
}
