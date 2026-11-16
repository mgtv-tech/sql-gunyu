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
	// CapabilityInternalCost identifies an engine's internal cost provider.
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
	// DiagnosticHypoPGUnavailable means an optional HypoPG evaluation could not run.
	DiagnosticHypoPGUnavailable DiagnosticCode = "HYPOPG_UNAVAILABLE"
	// DiagnosticHypoPGScenarioFailed means at least one native scenario failed.
	DiagnosticHypoPGScenarioFailed DiagnosticCode = "HYPOPG_SCENARIO_FAILED"
	// DiagnosticHypoPGCleanupFailed means the native results and session were discarded.
	DiagnosticHypoPGCleanupFailed DiagnosticCode = "HYPOPG_CLEANUP_FAILED"
	// DiagnosticSearchIncomplete means a configured search budget left alternatives untested.
	DiagnosticSearchIncomplete DiagnosticCode = "SEARCH_INCOMPLETE"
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

// Severity keeps a stable 0..4 Go rank. Public JSON uses the uppercase label,
// matching the refactored analysis/v2 contract.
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

// Level returns the stable numeric rank. Invalid severity values return -1.
func (severity Severity) Level() int {
	if !severity.Valid() {
		return -1
	}
	return int(severity)
}

// SeverityFromLevel converts the stable 0..4 numeric rank to Severity.
func SeverityFromLevel(level int) (Severity, bool) {
	severity := Severity(level)
	if !severity.Valid() {
		return SeverityInfo, false
	}
	return severity, true
}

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

// MarshalJSON preserves the stable public string representation.
func (severity Severity) MarshalJSON() ([]byte, error) {
	if severity.Level() < 0 {
		return nil, fmt.Errorf("invalid severity value: %d", severity)
	}
	return json.Marshal(severity.String())
}

