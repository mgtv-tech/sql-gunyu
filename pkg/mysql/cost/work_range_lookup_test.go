package cost

import (
	"math"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/stretchr/testify/require"
)

func workRangeTestTableInfo(name string, rows, pages int64) *db.TableInfo {
	info := createTestTableInfo(name, rows)
	info.Stats.TotalPages = pages
	if pages > 0 {
		info.Stats.RowsPerPage = rows / pages
	}
	pageSize := info.GetPageConfig().GetPageSize()
	if info.Meta == nil {
		info.Meta = &db.TableMeta{Name: name, Engine: "InnoDB"}
	}
	info.Meta.DataLength = pages * pageSize
	info.PageConfig = &db.PageConfig{PageSize: pageSize, DataLength: pages * pageSize}
	info.Stats.BufferPoolSize = 128 * 1024 * 1024
	info.Stats.Columns = []*db.ColumnStats{
		{Name: "id", DataType: "int", DistinctCount: rows, MinValue: 1, MaxValue: rows},
		{Name: "metric", DataType: "int", DistinctCount: 50, MinValue: 0, MaxValue: 49},
		{Name: "bucket", DataType: "int", DistinctCount: 5, MinValue: 1, MaxValue: 5},
		{Name: "payload", DataType: "varchar", DistinctCount: rows},
	}
	info.Stats.InitColumnsMap()
	info.Columns = []*db.TableColumnInfo{
		{Meta: &db.TableColumnMeta{Name: "id", NameL: "id", PrimaryKey: true, DataType: "int", DataTypeClass: db.ColumnDataTypeInt}},
		{Meta: &db.TableColumnMeta{Name: "metric", NameL: "metric", DataType: "int", DataTypeClass: db.ColumnDataTypeInt}},
		{Meta: &db.TableColumnMeta{Name: "bucket", NameL: "bucket", DataType: "int", DataTypeClass: db.ColumnDataTypeInt}},
		{Meta: &db.TableColumnMeta{Name: "payload", NameL: "payload", DataType: "varchar", DataTypeClass: db.ColumnDataTypeString}},
	}
	sample := &db.PageSample{}
	sampleRows := rows
	if sampleRows > 2000 {
		sampleRows = 2000
	}
	for i := int64(0); i < sampleRows; i++ {
		sample.Rows = append(sample.Rows, map[string]any{
			"id":      i + 1,
			"metric":  int(i % 50),
			"bucket":  int(i%5 + 1),
			"payload": "val",
		})
	}
	info.Stats.PageSamples = []*db.PageSample{sample}
	return info
}

func TestWorkNonCoveringSecondaryRangeRejectsBroadScanOnSmallInMemoryTable(t *testing.T) {
	info := workRangeTestTableInfo("ledger", 6000, 16)
	secondary := db.NewVirtualIndex("ledger", "idx_metric", []string{"metric"}, &db.IndexStats{
		Cardinality: 50, PrefixCardinalities: []int64{50}, LeafPages: 5, KeyLength: 4,
	})
	infos := TableInfoMap{TableInfos: keyedTableInfos(map[string]*db.TableInfo{"ledger": info})}

	// Selective non-covering range (~20% of rows) should still adopt the index.
	selectiveTable := buildAccessPathTestTable(t, "SELECT payload FROM ledger WHERE metric >= 10 AND metric < 20")
	selectivePaths := EnumerateAccessPaths(nil, []*db.VirtualIndex{secondary}, selectiveTable, infos, &AccessPathOptions{WholeQueryCost: true})
	selectiveBest := BestAccessPath(selectivePaths)
	require.NotNil(t, selectiveBest)
	require.Equal(t, "idx_metric", selectiveBest.IndexUsed)
	require.Equal(t, AccessMethodIndexRangeScan, selectiveBest.AccessMethod)

	// Broad non-covering range (~36% of rows) on a 16-page table must not collapse
	// per-row clustered PK lookup work to TotalPages=16; table scan must win.
	broadTable := buildAccessPathTestTable(t, "SELECT payload FROM ledger WHERE metric < 18")
	broadPaths := EnumerateAccessPaths(nil, []*db.VirtualIndex{secondary}, broadTable, infos, &AccessPathOptions{WholeQueryCost: true})
	broadBest := BestAccessPath(broadPaths)
	require.NotNil(t, broadBest)
	require.Equal(t, AccessMethodTableScan, broadBest.AccessMethod, "36% non-covering secondary range should fall back to table scan")
	require.Empty(t, broadBest.IndexUsed)

	// Logical output rows must remain invariant across candidate access paths.
	var rangePath, scanPath *AccessPathEstimate
	for _, p := range broadPaths {
		if p.IndexUsed == "idx_metric" && p.AccessMethod == AccessMethodIndexRangeScan {
			rangePath = p
		}
		if p.AccessMethod == AccessMethodTableScan {
			scanPath = p
		}
	}
	require.NotNil(t, rangePath)
	require.NotNil(t, scanPath)
	require.Equal(t, scanPath.OutputRows, rangePath.OutputRows)
	require.Greater(t, rangePath.TotalCost, scanPath.TotalCost)
}

