package analysis

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Engine identifies the SQL engine that produced a result.
type Engine string

const (
	// EngineMySQL identifies MySQL results. The existing MySQL Agent does not
	// implement Agent in the first public API version.
	EngineMySQL Engine = "MYSQL"
	// EnginePostgreSQL identifies PostgreSQL results.
	EnginePostgreSQL Engine = "POSTGRESQL"
)

// ServerVersion is a stable server-version summary.
type ServerVersion struct {
	Raw   string `json:"raw,omitempty"`
	Num   int    `json:"num,omitempty"`
	Major int    `json:"major,omitempty"`
	Minor int    `json:"minor,omitempty"`
}

// VersionProfile describes the engine profile used to interpret a server.
type VersionProfile struct {
	ID                string `json:"id"`
	Major             int    `json:"major"`
	Reference         bool   `json:"reference,omitempty"`
	CostModelRevision string `json:"cost_model_revision,omitempty"`
}

// CapabilityID identifies an independently reportable engine capability.
type CapabilityID string

const (
	// CapabilityParser identifies SQL parser support.
	CapabilityParser CapabilityID = "PARSER"
	// CapabilityJSONExplain identifies safe JSON EXPLAIN support.
	CapabilityJSONExplain CapabilityID = "JSON_EXPLAIN"
	// CapabilityParameterizedSQL identifies parameter-reference support.
	CapabilityParameterizedSQL CapabilityID = "PARAMETERIZED_SQL"
	// CapabilityMetadata identifies catalog metadata support.
	CapabilityMetadata CapabilityID = "METADATA"
	// CapabilityStatistics identifies ordinary statistics support.
	CapabilityStatistics CapabilityID = "STATISTICS"
	// CapabilityExtendedStatistics identifies multivariate statistics support.
	CapabilityExtendedStatistics CapabilityID = "EXTENDED_STATISTICS"
	// CapabilityStaticRules identifies AST-only rules.
	CapabilityStaticRules CapabilityID = "STATIC_RULES"
	// CapabilityDynamicRules identifies metadata/plan-dependent rules.
	CapabilityDynamicRules CapabilityID = "DYNAMIC_RULES"
	// CapabilityIndexSuggestion identifies executable index recommendations.
	CapabilityIndexSuggestion CapabilityID = "INDEX_SUGGESTION"
	// CapabilityInternalCost identifies the PostgreSQL internal cost provider.
	CapabilityInternalCost CapabilityID = "INTERNAL_COST"
	// CapabilityHypoPG identifies the optional HypoPG provider.
	CapabilityHypoPG CapabilityID = "HYPOPG"
	// CapabilitySamples identifies explicitly enabled sampling.
	CapabilitySamples CapabilityID = "SAMPLES"
)

// CapabilitySupport describes whether a capability can be used reliably.
type CapabilitySupport string

const (
	// CapabilitySupported means the capability is available as documented.
	CapabilitySupported CapabilitySupport = "SUPPORTED"
	// CapabilityDegraded means the capability is available with limitations.
	CapabilityDegraded CapabilitySupport = "DEGRADED"
	// CapabilityUnavailable means the capability cannot be used.
	CapabilityUnavailable CapabilitySupport = "UNAVAILABLE"
)

// CapabilityStatus reports the effective state after profile, build, runtime,
// and configuration constraints are combined.
type CapabilityStatus struct {
	ID     CapabilityID      `json:"id"`
	Status CapabilitySupport `json:"status"`
	Reason string            `json:"reason,omitempty"`
}

// AnalysisStatus is the completeness of a non-fatal result.
type AnalysisStatus string

const (
	// AnalysisStatusComplete means all requested supported stages completed.
	AnalysisStatusComplete AnalysisStatus = "COMPLETE"
	// AnalysisStatusPartial means a result is reliable but has limitations.
	AnalysisStatusPartial AnalysisStatus = "PARTIAL"
	// AnalysisStatusUnsupported means no requested conclusion can be produced.
	AnalysisStatusUnsupported AnalysisStatus = "UNSUPPORTED"
)

// AnalysisStage identifies the stage that produced an error or diagnostic.
type AnalysisStage string

