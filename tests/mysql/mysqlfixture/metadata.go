package mysqlfixture

import (
	"fmt"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/testkit"
)

// MetadataContext builds the historical in-memory metadata context from an
// explicit catalog. It deliberately does not infer character lengths or data
// type classes: the legacy matrix left both unset.
func MetadataContext(sql, language, database string, data testkit.Dataset) (*optimizer.AnalyzeContext, error) {
	if data.Catalog.ID == "" || data.Statistics.ID == "" {
		return nil, fmt.Errorf("metadata execution requires a resolved catalog and statistics profile")
	}
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		return nil, err
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	vtable, _ := explain.NewVirtualTableBuilder().
		WithDefaultDatabase(database).
		WithCanonicalizer(relation.MustCanonicalizer(1)).
		BuildVirtualTable(stmt)
	var physical []*explain.VirtualTable
	if vtable != nil {
		physical = vtable.AllPhysicalTables()
	}
	tables := make(map[relation.Key]*db.TableInfo, len(data.Catalog.Tables))
	for _, table := range data.Catalog.Tables {
		if table.Database != database {
			return nil, fmt.Errorf("table %s.%s is outside database %s", table.Database, table.Name, database)
		}
		info, err := tableInfo(table)
		if err != nil {
			return nil, err
		}
		tables[relation.Key{Database: table.Database, Table: table.Name}] = info
	}
	return &optimizer.AnalyzeContext{
		SQL:          sql,
		Stmt:         stmt,
		Language:     language,
		Schema:       database,
		VTable:       vtable,
		AllPhyTables: physical,
		TableInfos:   tables,
		RulePolicy:   optimizer.DefaultRulePolicy(),
		DBCtx:        &db.DBContext{},
	}, nil
}

func tableInfo(table testkit.Table) (*db.TableInfo, error) {
	meta := &db.TableMeta{
		Schema:    table.Database,
		Name:      table.Name,
		ColumnMap: collections.NewMap[string, *db.TableColumnMeta](),
		Indexes:   collections.NewMap[string, *db.TableIndexMeta](),
	}
	for _, column := range table.Columns {
		if column.DataType == "" || column.ColumnType == "" {
			return nil, fmt.Errorf("column %s lacks explicit metadata types", column.Name)
		}
		item := &db.TableColumnMeta{
			TableSchema:      table.Database,
			TableName:        table.Name,
			Name:             column.Name,
			NameL:            strings.ToLower(column.Name),
			DataType:         column.DataType,
			ColumnType:       column.ColumnType,
			CharacterSetName: column.Charset,
			IsNullable:       column.Nullable != nil && *column.Nullable,
			AutoIncrement:    column.AutoIncrement != nil && *column.AutoIncrement,
		}
		meta.Columns = append(meta.Columns, item)
		meta.ColumnMap.Set(item.NameL, item)
	}
	info := &db.TableInfo{Meta: meta, ColIndexes: map[string][]*db.TableIndexInfo{}}
	for _, column := range meta.Columns {
		info.Columns = append(info.Columns, &db.TableColumnInfo{Meta: column})
	}
	for _, index := range table.Indexes {
		item := &db.TableIndexMeta{Table: table.Name, Name: index.Name}
		for position, name := range index.Columns {
			item.Columns = append(item.Columns, &db.IndexColMeta{
				IndexName:   index.Name,
				ColumnName:  name,
				ColumnNameL: strings.ToLower(name),
				SeqInIndex:  position + 1,
			})
		}
		meta.Indexes.Set(index.Name, item)
		// Match the legacy context: a column records one index entry, not a merged set.
		ref := &db.TableIndexInfo{Meta: item}
		for _, name := range index.Columns {
			info.ColIndexes[strings.ToLower(name)] = []*db.TableIndexInfo{ref}
		}
	}
	return info, nil
}

// RunMetadataFamily executes one legacy rule family. Sibling diagnostics remain
// visible; scenario assertions choose which codes are meaningful.
func RunMetadataFamily(ctx *optimizer.AnalyzeContext, subrule string) ([]*optimizer.Issue, error) {
	if ctx == nil {
		return nil, fmt.Errorf("nil metadata context")
	}
	family := subrule
	if dot := strings.LastIndex(subrule, "."); dot >= 0 {
		family = subrule[:dot]
	}
	switch family {
	case "where_audit":
		return (&optimizer.WhereAuditRule{}).Analyze(ctx).Issues, nil
	case "join_static":
		return (&optimizer.JoinStaticRule{}).Analyze(ctx).Issues, nil
	case "dml":
		return (&optimizer.DMLRule{}).Analyze(ctx).Issues, nil
	case "groupby_orderby":
		return (&optimizer.GroupByOrderByRule{}).Analyze(ctx).Issues, nil
	default:
		return nil, fmt.Errorf("unsupported metadata family %q", family)
	}
}
