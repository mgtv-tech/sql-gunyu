package analysis

// AssessmentReport retains business evidence with debug recording disabled.
type AssessmentReport struct {
	Coverage    CoverageReport     `json:"coverage"`
	NativePlan  *NativePlanReport  `json:"native_plan,omitempty"`
	Candidates  []CandidateReport  `json:"candidates"`
	Evaluations []EvaluationReport `json:"evaluations"`
	Evidence    []EvidenceRecord   `json:"evidence"`
	Limitations []Notice           `json:"limitations"`
	NextActions []NextAction       `json:"next_actions"`
}

// NextAction is a localizable diagnostic follow-up, not automatic execution.
type NextAction struct {
	Code    string  `json:"code"`
	Message Message `json:"message"`
}

// NativePlanReport is a native estimate, separate from internal model costs.
type NativePlanReport struct {
	Accesses        []NativeAccess       `json:"accesses,omitempty"`
	Source          string               `json:"source"`
	Engine          Engine               `json:"engine"`
	EngineVersion   string               `json:"engine_version,omitempty"`
	Provider        string               `json:"provider"`
	Unit            string               `json:"unit"`
	Summary         NativeExplainSummary `json:"summary"`
	StructureStatus string               `json:"structure_status"`
	Limitations     []Notice             `json:"limitations"`
}

// EvaluationReport describes one actually attempted optimization scenario.
type EvaluationReport struct {
	ID          string                 `json:"id"`
	Kind        string                 `json:"kind"`
	Status      string                 `json:"status"`
	Title       Message                `json:"title"`
	Scenario    EvaluationScenario     `json:"scenario"`
	Baseline    *EvaluationAlternative `json:"baseline,omitempty"`
	Candidate   *EvaluationAlternative `json:"candidate,omitempty"`
	Comparison  *EvaluationComparison  `json:"comparison,omitempty"`
	Decision    DecisionRecord         `json:"decision"`
	Limitations []Notice               `json:"limitations"`
}

// EvaluationScenario describes applied mutations, not independent member gains.
type EvaluationScenario struct {
	Scope                 CostScope        `json:"scope"`
	CandidateIDs          []string         `json:"candidate_ids"`
	ActionIDs             []string         `json:"action_ids"`
	Changes               []ScenarioChange `json:"changes"`
	SearchMode            string           `json:"search_mode"`
	IndependentEvaluation bool             `json:"independent_evaluation"`
	RewriteAttemptID      string           `json:"rewrite_attempt_id,omitempty"`
}

// ScenarioChange is one action actually applied to an isolated overlay.
type ScenarioChange struct {
	Kind     string `json:"kind"`
	ActionID string `json:"action_id"`
}

// EvaluationAlternative owns its plan and comparability evidence.
type EvaluationAlternative struct {
	Status      string            `json:"status"`
	Context     EvaluationContext `json:"context"`
	Plan        *EstimatedPlan    `json:"plan,omitempty"`
	UsedIndexes []string          `json:"used_indexes"`
	// UsedActionIDs links adopted hypothetical indexes to submitted scenario actions.
	UsedActionIDs []string `json:"used_action_ids,omitempty"`
	// NativeAccesses records the observed access nodes of this alternative.
	NativeAccesses []NativeAccess `json:"native_accesses,omitempty"`
	Limitations    []Notice       `json:"limitations"`
}

// EvaluationContext records each side's cost space and evidence identities.
type EvaluationContext struct {
	Provider                CostProvider      `json:"provider"`
	ModelIdentity           CostModelIdentity `json:"model_identity"`
	Scope                   CostScope         `json:"scope"`
	AnalysisIdentity        string            `json:"analysis_identity"`
	LogicalQueryFingerprint string            `json:"logical_query_fingerprint"`
	CatalogIdentity         string            `json:"catalog_identity"`
	StatisticsIdentity      string            `json:"statistics_identity"`
	ConstraintIdentity      string            `json:"constraint_identity,omitempty"`
}