func TestWorkNonCoveringSecondaryRangeGeneralizesAcrossScaleAndICP(t *testing.T) {
	info := workRangeTestTableInfo("events_large", 50000, 150)
	idx := db.NewVirtualIndex("events_large", "idx_metric_bucket", []string{"metric", "bucket"}, &db.IndexStats{
		Cardinality: 250, PrefixCardinalities: []int64{50, 250}, LeafPages: 40, KeyLength: 8,
	})
	infos := TableInfoMap{TableInfos: keyedTableInfos(map[string]*db.TableInfo{"events_large": info})}

	// 16% range on a larger table adopts secondary index.
	narrow := buildAccessPathTestTable(t, "SELECT payload FROM events_large WHERE metric < 8")
	narrowBest := BestAccessPath(EnumerateAccessPaths(nil, []*db.VirtualIndex{idx}, narrow, infos, &AccessPathOptions{WholeQueryCost: true}))
	require.Equal(t, "idx_metric_bucket", narrowBest.IndexUsed)

	// 40% range without ICP falls back to table scan.
	wide := buildAccessPathTestTable(t, "SELECT payload FROM events_large WHERE metric < 20")
	wideBest := BestAccessPath(EnumerateAccessPaths(nil, []*db.VirtualIndex{idx}, wide, infos, &AccessPathOptions{WholeQueryCost: true}))
	require.Equal(t, AccessMethodTableScan, wideBest.AccessMethod)

	// ICP reducing clustered lookups strictly reduces non-covering range work and
	// never becomes cheaper than an otherwise identical covering range scan.
	ctx := NewCostContext(nil)
	ctx.wholeQueryCost = true
	noICP := estimateSingleIndexCost80WithOptions(ctx, idx, info, 0.4, 20000, false, false,
		indexAccessCostOptions{RowsAfterICP: 20000, ClusterFactor: 0.75})
	withICP := estimateSingleIndexCost80WithOptions(ctx, idx, info, 0.4, 20000, false, false,
		indexAccessCostOptions{RowsAfterICP: 2000, ICPSelectivity: 0.1, UseICP: true, ClusterFactor: 0.75})
	covering := estimateSingleIndexCost80WithOptions(ctx, idx, info, 0.4, 20000, false, true,
		indexAccessCostOptions{RowsAfterICP: 20000, ClusterFactor: 0.75})

	require.Less(t, withICP.TotalCost, noICP.TotalCost, "ICP must reduce clustered lookup work")
	require.Less(t, covering.TotalCost, withICP.TotalCost, "covering range must strictly dominate non-covering range even with strong ICP")
	require.False(t, math.IsNaN(noICP.TotalCost) || math.IsInf(noICP.TotalCost, 0))
	require.False(t, math.IsNaN(withICP.TotalCost) || math.IsInf(withICP.TotalCost, 0))
	require.False(t, math.IsNaN(covering.TotalCost) || math.IsInf(covering.TotalCost, 0))
}

