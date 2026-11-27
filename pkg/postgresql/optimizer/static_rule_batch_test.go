package optimizer_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql"
)

func TestAdditionalStaticRulesPositiveNegativeAndBoundaryCases(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)

	tests := []struct {
		name         string
		sql          string
		rule         string
		want         bool
		wantSeverity analysis.Severity
	}{
		{name: "null equality", sql: "SELECT id FROM accounts WHERE deleted_at = NULL", rule: "PG.NULL_COMPARISON", want: true, wantSeverity: analysis.SeverityCritical},
		{name: "null reversed inequality", sql: "SELECT id FROM accounts WHERE NULL <> deleted_at", rule: "PG.NULL_COMPARISON", want: true, wantSeverity: analysis.SeverityCritical},
		{name: "null is null negative", sql: "SELECT id FROM accounts WHERE deleted_at IS NULL", rule: "PG.NULL_COMPARISON"},
		{name: "null string negative", sql: "SELECT id FROM accounts WHERE deleted_at = 'NULL'", rule: "PG.NULL_COMPARISON"},
		{name: "projection null comparison negative", sql: "SELECT deleted_at = NULL FROM accounts WHERE id = 1", rule: "PG.NULL_COMPARISON"},
		{name: "limit without order", sql: "SELECT id FROM accounts LIMIT 10", rule: "PG.LIMIT_WITHOUT_ORDER", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "fetch without order", sql: "SELECT id FROM accounts FETCH FIRST 10 ROWS ONLY", rule: "PG.LIMIT_WITHOUT_ORDER", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "limit with order negative", sql: "SELECT id FROM accounts ORDER BY id LIMIT 10", rule: "PG.LIMIT_WITHOUT_ORDER"},
		{name: "limit all boundary", sql: "SELECT id FROM accounts LIMIT ALL", rule: "PG.LIMIT_WITHOUT_ORDER"},
		{name: "limit exceeds", sql: "SELECT id FROM accounts ORDER BY id LIMIT 10001", rule: "PG.LIMIT_EXCEEDS", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "limit exceeds int32 boundary", sql: "SELECT id FROM accounts ORDER BY id LIMIT 10000000000", rule: "PG.LIMIT_EXCEEDS", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "limit at threshold", sql: "SELECT id FROM accounts ORDER BY id LIMIT 10000", rule: "PG.LIMIT_EXCEEDS"},
		{name: "large offset warning", sql: "SELECT id FROM accounts ORDER BY id LIMIT 10 OFFSET 50001", rule: "PG.LARGE_OFFSET", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "large offset error", sql: "SELECT id FROM accounts ORDER BY id LIMIT 10 OFFSET 500001", rule: "PG.LARGE_OFFSET", want: true, wantSeverity: analysis.SeverityError},
		{name: "offset at threshold", sql: "SELECT id FROM accounts ORDER BY id LIMIT 10 OFFSET 50000", rule: "PG.LARGE_OFFSET"},
		{name: "for update", sql: "SELECT id FROM accounts WHERE id = 1 FOR UPDATE", rule: "PG.ROW_LOCKING", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "for share boundary", sql: "SELECT id FROM accounts WHERE id = 1 FOR SHARE NOWAIT", rule: "PG.ROW_LOCKING", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "no row lock", sql: "SELECT id FROM accounts WHERE id = 1", rule: "PG.ROW_LOCKING"},
		{name: "insert values without columns", sql: "INSERT INTO accounts VALUES (1, 'active')", rule: "PG.INSERT_WITHOUT_COLUMNS", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "insert select without columns", sql: "INSERT INTO accounts SELECT id, status FROM staging", rule: "PG.INSERT_WITHOUT_COLUMNS", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "insert explicit columns", sql: "INSERT INTO accounts(id, status) VALUES (1, 'active')", rule: "PG.INSERT_WITHOUT_COLUMNS"},
		{name: "insert default values boundary", sql: "INSERT INTO accounts DEFAULT VALUES", rule: "PG.INSERT_WITHOUT_COLUMNS"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, analyzeErr := agent.AnalyzeStatic(context.Background(), tt.sql)
			if analyzeErr != nil {
				t.Fatal(analyzeErr)
			}
			issue := findRuleIssue(result.Issues, tt.rule)
			if (issue != nil) != tt.want {
				t.Fatalf("rule %s found=%v issues=%#v", tt.rule, issue != nil, result.Issues)
			}
			if issue == nil {
				return
			}
			if issue.Source != analysis.IssueSourceAST || issue.Severity != tt.wantSeverity || issue.Description.Text == "" || issue.Location == nil {
				t.Fatalf("semantic fields=%#v", issue)
			}
			for _, suggestion := range issue.Suggestions {
				if suggestion.Action != nil {
					t.Fatalf("static advisory must not emit an unproven executable rewrite: %#v", suggestion)
				}
			}
		})
	}
}

func TestAdditionalStaticRulesChineseTranslations(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)

	tests := []struct {
		rule string
		sql  string
	}{
		{rule: "PG.NULL_COMPARISON", sql: "SELECT id FROM accounts WHERE deleted_at = NULL"},
		{rule: "PG.LIMIT_WITHOUT_ORDER", sql: "SELECT id FROM accounts LIMIT 10"},
		{rule: "PG.LIMIT_EXCEEDS", sql: "SELECT id FROM accounts ORDER BY id LIMIT 10001"},
		{rule: "PG.LARGE_OFFSET", sql: "SELECT id FROM accounts ORDER BY id LIMIT 10 OFFSET 50001"},
		{rule: "PG.ROW_LOCKING", sql: "SELECT id FROM accounts FOR UPDATE"},
		{rule: "PG.INSERT_WITHOUT_COLUMNS", sql: "INSERT INTO accounts VALUES (1, 'active')"},
	}
	for _, tt := range tests {
		t.Run(tt.rule, func(t *testing.T) {
			english, englishErr := agent.AnalyzeStatic(context.Background(), tt.sql, analysis.WithLanguage("en"))
			if englishErr != nil {
				t.Fatal(englishErr)
			}
			chinese, chineseErr := agent.AnalyzeStatic(context.Background(), tt.sql, analysis.WithLanguage("zh-CN"))
			if chineseErr != nil {
				t.Fatal(chineseErr)
			}
			enIssue, zhIssue := findRuleIssue(english.Issues, tt.rule), findRuleIssue(chinese.Issues, tt.rule)
			if enIssue == nil || zhIssue == nil || enIssue.Description.Text == zhIssue.Description.Text || zhIssue.Description.Text == "" {
				t.Fatalf("English=%#v Chinese=%#v", enIssue, zhIssue)
			}
		})
	}
}

