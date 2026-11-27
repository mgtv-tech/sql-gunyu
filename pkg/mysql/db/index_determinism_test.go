package db

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
)

func makeDeterminismTestTableMeta() *TableMeta {
	cols := []*TableColumnMeta{
		{Name: "tenant_id", NameL: "tenant_id", DataType: "bigint", ColumnType: "bigint(20)", PrimaryKey: true},
		{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint(20)", PrimaryKey: true},
		{Name: "ext_id", NameL: "ext_id", DataType: "bigint", ColumnType: "bigint(20)"},
		{Name: "alt_id", NameL: "alt_id", DataType: "bigint", ColumnType: "bigint(20)"},
		{Name: "code", NameL: "code", DataType: "varchar", ColumnType: "varchar(64)"},
	}
	colMap := collections.NewMap[string, *TableColumnMeta]()
	for _, col := range cols {
		colMap.Set(col.NameL, col)
	}
	return &TableMeta{
		Schema:    "app",
		Name:      "orders",
		Engine:    "InnoDB",
		Rows:      10000,
		Columns:   cols,
		ColumnMap: colMap,
		Indexes:   collections.NewMap[string, *TableIndexMeta](),
	}
}

func makeDeterminismIndexMeta(name string, isPrimary, isUnique bool, cols ...string) *TableIndexMeta {
	idxCols := make([]*IndexColMeta, len(cols))
	for i, c := range cols {
		idxCols[i] = &IndexColMeta{
			fullWidth:   true,
			IndexName:   name,
			ColumnName:  c,
			ColumnNameL: c,
			IsPrimary:   isPrimary,
			IsUnique:    isUnique || isPrimary,
			SeqInIndex:  i + 1,
			Cardinality: 10000,
		}
	}
	return &TableIndexMeta{Table: "orders", Name: name, Columns: idxCols}
}

func TestSelectBestIndexDeterministicTieBreak(t *testing.T) {
	meta := makeDeterminismTestTableMeta()
	compositePK := makeDeterminismIndexMeta("PRIMARY", true, true, "tenant_id", "id")
	uniqueExt := makeDeterminismIndexMeta("uk_ext_id", false, true, "ext_id")
	uniqueAlt := makeDeterminismIndexMeta("uk_alt_id", false, true, "alt_id")

	t.Run("composite_primary_beats_equal_priority_unique_in_either_order", func(t *testing.T) {
		first := selectBestIndex(meta, []*TableIndexMeta{compositePK, uniqueExt})
		second := selectBestIndex(meta, []*TableIndexMeta{uniqueExt, compositePK})
		require.NotNil(t, first)
		require.NotNil(t, second)
		require.Equal(t, 4, first.Priority)
		require.Equal(t, 4, second.Priority)
		require.Equal(t, "PRIMARY", first.Name)
		require.Equal(t, "PRIMARY", second.Name)
	})

	t.Run("equal_priority_unique_indexes_tie_break_by_name", func(t *testing.T) {
		first := selectBestIndex(meta, []*TableIndexMeta{uniqueExt, uniqueAlt})
		second := selectBestIndex(meta, []*TableIndexMeta{uniqueAlt, uniqueExt})
		require.NotNil(t, first)
		require.NotNil(t, second)
		require.Equal(t, 4, first.Priority)
		require.Equal(t, "uk_alt_id", first.Name)
		require.Equal(t, "uk_alt_id", second.Name)
	})

	t.Run("case_only_tie_breaks_by_original_name", func(t *testing.T) {
		upper := makeDeterminismIndexMeta("UK_ext_id", false, true, "ext_id")
		lower := makeDeterminismIndexMeta("uk_ext_id", false, true, "ext_id")
		first := selectBestIndex(meta, []*TableIndexMeta{lower, upper})
		second := selectBestIndex(meta, []*TableIndexMeta{upper, lower})
		require.NotNil(t, first)
		require.NotNil(t, second)
		require.Equal(t, "UK_ext_id", first.Name)
		require.Equal(t, "UK_ext_id", second.Name)
	})

	t.Run("strictly_better_priority_still_wins_counterexample", func(t *testing.T) {
		singlePK := makeDeterminismIndexMeta("PRIMARY", true, true, "id")
		got := selectBestIndex(meta, []*TableIndexMeta{uniqueAlt, singlePK})
		require.NotNil(t, got)
		require.Equal(t, 1, got.Priority)
		require.Equal(t, "PRIMARY", got.Name)
	})
}

func TestCanonicalIndexOrderingAcrossTableMetaStatsAndTableInfo(t *testing.T) {
	indexes := []*TableIndexMeta{
		makeDeterminismIndexMeta("idx_z", false, false, "tenant_id", "code"),
		makeDeterminismIndexMeta("idx_a", false, false, "tenant_id", "code"),
		makeDeterminismIndexMeta("IDX_a", false, false, "tenant_id", "code"),
		makeDeterminismIndexMeta("PRIMARY", true, true, "tenant_id", "id"),
		makeDeterminismIndexMeta("uk_ext_id", false, true, "ext_id"),
	}
	wantAll := []string{"PRIMARY", "IDX_a", "idx_a", "idx_z", "uk_ext_id"}
	wantTenant := []string{"PRIMARY", "IDX_a", "idx_a", "idx_z"}

	for iter := 0; iter < 50; iter++ {
		meta := makeDeterminismTestTableMeta()
		for _, idx := range indexes {
			meta.Indexes.Set(idx.Name, idx)
		}

		// TableMeta.GetIndexByCol must return canonical order regardless of map order.
		byCol := meta.GetIndexByCol("tenant_id")
		gotByCol := make([]string, len(byCol))
		for i, idx := range byCol {
			gotByCol[i] = idx.Name
		}
		require.Equal(t, wantTenant, gotByCol, "GetIndexByCol iter %d", iter)

		// convertToIndexStats must return canonical order regardless of input order.
		stats := &TableStats{Database: "app", Table: "orders", TotalRows: 10000, TotalPages: 100, RowsPerPage: 100}
		idxStats := convertToIndexStats(meta.Indexes.Values(), stats, meta)
		gotStats := make([]string, len(idxStats))
		for i, s := range idxStats {
			gotStats[i] = s.Name
		}
		require.Equal(t, wantAll, gotStats, "convertToIndexStats iter %d", iter)

		// buildTableInfo must order TableInfo.Indexes and lookup maps canonically.
		var rawInfos []*TableIndexInfo
		for i := len(indexes) - 1; i >= 0; i-- {
			rawInfos = append(rawInfos, &TableIndexInfo{Meta: indexes[i]})
		}
		info := buildTableInfo(meta, stats, nil, nil, rawInfos)
		gotInfos := make([]string, len(info.Indexes))
		for i, idx := range info.Indexes {
			gotInfos[i] = idx.Meta.Name
		}
		require.Equal(t, wantAll, gotInfos, "buildTableInfo iter %d", iter)

		comp := info.GetCompositeIndexMetasByCol("tenant_id")
		gotComp := make([]string, len(comp))
		for i, idx := range comp {
			gotComp[i] = idx.Name
		}
		require.Equal(t, wantTenant, gotComp, "GetCompositeIndexMetasByCol iter %d", iter)

		vidxs := info.GetVirtualIndexes()
		gotVirtual := make([]string, len(vidxs))
		for i, v := range vidxs {
			gotVirtual[i] = v.Name
		}
		require.Equal(t, wantAll, gotVirtual, "GetVirtualIndexes iter %d", iter)
	}
}
