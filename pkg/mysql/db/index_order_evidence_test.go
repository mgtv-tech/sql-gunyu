package db

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCatalogKeyWidthPrecedesStatisticalCopy(t *testing.T) {
	info := &TableInfo{Meta: &TableMeta{}}
	for _, tc := range []struct {
		name                                    string
		full, shortened, oldFull, covers, known bool
	}{
		{"current prefix versus stale full", false, true, true, false, true},
		{"current full without old evidence", true, false, false, true, true},
		{"only historical full-width evidence", false, false, true, true, true},
		{"no width information", false, false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			part := &IndexColMeta{ColumnName: "status", fullWidth: tc.full, prefixOnly: tc.shortened}
			index := tableIndexInfo2VirtualIndex(&TableIndexInfo{Meta: &TableIndexMeta{Name: "idx", Columns: []*IndexColMeta{part}}, Stats: &IndexStats{Columns: []*IndexColumn{{Name: "status", fullWidth: tc.oldFull}}}})
			proof := index.PartOrder(0)
			require.Equal(t, tc.known, proof.WidthKnown)
			require.Equal(t, tc.covers, proof.FullWidth)
			require.Equal(t, tc.covers, info.IndexPartCoversValue(index, 0))
		})
	}
}

func TestWithCatalogPartSnapshotRestoresStatsFullWidth(t *testing.T) {
	fullTrue, fullFalse := true, false
	src := &TableIndexInfo{
		Meta: &TableIndexMeta{
			Table: "orders",
			Name:  "idx_status_code",
			Columns: []*IndexColMeta{
				{IndexName: "idx_status_code", ColumnName: "status", ColumnNameL: "status", SeqInIndex: 1},
				{IndexName: "idx_status_code", ColumnName: "code", ColumnNameL: "code", SeqInIndex: 2},
			},
		},
		Stats: &IndexStats{
			Name:                "idx_status_code",
			Cardinality:         5000,
			PrefixCardinalities: []int64{10, 5000},
			Columns: []*IndexColumn{
				{Name: "status", NameL: "status", Position: 1},
				{Name: "code", NameL: "code", Position: 2},
			},
		},
	}

	restored := src.WithCatalogPartSnapshot(map[string]CatalogIndexPart{
		"status": {FullWidth: &fullTrue, Collation: "A", IndexType: "BTREE"},
		"code":   {FullWidth: &fullFalse, Collation: "A", IndexType: "BTREE"},
	})
	require.NotNil(t, restored)
	require.NotNil(t, restored.Stats)

	// Source must remain unmutated.
	require.False(t, src.Meta.Columns[0].fullWidth)
	require.False(t, src.Stats.Columns[0].fullWidth)

	// Both Meta.Columns and Stats.Columns must reflect fullWidth consistently.
	require.True(t, restored.Meta.Columns[0].fullWidth)
	require.True(t, restored.Stats.Columns[0].fullWidth)
	require.False(t, restored.Meta.Columns[1].fullWidth)
	require.True(t, restored.Meta.Columns[1].prefixOnly)
	require.False(t, restored.Stats.Columns[1].fullWidth)

	vi := tableIndexInfo2VirtualIndex(restored)
	require.True(t, vi.HasFullWidthPart(0), "restored full-width part must be visible via IndexStats.HasFullWidthPart")
	require.False(t, vi.HasFullWidthPart(1), "restored prefix-only part must remain non-full-width")

	// reuseKnownPrefixes must reuse catalog prefix cardinality for the full-width
	// leading column while stopping before the prefix-only second column.
	tableStats := &TableStats{
		TotalRows: 10000,
		Indexes:   []*IndexStats{restored.Stats},
	}
	candidate := &IndexStats{PrefixCardinalities: []int64{1, 1}, Cardinality: 1}
	candidate.reuseKnownPrefixes([]string{"status", "code"}, tableStats)
	require.Equal(t, int64(10), candidate.PrefixCardinalities[0], "full-width prefix cardinality must be reused")
	require.Equal(t, int64(1), candidate.PrefixCardinalities[1], "prefix-only column must not be reused as full-width NDV")
}

