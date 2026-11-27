package cost

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestInnerHashRecommendationWork(t *testing.T) {
	stmt, root := buildCorrelatedSubqueryTestQuery(t, "SELECT a.id FROM employees a JOIN employees b ON a.id=b.id")
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)
	info := createTestTableInfo("employees", 1000)
	info.Stats.Columns = []*db.ColumnStats{{Name: "id", DataType: "int", DistinctCount: 1000, MinValue: 1, MaxValue: 1000}}
	info.Stats.InitColumnsMap()
	infos := keyedTableInfos(map[string]*db.TableInfo{"employees": info})
	b := NewInternalWhatIfBackend(nil, infos)
	design := NewPhysicalDesign(infos)
	for iteration := 0; iteration < 2; iteration++ {
		classic, err := b.Optimize(context.Background(), query, design, DefaultGlobalOptimizeOptions())
		require.NoError(t, err)
		work, err := b.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, work.Valid)
		require.Equal(t, PlanOperator(PlanHashJoin), work.Root.Operator)
		require.Contains(t, work.Warnings, innerHashWorkWarning)
		probe, build := work.Root.Children[0], work.Root.Children[1]
		model := NewCostContext(nil).Cost
		want := probe.TotalCost + build.TotalCost + float64(probe.OutputRows+build.OutputRows)*model.KeyCompareCost + float64(build.OutputRows)*model.MemoryTempTableRowCost + float64(work.OutputRows)*model.RowEvaluateCost
		require.InDelta(t, want, work.TotalCost, 1e-9, "hash work must consume each input once, not enumerate their Cartesian product")
		require.Equal(t, work.OutputRows, work.Root.CostRows)
		require.Equal(t, classic.OutputRows, work.OutputRows)
		require.Greater(t, classic.TotalCost, work.TotalCost)
	}
	baseline, err := b.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	design.Tables[tableKey("employees")].AddedIndexes = []*db.VirtualIndex{db.NewVirtualIndex("employees", "candidate_id", []string{"id"}, &db.IndexStats{Cardinality: 1000, PrefixCardinalities: []int64{1000}})}
	candidate, err := b.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, candidate.Valid)
	require.Equal(t, baseline.OutputRows, candidate.OutputRows)
	require.LessOrEqual(t, candidate.TotalCost, baseline.TotalCost)
	require.NotEmpty(t, candidate.UsedIndexes)
}

func BenchmarkInnerHashWork(b *testing.B) {
	backend := NewInternalWhatIfBackend(nil, nil)
	probe := &PlanNode{TotalCost: 200, OutputRows: 1000, RowsExamined: 10000}
	build := &PlanNode{TotalCost: 100, OutputRows: 500, RowsExamined: 5000}
	predicates := []LogicalJoinPredicate{{Op: parser.OpEQ}}
	options := RecommendationOptimizeOptions()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		plan := backend.buildInnerHashJoinPlan(probe, build, 1000, 1000, predicates, options)
		if plan.TotalCost <= 0 {
			b.Fatal("hash work must be positive")
		}
	}
}

