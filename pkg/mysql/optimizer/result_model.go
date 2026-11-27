// result_model.go defines the public boundary between native EXPLAIN facts and
// internal whole-query what-if predictions. Keeping these representations
// separate prevents callers from comparing incompatible absolute cost units.
package optimizer

import (
	"fmt"
	"math"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

const (
	internalCostModelName = "SQL_GUNYU_INTERNAL"
	internalCostUnit      = "INTERNAL_COST_UNIT"
)

// NativeExplainBaseline describes MySQL's estimate for the physical plan that
// is legal under the schema and query hints currently present in the database.
// Its cost values are native EXPLAIN estimates and must not be compared as
// absolute values with the internal what-if model.
type NativeExplainBaseline struct {
	// Engine identifies the database engine that produced the EXPLAIN result.
	Engine string `json:"engine"`
	// EngineVersion is omitted when the server version is unavailable.
	EngineVersion string `json:"engine_version,omitempty"`
	// QueryCost is the root query_cost reported by EXPLAIN FORMAT=JSON.
	// It is nil when the server does not report cost_info, including MySQL 5.6.
	// Nil is not zero; a pointer to 0 is a reported zero cost. Do not compare
	// this value with the internal what-if model.
	QueryCost *float64 `json:"query_cost,omitempty"`
	// Accesses preserves table-access estimates separately from the root cost so
	// callers do not mistake per-table rows or CPU cost for whole-query metrics.
	Accesses []NativeAccessSnapshot `json:"accesses,omitempty"`
}

// NativeAccessSnapshot describes one table-access node from the native MySQL
// EXPLAIN plan. Multiple entries may refer to the same table in self joins or
// separate query blocks.
type NativeAccessSnapshot struct {
	// Table is the relation name or alias reported by MySQL.
	Table string `json:"table"`
	// Database and PhysicalTable identify a uniquely bound physical relation.
	Database      string `json:"database,omitempty"`
	PhysicalTable string `json:"physical_table,omitempty"`
	Alias         string `json:"alias,omitempty"`
	QueryBlockID  int    `json:"query_block_id,omitempty"`
	PlanPath      string `json:"plan_path,omitempty"`
	BindingStatus string `json:"binding_status,omitempty"`
	// AccessMethod is the native access_type, such as ALL, range, ref, or eq_ref.
	AccessMethod string `json:"access_method"`
	// PossibleKeys lists indexes MySQL considered legal for this access.
	PossibleKeys []string `json:"possible_keys,omitempty"`
	// IndexUsed is the index selected by the native plan, when present.
	IndexUsed string `json:"index_used,omitempty"`
	// RowsExamined is MySQL's rows_examined_per_scan estimate.
	RowsExamined int64 `json:"rows_examined"`
	// OutputRows is MySQL's rows_produced_per_join estimate.
	OutputRows int64 `json:"output_rows"`
	// Filtered is MySQL's estimated percentage of rows surviving attached filters.
	Filtered float64 `json:"filtered"`
	// ReadCost, EvalCost, and PrefixCost retain native per-access cost components.
	ReadCost   float64 `json:"read_cost,omitempty"`
	EvalCost   float64 `json:"eval_cost,omitempty"`
	PrefixCost float64 `json:"prefix_cost,omitempty"`
	// UsingFilesort and UsingTemporaryTable expose native blocking-work flags.
	UsingFilesort       bool `json:"using_filesort,omitempty"`
	UsingTemporaryTable bool `json:"using_temporary_table,omitempty"`
}

// CostModelIdentity identifies the cost space used for both sides of a what-if
// comparison. Baseline and Candidate are comparable only when this complete
// identity is equal; none of its costs are durations or native MySQL costs.
type CostModelIdentity struct {
	// Name identifies the planner and cost model implementation that produced
	// both estimates.
	Name string `json:"name"`
	// Version identifies the work-accounting revision used for comparison.
	Version string `json:"version,omitempty"`
	// Profile names an internal constant set when the server has no native cost
	// tables. MySQL 5.6 uses mysql-5.6-internal-5.7-constants, which reuses the
	// 5.7 numeric constants and is not a native 5.6 cost. Empty keeps the
	// historical unlabeled internal model.
	Profile string `json:"profile,omitempty"`
	// Unit names the model-specific cost space. The value is neither elapsed
	// time nor a unit used by the native database optimizer.
	Unit string `json:"unit"`
}

// ModelPlanEstimate is a whole-query estimate produced by the internal planner.
// Baseline and candidate estimates in one WhatIfEvaluation always share the
// same logical query, statistics snapshot, model identity, and cost unit.
type ModelPlanEstimate struct {
	// TotalCost is the cumulative internal work estimate for producing all rows
	// from the complete plan. It includes the modeled work of all child operators.
	TotalCost float64 `json:"total_cost"`
	// StartupCost is the cumulative internal work required before the plan root
	// can emit its first output row, or its first batch for a batched operator, to
	// the executor's result consumer. It does not include protocol serialization,
	// network transfer, driver buffering, or time until an application receives
	// data. A fully blocking operator commonly has StartupCost == TotalCost.
	StartupCost float64 `json:"startup_cost,omitempty"`
	// OutputRows is the estimated number of rows emitted by the plan root. A
	// semantics-preserving index change should not materially change this value.
	OutputRows int64 `json:"output_rows,omitempty"`
	// RowsExamined is accumulated modeled row-processing work across the plan.
	// It is not equivalent to one table's MySQL rows_examined_per_scan value.
	RowsExamined int64 `json:"rows_examined,omitempty"`
	// PlanDigest is a deterministic fingerprint of the modeled physical plan
	// shape and relevant physical properties; it is not a SQL fingerprint.
	PlanDigest string `json:"plan_digest,omitempty"`
	// RootOperator names the root physical operator selected by the internal
	// planner, such as LIMIT, SORT, or NESTED_LOOP_JOIN.
	RootOperator string `json:"root_operator,omitempty"`
	// AccessMethod summarizes the modeled access only for a single-access plan.
	// Multi-access plans expose ownership through Accesses instead.
	AccessMethod string `json:"access_method,omitempty"`
	// IndexUsed is the index used by the single summarized access.
	IndexUsed string `json:"index_used,omitempty"`
	// Accesses preserves relation ownership for every modeled table access.
	Accesses []ModelAccessSnapshot `json:"accesses,omitempty"`
	// NeedsSorting reports whether the modeled query contains a sort operator.
	NeedsSorting bool `json:"needs_sorting,omitempty"`
	// LooseScanUsesRowMarginal records a conservative lookup-work estimate
	// without a conditional count of the distinct keys surviving the filter.
	LooseScanUsesRowMarginal bool `json:"loose_scan_uses_row_marginal,omitempty"`
	// FirstMatchUsesUnconditionedFanout records a ref estimate that omits
	// fixed suffix keys used by the probe when costing lookup fanout.
	FirstMatchUsesUnconditionedFanout bool `json:"first_match_uses_unconditioned_fanout,omitempty"`
	// CostLower and CostUpper bound TotalCost within recorded operator cost
	// intervals (such as DuplicateWeedout memory/disk storage uncertainty).
	// Both are populated only when HasCostInterval is true.
	CostLower float64 `json:"cost_lower,omitempty"`
	// CostUpper is the upper bound of TotalCost when HasCostInterval is true.
	CostUpper float64 `json:"cost_upper,omitempty"`
	// HasCostInterval reports whether CostLower and CostUpper represent a
	// recorded operator cost interval for this plan.
	HasCostInterval bool `json:"has_cost_interval,omitempty"`
}

// ModelAccessSnapshot describes one relation access in an internal modeled plan.
type ModelAccessSnapshot struct {
	Database      string `json:"database,omitempty"`
	PhysicalTable string `json:"physical_table"`
	Alias         string `json:"alias,omitempty"`
	QueryBlockID  int    `json:"query_block_id,omitempty"`
	PlanPath      string `json:"plan_path,omitempty"`
	AccessMethod  string `json:"access_method"`
	IndexUsed     string `json:"index_used,omitempty"`
	RowsExamined  int64  `json:"rows_examined"`
	// indexNames preserves exact request-local identities; IndexUsed is display-only.
	indexNames []string
}

// PredictedChange contains scale-independent changes between the internal
// baseline and candidate plans. These values are the preferred public summary
// because they do not mix native and internal absolute cost units.
type PredictedChange struct {
	// CostRatio is Candidate.TotalCost / Baseline.TotalCost. Values below one
	// mean the candidate is cheaper in the internal model.
	CostRatio float64 `json:"cost_ratio,omitempty"`
	// CostReductionPercent is (baseline-candidate)/baseline*100, clamped to the
	// range 0..100. It is a model prediction, not measured runtime improvement.
	CostReductionPercent float64 `json:"cost_reduction_percent,omitempty"`
	// PredictedSpeedupRatio is baseline_cost / candidate_cost. It is a model
	// ratio, not a claim about wall-clock execution time. For example, 2 means
	// half the modeled cost, not a guarantee that the query runs twice as fast.
	PredictedSpeedupRatio float64 `json:"predicted_speedup_ratio,omitempty"`
	// RowsReducedPercent is the modeled reduction in accumulated RowsExamined.
	// It does not describe a reduction in rows returned to the caller.
	RowsReducedPercent float64 `json:"rows_reduced_percent,omitempty"`
}

// BaselineAlignment records whether the internal baseline plan is structurally
// consistent with the native EXPLAIN plan. Alignment affects confidence and
// diagnostics only; native and internal absolute costs remain incomparable.
type BaselineAlignment struct {
	// Attempted is true when the analysis had enough native and internal plan
	// information to try structural validation.
	Attempted bool `json:"attempted"`
	// Matched is true only when the supported checks for table accesses, indexes,
	// join order/algorithms, row estimates, and blocking operators all pass.
	Matched bool `json:"matched"`
	// Reasons explains why validation was unavailable or which structural check
	// failed. An empty slice with Matched=true means all supported checks passed.
	Reasons []string `json:"reasons,omitempty"`
}

// WhatIfCandidateIndex identifies a hypothetical index used by the evaluated
// candidate plan. It remains visible when the candidate is below the
// recommendation threshold so callers can explain what was compared.
type WhatIfCandidateIndex struct {
	SuggestionID string   `json:"suggestion_id,omitempty"`
	Database     string   `json:"database,omitempty"`
	Table        string   `json:"table"`
	Name         string   `json:"name"`
	Columns      []string `json:"columns"`
}

// WhatIfSuggestionRejectionCode is a stable machine-readable explanation for
// why one evaluated physical-design suggestion was not recommended.
type WhatIfSuggestionRejectionCode string

const (
	WhatIfRejectionCandidateIndexNotUsed        WhatIfSuggestionRejectionCode = "CANDIDATE_INDEX_NOT_USED"
	WhatIfRejectionLowCardinalityIndexNotUsed   WhatIfSuggestionRejectionCode = "LOW_CARDINALITY_CANDIDATE_INDEX_NOT_USED"
	WhatIfRejectionBaselineCostNotImproved      WhatIfSuggestionRejectionCode = "BASELINE_COST_NOT_IMPROVED"
	WhatIfRejectionBelowRecommendationThreshold WhatIfSuggestionRejectionCode = "BELOW_RECOMMENDATION_THRESHOLD"
	WhatIfRejectionSuperseded                   WhatIfSuggestionRejectionCode = "SUPERSEDED"
	WhatIfRejectionEvaluationFailed             WhatIfSuggestionRejectionCode = "EVALUATION_FAILED"
	WhatIfRejectionCandidateNotSelected         WhatIfSuggestionRejectionCode = "CANDIDATE_NOT_SELECTED"
)

// WhatIfSuggestionRejection explains why a candidate generated by the rule
// layer was not retained by whole-query search. Evidence remains
// language-neutral; Reason and ReasonRef provide a user-facing explanation
// that can be rendered again without re-running analysis.
type WhatIfSuggestionRejection struct {
	SuggestionID string                        `json:"suggestion_id"`
	Code         WhatIfSuggestionRejectionCode `json:"code"`
	Reason       string                        `json:"reason"`
	ReasonRef    *MessageRef                   `json:"reason_ref,omitempty"`
	Evidence     *IndexEvidence                `json:"evidence,omitempty"`
}

// CandidateDecision summarizes the final recommendation decision after the
// complete candidate pipeline has run. It is distinct from WhatIfStatus: a
// usable what-if evaluation may still decide not to recommend any candidate.
type CandidateDecision string

const (
	CandidateDecisionRecommended    CandidateDecision = "RECOMMENDED"
	CandidateDecisionNotRecommended CandidateDecision = "NOT_RECOMMENDED"
	CandidateDecisionNotEvaluable   CandidateDecision = "NOT_EVALUABLE"
)

// CandidateKind identifies the physical-design mutation represented by one
// candidate. A suggestion may combine an index and a structured hint change.
type CandidateKind string

const (
	CandidateKindIndex        CandidateKind = "INDEX"
	CandidateKindHint         CandidateKind = "HINT"
	CandidateKindIndexAndHint CandidateKind = "INDEX_AND_HINT"
	CandidateKindUnknown      CandidateKind = "UNKNOWN"
)

// CandidateStage identifies the furthest stable pipeline stage reached by a
// candidate before its terminal disposition was assigned.
type CandidateStage string

const (
	CandidateStageDiscovery      CandidateStage = "DISCOVERY"
	CandidateStageGeneration     CandidateStage = "GENERATION"
	CandidateStageCollection     CandidateStage = "COLLECTION"
	CandidateStageEvaluation     CandidateStage = "EVALUATION"
	CandidateStageSelection      CandidateStage = "SELECTION"
	CandidateStageRecommendation CandidateStage = "RECOMMENDATION"
)

// CandidateDisposition distinguishes actionable and evaluated candidates from
// healthy no-opportunity cases, policy filtering, and evidence or capability failures.
type CandidateDisposition string

const (
	CandidateDispositionActionable             CandidateDisposition = "ACTIONABLE"
	CandidateDispositionEvaluatedNotActionable CandidateDisposition = "EVALUATED_NOT_ACTIONABLE"
	CandidateDispositionNoOpportunity          CandidateDisposition = "NO_OPPORTUNITY"
	CandidateDispositionFilteredByPolicy       CandidateDisposition = "FILTERED_BY_POLICY"
	CandidateDispositionInsufficientEvidence   CandidateDisposition = "INSUFFICIENT_EVIDENCE"
	CandidateDispositionUnsupported            CandidateDisposition = "UNSUPPORTED"
	CandidateDispositionInternalFailure        CandidateDisposition = "INTERNAL_FAILURE"
)

// CandidateReason identifies one terminal decision in the candidate pipeline.
// Code is stable and language-neutral; Message is display text.
type CandidateReason struct {
	Code          string               `json:"code"`
	Stage         string               `json:"stage"`
	Disposition   CandidateDisposition `json:"disposition"`
	Rule          string               `json:"rule,omitempty"`
	Database      string               `json:"database,omitempty"`
	Table         string               `json:"table,omitempty"`
	TableAlias    string               `json:"table_alias,omitempty"`
	QueryBlockID  int                  `json:"query_block_id,omitempty"`
	Clause        string               `json:"clause,omitempty"`
	Columns       []string             `json:"columns,omitempty"`
	SuggestionID  string               `json:"suggestion_id,omitempty"`
	ObservedValue string               `json:"observed_value,omitempty"`
	Threshold     string               `json:"threshold,omitempty"`
	ExistingIndex string               `json:"existing_index,omitempty"`
	Message       string               `json:"message,omitempty"`
	MessageRef    *MessageRef          `json:"message_ref,omitempty"`
	NextAction    string               `json:"next_action_code,omitempty"`
}

// CandidateCounts summarizes the candidate funnel for operational diagnosis.
type CandidateCounts struct {
	RelationsExamined     int `json:"relations_examined"`
	OpportunitiesFound    int `json:"opportunities_found"`
	CandidatesGenerated   int `json:"candidates_generated"`
	CandidatesSubmitted   int `json:"candidates_submitted"`
	CandidatesEvaluated   int `json:"candidates_evaluated"`
	CandidatesUsed        int `json:"candidates_used"`
	CandidatesSelected    int `json:"candidates_selected"`
	CandidatesRecommended int `json:"candidates_recommended"`
}

// CandidateSearchStrategy identifies how candidate designs were explored.
type CandidateSearchStrategy string

const (
	CandidateSearchNotStarted CandidateSearchStrategy = "NOT_STARTED"
	CandidateSearchExhaustive CandidateSearchStrategy = "EXHAUSTIVE"
	CandidateSearchGreedy     CandidateSearchStrategy = "GREEDY"
)

// CandidateSearchSummary describes how much of the bounded physical-design
// search was evaluated. Detailed per-design traces remain opt-in.
type CandidateSearchSummary struct {
	Strategy            CandidateSearchStrategy `json:"strategy"`
	CandidateLimit      int                     `json:"candidate_limit,omitempty"`
	DesignLimit         int                     `json:"design_limit,omitempty"`
	DesignsAttempted    int                     `json:"designs_attempted"`
	DesignsEvaluated    int                     `json:"designs_evaluated"`
	Truncated           bool                    `json:"truncated"`
	PlanSearchTruncated bool                    `json:"plan_search_truncated,omitempty"`
}

// CandidateEvaluationSummary is the compatibility view of a recorded design.
// Explicit independent, best-used, and selected scenarios own attribution;
// CoCandidateIDs prevents interpreting this view as an isolated index effect.
type CandidateEvaluationSummary struct {
	Scope                WhatIfScope `json:"scope"`
	DesignFingerprint    string      `json:"design_fingerprint,omitempty"`
	CoCandidateIDs       []string    `json:"co_candidate_ids,omitempty"`
	PlanDigest           string      `json:"plan_digest,omitempty"`
	TotalCost            float64     `json:"total_cost,omitempty"`
	CostRatio            float64     `json:"cost_ratio,omitempty"`
	CostReductionPercent float64     `json:"cost_reduction_percent,omitempty"`
	OutputRows           int64       `json:"output_rows,omitempty"`
	RowsExamined         int64       `json:"rows_examined,omitempty"`
}

// CandidateDecisionRecord exposes one candidate's complete progression from
// rule output through whole-query evaluation and recommendation policy.
type CandidateDecisionRecord struct {
	Sources               []CandidateSource  `json:"sources,omitempty"`
	IndependentEvaluation *CandidateScenario `json:"independent_evaluation,omitempty"`
	BestUsedEvaluation    *CandidateScenario `json:"best_used_evaluation,omitempty"`
	CandidateID           string             `json:"candidate_id"`
	SuggestionID          string             `json:"suggestion_id,omitempty"`
	IssueID               string             `json:"issue_id,omitempty"`
	Rule                  string             `json:"rule,omitempty"`
	Kind                  CandidateKind      `json:"kind"`
	Database              string             `json:"database,omitempty"`
	Table                 string             `json:"table,omitempty"`
	TableAlias            string             `json:"table_alias,omitempty"`
	QueryBlockID          int                `json:"query_block_id,omitempty"`
	Clause                string             `json:"clause,omitempty"`
	Columns               []string           `json:"columns,omitempty"`

	StageReached CandidateStage       `json:"stage_reached"`
	Disposition  CandidateDisposition `json:"disposition"`
	DecisionCode string               `json:"decision_code"`
	Submitted    bool                 `json:"submitted"`
	Evaluated    bool                 `json:"evaluated"`
	Valid        bool                 `json:"valid"`
	Used         bool                 `json:"used"`
	Selected     bool                 `json:"selected"`
	Recommended  bool                 `json:"recommended"`

	Index       *WhatIfCandidateIndex       `json:"index,omitempty"`
	HintChanges []ConstraintChangeTrace     `json:"hint_changes,omitempty"`
	Evidence    *IndexEvidence              `json:"evidence,omitempty"`
	Evaluation  *CandidateEvaluationSummary `json:"evaluation,omitempty"`
	Reason      string                      `json:"reason,omitempty"`
	ReasonRef   *MessageRef                 `json:"reason_ref,omitempty"`
	NextAction  string                      `json:"next_action_code,omitempty"`
}

// CandidateOutcome is the canonical evidence and decision record for the
// complete what-if candidate pipeline, including successful recommendations.
type CandidateOutcome struct {
	SelectedDesign     *CandidateScenario   `json:"selected_design,omitempty"`
	Decision           CandidateDecision    `json:"decision"`
	PrimaryDisposition CandidateDisposition `json:"primary_disposition"`
	SummaryCode        string               `json:"summary_code"`
	// RecommendationThresholdPercent uses (baseline/candidate-1)*100, the
	// efficiency-gain metric used by policy. It differs from cost reduction.
	RecommendationThresholdPercent float64                     `json:"recommendation_threshold_percent"`
	Counts                         CandidateCounts             `json:"counts"`
	Search                         CandidateSearchSummary      `json:"search"`
	Candidates                     []CandidateDecisionRecord   `json:"candidates"`
	Reasons                        []CandidateReason           `json:"reasons"`
	Relations                      []CandidateRelationEvidence `json:"relations"`
}

// CandidateRelationEvidence exposes the schema and statistics that informed
// candidate eligibility for one physical relation. It never includes table-row
// contents or sampled values.
type CandidateRelationEvidence struct {
	Database       string                   `json:"database,omitempty"`
	Table          string                   `json:"table"`
	TableStructure *TableStructure          `json:"table_structure,omitempty"`
	Statistics     CandidateTableStatistics `json:"statistics"`
	Columns        []IndexColumnEvidence    `json:"columns,omitempty"`
}

// CandidateTableStatistics summarizes the bounded metadata snapshot used by
// candidate generation and cost estimation.
type CandidateTableStatistics struct {
	Status       string  `json:"status"`
	Source       string  `json:"source"`
	Confidence   float64 `json:"confidence,omitempty"`
	Version      string  `json:"version,omitempty"`
	TableRows    int64   `json:"table_rows,omitempty"`
	TotalPages   int64   `json:"total_pages,omitempty"`
	RowsPerPage  int64   `json:"rows_per_page,omitempty"`
	SampledPages int     `json:"sampled_pages,omitempty"`
}

// WhatIfEvaluation is the canonical whole-query prediction for a hypothetical
// physical design. Callers must inspect Status before reading plan estimates.
// Baseline and Candidate always remain in the internal model space and must not
// be numerically compared with NativeExplainBaseline.QueryCost.
type WhatIfEvaluation struct {
	// appliedDesign preserves request-local overlay evidence independently of policy.
	appliedDesign   []recordedDesign
	opportunityUses map[string]bool

	// Status states whether evaluation completed and whether the selected
	// candidate improved on the baseline. For NOT_EVALUABLE_* values, Baseline,
	// Candidate, and Change contain zero values and must not be interpreted.
	Status WhatIfStatus `json:"status"`
	// Scope identifies the portion of the statement covered by the comparison.
	// It is always WHOLE_QUERY in the current implementation.
	Scope WhatIfScope `json:"scope"`
	// Confidence is a 0..1 model-quality indicator derived from statistics quality
	// and baseline alignment. It is not the probability that the query will be
	// faster and should be considered together with Warnings and Unsupported.
	Confidence float64 `json:"confidence,omitempty"`
	// Model identifies the single cost model and unit shared by Baseline and
	// Candidate. The two absolute costs are comparable only within this identity.
	Model CostModelIdentity `json:"model"`
	// Baseline is the internal planner's best legal plan under the current schema,
	// indexes, and SQL hint constraints. It is not the native MySQL EXPLAIN plan.
	Baseline ModelPlanEstimate `json:"baseline"`
	// Candidate is the best internal plan after applying the selected hypothetical
	// indexes and structured hint mutations. When no candidate is cheaper, the
	// baseline plan is retained here.
	Candidate ModelPlanEstimate `json:"candidate"`
	// Change contains relative predictions computed only from the internal
	// Baseline and Candidate estimates.
	Change PredictedChange `json:"change"`
	// Alignment reports structural agreement between the internal baseline and
	// native EXPLAIN. It never converts or calibrates either cost space.
	Alignment BaselineAlignment `json:"alignment"`
	// PlanChanged reports whether Baseline and Candidate have different plan
	// digests. It can be false even when candidate metadata was considered.
	PlanChanged bool `json:"plan_changed,omitempty"`
	// SelectedSuggestions contains stable suggestion IDs whose physical-design or
	// hint mutations were retained by whole-query search.
	SelectedSuggestions []string `json:"selected_suggestions,omitempty"`
	// RejectedSuggestions contains one stable, suggestion-scoped explanation for
	// every evaluated candidate that was not retained.
	RejectedSuggestions []WhatIfSuggestionRejection `json:"rejected_suggestions,omitempty"`
	// UsedSuggestedIndexes lists table-qualified hypothetical indexes actually
	// used by Candidate. It is evidence about the evaluated plan and does not by
	// itself mean that the index reached the recommendation threshold.
	UsedSuggestedIndexes []string `json:"used_suggested_indexes,omitempty"`
	// CandidateIndexes describes hypothetical indexes considered by the search,
	// including candidates that were evaluated but not used or recommended.
	CandidateIndexes []WhatIfCandidateIndex `json:"candidate_indexes,omitempty"`
	// CandidateOutcome is the canonical evidence and decision record for the
	// candidate pipeline. It is always present when WhatIf is present.
	CandidateOutcome *CandidateOutcome `json:"candidate_outcome"`
	// RecommendationThresholdPercent is the minimum (baseline/candidate-1)*100
	// efficiency gain required before candidates become actionable recommendations.
	RecommendationThresholdPercent float64 `json:"recommendation_threshold_percent,omitempty"`
	// ConstraintChanges records selected structured SQL hint removals. It is the
	// machine-readable counterpart of human-facing rewrite suggestions.
	ConstraintChanges []ConstraintChangeTrace `json:"constraint_changes,omitempty"`
	// BaselineConstraints and CandidateConstraints are deterministic fingerprints
	// of the SQL hint constraints that define each legal plan space. Callers
	// should compare them for equality rather than parse their contents.
	BaselineConstraints  string `json:"baseline_constraints,omitempty"`
	CandidateConstraints string `json:"candidate_constraints,omitempty"`
	// Warnings describes degraded statistics, baseline divergence, skipped
	// candidates, and other conditions that reduce confidence without necessarily
	// making the evaluation unusable. The strings follow the result language.
	// WarningRefs keeps the language-neutral templates so RenderResult can
	// refresh Warnings without re-running analysis.
	Warnings    []string      `json:"warnings,omitempty"`
	WarningRefs []*MessageRef `json:"warning_refs,omitempty"`
	// Unsupported identifies SQL or plan features the internal model could not
	// evaluate. Callers should treat a non-empty value as an explicit limitation.
	// UnsupportedRefs is the language-neutral counterpart of Unsupported.
	Unsupported     []string      `json:"unsupported,omitempty"`
	UnsupportedRefs []*MessageRef `json:"unsupported_refs,omitempty"`
	// Trace contains candidate-search, plan, statistics, validation, and cache
	// diagnostics. It is populated only when EnableOptimizationTrace is enabled.
	Trace *OptimizationTrace `json:"trace,omitempty"`
}

// TableStructure contains the exact server definition used as schema context.
// SHOW CREATE TABLE collection is best-effort and never exposes table rows.
type TableStructure struct {
	// snapshot is request-local evidence, captured without additional database reads.
	snapshot *analysis.TableSnapshot
	// existingIndexes preserves catalog key-part properties (method, direction,
	// prefix-only width, expressions) for request-local DDL qualification.
	existingIndexes []*db.VirtualIndex

	Database       string      `json:"database,omitempty"`
	Table          string      `json:"table"`
	CreateTableSQL string      `json:"create_table_sql,omitempty"`
	Status         string      `json:"status"`
	Diagnostic     *Diagnostic `json:"diagnostic,omitempty"`
}

func internalCostModelIdentity(ctx *AnalyzeContext) CostModelIdentity {
	identity := CostModelIdentity{Name: internalCostModelName, Unit: internalCostUnit, Version: cost.RecommendationModelVersion}
	if ctx != nil && ctx.DBCtx != nil && ctx.DBCtx.Version.BeforeMySQL57() {
		identity.Profile = cost.InternalCostProfileMySQL56
	}
	return identity
}

func buildNativeExplainBaseline(ctx *AnalyzeContext) *NativeExplainBaseline {
	if ctx == nil || ctx.PeekExplainJSON() == nil {
		return nil
	}

	baseline := &NativeExplainBaseline{Engine: "MYSQL"}
	var version *util.MySQLVersion
	if ctx.DBCtx != nil {
		version = &ctx.DBCtx.Version
	}
	explainJSON := ctx.PeekExplainJSON()
	if explainJSON.QueryBlock != nil && explainJSON.QueryBlock.CostInfo != nil {
		queryCost := explainJSON.QueryBlock.CostInfo.QueryCost
		baseline.QueryCost = &queryCost
	} else if version == nil || !version.BeforeMySQL57() {
		// MySQL 5.6 JSON EXPLAIN has no cost_info. Do not publish a missing
		// native cost, or an internal total, as query_cost 0.
		if ctx.NativeCost != nil && ctx.NativeCost.TotalCost > 0 {
			queryCost := ctx.NativeCost.TotalCost
			baseline.QueryCost = &queryCost
		}
	}
	if ctx.DBCtx != nil {
		version := ctx.DBCtx.Version
		if version.IsMariaDB() {
			baseline.Engine = "MARIADB"
		}
		if version.Major > 0 {
			baseline.EngineVersion = fmt.Sprintf("%d.%d.%d", version.Major, version.Minor, version.Patch)
		}
	}

	bindingsByAccess := make(map[*explain.ExplainTableAccess]explain.ExplainRelationBinding)
	if ctx.VTable != nil {
		for _, binding := range ctx.VTable.RelationBindings() {
			if binding.TableAccess != nil {
				bindingsByAccess[binding.TableAccess] = binding
			}
		}
	}
	for _, access := range explain.GetAllExplainTableAccesses(ctx.EnsureExplainJSON()) {
		if access == nil {
			continue
		}
		indexUsed := strings.TrimSpace(access.RawKey)
		if strings.EqualFold(indexUsed, "NULL") {
			indexUsed = ""
		}
		if indexUsed == "" && len(access.Keys) > 0 {
			indexUsed = access.Keys[0]
		}
		snapshot := NativeAccessSnapshot{
			Table:               access.TableName,
			AccessMethod:        access.AccessType,
			PossibleKeys:        append([]string(nil), access.PossibleKeys...),
			IndexUsed:           indexUsed,
			RowsExamined:        access.RowsExaminedPerScan,
			OutputRows:          access.RowsProducedPerJoin,
			Filtered:            access.Filtered,
			UsingFilesort:       access.UsingFilesort,
			UsingTemporaryTable: access.UsingTemporaryTable,
			BindingStatus:       "UNMAPPED",
		}
		if binding, ok := bindingsByAccess[access]; ok {
			snapshot.QueryBlockID = binding.QueryBlockID
			snapshot.PlanPath = binding.PlanPath
			snapshot.BindingStatus = string(binding.Status)
			if binding.Relation != nil {
				snapshot.Database = binding.Relation.DisplayDatabase
				snapshot.PhysicalTable = binding.Relation.DisplayTable
				if !strings.EqualFold(access.TableName, binding.Relation.DisplayTable) {
					snapshot.Alias = access.TableName
				}
			}
		}
		if access.CostInfo != nil {
			snapshot.ReadCost = access.CostInfo.ReadCost
			snapshot.EvalCost = access.CostInfo.EvalCost
			snapshot.PrefixCost = access.CostInfo.PrefixCost
		}
		baseline.Accesses = append(baseline.Accesses, snapshot)
	}
	return baseline
}

func modelPlanEstimateFromPlan(plan *cost.QueryPlanEstimate) ModelPlanEstimate {
	if plan == nil {
		return ModelPlanEstimate{}
	}
	estimate := ModelPlanEstimate{
		TotalCost:    plan.TotalCost,
		StartupCost:  plan.StartupCost,
		OutputRows:   plan.OutputRows,
		RowsExamined: plan.RowsExamined,
		PlanDigest:   plan.PlanDigest,
		CostLower:    plan.TotalCost,
		CostUpper:    plan.TotalCost,
	}
	recordModelPlanProperties(plan.Root, &estimate, 1)
	if !estimate.HasCostInterval {
		estimate.CostLower = 0
		estimate.CostUpper = 0
	}
	for _, access := range collectStructuredPlanAccesses(plan.Root) {
		indexUsed := ""
		if len(access.Indexes) > 0 {
			indexUsed = strings.Join(access.Indexes, ",")
		}
		estimate.Accesses = append(estimate.Accesses, ModelAccessSnapshot{
			Database:      access.Database,
			PhysicalTable: access.Table,
			Alias:         access.Alias,
			QueryBlockID:  access.QueryBlockID,
			PlanPath:      access.PlanPath,
			AccessMethod:  access.Method,
			IndexUsed:     indexUsed,
			RowsExamined:  access.Rows,
			indexNames:    append([]string(nil), access.Indexes...),
		})
	}
	if len(estimate.Accesses) == 1 {
		estimate.AccessMethod = estimate.Accesses[0].AccessMethod
		estimate.IndexUsed = estimate.Accesses[0].IndexUsed
	}
	if plan.Root != nil {
		estimate.RootOperator = string(plan.Root.Operator)
	}
	return estimate
}

func recordModelPlanProperties(root *cost.PlanNode, estimate *ModelPlanEstimate, executions float64) {
	if root == nil {
		return
	}
	switch root.Operator {
	case cost.PlanSort:
		estimate.NeedsSorting = true
	case cost.PlanLooseScan:
		estimate.LooseScanUsesRowMarginal = estimate.LooseScanUsesRowMarginal ||
			root.Details["lookup_estimate_basis"] == "suffix_row_marginal"
	case cost.PlanFirstMatch, cost.PlanCorrelatedSubquery:
		estimate.FirstMatchUsesUnconditionedFanout = estimate.FirstMatchUsesUnconditionedFanout ||
			root.Details["lookup_estimate_basis"] == "unconditioned_ref_fanout"
	case cost.PlanDuplicateWeedout, cost.PlanSubqueryMaterialize:
		lo, lok := root.Details["temp_cost_lower"].(float64)
		hi, hok := root.Details["temp_cost_upper"].(float64)
		if lok && hok && !math.IsNaN(lo) && !math.IsNaN(hi) && !math.IsInf(lo, 0) && !math.IsInf(hi, 0) && hi > lo {
			delta := (hi - lo) * executions
			estimate.CostLower = math.Max(0, estimate.CostLower-delta)
			estimate.HasCostInterval = true
		}
	case cost.PlanLimit:
		lo, lok := root.Details["probe_temp_cost_lower"].(float64)
		hi, hok := root.Details["probe_temp_cost_upper"].(float64)
		if lok && hok && !math.IsNaN(lo) && !math.IsNaN(hi) && !math.IsInf(lo, 0) && !math.IsInf(hi, 0) && hi > lo {
			delta := (hi - lo) * executions
			estimate.CostLower = math.Max(0, estimate.CostLower-delta)
			estimate.HasCostInterval = true
		}
	}
	if delta, ok := root.Details["competing_cost_lower_delta"].(float64); ok && !math.IsNaN(delta) && !math.IsInf(delta, 0) && delta > 0 {
		estimate.CostLower = math.Max(0, estimate.CostLower-delta*executions)
		estimate.HasCostInterval = true
	}
	for i, child := range root.Children {
		childExec := executions
		if i == 1 && (root.Operator == cost.PlanCorrelatedSubquery || root.Operator == cost.PlanFirstMatch) {
			if n, ok := globalDetailInt64(root.Details["executions"]); ok && n > 0 {
				childExec = executions * float64(n)
			}
		}
		recordModelPlanProperties(child, estimate, childExec)
	}
}

func (m ModelPlanEstimate) lowerBoundCost() float64 {
	if m.HasCostInterval && !math.IsNaN(m.CostLower) && m.CostLower >= 0 && m.CostLower <= m.TotalCost {
		return m.CostLower
	}
	return m.TotalCost
}

func (m ModelPlanEstimate) upperBoundCost() float64 {
	if m.HasCostInterval && !math.IsNaN(m.CostUpper) && m.CostUpper >= m.TotalCost {
		return m.CostUpper
	}
	return m.TotalCost
}

func predictedChange(baseline, candidate ModelPlanEstimate) PredictedChange {
	change := PredictedChange{}
	if baseline.TotalCost > 0 {
		change.CostRatio = candidate.TotalCost / baseline.TotalCost
		change.CostReductionPercent = (baseline.TotalCost - candidate.TotalCost) / baseline.TotalCost * 100
		if change.CostReductionPercent < 0 {
			change.CostReductionPercent = 0
		} else if change.CostReductionPercent > 100 {
			change.CostReductionPercent = 100
		}
	}
	if candidate.TotalCost > 0 {
		change.PredictedSpeedupRatio = baseline.TotalCost / candidate.TotalCost
	}
	if baseline.RowsExamined > 0 {
		change.RowsReducedPercent = float64(baseline.RowsExamined-candidate.RowsExamined) / float64(baseline.RowsExamined) * 100
		if change.RowsReducedPercent < 0 {
			change.RowsReducedPercent = 0
		} else if change.RowsReducedPercent > 100 {
			change.RowsReducedPercent = 100
		}
	}
	return change
}