const (
	// StageProfile identifies version/profile selection.
	StageProfile AnalysisStage = "PROFILE"
	// StageParse identifies parsing and PostgreSQL AST conversion.
	StageParse AnalysisStage = "PARSE"
	// StageBind identifies name binding.
	StageBind AnalysisStage = "BIND"
	// StageMetadata identifies catalog and statistics collection.
	StageMetadata AnalysisStage = "METADATA"
	// StageExplain identifies native EXPLAIN execution or decoding.
	StageExplain AnalysisStage = "EXPLAIN"
	// StageRule identifies static or dynamic rule analysis.
	StageRule AnalysisStage = "RULE"
	// StageCost identifies cost and what-if evaluation.
	StageCost AnalysisStage = "COST"
	// StageProvider identifies cost-provider selection or operation.
	StageProvider AnalysisStage = "PROVIDER"
)

// DiagnosticCode identifies a non-fatal limitation or warning.
type DiagnosticCode string

const (
	// DiagnosticCostEstimateOnly distinguishes estimates from execution time.
	DiagnosticCostEstimateOnly DiagnosticCode = "COST_ESTIMATE_ONLY"
	// DiagnosticNotEvaluableStats indicates insufficient reliable statistics.
	DiagnosticNotEvaluableStats DiagnosticCode = "NOT_EVALUABLE_STATS"
	// DiagnosticNotEvaluablePlan indicates an unsupported plan shape.
	DiagnosticNotEvaluablePlan DiagnosticCode = "NOT_EVALUABLE_PLAN"
	// DiagnosticNotEvaluableOverflow indicates unsafe non-finite cost arithmetic.
	DiagnosticNotEvaluableOverflow DiagnosticCode = "NOT_EVALUABLE_OVERFLOW"
	// DiagnosticUnknownASTNode indicates an unsupported local AST node.
	DiagnosticUnknownASTNode DiagnosticCode = "UNKNOWN_AST_NODE"
	// DiagnosticUnknownPlanNode indicates an unknown native plan node.
	DiagnosticUnknownPlanNode DiagnosticCode = "UNKNOWN_PLAN_NODE"
	// DiagnosticPlanningContextMismatch indicates non-comparable contexts.
	DiagnosticPlanningContextMismatch DiagnosticCode = "PLANNING_CONTEXT_MISMATCH"
	// DiagnosticProviderFallback records an all-or-nothing provider fallback.
	DiagnosticProviderFallback DiagnosticCode = "PROVIDER_FALLBACK"
	// DiagnosticUnsafeRecommendation indicates that SQL action was withheld.
	DiagnosticUnsafeRecommendation DiagnosticCode = "UNSAFE_RECOMMENDATION"
	// DiagnosticMetadataUnavailable indicates that catalog metadata was unavailable
	// for the requested analysis while nonfatal AST evidence was retained.
	DiagnosticMetadataUnavailable DiagnosticCode = "METADATA_UNAVAILABLE"
	// DiagnosticStatisticsMissing indicates that planner statistics required by
	// the analysis have not been collected.
	DiagnosticStatisticsMissing DiagnosticCode = "STATISTICS_MISSING"
	// DiagnosticStatisticsTargetDisabled indicates that statistics collection
	// is disabled for an applicable column.
	DiagnosticStatisticsTargetDisabled DiagnosticCode = "STATISTICS_TARGET_DISABLED"
	// DiagnosticStatisticsStale indicates that PostgreSQL's configured
	// auto-analyze threshold has been reached.
	DiagnosticStatisticsStale DiagnosticCode = "STATISTICS_STALE"
	// DiagnosticPartitionStatisticsStale indicates that parent statistics may
	// not include newer child or partition changes.
	DiagnosticPartitionStatisticsStale DiagnosticCode = "PARTITION_STATISTICS_STALE"
	// DiagnosticExtendedStatisticsMissing indicates that correlation between
	// multiple predicate columns is unknown because no applicable persistent
	// statistics object exists.
	DiagnosticExtendedStatisticsMissing DiagnosticCode = "EXTENDED_STATISTICS_MISSING"
)

// Diagnostic is a stable machine-readable warning or unsupported feature.
type Diagnostic struct {
	Code    DiagnosticCode `json:"code"`
	Stage   AnalysisStage  `json:"stage"`
	Feature string         `json:"feature,omitempty"`
	Message string         `json:"message,omitempty"`
}

// IssueSource identifies the evidence used to prove an issue.
type IssueSource string

const (
	// IssueSourceAST means the issue is proven from SQL text and AST only.
	IssueSourceAST IssueSource = "AST"
	// IssueSourceMetadata means catalog metadata is required.
	IssueSourceMetadata IssueSource = "METADATA"
	// IssueSourceExplain means a native plan is required.
	IssueSourceExplain IssueSource = "EXPLAIN"
	// IssueSourceCombined means multiple evidence sources are required.
	IssueSourceCombined IssueSource = "COMBINED"
)