func TestInnerHashWorkAccountingBoundaries(t *testing.T) {
	b := NewInternalWhatIfBackend(nil, nil)
	model := NewCostContext(nil).Cost
	options := RecommendationOptimizeOptions()
	equality := []LogicalJoinPredicate{{Op: parser.OpEQ}}
	for _, tc := range []struct {
		name                 string
		probe, build, output int64
	}{
		{"ordinary", 100, 50, 25},
		{"double_inputs", 200, 100, 50},
		{"many_to_many", 100, 50, 5000},
		{"empty", 0, 0, 0},
		{"large", math.MaxInt64, math.MaxInt64, math.MaxInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &PlanNode{TotalCost: 10, StartupCost: 1, OutputRows: tc.probe, CostRows: 9000, RowsExamined: tc.probe}
			build := &PlanNode{TotalCost: 20, OutputRows: tc.build, CostRows: 8000, RowsExamined: tc.build, Details: map[string]any{"access_method": string(AccessMethodIndexRangeScan)}}
			plan := b.buildInnerHashJoinPlan(probe, build, tc.output, 7000, equality, options)
			want := 30 + (float64(tc.probe)+float64(tc.build))*model.KeyCompareCost + float64(tc.build)*model.MemoryTempTableRowCost + float64(tc.output)*model.RowEvaluateCost
			require.InDelta(t, want, plan.TotalCost, math.Max(1, want)*1e-12)
			require.Equal(t, tc.output, plan.CostRows, "input prefix counts must not leak into downstream work")
			require.InDelta(t, plan.TotalCost, plan.StartupCost+plan.RunCost, math.Max(1, want)*1e-12)
			require.False(t, math.IsInf(plan.TotalCost, 0) || math.IsNaN(plan.TotalCost))
			require.GreaterOrEqual(t, plan.RowsExamined, int64(0))
			require.Equal(t, int64(9000), probe.CostRows, "shared inputs must not be mutated")
			composite := b.buildInnerHashJoinPlan(probe, build, tc.output, 7000, append(equality, LogicalJoinPredicate{Op: parser.OpNullEQ}), options)
			wantExtra := (float64(tc.probe) + float64(tc.build)) * model.KeyCompareCost
			require.InDelta(t, wantExtra, composite.TotalCost-plan.TotalCost, math.Max(1, want)*1e-12)
		})
	}
	probe := &PlanNode{TotalCost: 10, OutputRows: 100, CostRows: 200}
	build := &PlanNode{TotalCost: 20, OutputRows: 50, CostRows: 80}
	legacy := b.buildHashJoinPlan(probe, build, 25, 40, equality)
	require.Equal(t, legacy, b.buildInnerHashJoinPlan(probe, build, 25, 40, equality, DefaultGlobalOptimizeOptions()))
	mixed := []LogicalJoinPredicate{{Op: parser.OpEQ}, {Op: parser.OpLT}}
	require.Equal(t, b.buildHashJoinPlan(probe, build, 25, 40, mixed), b.buildInnerHashJoinPlan(probe, build, 25, 40, mixed, options))
}

type innerHashJoinTestColumns struct{}

func (innerHashJoinTestColumns) GetTableColumns(_, table string) []string {
	switch strings.ToLower(table) {
	case "shipments":
		return []string{"id", "partner_key", "score", "tag"}
	case "line_items":
		return []string{"id", "item_key", "unit_cost", "tier"}
	default:
		return nil
	}
}

func (innerHashJoinTestColumns) GetPrimaryKeyColumns(_, table string) []string {
	switch strings.ToLower(table) {
	case "shipments", "line_items":
		return []string{"id"}
	default:
		return nil
	}
}

func buildInnerHashJoinTestQuery(t *testing.T, sqlText string) (parser.StmtNode, *explain.VirtualTable) {
	t.Helper()
	stmt, err := parser.ParseOneStmt(sqlText)
	require.NoError(t, err)
	custom := parser.ConvertTiDBStmtToCustom(stmt)
	root, err := explain.NewVirtualTableBuilder().
		WithDefaultDatabase("test").
		WithColumnProvider(innerHashJoinTestColumns{}).
		BuildVirtualTable(custom)
	require.NoError(t, err)
	return custom, root
}

