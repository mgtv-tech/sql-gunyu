package parser

import "fmt"

// SyntaxError wraps a pg_query parser failure.
type SyntaxError struct {
	Cause error
}

// Error implements error.
func (e *SyntaxError) Error() string {
	if e == nil || e.Cause == nil {
		return "PostgreSQL syntax error"
	}
	return fmt.Sprintf("parse PostgreSQL SQL: %v", e.Cause)
}

// Unwrap exposes the parser cause.
func (e *SyntaxError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// MultipleStatementsError rejects inputs that could otherwise change the
// safety boundary of connected EXPLAIN.
type MultipleStatementsError struct {
	Count int
}

// Error implements error.
func (e *MultipleStatementsError) Error() string {
	return fmt.Sprintf("expected exactly one PostgreSQL statement, got %d", e.Count)
}

// ParameterizedSQLError indicates a PostgreSQL ParamRef such as $1.
type ParameterizedSQLError struct {
	Number   int
	Location Location
}

// Error implements error.
func (e *ParameterizedSQLError) Error() string {
	return fmt.Sprintf("PostgreSQL parameter reference $%d at byte %d is unsupported", e.Number, e.Location.StartOffset)
}

// UnsupportedStatementError identifies an unsupported root parse node.
type UnsupportedStatementError struct {
	NodeType string
}

// Error implements error.
func (e *UnsupportedStatementError) Error() string {
	return fmt.Sprintf("unsupported PostgreSQL root statement %s", e.NodeType)
}
