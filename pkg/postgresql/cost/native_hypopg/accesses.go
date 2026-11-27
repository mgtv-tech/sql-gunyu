package native_hypopg

import (
	"sort"
	"strconv"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
)

// observeCandidateAccesses uses only the virtual names returned by the current
// submissions. Each index node survives even if another node used the same design.
func observeCandidateAccesses(root *pgexplain.PlanNode, created map[string]pgoptimizer.IndexCandidate, ambiguous map[string]bool) (accesses []analysis.RecordedNativeAccess, indexes, suggestions []string) {
	accesses = make([]analysis.RecordedNativeAccess, 0, len(root.Children))
	used := make(map[string]bool, len(created))
	var walk func(*pgexplain.PlanNode, *pgexplain.PlanNode, string)
	walk = func(node, bitmapHeap *pgexplain.PlanNode, path string) {
		if node == nil {
			return
		}
		if node.Path != "" {
			path = node.Path
		}
		if node.ParentRelationship == "SubPlan" || node.ParentRelationship == "InitPlan" {
			bitmapHeap = nil
		}
		relation := node
		if node.NodeType == "Bitmap Index Scan" && node.Relation == "" && bitmapHeap != nil {
			relation = bitmapHeap
		}
		if node.Relation != "" || node.IndexName != "" {
			access := analysis.NativeAccess{
				PlanPath: path, NativeMethod: node.NodeType, IndexUsed: node.IndexName,
				RelationLabel: relation.Alias, Target: analysis.SQLTarget{PlanPath: path, BindingStatus: "UNRESOLVED"},
				BindingReason: "SOURCE_NOT_BOUND",
			}
			if relation.Relation != "" {
				access.PhysicalRelation = &analysis.RelationRef{Schema: relation.Schema, Relation: relation.Relation}
			}
			observation := analysis.RecordedNativeAccess{Access: access, RelationOID: relation.RelationOID}
			if node.IndexName != "" {
				observation.Access.IndexKind = "PHYSICAL"
				if relation.Schema == "" || relation.Relation == "" {
					observation.Access.IndexKind = "UNRESOLVED"
				}
				if candidate, ok := created[node.IndexName]; ok &&
					candidate.Design.Schema == relation.Schema && candidate.Design.Table == relation.Relation {
					if ambiguous[node.IndexName] {
						observation.Access.IndexKind = "UNRESOLVED"
					} else {
						observation.Access.IndexKind = "HYPOTHETICAL"
						observation.SuggestionID = candidate.Suggestion.ID
						if !used[node.IndexName] {
							indexes = append(indexes, candidate.Design.Name)
							suggestions = append(suggestions, candidate.Suggestion.ID)
							used[node.IndexName] = true
						}
					}
				}
			}
			accesses = append(accesses, observation)
		}
		switch node.NodeType {
		case "Bitmap Heap Scan", "Parallel Bitmap Heap Scan":
			bitmapHeap = node
		case "BitmapAnd", "BitmapOr":
			// The bitmap inputs still belong to the same heap scan.
		default:
			bitmapHeap = nil
		}
		for i, child := range node.Children {
			if child != nil {
				childPath := child.Path
				if childPath == "" {
					childPath = path + "/" + strconv.Itoa(i)
				}
				walk(child, bitmapHeap, childPath)
			}
		}
	}
	walk(root, nil, "0")
	sort.Strings(indexes)
	sort.Strings(suggestions)
	return accesses, indexes, suggestions
}