func TestWorkPrimaryClusteredRangeAndDisplayModeCounterexamples(t *testing.T) {
	info := workRangeTestTableInfo("ledger", 6000, 16)
	primary := db.NewVirtualIndex("ledger", "PRIMARY", []string{"id"}, &db.IndexStats{
		IsPrimary: true, IsUnique: true, Cardinality: 6000, PrefixCardinalities: []int64{6000}, LeafPages: 16, KeyLength: 4,
	})
	secondary := db.NewVirtualIndex("ledger", "idx_metric", []string{"metric"}, &db.IndexStats{
		Cardinality: 50, PrefixCardinalities: []int64{50}, LeafPages: 5, KeyLength: 4,
	})

	workCtx := NewCostContext(nil)
	workCtx.wholeQueryCost = true
	displayCtx := NewCostContext(nil)
	displayCtx.wholeQueryCost = false

	// Counterexample 1: Primary (clustered) range scan must NOT incur per-row
	// secondary-to-PK lookup cost when selecting non-key columns.
	pkRange := estimateSingleIndexCost80WithOptions(workCtx, primary, info, 0.36, 2160, false, false,
		indexAccessCostOptions{RowsAfterICP: 2160, ClusterFactor: 0.0})
	secRange := estimateSingleIndexCost80WithOptions(workCtx, secondary, info, 0.36, 2160, false, false,
		indexAccessCostOptions{RowsAfterICP: 2160, ClusterFactor: 0.75})
	require.Less(t, pkRange.TotalCost, secRange.TotalCost, "clustered PK range must remain cheaper than non-covering secondary range of the same width")

	// Counterexample 2: Display-cost mode (wholeQueryCost=false) must retain
	// historical calibration semantics unchanged.
	displayRange := estimateSingleIndexCost80WithOptions(displayCtx, secondary, info, 0.36, 2160, false, false,
		indexAccessCostOptions{RowsAfterICP: 2160, ClusterFactor: 0.75})
	require.Less(t, displayRange.TotalCost, secRange.TotalCost, "wholeQueryCost mode must charge per-row clustered lookup work without altering display mode")

	// Boundary: overflow-safe LeafPages and zero lookup rows produce finite non-negative cost.
	hugeLeaf := db.NewVirtualIndex("ledger", "idx_huge", []string{"metric"}, &db.IndexStats{
		Cardinality: 50, LeafPages: math.MaxInt64 / 2, KeyLength: 4,
	})
	hugeCost := estimateSingleIndexCost80WithOptions(workCtx, hugeLeaf, info, 0.1, 600, false, false,
		indexAccessCostOptions{RowsAfterICP: 0, ClusterFactor: 0.75}, 3)
	require.Greater(t, hugeCost.TotalCost, 0.0)
	require.False(t, math.IsNaN(hugeCost.TotalCost) || math.IsInf(hugeCost.TotalCost, 0))

	// Disk-bound (in_mem = 0): single-row lookup pays full IOBlockReadCost,
	// better ClusterFactor reduces disk page reads, and per-row probe work
	// separates selective (~20%) from broad (~50%) non-covering ranges.
	diskInfo := workRangeTestTableInfo("disk_ledger", 200000, 10000)
	diskInfo.Stats.BufferPoolSize = 64 * 1024 * 1024 // < 10000 * 16KB (~163MB) => in_mem = 0
	diskIdx := db.NewVirtualIndex("disk_ledger", "idx_metric", []string{"metric"}, &db.IndexStats{
		Cardinality: 50, PrefixCardinalities: []int64{50}, LeafPages: 500, KeyLength: 4,
	})
	singleDisk := workSecondaryLookupCost(workCtx, 1, 1, diskInfo.GetDataLength(), diskInfo.GetBufferPoolSize())
	require.InDelta(t, workCtx.Cost.IOBlockReadCost, singleDisk, 1e-9)

	clustered := estimateSingleIndexCost80WithOptions(workCtx, diskIdx, diskInfo, 0.2, 40000, false, false,
		indexAccessCostOptions{RowsAfterICP: 40000, ClusterFactor: 0.05})
	unclustered := estimateSingleIndexCost80WithOptions(workCtx, diskIdx, diskInfo, 0.2, 40000, false, false,
		indexAccessCostOptions{RowsAfterICP: 40000, ClusterFactor: 0.9})
	require.Less(t, clustered.TotalCost, unclustered.TotalCost, "better cluster factor must reduce disk-bound lookup cost")

	diskScan := estimateTableScanCost80(workCtx, diskInfo, 0.5, 100000)
	diskBroad := estimateSingleIndexCost80WithOptions(workCtx, diskIdx, diskInfo, 0.5, 100000, false, false,
		indexAccessCostOptions{RowsAfterICP: 100000, ClusterFactor: 0.75})
	require.Greater(t, diskBroad.TotalCost, diskScan.TotalCost, "50% non-covering range on disk must lose to full table scan")
}