// EvaluationComparison is derived from the engine's existing comparator.
type EvaluationComparison struct {
	Metrics         []MetricComparison `json:"metrics"`
	PlanChanges     []PlanChange       `json:"plan_changes"`
	Status          string             `json:"status"`
	Cost            *RelativeModelCost `json:"cost,omitempty"`
	PlanChanged     *bool              `json:"plan_changed"`
	NodeMatches     []NodeMatch        `json:"node_matches"`
	StructureStatus string             `json:"structure_status"`
	Summary         Message            `json:"summary"`
}

// RelativeModelCost is never a predicted wall-clock speedup.
type RelativeModelCost struct {
	ModelCostRatio            *float64           `json:"model_cost_ratio"`
	ModelCostReductionPercent *float64           `json:"model_cost_reduction_percent"`
	Interpretation            CostInterpretation `json:"interpretation"`
}

// NodeMatch declares the proven basis for a cross-plan node alignment.
type NodeMatch struct {
	BaselineID  string `json:"baseline_id"`
	CandidateID string `json:"candidate_id"`
	Basis       string `json:"basis"`
	Status      string `json:"status"`
}

// EstimatedPlan is a controlled projection of an actually estimated plan.
type EstimatedPlan struct {
	ID              string             `json:"id"`
	Fingerprint     string             `json:"fingerprint"`
	Origin          string             `json:"origin"`
	Summary         PlanSummary        `json:"summary"`
	Accesses        []EstimatedAccess  `json:"accesses"`
	StructureStatus string             `json:"structure_status"`
	Root            *EstimatedPlanNode `json:"root,omitempty"`
	Limitations     []Notice           `json:"limitations"`
}

// PlanSummary holds authoritative whole-plan model quantities.
type PlanSummary struct {
	TotalCost    float64     `json:"total_cost"`
	StartupCost  *float64    `json:"startup_cost"`
	OutputRows   *float64    `json:"output_rows"`
	RowsExamined *float64    `json:"rows_examined"`
	RootOperator string      `json:"root_operator"`
	Confidence   *Confidence `json:"confidence,omitempty"`
}

// EstimatedAccess preserves every recorded relation occurrence, not a first leaf.
type EstimatedAccess struct {
	ID           string    `json:"id"`
	Target       SQLTarget `json:"target"`
	Method       string    `json:"method"`
	UsedIndexes  []string  `json:"used_indexes"`
	OutputRows   *float64  `json:"output_rows"`
	RowsExamined *float64  `json:"rows_examined"`
	RowScope     string    `json:"row_scope"`
}

// EstimatedPlanNode is recorded at physical operator construction time.
type EstimatedPlanNode struct {
	ID            string               `json:"id"`
	Operator      string               `json:"operator"`
	Target        *SQLTarget           `json:"target,omitempty"`
	Estimates     NodeEstimates        `json:"estimates"`
	Access        *AccessProperties    `json:"access,omitempty"`
	Join          *JoinProperties      `json:"join,omitempty"`
	PredicateRefs []EvidenceRef        `json:"predicate_refs"`
	Inputs        []EstimatedPlanInput `json:"inputs"`
	Limitations   []Notice             `json:"limitations"`
}

// NodeEstimates explicitly distinguishes subtree costs and invocation scopes.
type NodeEstimates struct {
	TotalCost    *float64 `json:"total_cost"`
	StartupCost  *float64 `json:"startup_cost"`
	SelfCost     *float64 `json:"self_cost"`
	OutputRows   *float64 `json:"output_rows"`
	RowsExamined *float64 `json:"rows_examined"`
	Invocations  *float64 `json:"invocations"`
	CostScope    string   `json:"cost_scope"`
	RowScope     string   `json:"row_scope"`
}

// AccessProperties describes a model access, not native access_type.
type AccessProperties struct {
	Method      string   `json:"method"`
	UsedIndexes []string `json:"used_indexes"`
}

// JoinProperties distinguishes the actual modeled algorithm and logical join.
type JoinProperties struct {
	Type      string `json:"type"`
	Algorithm string `json:"algorithm"`
}

// EstimatedPlanInput assigns explicit roles to children.
type EstimatedPlanInput struct {
	Role string             `json:"role"`
	Node *EstimatedPlanNode `json:"node"`
}