func TestPredicateStaticRulesPositiveNegativeAndBoundaryCases(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)

	inValues := func(count int) string {
		return strings.TrimSuffix(strings.Repeat("1,", count), ",")
	}
	tests := []struct {
		name         string
		sql          string
		rule         string
		want         bool
		wantSeverity analysis.Severity
	}{
		{name: "IN list exceeds", sql: "SELECT id FROM accounts WHERE id IN (" + inValues(101) + ")", rule: "PG.IN_LIST_TOO_LARGE", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "IN list threshold", sql: "SELECT id FROM accounts WHERE id IN (" + inValues(100) + ")", rule: "PG.IN_LIST_TOO_LARGE"},
		{name: "IN subquery no filter", sql: "SELECT id FROM accounts WHERE owner_id IN (SELECT owner_id FROM owners)", rule: "PG.IN_SUBQUERY_WITHOUT_WHERE", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "IN subquery filtered", sql: "SELECT id FROM accounts WHERE owner_id IN (SELECT owner_id FROM owners WHERE active)", rule: "PG.IN_SUBQUERY_WITHOUT_WHERE"},
		{name: "IN constant subquery boundary", sql: "SELECT id FROM accounts WHERE owner_id IN (SELECT 1)", rule: "PG.IN_SUBQUERY_WITHOUT_WHERE"},
		{name: "leading percent LIKE", sql: "SELECT id FROM accounts WHERE email LIKE '%@example.com'", rule: "PG.LEADING_WILDCARD_LIKE", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "leading underscore ILIKE", sql: "SELECT id FROM accounts WHERE code ILIKE '_admin'", rule: "PG.LEADING_WILDCARD_LIKE", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "trailing wildcard negative", sql: "SELECT id FROM accounts WHERE email LIKE 'admin%'", rule: "PG.LEADING_WILDCARD_LIKE"},
		{name: "escaped leading wildcard boundary", sql: `SELECT id FROM accounts WHERE code LIKE E'\\%admin'`, rule: "PG.LEADING_WILDCARD_LIKE"},
		{name: "LIKE no wildcard", sql: "SELECT id FROM accounts WHERE email LIKE 'admin@example.com'", rule: "PG.LIKE_WITHOUT_WILDCARD", want: true, wantSeverity: analysis.SeverityNotice},
		{name: "ILIKE no wildcard", sql: "SELECT id FROM accounts WHERE email ILIKE 'ADMIN'", rule: "PG.LIKE_WITHOUT_WILDCARD", want: true, wantSeverity: analysis.SeverityNotice},
		{name: "LIKE wildcard negative", sql: "SELECT id FROM accounts WHERE email LIKE 'admin%'", rule: "PG.LIKE_WITHOUT_WILDCARD"},
		{name: "constant true predicate", sql: "SELECT id FROM accounts WHERE 1 = 1", rule: "PG.CONSTANT_PREDICATE", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "constant false DML predicate", sql: "DELETE FROM accounts WHERE 1 = 0", rule: "PG.CONSTANT_PREDICATE", want: true, wantSeverity: analysis.SeverityCritical},
		{name: "projection constant comparison negative", sql: "SELECT 1 = 1 FROM accounts WHERE id = 1", rule: "PG.CONSTANT_PREDICATE"},
		{name: "column comparison negative", sql: "SELECT id FROM accounts WHERE id = 1", rule: "PG.CONSTANT_PREDICATE"},
		{name: "padded string literal", sql: "SELECT id FROM accounts WHERE status = ' active '", rule: "PG.STRING_LITERAL_PADDING", want: true, wantSeverity: analysis.SeverityNotice},
		{name: "ordinary string literal", sql: "SELECT id FROM accounts WHERE status = 'active'", rule: "PG.STRING_LITERAL_PADDING"},
		{name: "projection padded string", sql: "SELECT ' active ' FROM accounts WHERE id = 1", rule: "PG.STRING_LITERAL_PADDING", want: true, wantSeverity: analysis.SeverityNotice},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, analyzeErr := agent.AnalyzeStatic(context.Background(), tt.sql)
			if analyzeErr != nil {
				t.Fatal(analyzeErr)
			}
			issue := findRuleIssue(result.Issues, tt.rule)
			if (issue != nil) != tt.want {
				t.Fatalf("rule %s found=%v issues=%#v", tt.rule, issue != nil, result.Issues)
			}
			if issue != nil && (issue.Source != analysis.IssueSourceAST || issue.Severity != tt.wantSeverity || issue.Location == nil || issue.Description.Text == "") {
				t.Fatalf("semantic fields=%#v", issue)
			}
		})
	}
}

func TestPredicateStaticRulesChineseTranslations(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	tests := []struct {
		rule string
		sql  string
	}{
		{rule: "PG.IN_LIST_TOO_LARGE", sql: "SELECT id FROM accounts WHERE id IN (" + strings.TrimSuffix(strings.Repeat("1,", 101), ",") + ")"},
		{rule: "PG.IN_SUBQUERY_WITHOUT_WHERE", sql: "SELECT id FROM accounts WHERE owner_id IN (SELECT owner_id FROM owners)"},
		{rule: "PG.LEADING_WILDCARD_LIKE", sql: "SELECT id FROM accounts WHERE email LIKE '%admin'"},
		{rule: "PG.LIKE_WITHOUT_WILDCARD", sql: "SELECT id FROM accounts WHERE email LIKE 'admin'"},
		{rule: "PG.CONSTANT_PREDICATE", sql: "SELECT id FROM accounts WHERE 1 = 1"},
		{rule: "PG.STRING_LITERAL_PADDING", sql: "SELECT id FROM accounts WHERE status = ' active'"},
	}
	for _, tt := range tests {
		t.Run(tt.rule, func(t *testing.T) {
			english, englishErr := agent.AnalyzeStatic(context.Background(), tt.sql, analysis.WithLanguage("en"))
			if englishErr != nil {
				t.Fatal(englishErr)
			}
			chinese, chineseErr := agent.AnalyzeStatic(context.Background(), tt.sql, analysis.WithLanguage("zh"))
			if chineseErr != nil {
				t.Fatal(chineseErr)
			}
			enIssue, zhIssue := findRuleIssue(english.Issues, tt.rule), findRuleIssue(chinese.Issues, tt.rule)
			if enIssue == nil || zhIssue == nil || enIssue.Description.Text == zhIssue.Description.Text || zhIssue.Description.Text == "" {
				t.Fatalf("English=%#v Chinese=%#v", enIssue, zhIssue)
			}
		})
	}
}

