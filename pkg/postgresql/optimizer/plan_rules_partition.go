package optimizer

import (
	"math"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

type partitionPruningIneffectiveRule struct {
	minimumPartitions int
	minimumFraction   float64
}

func (partitionPruningIneffectiveRule) Name() string              { return "PG.PARTITION_PRUNING_INEFFECTIVE" }
func (partitionPruningIneffectiveRule) SubRules() []string        { return nil }
func (partitionPruningIneffectiveRule) Requirements() Requirement { return RequiresBoth }
func (rule partitionPruningIneffectiveRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Plan == nil || rule.minimumPartitions < 2 || math.IsNaN(rule.minimumFraction) || rule.minimumFraction <= 0 || rule.minimumFraction > 1 {
		return nil
	}
	var inventories []struct {
		relation *pgdb.Relation
		leaves   map[uint32]pgdb.Partition
	}
	for _, relation := range ctx.Relations {
		leaves := partitionLeafOIDs(relation)
		if len(leaves) >= rule.minimumPartitions {
			inventories = append(inventories, struct {
				relation *pgdb.Relation
				leaves   map[uint32]pgdb.Partition
			}{relation, leaves})
		}
	}
	var issues []*analysis.Issue
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		if node.NodeType != "Append" && node.NodeType != "Merge Append" {
			return
		}
		for _, inventory := range inventories {
			relation, leaves := inventory.relation, inventory.leaves
			scanned, valid := scannedPartitionLeaves(node, leaves)
			if !valid || scanned == 0 || float64(scanned)/float64(len(leaves)) < rule.minimumFraction {
				continue
			}
			if precisePartitionKeyNotFilteredMatch(ctx, relation, node) {
				continue
			}
			issues = append(issues, describe(&analysis.Issue{
				Rule: rule.Name(), Source: analysis.IssueSourceCombined,
				Category: "PERFORMANCE", Type: "PARTITION_PRUNING_INEFFECTIVE",
				Severity: analysis.SeverityWarning, Clause: "PLAN", Schema: relation.Schema, Table: relation.Name,
			}, ctx.Catalog, ctx.Language, partitionPruningIneffectiveDescriptionMessage, map[string]any{"Scanned": scanned, "Total": len(leaves)}))
		}
	})
	return issues
}

func partitionLeafOIDs(relation *pgdb.Relation) map[uint32]pgdb.Partition {
	if relation == nil || relation.OID == 0 || relation.Kind != "p" {
		return nil
	}
	inventory := make(map[uint32]pgdb.Partition, len(relation.PartitionInventory))
	children := make(map[uint32][]uint32)
	for _, partition := range relation.PartitionInventory {
		if partition.RelationOID == 0 {
			return nil
		}
		if previous, exists := inventory[partition.RelationOID]; exists {
			if previous != partition {
				return nil
			}
			continue
		}
		inventory[partition.RelationOID] = partition
		children[partition.ParentOID] = append(children[partition.ParentOID], partition.RelationOID)
	}
	// Follow only this declarative parent's descendants. Ordinary inheritance
	// and disconnected catalog entries do not prove a partition leaf inventory.
	leaves := make(map[uint32]pgdb.Partition)
	seen := map[uint32]bool{relation.OID: true}
	queue := append([]uint32(nil), children[relation.OID]...)
	for len(queue) > 0 {
		oid := queue[0]
		queue = queue[1:]
		if seen[oid] {
			return nil
		}
		seen[oid] = true
		if len(children[oid]) == 0 {
			if inventory[oid].Strategy != "" {
				return nil
			}
			leaves[oid] = inventory[oid]
		} else {
			queue = append(queue, children[oid]...)
		}
	}
	return leaves
}

func scannedPartitionLeaves(node *explain.PlanNode, leaves map[uint32]pgdb.Partition) (int, bool) {
	byName := make(map[string]uint32, len(leaves))
	for oid, partition := range leaves {
		if partition.Schema == "" || partition.Name == "" {
			continue
		}
		key := partition.Schema + "\x00" + partition.Name
		if _, exists := byName[key]; exists {
			byName[key] = 0
		} else {
			byName[key] = oid
		}
	}
	executedEvidence := false
	invalidRuntime := false
	seen := make(map[uint32]struct{})
	executed := make(map[uint32]struct{})
	walkPartitionPlan(node, func(child *explain.PlanNode) {
		oid := scannedPartitionOID(child, leaves, byName)
		if oid == 0 {
			return
		}
		runtime := child.Runtime().ActualLoops
		if runtime.Present {
			executedEvidence = true
			if !runtime.Valid {
				invalidRuntime = true
				return
			}
			if runtime.Value == 0 {
				return
			}
			executed[oid] = struct{}{}
		}
		seen[oid] = struct{}{}
	})
	if invalidRuntime {
		return 0, false
	}
	if executedEvidence {
		return len(executed), true
	}
	return len(seen), true
}

func walkPartitionPlan(node *explain.PlanNode, visit func(*explain.PlanNode)) {
	if node == nil {
		return
	}
	visit(node)
	loops := node.Runtime().ActualLoops
	if loops.Present && (!loops.Valid || loops.Value == 0) {
		return
	}
	for _, child := range node.Children {
		if child == nil || child.ParentRelationship == "SubPlan" || child.ParentRelationship == "InitPlan" {
			continue
		}
		walkPartitionPlan(child, visit)
	}
}

func scannedPartitionOID(node *explain.PlanNode, leaves map[uint32]pgdb.Partition, byName map[string]uint32) uint32 {
	switch node.NodeType {
	case "Seq Scan", "Parallel Seq Scan", "Index Scan", "Index Only Scan", "Bitmap Heap Scan", "Foreign Scan", "Tid Scan", "Tid Range Scan":
	default:
		return 0
	}
	if node.RelationOID != 0 {
		partition, exists := leaves[node.RelationOID]
		if !exists || (node.Schema != "" && node.Schema != partition.Schema) || (node.Relation != "" && node.Relation != partition.Name) {
			return 0
		}
		return node.RelationOID
	}
	// PostgreSQL EXPLAIN normally omits relation OIDs. Match only a fully
	// qualified, unique catalog identity without mutating the supplied plan.
	if node.Schema == "" || node.Relation == "" {
		return 0
	}
	return byName[node.Schema+"\x00"+node.Relation]
}
