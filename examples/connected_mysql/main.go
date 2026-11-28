package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql"
)

func main() {
	fmt.Println("=================================================================")
	fmt.Println("  SQL GunYu Example: Connected MySQL Analysis & Index Advisor    ")
	fmt.Println("=================================================================")

	// For SELECT on base tables, grant the audit account SELECT on the target
	// database. See examples/README.md for views and optional cost settings.
	dsn := os.Getenv("SQL_GUNYU_MYSQL_DSN")
	if strings.TrimSpace(dsn) == "" {
		fmt.Println("Set SQL_GUNYU_MYSQL_DSN to a read-only connection before running this example.")
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	agent, err := mysql.NewAgent(ctx, dsn)
	if err != nil {
		log.Fatal("Failed to initialize MySQL Agent. Check SQL_GUNYU_MYSQL_DSN.")
	}
	defer agent.Close()

	slowQuery := `
		SELECT order_id, user_id, amount, created_at
		FROM orders
		WHERE tenant_id = 1001 AND status = 'PAID' AND amount > 100.0
		ORDER BY created_at DESC
		LIMIT 20;
	`

	fmt.Printf("\nAnalyzing Query:\n%s\n", strings.TrimSpace(slowQuery))

	// 1. Run EXPLAIN plan analysis
	fmt.Println("\n--- [Step 1] Running Native EXPLAIN ---")
	explainRes, err := agent.Explain(ctx, slowQuery, analysis.WithLanguage("zh"))
	if err != nil {
		fmt.Printf("Explain returned error: %v\n", err)
	} else {
		fmt.Printf("Status: %s | Plan Rows: %d\n", explainRes.Status, len(explainRes.Rows))
		for _, row := range explainRes.Rows {
			fmt.Printf("  Relation: %s | AccessMethod: %s | IndexUsed: %s | RowsExamined: %d | Extra: %s\n",
				row.RelationLabel, row.NativeMethod, row.IndexUsed, row.RowsExamined, row.Extra)
		}
	}

	// 2. Run Comprehensive Analyze (Rule Auditing + What-If Index Recommendation)
	fmt.Println("\n--- [Step 2] Running Comprehensive Analyze ---")
	analyzeRes, err := agent.Analyze(ctx, slowQuery, analysis.WithLanguage("zh"))
	if err != nil {
		fmt.Printf("Analyze returned error: %v\n", err)
		return
	}

	fmt.Printf("Analysis Status: %s\n", analyzeRes.Summary.Status)
	fmt.Printf("Issues Detected: %d | Recommendations: %d\n",
		analyzeRes.Summary.IssueCount, analyzeRes.Summary.RecommendationCount)

	// Display Issues
	for i, issue := range analyzeRes.Issues {
		desc := issue.Description.Text
		if desc == "" {
			desc = issue.Message
		}
		fmt.Printf("  Issue [%d] [%s] %s: %s\n", i+1, issue.Severity, issue.Code, desc)
	}

	// Display Optimization Recommendations (e.g., Composite/Covering Index)
	for i, rec := range analyzeRes.Recommendations {
		title := rec.Title.Text
		if title == "" {
			title = rec.Summary.Text
		}
		fmt.Printf("\n  Recommendation [%d] (%s - Rank: %d):\n", i+1, rec.Kind, rec.Priority.Rank)
		fmt.Printf("    Title:   %s\n", title)
		if rec.Summary.Text != "" && rec.Summary.Text != title {
			fmt.Printf("    Summary: %s\n", rec.Summary.Text)
		}
		for _, action := range rec.Actions {
			if action.Execution.SQL != "" {
				fmt.Printf("    Suggested SQL: %s\n", action.Execution.SQL)
			}
		}
	}
}
