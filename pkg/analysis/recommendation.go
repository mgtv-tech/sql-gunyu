package analysis

// Recommendation is a self-contained approved proposal, not an execution grant.
type Recommendation struct {
	ID string `json:"id"`
	// Kind classifies the approved proposal. COMPOSITE combines more than one action kind.
	// One of: INDEX, REWRITE, OPERATIONAL, COMPOSITE.
	Kind         string                   `json:"kind"`
	Priority     RecommendationPriority   `json:"priority"`
	Title        Message                  `json:"title"`
	Summary      Message                  `json:"summary"`
	IssueIDs     []string                 `json:"issue_ids"`
	Targets      []SQLTarget              `json:"targets"`
	Actions      []RecommendedAction      `json:"actions"`
	Rationale    RecommendationRationale  `json:"rationale"`
	Benefit      RecommendationBenefit    `json:"benefit"`
	Tradeoffs    RecommendationTradeoffs  `json:"tradeoffs"`
	Validation   RecommendationValidation `json:"validation"`
	Verification []VerificationStep       `json:"verification"`
	Decision     RecommendationDecision   `json:"decision"`
	Relations    []RecommendationRelation `json:"relations"`
	Provenance   RecommendationProvenance `json:"provenance"`
	Limitations  []Notice                 `json:"limitations"`
}

// RecommendationPriority retains the engine score; rank is deterministic display order.
type RecommendationPriority struct {
	Score int `json:"score"`
	Rank  int `json:"rank"`
}

// RecommendedAction projects the candidate definition and an approved delivery form.
type RecommendedAction struct {
	ID string `json:"id"`
	// Kind selects the action shape projected from the candidate definition.
	// One of: INDEX, REWRITE, OPERATIONAL.
	Kind       string          `json:"kind"`
	Target     SQLTarget       `json:"target"`
	Definition ActionPayload   `json:"definition"`
	Execution  ActionExecution `json:"execution"`
	// Statement is review text, including a suggested CREATE INDEX when executable
	// SQL is not available. It is not an execution grant.
	Statement          *Message             `json:"statement,omitempty"`
	Preconditions      []ActionPrecondition `json:"preconditions"`
	DependsOnActionIDs []string             `json:"depends_on_action_ids"`
}

// ActionPayload is a controlled union with exactly one matching member.
type ActionPayload struct {
	Index       *IndexDefinition   `json:"index,omitempty"`
	Rewrite     *RewriteDefinition `json:"rewrite,omitempty"`
	Operational *Message           `json:"operational,omitempty"`
}

// ActionExecution describes availability only; Analyze never applies SQL.
type ActionExecution struct {
	// Availability describes whether Analyze can return SQL. Analyze never applies it.
	// One of: AVAILABLE, ADVISORY_ONLY, NOT_REQUESTED, UNAVAILABLE.
	Availability string `json:"availability"`
	SQL          string `json:"sql,omitempty"`
}

// ActionPrecondition is an outstanding review requirement, not a passed check.
type ActionPrecondition struct {
	Code    string  `json:"code"`
	Message Message `json:"message"`
}

// RecommendationRationale separates observed problems from conditional mechanisms.
type RecommendationRationale struct {
	Observations []RationaleClaim `json:"observations"`
	Mechanisms   []RationaleClaim `json:"mechanisms"`
}

// RationaleClaim qualifies the evidence space and strength of one statement.
type RationaleClaim struct {
	Code    string  `json:"code"`
	Message Message `json:"message"`
	// Basis identifies the evidence space of this statement.
	// One of: AST_BINDER, METADATA, NATIVE_PLANNER, INTERNAL_MODEL, RULE_EVIDENCE.
	Basis        string        `json:"basis"`
	EvidenceRefs []EvidenceRef `json:"evidence_refs"`
	// ClaimStrength separates an observed fact from an estimate or conditional mechanism.
	// One of: OBSERVED_FACT, ESTIMATE, CONDITIONAL_MECHANISM.
	ClaimStrength string `json:"claim_strength"`
}

