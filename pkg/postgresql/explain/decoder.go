package explain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

type explainDocument struct {
	Plan     json.RawMessage            `json:"Plan"`
	Settings map[string]json.RawMessage `json:"Settings"`
}

// Decode decodes PostgreSQL 16/17 EXPLAIN FORMAT JSON without assuming that
// every extension or future plan node is known.
func Decode(raw []byte, serverVersion string) (*NativePlan, error) {
	var documents []explainDocument
	if err := json.Unmarshal(raw, &documents); err != nil {
		return nil, fmt.Errorf("decode PostgreSQL EXPLAIN document: %w", err)
	}
	if len(documents) != 1 || len(documents[0].Plan) == 0 {
		return nil, fmt.Errorf("decode PostgreSQL EXPLAIN document: expected one plan, got %d", len(documents))
	}
	root, err := decodeNode(documents[0].Plan, "0")
	if err != nil {
		return nil, err
	}
	settings := make([]PlannerSetting, 0, len(documents[0].Settings))
	for name, encoded := range documents[0].Settings {
		settings = append(settings, PlannerSetting{Name: name, Value: rawScalar(encoded)})
	}
	sort.Slice(settings, func(i, j int) bool { return settings[i].Name < settings[j].Name })
	return &NativePlan{
		Version: serverVersion, Settings: settings, Root: root, RawJSON: append([]byte(nil), raw...),
	}, nil
}

func decodeNode(raw json.RawMessage, path string) (*PlanNode, error) {
	attributes := make(map[string]json.RawMessage)
	if err := json.Unmarshal(raw, &attributes); err != nil {
		return nil, fmt.Errorf("decode PostgreSQL plan node %s: %w", path, err)
	}
	node := &PlanNode{Path: path, NativeAttrs: make(map[string]json.RawMessage, len(attributes))}
	if err := decodeString(attributes, "Node Type", &node.NodeType, true); err != nil {
		return nil, nodeError(path, err)
	}
	stringsToDecode := []struct {
		key    string
		target *string
	}{
		{key: "Parent Relationship", target: &node.ParentRelationship},
		{key: "Join Type", target: &node.JoinType},
		{key: "Operation", target: &node.Operation},
		{key: "Schema", target: &node.Schema},
		{key: "Relation Name", target: &node.Relation},
		{key: "Alias", target: &node.Alias},
		{key: "Index Name", target: &node.IndexName},
		{key: "Scan Direction", target: &node.ScanDirection},
	}
	for _, item := range stringsToDecode {
		if err := decodeString(attributes, item.key, item.target, false); err != nil {
			return nil, nodeError(path, err)
		}
	}
	if err := decodeNumber(attributes, "Startup Cost", &node.StartupCost); err != nil {
		return nil, nodeError(path, err)
	}
	if err := decodeNumber(attributes, "Total Cost", &node.TotalCost); err != nil {
		return nil, nodeError(path, err)
	}
	if err := decodeInteger(attributes, "Plan Rows", &node.PlanRows); err != nil {
		return nil, nodeError(path, err)
	}
	if err := decodeInteger(attributes, "Plan Width", &node.PlanWidth); err != nil {
		return nil, nodeError(path, err)
	}
	if err := decodeUint32(attributes, "Relation Oid", &node.RelationOID); err != nil {
		return nil, nodeError(path, err)
	}
	if encoded, ok := attributes["Parallel Aware"]; ok {
		if err := json.Unmarshal(encoded, &node.ParallelAware); err != nil {
			return nil, nodeError(path, fmt.Errorf("Parallel Aware: %w", err))
		}
	}
	if node.StartupCost < 0 || node.TotalCost < 0 || math.IsNaN(node.StartupCost) || math.IsNaN(node.TotalCost) || math.IsInf(node.StartupCost, 0) || math.IsInf(node.TotalCost, 0) {
		return nil, nodeError(path, fmt.Errorf("invalid negative or non-finite cost"))
	}
	if node.PlanRows < 0 || node.PlanWidth < 0 {
		return nil, nodeError(path, fmt.Errorf("negative plan rows or width"))
	}
	node.Known = knownNodeTypes[node.NodeType]

	conditionKeys := []string{"Index Cond", "Recheck Cond", "Filter", "Join Filter", "Hash Cond", "Merge Cond", "TID Cond"}
	for _, key := range conditionKeys {
		var expression string
		if err := decodeString(attributes, key, &expression, false); err != nil {
			return nil, nodeError(path, err)
		}
		if expression != "" {
			node.Conditions = append(node.Conditions, Condition{Kind: key, Expression: expression})
		}
	}
	if err := decodeSortKeys(attributes, "Sort Key", false, &node.SortKeys); err != nil {
		return nil, nodeError(path, err)
	}
	if err := decodeSortKeys(attributes, "Presorted Key", true, &node.SortKeys); err != nil {
		return nil, nodeError(path, err)
	}
	if encoded, ok := attributes["Plans"]; ok {
		var children []json.RawMessage
		if err := json.Unmarshal(encoded, &children); err != nil {
			return nil, nodeError(path, fmt.Errorf("Plans: %w", err))
		}
		for i, child := range children {
			decoded, err := decodeNode(child, path+"/"+strconv.Itoa(i))
			if err != nil {
				return nil, err
			}
			node.Children = append(node.Children, decoded)
		}
	}
	for key, value := range attributes {
		if key == "Plans" {
			continue
		}
		node.NativeAttrs[key] = append(json.RawMessage(nil), value...)
	}
	return node, nil
}

func nodeError(path string, err error) error {
	return fmt.Errorf("decode PostgreSQL plan node %s: %w", path, err)
}