func TestGroupingOrderingAndStatementStaticRules(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)

	longSQL := "SELECT id FROM accounts WHERE id = 1 /*" + strings.Repeat("x", 2050) + "*/"
	tests := []struct {
		name         string
		sql          string
		rule         string
		want         bool
		wantSeverity analysis.Severity
	}{
		{name: "SQL length exceeds", sql: longSQL, rule: "PG.SQL_TOO_LONG", want: true, wantSeverity: analysis.SeverityNotice},
		{name: "ordinary SQL length", sql: "SELECT id FROM accounts WHERE id = 1", rule: "PG.SQL_TOO_LONG"},
		{name: "group notice boundary", sql: "SELECT a, b, c, count(*) FROM metrics GROUP BY a, b, c", rule: "PG.GROUP_BY_TOO_MANY", want: true, wantSeverity: analysis.SeverityNotice},
		{name: "group warning boundary", sql: "SELECT a, b, c, d, e, count(*) FROM metrics GROUP BY a, b, c, d, e", rule: "PG.GROUP_BY_TOO_MANY", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "group below boundary", sql: "SELECT a, b, count(*) FROM metrics GROUP BY a, b", rule: "PG.GROUP_BY_TOO_MANY"},
		{name: "order notice boundary", sql: "SELECT a, b, c FROM metrics ORDER BY a, b, c", rule: "PG.ORDER_BY_TOO_MANY", want: true, wantSeverity: analysis.SeverityNotice},
		{name: "order warning boundary", sql: "SELECT a, b, c, d, e FROM metrics ORDER BY a, b, c, d, e", rule: "PG.ORDER_BY_TOO_MANY", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "order below boundary", sql: "SELECT a, b FROM metrics ORDER BY a, b", rule: "PG.ORDER_BY_TOO_MANY"},
		{name: "group function", sql: "SELECT lower(region), count(*) FROM metrics GROUP BY lower(region)", rule: "PG.GROUP_BY_EXPRESSION", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "group arithmetic", sql: "SELECT amount + tax, count(*) FROM metrics GROUP BY amount + tax", rule: "PG.GROUP_BY_EXPRESSION", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "group column negative", sql: "SELECT region, count(*) FROM metrics GROUP BY region", rule: "PG.GROUP_BY_EXPRESSION"},
		{name: "order function", sql: "SELECT region FROM metrics ORDER BY lower(region)", rule: "PG.ORDER_BY_EXPRESSION", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "order arithmetic", sql: "SELECT amount FROM metrics ORDER BY amount + tax", rule: "PG.ORDER_BY_EXPRESSION", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "order column negative", sql: "SELECT region FROM metrics ORDER BY region", rule: "PG.ORDER_BY_EXPRESSION"},
		{name: "order random", sql: "SELECT id FROM metrics ORDER BY random()", rule: "PG.ORDER_BY_RANDOM", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "random projection negative", sql: "SELECT random() FROM metrics ORDER BY id", rule: "PG.ORDER_BY_RANDOM"},
		{name: "group ordinal", sql: "SELECT region, count(*) FROM metrics GROUP BY 1", rule: "PG.GROUP_BY_CONSTANT_OR_ORDINAL", want: true, wantSeverity: analysis.SeverityNotice},
		{name: "group explicit column", sql: "SELECT region, count(*) FROM metrics GROUP BY region", rule: "PG.GROUP_BY_CONSTANT_OR_ORDINAL"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, analyzeErr := agent.AnalyzeStatic(context.Background(), tt.sql)
			if analyzeErr != nil {
				t.Fatal(analyzeErr)
			}
			issue := findRuleIssue(result.Issues, tt.rule)
			if (issue != nil) != tt.want {
				t.Fatalf("rule %s found=%v issues=%#v", tt.rule, issue != nil, result.Issues)
			}
			if issue != nil && (issue.Source != analysis.IssueSourceAST || issue.Severity != tt.wantSeverity || issue.Location == nil || issue.Description.Text == "") {
				t.Fatalf("semantic fields=%#v", issue)
			}
		})
	}
}

func TestGroupingOrderingAndStatementRulesChineseTranslations(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	tests := []struct {
		rule string
		sql  string
	}{
		{rule: "PG.SQL_TOO_LONG", sql: "SELECT 1 /*" + strings.Repeat("x", 2050) + "*/"},
		{rule: "PG.GROUP_BY_TOO_MANY", sql: "SELECT a, b, c, count(*) FROM metrics GROUP BY a, b, c"},
		{rule: "PG.ORDER_BY_TOO_MANY", sql: "SELECT a, b, c FROM metrics ORDER BY a, b, c"},
		{rule: "PG.GROUP_BY_EXPRESSION", sql: "SELECT lower(region), count(*) FROM metrics GROUP BY lower(region)"},
		{rule: "PG.ORDER_BY_EXPRESSION", sql: "SELECT region FROM metrics ORDER BY lower(region)"},
		{rule: "PG.ORDER_BY_RANDOM", sql: "SELECT id FROM metrics ORDER BY random()"},
		{rule: "PG.GROUP_BY_CONSTANT_OR_ORDINAL", sql: "SELECT region, count(*) FROM metrics GROUP BY 1"},
	}
	for _, tt := range tests {
		t.Run(tt.rule, func(t *testing.T) {
			english, englishErr := agent.AnalyzeStatic(context.Background(), tt.sql, analysis.WithLanguage("en"))
			if englishErr != nil {
				t.Fatal(englishErr)
			}
			chinese, chineseErr := agent.AnalyzeStatic(context.Background(), tt.sql, analysis.WithLanguage("zh-CN"))
			if chineseErr != nil {
				t.Fatal(chineseErr)
			}
			enIssue, zhIssue := findRuleIssue(english.Issues, tt.rule), findRuleIssue(chinese.Issues, tt.rule)
			if enIssue == nil || zhIssue == nil || enIssue.Description.Text == zhIssue.Description.Text || zhIssue.Description.Text == "" {
				t.Fatalf("English=%#v Chinese=%#v", enIssue, zhIssue)
			}
		})
	}
}

