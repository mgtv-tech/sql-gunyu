package cost

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func partitionTestInfo() *db.TableInfo {
	partitions := []*db.PartitionMeta{
		{Name: "p0", Method: "RANGE", Expression: "tenant_id", Description: "100", Rows: 10000},
		{Name: "p1", Method: "RANGE", Expression: "tenant_id", Description: "200", Rows: 20000},
		{Name: "p2", Method: "RANGE", Expression: "tenant_id", Description: "300", Rows: 30000},
		{Name: "pmax", Method: "RANGE", Expression: "tenant_id", Description: "MAXVALUE", Rows: 40000},
	}
	return &db.TableInfo{
		Meta:       &db.TableMeta{Name: "orders", Rows: 100000, DataLength: 10000000, Partitions: partitions},
		Stats:      &db.TableStats{Table: "orders", TotalRows: 100000, TotalPages: 1000, RowsPerPage: 100},
		PageConfig: &db.PageConfig{TotalRows: 100000, EstimatedPages: 1000, RowsPerPage: 100, DataLength: 10000000},
	}
}

func partitionDNF(condition *explain.OpCondition) *explain.DNFResult {
	conjunct := explain.NewConjunct()
	conjunct.OpConditions.Append(condition)
	return &explain.DNFResult{Conjuncts: []*explain.Conjunct{conjunct}, IsSimpleAnd: true}
}

func TestScopeTableInfoForExplicitPartition(t *testing.T) {
	info := partitionTestInfo()
	table := &explain.VirtualTable{TableName: &parser.TableName{
		Name: parser.NewCIStr("orders"), PartitionNames: []parser.CIStr{parser.NewCIStr("p1")},
	}}
	scoped, result, err := scopeTableInfoForPartitions(table, info)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Pruned || !result.Explicit || scoped.GetTableRows() != 20000 || scoped.GetTotalPages() != 200 {
		t.Fatalf("result=%+v rows=%d pages=%d", result, scoped.GetTableRows(), scoped.GetTotalPages())
	}
	if info.GetTableRows() != 100000 || info.GetTotalPages() != 1000 {
		t.Fatal("partition scoping mutated cached table statistics")
	}
}

func TestScopeTableInfoForRangePredicate(t *testing.T) {
	info := partitionTestInfo()
	table := &explain.VirtualTable{
		TableName: &parser.TableName{Name: parser.NewCIStr("orders")},
		WhereDNF: partitionDNF(&explain.OpCondition{
			ColumnL: "tenant_id", Code: explain.OpConditionCodeRange, Op: parser.OpGE, Value: int64(150),
		}),
	}
	scoped, result, err := scopeTableInfoForPartitions(table, info)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Pruned || scoped.GetTableRows() != 90000 {
		t.Fatalf("result=%+v rows=%d", result, scoped.GetTableRows())
	}
}

func TestScopeTableInfoRejectsUnknownExplicitPartition(t *testing.T) {
	table := &explain.VirtualTable{TableName: &parser.TableName{
		Name: parser.NewCIStr("orders"), PartitionNames: []parser.CIStr{parser.NewCIStr("missing")},
	}}
	if _, _, err := scopeTableInfoForPartitions(table, partitionTestInfo()); err == nil {
		t.Fatal("expected unknown partition to be rejected")
	}
}

func TestScopeTableInfoForListPredicate(t *testing.T) {
	info := partitionTestInfo()
	info.Meta.Partitions = []*db.PartitionMeta{
		{Name: "p_even", Method: "LIST", Expression: "tenant_id", Description: "2,4", Rows: 40000},
		{Name: "p_odd", Method: "LIST", Expression: "tenant_id", Description: "1,3", Rows: 60000},
	}
	table := &explain.VirtualTable{
		TableName: &parser.TableName{Name: parser.NewCIStr("orders")},
		WhereDNF: partitionDNF(&explain.OpCondition{
			ColumnL: "tenant_id", Code: explain.OpConditionCodeEq, Op: parser.OpEQ, Value: int64(3),
		}),
	}
	scoped, result, err := scopeTableInfoForPartitions(table, info)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Pruned || len(result.Selected) != 1 || result.Selected[0] != "p_odd" || scoped.GetTableRows() != 60000 {
		t.Fatalf("result=%+v rows=%d", result, scoped.GetTableRows())
	}
}

func TestScopeTableInfoRejectsExplicitPartitionWithoutMetadata(t *testing.T) {
	info := partitionTestInfo()
	info.Meta.Partitions = nil
	table := &explain.VirtualTable{TableName: &parser.TableName{
		Name: parser.NewCIStr("orders"), PartitionNames: []parser.CIStr{parser.NewCIStr("p0")},
	}}
	if _, _, err := scopeTableInfoForPartitions(table, info); err == nil {
		t.Fatal("expected missing partition metadata to be explicit")
	}
}

func TestScopeTableInfoUsesNativeComplexPartitionAndSubpartitionSet(t *testing.T) {
	info := partitionTestInfo()
	info.Meta.Partitions = []*db.PartitionMeta{
		{Name: "p2025", Method: "RANGE COLUMNS", Expression: "created_at,tenant", Description: "('2026-01-01',100)", SubpartitionName: "p2025s0", SubpartitionMethod: "KEY", SubpartitionExpression: "tenant", Rows: 1000},
		{Name: "p2025", Method: "RANGE COLUMNS", Expression: "created_at,tenant", Description: "('2026-01-01',100)", SubpartitionName: "p2025s1", SubpartitionMethod: "KEY", SubpartitionExpression: "tenant", Rows: 2000},
		{Name: "pmax", Method: "RANGE COLUMNS", Expression: "created_at,tenant", Description: "MAXVALUE", SubpartitionName: "pmaxs0", SubpartitionMethod: "KEY", SubpartitionExpression: "tenant", Rows: 3000},
	}
	table := &explain.VirtualTable{TableAccess: &explain.ExplainTableAccess{Partitions: []string{"p2025s1"}}}
	scoped, result, err := scopeTableInfoForPartitions(table, info)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Pruned || len(result.Selected) != 1 || result.Selected[0] != "p2025s1" || scoped.GetTableRows() != 2000 {
		t.Fatalf("native complex pruning result=%#v rows=%d", result, scoped.GetTableRows())
	}
}
