package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/mgtv-tech/sql-gunyu/internal/mysqltestenv"
)

const defaultSQLFile = "tests/mysql/bootstrap/init.sql"

func main() {
	var (
		filePath string
		dsn      string
		timeout  time.Duration
	)

	flag.StringVar(&filePath, "file", defaultSQLFile, "path to init sql file")
	defaultDSN, _ := mysqltestenv.IntegrationDSN()
	flag.StringVar(&dsn, "dsn", defaultDSN, "mysql dsn (defaults to "+mysqltestenv.IntegrationDSNEnv+")")
	flag.DurationVar(&timeout, "timeout", 30*time.Minute, "max execution time")
	flag.Parse()

	if strings.TrimSpace(dsn) == "" {
		fmt.Fprintf(os.Stderr, "missing dsn: set %s or pass -dsn\n", mysqltestenv.IntegrationDSNEnv)
		os.Exit(1)
	}
	if _, err := mysqltestenv.ValidateMutationTarget(dsn, mysqltestenv.AllowRemoteDDL()); err != nil {
		fmt.Fprintf(os.Stderr, "unsafe mysql mutation target: %v\n", err)
		os.Exit(1)
	}

	sqlBytes, err := os.ReadFile(filePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read sql file failed: %v\n", err)
		os.Exit(1)
	}

	statements := splitSQLStatements(string(sqlBytes))
	if len(statements) == 0 {
		fmt.Fprintln(os.Stderr, "no executable statements found")
		os.Exit(1)
	}

	db, err := sql.Open("mysql", dsn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open db failed: %v\n", err)
		os.Exit(1)
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	if err := db.PingContext(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "ping db failed: %v\n", err)
		os.Exit(1)
	}

	start := time.Now()
	for i, stmt := range statements {
		preview := oneLine(stmt)
		if len(preview) > 96 {
			preview = preview[:96] + "..."
		}
		fmt.Printf("[%d/%d] %s\n", i+1, len(statements), preview)
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			fmt.Fprintf(os.Stderr, "execute statement failed at [%d/%d]: %v\n", i+1, len(statements), err)
			os.Exit(1)
		}
	}

	fmt.Printf("initialization completed in %s\n", time.Since(start).Round(time.Second))
}

func splitSQLStatements(content string) []string {
	var (
		statements []string
		buf        strings.Builder
		inBlock    bool
	)

	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}

		if inBlock {
			if strings.Contains(line, "*/") {
				inBlock = false
			}
			continue
		}

		if strings.HasPrefix(line, "/*") {
			if !strings.Contains(line, "*/") {
				inBlock = true
			}
			continue
		}
		if strings.HasPrefix(line, "--") || strings.HasPrefix(line, "#") {
			continue
		}

		buf.WriteString(rawLine)
		buf.WriteByte('\n')

		pending := buf.String()
		parts := strings.Split(pending, ";")
		if len(parts) == 1 {
			continue
		}

		for _, stmt := range parts[:len(parts)-1] {
			stmt = strings.TrimSpace(stmt)
			if stmt == "" {
				continue
			}
			statements = append(statements, stmt)
		}

		buf.Reset()
		buf.WriteString(parts[len(parts)-1])
	}

	if tail := strings.TrimSpace(buf.String()); tail != "" {
		statements = append(statements, tail)
	}

	return statements
}

func oneLine(sqlText string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(sqlText)), " ")
}