func TestSubqueryRelationAndDMLStaticRules(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)

	cteSQL := func(count int) string {
		parts := make([]string, count)
		for i := range parts {
			parts[i] = fmt.Sprintf("q%d AS (SELECT %d)", i, i)
		}
		return "WITH " + strings.Join(parts, ", ") + " SELECT 1"
	}
	tests := []struct {
		name         string
		sql          string
		rule         string
		want         bool
		wantSeverity analysis.Severity
	}{
		{name: "subquery count exceeds", sql: cteSQL(11), rule: "PG.SUBQUERY_COUNT_EXCEEDS", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "subquery count threshold", sql: cteSQL(10), rule: "PG.SUBQUERY_COUNT_EXCEEDS"},
		{name: "subquery depth exceeds", sql: "SELECT id FROM (SELECT id FROM (SELECT id FROM (SELECT id FROM (SELECT id FROM accounts) q4) q3) q2) q1", rule: "PG.SUBQUERY_DEPTH_EXCEEDS", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "subquery depth threshold", sql: "SELECT id FROM (SELECT id FROM (SELECT id FROM (SELECT id FROM accounts) q3) q2) q1", rule: "PG.SUBQUERY_DEPTH_EXCEEDS"},
		{name: "scalar predicate subquery", sql: "SELECT id FROM accounts WHERE balance > (SELECT avg(balance) FROM accounts)", rule: "PG.SCALAR_SUBQUERY_PREDICATE", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "scalar projection negative", sql: "SELECT (SELECT count(*) FROM events) FROM accounts", rule: "PG.SCALAR_SUBQUERY_PREDICATE"},
		{name: "NOT IN subquery", sql: "SELECT id FROM accounts WHERE owner_id NOT IN (SELECT owner_id FROM suspended_owners)", rule: "PG.NOT_IN_SUBQUERY_NULL_SEMANTICS", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "IN subquery negative", sql: "SELECT id FROM accounts WHERE owner_id IN (SELECT owner_id FROM owners)", rule: "PG.NOT_IN_SUBQUERY_NULL_SEMANTICS"},
		{name: "NOT IN list negative", sql: "SELECT id FROM accounts WHERE owner_id NOT IN (1, 2)", rule: "PG.NOT_IN_SUBQUERY_NULL_SEMANTICS"},
		{name: "too many relations", sql: "SELECT a.id FROM a, b, c, d WHERE a.id = b.id AND b.id = c.id AND c.id = d.id", rule: "PG.TOO_MANY_RELATIONS", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "relation threshold", sql: "SELECT a.id FROM a, b, c WHERE a.id = b.id AND b.id = c.id", rule: "PG.TOO_MANY_RELATIONS"},
		{name: "repeated relation", sql: "SELECT a.id FROM accounts a JOIN accounts b ON b.parent_id = a.id", rule: "PG.REPEATED_RELATION", want: true, wantSeverity: analysis.SeverityNotice},
		{name: "same relation nested blocks negative", sql: "SELECT a.id FROM accounts a WHERE EXISTS (SELECT 1 FROM accounts b WHERE b.parent_id = a.id)", rule: "PG.REPEATED_RELATION"},
		{name: "update from", sql: "UPDATE accounts a SET status = s.status FROM staging s WHERE a.id = s.id", rule: "PG.MULTI_RELATION_DML", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "delete using", sql: "DELETE FROM accounts a USING stale s WHERE a.id = s.id", rule: "PG.MULTI_RELATION_DML", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "simple update negative", sql: "UPDATE accounts SET status = 'active' WHERE id = 1", rule: "PG.MULTI_RELATION_DML"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, analyzeErr := agent.AnalyzeStatic(context.Background(), tt.sql)
			if analyzeErr != nil {
				t.Fatal(analyzeErr)
			}
			issue := findRuleIssue(result.Issues, tt.rule)
			if (issue != nil) != tt.want {
				t.Fatalf("rule %s found=%v issues=%#v", tt.rule, issue != nil, result.Issues)
			}
			if issue != nil && (issue.Source != analysis.IssueSourceAST || issue.Severity != tt.wantSeverity || issue.Location == nil || issue.Description.Text == "") {
				t.Fatalf("semantic fields=%#v", issue)
			}
		})
	}
}

func TestSubqueryRelationAndDMLRulesChineseTranslations(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	tests := []struct {
		rule string
		sql  string
	}{
		{rule: "PG.SUBQUERY_COUNT_EXCEEDS", sql: "WITH q1 AS (SELECT 1), q2 AS (SELECT 2), q3 AS (SELECT 3), q4 AS (SELECT 4), q5 AS (SELECT 5), q6 AS (SELECT 6), q7 AS (SELECT 7), q8 AS (SELECT 8), q9 AS (SELECT 9), q10 AS (SELECT 10), q11 AS (SELECT 11) SELECT 1"},
		{rule: "PG.SUBQUERY_DEPTH_EXCEEDS", sql: "SELECT id FROM (SELECT id FROM (SELECT id FROM (SELECT id FROM (SELECT id FROM accounts) q4) q3) q2) q1"},
		{rule: "PG.SCALAR_SUBQUERY_PREDICATE", sql: "SELECT id FROM accounts WHERE balance > (SELECT avg(balance) FROM accounts)"},
		{rule: "PG.NOT_IN_SUBQUERY_NULL_SEMANTICS", sql: "SELECT id FROM accounts WHERE owner_id NOT IN (SELECT owner_id FROM suspended_owners)"},
		{rule: "PG.TOO_MANY_RELATIONS", sql: "SELECT a.id FROM a, b, c, d"},
		{rule: "PG.REPEATED_RELATION", sql: "SELECT a.id FROM accounts a JOIN accounts b ON b.parent_id = a.id"},
		{rule: "PG.MULTI_RELATION_DML", sql: "UPDATE accounts a SET status = s.status FROM staging s WHERE a.id = s.id"},
	}
	for _, tt := range tests {
		t.Run(tt.rule, func(t *testing.T) {
			english, englishErr := agent.AnalyzeStatic(context.Background(), tt.sql, analysis.WithLanguage("en"))
			if englishErr != nil {
				t.Fatal(englishErr)
			}
			chinese, chineseErr := agent.AnalyzeStatic(context.Background(), tt.sql, analysis.WithLanguage("zh"))
			if chineseErr != nil {
				t.Fatal(chineseErr)
			}
			enIssue, zhIssue := findRuleIssue(english.Issues, tt.rule), findRuleIssue(chinese.Issues, tt.rule)
			if enIssue == nil || zhIssue == nil || enIssue.Description.Text == zhIssue.Description.Text || zhIssue.Description.Text == "" {
				t.Fatalf("English=%#v Chinese=%#v", enIssue, zhIssue)
			}
		})
	}
}

