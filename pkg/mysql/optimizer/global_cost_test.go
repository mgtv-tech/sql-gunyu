package optimizer

import (
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

type globalCostColumnProvider struct {
	columns map[string][]string
}

func (p globalCostColumnProvider) GetTableColumns(_, table string) []string {
	return p.columns[table]
}

func (p globalCostColumnProvider) GetPrimaryKeyColumns(_, _ string) []string { return nil }

func testRelationDatabase() string { return "test" }

func tableKey(table string) relation.Key {
	return relation.Key{Database: testRelationDatabase(), Table: table}
}

func keyedTableInfos(infos map[string]*db.TableInfo) map[relation.Key]*db.TableInfo {
	if infos == nil {
		return nil
	}
	out := make(map[relation.Key]*db.TableInfo, len(infos))
	for name, info := range infos {
		database := testRelationDatabase()
		if info != nil && info.Meta != nil && info.Meta.Schema != "" {
			database = info.Meta.Schema
		} else if info != nil && info.Stats != nil && info.Stats.Database != "" {
			database = info.Stats.Database
		}
		out[relation.Key{Database: database, Table: name}] = info
	}
	return out
}

func buildGlobalCostContext(t testing.TB, sql string, tableInfos map[string]*db.TableInfo) *AnalyzeContext {
	t.Helper()
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL: %v", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	provider := globalCostColumnProvider{columns: map[string][]string{
		"orders":    {"id", "user_id", "customer_id", "tenant_id", "status", "created_at", "amount"},
		"users":     {"id", "name", "city", "status"},
		"customers": {"id", "name"},
		"items":     {"id", "order_id"},
		"logs":      {"id", "user_id", "level"},
	}}
	vtable, err := explain.NewVirtualTableBuilder().WithColumnProvider(provider).WithDefaultDatabase(testRelationDatabase()).BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}
	return &AnalyzeContext{
		SQL:        sql,
		Stmt:       stmt,
		Schema:     testRelationDatabase(),
		VTable:     vtable,
		TableInfos: keyedTableInfos(tableInfos),
		NativeCost: &cost.QueryCost{
			TotalCost:           12000,
			AccessMethod:        cost.AccessMethodTableScan,
			RowsExaminedPerScan: 100000,
			RowsProducedPerJoin: 10,
		},
		OptimizationConfig: DefaultOptimizationConfig(),
	}
}

func globalCostTableInfo(table string, rows int64, columns map[string]int64) *db.TableInfo {
	stats := &db.TableStats{
		Table:       table,
		TotalRows:   rows,
		TotalPages:  rows / 100,
		RowsPerPage: 100,
		Histograms:  make(map[string]*db.Histogram),
	}
	for name, distinct := range columns {
		stats.Columns = append(stats.Columns, &db.ColumnStats{Name: name, DataType: "bigint", DistinctCount: distinct})
	}
	stats.InitColumnsMap()
	return &db.TableInfo{
		Meta:  &db.TableMeta{Name: table, Rows: rows, DataLength: rows * 100},
		Stats: stats,
		PageConfig: &db.PageConfig{
			PageSize:       16 * 1024,
			RowsPerPage:    100,
			EstimatedPages: rows / 100,
			TotalRows:      rows,
			DataLength:     rows * 100,
		},
	}
}

func addGlobalCostExistingIndex(info *db.TableInfo, name string, columns []string, cardinality int64) {
	if info == nil {
		return
	}
	indexColumns := make([]*db.IndexColMeta, 0, len(columns))
	statsColumns := make([]*db.IndexColumn, 0, len(columns))
	for i, column := range columns {
		indexColumns = append(indexColumns, &db.IndexColMeta{
			IndexName: name, ColumnName: column, ColumnNameL: strings.ToLower(column), SeqInIndex: i + 1,
			Cardinality: cardinality,
		})
		statsColumns = append(statsColumns, &db.IndexColumn{Name: column, NameL: strings.ToLower(column), Position: i + 1})
	}
	stats := &db.IndexStats{
		Name: name, Columns: statsColumns, Cardinality: cardinality,
		PrefixCardinalities: []int64{cardinality}, TreeHeight: 2, KeyLength: 16,
	}
	info.Indexes = append(info.Indexes, &db.TableIndexInfo{
		Meta: &db.TableIndexMeta{Table: info.GetTableName(), Name: name, Columns: indexColumns}, Stats: stats,
	})
	if info.Stats != nil {
		info.Stats.Indexes = append(info.Stats.Indexes, stats)
	}
}

func addGlobalCostRangePartitions(info *db.TableInfo) {
	info.Meta.Partitions = []*db.PartitionMeta{
		{Name: "p0", Method: "RANGE", Expression: "tenant_id", Description: "100", Rows: 10000},
		{Name: "p1", Method: "RANGE", Expression: "tenant_id", Description: "200", Rows: 20000},
		{Name: "p2", Method: "RANGE", Expression: "tenant_id", Description: "300", Rows: 30000},
		{Name: "pmax", Method: "RANGE", Expression: "tenant_id", Description: "MAXVALUE", Rows: 40000},
	}
}
