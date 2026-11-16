package analysis

// NativeAccess records one native plan occurrence separately from model costs.
// Target contains only proven source binding. RelationLabel retains native
// display text even when that occurrence cannot be mapped to a SQL source.
type NativeAccess struct {
	ID            string    `json:"id"`
	PlanPath      string    `json:"plan_path"`
	RelationLabel string    `json:"relation_label"`
	Target        SQLTarget `json:"target"`
	BindingReason string    `json:"binding_reason,omitempty"`
	NativeMethod  string    `json:"native_method"`
	IndexUsed     string    `json:"index_used,omitempty"`
	// PhysicalRelation is the qualified relation reported by EXPLAIN independently of SQL binding.
	PhysicalRelation *RelationRef `json:"physical_relation,omitempty"`
	// IndexKind distinguishes physical and scenario-local hypothetical indexes.
	IndexKind string `json:"index_kind,omitempty"`
	// ActionID identifies the scenario action used at this node, if hypothetical.
	ActionID string `json:"action_id,omitempty"`
	// SetBranchQueryBlockID identifies the nearest enclosing SQL set-operation branch, when bound.
	SetBranchQueryBlockID string                          `json:"set_branch_query_block_id,omitempty"`
	StartupCost           *float64                        `json:"startup_cost,omitempty"`
	TotalCost             *float64                        `json:"total_cost,omitempty"`
	OutputRows            *float64                        `json:"output_rows,omitempty"`
	RowsExamined          *float64                        `json:"rows_examined,omitempty"`
	FieldAnalysis         map[string]ExplainFieldAnalysis `json:"field_analysis,omitempty"`
}

// RecordedNativeAccess carries native observations and their engine-side identity
// until SQL source binding and public report projection.
type RecordedNativeAccess struct {
	Access       NativeAccess
	RelationOID  uint32
	SuggestionID string
}
