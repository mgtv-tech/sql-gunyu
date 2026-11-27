package main

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql"
)

func main() {
	ctx := context.Background()

	fmt.Println("=================================================================")
	fmt.Println("  SQL GunYu Example: Offline Static Audit (Zero DB Connection)   ")
	fmt.Println("=================================================================")

	// -------------------------------------------------------------
	// 1. MySQL Offline Static Audit
	// -------------------------------------------------------------
	fmt.Println("\n>>> [1] Auditing MySQL Query (AST Static Analysis)")

	// An empty DSN creates an offline agent without connecting to a database
	mysqlAgent, err := mysql.NewAgent(ctx, "")
	if err != nil {
		log.Fatalf("failed to initialize MySQL agent: %v", err)
	}
	defer mysqlAgent.Close()

	badMySQL := `
		SELECT * FROM users
		WHERE status = 'ACTIVE'
		  AND age = NULL
		  AND id + 1 = 100
		ORDER BY rand();
	`

	// Audit with Chinese messages
	mysqlResultZH, err := mysqlAgent.AnalyzeStatic(ctx, badMySQL, analysis.WithLanguage("zh"))
	if err != nil {
		log.Fatalf("MySQL static analysis failed: %v", err)
	}

	fmt.Printf("SQL: %s\n", strings.TrimSpace(badMySQL))
	fmt.Printf("Engine: %s | Total Issues: %d\n", mysqlResultZH.Context.Engine, len(mysqlResultZH.Issues))
	for i, issue := range mysqlResultZH.Issues {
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

	// -------------------------------------------------------------
	// 2. PostgreSQL Offline Static Audit
	// -------------------------------------------------------------
	fmt.Println("\n>>> [2] Auditing PostgreSQL Query (AST Static Analysis)")

	// PostgreSQL agent also supports offline mode when initialized with empty DSN
	pgAgent, err := postgresql.NewAnalysisAgent(ctx, "")
	if err != nil {
		log.Fatalf("failed to initialize PostgreSQL agent: %v", err)
	}
	defer pgAgent.Close()

	badPG := `
		SELECT * FROM orders
		WHERE tenant_id IS NOT NULL
		  AND amount = NULL
		  AND created_at NOT IN (SELECT created_at FROM archived_orders WHERE created_at IS NULL);
	`

	// Audit with English messages
	pgResultEN, err := pgAgent.AnalyzeStatic(ctx, badPG, analysis.WithLanguage("en"))
	if err != nil {
		log.Fatalf("PostgreSQL static analysis failed: %v", err)
	}

	fmt.Printf("SQL: %s\n", strings.TrimSpace(badPG))
	fmt.Printf("Engine: %s | Total Issues: %d\n", pgResultEN.Context.Engine, len(pgResultEN.Issues))
	for i, issue := range pgResultEN.Issues {
		desc := issue.Description.Text
		if desc == "" {
			desc = issue.Message
		}
		fmt.Printf("  [%d] [%s] %s\n", i+1, issue.Severity, issue.Code)
		if desc != "" {
			fmt.Printf("      Description: %s\n", desc)
		}
		for _, sugg := range issue.Suggestions {
			if sugg != nil && sugg.Summary != "" {
				fmt.Printf("      Suggestion:  %s\n", sugg.Summary)
			}
		}
	}

	fmt.Println("\nStatic audit completed successfully.")
}
