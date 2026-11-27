package optimizer_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql"
)

// Port the five compare_null shapes in MySQL where_audit.json and compose
// them with robustness.32/42/59 (UNION ALL, correlated and derived queries).
// Unlike parse-only coverage, these assertions retain the nested ownership,
// public semantic fields, translation selection and non-executable advice.
func TestSQLDiversityNestedNullComparisonPublicContract(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "", postgresql.WithLanguage("zh-CN"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	for _, tc := range []struct {
		name, sql, predicate, column, table, operator string
	}{
		{"minimal", `SELECT id FROM accounts WHERE id = NULL`, "id = NULL", "id", "accounts", "="},
		{"boundary inequality", `SELECT id FROM accounts WHERE id <> NULL`, "id <> NULL", "id", "accounts", "<>"},
		{"negative IS NULL", `SELECT id FROM accounts WHERE id IS NULL`, "", "", "", ""},
		{"derived table", `SELECT q.id FROM (SELECT id FROM accounts WHERE id = NULL) q`, "id = NULL", "id", "accounts", "="},
		{"CTE body", `WITH q AS (SELECT id FROM accounts WHERE id = NULL) SELECT id FROM q`, "id = NULL", "id", "accounts", "="},
		{"correlated nested predicate", `SELECT a.id FROM accounts a WHERE EXISTS (SELECT 1 FROM orders o WHERE o.account_id = a.id AND o.id = NULL)`, "o.id = NULL", "o.id", "o", "="},
		{"UNION ALL right branch", `SELECT id FROM accounts WHERE id IS NULL UNION ALL SELECT id FROM orders WHERE id = NULL`, "id = NULL", "id", "orders", "="},
		{"CTE DML ownership", `WITH changed AS (UPDATE orders SET status = 'closed' WHERE account_id = NULL RETURNING id) SELECT id FROM changed`, "account_id = NULL", "account_id", "orders", "="},
		{"nested negative", `SELECT q.id FROM (SELECT id FROM accounts WHERE id IS NULL) q`, "", "", "", ""},
		{"projection is not predicate", `WITH q AS (SELECT id, id = NULL AS unknown_result FROM accounts) SELECT id FROM q`, "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// An empty request language uses the Chinese agent default; English
			// and zh are explicit overrides on the very same nested input.
			for _, language := range []string{"", "en", "zh"} {
				options := []analysis.RequestOption{}
				if language != "" {
					options = append(options, analysis.WithLanguage(language))
				}
				result, err := agent.AnalyzeStatic(context.Background(), tc.sql, options...)
				if err != nil {
					t.Fatal(err)
				}
				if result.Summary.Status != analysis.AnalysisStatusComplete || result.Context.Engine != analysis.EnginePostgreSQL || result.Assessment.NativePlan != nil || len(result.Assessment.Evaluations) != 0 {
					t.Fatalf("offline static contract=%#v", result)
				}
				// Syntax-level relation identities are now retained, while catalog
				// collection/binding and native planning remain absent offline.
				for _, table := range result.Tables {
					if table.Structure.Status != analysis.StructureNotCollected || len(table.References) != 0 || table.Identity.Schema != "" {
						t.Fatalf("offline source identity fabricated catalog: %#v", table)
					}
				}
				var matches []*analysis.Issue
				for _, issue := range result.Issues {
					if issue.Rule == "PG.NULL_COMPARISON" {
						matches = append(matches, issue)
					}
				}
				if tc.predicate == "" {
					if len(matches) != 0 {
						t.Fatalf("false positive null comparison: %#v", matches)
					}
					continue
				}
				if len(matches) != 1 {
					t.Fatalf("nested null comparison count=%d, issues=%#v", len(matches), result.Issues)
				}
				issue := matches[0]
				column := tc.column[strings.LastIndex(tc.column, ".")+1:]
				if issue.Source != analysis.IssueSourceAST || issue.Type != "NULL_COMPARISON" || issue.Category != "CORRECTNESS" || issue.Severity != analysis.SeverityCritical || issue.Clause != "WHERE" || issue.Schema != "" || issue.Table != tc.table || issue.Column != column {
					t.Fatalf("nested diagnostic ownership or semantic fields=%#v", issue)
				}
				start := strings.Index(tc.sql, tc.predicate)
				if issue.Location == nil || issue.Location.StartOffset != start || issue.Location.EndOffset != start+len(tc.column) || issue.Location.Line != 1 || issue.Location.Column != start+1 {
					t.Fatalf("nested source location=%#v want column %q at %d", issue.Location, tc.column, start)
				}
				wantMessage := fmt.Sprintf("使用 %s 将值与 NULL 比较的结果是未知，而不是真或假。", tc.operator)
				if language == "en" {
					wantMessage = fmt.Sprintf("Comparing a value to NULL with %s evaluates to unknown, not true or false.", tc.operator)
				}
				if issue.Description.Text != wantMessage || len(issue.Suggestions) != 1 {
					t.Fatalf("localized diagnostic=%#v want=%q", issue, wantMessage)
				}
				advice := issue.Suggestions[0]
				if advice.ID != "PG.NULL_COMPARISON.REVIEW_SEMANTICS" || advice.Type != analysis.SuggestionRewrite || advice.Action != nil || advice.SummaryRef == nil || advice.ReasonRef == nil {
					t.Fatalf("unproved rewrite or unstable advice=%#v", advice)
				}
				if advice.SummaryRef.ID != "PGNullComparisonSummary" || advice.ReasonRef.ID != "PGNullComparisonReason" {
					t.Fatalf("advice message identity=%#v", advice)
				}
				repeated, err := agent.AnalyzeStatic(context.Background(), tc.sql, options...)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(result.Issues, repeated.Issues) {
					t.Fatal("nested diagnostic ordering or fields changed on repetition")
				}
			}
		})
	}
}
