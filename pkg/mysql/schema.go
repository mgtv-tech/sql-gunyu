package mysql

import (
	"time"

	"github.com/pingcap/tidb/pkg/parser/ast"
)

type schemaOperation int

const (
	schemaOperationNone schemaOperation = iota
	schemaOperationCreate
	schemaOperationAlter
	schemaOperationDrop
)

// Maintains schema information, which includes existing database information
// as well as modifications from the SQL context. Best practice is to maintain
// this globally, clone for each SQL audit, let each SQL context update its own copy, and notify global to update from DB after commit.
type schemaDefInfo struct {
	Tables map[string]*tableDefInfo
	Schema *schemaRo

	Create bool
	Alter  bool
	Drop   bool
}

type tableDefInfo struct {
	TableDB    *tableRo
	Table      *tableInfo
	TableNameO string
	TableNameL string
	Cols       []*tableColumnRo
	SchemaName string
	Create     bool
	Alter      bool
	Drop       bool
	CachedTime time.Time
}

func (tdi *tableDefInfo) SetIndexStats(stats *tableIndexStats) {
	tdi.Table.SetIndexStats(stats)
}

func (tdi *tableDefInfo) GetIndexStats(indexName string) *tableIndexStats {
	return tdi.Table.GetIndexStats(indexName)
}

func (tdi *tableDefInfo) GetTableStats() *tableInfoStats {
	return tdi.Table.GetStats()
}

func (tdi *tableDefInfo) SetTableStats(stats *tableInfoStats) {
	tdi.Table.SetStats(stats)
}

func (t *tableDefInfo) GetColStats(colName string) *columnInfoStats {
	col, ok := t.Table.Columns[colName]
	if !ok {
		return nil
	}

	return col.GetStats()
}

func (t *tableDefInfo) GetCharset() string {
	return t.Table.Charset
}

func (t *tableDefInfo) GetColumn(name string) *columnInfo {
	return t.Table.Columns[name]
}

func (t *tableDefInfo) GetIndexCol(name string) []*tableIndexInfo {
	return t.Table.GetIndexCol(name)
}

func (t *tableDefInfo) GetIndexByName(name string) *tableIndexInfo {
	return t.Table.GetIndexByName(name)
}

func (t *tableDefInfo) GetCompositeIndexCol(name string) []*tableIndexInfo {
	return t.Table.GetCompositeIndexCol(name)
}

type tableSourceDefInfo struct {
	Table   *tableDefInfo
	AsNameO string
	AsNameL string
}

func (t *tableSourceDefInfo) GetColumn(col *ast.ColumnName) *columnInfo {
	return t.Table.GetColumn(col.Name.O)
}

func (t *tableSourceDefInfo) VisitColumns(f func(col *columnInfo)) {
	for _, col := range t.Table.Table.Columns {
		f(col)
	}
}

func (t *tableSourceDefInfo) SchemaName() string {
	return t.Table.SchemaName
}

func (t *tableSourceDefInfo) IsSchemaName(name string) bool {
	return name == t.Table.SchemaName
}

func (t *tableSourceDefInfo) IsTable(name string) bool {
	if t.AsNameO != "" {
		return name == t.AsNameO || name == t.AsNameL
	}
	return name == t.Table.TableNameO || name == t.Table.TableNameL
}

func (t *tableDefInfo) FullName() string {
	return t.SchemaName + "." + t.Table.Table.Name.O
}

func (t *tableDefInfo) IsExpired() bool {
	return time.Since(t.CachedTime) > 10*time.Second
}

type tableSourceDefInfos struct {
	tableSourceDefInfos []*tableSourceDefInfo
}

func (t *tableSourceDefInfos) Len() int {
	return len(t.tableSourceDefInfos)
}

func (t *tableSourceDefInfos) AddTable(tableSourceDefInfo *tableSourceDefInfo) {
	t.tableSourceDefInfos = append(t.tableSourceDefInfos, tableSourceDefInfo)
}

func (t *tableSourceDefInfos) GetTableByCol(col *ast.ColumnName) *tableSourceDefInfo {
	for _, table := range t.tableSourceDefInfos {
		if col.Schema.O != "" && !table.IsSchemaName(col.Schema.O) {
			continue
		}
		if col.Table.O != "" && !table.IsTable(col.Table.O) {
			continue
		}
		return table
	}
	return nil
}

func (t *tableSourceDefInfos) FindTablesHaveCol(col *ast.ColumnName) []*tableSourceDefInfo {
	var tables []*tableSourceDefInfo
	for _, table := range t.tableSourceDefInfos {
		if col.Schema.O != "" && !table.IsSchemaName(col.Schema.O) {
			continue
		}
		if col.Table.O != "" && !table.IsTable(col.Table.O) {
			continue
		}
		tables = append(tables, table)
	}
	return tables
}

func (t *tableSourceDefInfos) GetColumn(col *ast.ColumnName) *columnInfo {
	table := t.GetTableByCol(col)
	if table == nil {
		return nil
	}
	return table.Table.GetColumn(col.Name.O)
}