// Severity is the stable importance level of an issue. Its numeric values are
// part of the public JSON and OpenAPI contract.
type Severity int

const (
	// SeverityInfo reports neutral facts and exploratory findings.
	SeverityInfo Severity = iota
	// SeverityNotice reports non-blocking style and convention findings.
	SeverityNotice
	// SeverityWarning reports risks that should be corrected.
	SeverityWarning
	// SeverityError reports strongly evidenced defects that block release.
	SeverityError
	// SeverityCritical reports destructive or logically incorrect behavior.
	SeverityCritical
)

// String returns the stable uppercase label for a severity value.
func (s Severity) String() string {
	switch s {
	case SeverityInfo:
		return "INFO"
	case SeverityNotice:
		return "NOTICE"
	case SeverityWarning:
		return "WARNING"
	case SeverityError:
		return "ERROR"
	case SeverityCritical:
		return "CRITICAL"
	default:
		return "UNKNOWN"
	}
}

// Valid reports whether s is one of the canonical severity values.
func (s Severity) Valid() bool {
	return s >= SeverityInfo && s <= SeverityCritical
}

// MarshalJSON emits the canonical integer representation. Invalid in-memory
// values fail instead of leaking an unsupported severity onto the wire.
func (s Severity) MarshalJSON() ([]byte, error) {
	if !s.Valid() {
		return nil, fmt.Errorf("analysis: severity value %d is outside [0,4]", s)
	}
	return json.Marshal(int(s))
}

// UnmarshalJSON accepts only the canonical integer representation.
func (s *Severity) UnmarshalJSON(data []byte) error {
	if s == nil {
		return fmt.Errorf("analysis: unmarshal severity into nil receiver")
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return fmt.Errorf("analysis: severity must be an integer from 0 through 4")
	}
	var numeric int
	if err := json.Unmarshal(data, &numeric); err != nil {
		return fmt.Errorf("analysis: severity must be an integer from 0 through 4: %w", err)
	}
	value := Severity(numeric)
	if !value.Valid() {
		return fmt.Errorf("analysis: severity value %d is outside [0,4]", value)
	}
	*s = value
	return nil
}

// Location identifies a byte range and its one-based display coordinates.
// Byte offsets use the original UTF-8 SQL input.
type Location struct {
	StartOffset int `json:"start_offset"`
	EndOffset   int `json:"end_offset,omitempty"`
	Line        int `json:"line,omitempty"`
	Column      int `json:"column,omitempty"`
}

// ActionType identifies an executable or operational recommendation.
type ActionType string

const (
	// ActionSQL contains executable SQL rendered from a structured design.
	ActionSQL ActionType = "SQL"
	// ActionOperational contains a non-SQL operational step.
	ActionOperational ActionType = "OPERATIONAL"
)

// Action is emitted only when an engine can render a safe action.
type Action struct {
	Type        ActionType `json:"type"`
	SQL         string     `json:"sql,omitempty"`
	Explanation string     `json:"explanation,omitempty"`
	// ExplanationRef identifies the message template that produced Explanation.
	ExplanationRef *MessageRef `json:"explanation_ref,omitempty"`
}

// MessageRef identifies one sql-gunyu-owned message template and its
// language-neutral template arguments. Default is persisted so artifacts can
// still render a useful fallback after catalog or version changes.
type MessageRef struct {
	ID      string         `json:"id"`
	Args    map[string]any `json:"args,omitempty"`
	Default string         `json:"default,omitempty"`
}

// SuggestionType identifies a recommendation family.
type SuggestionType string

const (
	// SuggestionRewrite recommends a semantics-preserving SQL rewrite.
	SuggestionRewrite SuggestionType = "REWRITE"
	// SuggestionIndex recommends an engine-specific physical index design.
	SuggestionIndex SuggestionType = "INDEX"
	// SuggestionConfiguration recommends reviewing a runtime setting.
	SuggestionConfiguration SuggestionType = "CONFIGURATION"
)

// RelationRef identifies one physical relation without flattening its schema.
type RelationRef struct {
	Schema   string `json:"schema,omitempty"`
	Relation string `json:"relation"`
}

