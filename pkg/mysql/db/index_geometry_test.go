package db

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/internal/analysisctx"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func buildGeometryFixtureTableInfo(rows int64, indexes []*TableIndexInfo) *TableInfo {
	cols := []*TableColumnMeta{
		{Name: "id", NameL: "id", DataType: "bigint", PrimaryKey: true, DataTypeClass: ColumnDataTypeInt},
		{Name: "warehouse_id", NameL: "warehouse_id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt},
		{Name: "sku_id", NameL: "sku_id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt},
		{Name: "region_id", NameL: "region_id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt},
		{Name: "code", NameL: "code", DataType: "varchar", CharacterMaximumLength: 64, DataTypeClass: ColumnDataTypeString},
	}
	meta := &TableMeta{
		Schema:  "inventory",
		Name:    "shipments",
		Rows:    rows,
		Columns: cols,
		Indexes: collections.NewMap[string, *TableIndexMeta](),
	}
	colStats := []*ColumnStats{
		{Name: "id", DataType: "bigint", DistinctCount: rows, AvgLength: 8},
		{Name: "warehouse_id", DataType: "bigint", DistinctCount: 500, AvgLength: 8},
		{Name: "sku_id", DataType: "bigint", DistinctCount: 2000, AvgLength: 8},
		{Name: "region_id", DataType: "bigint", DistinctCount: 20, AvgLength: 8},
		{Name: "code", DataType: "varchar", DistinctCount: 10000, AvgLength: 24},
	}
	samples := []*PageSample{
		{
			PageNumber: 1,
			Rows: []map[string]any{
				{"id": int64(1), "warehouse_id": int64(10), "sku_id": int64(101), "region_id": int64(1), "code": "ABCDEFGHIJKLMNOPQRSTUVWX"},
				{"id": int64(2), "warehouse_id": int64(10), "sku_id": int64(102), "region_id": int64(1), "code": "BBCDEFGHIJKLMNOPQRSTUVWX"},
				{"id": int64(3), "warehouse_id": int64(20), "sku_id": int64(101), "region_id": int64(2), "code": "CBCDEFGHIJKLMNOPQRSTUVWX"},
				{"id": int64(4), "warehouse_id": int64(20), "sku_id": int64(103), "region_id": int64(2), "code": "DBCDEFGHIJKLMNOPQRSTUVWX"},
			},
		},
		{
			PageNumber: 2,
			Rows: []map[string]any{
				{"id": int64(5), "warehouse_id": int64(30), "sku_id": int64(104), "region_id": int64(3), "code": "EBCDEFGHIJKLMNOPQRSTUVWX"},
				{"id": int64(6), "warehouse_id": int64(30), "sku_id": int64(105), "region_id": int64(3), "code": "FBCDEFGHIJKLMNOPQRSTUVWX"},
			},
		},
	}
	stats := &TableStats{
		Database:     "inventory",
		Table:        "shipments",
		TotalRows:    rows,
		TotalPages:   4000,
		SampledPages: len(samples),
		Columns:      colStats,
		columnsMap:   collections.NewMap[string, *ColumnStats](),
		PageSamples:  samples,
	}
	for _, cs := range colStats {
		stats.columnsMap.Set(cs.Name, cs)
	}
	var tableCols []*TableColumnInfo
	for i, c := range cols {
		tableCols = append(tableCols, &TableColumnInfo{Meta: c, Stats: colStats[i]})
	}
	for _, idx := range indexes {
		if idx.Meta != nil {
			meta.Indexes.Set(idx.Meta.Name, idx.Meta)
		}
		if idx.Stats != nil {
			stats.Indexes = append(stats.Indexes, idx.Stats)
		}
	}
	return buildTableInfo(meta, stats, &PageConfig{PageSize: 16384, EstimatedPages: 4000}, tableCols, indexes)
}

func makeCatalogSecondaryIndex(name string, cols []string, leafPages, indexPages int64, treeHeight int,
	isPrimary, isUnique bool, indexType string, fullWidth, prefixOnly bool) *TableIndexInfo {
	meta := &TableIndexMeta{Name: name, Table: "shipments"}
	stats := &IndexStats{
		Name:       name,
		IsPrimary:  isPrimary,
		IsUnique:   isUnique,
		LeafPages:  leafPages,
		IndexPages: indexPages,
		TreeHeight: treeHeight,
	}
	for i, col := range cols {
		meta.Columns = append(meta.Columns, &IndexColMeta{
			IndexName:   name,
			ColumnName:  col,
			ColumnNameL: col,
			IsPrimary:   isPrimary,
			IsUnique:    isUnique,
			SeqInIndex:  i + 1,
			indexType:   indexType,
			fullWidth:   fullWidth,
			prefixOnly:  prefixOnly,
		})
		stats.Columns = append(stats.Columns, &IndexColumn{
			Name:      col,
			NameL:     col,
			Position:  i + 1,
			fullWidth: fullWidth,
		})
	}
	return &TableIndexInfo{Meta: meta, Stats: stats}
}

func TestBuildVirtualIndexReusesSameMultisetCatalogLeafPages(t *testing.T) {
	const totalRows = int64(500000)

	t.Run("permutation of existing full-width btree secondary index reuses observed pages", func(t *testing.T) {
		existing := makeCatalogSecondaryIndex("idx_wh_sku", []string{"warehouse_id", "sku_id"}, 1420, 1435, 3, false, false, "BTREE", true, false)
		info := buildGeometryFixtureTableInfo(totalRows, []*TableIndexInfo{existing})

		perm, err := info.BuildVirtualIndex("shipments", []string{"sku_id", "warehouse_id"}, false)
		if err != nil {
			t.Fatalf("BuildVirtualIndex failed: %v", err)
		}
		if perm.Statistics.LeafPages != 1420 || perm.Statistics.IndexPages != 1435 || perm.Statistics.TreeHeight != 3 {
			t.Fatalf("permuted virtual index geometry = (%d, %d, %d), want (1420, 1435, 3)",
				perm.Statistics.LeafPages, perm.Statistics.IndexPages, perm.Statistics.TreeHeight)
		}
	})

	t.Run("historical snapshot with always-full-width integer columns reuses observed pages", func(t *testing.T) {
		existing := makeCatalogSecondaryIndex("idx_wh_sku", []string{"warehouse_id", "sku_id"}, 1280, 1293, 2, false, false, "", false, false)
		info := buildGeometryFixtureTableInfo(totalRows, []*TableIndexInfo{existing})

		perm, err := info.BuildVirtualIndex("shipments", []string{"sku_id", "warehouse_id"}, false)
		if err != nil {
			t.Fatalf("BuildVirtualIndex failed: %v", err)
		}
		if perm.Statistics.LeafPages != 1280 || perm.Statistics.IndexPages != 1293 || perm.Statistics.TreeHeight != 2 {
			t.Fatalf("historical snapshot permutation geometry = (%d, %d, %d), want (1280, 1293, 2)",
				perm.Statistics.LeafPages, perm.Statistics.IndexPages, perm.Statistics.TreeHeight)
		}
	})

	t.Run("multiple matching catalog indexes pick deterministic maximum leaf pages", func(t *testing.T) {
		idxA := makeCatalogSecondaryIndex("idx_a", []string{"warehouse_id", "sku_id"}, 1200, 1212, 2, false, false, "BTREE", true, false)
		idxB := makeCatalogSecondaryIndex("idx_b", []string{"sku_id", "warehouse_id"}, 1350, 1364, 3, false, false, "BTREE", true, false)

		infoAB := buildGeometryFixtureTableInfo(totalRows, []*TableIndexInfo{idxA, idxB})
		infoBA := buildGeometryFixtureTableInfo(totalRows, []*TableIndexInfo{idxB, idxA})

		permAB, err := infoAB.BuildVirtualIndex("shipments", []string{"sku_id", "warehouse_id"}, false)
		if err != nil {
			t.Fatal(err)
		}
		permBA, err := infoBA.BuildVirtualIndex("shipments", []string{"sku_id", "warehouse_id"}, false)
		if err != nil {
			t.Fatal(err)
		}
		if permAB.Statistics.LeafPages != 1350 || permBA.Statistics.LeafPages != 1350 {
			t.Fatalf("non-deterministic or non-max leaf pages: AB=%d BA=%d, want 1350",
				permAB.Statistics.LeafPages, permBA.Statistics.LeafPages)
		}
	})

	t.Run("nearby counterexamples fall back to sampled formula", func(t *testing.T) {
		baseline := buildGeometryFixtureTableInfo(totalRows, nil)
		formulaInt, err := baseline.BuildVirtualIndex("shipments", []string{"sku_id", "warehouse_id"}, false)
		if err != nil {
			t.Fatal(err)
		}
		formulaStr, err := baseline.BuildVirtualIndex("shipments", []string{"code", "warehouse_id"}, false)
		if err != nil {
			t.Fatal(err)
		}

		cases := []struct {
			name      string
			existing  *TableIndexInfo
			hypCols   []string
			hypUnique bool
			wantLeaf  int64
		}{
			{
				name:      "prefix index cannot supply full-width leaf pages",
				existing:  makeCatalogSecondaryIndex("idx_wh_code_prefix", []string{"warehouse_id", "code"}, 9999, 10100, 3, false, false, "BTREE", false, true),
				hypCols:   []string{"code", "warehouse_id"},
				hypUnique: false,
				wantLeaf:  formulaStr.Statistics.LeafPages,
			},
			{
				name:      "unknown-width varchar in historical snapshot cannot supply full-width leaf pages",
				existing:  makeCatalogSecondaryIndex("idx_wh_code_unknown", []string{"warehouse_id", "code"}, 9999, 10100, 3, false, false, "", false, false),
				hypCols:   []string{"code", "warehouse_id"},
				hypUnique: false,
				wantLeaf:  formulaStr.Statistics.LeafPages,
			},
			{
				name:      "unique catalog index does not match non-unique hypothetical index",
				existing:  makeCatalogSecondaryIndex("uk_wh_sku", []string{"warehouse_id", "sku_id"}, 9999, 10100, 3, false, true, "BTREE", true, false),
				hypCols:   []string{"sku_id", "warehouse_id"},
				hypUnique: false,
				wantLeaf:  formulaInt.Statistics.LeafPages,
			},
			{
				name:      "primary clustered key does not match secondary hypothetical index",
				existing:  makeCatalogSecondaryIndex("PRIMARY", []string{"warehouse_id", "sku_id"}, 9999, 10100, 3, true, true, "BTREE", true, false),
				hypCols:   []string{"sku_id", "warehouse_id"},
				hypUnique: true,
				wantLeaf:  formulaInt.Statistics.LeafPages,
			},
			{
				name:      "hash index does not match btree hypothetical index",
				existing:  makeCatalogSecondaryIndex("idx_hash", []string{"warehouse_id", "sku_id"}, 9999, 10100, 3, false, false, "HASH", true, false),
				hypCols:   []string{"sku_id", "warehouse_id"},
				hypUnique: false,
				wantLeaf:  formulaInt.Statistics.LeafPages,
			},
			{
				name:      "different column multiset does not match",
				existing:  makeCatalogSecondaryIndex("idx_wh_sku_reg", []string{"warehouse_id", "sku_id", "region_id"}, 9999, 10100, 3, false, false, "BTREE", true, false),
				hypCols:   []string{"sku_id", "warehouse_id"},
				hypUnique: false,
				wantLeaf:  formulaInt.Statistics.LeafPages,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				info := buildGeometryFixtureTableInfo(totalRows, []*TableIndexInfo{tc.existing})
				got, err := info.BuildVirtualIndex("shipments", tc.hypCols, tc.hypUnique)
				if err != nil {
					t.Fatal(err)
				}
				if got.Statistics.LeafPages != tc.wantLeaf {
					t.Fatalf("LeafPages = %d, want fallback formula %d (catalog had %d)",
						got.Statistics.LeafPages, tc.wantLeaf, tc.existing.Stats.LeafPages)
				}
			})
		}
	})

	t.Run("BuildAnalysisVirtualIndex reuses observed catalog pages without mutating cache", func(t *testing.T) {
		existing := makeCatalogSecondaryIndex("idx_wh_sku", []string{"warehouse_id", "sku_id"}, 1420, 1435, 3, false, false, "BTREE", true, false)
		info := buildGeometryFixtureTableInfo(totalRows, []*TableIndexInfo{existing})
		cache := NewTableInfoLayeredCache(nil)
		t.Cleanup(cache.Close)
		dbCtx := &DBContext{
			Context:    analysisctx.WithSharedSamples(context.Background()),
			tableCache: cache,
		}
		dbCtx.analysisSnapshots.Store(info, analysisSnapshot{
			relation: relation.Key{Database: "inventory", Table: "shipments"},
			revision: 1,
		})
		first, err := dbCtx.BuildAnalysisVirtualIndex(info, "shipments", []string{"sku_id", "warehouse_id"}, false)
		if err != nil {
			t.Fatal(err)
		}
		second, err := dbCtx.BuildAnalysisVirtualIndex(info, "shipments", []string{"sku_id", "warehouse_id"}, false)
		if err != nil {
			t.Fatal(err)
		}
		if first.Statistics.LeafPages != 1420 || second.Statistics.LeafPages != 1420 {
			t.Fatalf("BuildAnalysisVirtualIndex LeafPages = (%d, %d), want (1420, 1420)",
				first.Statistics.LeafPages, second.Statistics.LeafPages)
		}
		// A unique virtual index on the same columns must NOT inherit non-unique catalog pages from cache.
		uniqueIdx, err := dbCtx.BuildAnalysisVirtualIndex(info, "shipments", []string{"sku_id", "warehouse_id"}, true)
		if err != nil {
			t.Fatal(err)
		}
		if uniqueIdx.Statistics.LeafPages == 1420 {
			t.Fatalf("unique virtual index unexpectedly inherited non-unique catalog LeafPages=1420 via cache")
		}
	})
}

func TestBuildVirtualIndexAvoidsExistingIndexNameCollision(t *testing.T) {
	const totalRows = int64(100000)
	// Existing prefix-only index carries the exact default virtual index name
	// idx_shipments_code_warehouse_id (case-insensitive) plus _2 to exercise chaining.
	prefix1 := makeCatalogSecondaryIndex("IDX_SHIPMENTS_CODE_WAREHOUSE_ID", []string{"code", "warehouse_id"}, 500, 510, 2, false, false, "BTREE", false, false)
	prefix2 := makeCatalogSecondaryIndex("idx_shipments_code_warehouse_id_2", []string{"code"}, 300, 310, 2, false, false, "BTREE", false, false)
	info := buildGeometryFixtureTableInfo(totalRows, []*TableIndexInfo{prefix1, prefix2})

	got, err := info.BuildVirtualIndex("shipments", []string{"code", "warehouse_id"}, false)
	if err != nil {
		t.Fatalf("BuildVirtualIndex failed: %v", err)
	}
	if got.Name != "idx_shipments_code_warehouse_id_3" {
		t.Fatalf("BuildVirtualIndex Name = %q, want %q", got.Name, "idx_shipments_code_warehouse_id_3")
	}

	// BuildAnalysisVirtualIndex shares sample stats via cache but must still
	// return a private non-colliding name.
	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)
	dbCtx := &DBContext{
		Context:    analysisctx.WithSharedSamples(context.Background()),
		tableCache: cache,
	}
	dbCtx.analysisSnapshots.Store(info, analysisSnapshot{
		relation: relation.Key{Database: "inventory", Table: "shipments"},
		revision: 1,
	})
	analysisIdx, err := dbCtx.BuildAnalysisVirtualIndex(info, "shipments", []string{"code", "warehouse_id"}, false)
	if err != nil {
		t.Fatalf("BuildAnalysisVirtualIndex failed: %v", err)
	}
	if analysisIdx.Name != "idx_shipments_code_warehouse_id_3" {
		t.Fatalf("BuildAnalysisVirtualIndex Name = %q, want %q", analysisIdx.Name, "idx_shipments_code_warehouse_id_3")
	}

	// Counterexample: non-colliding columns retain the standard default name unchanged.
	clean, err := info.BuildVirtualIndex("shipments", []string{"warehouse_id", "sku_id"}, false)
	if err != nil {
		t.Fatalf("BuildVirtualIndex clean failed: %v", err)
	}
	if clean.Name != "idx_shipments_warehouse_id_sku_id" {
		t.Fatalf("non-colliding Name = %q, want %q", clean.Name, "idx_shipments_warehouse_id_sku_id")
	}
}