// RecommendationBenefit is a read-only projection of authoritative comparisons.
type RecommendationBenefit struct {
	// Status states whether the benefit is quantitative, qualitative, or absent.
	// One of: QUANTIFIED, QUALITATIVE, UNAVAILABLE, NOT_APPLICABLE.
	Status      string              `json:"status"`
	Summary     Message             `json:"summary"`
	Assessments []BenefitAssessment `json:"assessments"`
	Limitations []Notice            `json:"limitations"`
}

// BenefitAssessment attributes a comparison only to its exact applied action set.
type BenefitAssessment struct {
	EvaluationID string `json:"evaluation_id"`
	// Basis identifies the cost space of the copied comparison.
	// One of: INTERNAL_MODEL, NATIVE_PLANNER.
	Basis     string       `json:"basis"`
	Scope     BenefitScope `json:"scope"`
	ActionIDs []string     `json:"action_ids"`
	// Attribution is exact for the applied action set, never an individual member gain.
	// One of: EXACT_ACTION_SET.
	Attribution string             `json:"attribution"`
	Metrics     []MetricComparison `json:"metrics"`
	PlanChanges []PlanChange       `json:"plan_changes"`
}

// BenefitScope identifies the full query or a proven local occurrence/node pair.
type BenefitScope struct {
	// Kind identifies the full query or a proven local occurrence or operator.
	// One of: WHOLE_QUERY, RELATION_ACCESS, OPERATOR.
	Kind            string     `json:"kind"`
	Target          *SQLTarget `json:"target,omitempty"`
	BaselineNodeID  string     `json:"baseline_node_id,omitempty"`
	CandidateNodeID string     `json:"candidate_node_id,omitempty"`
	MatchBasis      string     `json:"match_basis,omitempty"`
}

// MetricComparison preserves unknown quantities as null, and known zero as zero.
type MetricComparison struct {
	// Metric names the compared quantity. Unknown quantities stay null.
	// One of: MODEL_COST, NATIVE_PLANNER_COST, ESTIMATED_ROWS_EXAMINED.
	Metric string       `json:"metric"`
	Unit   string       `json:"unit"`
	Scope  BenefitScope `json:"scope"`
	// Status states whether the two sides can be compared in one cost space.
	// One of: COMPARABLE, UNAVAILABLE, NOT_COMPARABLE.
	Status           string   `json:"status"`
	Baseline         *float64 `json:"baseline"`
	Candidate        *float64 `json:"candidate"`
	AbsoluteChange   *float64 `json:"absolute_change"`
	ReductionPercent *float64 `json:"reduction_percent"`
	ReasonCode       string   `json:"reason_code,omitempty"`
}

// PlanChange records only a proven aligned access-method or index change.
type PlanChange struct {
	// Kind limits the recorded change to a proven access method or index set.
	// One of: ACCESS_METHOD, USED_INDEXES.
	Kind              string              `json:"kind"`
	TargetReferenceID string              `json:"target_reference_id"`
	AccessMethod      *AccessMethodChange `json:"access_method,omitempty"`
	UsedIndexes       *UsedIndexesChange  `json:"used_indexes,omitempty"`
}

// AccessMethodChange compares modeled access methods, not runtime behavior.
type AccessMethodChange struct {
	Before string `json:"before"`
	After  string `json:"after"`
}

// UsedIndexesChange compares recorded indexes without inferring covering.
type UsedIndexesChange struct {
	Before []string `json:"before"`
	After  []string `json:"after"`
}

// RecommendationTradeoffs declares assessed and unassessed implementation costs.
type RecommendationTradeoffs struct {
	// Status states how much of the implementation cost was assessed.
	// One of: ASSESSED, PARTIAL, NOT_ASSESSED, NOT_APPLICABLE.
	Status string         `json:"status"`
	Items  []TradeoffItem `json:"items"`
}

