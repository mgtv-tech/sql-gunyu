package cost

import (
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
)

func nativeCandidateCalibrationComparable(root *pgexplain.PlanNode, candidateRelation *pgdb.Relation) (bool, string) {
	if root == nil || candidateRelation == nil {
		return false, "native plan or candidate relation is unavailable"
	}
	var visit func(*pgexplain.PlanNode) bool
	visit = func(node *pgexplain.PlanNode) bool {
		if node == nil {
			return false
		}
		if node.NodeType == "ModifyTable" && sameRelation(candidateRelation, &pgdb.Relation{
			OID: node.RelationOID, Schema: node.Schema, Name: node.Relation,
		}) {
			return true
		}
		for _, child := range node.Children {
			if visit(child) {
				return true
			}
		}
		return false
	}
	if visit(root) {
		return false, "PostgreSQL EXPLAIN omits target-index write maintenance while the internal persistent-design model includes it"
	}
	return true, ""
}