func TestInsertNullSetAndMergeStaticRules(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)

	insertRows := func(count int) string {
		rows := make([]string, count)
		for i := range rows {
			rows[i] = fmt.Sprintf("(%d)", i)
		}
		return "INSERT INTO events(id) VALUES " + strings.Join(rows, ",")
	}
	tests := []struct {
		name         string
		sql          string
		rule         string
		want         bool
		wantSeverity analysis.Severity
	}{
		{name: "NOT IN list contains NULL", sql: "SELECT id FROM accounts WHERE id NOT IN (1, NULL)", rule: "PG.NOT_IN_LIST_CONTAINS_NULL", want: true, wantSeverity: analysis.SeverityCritical},
		{name: "explicit NOT wrapper boundary", sql: "SELECT id FROM accounts WHERE NOT (id IN (1, NULL))", rule: "PG.NOT_IN_LIST_CONTAINS_NULL", want: true, wantSeverity: analysis.SeverityCritical},
		{name: "IN list NULL negative", sql: "SELECT id FROM accounts WHERE id IN (1, NULL)", rule: "PG.NOT_IN_LIST_CONTAINS_NULL"},
		{name: "NOT IN list without NULL", sql: "SELECT id FROM accounts WHERE id NOT IN (1, 2)", rule: "PG.NOT_IN_LIST_CONTAINS_NULL"},
		{name: "INSERT row width mismatch", sql: "INSERT INTO accounts(id, status) VALUES (1)", rule: "PG.INSERT_VALUE_COUNT_MISMATCH", want: true, wantSeverity: analysis.SeverityCritical},
		{name: "later INSERT row mismatch", sql: "INSERT INTO accounts(id, status) VALUES (1, 'active'), (2)", rule: "PG.INSERT_VALUE_COUNT_MISMATCH", want: true, wantSeverity: analysis.SeverityCritical},
		{name: "INSERT row width matches", sql: "INSERT INTO accounts(id, status) VALUES (1, 'active'), (2, 'disabled')", rule: "PG.INSERT_VALUE_COUNT_MISMATCH"},
		{name: "INSERT SELECT output unknown boundary", sql: "INSERT INTO accounts(id, status) SELECT id, status FROM staging", rule: "PG.INSERT_VALUE_COUNT_MISMATCH"},
		{name: "INSERT rows exceed", sql: insertRows(1001), rule: "PG.INSERT_TOO_MANY_ROWS", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "INSERT rows threshold", sql: insertRows(1000), rule: "PG.INSERT_TOO_MANY_ROWS"},
		{name: "ON CONFLICT update", sql: "INSERT INTO accounts(id, status) VALUES (1, 'active') ON CONFLICT (id) DO UPDATE SET status = excluded.status", rule: "PG.ON_CONFLICT_UPDATE", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "ON CONFLICT nothing negative", sql: "INSERT INTO accounts(id, status) VALUES (1, 'active') ON CONFLICT (id) DO NOTHING", rule: "PG.ON_CONFLICT_UPDATE"},
		{name: "ordinary INSERT conflict negative", sql: "INSERT INTO accounts(id, status) VALUES (1, 'active')", rule: "PG.ON_CONFLICT_UPDATE"},
		{name: "MERGE statement", sql: "MERGE INTO accounts a USING staging s ON a.id = s.id WHEN MATCHED THEN UPDATE SET status = s.status WHEN NOT MATCHED THEN INSERT (id, status) VALUES (s.id, s.status)", rule: "PG.MERGE_STATEMENT", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "ordinary UPDATE merge negative", sql: "UPDATE accounts SET status = 'active' WHERE id = 1", rule: "PG.MERGE_STATEMENT"},
		{name: "UNION deduplication", sql: "SELECT id FROM active_accounts UNION SELECT id FROM archived_accounts", rule: "PG.SET_OPERATION_DEDUPLICATION", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "INTERSECT deduplication", sql: "SELECT id FROM active_accounts INTERSECT SELECT id FROM archived_accounts", rule: "PG.SET_OPERATION_DEDUPLICATION", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "UNION ALL negative", sql: "SELECT id FROM active_accounts UNION ALL SELECT id FROM archived_accounts", rule: "PG.SET_OPERATION_DEDUPLICATION"},
		{name: "EXCEPT ALL negative", sql: "SELECT id FROM active_accounts EXCEPT ALL SELECT id FROM archived_accounts", rule: "PG.SET_OPERATION_DEDUPLICATION"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, analyzeErr := agent.AnalyzeStatic(context.Background(), tt.sql)
			if analyzeErr != nil {
				t.Fatal(analyzeErr)
			}
			issue := findRuleIssue(result.Issues, tt.rule)
			if (issue != nil) != tt.want {
				t.Fatalf("rule %s found=%v issues=%#v", tt.rule, issue != nil, result.Issues)
			}
			if issue != nil && (issue.Source != analysis.IssueSourceAST || issue.Severity != tt.wantSeverity || issue.Location == nil || issue.Description.Text == "") {
				t.Fatalf("semantic fields=%#v", issue)
			}
		})
	}
}