func decodeString(attributes map[string]json.RawMessage, key string, target *string, required bool) error {
	encoded, ok := attributes[key]
	if !ok {
		if required {
			return fmt.Errorf("missing %s", key)
		}
		return nil
	}
	if bytes.Equal(bytes.TrimSpace(encoded), []byte("null")) {
		return fmt.Errorf("%s: null is not a string", key)
	}
	if err := json.Unmarshal(encoded, target); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	if required && *target == "" {
		return fmt.Errorf("%s: empty required string", key)
	}
	return nil
}

func decodeNumber(attributes map[string]json.RawMessage, key string, target *float64) error {
	encoded, ok := attributes[key]
	if !ok {
		return nil
	}
	if bytes.Equal(bytes.TrimSpace(encoded), []byte("null")) {
		return fmt.Errorf("%s: null is not a number", key)
	}
	if err := json.Unmarshal(encoded, target); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	return nil
}

func decodeInteger(attributes map[string]json.RawMessage, key string, target *int64) error {
	encoded, ok := attributes[key]
	if !ok {
		return nil
	}
	if bytes.Equal(bytes.TrimSpace(encoded), []byte("null")) {
		return fmt.Errorf("%s: null is not an integer", key)
	}
	if err := json.Unmarshal(encoded, target); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	return nil
}

func decodeUint32(attributes map[string]json.RawMessage, key string, target *uint32) error {
	encoded, ok := attributes[key]
	if !ok {
		return nil
	}
	if bytes.Equal(bytes.TrimSpace(encoded), []byte("null")) {
		return fmt.Errorf("%s: null is not an OID", key)
	}
	if err := json.Unmarshal(encoded, target); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	return nil
}

func decodeSortKeys(attributes map[string]json.RawMessage, key string, presorted bool, target *[]SortKey) error {
	encoded, ok := attributes[key]
	if !ok {
		return nil
	}
	var keys []string
	if err := json.Unmarshal(encoded, &keys); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	for _, expression := range keys {
		*target = append(*target, SortKey{Expression: expression, Presorted: presorted})
	}
	return nil
}

func rawScalar(encoded json.RawMessage) string {
	var text string
	if json.Unmarshal(encoded, &text) == nil {
		return text
	}
	return string(encoded)
}

// Summarize projects a PostgreSQL NativePlan into the public display DTO. It
// does not feed rules or cost evaluation.
func Summarize(plan *NativePlan) *analysis.NativeExplainSummary {
	if plan == nil || plan.Root == nil {
		return nil
	}
	totalCost := plan.Root.TotalCost
	summary := &analysis.NativeExplainSummary{
		Engine: analysis.EnginePostgreSQL, EngineVersion: plan.Version,
		TotalCost: &totalCost, RootNodeType: plan.Root.NodeType, EstimatedRows: plan.Root.PlanRows,
	}
	walkPlan(plan.Root, func(node *PlanNode) {
		if node.Relation != "" {
			summary.Relations = append(summary.Relations, analysis.NativeRelationAccess{
				Schema: node.Schema, Relation: node.Relation, Alias: node.Alias,
				NativeMethod: node.NodeType, IndexUsed: node.IndexName, EstimatedRows: node.PlanRows,
			})
		}
		if !node.Known {
			summary.Limitations = append(summary.Limitations, analysis.Diagnostic{
				Code: analysis.DiagnosticUnknownPlanNode, Stage: analysis.StageExplain,
				Feature: node.NodeType, Message: "Unknown PostgreSQL plan node retained without semantic inference.",
			})
		}
	})
	sort.SliceStable(summary.Relations, func(i, j int) bool {
		left, right := summary.Relations[i], summary.Relations[j]
		leftKey := left.Schema + "\x00" + left.Relation + "\x00" + left.Alias + "\x00" + left.NativeMethod
		rightKey := right.Schema + "\x00" + right.Relation + "\x00" + right.Alias + "\x00" + right.NativeMethod
		return leftKey < rightKey
	})
	sort.SliceStable(summary.Limitations, func(i, j int) bool {
		return summary.Limitations[i].Feature < summary.Limitations[j].Feature
	})
	return summary
}

func walkPlan(node *PlanNode, visit func(*PlanNode)) {
	if node == nil {
		return
	}
	visit(node)
	for _, child := range node.Children {
		walkPlan(child, visit)
	}
}

var knownNodeTypes = map[string]bool{
	"Append": true, "Merge Append": true, "Recursive Union": true,
	"BitmapAnd": true, "BitmapOr": true,
	"Seq Scan": true, "Sample Scan": true, "Gather": true, "Gather Merge": true,
	"Index Scan": true, "Index Only Scan": true, "Bitmap Index Scan": true,
	"Bitmap Heap Scan": true, "Tid Scan": true, "Tid Range Scan": true,
	"Subquery Scan": true, "Function Scan": true, "Table Function Scan": true,
	"Values Scan": true, "CTE Scan": true, "Named Tuplestore Scan": true,
	"WorkTable Scan": true, "Foreign Scan": true, "Custom Scan": true,
	"Materialize": true, "Memoize": true, "Sort": true, "Incremental Sort": true,
	"Group": true, "Aggregate": true, "WindowAgg": true, "Unique": true,
	"SetOp": true, "LockRows": true, "Limit": true, "Hash": true,
	"Nested Loop": true, "Merge Join": true, "Hash Join": true,
	"ModifyTable": true, "Result": true, "ProjectSet": true,
	"Parallel Seq Scan": true, "Parallel Index Scan": true,
	"Parallel Index Only Scan": true, "Parallel Bitmap Heap Scan": true,
}
