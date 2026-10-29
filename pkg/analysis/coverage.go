package analysis

// CoverageReport reports observed execution, not inferred rule selection.
type CoverageReport struct {
	Status         AnalysisStatus `json:"status"`
	Scope          []string       `json:"scope"`
	PolicyIdentity string         `json:"policy_identity"`
	Stages         []CheckRecord  `json:"stages"`
	Checks         []CheckRecord  `json:"checks"`
	Gaps           []Notice       `json:"gaps"`
}

// CheckRecord distinguishes skipped checks from executed checks with no finding.
type CheckRecord struct {
	ID         string `json:"id"`
	Stage      string `json:"stage"`
	Status     string `json:"status"`
	Outcome    string `json:"outcome,omitempty"`
	ReasonCode string `json:"reason_code,omitempty"`
}

// RecordingReport reports omissions independently of analysis completeness.
type RecordingReport struct {
	RequestedLevel string            `json:"requested_level"`
	EffectiveLevel string            `json:"effective_level"`
	Status         AnalysisStatus    `json:"status"`
	Collections    []CollectionCount `json:"collections"`
	Omissions      []Omission        `json:"omissions"`
}

// CollectionCount counts observed, returned and omitted objects.
type CollectionCount struct {
	Scope    string `json:"scope"`
	Observed int    `json:"observed"`
	Returned int    `json:"returned"`
	Omitted  int    `json:"omitted"`
}

// Omission distinguishes unrequested, unobserved and budget-limited details.
type Omission struct {
	Scope      string `json:"scope"`
	ReasonCode string `json:"reason_code"`
	Count      *int   `json:"count"`
}

// DiagnosticReport contains observed nonfinal decisions and coordinated findings.
type DiagnosticReport struct {
	Status          AnalysisStatus             `json:"status"`
	Decisions       []DecisionRecord           `json:"decisions"`
	Findings        []EvidenceRecord           `json:"findings"`
	RewriteAttempts []RewriteAttemptDiagnostic `json:"rewrite_attempts"`
	Omissions       []Omission                 `json:"omissions"`
}

// RewriteAttemptDiagnostic retains an attempted rewrite that was not promoted
// to a public candidate.
type RewriteAttemptDiagnostic struct {
	ID         string            `json:"id"`
	Definition RewriteDefinition `json:"definition"`
	Stage      string            `json:"stage"`
	Outcome    string            `json:"outcome"`
	ReasonCode string            `json:"reason_code"`
	Message    Message           `json:"message"`
}

// DebugTraceReport is request scoped. Unobserved counters are never zero-filled.
type DebugTraceReport struct {
	SchemaVersion    string           `json:"schema_version"`
	Status           AnalysisStatus   `json:"status"`
	Events           []DebugEvent     `json:"events"`
	SearchSummary    ObservationCount `json:"search_summary"`
	CacheDiagnostics ObservationCount `json:"cache_diagnostics"`
	Omissions        []Omission       `json:"omissions"`
}

// ObservationCount is nullable when instrumentation is unavailable.
type ObservationCount struct {
	Status string `json:"status"`
	Count  *int   `json:"count"`
}

// DebugEvent contains a controlled event code and typed subject.
type DebugEvent struct {
	ID        string     `json:"id"`
	Stage     string     `json:"stage"`
	Subject   SubjectRef `json:"subject"`
	EventCode string     `json:"event_code"`
}
