package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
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
