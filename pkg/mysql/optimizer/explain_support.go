package optimizer

import (
	"fmt"

	sqlgunyu "github.com/mgtv-tech/sql-gunyu"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// CheckExplainSupport validates that sql can be handled by the connected
// EXPLAIN analysis pipeline. Lexical safety violations (such as EXPLAIN
// modifiers, conditional executable comments, NUL bytes, or multiple
// statements) and unsupported parsed statement types return
// sqlgunyu.ErrExplainUnsupported. Parser errors on lexically safe explainable
// statements are returned separately so callers can distinguish invalid/newer
// SQL syntax from unsupported statement capabilities.
func CheckExplainSupport(sql string) error {
	if err := explain.ValidateExplainSQL(sql); err != nil {
		return fmt.Errorf("%w: %v", sqlgunyu.ErrExplainUnsupported, err)
	}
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
