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

	// -------------------------------------------------------------
	// Security Notice:
	// Always use a dedicated READ-ONLY audit user in production:
	// GRANT SELECT, PROCESS, SHOW VIEW ON *.* TO 'sql_audit'@'%';
	// Never grant DROP, ALTER, INSERT, UPDATE, DELETE permissions.
	// -------------------------------------------------------------
	dsn := os.Getenv("SQL_GUNYU_MYSQL_DSN")
	if strings.TrimSpace(dsn) == "" {
		fmt.Println("\n[INFO] Environment variable 'SQL_GUNYU_MYSQL_DSN' is not set.")
		fmt.Println("To run against your real MySQL database, provide a read-only DSN, for example:")
		fmt.Println("  export SQL_GUNYU_MYSQL_DSN=\"audit_user:password@tcp(127.0.0.1:3306)/your_db\"")
		fmt.Println("  go run ./examples/connected_mysql/main.go")
		fmt.Println("\nDemonstrating connection initialization and error handling with mock parameters:")
		dsn = "sql_audit:demo_pass@tcp(127.0.0.1:3306)/demo_db?timeout=2s"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	fmt.Printf("\n>>> Initializing MySQL Agent with DSN: %s\n", maskDSN(dsn))
	agent, err := mysql.NewAgent(ctx, dsn)
	if err != nil {
		log.Fatalf("Failed to initialize MySQL Agent: %v", err)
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
		fmt.Printf("Explain returned error (expected if mock database is offline): %v\n", err)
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
		fmt.Printf("Analyze returned error (expected if mock database is offline): %v\n", err)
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

// maskDSN masks the password in a MySQL connection string for safe console logging
func maskDSN(dsn string) string {
	if atIdx := strings.Index(dsn, "@"); atIdx != -1 {
		if colonIdx := strings.Index(dsn[:atIdx], ":"); colonIdx != -1 {
			return dsn[:colonIdx+1] + "******" + dsn[atIdx:]
		}
	}
	return dsn
}
