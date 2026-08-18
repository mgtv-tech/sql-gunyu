package explain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	sqlplan "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/plan"
	"gorm.io/gorm"
)

const explainPrefix = "EXPLAIN (FORMAT JSON, COSTS TRUE, ANALYZE FALSE)"

var (
	// ErrNilDB is returned when PostgreSQL EXPLAIN needs a database connection.
	ErrNilDB = errors.New("nil postgresql gorm db")
	// ErrEmptySQL is returned for an empty SQL statement.
	ErrEmptySQL = errors.New("empty postgresql sql")
)

// Result is the PostgreSQL EXPLAIN result model.
type Result struct {
	SQL            string            `json:"sql,omitempty"`
	Statements     []*Statement      `json:"statements,omitempty"`
	Plan           *PlanNode         `json:"plan,omitempty"`
	NormalizedPlan *sqlplan.PlanNode `json:"normalized_plan,omitempty"`
	RawJSON        json.RawMessage   `json:"raw_json,omitempty"`
}

// Statement is one top-level PostgreSQL EXPLAIN JSON document.
type Statement struct {
	Plan          *PlanNode      `json:"plan,omitempty"`
	PlanningTime  float64        `json:"planning_time,omitempty"`
	ExecutionTime float64        `json:"execution_time,omitempty"`
	Raw           map[string]any `json:"raw,omitempty"`
}

// PlanNode is a PostgreSQL execution plan node.
type PlanNode struct {
	NodeType     string         `json:"node_type,omitempty"`
	JoinType     string         `json:"join_type,omitempty"`
	RelationName string         `json:"relation_name,omitempty"`
	Alias        string         `json:"alias,omitempty"`
	IndexName    string         `json:"index_name,omitempty"`
	StartupCost  float64        `json:"startup_cost,omitempty"`
	TotalCost    float64        `json:"total_cost,omitempty"`
	PlanRows     int64          `json:"plan_rows,omitempty"`
	PlanWidth    int64          `json:"plan_width,omitempty"`
	Filter       string         `json:"filter,omitempty"`
	IndexCond    string         `json:"index_cond,omitempty"`
	HashCond     string         `json:"hash_cond,omitempty"`
	MergeCond    string         `json:"merge_cond,omitempty"`
	JoinFilter   string         `json:"join_filter,omitempty"`
	SortKey      []string       `json:"sort_key,omitempty"`
	GroupKey     []string       `json:"group_key,omitempty"`
	Plans        []*PlanNode    `json:"plans,omitempty"`
	Raw          map[string]any `json:"raw,omitempty"`
}

// BuildExplainSQL builds the PostgreSQL EXPLAIN statement used by Phase 7.
func BuildExplainSQL(input string) (string, error) {
	sqlText := strings.TrimSpace(input)
	if sqlText == "" {
		return "", ErrEmptySQL
	}
	sqlText = strings.TrimRight(sqlText, " \t\r\n;")
	if sqlText == "" {
		return "", ErrEmptySQL
	}
	return explainPrefix + " " + sqlText, nil
}

