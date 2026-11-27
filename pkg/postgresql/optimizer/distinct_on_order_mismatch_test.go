package optimizer

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestDistinctOnOrderMismatchPositiveNegativeAndBoundary(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		want bool
	}{
		{name: "leading order differs", sql: `SELECT DISTINCT ON (account_id) account_id, created_at FROM events ORDER BY created_at, account_id`, want: true},
		{name: "order omits distinct on key", sql: `SELECT DISTINCT ON (account_id) account_id, created_at FROM events ORDER BY created_at`, want: true},
		{name: "multi column prefix mismatch", sql: `SELECT DISTINCT ON (account_id, created_at) account_id, created_at FROM events ORDER BY account_id, status`, want: true},
		{name: "shorter order than distinct on", sql: `SELECT DISTINCT ON (account_id, created_at) account_id, created_at FROM events ORDER BY account_id`, want: true},
		{name: "qualified vs unqualified mismatch", sql: `SELECT DISTINCT ON (e.account_id) e.account_id FROM events e ORDER BY account_id`, want: true},
		{name: "quoted vs folded mismatch", sql: `SELECT DISTINCT ON ("AccountId") "AccountId" FROM events ORDER BY accountid`, want: true},
		{name: "nested derived mismatch", sql: `SELECT s.account_id FROM (SELECT DISTINCT ON (account_id) account_id, created_at FROM events ORDER BY created_at) s`, want: true},
		{name: "matching prefix with extra tie breaker", sql: `SELECT DISTINCT ON (account_id) account_id, created_at FROM events ORDER BY account_id DESC, created_at`, want: false},
		{name: "matching prefix without extra keys", sql: `SELECT DISTINCT ON (account_id) account_id FROM events ORDER BY account_id`, want: false},
		{name: "folded identifiers match", sql: `SELECT DISTINCT ON (Account_Id) Account_Id FROM events ORDER BY account_id DESC`, want: false},
		{name: "multi column matching prefix", sql: `SELECT DISTINCT ON (account_id, created_at) account_id, created_at, status FROM events ORDER BY account_id, created_at, status`, want: false},
		{name: "whitespace collapsed match", sql: `SELECT DISTINCT ON (lower(  email  )) email FROM events ORDER BY lower(email)`, want: false},
		{name: "quoted identifiers match", sql: `SELECT DISTINCT ON ("AccountId") "AccountId" FROM events ORDER BY "AccountId" DESC`, want: false},
		{name: "no order by is a different rule", sql: `SELECT DISTINCT ON (account_id) account_id FROM events`, want: false},
		{name: "plain distinct", sql: `SELECT DISTINCT account_id FROM events ORDER BY account_id`, want: false},
		{name: "no distinct", sql: `SELECT account_id FROM events ORDER BY created_at`, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			issues := analyzeDistinctOnMismatch(t, tc.sql, "en", nil)
			issue := findIssueByRule(issues, "PG.DISTINCT_ON_ORDER_MISMATCH")
			if (issue != nil) != tc.want {
				t.Fatalf("found=%v issues=%#v", issue != nil, issues)
			}
			if issue == nil {
				if findIssueByRule(issues, "PG.DISTINCT_ON_WITHOUT_ORDER") != nil && strings.Contains(strings.ToUpper(tc.sql), "ORDER BY") {
					t.Fatalf("mismatch SQL must not fall back to WITHOUT_ORDER: %#v", issues)
				}
				return
			}
			assertDistinctOnMismatchIssue(t, issue)
		})
	}
}

func TestDistinctOnOrderMismatchStableFieldsNoActionAndASTRequirement(t *testing.T) {
	var found Rule
	for _, rule := range NewDefaultRegistry().rules {
		if rule.Name() == "PG.DISTINCT_ON_ORDER_MISMATCH" {
			found = rule
			break
		}
	}
	if found == nil {
		t.Fatal("PG.DISTINCT_ON_ORDER_MISMATCH missing from default registry")
	}
	if found.Requirements() != RequiresAST {
		t.Fatalf("requirements=%s", found.Requirements())
	}
	issues := analyzeDistinctOnMismatch(t, `SELECT DISTINCT ON (account_id) account_id, created_at FROM events ORDER BY created_at`, "en", nil)
	issue := findIssueByRule(issues, "PG.DISTINCT_ON_ORDER_MISMATCH")
	if issue == nil {
		t.Fatalf("issues=%#v", issues)
	}
	assertDistinctOnMismatchIssue(t, issue)
}

func TestDistinctOnOrderMismatchLanguageOverride(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	sql := `SELECT DISTINCT ON (account_id) account_id, created_at FROM events ORDER BY created_at`
	english := findIssueByRule(analyzeDistinctOnMismatch(t, sql, "en", catalog), "PG.DISTINCT_ON_ORDER_MISMATCH")
	chinese := findIssueByRule(analyzeDistinctOnMismatch(t, sql, "zh-CN", catalog), "PG.DISTINCT_ON_ORDER_MISMATCH")
	override := findIssueByRule(analyzeDistinctOnMismatch(t, sql, "zh", catalog), "PG.DISTINCT_ON_ORDER_MISMATCH")
	if english == nil || chinese == nil || override == nil {
		t.Fatalf("missing issue en=%#v zh-CN=%#v zh=%#v", english, chinese, override)
	}
	if english.Description.Text == "" || english.Description.Text == chinese.Description.Text || override.Description.Text != chinese.Description.Text {
		t.Fatalf("English=%q Chinese=%q override=%q", english.Description.Text, chinese.Description.Text, override.Description.Text)
	}
	if !containsCJK(chinese.Description.Text) {
		t.Fatalf("Chinese description must contain CJK: %q", chinese.Description.Text)
	}
	assertDistinctOnMismatchIssue(t, english)
	assertDistinctOnMismatchIssue(t, chinese)
}

func TestDistinctOnOrderMismatchIsDeterministic(t *testing.T) {
	sql := `SELECT DISTINCT ON (account_id) account_id, created_at FROM events ORDER BY created_at, account_id`
	first := analyzeDistinctOnMismatch(t, sql, "en", nil)
	second := analyzeDistinctOnMismatch(t, sql, "en", nil)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("unstable issues first=%#v second=%#v", first, second)
	}
}

func analyzeDistinctOnMismatch(t *testing.T, sql, language string, catalog *locale.Catalog) []*analysis.Issue {
	t.Helper()
	statement, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	return NewDefaultRegistry().Analyze(&AnalyzeContext{Statement: statement, Language: language, Catalog: catalog})
}

func assertDistinctOnMismatchIssue(t *testing.T, issue *analysis.Issue) {
	t.Helper()
	if issue.Rule != "PG.DISTINCT_ON_ORDER_MISMATCH" || issue.Type != "DISTINCT_ON_ORDER_MISMATCH" || issue.Severity != analysis.SeverityCritical || issue.Category != "CORRECTNESS" || issue.Clause != "DISTINCT_ON" || issue.Source != analysis.IssueSourceAST || issue.Description.Text == "" {
		t.Fatalf("stable fields=%#v", issue)
	}
	assertNoExecutableAction(t, issue)
}
