package optimizer

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

func TestJoinDiagnosticsDoNotInventPhysicalRoles(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatal(err)
	}
	for _, buffer := range []string{"", "hash join", "Block Nested Loop", "Batched Key Access", "unknown algorithm"} {
		for _, lang := range []string{"", "en", "zh", "zh-CN", "unsupported"} {
			t.Run(buffer+"/"+lang, func(t *testing.T) {
				ctx := joinDiagnosticSemanticsContext(t, buffer, false)
				ctx.Catalog, ctx.Language = catalog, lang
				result := (&JoinRule{}).Analyze(ctx)
				issues := issuesOfType(result.Issues, IssueJoinNoIndex)
				if len(issues) != 2 {
					t.Fatalf("missing-index issues = %d, want both join sides", len(issues))
				}
				for _, issue := range issues {
					wantColumn, wantLine := "amount", 1
					if issue.Table == "order_items" {
						wantColumn, wantLine = "price", 2
					} else if issue.Table != "orders" {
						t.Fatalf("unexpected table: %s", issue.Table)
					}
					if !reflect.DeepEqual(issue.Columns, []string{wantColumn}) || issue.ExplainLine != wantLine || issue.Source != SourceExplain || issue.Clause != "JOIN_ON" {
						t.Fatalf("join identity changed: %+v", issue)
					}
					wantMessage := "Table " + issue.Table + " JOIN columns (" + wantColumn + ") lack index coverage"
					if strings.HasPrefix(lang, "zh") {
						wantMessage = "\u8868 " + issue.Table + " \u7684 JOIN \u5217\uff08" + wantColumn + "\uff09\u7f3a\u5c11\u7d22\u5f15\u8986\u76d6"
					}
					if issue.Message != wantMessage {
						t.Errorf("message = %q, want %q", issue.Message, wantMessage)
					}
					if issue.MessageRef == nil || issue.MessageRef.ID != OptJoinNoIndexMessage.ID || issue.DetailRef == nil || issue.DetailRef.ID != OptJoinNoIndexDetail.ID {
						t.Fatalf("stable message references lost: %+v", issue)
					}
					assertJoinDetailDoesNotInventExecution(t, issue.Detail, lang)
				}
				buffers := issuesOfType(result.Issues, IssueJoinBufferUsed)
				if buffer == "" {
					if len(buffers) != 0 {
						t.Fatal("invented join buffer evidence")
					}
				} else {
					if len(buffers) != 1 || !strings.Contains(buffers[0].Message, buffer) {
						t.Fatalf("join algorithm evidence lost: %+v", buffers)
					}
					assertJoinDetailDoesNotInventExecution(t, buffers[0].Detail, lang)
				}
				facts := &OptimizeResult{SQL: ctx.SQL, Database: ctx.Schema, Language: lang, Issues: append(issues, buffers...)}
				report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED", Language: lang}, analysis.RequestOptions{}, catalog)
				if len(report.Issues) != len(facts.Issues) {
					t.Fatal("public projection dropped join diagnostics")
				}
				for _, issue := range report.Issues {
					assertJoinDetailDoesNotInventExecution(t, issue.Description.Text, lang)
					if strings.Contains(issue.Title.Text, "Driven table") || strings.Contains(issue.Title.Text, "\u88ab\u9a71\u52a8\u8868") {
						t.Fatalf("public title invented a physical role: %q", issue.Title.Text)
					}
				}
			})
		}
	}
}

func TestJoinDiagnosticsPreserveCoverageAndRuleDisable(t *testing.T) {
	ctx := joinDiagnosticSemanticsContext(t, "hash join", true)
	issues := issuesOfType((&JoinRule{}).Analyze(ctx).Issues, IssueJoinNoIndex)
	if len(issues) != 1 || issues[0].Table != "order_items" {
		t.Fatalf("indexed side must not receive missing-index advice: %+v", issues)
	}
	ctx.RulePolicy.DisabledRules = map[string]bool{"join.no_index": true}
	if issues := issuesOfType((&JoinRule{}).Analyze(ctx).Issues, IssueJoinNoIndex); len(issues) != 0 {
		t.Fatalf("disabled rule emitted issues: %+v", issues)
	}
}

func assertJoinDetailDoesNotInventExecution(t *testing.T, detail, lang string) {
	t.Helper()
	for _, forbidden := range []string{"driven table", "driver table", "\u88ab\u9a71\u52a8\u8868", "\u9a71\u52a8\u8868"} {
		if strings.Contains(detail, forbidden) {
			t.Errorf("detail invents a physical role or repeated scan: %q", detail)
		}
	}
	want := "join algorithm"
	if strings.HasPrefix(lang, "zh") {
		want = "\u8fde\u63a5\u7b97\u6cd5"
	}
	if !strings.Contains(detail, want) {
		t.Errorf("detail must qualify execution by the join algorithm in the selected language: %q", detail)
	}
}

func joinDiagnosticSemanticsContext(t *testing.T, buffer string, indexed bool) *AnalyzeContext {
	t.Helper()
	orders := joinCoordTable{columns: []string{"amount", "note"}, rows: 300000}
	if indexed {
		orders.indexes = map[string][]string{"idx_amount": {"amount"}}
	}
	ctx := joinCoordinationContext(t, `SELECT i.sku_id, COUNT(*) AS row_count
FROM orders o INNER JOIN order_items i ON o.amount = i.price
WHERE o.note LIKE '%7' AND i.sku_id BETWEEN 100 AND 1200
GROUP BY i.sku_id ORDER BY row_count DESC LIMIT 20`, map[string]joinCoordTable{
		"orders":      orders,
		"order_items": {columns: []string{"price", "sku_id"}, rows: 800000},
	}, map[string]explain.ExplainTableAccess{
		"orders":      {TableName: "o", AccessType: "ALL", RowsExaminedPerScan: 300000, Filtered: 11},
		"order_items": {TableName: "i", AccessType: "ALL", RowsExaminedPerScan: 800000, Filtered: 1, UsingJoinBuffer: buffer},
	})
	ctx.ExplainJSON.QueryBlock.NestedLoop = []*explain.ExplainNestedLoopItem{
		{Table: &explain.ExplainTableAccess{TableName: "o"}},
		{Table: &explain.ExplainTableAccess{TableName: "i"}},
	}
	return ctx
}
