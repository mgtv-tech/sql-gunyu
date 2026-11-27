package explain

import (
	"fmt"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis/logicalir"
)

// LogicalIR returns a structural logical-IR view of a VirtualTable. It is an
// adapter for migration; it does not mutate or replace the existing table.
func (vt *VirtualTable) LogicalIR() (*logicalir.LogicalQuery, error) {
	if vt == nil {
		return nil, fmt.Errorf("logicalir adapter: nil virtual table")
	}
	n, err := logicalIRRelation(vt)
	if err != nil {
		return nil, err
	}
	return &logicalir.LogicalQuery{Root: n, Predicates: map[logicalir.PredicateID]*logicalir.Predicate{}}, nil
}

func logicalIRRelation(vt *VirtualTable) (logicalir.RelationNode, error) {
	id := logicalir.RelationID(vt.Name.String())
	if id == "" {
		id = logicalir.RelationID(vt.RealName.String())
	}
	if id == "" {
		return nil, fmt.Errorf("logicalir adapter: unnamed virtual table")
	}
	if vt.Type == VTableJoin && len(vt.Children) >= 2 {
		l, e := logicalIRRelation(vt.Children[0])
		if e != nil {
			return nil, e
		}
		r, e := logicalIRRelation(vt.Children[1])
		if e != nil {
			return nil, e
		}
		return &logicalir.Join{Relation: id, Left: l, Right: r, JoinType: logicalir.InnerJoin}, nil
	}
	if len(vt.Children) == 1 {
		in, e := logicalIRRelation(vt.Children[0])
		if e != nil {
			return nil, e
		}
		return &logicalir.Project{Relation: id, Input: in}, nil
	}
	return &logicalir.TableScan{Relation: id, Schema: vt.Schema.String(), Table: vt.RealName.String(), Alias: vt.Name.String()}, nil
}
