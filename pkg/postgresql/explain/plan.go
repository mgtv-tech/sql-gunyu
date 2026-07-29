// Package explain decodes and safely executes PostgreSQL JSON EXPLAIN. Its
// NativePlan is PostgreSQL-specific and is never used as a common planner IR.
package explain

import (
	"encoding/json"
)

// PlannerSetting is one setting reported diagnostically by EXPLAIN SETTINGS.
type PlannerSetting struct {
	Name  string
	Value string
}

// Condition retains one native plan predicate with its PostgreSQL label.
type Condition struct {
	Kind       string
	Expression string
}

// SortKey retains a native sort or presorted expression.
type SortKey struct {
	Expression string
	Presorted  bool
}

// NativePlan is the complete PostgreSQL decoder output.
type NativePlan struct {
	Version  string
	Settings []PlannerSetting
	Root     *PlanNode
	RawJSON  []byte
}

// PlanNode is one PostgreSQL-native plan node. Unknown nodes remain intact and
// are marked Known=false instead of being mapped to a familiar operator.
type PlanNode struct {
	Path               string
	NodeType           string
	ParentRelationship string
	JoinType           string
	Operation          string
	RelationOID        uint32
	Schema             string
	Relation           string
	Alias              string
	IndexName          string
	ScanDirection      string
	StartupCost        float64
	TotalCost          float64
	PlanRows           int64
	PlanWidth          int64
	ParallelAware      bool
	Known              bool
	Conditions         []Condition
	SortKeys           []SortKey
	Children           []*PlanNode
	NativeAttrs        map[string]json.RawMessage
}