func TestWithCatalogPartSnapshotPreservesExistingFullWidthAndNormalizesCase(t *testing.T) {
	fullFalse := false
	src := &TableIndexInfo{
		Meta: &TableIndexMeta{
			Table: "orders",
			Name:  "idx_status_code",
			Columns: []*IndexColMeta{
				{IndexName: "idx_status_code", ColumnName: "Status", ColumnNameL: "status", SeqInIndex: 1, fullWidth: true, indexType: "BTREE"},
				{IndexName: "idx_status_code", ColumnName: "Code", ColumnNameL: "code", SeqInIndex: 2, fullWidth: true, indexType: "BTREE"},
			},
		},
		Stats: &IndexStats{
			Name: "idx_status_code",
			Columns: []*IndexColumn{
				{Name: "Status", NameL: "status", Position: 1, fullWidth: true},
				{Name: "Code", NameL: "code", Position: 2, fullWidth: true},
			},
		},
	}

	// Partial snapshot: FullWidth is nil for "STATUS" (only updating direction),
	// while "CODE" explicitly sets FullWidth=false. Mixed-case keys must match.
	restored := src.WithCatalogPartSnapshot(map[string]CatalogIndexPart{
		"STATUS": {Collation: "D"},
		"CODE":   {FullWidth: &fullFalse, Collation: "A"},
	})
	require.NotNil(t, restored)

	// "Status" keeps its pre-existing fullWidth and indexType on both Meta and Stats.
	require.True(t, restored.Meta.Columns[0].fullWidth)
	require.False(t, restored.Meta.Columns[0].prefixOnly)
	require.Equal(t, "D", restored.Meta.Columns[0].keyDirection)
	require.Equal(t, "BTREE", restored.Meta.Columns[0].indexType)
	require.True(t, restored.Stats.Columns[0].fullWidth)

	// "Code" explicitly flips to prefix-only on both Meta and Stats.
	require.False(t, restored.Meta.Columns[1].fullWidth)
	require.True(t, restored.Meta.Columns[1].prefixOnly)
	require.Equal(t, "A", restored.Meta.Columns[1].keyDirection)
	require.Equal(t, "BTREE", restored.Meta.Columns[1].indexType)
	require.False(t, restored.Stats.Columns[1].fullWidth)

	vi := tableIndexInfo2VirtualIndex(restored)
	require.Equal(t, IndexPartOrder{WidthKnown: true, FullWidth: true, Direction: "DESC", MethodKnown: true}, vi.PartOrder(0))
	require.True(t, vi.HasFullWidthPart(0))
	require.Equal(t, IndexPartOrder{WidthKnown: true, FullWidth: false, Direction: "ASC", MethodKnown: true}, vi.PartOrder(1))
	require.False(t, vi.HasFullWidthPart(1))

	// When Meta had unknown width and only Stats recorded fullWidth=true,
	// a partial direction-only snapshot must not wipe Stats.Columns[i].fullWidth.
	statsOnlySrc := &TableIndexInfo{
		Meta: &TableIndexMeta{
			Table: "orders",
			Name:  "idx_hist",
			Columns: []*IndexColMeta{
				{IndexName: "idx_hist", ColumnName: "Status", SeqInIndex: 1},
			},
		},
		Stats: &IndexStats{
			Name:    "idx_hist",
			Columns: []*IndexColumn{{Name: "Status", Position: 1, fullWidth: true}},
		},
	}
	statsOnlyRestored := statsOnlySrc.WithCatalogPartSnapshot(map[string]CatalogIndexPart{
		"Status": {Collation: "D"},
	})
	require.True(t, statsOnlyRestored.Stats.Columns[0].fullWidth)
	histVI := tableIndexInfo2VirtualIndex(statsOnlyRestored)
	require.Equal(t, IndexPartOrder{WidthKnown: true, FullWidth: true, Direction: "DESC"}, histVI.PartOrder(0))
	require.True(t, histVI.HasFullWidthPart(0))
}

func TestCatalogPartSnapshotPreservesExpressionIndexType(t *testing.T) {
	t.Run("pure functional index roundtrips IndexType via JSON", func(t *testing.T) {
		for _, tc := range []struct {
			indexType string
			unordered bool
		}{
			{"BTREE", false},
			{"HASH", true},
		} {
			t.Run(tc.indexType, func(t *testing.T) {
				orig := &TableIndexInfo{
					Meta: &TableIndexMeta{
						Table: "users",
						Name:  "idx_lower_email",
						Columns: []*IndexColMeta{
							{IndexName: "idx_lower_email", SeqInIndex: 1, isExpression: true, indexType: tc.indexType},
						},
					},
				}
				snap := orig.CatalogPartSnapshot()
				require.NotEmpty(t, snap)
				raw, err := json.Marshal(snap)
				require.NoError(t, err)
				var decoded map[string]CatalogIndexPart
				require.NoError(t, json.Unmarshal(raw, &decoded))

				// Simulate JSON-deserialized TableIndexInfo whose unexported fields are zero.
				bare := &TableIndexInfo{
					Meta: &TableIndexMeta{
						Table: "users",
						Name:  "idx_lower_email",
						Columns: []*IndexColMeta{
							{IndexName: "idx_lower_email", SeqInIndex: 1},
						},
					},
				}
				restored := bare.WithCatalogPartSnapshot(decoded)
				require.Equal(t, tc.indexType, restored.Meta.Columns[0].IndexType())
				require.True(t, restored.Meta.Columns[0].IsExpression())
				vi := tableIndexInfo2VirtualIndex(restored)
				require.Equal(t, IndexPartOrder{
					Expression:  true,
					WidthKnown:  true,
					FullWidth:   false,
					MethodKnown: true,
					Unordered:   tc.unordered,
				}, vi.PartOrder(0))
			})
		}
	})

	t.Run("mixed named and expression index preserves both parts", func(t *testing.T) {
		orig := &TableIndexInfo{
			Meta: &TableIndexMeta{
				Table: "users",
				Name:  "idx_tenant_expr",
				Columns: []*IndexColMeta{
					{IndexName: "idx_tenant_expr", ColumnName: "tenant_id", ColumnNameL: "tenant_id", SeqInIndex: 1, fullWidth: true, keyDirection: "A", indexType: "BTREE"},
					{IndexName: "idx_tenant_expr", SeqInIndex: 2, isExpression: true, indexType: "BTREE"},
				},
			},
		}
		snap := orig.CatalogPartSnapshot()
		bare := &TableIndexInfo{
			Meta: &TableIndexMeta{
				Table: "users",
				Name:  "idx_tenant_expr",
				Columns: []*IndexColMeta{
					{IndexName: "idx_tenant_expr", ColumnName: "tenant_id", ColumnNameL: "tenant_id", SeqInIndex: 1},
					{IndexName: "idx_tenant_expr", SeqInIndex: 2},
				},
			},
		}
		restored := bare.WithCatalogPartSnapshot(snap)
		vi := tableIndexInfo2VirtualIndex(restored)
		require.Equal(t, IndexPartOrder{WidthKnown: true, FullWidth: true, Direction: "ASC", MethodKnown: true}, vi.PartOrder(0))
		require.Equal(t, IndexPartOrder{Expression: true, WidthKnown: true, FullWidth: false, MethodKnown: true}, vi.PartOrder(1))
		require.Equal(t, "BTREE", restored.Meta.Columns[1].IndexType())
	})
}