func innerHashJoinTestInfos(scale int64, uniqueInnerKey bool, rareTagRows int64) map[relation.Key]*db.TableInfo {
	shipRows := 2000 * scale
	shipPages := 9 * scale
	shipInfo := createTestTableInfo("shipments", shipRows)
	pageSize := shipInfo.GetPageConfig().GetPageSize()
	shipInfo.Meta.Schema = "test"
	shipInfo.Meta.Engine = "InnoDB"
	shipInfo.Meta.DataLength = shipPages * pageSize
	shipInfo.Stats.Database = "test"
	shipInfo.Stats.TotalPages = shipPages
	shipInfo.Stats.RowsPerPage = shipRows / shipPages
	shipInfo.Stats.BufferPoolSize = 128 << 20
	shipInfo.PageConfig = &db.PageConfig{PageSize: pageSize, DataLength: shipPages * pageSize}
	shipInfo.Columns = []*db.TableColumnInfo{
		{Meta: &db.TableColumnMeta{Name: "id", NameL: "id", PrimaryKey: true, DataType: "int", DataTypeClass: db.ColumnDataTypeInt}},
		{Meta: &db.TableColumnMeta{Name: "partner_key", NameL: "partner_key", DataType: "int", DataTypeClass: db.ColumnDataTypeInt}},
		{Meta: &db.TableColumnMeta{Name: "score", NameL: "score", DataType: "int", DataTypeClass: db.ColumnDataTypeInt}},
		{Meta: &db.TableColumnMeta{Name: "tag", NameL: "tag", IsNullable: true, DataType: "varchar", DataTypeClass: db.ColumnDataTypeString}},
	}
	shipInfo.Stats.Columns = []*db.ColumnStats{
		{Name: "id", DataType: "int", DistinctCount: shipRows, MinValue: int64(1), MaxValue: shipRows},
		{Name: "partner_key", DataType: "int", DistinctCount: 200, MinValue: int64(0), MaxValue: int64(199)},
		{Name: "score", DataType: "int", DistinctCount: 100, MinValue: int64(0), MaxValue: int64(99)},
		{Name: "tag", DataType: "varchar", DistinctCount: shipRows - shipRows/97, NullCount: int(shipRows / 97)},
	}
	shipInfo.Stats.InitColumnsMap()

	populateSampledStats := func(info *db.TableInfo, sampledPages int64) {
		info.Stats.MySQLVersion = util.ParseVersion("8.0.45")
		info.Stats.OptimizerSwitches = db.ParseOptimizerSwitch("batched_key_access=off,hash_join=on,block_nested_loop=on,mrr=on,index_condition_pushdown=on")
		info.Stats.SampledPages = int(sampledPages)
		colMetas := make([]*db.TableColumnMeta, 0, len(info.Columns))
		for _, col := range info.Columns {
			if col != nil && col.Meta != nil {
				colMetas = append(colMetas, col.Meta)
			}
		}
		colStats, histograms := db.CalculateColumnStatsWithHistogram(
			info.Stats.PageSamples, colMetas,
			info.Stats.TotalPages, int64(info.Stats.SampledPages), info.Stats.RowsPerPage,
			db.DefaultHistogramConfig(),
		)
		info.Stats.Columns = colStats
		info.Stats.Histograms = histograms
		info.Stats.InitColumnsMap()
	}

	shipSample := &db.PageSample{}
	shipSampleCount := minInt64(shipRows, 2000)
	shipStride := maxInt64(shipRows/shipSampleCount, 1)
	for idx := int64(0); idx < shipSampleCount; idx++ {
		rowID := idx*shipStride + (idx % shipStride) + 1
		var tagVal any
		switch {
		case rareTagRows > 0 && rowID <= rareTagRows:
			tagVal = "rare-tag"
		case rowID%97 == 0:
			tagVal = nil
		case rowID%3 == 0:
			tagVal = fmt.Sprintf("grp-b-%04d", rowID)
		default:
			tagVal = fmt.Sprintf("grp-a-%04d", rowID)
		}
		shipSample.Rows = append(shipSample.Rows, map[string]any{
			"id":          rowID,
			"partner_key": rowID % 200,
			"score":       rowID % 100,
			"tag":         tagVal,
		})
	}
	shipInfo.Stats.PageSamples = []*db.PageSample{shipSample}
	populateSampledStats(shipInfo, minInt64(shipPages, 20))
	if cs := shipInfo.GetColumnStats("partner_key"); cs != nil {
		cs.DistinctCount = 200
	}

	itemRows := 6000 * scale
	itemPages := 16 * scale
	itemNDV := int64(300)
	if uniqueInnerKey {
		itemNDV = itemRows
	}
	itemInfo := createTestTableInfo("line_items", itemRows)
	itemInfo.Meta.Schema = "test"
	itemInfo.Meta.Engine = "InnoDB"
	itemInfo.Meta.DataLength = itemPages * pageSize
	itemInfo.Stats.Database = "test"
	itemInfo.Stats.TotalPages = itemPages
	itemInfo.Stats.RowsPerPage = itemRows / itemPages
	itemInfo.Stats.BufferPoolSize = 128 << 20
	itemInfo.PageConfig = &db.PageConfig{PageSize: pageSize, DataLength: itemPages * pageSize}
	itemInfo.Columns = []*db.TableColumnInfo{
		{Meta: &db.TableColumnMeta{Name: "id", NameL: "id", PrimaryKey: true, DataType: "int", DataTypeClass: db.ColumnDataTypeInt}},
		{Meta: &db.TableColumnMeta{Name: "item_key", NameL: "item_key", DataType: "int", DataTypeClass: db.ColumnDataTypeInt}},
		{Meta: &db.TableColumnMeta{Name: "unit_cost", NameL: "unit_cost", DataType: "int", DataTypeClass: db.ColumnDataTypeInt}},
		{Meta: &db.TableColumnMeta{Name: "tier", NameL: "tier", DataType: "int", DataTypeClass: db.ColumnDataTypeInt}},
	}

	itemSample := &db.PageSample{}
	itemSampleCount := minInt64(itemRows, 2000)
	itemStride := maxInt64(itemRows/itemSampleCount, 1)
	for idx := int64(0); idx < itemSampleCount; idx++ {
		rowID := idx*itemStride + (idx % itemStride) + 1
		itemKey := rowID % 300
		if uniqueInnerKey {
			itemKey = rowID
		}
		itemSample.Rows = append(itemSample.Rows, map[string]any{
			"id":        rowID,
			"item_key":  itemKey,
			"unit_cost": (rowID / 7) % 50,
			"tier":      rowID%5 + 1,
		})
	}
	itemInfo.Stats.PageSamples = []*db.PageSample{itemSample}
	populateSampledStats(itemInfo, minInt64(itemPages, 20))
	if cs := itemInfo.GetColumnStats("item_key"); cs != nil {
		cs.DistinctCount = itemNDV
		cs.MinValue = int64(0)
		cs.MaxValue = itemNDV - 1
	}

	return keyedTableInfos(map[string]*db.TableInfo{
		"shipments":  shipInfo,
		"line_items": itemInfo,
	})
}

