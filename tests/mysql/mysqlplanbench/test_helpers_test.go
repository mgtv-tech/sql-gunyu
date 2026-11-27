package main

import (
	"testing"

	gunyudb "github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

func equalCandidateIndexes(left, right []benchIndex) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i].Table != right[i].Table || left[i].Name != right[i].Name || left[i].Unique != right[i].Unique ||
			!equalStrings(left[i].Columns, right[i].Columns) {
			return false
		}
	}
	return true
}

func assertUniqueCaseIDs(t *testing.T, cases []benchCase) {
	t.Helper()
	seen := make(map[string]bool, len(cases))
	for _, caseDef := range cases {
		if seen[caseDef.ID] {
			t.Fatalf("duplicate canonical case ID %s", caseDef.ID)
		}
		seen[caseDef.ID] = true
	}
}

func replayTestTableInfo() *gunyudb.TableInfo {
	columns := []*gunyudb.ColumnStats{
		{Name: "id", DataType: "bigint", DistinctCount: 100000, MinValue: int64(1), MaxValue: int64(100000), AvgLength: 8},
		{Name: "city", DataType: "varchar", DistinctCount: 1000, MinValue: "city_0000", MaxValue: "city_0999", AvgLength: 9},
	}
	stats := &gunyudb.TableStats{
		Database: "test_schema", Table: "gc_users", TotalRows: 100000, TotalPages: 1000, RowsPerPage: 100,
		Columns: columns, Histograms: map[string]*gunyudb.Histogram{},
		PageSamples: []*gunyudb.PageSample{{Rows: []map[string]any{{"city": "SECRET_RAW_SAMPLE"}}, PageNumber: 1, RecordCount: 1}},
	}
	stats.InitColumnsMap()
	metaColumns := []*gunyudb.TableColumnMeta{
		{TableSchema: "test_schema", TableName: "gc_users", Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", PrimaryKey: true, DataTypeClass: gunyudb.ColumnDataTypeInt},
		{TableSchema: "test_schema", TableName: "gc_users", Name: "city", NameL: "city", DataType: "varchar", ColumnType: "varchar(64)", CharacterMaximumLength: 64, CharacterOctetLength: 256, CharacterSetName: "utf8mb4", DataTypeClass: gunyudb.ColumnDataTypeString},
	}
	meta := &gunyudb.TableMeta{Schema: "test_schema", Name: "gc_users", Rows: 100000, DataLength: 10_000_000, Columns: metaColumns}
	info := gunyudb.NewTableInfo(meta)
	info.Stats = stats
	info.PageConfig = &gunyudb.PageConfig{PageSize: 16 * 1024, RowsPerPage: 100, EstimatedPages: 1000, TotalRows: 100000, DataLength: 10_000_000}
	for i, column := range columns {
		info.Columns = append(info.Columns, &gunyudb.TableColumnInfo{Meta: metaColumns[i], Stats: column})
	}
	return info
}

type offlineColumnSpec struct {
	name                 string
	dataType             string
	ndv                  int64
	length               int64
	class                gunyudb.ColumnDataTypeClass
	nullable             bool
	generationExpression string
}

func offlineP0TableInfos() map[string]*gunyudb.TableInfo {
	return map[string]*gunyudb.TableInfo{
		"gc_users": offlineTableInfo("gc_users", 50000, []offlineColumnSpec{
			{name: "id", dataType: "bigint", ndv: 50000, length: 8, class: gunyudb.ColumnDataTypeInt},
			{name: "name", dataType: "varchar", ndv: 50000, length: 11, class: gunyudb.ColumnDataTypeString},
			{name: "city", dataType: "varchar", ndv: 1000, length: 9, class: gunyudb.ColumnDataTypeString},
			{name: "age", dataType: "int", ndv: 50, length: 4, class: gunyudb.ColumnDataTypeInt},
			{name: "status", dataType: "tinyint", ndv: 4, length: 1, class: gunyudb.ColumnDataTypeInt},
			{name: "created_at", dataType: "datetime", ndv: 50000, length: 8, class: gunyudb.ColumnDataTypeOther},
			{name: "bio", dataType: "varchar", ndv: 100, length: 12, class: gunyudb.ColumnDataTypeString},
		}),
		"gc_orders": offlineTableInfo("gc_orders", 200000, []offlineColumnSpec{
			{name: "id", dataType: "bigint", ndv: 200000, length: 8, class: gunyudb.ColumnDataTypeInt},
			{name: "user_id", dataType: "bigint", ndv: 50000, length: 8, class: gunyudb.ColumnDataTypeInt},
			{name: "status", dataType: "varchar", ndv: 5, length: 7, class: gunyudb.ColumnDataTypeString},
			{name: "amount", dataType: "decimal", ndv: 100000, length: 8, class: gunyudb.ColumnDataTypeFloat},
			{name: "created_at", dataType: "datetime", ndv: 200000, length: 8, class: gunyudb.ColumnDataTypeOther},
			{name: "note", dataType: "varchar", ndv: 500, length: 16, class: gunyudb.ColumnDataTypeString},
		}),
		"gc_logs": offlineTableInfo("gc_logs", 200000, []offlineColumnSpec{
			{name: "id", dataType: "bigint", ndv: 200000, length: 8, class: gunyudb.ColumnDataTypeInt},
			{name: "user_id", dataType: "bigint", ndv: 50000, length: 8, class: gunyudb.ColumnDataTypeInt},
			{name: "level", dataType: "varchar", ndv: 4, length: 5, class: gunyudb.ColumnDataTypeString},
			{name: "log_text", dataType: "varchar", ndv: 1000, length: 24, class: gunyudb.ColumnDataTypeString},
			{name: "created_at", dataType: "datetime", ndv: 200000, length: 8, class: gunyudb.ColumnDataTypeOther},
		}),
		"gc_events": offlineEventTableInfo(),
	}
}

func offlineEventTableInfo() *gunyudb.TableInfo {
	info := offlineTableInfo("gc_events", 200000, []offlineColumnSpec{
		{name: "id", dataType: "bigint", ndv: 200000, length: 8, class: gunyudb.ColumnDataTypeInt},
		{name: "user_id", dataType: "bigint", ndv: 50000, length: 8, class: gunyudb.ColumnDataTypeInt, nullable: true},
		{name: "parent_event_id", dataType: "bigint", ndv: 196000, length: 8, class: gunyudb.ColumnDataTypeInt, nullable: true},
		{name: "event_type", dataType: "varchar", ndv: 5, length: 7, class: gunyudb.ColumnDataTypeString},
		{name: "created_at", dataType: "datetime", ndv: 200000, length: 8, class: gunyudb.ColumnDataTypeOther},
		{name: "attributes", dataType: "json", ndv: 200000, length: 40, class: gunyudb.ColumnDataTypeOther},
		{name: "priority", dataType: "varchar", ndv: 3, length: 6, class: gunyudb.ColumnDataTypeString,
			generationExpression: "json_unquote(json_extract(`attributes`,_utf8mb4'$.priority'))"},
	})
	info.Meta.Partitions = []*gunyudb.PartitionMeta{
		{Name: "p2024q1", Method: "RANGE COLUMNS", Expression: "created_at", Description: "'2024-04-01'", OrdinalPosition: 1, Rows: 50000},
		{Name: "p2024q2", Method: "RANGE COLUMNS", Expression: "created_at", Description: "'2024-07-01'", OrdinalPosition: 2, Rows: 50000},
		{Name: "p2024q3", Method: "RANGE COLUMNS", Expression: "created_at", Description: "'2024-10-01'", OrdinalPosition: 3, Rows: 50000},
		{Name: "p2024q4", Method: "RANGE COLUMNS", Expression: "created_at", Description: "'2025-01-01'", OrdinalPosition: 4, Rows: 50000},
		{Name: "pmax", Method: "RANGE COLUMNS", Expression: "created_at", Description: "MAXVALUE", OrdinalPosition: 5},
	}
	return info
}

func offlineTableInfo(table string, rows int64, specs []offlineColumnSpec) *gunyudb.TableInfo {
	stats := &gunyudb.TableStats{
		Table: table, TotalRows: rows, TotalPages: (rows + 199) / 200, RowsPerPage: 200,
		Histograms: map[string]*gunyudb.Histogram{},
		OptimizerSwitches: &gunyudb.OptimizerSwitches{
			ConditionFanoutFilter: true, IndexMerge: true, IndexMergeUnion: true,
			IndexMergeSort: true, IndexMergeIntersection: true, IndexConditionPushdown: true,
			MRR: true, MRRCostBased: true, BatchedKeyAccess: true, BlockNestedLoop: true,
			HashJoin: true, Subquery: true, DerivedMerge: true, PreferOrderingIndex: true,
		},
	}
	meta := &gunyudb.TableMeta{Schema: "${SCHEMA}", Name: table, Rows: rows, DataLength: rows * 100}
	info := gunyudb.NewTableInfo(meta)
	info.Stats = stats
	info.PageConfig = &gunyudb.PageConfig{
		PageSize: 16 * 1024, AvgRowLength: 100, DataLength: rows * 100,
		TotalRows: rows, RowsPerPage: 200, EstimatedPages: stats.TotalPages,
	}
	for i, spec := range specs {
		columnMeta := &gunyudb.TableColumnMeta{
			TableSchema: "${SCHEMA}", TableName: table, Name: spec.name, NameL: spec.name,
			OrdinalPosition: uint64(i + 1), DataType: spec.dataType, ColumnType: spec.dataType,
			DataTypeClass: spec.class, PrimaryKey: i == 0, IsNullable: spec.nullable,
			GenerationExpression: spec.generationExpression,
		}
		if spec.generationExpression != "" {
			columnMeta.Extra = "STORED GENERATED"
		}
		if spec.class == gunyudb.ColumnDataTypeString {
			columnMeta.CharacterMaximumLength = spec.length
			columnMeta.CharacterOctetLength = spec.length * 4
			columnMeta.CharacterSetName = "utf8mb4"
			columnMeta.CollationName = "utf8mb4_0900_ai_ci"
		}
		columnStats := &gunyudb.ColumnStats{
			Name: spec.name, DataType: spec.dataType, DistinctCount: spec.ndv, AvgLength: float64(spec.length),
		}
		if spec.nullable {
			columnStats.NullCount = 2000
		}
		meta.Columns = append(meta.Columns, columnMeta)
		stats.Columns = append(stats.Columns, columnStats)
		info.Columns = append(info.Columns, &gunyudb.TableColumnInfo{Meta: columnMeta, Stats: columnStats})
	}
	stats.InitColumnsMap()
	if len(specs) > 0 {
		primaryStats := &gunyudb.IndexStats{
			Name: "PRIMARY", Columns: []*gunyudb.IndexColumn{{Name: specs[0].name, NameL: specs[0].name, Position: 1}},
			IsUnique: true, IsPrimary: true, Cardinality: rows, PrefixCardinalities: []int64{rows},
			AvgRowsPerKey: 1, IndexPages: stats.TotalPages, LeafPages: stats.TotalPages,
			TreeHeight: 2, KeyLength: specs[0].length, Selectivity: 1, ClusterFactorValid: true,
		}
		primaryMeta := &gunyudb.TableIndexMeta{Table: table, Name: "PRIMARY", Columns: []*gunyudb.IndexColMeta{{
			IndexName: "PRIMARY", ColumnName: specs[0].name, ColumnNameL: specs[0].name,
			IsUnique: true, IsPrimary: true, SeqInIndex: 1, Cardinality: rows,
		}}}
		stats.Indexes = append(stats.Indexes, primaryStats)
		info.Indexes = append(info.Indexes, &gunyudb.TableIndexInfo{Meta: primaryMeta, Stats: primaryStats})
	}
	return info
}
