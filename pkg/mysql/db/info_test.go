package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