// TradeoffItem never interprets an absent estimate as no risk.
type TradeoffItem struct {
	// Kind classifies the implementation cost being described.
	// One of: STORAGE, WRITE_MAINTENANCE, DDL_OPERATION, WORKLOAD_IMPACT.
	Kind string `json:"kind"`
	// Assessment distinguishes an unquantified finding from a measured estimate.
	// One of: NOT_QUANTIFIED, QUALITATIVE, NOT_ASSESSED, QUANTIFIED.
	Assessment   string            `json:"assessment"`
	Message      Message           `json:"message"`
	Estimate     *TradeoffEstimate `json:"estimate"`
	EvidenceRefs []EvidenceRef     `json:"evidence_refs"`
}

// TradeoffEstimate carries a quantity with explicit units.
type TradeoffEstimate struct {
	Value float64 `json:"value"`
	Unit  string  `json:"unit"`
}

// RecommendationValidation records completed checks, separately from future work.
type RecommendationValidation struct {
	SemanticSafety  ValidationRecord `json:"semantic_safety"`
	ModelComparison ValidationRecord `json:"model_comparison"`
	PhysicalIndex   ValidationRecord `json:"physical_index"`
	Runtime         ValidationRecord `json:"runtime"`
}

// ValidationRecord identifies the actual basis of a check, including unperformed checks.
type ValidationRecord struct {
	// Status records the check that actually ran, including checks that were not performed.
	// One of: PASSED, FAILED, NOT_VALIDATED, NOT_APPLICABLE.
	Status       string        `json:"status"`
	Basis        string        `json:"basis,omitempty"`
	Message      Message       `json:"message"`
	EvidenceRefs []EvidenceRef `json:"evidence_refs"`
	EvaluationID string        `json:"evaluation_id,omitempty"`
}

// VerificationStep requests review or separately authorized validation.
type VerificationStep struct {
	ID string `json:"id"`
	// Phase places the step before application, during controlled validation, or after.
	// One of: BEFORE_APPLY, CONTROLLED_VALIDATION, AFTER_APPLY.
	Phase   string  `json:"phase"`
	Kind    string  `json:"kind"`
	Message Message `json:"message"`
	// ExecutionPolicy keeps the step manual or separately authorized. Analyze never runs it.
	// One of: MANUAL_REVIEW, EXPLICIT_AUTHORIZATION_REQUIRED.
	ExecutionPolicy string `json:"execution_policy"`
}

// RecommendationDecision records adoption, not candidate generation.
type RecommendationDecision struct {
	// Outcome records whether the proposal is adopted or only advisory.
	// One of: RECOMMEND, ADVISE.
	Outcome      string                      `json:"outcome"`
	Code         string                      `json:"code"`
	Message      Message                     `json:"message"`
	PolicyChecks []RecommendationPolicyCheck `json:"policy_checks"`
}

// RecommendationPolicyCheck copies the effective policy and actual compared value.
type RecommendationPolicyCheck struct {
	Code   string  `json:"code"`
	Metric string  `json:"metric"`
	Actual float64 `json:"actual"`
	// Operator is the comparison used against the recorded policy threshold.
	// One of: GREATER_THAN_OR_EQUAL.
	Operator  string  `json:"operator"`
	Threshold float64 `json:"threshold"`
	// Result is the recorded policy comparison outcome.
	// One of: PASSED, FAILED.
	Result       string `json:"result"`
	EvaluationID string `json:"evaluation_id"`
}

// RecommendationRelation declares recorded alternatives, dependencies or conflicts.
type RecommendationRelation struct {
	// Kind declares a recorded alternative, dependency, or conflict.
	// One of: ALTERNATIVE_TO, REQUIRES, CONFLICTS_WITH.
	Kind             string        `json:"kind"`
	RecommendationID string        `json:"recommendation_id"`
	Message          Message       `json:"message"`
	EvidenceRefs     []EvidenceRef `json:"evidence_refs"`
}

// RecommendationProvenance closes the candidate, evaluation and rule reference chain.
type RecommendationProvenance struct {
	CandidateIDs  []string `json:"candidate_ids"`
	EvaluationIDs []string `json:"evaluation_ids"`
	RuleCodes     []string `json:"rule_codes"`
}
