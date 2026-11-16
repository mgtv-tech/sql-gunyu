package analysis

// Result holds engine computation facts before report assembly.
type Result struct {
	Recording       *Recording            `json:"-"`
	SQL             string                `json:"sql"`
	Engine          Engine                `json:"engine"`
	EngineVersion   string                `json:"engine_version,omitempty"`
	Language        string                `json:"language,omitempty"`
	Database        string                `json:"database,omitempty"`
	DefaultSchema   string                `json:"default_schema,omitempty"`
	Profile         VersionProfile        `json:"profile"`
	Capabilities    []CapabilityStatus    `json:"capabilities,omitempty"`
	Status          AnalysisStatus        `json:"status"`
	Issues          []*Issue              `json:"issues,omitempty"`
	NativeExplain   *NativeExplainSummary `json:"native_explain,omitempty"`
	WhatIf          *WhatIfEvaluation     `json:"what_if,omitempty"`
	LogicalRewrites *LogicalRewriteReport `json:"logical_rewrites,omitempty"`
	TablesAnalyzed  []RelationRef         `json:"tables_analyzed,omitempty"`
	Warnings        []Diagnostic          `json:"warnings,omitempty"`
	Unsupported     []Diagnostic          `json:"unsupported,omitempty"`
}

// Recording retains evidence at its owning pipeline boundary.
type Recording struct {
	NativeAccesses  []NativeAccess
	PolicyIdentity  string
	Stages          []CheckRecord
	Checks          []CheckRecord
	Findings        []*Issue
	Tables          []TableSnapshot
	IndexCandidates []RecordedIndexCandidate
}

// RecordedIndexCandidate preserves a design without parsing rendered SQL.
type RecordedIndexCandidate struct {
	SuggestionID string
	Target       SQLTarget
	Sources      []SQLTarget
	Design       IndexDefinition
	Safe         bool
}