func TestInsertNullSetAndMergeRulesChineseTranslations(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	tests := []struct {
		rule string
		sql  string
	}{
		{rule: "PG.NOT_IN_LIST_CONTAINS_NULL", sql: "SELECT id FROM accounts WHERE id NOT IN (1, NULL)"},
		{rule: "PG.INSERT_VALUE_COUNT_MISMATCH", sql: "INSERT INTO accounts(id, status) VALUES (1)"},
		{rule: "PG.INSERT_TOO_MANY_ROWS", sql: "INSERT INTO events(id) VALUES " + strings.TrimSuffix(strings.Repeat("(1),", 1001), ",")},
		{rule: "PG.ON_CONFLICT_UPDATE", sql: "INSERT INTO accounts(id) VALUES (1) ON CONFLICT (id) DO UPDATE SET id = excluded.id"},
		{rule: "PG.MERGE_STATEMENT", sql: "MERGE INTO accounts a USING staging s ON a.id = s.id WHEN MATCHED THEN DELETE"},
		{rule: "PG.SET_OPERATION_DEDUPLICATION", sql: "SELECT id FROM active_accounts UNION SELECT id FROM archived_accounts"},
	}
	for _, tt := range tests {
		t.Run(tt.rule, func(t *testing.T) {
			english, englishErr := agent.AnalyzeStatic(context.Background(), tt.sql, analysis.WithLanguage("en"))
			if englishErr != nil {
				t.Fatal(englishErr)
			}
			chinese, chineseErr := agent.AnalyzeStatic(context.Background(), tt.sql, analysis.WithLanguage("zh-CN"))
			if chineseErr != nil {
				t.Fatal(chineseErr)
			}
			enIssue, zhIssue := findRuleIssue(english.Issues, tt.rule), findRuleIssue(chinese.Issues, tt.rule)
			if enIssue == nil || zhIssue == nil || enIssue.Description.Text == zhIssue.Description.Text || zhIssue.Description.Text == "" {
				t.Fatalf("English=%#v Chinese=%#v", enIssue, zhIssue)
			}
		})
	}
}

func TestPredicateAliasAndOffsetStaticRules(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	tests := []struct {
		name         string
		sql          string
		rule         string
		want         bool
		wantSeverity analysis.Severity
	}{
		{name: "predicate function", sql: "SELECT id FROM accounts WHERE lower(email) = 'admin@example.com'", rule: "PG.PREDICATE_EXPRESSION", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "predicate arithmetic", sql: "SELECT id FROM invoices WHERE amount + tax > 100", rule: "PG.PREDICATE_EXPRESSION", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "JOIN predicate function", sql: "SELECT a.id FROM accounts a JOIN events e ON lower(e.email) = lower(a.email)", rule: "PG.PREDICATE_EXPRESSION", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "direct predicate negative", sql: "SELECT id FROM accounts WHERE email = 'admin@example.com'", rule: "PG.PREDICATE_EXPRESSION"},
		{name: "projection expression negative", sql: "SELECT lower(email) FROM accounts WHERE id = 1", rule: "PG.PREDICATE_EXPRESSION"},
		{name: "OR different relations", sql: "SELECT a.id FROM accounts a JOIN events e ON e.account_id = a.id WHERE a.status = 'active' OR e.kind = 'login'", rule: "PG.OR_DIFFERENT_RELATIONS", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "OR same relation negative", sql: "SELECT id FROM accounts a WHERE a.status = 'active' OR a.status = 'pending'", rule: "PG.OR_DIFFERENT_RELATIONS"},
		{name: "OR unresolved relation boundary", sql: "SELECT a.id FROM accounts a JOIN events e ON e.account_id = a.id WHERE a.status = 'active' OR kind = 'login'", rule: "PG.OR_DIFFERENT_RELATIONS"},
		{name: "duplicate relation alias", sql: "SELECT x.id FROM accounts x JOIN events x ON x.account_id = x.id", rule: "PG.DUPLICATE_RELATION_ALIAS", want: true, wantSeverity: analysis.SeverityCritical},
		{name: "unique relation aliases", sql: "SELECT a.id FROM accounts a JOIN events e ON e.account_id = a.id", rule: "PG.DUPLICATE_RELATION_ALIAS"},
		{name: "same alias nested blocks negative", sql: "SELECT a.id FROM accounts a WHERE EXISTS (SELECT 1 FROM events a WHERE a.account_id = 1)", rule: "PG.DUPLICATE_RELATION_ALIAS"},
		{name: "redundant relation alias", sql: "SELECT accounts.id FROM accounts accounts", rule: "PG.REDUNDANT_RELATION_ALIAS", want: true, wantSeverity: analysis.SeverityNotice},
		{name: "different relation alias negative", sql: "SELECT a.id FROM accounts a", rule: "PG.REDUNDANT_RELATION_ALIAS"},
		{name: "ordinary OFFSET pagination", sql: "SELECT id FROM accounts ORDER BY id LIMIT 10 OFFSET 1", rule: "PG.OFFSET_PAGINATION", want: true, wantSeverity: analysis.SeverityNotice},
		{name: "OFFSET zero boundary", sql: "SELECT id FROM accounts ORDER BY id LIMIT 10 OFFSET 0", rule: "PG.OFFSET_PAGINATION"},
		{name: "large OFFSET handled by specialized rule", sql: "SELECT id FROM accounts ORDER BY id LIMIT 10 OFFSET 50001", rule: "PG.OFFSET_PAGINATION"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, analyzeErr := agent.AnalyzeStatic(context.Background(), tt.sql)
			if analyzeErr != nil {
				t.Fatal(analyzeErr)
			}
			issue := findRuleIssue(result.Issues, tt.rule)
			if (issue != nil) != tt.want {
				t.Fatalf("rule %s found=%v issues=%#v", tt.rule, issue != nil, result.Issues)
			}
			if issue != nil && (issue.Source != analysis.IssueSourceAST || issue.Severity != tt.wantSeverity || issue.Location == nil || issue.Description.Text == "") {
				t.Fatalf("semantic fields=%#v", issue)
			}
		})
	}
}

