package optimizer

import (
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestDMLAffectedRowsExceedsRegistryEvidenceAndDefaultThreshold(t *testing.T) {
	var rule Rule
	for _, candidate := range NewDefaultRegistry().rules {
		if candidate.Name() == "PG.DML_AFFECTED_ROWS_EXCEEDS" {
			if rule != nil {
				t.Fatal("duplicate DML affected-rows rule")
			}
			rule = candidate
		}
		switch candidate.Name() {
		case "PG.TRUNCATE_STATEMENT", "PG.DROP_COLUMN", "PG.DROP_TABLE", "PG.DROP_DATABASE", "PG.ALTER_COLUMN_TYPE", "PG.DROP_CONSTRAINT":
			t.Fatalf("critical DDL rule %s must not be in the query default registry", candidate.Name())
		}
	}
	if rule == nil {
		t.Fatal("missing rule PG.DML_AFFECTED_ROWS_EXCEEDS")
	}
	if rule.Requirements() != RequiresBoth {
		t.Fatalf("requirements=%s", rule.Requirements())
	}
	if got := rule.Analyze(nil); len(got) != 0 {
		t.Fatalf("nil context issues=%#v", got)
	}
	if got := rule.Analyze(&AnalyzeContext{Statement: &parser.Statement{Kind: parser.StatementUpdate}}); len(got) != 0 {
		t.Fatalf("missing plan issues=%#v", got)
	}

	positive := dmlAffectedRowsContext(t, `UPDATE accounts SET active = false WHERE tenant_id = 7`, `{
      "Node Type":"ModifyTable", "Operation":"Update", "Schema":"public", "Relation Name":"accounts", "Alias":"accounts",
      "Plan Rows":8, "Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Schema":"public","Relation Name":"accounts","Alias":"accounts","Plan Rows":1001}]
    }`)
	issues := NewRegistry(rule).Analyze(positive)
	if len(issues) != 1 {
		t.Fatalf("unique Outer 1001 must fire even when ModifyTable PlanRows is 8: %#v", issues)
	}
	issue := issues[0]
	if issue.Rule != "PG.DML_AFFECTED_ROWS_EXCEEDS" || issue.Source != analysis.IssueSourceCombined || issue.Category != "SAFETY" || issue.Type != "DML_AFFECTED_ROWS_EXCEEDS" || issue.Severity != analysis.SeverityCritical || issue.Clause != "UPDATE" || issue.Schema != "public" || issue.Table != "accounts" || issue.Location == nil || issue.Description.Text == "" {
		t.Fatalf("stable fields=%#v", issue)
	}
	if len(issue.Suggestions) != 1 || issue.Suggestions[0].Action != nil || issue.Suggestions[0].Type != analysis.SuggestionConfiguration || issue.Suggestions[0].ID != "PG.DML_AFFECTED_ROWS_EXCEEDS.REVIEW_TARGET_SCOPE" || issue.Suggestions[0].Reason == "" {
		t.Fatalf("suggestions=%#v", issue.Suggestions)
	}
	if !strings.Contains(issue.Description.Text, "1001") || strings.Contains(strings.ToLower(issue.Description.Text), "actual affected") && !strings.Contains(strings.ToLower(issue.Description.Text), "not the actual") {
		t.Fatalf("estimate wording=%q", issue.Description.Text)
	}

	boundary := dmlAffectedRowsContext(t, `UPDATE accounts SET active = false WHERE tenant_id = 7`, `{
      "Node Type":"ModifyTable", "Operation":"Update", "Schema":"public", "Relation Name":"accounts", "Alias":"accounts",
      "Plan Rows":1000, "Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Schema":"public","Relation Name":"accounts","Alias":"accounts","Plan Rows":1000}]
    }`)
	if got := NewRegistry(rule).Analyze(boundary); len(got) != 0 {
		t.Fatalf("threshold 1000 must not fire: %#v", got)
	}
}

func TestDMLAffectedRowsExceedsUsesOuterInputNotParentOrScanSum(t *testing.T) {
	rule := dmlAffectedRowsRegistryRule(t)
	largeParent := dmlAffectedRowsContext(t, `UPDATE accounts SET active = false WHERE tenant_id = 7`, `{
      "Node Type":"ModifyTable", "Operation":"Update", "Schema":"public", "Relation Name":"accounts", "Alias":"accounts",
      "Plan Rows":5000, "Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Schema":"public","Relation Name":"accounts","Alias":"accounts","Plan Rows":1001}]
    }`)
	if got := NewRegistry(rule).Analyze(largeParent); len(got) != 1 {
		t.Fatalf("parent PlanRows 5000 must not hide Outer 1001: %#v", got)
	}

	missingRelationship := dmlAffectedRowsContext(t, `UPDATE accounts SET active = false WHERE tenant_id = 7`, `{
      "Node Type":"ModifyTable", "Operation":"Update", "Schema":"public", "Relation Name":"accounts", "Alias":"accounts",
      "Plan Rows":8, "Plans":[{"Node Type":"Seq Scan","Schema":"public","Relation Name":"accounts","Alias":"accounts","Plan Rows":1001}]
    }`)
	if got := NewRegistry(rule).Analyze(missingRelationship); len(got) != 0 {
		t.Fatalf("child without Parent Relationship must degrade: %#v", got)
	}

	summed := dmlAffectedRowsContext(t, `UPDATE accounts SET active = false WHERE tenant_id = 7`, `{
      "Node Type":"ModifyTable", "Operation":"Update", "Schema":"public", "Relation Name":"accounts", "Alias":"accounts",
      "Plan Rows":1001, "Plans":[{"Node Type":"Append","Parent Relationship":"Outer","Plan Rows":500,
        "Plans":[{"Node Type":"Seq Scan","Relation Name":"accounts","Plan Rows":400},{"Node Type":"Seq Scan","Relation Name":"accounts","Plan Rows":700}]}]
    }`)
	if got := NewRegistry(rule).Analyze(summed); len(got) != 0 {
		t.Fatalf("must use Outer Append 500, not summed scans: %#v", got)
	}

	partition := dmlAffectedRowsContext(t, `UPDATE accounts SET active = false WHERE tenant_id = 7`, `{
      "Node Type":"ModifyTable", "Operation":"Update", "Schema":"public", "Relation Name":"accounts", "Alias":"accounts",
      "Plan Rows":8, "Plans":[{"Node Type":"Append","Parent Relationship":"Outer","Plan Rows":1001,
        "Plans":[{"Node Type":"Seq Scan","Relation Name":"accounts","Plan Rows":400},{"Node Type":"Seq Scan","Relation Name":"accounts","Plan Rows":700}]}]
    }`)
	if got := NewRegistry(rule).Analyze(partition); len(got) != 1 {
		t.Fatalf("partition Append input 1001 must fire: %#v", got)
	}
}

func TestDMLAffectedRowsExceedsMissingParentRelationshipDegrades(t *testing.T) {
	rule := dmlAffectedRowsRegistryRule(t)
	ctx := dmlAffectedRowsContext(t, `UPDATE accounts SET active = false WHERE tenant_id = 7`, `{
      "Node Type":"ModifyTable", "Operation":"Update", "Schema":"public", "Relation Name":"accounts", "Alias":"accounts",
      "Plan Rows":8, "Plans":[{"Node Type":"Seq Scan","Schema":"public","Relation Name":"accounts","Alias":"accounts","Plan Rows":1001}]
    }`)
	if ctx.Plan == nil || ctx.Plan.Root == nil || len(ctx.Plan.Root.Children) != 1 || ctx.Plan.Root.Children[0].ParentRelationship != "" || ctx.Plan.Root.Children[0].PlanRows != 1001 {
		t.Fatalf("fixture must keep a present child with empty Parent Relationship: %#v", ctx.Plan.Root)
	}
	if got := NewRegistry(rule).Analyze(ctx); len(got) != 0 {
		t.Fatalf("child without Parent Relationship must degrade: %#v", got)
	}
}

func TestDMLAffectedRowsExceedsQueryBlockTargetAndDegradesUnsafeShapes(t *testing.T) {
	rule := dmlAffectedRowsRegistryRule(t)
	deleteSQL := `DELETE FROM accounts WHERE tenant_id = 7`
	deletePlan := `{
      "Node Type":"ModifyTable", "Operation":"Delete", "Schema":"public", "Relation Name":"accounts", "Alias":"accounts",
      "Plan Rows":8, "Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Schema":"public","Relation Name":"accounts","Alias":"accounts","Plan Rows":1001}]
    }`
	positive := dmlAffectedRowsContext(t, deleteSQL, deletePlan)
	issues := NewRegistry(rule).Analyze(positive)
	if len(issues) != 1 || issues[0].Clause != "DELETE" || issues[0].Table != "accounts" {
		t.Fatalf("delete issues=%#v", issues)
	}

	cte := dmlAffectedRowsContext(t, `WITH gone AS (DELETE FROM accounts WHERE tenant_id = 7 RETURNING id) SELECT count(*) FROM gone`, `{
      "Node Type":"Aggregate", "Plan Rows":1,
      "Plans":[
        {"Node Type":"ModifyTable", "Operation":"Delete", "Parent Relationship":"InitPlan", "Subplan Name":"CTE gone",
         "Schema":"public", "Relation Name":"accounts", "Alias":"accounts", "Plan Rows":8,
         "Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Schema":"public","Relation Name":"accounts","Alias":"accounts","Plan Rows":1001}]},
        {"Node Type":"CTE Scan", "Parent Relationship":"Outer", "CTE Name":"gone", "Alias":"gone", "Plan Rows":1001}
      ]
    }`)
	if got := NewRegistry(rule).Analyze(cte); len(got) != 1 || got[0].Table != "accounts" || got[0].Clause != "DELETE" {
		t.Fatalf("CTE delete issues=%#v scopes=%#v", got, cte.Statement.DMLScopes)
	}

	rootAndNestedFrom := dmlAffectedRowsContext(t, `WITH extra AS (UPDATE staging s SET name = a.name FROM accounts a WHERE s.id = a.id RETURNING s.id) UPDATE accounts SET active = false WHERE tenant_id = 7`, `{
      "Node Type":"ModifyTable", "Operation":"Update", "Schema":"public", "Relation Name":"accounts", "Alias":"accounts",
      "Plan Rows":8, "Plans":[
        {"Node Type":"ModifyTable", "Operation":"Update", "Parent Relationship":"InitPlan", "Subplan Name":"CTE extra",
         "Schema":"public", "Relation Name":"staging", "Alias":"s", "Plan Rows":1001,
         "Plans":[{"Node Type":"Nested Loop","Parent Relationship":"Outer","Plan Rows":1001}]},
        {"Node Type":"Seq Scan","Parent Relationship":"Outer","Schema":"public","Relation Name":"accounts","Alias":"accounts","Plan Rows":1001}
      ]
    }`)
	got := NewRegistry(rule).Analyze(rootAndNestedFrom)
	if len(got) != 1 || got[0].Table != "accounts" || got[0].Clause != "UPDATE" {
		t.Fatalf("root update must fire while nested UPDATE FROM degrades: %#v scopes=%#v", got, rootAndNestedFrom.Statement.DMLScopes)
	}

	for _, tc := range []struct {
		name, sql, root string
	}{
		{name: "update from", sql: `UPDATE accounts a SET active = s.active FROM staging s WHERE a.id = s.id`, root: `{"Node Type":"ModifyTable","Operation":"Update","Schema":"public","Relation Name":"accounts","Alias":"a","Plan Rows":1001,"Plans":[{"Node Type":"Nested Loop","Parent Relationship":"Outer","Plan Rows":1001}]}`},
		{name: "delete using", sql: `DELETE FROM accounts a USING staging s WHERE a.id = s.id`, root: `{"Node Type":"ModifyTable","Operation":"Delete","Schema":"public","Relation Name":"accounts","Alias":"a","Plan Rows":1001,"Plans":[{"Node Type":"Nested Loop","Parent Relationship":"Outer","Plan Rows":1001}]}`},
		{name: "nested update from only", sql: `WITH extra AS (UPDATE staging s SET name = a.name FROM accounts a WHERE s.id = a.id RETURNING s.id) SELECT * FROM extra`, root: `{"Node Type":"CTE Scan","CTE Name":"extra","Plan Rows":1001,"Plans":[{"Node Type":"ModifyTable","Operation":"Update","Parent Relationship":"InitPlan","Schema":"public","Relation Name":"staging","Alias":"s","Plan Rows":1001,"Plans":[{"Node Type":"Nested Loop","Parent Relationship":"Outer","Plan Rows":1001}]}]}`},
		{name: "insert", sql: `INSERT INTO accounts(id) SELECT id FROM staging`, root: `{"Node Type":"ModifyTable","Operation":"Insert","Schema":"public","Relation Name":"accounts","Plan Rows":1001,"Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Relation Name":"staging","Plan Rows":1001}]}`},
		{name: "select", sql: `SELECT id FROM accounts`, root: `{"Node Type":"Seq Scan","Schema":"public","Relation Name":"accounts","Plan Rows":5000}`},
		{name: "zero input", sql: `UPDATE accounts SET active = false WHERE tenant_id = 7`, root: `{"Node Type":"ModifyTable","Operation":"Update","Schema":"public","Relation Name":"accounts","Alias":"accounts","Plan Rows":0,"Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Schema":"public","Relation Name":"accounts","Alias":"accounts","Plan Rows":0}]}`},
		{name: "missing input", sql: `UPDATE accounts SET active = false WHERE tenant_id = 7`, root: `{"Node Type":"ModifyTable","Operation":"Update","Schema":"public","Relation Name":"accounts","Alias":"accounts","Plan Rows":5000}`},
		{name: "wrong operation", sql: `UPDATE accounts SET active = false WHERE tenant_id = 7`, root: `{"Node Type":"ModifyTable","Operation":"Delete","Schema":"public","Relation Name":"accounts","Alias":"accounts","Plan Rows":1001,"Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Plan Rows":1001}]}`},
		{name: "duplicate modify tables", sql: `UPDATE accounts SET active = false WHERE tenant_id = 7`, root: `{"Node Type":"Append","Plan Rows":2002,"Plans":[{"Node Type":"ModifyTable","Operation":"Update","Schema":"public","Relation Name":"accounts","Alias":"accounts","Plan Rows":1001,"Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Plan Rows":1001}]},{"Node Type":"ModifyTable","Operation":"Update","Schema":"public","Relation Name":"accounts","Alias":"accounts","Plan Rows":1001,"Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Plan Rows":1001}]}]}`},
		{name: "two write inputs", sql: `UPDATE accounts SET active = false WHERE tenant_id = 7`, root: `{"Node Type":"ModifyTable","Operation":"Update","Schema":"public","Relation Name":"accounts","Alias":"accounts","Plan Rows":1001,"Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Plan Rows":1001},{"Node Type":"Seq Scan","Parent Relationship":"Inner","Plan Rows":1001}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := dmlAffectedRowsContext(t, tc.sql, tc.root)
			if got := NewRegistry(rule).Analyze(ctx); len(got) != 0 {
				t.Fatalf("issues=%#v scopes=%#v", got, ctx.Statement.DMLScopes)
			}
		})
	}

	t.Run("unbound target", func(t *testing.T) {
		statement, err := parser.Parse(`UPDATE missing SET active = false`)
		if err != nil {
			t.Fatal(err)
		}
		ctx := &AnalyzeContext{Statement: statement, Bound: &parser.BoundStatement{Statement: statement}, Language: "en", Plan: planWithRoot(t, `{"Node Type":"ModifyTable","Operation":"Update","Relation Name":"missing","Plan Rows":1001,"Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Plan Rows":1001}]}`)}
		if got := NewRegistry(rule).Analyze(ctx); len(got) != 0 {
			t.Fatalf("issues=%#v", got)
		}
	})
}

func TestDMLAffectedRowsExceedsLanguageOverride(t *testing.T) {
	rule := dmlAffectedRowsRegistryRule(t)
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	ctx := dmlAffectedRowsContext(t, `UPDATE accounts SET active = false WHERE tenant_id = 7`, `{
      "Node Type":"ModifyTable", "Operation":"Update", "Schema":"public", "Relation Name":"accounts", "Alias":"accounts",
      "Plan Rows":8, "Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Schema":"public","Relation Name":"accounts","Alias":"accounts","Plan Rows":1001}]
    }`)
	ctx.Catalog = catalog
	english := NewRegistry(rule).Analyze(ctx)
	ctx.Language = "zh-CN"
	chinese := NewRegistry(rule).Analyze(ctx)
	ctx.Language = "zh"
	override := NewRegistry(rule).Analyze(ctx)
	if len(english) != 1 || len(chinese) != 1 || len(override) != 1 {
		t.Fatalf("localized counts en=%d zh-CN=%d zh=%d", len(english), len(chinese), len(override))
	}
	if english[0].Description.Text == "" || english[0].Description.Text == chinese[0].Description.Text || override[0].Description.Text != chinese[0].Description.Text {
		t.Fatalf("language override English=%q Chinese=%q override=%q", english[0].Description.Text, chinese[0].Description.Text, override[0].Description.Text)
	}
	if !strings.Contains(english[0].Description.Text, "1001") || strings.Contains(english[0].Description.Text, "did execute") {
		t.Fatalf("estimate wording=%q", english[0].Description.Text)
	}
}

func TestDMLAffectedRowsExceedsCustomThreshold(t *testing.T) {
	ctx := dmlAffectedRowsContext(t, `UPDATE accounts SET active = false WHERE tenant_id = 7`, `{
      "Node Type":"ModifyTable", "Operation":"Update", "Schema":"public", "Relation Name":"accounts", "Alias":"accounts",
      "Plan Rows":8, "Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Schema":"public","Relation Name":"accounts","Alias":"accounts","Plan Rows":51}]
    }`)
	if got := NewRegistry(dmlAffectedRowsExceedsRule{maximumRows: 50}).Analyze(ctx); len(got) != 1 {
		t.Fatalf("custom 51>50 issues=%#v", got)
	}
	if got := NewRegistry(dmlAffectedRowsExceedsRule{maximumRows: 51}).Analyze(ctx); len(got) != 0 {
		t.Fatalf("custom 51==51 issues=%#v", got)
	}
}

func dmlAffectedRowsRegistryRule(t *testing.T) Rule {
	t.Helper()
	for _, rule := range NewDefaultRegistry().rules {
		if rule.Name() == "PG.DML_AFFECTED_ROWS_EXCEEDS" {
			return rule
		}
	}
	t.Fatal("missing rule PG.DML_AFFECTED_ROWS_EXCEEDS")
	return nil
}

func dmlAffectedRowsContext(t *testing.T, sql, root string) *AnalyzeContext {
	t.Helper()
	statement, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	identities := []parser.RelationMetadata{
		{OID: 10, NamespaceOID: 20, Schema: "public", Name: "accounts"},
		{OID: 11, NamespaceOID: 20, Schema: "public", Name: "staging"},
	}
	bound, err := parser.Bind(statement, identities, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	return &AnalyzeContext{
		Statement: statement, Bound: bound, Language: "en",
		Relations: []*pgdb.Relation{
			{OID: 10, NamespaceOID: 20, Schema: "public", Name: "accounts", Kind: "r"},
			{OID: 11, NamespaceOID: 20, Schema: "public", Name: "staging", Kind: "r"},
		},
		Plan: planWithRoot(t, root),
	}
}
