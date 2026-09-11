package optimizer

import (
	"fmt"

	sqlgunyu "git.imgo.tv/ft/sql-gunyu"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// CheckExplainSupport validates that sql can be handled by the connected
// EXPLAIN analysis pipeline. Syntax errors are returned separately from
// sqlgunyu.ErrExplainUnsupported so callers can distinguish invalid SQL from
// a valid statement outside the pipeline's capability.
func CheckExplainSupport(sql string) error {
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		return fmt.Errorf("parse SQL for EXPLAIN capability: %w", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	if !supportsExplainAnalysis(stmt) {
		return sqlgunyu.ErrExplainUnsupported
	}
	return nil
}