func findScanNodeForTable(node *PlanNode, tableName string) *PlanNode {
	if node == nil {
		return nil
	}
	if len(node.Children) == 0 && strings.EqualFold(fmt.Sprint(node.Details["table"]), tableName) {
		return node
	}
	for _, child := range node.Children {
		if found := findScanNodeForTable(child, tableName); found != nil {
			return found
		}
	}
	return nil
}

func planUsesIndexName(used []IndexRef, name string) bool {
	for _, idx := range used {
		if idx.Name == name {
			return true
		}
	}
	return false
}

func TestInnerHashWorkRejectsHighFanoutNonCoveringRefAndAdoptsSelectiveOrCoveringLookup(t *testing.T) {
	const joinSQL = "SELECT s.id FROM shipments s JOIN line_items l ON l.item_key = s.partner_key WHERE s.tag LIKE 'grp-b%' AND s.score BETWEEN 40 AND 90 AND l.tier = 5 AND l.unit_cost < 18"
	const selectiveSQL = "SELECT s.id FROM shipments s JOIN line_items l ON l.item_key = s.partner_key WHERE s.tag = 'rare-tag' AND l.tier = 5 AND l.unit_cost < 18"
	const branch1SQL = "SELECT s.id FROM shipments s JOIN line_items l ON l.item_key = s.partner_key WHERE s.tag LIKE 'grp-a%' AND s.score > 15 AND l.unit_cost >= 10 AND l.unit_cost < 22"
	const unionSQL = "SELECT COUNT(*) FROM (" + branch1SQL + " UNION " + joinSQL + ") u"

	optimizePair := func(t *testing.T, sqlText string, infos map[relation.Key]*db.TableInfo, added []*db.VirtualIndex) (*QueryPlanEstimate, *QueryPlanEstimate) {
		t.Helper()
		stmt, vt := buildInnerHashJoinTestQuery(t, sqlText)
		query, err := BuildLogicalQuery(stmt, vt)
		require.NoError(t, err)
		backend := NewInternalWhatIfBackend(nil, infos)
		baseDesign := NewPhysicalDesign(infos)
		options := RecommendationOptimizeOptions()
		baseline, err := backend.Optimize(context.Background(), query, baseDesign, options)
		require.NoError(t, err)
		require.True(t, baseline.Valid)

		candDesign := baseDesign.Clone()
		candDesign.Tables[tableKey("line_items")].AddedIndexes = append([]*db.VirtualIndex(nil), added...)
		candidate, err := backend.Optimize(context.Background(), query, candDesign, options)
		require.NoError(t, err)
		require.True(t, candidate.Valid)
		return baseline, candidate
	}

	t.Run("high_fanout_noncovering_rejected_1x", func(t *testing.T) {
		infos := innerHashJoinTestInfos(1, false, 0)
		idx := db.NewVirtualIndex("line_items", "idx_item_key", []string{"item_key"}, &db.IndexStats{
			Cardinality: 300, PrefixCardinalities: []int64{300}, LeafPages: 5, KeyLength: 4,
		})
		baseline, candidate := optimizePair(t, joinSQL, infos, []*db.VirtualIndex{idx})
		require.Equal(t, PlanOperator(PlanHashJoin), baseline.Root.Operator)
		outerScan := findScanNodeForTable(baseline.Root, "shipments")
		require.NotNil(t, outerScan)
		require.GreaterOrEqual(t, outerScan.OutputRows, int64(280))
		require.LessOrEqual(t, outerScan.OutputRows, int64(400))

		require.Equal(t, PlanOperator(PlanHashJoin), candidate.Root.Operator)
		require.Empty(t, candidate.UsedIndexes)
		require.Equal(t, baseline.OutputRows, candidate.OutputRows)
		require.InDelta(t, baseline.TotalCost, candidate.TotalCost, 1e-9)
	})

	t.Run("high_fanout_noncovering_rejected_10x", func(t *testing.T) {
		infos := innerHashJoinTestInfos(10, false, 0)
		idx := db.NewVirtualIndex("line_items", "idx_item_key", []string{"item_key"}, &db.IndexStats{
			Cardinality: 300, PrefixCardinalities: []int64{300}, LeafPages: 50, KeyLength: 4,
		})
		baseline, candidate := optimizePair(t, joinSQL, infos, []*db.VirtualIndex{idx})
		require.Equal(t, PlanOperator(PlanHashJoin), candidate.Root.Operator)
		require.Empty(t, candidate.UsedIndexes)
		require.Equal(t, baseline.OutputRows, candidate.OutputRows)
	})

	t.Run("covering_composite_with_range_suffix_adopted_1x", func(t *testing.T) {
		infos := innerHashJoinTestInfos(1, false, 0)
		idx := db.NewVirtualIndex("line_items", "idx_item_key_cost_tier", []string{"item_key", "unit_cost", "tier"}, &db.IndexStats{
			Cardinality: 6000, PrefixCardinalities: []int64{300, 6000, 6000}, LeafPages: 10, KeyLength: 12,
		})
		baseline, candidate := optimizePair(t, joinSQL, infos, []*db.VirtualIndex{idx})
		require.Equal(t, PlanOperator(PlanNestedLoopJoin), candidate.Root.Operator)
		lookup := findCorrelatedSubqueryTestPlanNode(candidate.Root, PlanParameterizedLookup)
		require.NotNil(t, lookup)
		require.Equal(t, "idx_item_key_cost_tier", lookup.Details["index_used"])
		require.Less(t, candidate.TotalCost, baseline.TotalCost)
		require.Equal(t, baseline.OutputRows, candidate.OutputRows)
	})

	t.Run("unique_inner_noncovering_adopted_counterexample", func(t *testing.T) {
		infos := innerHashJoinTestInfos(1, true, 0)
		idx := db.NewVirtualIndex("line_items", "idx_item_key", []string{"item_key"}, &db.IndexStats{
			IsUnique: true, Cardinality: 6000, PrefixCardinalities: []int64{6000}, LeafPages: 5, KeyLength: 4,
		})
		baseline, candidate := optimizePair(t, joinSQL, infos, []*db.VirtualIndex{idx})
		require.Equal(t, PlanOperator(PlanNestedLoopJoin), candidate.Root.Operator)
		lookup := findCorrelatedSubqueryTestPlanNode(candidate.Root, PlanParameterizedLookup)
		require.NotNil(t, lookup)
		require.Equal(t, "idx_item_key", lookup.Details["index_used"])
		require.Less(t, candidate.TotalCost, baseline.TotalCost)
		require.Equal(t, baseline.OutputRows, candidate.OutputRows)
	})

	t.Run("selective_outer_noncovering_adopted_counterexample", func(t *testing.T) {
		infos := innerHashJoinTestInfos(1, false, 10)
		idx := db.NewVirtualIndex("line_items", "idx_item_key", []string{"item_key"}, &db.IndexStats{
			Cardinality: 300, PrefixCardinalities: []int64{300}, LeafPages: 5, KeyLength: 4,
		})
		baseline, candidate := optimizePair(t, selectiveSQL, infos, []*db.VirtualIndex{idx})
		require.Equal(t, PlanOperator(PlanNestedLoopJoin), candidate.Root.Operator)
		lookup := findCorrelatedSubqueryTestPlanNode(candidate.Root, PlanParameterizedLookup)
		require.NotNil(t, lookup)
		require.Equal(t, "idx_item_key", lookup.Details["index_used"])
		require.Less(t, candidate.TotalCost, baseline.TotalCost)
		require.Equal(t, baseline.OutputRows, candidate.OutputRows)
	})

	t.Run("union_both_adopts_selective_range_only_and_rejects_high_fanout_ref", func(t *testing.T) {
		infos := innerHashJoinTestInfos(1, false, 0)
		idxKey := db.NewVirtualIndex("line_items", "idx_item_key", []string{"item_key"}, &db.IndexStats{
			Cardinality: 300, PrefixCardinalities: []int64{300}, LeafPages: 5, KeyLength: 4,
		})
		idxCost := db.NewVirtualIndex("line_items", "idx_unit_cost", []string{"unit_cost"}, &db.IndexStats{
			Cardinality: 50, PrefixCardinalities: []int64{50}, LeafPages: 5, KeyLength: 4,
		})
		baseline, candidate := optimizePair(t, unionSQL, infos, []*db.VirtualIndex{idxKey, idxCost})
		require.False(t, planUsesIndexName(candidate.UsedIndexes, "idx_item_key"))
		require.True(t, planUsesIndexName(candidate.UsedIndexes, "idx_unit_cost"))

		unionNode := findCorrelatedSubqueryTestPlanNode(candidate.Root, PlanUnionDistinct)
		require.NotNil(t, unionNode)
		require.Len(t, unionNode.Children, 2)
		require.True(t, planUsesIndexName(unionNode.Children[0].UsedIndexes, "idx_unit_cost"))
		require.Empty(t, unionNode.Children[1].UsedIndexes)
		require.Equal(t, int64(1), baseline.OutputRows)
		require.Equal(t, baseline.OutputRows, candidate.OutputRows)
		require.Less(t, candidate.TotalCost, baseline.TotalCost)
	})
}