// Explain runs PostgreSQL EXPLAIN FORMAT JSON and parses the returned plan.
func Explain(ctx context.Context, conn *gorm.DB, input string) (*Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if conn == nil {
		return nil, ErrNilDB
	}

	explainSQL, err := BuildExplainSQL(input)
	if err != nil {
		return nil, err
	}

	raw, err := queryExplainJSON(ctx, conn, explainSQL)
	if err != nil {
		return nil, err
	}

	result, err := Parse(input, raw)
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Parse parses PostgreSQL EXPLAIN FORMAT JSON output.
func Parse(input string, raw json.RawMessage) (*Result, error) {
	if len(raw) == 0 {
		return nil, errors.New("empty postgresql explain json")
	}

	var docs []map[string]any
	if err := json.Unmarshal(raw, &docs); err != nil {
		return nil, fmt.Errorf("parse postgresql explain json: %w", err)
	}
	if len(docs) == 0 {
		return nil, errors.New("postgresql explain json contains no plan")
	}

	result := &Result{
		SQL:        input,
		Statements: make([]*Statement, 0, len(docs)),
		RawJSON:    append(json.RawMessage(nil), raw...),
	}
	for _, doc := range docs {
		stmt := &Statement{
			PlanningTime:  floatValue(doc["Planning Time"]),
			ExecutionTime: floatValue(doc["Execution Time"]),
			Raw:           doc,
		}
		if planMap, ok := doc["Plan"].(map[string]any); ok {
			stmt.Plan = parsePlanNode(planMap)
		}
		result.Statements = append(result.Statements, stmt)
	}
	if len(result.Statements) > 0 && result.Statements[0] != nil {
		result.Plan = result.Statements[0].Plan
	}
	if result.Plan != nil {
		result.NormalizedPlan = result.Plan.Normalize()
	}
	return result, nil
}

// Walk visits every plan node in every statement.
func (r *Result) Walk(fn func(*PlanNode)) {
	if r == nil || fn == nil {
		return
	}
	for _, stmt := range r.Statements {
		if stmt != nil {
			stmt.Plan.Walk(fn)
		}
	}
}

// FindNodesByType returns PostgreSQL plan nodes matching one of nodeTypes.
func (r *Result) FindNodesByType(nodeTypes ...string) []*PlanNode {
	if r == nil || len(nodeTypes) == 0 {
		return nil
	}
	var nodes []*PlanNode
	r.Walk(func(node *PlanNode) {
		if node != nil && nodeTypeMatches(node.NodeType, nodeTypes...) {
			nodes = append(nodes, node)
		}
	})
	return nodes
}

// JoinNodes returns PostgreSQL join plan nodes.
func (r *Result) JoinNodes() []*PlanNode {
	if r == nil {
		return nil
	}
	var nodes []*PlanNode
	r.Walk(func(node *PlanNode) {
		if node != nil && node.IsJoin() {
			nodes = append(nodes, node)
		}
	})
	return nodes
}

// Walk visits this node and all descendants in depth-first order.
func (n *PlanNode) Walk(fn func(*PlanNode)) {
	if n == nil || fn == nil {
		return
	}
	fn(n)
	for _, child := range n.Plans {
		child.Walk(fn)
	}
}

// FindNodesByType returns descendants matching one of nodeTypes.
func (n *PlanNode) FindNodesByType(nodeTypes ...string) []*PlanNode {
	if n == nil || len(nodeTypes) == 0 {
		return nil
	}
	var nodes []*PlanNode
	n.Walk(func(node *PlanNode) {
		if node != nil && nodeTypeMatches(node.NodeType, nodeTypes...) {
			nodes = append(nodes, node)
		}
	})
	return nodes
}

// IsJoin reports whether the node is a PostgreSQL join node.
func (n *PlanNode) IsJoin() bool {
	if n == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(n.NodeType)) {
	case "nested loop", "hash join", "merge join":
		return true
	default:
		return strings.Contains(strings.ToLower(n.NodeType), " join")
	}
}

// Normalize converts a PostgreSQL plan node to the SQL-domain plan model.
func (n *PlanNode) Normalize() *sqlplan.PlanNode {
	if n == nil {
		return nil
	}
	normalized := &sqlplan.PlanNode{
		NodeType:    n.NodeType,
		Relation:    n.RelationName,
		Alias:       n.Alias,
		IndexName:   n.IndexName,
		StartupCost: n.StartupCost,
		TotalCost:   n.TotalCost,
		PlanRows:    n.PlanRows,
		PlanWidth:   n.PlanWidth,
		Filter:      n.Filter,
		IndexCond:   n.IndexCond,
		JoinCond:    firstNonEmpty(n.HashCond, n.MergeCond, n.JoinFilter),
		SortKeys:    append([]string(nil), n.SortKey...),
		GroupKeys:   append([]string(nil), n.GroupKey...),
		Raw:         n.Raw,
	}
	for _, child := range n.Plans {
		if normalizedChild := child.Normalize(); normalizedChild != nil {
			normalized.Children = append(normalized.Children, normalizedChild)
		}
	}
	return normalized
}

