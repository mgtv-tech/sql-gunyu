package analysis

import "fmt"

// ErrorCode identifies an analysis execution failure independently of localized
// wording.
type ErrorCode string

const (
	// ErrParseError indicates invalid SQL or a rejected multi-statement input.
	ErrParseError ErrorCode = "PARSE_ERROR"
	// ErrUnsupportedParameterizedSQL indicates that the SQL contains ParamRef.
	ErrUnsupportedParameterizedSQL ErrorCode = "UNSUPPORTED_PARAMETERIZED_SQL"
	// ErrUnsupportedServerVersion indicates an unsupported connected server.
	ErrUnsupportedServerVersion ErrorCode = "UNSUPPORTED_SERVER_VERSION"
	// ErrUnsupportedSQLShape indicates an unsupported root statement shape.
	ErrUnsupportedSQLShape ErrorCode = "UNSUPPORTED_SQL_SHAPE"
	// ErrExplain indicates that safe native EXPLAIN failed.
	ErrExplain ErrorCode = "EXPLAIN_ERROR"
	// ErrPlanningContextMismatch indicates incompatible metadata/plan contexts.
	ErrPlanningContextMismatch ErrorCode = "PLANNING_CONTEXT_MISMATCH"
	// ErrProviderUnavailable indicates that a required cost provider is absent.
	ErrProviderUnavailable ErrorCode = "PROVIDER_UNAVAILABLE"
	// ErrInsufficientPrivileges indicates that required catalog/statistics data
	// is intentionally hidden from the effective PostgreSQL role.
	ErrInsufficientPrivileges ErrorCode = "INSUFFICIENT_PRIVILEGES"
)

// AnalysisError is a structured execution error. A usable partial result may accompany it. Cause is available through
// errors.Is/errors.As but is excluded from JSON to avoid leaking driver data.
type AnalysisError struct {
	Code       ErrorCode     `json:"code"`
	Engine     Engine        `json:"engine,omitempty"`
	Stage      AnalysisStage `json:"stage,omitempty"`
	Capability CapabilityID  `json:"capability,omitempty"`
	Message    string        `json:"message,omitempty"`
	Cause      error         `json:"-"`
}

// Error returns localized text when supplied and otherwise a stable structural
// description.
func (e *AnalysisError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Stage != "" {
		return fmt.Sprintf("%s during %s", e.Code, e.Stage)
	}
	return string(e.Code)
}

// Unwrap exposes the underlying operational cause without serializing it.
func (e *AnalysisError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}
