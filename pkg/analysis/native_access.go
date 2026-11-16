package analysis

// NativeAccess records one native plan occurrence separately from model costs.
// Target contains only proven source binding. RelationLabel retains native
// display text even when that occurrence cannot be mapped to a SQL source.
type NativeAccess struct {
	ID            string                          `json:"id"`
	PlanPath      string                          `json:"plan_path"`
	RelationLabel string                          `json:"relation_label"`
	Target        SQLTarget                       `json:"target"`
	BindingReason string                          `json:"binding_reason,omitempty"`
	NativeMethod  string                          `json:"native_method"`
	IndexUsed     string                          `json:"index_used,omitempty"`
	StartupCost   *float64                        `json:"startup_cost,omitempty"`
	TotalCost     *float64                        `json:"total_cost,omitempty"`
	OutputRows    *float64                        `json:"output_rows,omitempty"`
	RowsExamined  *float64                        `json:"rows_examined,omitempty"`
	FieldAnalysis map[string]ExplainFieldAnalysis `json:"field_analysis,omitempty"`
}