func queryExplainJSON(ctx context.Context, conn *gorm.DB, explainSQL string) (json.RawMessage, error) {
	rows, err := conn.WithContext(ctx).Raw(explainSQL).Rows()
	if err != nil {
		return nil, fmt.Errorf("run postgresql explain: %w", err)
	}
	defer rows.Close()

	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read postgresql explain rows: %w", err)
		}
		return nil, errors.New("postgresql explain returned no rows")
	}

	var value any
	if err := rows.Scan(&value); err != nil {
		return nil, fmt.Errorf("scan postgresql explain json: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read postgresql explain rows: %w", err)
	}
	raw, err := explainJSONBytes(value)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func parsePlanNode(raw map[string]any) *PlanNode {
	if raw == nil {
		return nil
	}
	node := &PlanNode{
		NodeType:     stringValue(raw["Node Type"]),
		JoinType:     stringValue(raw["Join Type"]),
		RelationName: stringValue(raw["Relation Name"]),
		Alias:        stringValue(raw["Alias"]),
		IndexName:    stringValue(raw["Index Name"]),
		StartupCost:  floatValue(raw["Startup Cost"]),
		TotalCost:    floatValue(raw["Total Cost"]),
		PlanRows:     int64Value(raw["Plan Rows"]),
		PlanWidth:    int64Value(raw["Plan Width"]),
		Filter:       stringValue(raw["Filter"]),
		IndexCond:    stringValue(raw["Index Cond"]),
		HashCond:     stringValue(raw["Hash Cond"]),
		MergeCond:    stringValue(raw["Merge Cond"]),
		JoinFilter:   stringValue(raw["Join Filter"]),
		SortKey:      stringSliceValue(raw["Sort Key"]),
		GroupKey:     stringSliceValue(raw["Group Key"]),
		Raw:          raw,
	}
	for _, childRaw := range mapSliceValue(raw["Plans"]) {
		if child := parsePlanNode(childRaw); child != nil {
			node.Plans = append(node.Plans, child)
		}
	}
	return node
}

func nodeTypeMatches(got string, wants ...string) bool {
	got = strings.ToLower(strings.TrimSpace(got))
	for _, want := range wants {
		if got == strings.ToLower(strings.TrimSpace(want)) {
			return true
		}
	}
	return false
}

func stringValue(v any) string {
	switch typed := v.(type) {
	case string:
		return typed
	default:
		return ""
	}
}

func floatValue(v any) float64 {
	switch typed := v.(type) {
	case float64:
		return typed
	case float32:
		return float64(typed)
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	case json.Number:
		f, _ := typed.Float64()
		return f
	default:
		return 0
	}
}

func int64Value(v any) int64 {
	switch typed := v.(type) {
	case float64:
		return int64(typed)
	case float32:
		return int64(typed)
	case int:
		return int64(typed)
	case int64:
		return typed
	case json.Number:
		i, _ := typed.Int64()
		return i
	default:
		return 0
	}
}

func stringSliceValue(v any) []string {
	values, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if s := stringValue(value); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func mapSliceValue(v any) []map[string]any {
	values, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(values))
	for _, value := range values {
		if m, ok := value.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func explainJSONBytes(value any) (json.RawMessage, error) {
	switch typed := value.(type) {
	case []byte:
		return append(json.RawMessage(nil), typed...), nil
	case string:
		return json.RawMessage(typed), nil
	case nil:
		return nil, errors.New("postgresql explain returned null json")
	default:
		return nil, fmt.Errorf("unsupported postgresql explain json type %T", value)
	}
}
