package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql"
)

func main() {
	fmt.Println("=================================================================")
	fmt.Println("  SQL GunYu Example: PostgreSQL 16/17 Analysis & Governance      ")
	fmt.Println("=================================================================")

	// -------------------------------------------------------------
	// PostgreSQL Adapter Highlights:
	// - Independent AST Parser (libpg_query, requires CGO)
	// - Semantic Binder, NativePlan model & HypoPG virtual index evaluation
	// - Strict read-only database operations & context timeout enforcement
	// -------------------------------------------------------------
	dsn := os.Getenv("SQL_GUNYU_POSTGRES_DSN")
	connectedMode := strings.TrimSpace(dsn) != ""

	if !connectedMode {
		fmt.Println("\n[INFO] Environment variable 'SQL_GUNYU_POSTGRES_DSN' is not set.")
		fmt.Println("Running in offline mode (AnalyzeStatic). To run connected analysis:")
		fmt.Println("  export SQL_GUNYU_POSTGRES_DSN=\"postgres://readonly_user:password@127.0.0.1:5432/demo_db?sslmode=disable\"")
		fmt.Println("  go run ./examples/postgresql_analysis/main.go")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	agent, err := postgresql.NewAnalysisAgent(ctx, dsn)
	if err != nil {
		log.Fatalf("Failed to initialize PostgreSQL Agent: %v", err)
	}
	defer agent.Close()

	testQuery := `
		SELECT o.order_id, o.customer_id, o.total_amount, o.ordered_at
		FROM orders o
		WHERE o.status = 'PENDING'
		  AND o.customer_id NOT IN (
		      SELECT c.id FROM blacklist_customers c WHERE c.active IS NOT FALSE
		  )
		ORDER BY o.ordered_at DESC
		LIMIT 50;
	`

	fmt.Printf("\nTarget SQL:\n%s\n", strings.TrimSpace(testQuery))

	if !connectedMode {
		fmt.Println("\n--- Running PostgreSQL AnalyzeStatic (AST Static Analysis) ---")
		result, err := agent.AnalyzeStatic(ctx, testQuery, analysis.WithLanguage("zh"))
		if err != nil {
			log.Fatalf("AnalyzeStatic failed: %v", err)
		}

		printReport(result)
		return
	}

	fmt.Println("\n--- Running Connected PostgreSQL Analysis ---")
	result, err := agent.Analyze(ctx, testQuery, analysis.WithLanguage("zh"))
	if err != nil {
		log.Fatalf("Connected Analyze failed: %v", err)
	}

	printReport(result)
}

func printReport(res *analysis.AnalyzeResult) {
	fmt.Printf("\nEngine: %s | Profile: %s (Major: %d)\n",
		res.Context.Engine, res.Context.Profile.ID, res.Context.Profile.Major)
	fmt.Printf("Status: %s | Issues: %d | Recommendations: %d\n",
		res.Summary.Status, res.Summary.IssueCount, res.Summary.RecommendationCount)

	fmt.Println("\n[Issues Detected]:")
	for i, issue := range res.Issues {
		desc := issue.Description.Text
		if desc == "" {
			desc = issue.Message
		}
		fmt.Printf("  [%d] [%s] %s\n", i+1, issue.Severity, issue.Code)
		if desc != "" {
			fmt.Printf("      描述: %s\n", desc)
		}
		for _, sugg := range issue.Suggestions {
			if sugg != nil && sugg.Summary != "" {
				fmt.Printf("      建议: %s\n", sugg.Summary)
			}
		}
	}

	if len(res.Recommendations) > 0 {
		fmt.Println("\n[Recommendations]:")
		for i, rec := range res.Recommendations {
			title := rec.Title.Text
			if title == "" {
				title = rec.Summary.Text
			}
			fmt.Printf("  [%d] %s (Rank: %d): %s\n", i+1, rec.Kind, rec.Priority.Rank, title)
			for _, action := range rec.Actions {
				if action.Execution.SQL != "" {
					fmt.Printf("      Action SQL: %s\n", action.Execution.SQL)
				}
			}
		}
	}
}