func TestPredicateAliasAndOffsetRulesChineseTranslations(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	tests := []struct {
		rule string
		sql  string
	}{
		{rule: "PG.PREDICATE_EXPRESSION", sql: "SELECT id FROM accounts WHERE lower(email) = 'admin'"},
		{rule: "PG.OR_DIFFERENT_RELATIONS", sql: "SELECT a.id FROM accounts a JOIN events e ON e.account_id = a.id WHERE a.status = 'active' OR e.kind = 'login'"},
		{rule: "PG.DUPLICATE_RELATION_ALIAS", sql: "SELECT x.id FROM accounts x JOIN events x ON x.account_id = x.id"},
		{rule: "PG.REDUNDANT_RELATION_ALIAS", sql: "SELECT accounts.id FROM accounts accounts"},
		{rule: "PG.OFFSET_PAGINATION", sql: "SELECT id FROM accounts ORDER BY id LIMIT 10 OFFSET 1"},
	}
	for _, tt := range tests {
		t.Run(tt.rule, func(t *testing.T) {
			english, englishErr := agent.AnalyzeStatic(context.Background(), tt.sql, analysis.WithLanguage("en"))
			if englishErr != nil {
				t.Fatal(englishErr)
			}
			chinese, chineseErr := agent.AnalyzeStatic(context.Background(), tt.sql, analysis.WithLanguage("zh"))
			if chineseErr != nil {
				t.Fatal(chineseErr)
			}
			enIssue, zhIssue := findRuleIssue(english.Issues, tt.rule), findRuleIssue(chinese.Issues, tt.rule)
			if enIssue == nil || zhIssue == nil || enIssue.Description.Text == zhIssue.Description.Text || zhIssue.Description.Text == "" {
				t.Fatalf("English=%#v Chinese=%#v", enIssue, zhIssue)
			}
		})
	}
}

func TestJoinAndGroupingStaticRules(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	tests := []struct {
		name         string
		sql          string
		rule         string
		want         bool
		wantSeverity analysis.Severity
	}{
		{name: "explicit cross join", sql: "SELECT a.id FROM accounts a CROSS JOIN events e", rule: "PG.CROSS_JOIN", want: true, wantSeverity: analysis.SeverityError},
		{name: "qualified inner join negative", sql: "SELECT a.id FROM accounts a JOIN events e ON e.account_id = a.id", rule: "PG.CROSS_JOIN"},
		{name: "natural join boundary", sql: "SELECT id FROM accounts NATURAL JOIN events", rule: "PG.CROSS_JOIN"},
		{name: "unqualified join column", sql: "SELECT a.id FROM accounts a JOIN events e ON e.account_id = id", rule: "PG.UNQUALIFIED_JOIN_COLUMN", want: true, wantSeverity: analysis.SeverityNotice},
		{name: "qualified join columns negative", sql: "SELECT a.id FROM accounts a JOIN events e ON e.account_id = a.id", rule: "PG.UNQUALIFIED_JOIN_COLUMN"},
		{name: "unqualified where column boundary", sql: "SELECT a.id FROM accounts a JOIN events e ON e.account_id = a.id WHERE status = 'active'", rule: "PG.UNQUALIFIED_JOIN_COLUMN"},
		{name: "group by different relations", sql: "SELECT a.status, e.kind FROM accounts a JOIN events e ON e.account_id = a.id GROUP BY a.status, e.kind", rule: "PG.GROUP_BY_DIFFERENT_RELATIONS", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "group by same relation negative", sql: "SELECT a.status, a.kind FROM accounts a GROUP BY a.status, a.kind", rule: "PG.GROUP_BY_DIFFERENT_RELATIONS"},
		{name: "unqualified group boundary", sql: "SELECT a.status, kind FROM accounts a JOIN events e ON e.account_id = a.id GROUP BY a.status, kind", rule: "PG.GROUP_BY_DIFFERENT_RELATIONS"},
		{name: "order by literal constant", sql: "SELECT id FROM accounts ORDER BY 'fixed'", rule: "PG.ORDER_BY_CONSTANT", want: true, wantSeverity: analysis.SeverityNotice},
		{name: "order by positional ordinal negative", sql: "SELECT id FROM accounts ORDER BY 1", rule: "PG.ORDER_BY_CONSTANT"},
		{name: "order by column negative", sql: "SELECT id FROM accounts ORDER BY id", rule: "PG.ORDER_BY_CONSTANT"},
		{name: "mixed order directions", sql: "SELECT id, created_at FROM accounts ORDER BY created_at DESC, id ASC", rule: "PG.MIXED_ORDER_DIRECTIONS", want: true, wantSeverity: analysis.SeverityNotice},
		{name: "single order direction negative", sql: "SELECT id, created_at FROM accounts ORDER BY created_at DESC, id DESC", rule: "PG.MIXED_ORDER_DIRECTIONS"},
		{name: "single term boundary", sql: "SELECT id FROM accounts ORDER BY id DESC", rule: "PG.MIXED_ORDER_DIRECTIONS"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, analyzeErr := agent.AnalyzeStatic(context.Background(), tt.sql)
			if analyzeErr != nil {
				t.Fatal(analyzeErr)
			}
			issue := findRuleIssue(result.Issues, tt.rule)
			if (issue != nil) != tt.want {
				t.Fatalf("rule %s found=%v issues=%#v", tt.rule, issue != nil, result.Issues)
			}
			if issue != nil && (issue.Source != analysis.IssueSourceAST || issue.Severity != tt.wantSeverity || issue.Location == nil || issue.Description.Text == "") {
				t.Fatalf("semantic fields=%#v", issue)
			}
		})
	}
}

func TestJoinAndGroupingRulesChineseTranslations(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	tests := []struct {
		rule string
		sql  string
	}{
		{rule: "PG.CROSS_JOIN", sql: "SELECT a.id FROM accounts a CROSS JOIN events e"},
		{rule: "PG.UNQUALIFIED_JOIN_COLUMN", sql: "SELECT a.id FROM accounts a JOIN events e ON e.account_id = id"},
		{rule: "PG.GROUP_BY_DIFFERENT_RELATIONS", sql: "SELECT a.status, e.kind FROM accounts a JOIN events e ON e.account_id = a.id GROUP BY a.status, e.kind"},
		{rule: "PG.ORDER_BY_CONSTANT", sql: "SELECT id FROM accounts ORDER BY 'fixed'"},
		{rule: "PG.MIXED_ORDER_DIRECTIONS", sql: "SELECT id, created_at FROM accounts ORDER BY created_at DESC, id ASC"},
	}
	for _, tt := range tests {
		t.Run(tt.rule, func(t *testing.T) {
			english, englishErr := agent.AnalyzeStatic(context.Background(), tt.sql, analysis.WithLanguage("en"))
			if englishErr != nil {
				t.Fatal(englishErr)
			}
			chinese, chineseErr := agent.AnalyzeStatic(context.Background(), tt.sql, analysis.WithLanguage("zh-CN"))
			if chineseErr != nil {
				t.Fatal(chineseErr)
			}
			enIssue, zhIssue := findRuleIssue(english.Issues, tt.rule), findRuleIssue(chinese.Issues, tt.rule)
			if enIssue == nil || zhIssue == nil || enIssue.Description.Text == zhIssue.Description.Text || zhIssue.Description.Text == "" {
				t.Fatalf("English=%#v Chinese=%#v", enIssue, zhIssue)
			}
		})
	}
}