// Suggestion explains a recommendation and optionally carries a safe action.
type Suggestion struct {
	ID       string         `json:"id,omitempty"`
	Type     SuggestionType `json:"type"`
	Priority int            `json:"priority,omitempty"`
	Summary  string         `json:"summary"`
	Reason   string         `json:"reason,omitempty"`
	Target   *RelationRef   `json:"target,omitempty"`
	Action   *Action        `json:"action,omitempty"`
	// SummaryRef identifies the message template that produced Summary.
	SummaryRef *MessageRef `json:"summary_ref,omitempty"`
	// ReasonRef identifies the message template that produced Reason.
	ReasonRef *MessageRef `json:"reason_ref,omitempty"`
}

// Issue is an engine-neutral diagnostic summary. Rule evidence and triggering
// logic remain engine-specific.
type Issue struct {
	Rule        string      `json:"rule"`
	Source      IssueSource `json:"source"`
	Category    string      `json:"category"`
	Type        string      `json:"type"`
	Severity    Severity    `json:"severity"`
	Clause      string      `json:"clause,omitempty"`
	Schema      string      `json:"schema,omitempty"`
	Table       string      `json:"table,omitempty"`
	Column      string      `json:"column,omitempty"`
	Location    *Location   `json:"location,omitempty"`
	Description string      `json:"description"`
	// DescriptionRef identifies the message template that produced Description.
	DescriptionRef *MessageRef   `json:"description_ref,omitempty"`
	Suggestions    []*Suggestion `json:"suggestions,omitempty"`
}

// NativeRelationAccess summarizes access to one relation in a native plan.
type NativeRelationAccess struct {
	Schema        string `json:"schema,omitempty"`
	Relation      string `json:"relation"`
	Alias         string `json:"alias,omitempty"`
	NativeMethod  string `json:"native_method"`
	IndexUsed     string `json:"index_used,omitempty"`
	EstimatedRows int64  `json:"estimated_rows"`
}

// NativeExplainSummary contains stable display facts, not an engine planner IR.
type NativeExplainSummary struct {
	Engine        Engine                 `json:"engine"`
	EngineVersion string                 `json:"engine_version"`
	TotalCost     float64                `json:"total_cost"`
	RootNodeType  string                 `json:"root_node_type"`
	EstimatedRows int64                  `json:"estimated_rows"`
	Relations     []NativeRelationAccess `json:"relations,omitempty"`
	Limitations   []Diagnostic           `json:"limitations,omitempty"`
}

// WhatIfStatus describes whether a whole-query comparison is usable.
type WhatIfStatus string

const (
	// WhatIfComplete means all selected candidates were comparably evaluated.
	WhatIfComplete WhatIfStatus = "COMPLETE"
	// WhatIfPartial means some candidates were skipped or confidence degraded.
	WhatIfPartial WhatIfStatus = "PARTIAL"
	// WhatIfNotEvaluable means no safe comparison could be made.
	WhatIfNotEvaluable WhatIfStatus = "NOT_EVALUABLE"
)

// CostScope identifies the scope of comparable cost estimates.
type CostScope string

const (
	// CostScopeWholeQuery identifies full-query plan costs.
	CostScopeWholeQuery CostScope = "WHOLE_QUERY"
	// CostScopeAccessPath identifies a local relation access-path cost.
	CostScopeAccessPath CostScope = "ACCESS_PATH"
)

// CostProvider identifies a cost space. Values from different providers must
// never be compared arithmetically.
type CostProvider string

const (
	// CostProviderMySQLInternal is sql-gunyu's MySQL model.
	CostProviderMySQLInternal CostProvider = "SQL_GUNYU_MYSQL_INTERNAL"
	// CostProviderPostgreSQLInternal is sql-gunyu's PostgreSQL model.
	CostProviderPostgreSQLInternal CostProvider = "SQL_GUNYU_POSTGRESQL_INTERNAL"
	// CostProviderPostgreSQLNativeHypoPG is PostgreSQL native/HypoPG cost.
	CostProviderPostgreSQLNativeHypoPG CostProvider = "POSTGRESQL_NATIVE_HYPOPG"
)

// Confidence is a qualitative estimate of model coverage.
type Confidence string

const (
	// ConfidenceHigh indicates complete modeled inputs for a supported shape.
	ConfidenceHigh Confidence = "HIGH"
	// ConfidenceMedium indicates conservative simplifications.
	ConfidenceMedium Confidence = "MEDIUM"
	// ConfidenceLow indicates material missing inputs or alignment differences.
	ConfidenceLow Confidence = "LOW"
)