// UnmarshalJSON accepts only the five stable public strings. Numeric JSON is
// rejected even though Severity uses an integer representation in Go.
func (severity *Severity) UnmarshalJSON(data []byte) error {
	if severity == nil {
		return fmt.Errorf("unmarshal severity into nil receiver")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	var value string
	if err := decoder.Decode(&value); err != nil {
		return fmt.Errorf("severity must be one of INFO, NOTICE, WARNING, ERROR, CRITICAL: %w", err)
	}
	switch value {
	case "INFO":
		*severity = SeverityInfo
	case "NOTICE":
		*severity = SeverityNotice
	case "WARNING":
		*severity = SeverityWarning
	case "ERROR":
		*severity = SeverityError
	case "CRITICAL":
		*severity = SeverityCritical
	default:
		return fmt.Errorf("invalid severity %q", value)
	}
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

// NativeRelationAccess summarizes access to one relation in a native plan.
type NativeRelationAccess struct {
	Schema        string `json:"schema,omitempty"`
	Relation      string `json:"relation"`
	Alias         string `json:"alias,omitempty"`
	NativeMethod  string `json:"native_method"`
	IndexUsed     string `json:"index_used,omitempty"`
	EstimatedRows int64  `json:"estimated_rows"`
}

// NativeExplainSummary contains stable display facts, not a planner IR.
type NativeExplainSummary struct {
	Engine        Engine `json:"engine"`
	EngineVersion string `json:"engine_version"`
	// TotalCost is nil when the engine did not report a native cost.
	TotalCost     *float64               `json:"total_cost,omitempty"`
	RootNodeType  string                 `json:"root_node_type"`
	EstimatedRows int64                  `json:"estimated_rows"`
	Relations     []NativeRelationAccess `json:"relations,omitempty"`
	Limitations   []Diagnostic           `json:"limitations,omitempty"`
}

// WhatIfStatus describes whether a comparison is usable.
type WhatIfStatus string

const (
	// WhatIfComplete means all selected candidates were evaluated.
	WhatIfComplete WhatIfStatus = "COMPLETE"
	// WhatIfPartial means some candidates failed or were skipped.
	WhatIfPartial WhatIfStatus = "PARTIAL"
	// WhatIfNotEvaluable means no safe comparison was possible.
	WhatIfNotEvaluable WhatIfStatus = "NOT_EVALUABLE"
	// WhatIfNotEvaluated marks a candidate that was never submitted to the planner.
	WhatIfNotEvaluated WhatIfStatus = "NOT_EVALUATED"
	// WhatIfFailed marks an attempted scenario that did not yield a usable candidate plan.
	WhatIfFailed WhatIfStatus = "FAILED"
)

// CostScope identifies the scope of comparable estimates.
type CostScope string

const (
	// CostScopeWholeQuery identifies full-query plan costs.
	CostScopeWholeQuery CostScope = "WHOLE_QUERY"
	// CostScopeAccessPath identifies a local access-path cost.
	CostScopeAccessPath CostScope = "ACCESS_PATH"
)

// CostProvider identifies a cost space. Values from different providers must
// never be compared arithmetically.
type CostProvider string

const (
	// CostProviderMySQLInternal is sql-gunyu's MySQL model.
	CostProviderMySQLInternal CostProvider = "SQL_GUNYU_MYSQL_INTERNAL"
	// CostProviderPostgreSQLInternal identifies historical PostgreSQL internal model results.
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

// CostModelIdentity defines the context in which costs are comparable.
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

// LogicalRewriteDiff summarizes the semantic shape changed by one candidate.
type LogicalRewriteDiff struct {
	AddedPredicates    int `json:"added_predicates,omitempty"`
	RemovedPredicates  int `json:"removed_predicates,omitempty"`
	MovedPredicates    int `json:"moved_predicates,omitempty"`
	CopiedPredicates   int `json:"copied_predicates,omitempty"`
	ResidualPredicates int `json:"residual_predicates,omitempty"`
	ChangedRelations   int `json:"changed_relations,omitempty"`
	ChangedExpressions int `json:"changed_expressions,omitempty"`
}

// CostInterpretation defines the only valid interpretation of a relative cost
// comparison. It prevents clients from treating model ratios as native planner
// costs or measured runtime.
type CostInterpretation string

const (
	// CostInterpretationRelativeLogicalIRModelOnly means the values compare two
	// alternatives only inside one identical Logical IR model and evidence snapshot.
	CostInterpretationRelativeLogicalIRModelOnly CostInterpretation = "RELATIVE_LOGICAL_IR_MODEL_ONLY"
	// CostInterpretationRelativeInternalModelOnly means the values compare two
	// alternatives only inside one identical sql-gunyu internal model.
	CostInterpretationRelativeInternalModelOnly CostInterpretation = "RELATIVE_INTERNAL_MODEL_ONLY"
	// CostInterpretationRelativeNativePlannerCostOnly means the values compare
	// native planner estimates in one identical planning context. They are not
	// measured execution time.
	CostInterpretationRelativeNativePlannerCostOnly CostInterpretation = "RELATIVE_NATIVE_PLANNER_COST_ONLY"
)

// CostLimitationCode is a stable machine-readable boundary on cost results.
type CostLimitationCode string

const (
	// CostLimitationNotMySQLNativeCost means the values are not MySQL query_cost.
	CostLimitationNotMySQLNativeCost CostLimitationCode = "not_mysql_native_cost"
	// CostLimitationNotPostgreSQLNativeCost applies to modeled PostgreSQL costs.
	CostLimitationNotPostgreSQLNativeCost CostLimitationCode = "not_postgresql_native_cost"
	// CostLimitationNotDatabasePlanPrediction means the result does not predict
	// which physical plan the database will select.
	CostLimitationNotDatabasePlanPrediction CostLimitationCode = "not_database_plan_prediction"
	// CostLimitationNotRuntimePrediction means the result does not predict latency.
	CostLimitationNotRuntimePrediction CostLimitationCode = "not_runtime_prediction"
	// CostLimitationHypotheticalIndexOnly means the planner evaluated a
	// hypothetical index rather than a physically created index.
	CostLimitationHypotheticalIndexOnly CostLimitationCode = "hypothetical_index_only"
	// CostLimitationNotPhysicalIndexValidation means the result does not prove
	// how a physically built index behaves under execution.
	CostLimitationNotPhysicalIndexValidation CostLimitationCode = "not_physical_index_validation"
	// CostLimitationNoPartitionPruningCost means partition selection and pruning
	// are outside the current Logical IR cost comparison.
	CostLimitationNoPartitionPruningCost CostLimitationCode = "no_partition_pruning_cost"
	// CostLimitationNoIndexMergeCost means native index-merge access is outside
	// the current Logical IR physical access model.
	CostLimitationNoIndexMergeCost CostLimitationCode = "no_index_merge_cost"
	// CostLimitationNoJoinOrderSearch means the comparison costs the bound join
	// tree but does not enumerate alternative join orders.
	CostLimitationNoJoinOrderSearch CostLimitationCode = "no_join_order_search"
	// CostLimitationNoDMLMaintenanceCost means write amplification, index
	// maintenance, locking, and logging costs are not modeled for DML.
	CostLimitationNoDMLMaintenanceCost CostLimitationCode = "no_dml_maintenance_cost"
	// CostLimitationPartialPartitionPruningCost means only explicit partition
	// selection backed by per-partition row evidence is modeled.
	CostLimitationPartialPartitionPruningCost CostLimitationCode = "partial_partition_pruning_cost"
	// CostLimitationPartialIndexMergeCost means only AND intersections of
	// independently useful indexes are modeled.
	CostLimitationPartialIndexMergeCost CostLimitationCode = "partial_index_merge_cost"
	// CostLimitationBoundedJoinOrderSearch means deterministic inner-join
	// reordering is searched while outer joins and Apply remain barriers.
	CostLimitationBoundedJoinOrderSearch CostLimitationCode = "bounded_join_order_search"
	// CostLimitationPartialDMLMaintenanceCost means the model includes row and
	// index maintenance work but not locking, logging, triggers, or cascades.
	CostLimitationPartialDMLMaintenanceCost CostLimitationCode = "partial_dml_maintenance_cost"
)

// LogicalIRCostLimitations returns the stable boundaries required on every
// Logical IR model comparison. A new slice is returned for safe caller mutation.
func LogicalIRCostLimitations() []CostLimitationCode {
	return []CostLimitationCode{
		CostLimitationNotMySQLNativeCost,
		CostLimitationNotDatabasePlanPrediction,
		CostLimitationNotRuntimePrediction,
	}
}

// PostgreSQLInternalCostLimitations returns limitations for historical
// PostgreSQL internal model results.
func PostgreSQLInternalCostLimitations() []CostLimitationCode {
	return []CostLimitationCode{
		CostLimitationNotPostgreSQLNativeCost,
		CostLimitationNotDatabasePlanPrediction,
		CostLimitationNotRuntimePrediction,
	}
}

// PostgreSQLNativeHypoPGLimitations returns the stable boundaries required on
// every PostgreSQL native/HypoPG comparison.
func PostgreSQLNativeHypoPGLimitations() []CostLimitationCode {
	return []CostLimitationCode{
		CostLimitationNotRuntimePrediction,
		CostLimitationHypotheticalIndexOnly,
		CostLimitationNotPhysicalIndexValidation,
	}
}

// LogicalRewriteCostComparison is a comparable whole-query estimate in one
// declared model. It is neither a plan choice nor a runtime prediction.
type LogicalRewriteCostComparison struct {
	Provider                  CostProvider         `json:"provider"`
	ModelIdentity             CostModelIdentity    `json:"model_identity"`
	Scope                     CostScope            `json:"scope"`
	AnalysisIdentity          string               `json:"analysis_identity"`
	LogicalQueryFingerprint   string               `json:"logical_query_fingerprint"`
	CatalogIdentity           string               `json:"catalog_identity"`
	StatisticsIdentity        string               `json:"statistics_identity"`
	Baseline                  CostEstimate         `json:"baseline"`
	Candidate                 CostEstimate         `json:"candidate"`
	Status                    WhatIfStatus         `json:"status"`
	ReasonCode                string               `json:"reason_code,omitempty"`
	Reason                    string               `json:"reason,omitempty"`
	ModelCostRatio            *float64             `json:"model_cost_ratio,omitempty"`
	ModelCostReductionPercent *float64             `json:"model_cost_reduction_percent,omitempty"`
	Interpretation            CostInterpretation   `json:"interpretation"`
	Limitations               []CostLimitationCode `json:"limitations"`
}

// LogicalRewriteAttempt describes one independently evaluated rewrite.
type LogicalRewriteAttempt struct {
	AttemptID            string                        `json:"attempt_id"`
	Strategy             string                        `json:"strategy"`
	Selected             bool                          `json:"selected,omitempty"`
	Qualified            bool                          `json:"qualified"`
	NoSemanticChange     bool                          `json:"no_semantic_change,omitempty"`
	Executable           bool                          `json:"executable"`
	SQL                  string                        `json:"sql,omitempty"`
	SafetyStatus         string                        `json:"safety_status"`
	QualificationReasons []string                      `json:"qualification_reasons,omitempty"`
	DiffSummary          LogicalRewriteDiff            `json:"diff_summary"`
	BaselineFingerprint  string                        `json:"baseline_fingerprint"`
	CandidateFingerprint string                        `json:"candidate_fingerprint"`
	CostComparison       *LogicalRewriteCostComparison `json:"cost_comparison,omitempty"`
	EvidenceIdentities   []string                      `json:"evidence_identities,omitempty"`
	Limitations          []string                      `json:"limitations,omitempty"`
}

// LogicalRewriteReport exposes rewrite candidates without runtime claims.
type LogicalRewriteReport struct {
	QueryFingerprint  string                  `json:"query_fingerprint"`
	SelectedAttemptID string                  `json:"selected_attempt_id,omitempty"`
	Attempts          []LogicalRewriteAttempt `json:"attempts"`
}

// CandidateCost summarizes one structured candidate design and its cost.
type CandidateCost struct {
	ID       string        `json:"id"`
	Design   string        `json:"design"`
	Estimate *CostEstimate `json:"estimate,omitempty"`
	// CostRatio and CostReductionPercent are the legacy model comparison
	// fields. New reports expose the explicitly scoped pointers below.
	CostRatio                 float64              `json:"cost_ratio,omitempty"`
	CostReductionPercent      float64              `json:"cost_reduction_percent,omitempty"`
	ModelCostRatio            *float64             `json:"model_cost_ratio,omitempty"`
	ModelCostReductionPercent *float64             `json:"model_cost_reduction_percent,omitempty"`
	Interpretation            CostInterpretation   `json:"interpretation,omitempty"`
	Limitations               []CostLimitationCode `json:"limitations,omitempty"`
	Status                    WhatIfStatus         `json:"status"`
	Reason                    string               `json:"reason,omitempty"`
	SuggestionIDs             []string             `json:"suggestion_ids,omitempty"`
	// UsedHypotheticalIndexes lists the submitted design names observed in native EXPLAIN.
	UsedHypotheticalIndexes []string `json:"used_hypothetical_indexes,omitempty"`
	// UsedHypotheticalSuggestionIDs identifies only the designs used by the native plan.
	UsedHypotheticalSuggestionIDs []string `json:"used_hypothetical_suggestion_ids,omitempty"`
	// CreatedHypotheticalSuggestionIDs records successful submissions before an attempt failed.
	CreatedHypotheticalSuggestionIDs []string `json:"-"`
	// NativeAccesses supplies per-node evidence to the connected report projector.
	NativeAccesses []RecordedNativeAccess `json:"-"`
}

// WhatIfEvaluation is a whole-query comparison within one provider identity.
type WhatIfEvaluation struct {
	Status                  WhatIfStatus      `json:"status"`
	Scope                   CostScope         `json:"scope"`
	Provider                CostProvider      `json:"provider"`
	ModelIdentity           CostModelIdentity `json:"model_identity"`
	AnalysisIdentity        string            `json:"analysis_identity,omitempty"`
	LogicalQueryFingerprint string            `json:"logical_query_fingerprint,omitempty"`
	CatalogIdentity         string            `json:"catalog_identity,omitempty"`
	StatisticsIdentity      string            `json:"statistics_identity,omitempty"`
	Baseline                *CostEstimate     `json:"baseline,omitempty"`
	Candidates              []CandidateCost   `json:"candidates,omitempty"`
	// CostRatio and CostReductionPercent are compatibility model summaries.
	CostRatio                 float64              `json:"cost_ratio,omitempty"`
	CostReductionPercent      float64              `json:"cost_reduction_percent,omitempty"`
	ModelCostRatio            *float64             `json:"model_cost_ratio,omitempty"`
	ModelCostReductionPercent *float64             `json:"model_cost_reduction_percent,omitempty"`
	Interpretation            CostInterpretation   `json:"interpretation,omitempty"`
	Limitations               []CostLimitationCode `json:"limitations,omitempty"`
	Confidence                Confidence           `json:"confidence,omitempty"`
	SelectedSuggestions       []string             `json:"selected_suggestions,omitempty"`
	Warnings                  []Diagnostic         `json:"warnings,omitempty"`
	Unsupported               []Diagnostic         `json:"unsupported,omitempty"`
}

// LegacyAnalyzeResult is the prior flat engine result. New public callers use
// AnalyzeResult in report.go and receive an evidence-bound summary.
type LegacyAnalyzeResult struct {
	SQL            string                `json:"sql"`
	Engine         Engine                `json:"engine"`
	EngineVersion  string                `json:"engine_version,omitempty"`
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

// LegacyOptimizeResult is the prior internal MySQL optimizer dump retained for
// callers that have not migrated to the current public report.
type LegacyOptimizeResult struct {
	SQL            string                `json:"sql"`
	Database       string                `json:"database,omitempty"`
	Language       string                `json:"language,omitempty"`
	Status         AnalysisStatus        `json:"status"`
	Issues         []*Issue              `json:"issues,omitempty"`
	NativeExplain  *NativeExplainSummary `json:"native_explain,omitempty"`
	WhatIf         *WhatIfEvaluation     `json:"what_if,omitempty"`
	TablesAnalyzed []RelationRef         `json:"tables_analyzed,omitempty"`
	Warnings       []Diagnostic          `json:"warnings,omitempty"`
	Unsupported    []Diagnostic          `json:"unsupported,omitempty"`
}

// RawMySQLCostModelIdentity mirrors the MySQL internal cost identity without
// introducing an analysis-to-optimizer dependency.
type RawMySQLCostModelIdentity struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Profile string `json:"profile,omitempty"`
	Unit    string `json:"unit"`
}

// RawMySQLRelationRef identifies one physical MySQL relation.
type RawMySQLRelationRef struct {
	Database string
	Table    string
}

// RawMySQLIssue is the neutral projection input for one MySQL rule finding.
type RawMySQLIssue struct {
	ID, Rule, Clause, Database, Table, TableAlias string
	Source, Type, Category, PlanPath              string
	Severity                                      Severity
	Columns                                       []string
	QueryBlockID                                  int
	StartOffset, EndOffset                        int
	StartLine, StartColumn                        int
	Message                                       string
	MessageRef                                    *MessageRef
	Suggestions                                   []*RawMySQLSuggestion
}

// RawMySQLSuggestion is the projection input for one MySQL recommendation.
type RawMySQLSuggestion struct {
	ID, Message    string
	MessageRef     *MessageRef
	Index          *RawMySQLIndexSpec
	HasIndexAction bool
}

// RawMySQLIndexSpec is the projection input for one index design.
type RawMySQLIndexSpec struct {
	Table, Name, Method string
	Unique              bool
	KeyParts            []RawMySQLIndexKeyPart
	CoveringColumns     []string
}

// RawMySQLIndexKeyPart is one ordered index key.
type RawMySQLIndexKeyPart struct{ Column string }

// RawMySQLAccess is the projection input for one modeled or native access.
type RawMySQLAccess struct {
	Table, Database, PhysicalTable, Alias, PlanPath, AccessMethod, IndexUsed string
	QueryBlockID                                                             int
	RowsExamined, OutputRows                                                 int64
	BindingStatus                                                            string
}

// RawMySQLNativePlan is the projection input for native EXPLAIN evidence.
type RawMySQLNativePlan struct {
	EngineVersion string
	QueryCost     *float64
	Accesses      []RawMySQLAccess
}

// RawMySQLPlan is the projection input for one internal model plan.
type RawMySQLPlan struct {
	PlanDigest               string
	TotalCost, StartupCost   float64
	OutputRows, RowsExamined int64
	RootOperator             string
	Accesses                 []RawMySQLAccess
}

// RawMySQLWhatIf is the projection input for one whole-query comparison.
type RawMySQLWhatIf struct {
	Model               RawMySQLCostModelIdentity
	Status, Scope       string
	Baseline            RawMySQLPlan
	Candidate           RawMySQLPlan
	Change              RawMySQLCostChange
	Warnings            []RawMySQLWhatIfWarning
	SelectedSuggestions []string
	RejectedSuggestions []RawMySQLRejectedSuggestion
	CandidateIndexes    []string
}

// RawMySQLCostChange is the relative change within one declared model.
type RawMySQLCostChange struct {
	CostRatio, CostReductionPercent float64
}

// RawMySQLWhatIfWarning is a non-fatal comparison limitation.
type RawMySQLWhatIfWarning struct {
	Code, Message string
}

// RawMySQLRejectedSuggestion identifies one rejected physical design.
type RawMySQLRejectedSuggestion struct {
	SuggestionID string `json:"suggestion_id"`
}

// RawMySQLStructure records the availability of one table definition.
type RawMySQLStructure struct {
	Database, Table, CreateTableSQL string
}

// RawMySQLDiagnostic is a non-fatal analysis limitation.
type RawMySQLDiagnostic struct {
	Code, Message, Database, Table string
}

// ExplainResult is the stable public summary returned by Agent.Explain.
type ExplainResult struct {
	// Execution records the narrow native-plan request, when supplied by the engine.
	Execution *ExecutionReport `json:"execution,omitempty"`
	// Rows retains traditional native EXPLAIN fields without a physical binding claim.
	Rows          []NativeExplainRow    `json:"rows,omitempty"`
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

// ExplainFieldAnalysis contains localized diagnostics for a native plan field.
type ExplainFieldAnalysis struct {
	ToolTipRefs      []MessageRef         `json:"tool_tip_refs,omitempty"`
	ToolTipSeparator *MessageRef          `json:"tool_tip_separator,omitempty"`
	ToolTip          string               `json:"tool_tip,omitempty"`
	Results          []ExplainFieldResult `json:"results,omitempty"`
}

// ExplainFieldResult preserves the diagnostic severity emitted by the engine.
type ExplainFieldResult struct {
	MessageRef *MessageRef `json:"message_ref,omitempty"`
	Message    string      `json:"message"`
	Severity   Severity    `json:"severity"`
}

// NativeExplainRow is a traditional plan row, not an executable recommendation.
type NativeExplainRow struct {
	Issues        []ExplainFieldResult            `json:"issues,omitempty"`
	Partitions    string                          `json:"partitions,omitempty"`
	Ref           []string                        `json:"ref,omitempty"`
	Extra         string                          `json:"extra,omitempty"`
	Scalability   string                          `json:"scalability,omitempty"`
	FieldAnalysis map[string]ExplainFieldAnalysis `json:"field_analysis,omitempty"`
	ID            int                             `json:"id"`
	SelectType    string                          `json:"select_type"`
	RelationLabel string                          `json:"relation_label"`
	BindingStatus string                          `json:"binding_status"`
	NativeMethod  string                          `json:"native_method"`
	PossibleKeys  []string                        `json:"possible_keys"`
	IndexUsed     string                          `json:"index_used,omitempty"`
	KeyLength     string                          `json:"key_length,omitempty"`
	RowsExamined  int64                           `json:"rows_examined"`
	Filtered      float64                         `json:"filtered"`
}
