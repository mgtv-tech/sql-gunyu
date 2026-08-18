// Package plan defines dialect-neutral SQL execution plan models.
package plan

import "strings"

// PlanNode is a normalized SQL execution plan node shared by SQL dialect
// adapters. It intentionally omits dialect-specific fields.
type PlanNode struct {
	NodeType    string      `json:"node_type,omitempty"`
	Relation    string      `json:"relation,omitempty"`
	Alias       string      `json:"alias,omitempty"`
	IndexName   string      `json:"index_name,omitempty"`
	StartupCost float64     `json:"startup_cost,omitempty"`
	TotalCost   float64     `json:"total_cost,omitempty"`
	PlanRows    int64       `json:"plan_rows,omitempty"`
	PlanWidth   int64       `json:"plan_width,omitempty"`
	Filter      string      `json:"filter,omitempty"`
	IndexCond   string      `json:"index_cond,omitempty"`
	JoinCond    string      `json:"join_cond,omitempty"`
	SortKeys    []string    `json:"sort_keys,omitempty"`
	GroupKeys   []string    `json:"group_keys,omitempty"`
	Children    []*PlanNode `json:"children,omitempty"`
	Raw         any         `json:"raw,omitempty"`
}

// Walk visits this node and all descendants in depth-first order.
func (n *PlanNode) Walk(fn func(*PlanNode)) {
	if n == nil || fn == nil {
		return
	}
	fn(n)
	for _, child := range n.Children {
		child.Walk(fn)
	}
}

// FindNodesByType returns nodes whose type matches one of nodeTypes,
// case-insensitively.
func (n *PlanNode) FindNodesByType(nodeTypes ...string) []*PlanNode {
	if n == nil || len(nodeTypes) == 0 {
		return nil
	}
	want := make(map[string]bool, len(nodeTypes))
	for _, nodeType := range nodeTypes {
		if nodeType != "" {
			want[strings.ToLower(nodeType)] = true
		}
	}
	if len(want) == 0 {
		return nil
	}

	var nodes []*PlanNode
	n.Walk(func(node *PlanNode) {
		if node != nil && want[strings.ToLower(node.NodeType)] {
			nodes = append(nodes, node)
		}
	})
	return nodes
}