// CostModelIdentity defines the exact context in which costs are comparable.
type CostModelIdentity struct {
	Engine                  Engine       `json:"engine"`
	Provider                CostProvider `json:"provider"`
	Profile                 string       `json:"profile,omitempty"`
	ServerVersion           string       `json:"server_version,omitempty"`
	Revision                string       `json:"revision,omitempty"`
	ExtensionVersion        string       `json:"extension_version,omitempty"`
	DatabaseOID             uint32       `json:"database_oid,omitempty"`
	EffectiveRoleOID        uint32       `json:"effective_role_oid,omitempty"`
	SearchPathDigest        string       `json:"search_path_digest,omitempty"`
	RLSContextDigest        string       `json:"rls_context_digest,omitempty"`
	PlannerSettingsDigest   string       `json:"planner_settings_digest,omitempty"`
	CatalogStatisticsDigest string       `json:"catalog_statistics_digest,omitempty"`
	Unit                    string       `json:"unit"`
}

// CostEstimate is one full-query estimate in a declared provider identity.
type CostEstimate struct {
	Cost       float64    `json:"cost"`
	OutputRows float64    `json:"output_rows,omitempty"`
	Confidence Confidence `json:"confidence"`
	Reason     string     `json:"reason,omitempty"`
}

// CandidateCost summarizes one structured candidate design and its cost.
type CandidateCost struct {
	ID                   string        `json:"id"`
	Design               string        `json:"design"`
	Estimate             *CostEstimate `json:"estimate,omitempty"`
	CostRatio            float64       `json:"cost_ratio,omitempty"`
	CostReductionPercent float64       `json:"cost_reduction_percent,omitempty"`
	Status               WhatIfStatus  `json:"status"`
	Reason               string        `json:"reason,omitempty"`
	SuggestionIDs        []string      `json:"suggestion_ids,omitempty"`
}

// WhatIfEvaluation is a whole-query comparison within one provider identity.
type WhatIfEvaluation struct {
	Status               WhatIfStatus      `json:"status"`
	Scope                CostScope         `json:"scope"`
	Provider             CostProvider      `json:"provider"`
	ModelIdentity        CostModelIdentity `json:"model_identity"`
	Baseline             *CostEstimate     `json:"baseline,omitempty"`
	Candidates           []CandidateCost   `json:"candidates,omitempty"`
	CostRatio            float64           `json:"cost_ratio,omitempty"`
	CostReductionPercent float64           `json:"cost_reduction_percent,omitempty"`
	Confidence           Confidence        `json:"confidence,omitempty"`
	SelectedSuggestions  []string          `json:"selected_suggestions,omitempty"`
	Warnings             []Diagnostic      `json:"warnings,omitempty"`
	Unsupported          []Diagnostic      `json:"unsupported,omitempty"`
}

// AnalyzeResult is the stable public summary returned by Agent analysis.
type AnalyzeResult struct {
	SQL           string `json:"sql"`
	Engine        Engine `json:"engine"`
	EngineVersion string `json:"engine_version,omitempty"`
	// Language records the language used to materialize the message text.
	Language       string                `json:"language,omitempty"`
	Database       string                `json:"database,omitempty"`
	Profile        VersionProfile        `json:"profile"`
	Capabilities   []CapabilityStatus    `json:"capabilities,omitempty"`
	Status         AnalysisStatus        `json:"status"`
	Issues         []*Issue              `json:"issues,omitempty"`
	NativeExplain  *NativeExplainSummary `json:"native_explain,omitempty"`
	WhatIf         *WhatIfEvaluation     `json:"what_if,omitempty"`
	TablesAnalyzed []RelationRef         `json:"tables_analyzed,omitempty"`
	Warnings       []Diagnostic          `json:"warnings,omitempty"`
	Unsupported    []Diagnostic          `json:"unsupported,omitempty"`
}

// ExplainResult is the stable public summary returned by Agent.Explain.
type ExplainResult struct {
	SQL           string                `json:"sql"`
	Engine        Engine                `json:"engine"`
	EngineVersion string                `json:"engine_version,omitempty"`
	Database      string                `json:"database,omitempty"`
	Profile       VersionProfile        `json:"profile"`
	Capabilities  []CapabilityStatus    `json:"capabilities,omitempty"`
	Status        AnalysisStatus        `json:"status"`
	NativeExplain *NativeExplainSummary `json:"native_explain,omitempty"`
	Warnings      []Diagnostic          `json:"warnings,omitempty"`
	Unsupported   []Diagnostic          `json:"unsupported,omitempty"`
}
