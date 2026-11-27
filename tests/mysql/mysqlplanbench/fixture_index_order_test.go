package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

func TestReplayFixtureCatalogIndexPartOrder(t *testing.T) {
	conn, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	gormDB, err := gorm.Open(mysql.New(mysql.Config{Conn: conn, SkipInitializeWithVersion: true}), &gorm.Config{})
	require.NoError(t, err)
	rows := sqlmock.NewRows([]string{"index_name", "column_name", "seq_in_index", "full_width", "key_direction", "index_type"}).
		AddRow("mixed_width", "id", 1, true, "D", "BTREE").
		AddRow("mixed_width", "city", 2, false, "A", "BTREE").
		AddRow("full_string", "city", 1, true, "A", "BTREE").
		AddRow("unordered", "city", 1, true, nil, "HASH").
		AddRow("unknown", "city", 1, nil, nil, nil)
	mock.ExpectQuery("SELECT.*FROM INFORMATION_SCHEMA.STATISTICS").WithArgs("test_schema", "gc_users").WillReturnRows(rows)
	indexes, err := db.GetIndexMeta(context.Background(), gormDB, "test_schema", "gc_users")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())

	expected := map[string][]db.IndexPartOrder{
		"mixed_width": {
			{WidthKnown: true, FullWidth: true, Direction: "DESC", MethodKnown: true},
			{WidthKnown: true, Direction: "ASC", MethodKnown: true},
		},
		"full_string": {{WidthKnown: true, FullWidth: true, Direction: "ASC", MethodKnown: true}},
		"unordered":   {{WidthKnown: true, FullWidth: true, MethodKnown: true, Unordered: true}},
		"unknown":     {{}},
	}
	check := func(t *testing.T, info *db.TableInfo) {
		t.Helper()
		require.Len(t, info.GetVirtualIndexes(), len(expected))
		for _, idx := range info.GetVirtualIndexes() {
			require.Len(t, idx.ColumnsL, len(expected[idx.Name]))
			for part, want := range expected[idx.Name] {
				t.Run(idx.Name+"/"+idx.ColumnsL[part], func(t *testing.T) {
					require.Equal(t, want, idx.PartOrder(part))
				})
			}
		}
	}
	info := replayTestTableInfo()
	for _, name := range []string{"mixed_width", "full_string", "unordered", "unknown"} {
		info.Indexes = append(info.Indexes, &db.TableIndexInfo{Meta: indexes.Get(name)})
	}
	t.Run("catalog", func(t *testing.T) { check(t, info) })
	fixture, err := loadReplayFixture("../workloads/fixtures/mysql-8.0.45/GC-S1-01.json")
	require.NoError(t, err)
	legacy, err := restoreTableInfos(fixture.Tables)
	require.NoError(t, err)
	legacyPK := lookupTableInfo(legacy, "gc_users").PrimaryIndex()
	require.NotNil(t, legacyPK)
	require.Equal(t, db.IndexPartOrder{}, legacyPK.PartOrder(0))
	fixture.Tables, fixture.Candidates, err = captureReplayInputs(fixture.Case, relationTableInfosFromBare(map[string]*db.TableInfo{"gc_users": info}))
	require.NoError(t, err)
	directory := filepath.Join(t.TempDir(), "mysql-8.0.45")
	require.NoError(t, writeReplayFixture(directory, fixture))
	stored, err := loadReplayFixture(filepath.Join(directory, fixture.Case.ID+".json"))
	require.NoError(t, err)
	restored, err := restoreTableInfos(stored.Tables)
	require.NoError(t, err)
	t.Run("roundtrip", func(t *testing.T) { check(t, lookupTableInfo(restored, "gc_users")) })
}
