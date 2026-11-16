package analysis

// ReportSchemaVersion identifies the deliberately breaking report contract.
const ReportSchemaVersion = "analysis/v2"

// Message preserves both rendered text and a persistable template reference.
type Message struct {
	Text string     `json:"text"`
	Ref  MessageRef `json:"ref"`
}

// Notice is a controlled, localizable limitation rather than a SQL issue.
type Notice struct {
	ID      string      `json:"id"`
	Code    string      `json:"code"`
	Message Message     `json:"message"`
	Targets []SQLTarget `json:"targets"`
}

// AnalyzeResult is the versioned user-facing report, also referenced by SQL
// engine adapters as Report.
type AnalyzeResult struct {
	// Execution records this invocation; absent on legacy producers.
	Execution *ExecutionReport `json:"execution,omitempty"`
	// Explain is independently usable evidence collected in the same invocation.
	Explain *ExplainResult `json:"explain,omitempty"`
	// SchemaVersion is the value of ReportSchemaVersion for this report.
	SchemaVersion   string            `json:"schema_version"`
	Context         AnalysisContext   `json:"context"`
	Summary         AnalysisSummary   `json:"summary"`
	Issues          []*Issue          `json:"issues"`
	Recommendations []Recommendation  `json:"recommendations"`
	Tables          []TableSnapshot   `json:"tables"`
	Assessment      AssessmentReport  `json:"assessment"`
	Diagnostics     *DiagnosticReport `json:"diagnostics,omitempty"`
	DebugTrace      *DebugTraceReport `json:"debug_trace,omitempty"`
	// Language is a migration-only adapter field. It does not authorize
	// flattening the public report's Context and message contracts.
	Language string `json:"-"`
}

// Report is the engine-neutral name for the versioned report.
type Report = AnalyzeResult

// AnalysisContext describes the immutable inputs and effective output level.
type AnalysisContext struct {
	SQL           string `json:"sql"`
	Engine        Engine `json:"engine"`
	EngineVersion string `json:"engine_version,omitempty"`
	Database      string `json:"database,omitempty"`
	// DefaultSchema is an explicit static name-resolution assumption, not catalog evidence.
	DefaultSchema string             `json:"default_schema,omitempty"`
	Profile       VersionProfile     `json:"profile"`
	Capabilities  []CapabilityStatus `json:"capabilities"`
	Language      string             `json:"language"`
	Mode          string             `json:"mode"`
	Identity      string             `json:"identity"`
	Recording     RecordingReport    `json:"recording"`
}

// AnalysisSummary counts observed facts, independently of detail truncation.
type AnalysisSummary struct {
	Status                AnalysisStatus     `json:"status"`
	IssueCount            int                `json:"issue_count"`
	RecommendationCount   int                `json:"recommendation_count"`
	CandidateDispositions []DispositionCount `json:"candidate_dispositions"`
	Conclusion            Message            `json:"conclusion"`
}

// DispositionCount counts all observed candidates of one final disposition.
type DispositionCount struct {
	Disposition string `json:"disposition"`
	Count       int    `json:"count"`
}

// PredicateSource identifies a column operand in an original SQL Boolean branch.
// ClauseOrdinal and BranchOrdinal are zero-based within the parser's clause
// list and bounded disjunction of conjunctions. They do not identify plan
// branches, imply pushdown, or claim that an index serves the entire branch.
type PredicateSource struct {
	QueryBlockID  string   `json:"query_block_id"`
	Clause        string   `json:"clause"`
	ClauseOrdinal int      `json:"clause_ordinal"`
	BranchOrdinal int      `json:"branch_ordinal"`
	Location      Location `json:"location"`
}

// SQLTarget locates only proven physical bindings or explicit unresolved syntax.
type SQLTarget struct {
	PredicateSources []PredicateSource `json:"predicate_sources,omitempty"`
	// Structural paths are retained for decoding; current MySQL producers omit them.
	QueryBlockPath string `json:"query_block_path,omitempty"`
	OccurrencePath string `json:"occurrence_path,omitempty"`
	PlanPath       string `json:"plan_path,omitempty"`
	Alias          string `json:"alias,omitempty"`
	// Clause preserves the syntactic scope without claiming physical binding.
	Clause        string    `json:"clause,omitempty"`
	TableID       string    `json:"table_id,omitempty"`
	ReferenceID   string    `json:"reference_id,omitempty"`
	QueryBlockID  string    `json:"query_block_id,omitempty"`
	Columns       []string  `json:"columns,omitempty"`
	BindingStatus string    `json:"binding_status"`
	Location      *Location `json:"location,omitempty"`
}

// Issue is a retained problem. Candidate rejection never removes its
// evidence.
type Issue struct {
	ID          string      `json:"id"`
	Code        string      `json:"code"`
	Rule        string      `json:"rule"`
	Source      IssueSource `json:"source"`
	Category    string      `json:"category"`
	Severity    Severity    `json:"severity"`
	Clause      string      `json:"clause,omitempty"`
	Column      string      `json:"column,omitempty"`
	Title       Message     `json:"title"`
	Description Message     `json:"description"`
	// Message is the legacy rendered description used by engine rules that
	// have not migrated to the structured Title and Description fields.
	Message  string        `json:"message,omitempty"`
	Targets  []SQLTarget   `json:"targets"`
	Location *Location     `json:"location,omitempty"`
	Evidence []EvidenceRef `json:"evidence"`
	Advice   IssueAdvice   `json:"advice"`
	// Suggestions preserve engine-neutral guidance without promoting a
	// non-executable action into a report recommendation.
	Suggestions []*Suggestion `json:"suggestions"`
	// Type and Schema preserve the flat identity consumed by legacy adapters.
	// New consumers should use Code and Targets instead.
	Type   string `json:"type,omitempty"`
	Schema string `json:"schema,omitempty"`
	Table  string `json:"table,omitempty"`
	// DescriptionRef is read by engine-local re-rendering code. New reports
	// persist the structured Title and Description instead.
	DescriptionRef *MessageRef `json:"description_ref,omitempty"`
	// LegacyDescription is the migration-only rendered source used to rebuild
	// engine-specific suggestion and issue text without changing rule code.
	LegacyDescription string `json:"-"`
}

