package optimizer

import (
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestInvalidIndexRulePositiveNegativeAndMissingCatalog(t *testing.T) {
	sql := `SELECT id FROM accounts`
	invalid := []*pgdb.Relation{{
		Schema: "public", Name: "accounts",
		Indexes: []pgdb.Index{{Name: "accounts_email_idx", Valid: false, Ready: false, Live: true}},
	}}
	issue := findIssueByRule(analyzeInvalidIndex(t, sql, invalid, "en", nil), "PG.INVALID_INDEX")
	if issue == nil {
		t.Fatal("expected PG.INVALID_INDEX")
	}
	if issue.Rule != "PG.INVALID_INDEX" || issue.Type != "INVALID_INDEX" || issue.Severity != analysis.SeverityCritical || issue.Category != "SAFETY" || issue.Clause != "INDEX" || issue.Source != analysis.IssueSourceCombined || issue.Schema != "public" || issue.Table != "accounts" || issue.Column != "accounts_email_idx" || issue.Description.Text == "" {
		t.Fatalf("stable fields=%#v", issue)
	}
	assertNoExecutableAction(t, issue)

	valid := []*pgdb.Relation{{
		Schema: "public", Name: "accounts",
		Indexes: []pgdb.Index{{Name: "accounts_email_idx", Valid: true, Ready: true, Live: true}},
	}}
	if findIssueByRule(analyzeInvalidIndex(t, sql, valid, "en", nil), "PG.INVALID_INDEX") != nil {
		t.Fatal("valid indexes must not fire")
	}

	readyOnly := []*pgdb.Relation{{
		Schema: "public", Name: "accounts",
		Indexes: []pgdb.Index{{Name: "accounts_email_idx", Valid: true, Ready: false, Live: true}},
	}}
	if findIssueByRule(analyzeInvalidIndex(t, sql, readyOnly, "en", nil), "PG.INVALID_INDEX") != nil {
		t.Fatal("Valid==true must not fire even when Ready is false")
	}

	if findIssueByRule(analyzeInvalidIndex(t, sql, nil, "en", nil), "PG.INVALID_INDEX") != nil {
		t.Fatal("missing catalog must not fire")
	}
	if findIssueByRule(analyzeInvalidIndex(t, sql, []*pgdb.Relation{}, "en", nil), "PG.INVALID_INDEX") != nil {
		t.Fatal("empty catalog must not fire")
	}
	noIndexes := []*pgdb.Relation{{Schema: "public", Name: "accounts"}}
	if findIssueByRule(analyzeInvalidIndex(t, sql, noIndexes, "en", nil), "PG.INVALID_INDEX") != nil {
		t.Fatal("relations without indexes must not fire")
	}
}

func TestInvalidIndexRuleQuotedRelationAndMixedIndexes(t *testing.T) {
	sql := `SELECT id FROM "Accounts"`
	relations := []*pgdb.Relation{{
		Schema: "My Schema", Name: "Accounts",
		Indexes: []pgdb.Index{
			{Name: "accounts_ok_idx", Valid: true, Ready: true, Live: true},
			{Name: "Accounts_Email_idx", Valid: false, Ready: false, Live: true},
		},
	}}
	issue := findIssueByRule(analyzeInvalidIndex(t, sql, relations, "en", nil), "PG.INVALID_INDEX")
	if issue == nil || issue.Schema != "My Schema" || issue.Table != "Accounts" || issue.Column != "Accounts_Email_idx" {
		t.Fatalf("quoted/mixed issue=%#v", issue)
	}
	assertNoExecutableAction(t, issue)
}

func TestInvalidIndexRuleRegistryRequirementAndLanguage(t *testing.T) {
	var found Rule
	for _, rule := range NewDefaultRegistry().rules {
		if rule.Name() == "PG.INVALID_INDEX" {
			found = rule
			break
		}
	}
	if found == nil {
		t.Fatal("PG.INVALID_INDEX missing from default registry")
	}
	if found.Requirements() != RequiresMetadata {
		t.Fatalf("requirements=%s", found.Requirements())
	}

	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	relations := []*pgdb.Relation{{
		Schema: "public", Name: "accounts",
		Indexes: []pgdb.Index{{Name: "accounts_email_idx", Valid: false, Ready: false, Live: true}},
	}}
	sql := `SELECT id FROM accounts`
	english := findIssueByRule(analyzeInvalidIndex(t, sql, relations, "en", catalog), "PG.INVALID_INDEX")
	chinese := findIssueByRule(analyzeInvalidIndex(t, sql, relations, "zh-CN", catalog), "PG.INVALID_INDEX")
	override := findIssueByRule(analyzeInvalidIndex(t, sql, relations, "zh", catalog), "PG.INVALID_INDEX")
	if english == nil || chinese == nil || override == nil {
		t.Fatalf("missing issue en=%#v zh-CN=%#v zh=%#v", english, chinese, override)
	}
	if english.Description.Text == "" || english.Description.Text == chinese.Description.Text || override.Description.Text != chinese.Description.Text {
		t.Fatalf("English=%q Chinese=%q override=%q", english.Description.Text, chinese.Description.Text, override.Description.Text)
	}
	if !containsCJK(chinese.Description.Text) {
		t.Fatalf("Chinese description must contain CJK: %q", chinese.Description.Text)
	}
}

func TestInvalidIndexRuleIsDeterministic(t *testing.T) {
	relations := []*pgdb.Relation{{
		Schema: "public", Name: "accounts",
		Indexes: []pgdb.Index{{Name: "accounts_email_idx", Valid: false, Ready: false, Live: true}},
	}}
	first := analyzeInvalidIndex(t, `SELECT id FROM accounts`, relations, "en", nil)
	second := analyzeInvalidIndex(t, `SELECT id FROM accounts`, relations, "en", nil)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("unstable issues first=%#v second=%#v", first, second)
	}
}

func analyzeInvalidIndex(t *testing.T, sql string, relations []*pgdb.Relation, language string, catalog *locale.Catalog) []*analysis.Issue {
	t.Helper()
	statement, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	return NewDefaultRegistry().Analyze(&AnalyzeContext{Statement: statement, Relations: relations, Language: language, Catalog: catalog})
}