func TestDistinctSubqueryAndInsertSelectStaticRules(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	tests := []struct {
		name         string
		sql          string
		rule         string
		want         bool
		wantSeverity analysis.Severity
	}{
		{name: "subquery limit", sql: "SELECT id FROM accounts WHERE id IN (SELECT account_id FROM events ORDER BY created_at LIMIT 10)", rule: "PG.SUBQUERY_LIMIT", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "root limit negative", sql: "SELECT id FROM accounts ORDER BY id LIMIT 10", rule: "PG.SUBQUERY_LIMIT"},
		{name: "set branch limit boundary", sql: "SELECT id FROM accounts UNION (SELECT id FROM events LIMIT 10)", rule: "PG.SUBQUERY_LIMIT"},
		{name: "update subquery", sql: "UPDATE accounts SET status = 'stale' WHERE id IN (SELECT account_id FROM events)", rule: "PG.DML_SUBQUERY", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "select subquery negative", sql: "SELECT id FROM accounts WHERE id IN (SELECT account_id FROM events)", rule: "PG.DML_SUBQUERY"},
		{name: "update no subquery negative", sql: "UPDATE accounts SET status = 'stale' WHERE id = 1", rule: "PG.DML_SUBQUERY"},
		{name: "insert select", sql: "INSERT INTO archive_accounts(id) SELECT id FROM accounts", rule: "PG.INSERT_SELECT", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "insert values negative", sql: "INSERT INTO archive_accounts(id) VALUES (1)", rule: "PG.INSERT_SELECT"},
		{name: "default values boundary", sql: "INSERT INTO archive_accounts DEFAULT VALUES", rule: "PG.INSERT_SELECT"},
		{name: "plain distinct", sql: "SELECT DISTINCT status FROM accounts", rule: "PG.SELECT_DISTINCT", want: true, wantSeverity: analysis.SeverityInfo},
		{name: "plain select negative", sql: "SELECT status FROM accounts", rule: "PG.SELECT_DISTINCT"},
		{name: "distinct on handled separately", sql: "SELECT DISTINCT ON (status) status, id FROM accounts ORDER BY status, id", rule: "PG.SELECT_DISTINCT"},
		{name: "distinct on without order", sql: "SELECT DISTINCT ON (status) status, id FROM accounts", rule: "PG.DISTINCT_ON_WITHOUT_ORDER", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "distinct on with order negative", sql: "SELECT DISTINCT ON (status) status, id FROM accounts ORDER BY status, id", rule: "PG.DISTINCT_ON_WITHOUT_ORDER"},
		{name: "plain distinct boundary", sql: "SELECT DISTINCT status FROM accounts", rule: "PG.DISTINCT_ON_WITHOUT_ORDER"},
		{name: "same qualified column comparison", sql: "SELECT id FROM accounts a WHERE a.id = a.id", rule: "PG.SAME_COLUMN_COMPARISON", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "same column inequality", sql: "SELECT id FROM accounts WHERE id <> id", rule: "PG.SAME_COLUMN_COMPARISON", want: true, wantSeverity: analysis.SeverityWarning},
		{name: "different columns negative", sql: "SELECT id FROM accounts WHERE min_id = max_id", rule: "PG.SAME_COLUMN_COMPARISON"},
		{name: "projection comparison boundary", sql: "SELECT id = id FROM accounts", rule: "PG.SAME_COLUMN_COMPARISON"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, analyzeErr := agent.AnalyzeStatic(context.Background(), tt.sql)
			if analyzeErr != nil {
				t.Fatal(analyzeErr)
			}
			issue := findRuleIssue(result.Issues, tt.rule)
			if (issue != nil) != tt.want {
				t.Fatalf("rule %s found=%v issues=%#v", tt.rule, issue != nil, result.Issues)
			}
			if issue != nil && (issue.Source != analysis.IssueSourceAST || issue.Severity != tt.wantSeverity || issue.Location == nil || issue.Description.Text == "") {
				t.Fatalf("semantic fields=%#v", issue)
			}
		})
	}
}

func TestDistinctSubqueryAndInsertSelectRulesChineseTranslations(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	tests := []struct {
		rule string
		sql  string
	}{
		{rule: "PG.SUBQUERY_LIMIT", sql: "SELECT id FROM accounts WHERE id IN (SELECT account_id FROM events LIMIT 10)"},
		{rule: "PG.DML_SUBQUERY", sql: "DELETE FROM accounts WHERE id IN (SELECT account_id FROM events)"},
		{rule: "PG.INSERT_SELECT", sql: "INSERT INTO archive_accounts(id) SELECT id FROM accounts"},
		{rule: "PG.SELECT_DISTINCT", sql: "SELECT DISTINCT status FROM accounts"},
		{rule: "PG.DISTINCT_ON_WITHOUT_ORDER", sql: "SELECT DISTINCT ON (status) status, id FROM accounts"},
		{rule: "PG.SAME_COLUMN_COMPARISON", sql: "SELECT id FROM accounts WHERE id = id"},
	}
	for _, tt := range tests {
		t.Run(tt.rule, func(t *testing.T) {
			english, englishErr := agent.AnalyzeStatic(context.Background(), tt.sql, analysis.WithLanguage("en"))
			if englishErr != nil {
				t.Fatal(englishErr)
			}
			chinese, chineseErr := agent.AnalyzeStatic(context.Background(), tt.sql, analysis.WithLanguage("zh"))
			if chineseErr != nil {
				t.Fatal(chineseErr)
			}
			enIssue, zhIssue := findRuleIssue(english.Issues, tt.rule), findRuleIssue(chinese.Issues, tt.rule)
			if enIssue == nil || zhIssue == nil || enIssue.Description.Text == zhIssue.Description.Text || zhIssue.Description.Text == "" {
				t.Fatalf("English=%#v Chinese=%#v", enIssue, zhIssue)
			}
		})
	}
}

func findRuleIssue(issues []*analysis.Issue, rule string) *analysis.Issue {
	for _, issue := range issues {
		if issue != nil && issue.Rule == rule {
			return issue
		}
	}
	return nil
}