// IssueAdvice describes this report's advice, not a database remediation.
type IssueAdvice struct {
	Status     string   `json:"status"`
	ReasonCode string   `json:"reason_code,omitempty"`
	Message    *Message `json:"message,omitempty"`
}

// CandidateReport is a generated, non-executable action and its final decision.
type CandidateReport struct {
	// GenerationReasons are producer-recorded mechanisms, never adoption decisions.
	GenerationReasons []RationaleClaim   `json:"generation_reasons"`
	ID                string             `json:"id"`
	Kind              string             `json:"kind"`
	IssueIDs          []string           `json:"issue_ids"`
	FindingIDs        []string           `json:"finding_ids"`
	Rule              string             `json:"rule"`
	Targets           []SQLTarget        `json:"targets"`
	Actions           []ActionDefinition `json:"actions"`
	Evidence          []EvidenceRef      `json:"evidence"`
	Disposition       string             `json:"disposition"`
	FinalDecision     DecisionRecord     `json:"final_decision"`
	EvaluationIDs     []string           `json:"evaluation_ids"`
	MergedInto        string             `json:"merged_into,omitempty"`
	SupersededBy      string             `json:"superseded_by,omitempty"`
}

// ActionDefinition is a typed, non-executable design. SQL is not a payload.
type ActionDefinition struct {
	ID string `json:"id"`
	// Kind selects the populated payload member.
	// One of: INDEX, REWRITE, OPERATIONAL.
	Kind        string             `json:"kind"`
	Target      SQLTarget          `json:"target"`
	Index       *IndexDefinition   `json:"index,omitempty"`
	Rewrite     *RewriteDefinition `json:"rewrite,omitempty"`
	Operational *Message           `json:"operational,omitempty"`
}

// RewriteDefinition retains qualification without exposing unapproved SQL.
type RewriteDefinition struct {
	AttemptID            string             `json:"attempt_id"`
	Strategy             string             `json:"strategy"`
	Qualified            bool               `json:"qualified"`
	Executable           bool               `json:"executable"`
	Selected             bool               `json:"selected"`
	SafetyStatus         string             `json:"safety_status"`
	Diff                 LogicalRewriteDiff `json:"diff"`
	BaselineFingerprint  string             `json:"baseline_fingerprint"`
	CandidateFingerprint string             `json:"candidate_fingerprint"`
	EvidenceIdentities   []string           `json:"evidence_identities"`
}

// DecisionRecord is one observed decision about one controlled subject.
type DecisionRecord struct {
	ID           string        `json:"id"`
	Stage        string        `json:"stage"`
	Subject      SubjectRef    `json:"subject"`
	Outcome      string        `json:"outcome"`
	ReasonCode   string        `json:"reason_code"`
	Message      Message       `json:"message"`
	Evidence     []EvidenceRef `json:"evidence"`
	EvaluationID string        `json:"evaluation_id,omitempty"`
}

// SubjectRef identifies a candidate, evaluation or finding in this report.
type SubjectRef struct {
	Kind     string `json:"kind"`
	ObjectID string `json:"object_id"`
}

// EvidenceRef refers to an authoritative object, never an arbitrary JSONPath.
type EvidenceRef struct {
	Kind     string `json:"kind"`
	ObjectID string `json:"object_id"`
}

// EvidenceRecord carries typed canonical facts not otherwise owned by an object.
type EvidenceRecord struct {
	ID               string        `json:"id"`
	Kind             string        `json:"kind"`
	Source           string        `json:"source"`
	Target           *SQLTarget    `json:"target,omitempty"`
	SnapshotIdentity string        `json:"snapshot_identity,omitempty"`
	Quality          string        `json:"quality"`
	ClaimStrength    string        `json:"claim_strength"`
	Dependencies     []EvidenceRef `json:"dependencies"`
	Policy           *PolicyFact   `json:"policy,omitempty"`
	Finding          *FindingFact  `json:"finding,omitempty"`
	Notice           *Notice       `json:"notice,omitempty"`
}

// PolicyFact records an effective threshold, not a display-layer default.
type PolicyFact struct {
	ID                        string   `json:"id"`
	MinimumImprovementPercent *float64 `json:"minimum_improvement_percent"`
}

// FindingFact retains a coordinated finding's identity and keeper reference.
type FindingFact struct {
	Rule     string      `json:"rule"`
	Code     string      `json:"code"`
	KeeperID string      `json:"keeper_id,omitempty"`
	Targets  []SQLTarget `json:"targets"`
}

// Reason separates a machine code, evidence and the strength of a claim.
type Reason struct {
	Code          string        `json:"code"`
	Message       Message       `json:"message"`
	Evidence      []EvidenceRef `json:"evidence"`
	ClaimStrength string        `json:"claim_strength"`
}

const (
	// BindingUnresolved marks syntax whose physical binding is not proven.
	BindingUnresolved = "UNRESOLVED"
	// StructureNotCollected marks metadata that was not collected.
	StructureNotCollected = "NOT_COLLECTED"
	// MetricUnavailable marks an unobserved metric, never a zero value.
	MetricUnavailable = "UNAVAILABLE"
)
