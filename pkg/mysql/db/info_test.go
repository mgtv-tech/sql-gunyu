package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
)

// A real metadata row can describe an index whose column list is empty (for
// example a partially loaded catalog). GetIndexByCol must skip it instead of
// indexing Columns[0] and panicking; callers such as
// TableInfo.GetIndexMetasByFirstCol run on the hot analysis path.
func TestTableMetaGetIndexByColSkipsEmptyColumnIndex(t *testing.T) {
	meta := &TableMeta{
		Schema:  "test_db",
		Name:    "users",
		Indexes: collections.NewMap[string, *TableIndexMeta](),
	}
	meta.Indexes.Set("idx_empty", &TableIndexMeta{
		Table: "users",
		Name:  "idx_empty",
	})
	meta.Indexes.Set("idx_a", &TableIndexMeta{
		Table: "users",
		Name:  "idx_a",
		Columns: []*IndexColMeta{
			{IndexName: "idx_a", ColumnName: "a", ColumnNameL: "a", SeqInIndex: 1},
		},
	})

	var got []*TableIndexMeta
	require.NotPanics(t, func() {
		got = meta.GetIndexByCol("a")
	})
	require.Len(t, got, 1)
	assert.Equal(t, "idx_a", got[0].Name)

	info := &TableInfo{Meta: meta}
	var firstCol []*TableIndexMeta
	require.NotPanics(t, func() {
		firstCol = info.GetIndexMetasByFirstCol("a")
	})
	require.Len(t, firstCol, 1)
	assert.Equal(t, "idx_a", firstCol[0].Name)
}

func TestTableInfoAccessorCaches(t *testing.T) {
	ti := &TableInfo{
		Meta: &TableMeta{
			Schema: "test_db",
			Name:   "users",
		},
		Columns: []*TableColumnInfo{
			{
				Meta: &TableColumnMeta{
					Name:          "ID",
					NameL:         "id",
					PrimaryKey:    true,
					AutoIncrement: true,
				},
			},
			{
				Meta: &TableColumnMeta{
					Name:  "UserName",
					NameL: "username",
				},
			},
		},
	}

	names := ti.GetColumnNames()
	namesL := ti.GetColumnNamesL()
	pkCols := ti.GetPrimaryKeyColumns("test_db", "users")
	allCols := ti.GetTableColumns("test_db", "users")
	autoCol := ti.GetAutoIncrementColumn()

	assert.Equal(t, []string{"ID", "UserName"}, names)
	assert.Equal(t, []string{"id", "username"}, namesL)
	assert.Equal(t, []string{"id"}, pkCols)
	assert.Equal(t, []string{"id", "username"}, allCols)
	require.NotNil(t, autoCol)
	assert.Equal(t, "id", autoCol.NameL)
}

func TestGetVirtualIndexesKeepsMetadataFlagsWithoutStatistics(t *testing.T) {
	stats := &IndexStats{IsPrimary: false, IsUnique: true, Cardinality: 3}
	info := &TableInfo{Indexes: []*TableIndexInfo{
		nil,
		{Stats: stats},
		{Meta: &TableIndexMeta{Table: "users", Name: "PRIMARY", Columns: []*IndexColMeta{
			nil,
			{ColumnName: "ID", ColumnNameL: "id", IsPrimary: true, IsUnique: true},
		}}},
		{Meta: &TableIndexMeta{Table: "users", Name: "idx_city", Columns: []*IndexColMeta{
			{ColumnName: "City", IsUnique: false},
		}}},
		{Meta: &TableIndexMeta{Table: "users", Name: "idx_email", Columns: []*IndexColMeta{
			{ColumnName: "email", ColumnNameL: "email"},
		}}, Stats: stats},
	}}

	var got []*VirtualIndex
	require.NotPanics(t, func() { got = info.GetVirtualIndexes() })
	require.Len(t, got, 3)

	assert.True(t, got[0].IsPrimary)
	assert.True(t, got[0].IsUnique)
	assert.Nil(t, got[0].Statistics)
	assert.Equal(t, []string{"id"}, got[0].ColumnsL)
	assert.True(t, got[0].ContainsColumn("id"))

	assert.False(t, got[1].IsPrimary)
	assert.False(t, got[1].IsUnique)
	assert.Nil(t, got[1].Statistics)
	assert.Equal(t, []string{"city"}, got[1].ColumnsL)

	assert.False(t, got[2].IsPrimary)
	assert.True(t, got[2].IsUnique)
	assert.Same(t, stats, got[2].Statistics)
	assert.Equal(t, int64(3), got[2].Statistics.Cardinality)
}
