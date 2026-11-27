package cost

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/stretchr/testify/require"
)

func TestWeedoutTempWorkAtSessionBoundary(t *testing.T) {
	const probes, distinct, width = int64(8192), int64(4096), int64(8)
	const state = uint64(distinct * width)
	tables, parse, profile := newNestedProbeFixture(t)
	q, opts := parse(nestedProbeEvidenceSQL)
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos)
	profile.Full = ProbeWorkCounts{Bindings: probes, Hits: distinct, LeafProbes: probes}
	profile.Build = &MaterializeBuildCounts{EligibleRows: probes, MatchingRows: probes, JoinedRows: probes, DistinctKeys: distinct}
	rates := NewCostContext(nil).Cost
	memory := rates.MemoryTempTableCreateCost + float64(probes+distinct)*rates.MemoryTempTableRowCost
	disk := rates.DiskTempTableCreateCost + float64(probes+distinct)*rates.DiskTempTableRowCost
	for _, tc := range []struct {
		name         string
		heap         uint64
		lower, upper float64
	}{
		{"fits", state + 1024, memory, memory},
		{"equal", state, disk, disk},
		{"spills", state - 1024, disk, disk},
		{"uncaptured", 0, memory, disk},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, table := range tables {
				require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(`{"MaxHeapTableSize":%d}`, tc.heap)), table.Stats))
			}
			b := NewInternalWhatIfBackend(nil, infos)
			outer := &PlanNode{Operator: PlanTableScan, OutputRows: distinct, CostRows: distinct, TotalCost: 100}
			node, _, _ := b.buildNestedExistsDriver(context.Background(), q, outer, q.Subqueries[0], design, opts, &profile)
			require.NotNil(t, node)
			require.Equal(t, probes, node.Details["input_rows"])
			require.Equal(t, distinct, node.CostRows)
			increment := node.TotalCost - node.Children[0].TotalCost
			t.Logf("middle input=%d distinct=%d rowid_bytes=%d budget=%d local_cost=%.3f expected=[%.3f,%.3f]", probes, distinct, width, tc.heap, increment, tc.lower, tc.upper)
			t.Run("middle", func(t *testing.T) {
				require.InDelta(t, tc.upper, increment, 1e-6)
				require.Equal(t, tc.lower, node.Details["temp_cost_lower"])
				require.Equal(t, tc.upper, node.Details["temp_cost_upper"])
			})
			b2, sq, candidate, _ := looseScanFixture(t, "", "d.age = 2", 50, true)
			info := b2.TableInfos[tableKey("users")]
			info.Meta.Rows, info.Stats.TotalRows = 163840, 163840 // 5% of this population supplies 8192 independent detail probes.
			for _, name := range []string{"id", "city"} {
				col := info.GetColumn(name)
				col.DataType, col.ColumnType = "bigint", "bigint"
			}
			info.GetColumn("id").PrimaryKey = true
			info.Columns = []*db.TableColumnInfo{{Meta: info.GetColumn("id")}}
			require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(`{"MaxHeapTableSize":%d}`, tc.heap)), info.Stats))
			idx, err := info.BuildVirtualIndex("users", []string{"age", "city"}, false)
			require.NoError(t, err)
			candidate.Tables[tableKey("users")].AddedIndexes = append(candidate.Tables[tableKey("users")].AddedIndexes, idx)
			detail := &PlanNode{Operator: PlanIndexScan, RowsExamined: probes, OutputRows: probes, TotalCost: 20, UsedIndexes: []IndexRef{{Name: idx.Name}}, Details: map[string]any{"access_method": string(AccessMethodIndexRef)}}
			independent := b2.buildCorrelatedExistsRangePlan(sq, outer, detail, sq.Subqueries[0], candidate, RecommendationOptimizeOptions())
			require.NotNil(t, independent)
			delta := independent.TotalCost - independent.Children[0].TotalCost
			t.Logf("detail input=%v distinct_upper=%v local_cost=%.3f", independent.Details["input_rows"], independent.CostRows, delta)
			require.Equal(t, node.CostRows, independent.CostRows)
			require.InDelta(t, tc.upper, delta, 1e-6, "same upper population must have the same upper temp cost")
			require.Equal(t, tc.upper, independent.Details["temp_cost_upper"])
		})
	}
}

func TestWeedoutSessionIdentityAndCensus(t *testing.T) {
	tables, parse, profile := newNestedProbeFixture(t)
	query, opts := parse(nestedProbeEvidenceSQL)
	query.Statement.SetText(nestedProbeEvidenceSQL)
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos)
	cache := newContractPlanCache(t, nil)
	keys := map[uint64]string{}
	for _, budget := range []uint64{0, 16384, 32768, 16384} {
		for _, table := range tables {
			table.Stats.MaxHeapTableSize = budget
		}
		// The same observations remain valid across session-budget changes.
		require.Equal(t, profile.StatisticsIdentity, OrderedProbeStatisticsIdentity(infos))
		ctx := WithOrderedProbeProfile(context.Background(), profile)
		b := NewInternalWhatIfBackendWithCache(&db.DBContext{Context: ctx}, infos, cache)
		opts.hasWhereExists = true
		key := b.optimizationCacheKey(query, design, normalizeOptimizeOptions(b.applyOptimizerSwitches(opts)))
		require.NotEmpty(t, key)
		if prev, seen := keys[budget]; seen {
			require.Equal(t, prev, key)
			_, hit := b.planCache.get(key)
			require.True(t, hit)
		} else {
			for _, old := range keys {
				require.NotEqual(t, old, key)
			}
			_, hit := b.planCache.get(key)
			require.False(t, hit)
		}
		keys[budget] = key
		plan, err := b.Optimize(ctx, query, design, opts)
		require.NoError(t, err)
		require.True(t, plan.Valid)
		require.NotNil(t, b.observedNestedPopulation(query, opts))
		base, _, err := b.optimizeSingleTable(ctx, query, design, opts)
		require.NoError(t, err)
		outer, _ := detachPostFilterRootOperators(base.Root)
		flattened, _ := b.mergedExistsCandidates(ctx, query, outer, design, opts)
		require.NotNil(t, flattened)
		require.Equal(t, profile.Full.Hits, flattened.Details["temp_writes_lower"])
		require.Equal(t, profile.Full.Hits, flattened.Details["temp_writes_upper"])
		model := NewCostContext(b.DBCtx).Cost
		n := float64(flattened.Details["input_rows"].(int64) + profile.Full.Hits)
		want := model.MemoryTempTableCreateCost + n*model.MemoryTempTableRowCost
		if budget == 0 {
			want = model.DiskTempTableCreateCost + n*model.DiskTempTableRowCost
		}
		require.InDelta(t, want, flattened.TotalCost-flattened.Children[0].TotalCost, 1e-7)
	}
	tables["orders"].Stats.MaxHeapTableSize = 65536
	offline := NewInternalWhatIfBackend(nil, infos)
	require.Zero(t, offline.weedoutHeapBytes(), "conflicting recorded sessions have no common budget")
	historic := &db.TableStats{}
	require.NoError(t, json.Unmarshal([]byte(`{"Table":"orders"}`), historic))
	require.Zero(t, historic.MaxHeapTableSize)
	data, err := json.Marshal(tables["orders"].Stats)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, historic))
	require.EqualValues(t, 65536, historic.MaxHeapTableSize)
}

func TestWeedoutKeyWidthsAndIntervalComparison(t *testing.T) {
	tables, parse, _ := newNestedProbeFixture(t)
	query, _ := parse(nestedProbeEvidenceSQL)
	outer := query.Tables[0]
	info := tables["customers"]
	design := NewPhysicalDesign(keyedTableInfos(tables))
	table := design.Tables[logicalRelationKey(outer)]
	info.GetColumn("id").DataType = "bigint"
	info.GetColumn("tenant_id").DataType = "int"
	widths := []*bool{nil, nil}
	table.ExistingIndexes = db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{readOrderTestIndex(t, "PRIMARY", []string{"id", "tenant_id"}, []string{"A", "A"}, widths, "BTREE")})
	require.EqualValues(t, 12, weedoutRowIDWidth(info, outer, design))
	info.GetColumn("tenant_id").DataType = "varchar"
	info.GetColumn("tenant_id").CharacterOctetLength = 80
	require.Zero(t, weedoutRowIDWidth(info, outer, design), "unknown prefix width must remain unknown")
	full := true
	widths[1] = &full
	table.ExistingIndexes = db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{readOrderTestIndex(t, "PRIMARY", []string{"id", "tenant_id"}, []string{"A", "A"}, widths, "BTREE")})
	require.EqualValues(t, 90, weedoutRowIDWidth(info, outer, design), "8-byte id plus 80 octets and 2-byte VARCHAR key prefix")
	work := weedoutWork{probes: 8, minKeys: 3, maxKeys: 3}
	charge := work.charge(NewCostContext(nil).Cost)
	other := &PlanNode{Operator: PlanDuplicateWeedout, TotalCost: 10 + charge.upper, Details: map[string]any{}}
	work.record(other.Details, charge)
	competing := &PlanNode{Operator: PlanTableScan, TotalCost: 10 + (charge.lower+charge.upper)/2}
	winner, warnings := chooseWeedoutAlternative(nil, other, competing)
	require.Same(t, competing, winner)
	require.Len(t, warnings, 1)
	competing.TotalCost = 10 + charge.lower - 1
	winner, warnings = chooseWeedoutAlternative(nil, other, competing)
	require.Same(t, competing, winner)
	require.Empty(t, warnings)
}

func TestChooseWeedoutAlternativePreservesCompetingLowerBound(t *testing.T) {
	// Baseline point-estimated plan (500) beats a DuplicateWeedout with
	// interval [100, 650] on conservative upper cost, but must retain the
	// competing lower bound (100) via competing_cost_lower_delta = 400.
	weedout := &PlanNode{
		Operator:  PlanDuplicateWeedout,
		TotalCost: 650,
		Details: map[string]any{
			"temp_cost_lower": 50.0,
			"temp_cost_upper": 600.0,
		},
	}
	dependent := &PlanNode{
		Operator:  PlanCorrelatedSubquery,
		TotalCost: 500,
		Details:   map[string]any{"strategy": "DEPENDENT_EXISTS"},
	}
	winner, warnings := chooseWeedoutAlternative(nil, dependent, weedout)
	require.Same(t, dependent, winner)
	require.Len(t, warnings, 1)
	require.InDelta(t, 400.0, winner.Details["competing_cost_lower_delta"], 1e-9)

	// Multiple competing intervals: retain min_i L_i = min(500, 200, 100) = 100.
	weedoutMid := &PlanNode{
		Operator:  PlanDuplicateWeedout,
		TotalCost: 600,
		Details: map[string]any{
			"temp_cost_lower": 100.0,
			"temp_cost_upper": 500.0,
		},
	}
	dependentMulti := &PlanNode{Operator: PlanCorrelatedSubquery, TotalCost: 500}
	winnerMulti, _ := chooseWeedoutAlternative(nil, dependentMulti, weedoutMid, weedout)
	require.Same(t, dependentMulti, winnerMulti)
	require.InDelta(t, 400.0, winnerMulti.Details["competing_cost_lower_delta"], 1e-9)

	// Counterexample: competing weedout lower bound (550) exceeds winner (500);
	// no competing delta should be recorded.
	nonCrossing := &PlanNode{
		Operator:  PlanDuplicateWeedout,
		TotalCost: 650,
		Details: map[string]any{
			"temp_cost_lower": 500.0,
			"temp_cost_upper": 600.0,
		},
	}
	dependentClean := &PlanNode{Operator: PlanCorrelatedSubquery, TotalCost: 500}
	winnerClean, warningsClean := chooseWeedoutAlternative(nil, dependentClean, nonCrossing)
	require.Same(t, dependentClean, winnerClean)
	require.Empty(t, warningsClean)
	require.Nil(t, winnerClean.Details["competing_cost_lower_delta"])

	// When the winning plan already has an interval [200, 450] and a losing
	// weedout has a lower bound of 100, add only the extra slack (200 - 100 = 100).
	winnerWithInterval := &PlanNode{
		Operator:  PlanDuplicateWeedout,
		TotalCost: 450,
		Details: map[string]any{
			"temp_cost_lower": 100.0,
			"temp_cost_upper": 350.0,
		},
	}
	winnerMerged, _ := chooseWeedoutAlternative(nil, winnerWithInterval, weedout)
	require.Same(t, winnerWithInterval, winnerMerged)
	require.InDelta(t, 100.0, winnerMerged.Details["competing_cost_lower_delta"], 1e-9)
}

func TestWholeQueryInDedupChargesInnerProjection(t *testing.T) {
	tables, parse, _ := newNestedProbeFixture(t)
	q, opts := parse("SELECT c.id FROM customers c WHERE c.id IN (SELECT o.tenant_id FROM orders o)")
	sub := q.Subqueries[0]
	info := tables["orders"]
	info.GetColumn("tenant_id").DataType = "int"
	info.GetColumn("tenant_id").IsNullable = false
	info.GetColumnStats("tenant_id").DistinctCount = 4
	for _, table := range tables {
		table.Stats.MaxHeapTableSize = 16384
	}
	b := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
	outer := &PlanNode{OutputRows: 21, TotalCost: 10, StartupCost: 1}
	inner := &PlanNode{OutputRows: 100, TotalCost: 11}
	plan := b.buildDuplicateWeedoutPlan(outer, inner, sub, opts)
	require.NotNil(t, plan)
	require.Equal(t, "tenant_id", plan.Details["temp_key_column"])
	require.EqualValues(t, 4, plan.Details["temp_key_bytes"])
	require.EqualValues(t, 121, plan.Details["temp_probes"])
	require.Equal(t, "MEMORY", plan.Details["temp_storage"])
	require.EqualValues(t, 4, plan.Details["temp_writes_upper"])
	require.InDelta(t, 21+1+125*0.1, plan.TotalCost, 1e-8)
	require.Equal(t, outer.OutputRows, plan.OutputRows)
	classic := b.buildDuplicateWeedoutPlan(outer, inner, sub, DefaultGlobalOptimizeOptions())
	rates := NewCostContext(nil).Cost
	require.InDelta(t, 21+121*rates.KeyCompareCost+4*rates.RowEvaluateCost, classic.TotalCost, 1e-8)
	require.NotContains(t, classic.Details, "temp_storage")
}

func TestWeedoutCardinalityRangeAndUnknownWidth(t *testing.T) {
	model := NewCostContext(nil).Cost
	work := weedoutWork{probes: 8192, minKeys: 2048, maxKeys: 8192, keyBytes: 8, heapBytes: 32768}
	c := work.charge(model)
	require.Equal(t, "MEMORY_OR_DISK", c.storage)
	require.InDelta(t, model.MemoryTempTableCreateCost+(8192+2048)*model.MemoryTempTableRowCost, c.lower, 1e-9)
	require.InDelta(t, model.DiskTempTableCreateCost+(8192+8192)*model.DiskTempTableRowCost, c.upper, 1e-9)
	work.minKeys, work.maxKeys, work.keyBytes = 2, 2, 0
	c = work.charge(model)
	require.Equal(t, "MEMORY_OR_DISK", c.storage)
	require.InDelta(t, model.MemoryTempTableCreateCost+8194*model.MemoryTempTableRowCost, c.lower, 1e-9)
	require.InDelta(t, model.DiskTempTableCreateCost+8194*model.DiskTempTableRowCost, c.upper, 1e-9)
	work = weedoutWork{probes: math.MaxInt64, minKeys: math.MaxInt64, maxKeys: math.MaxInt64, keyBytes: 3, heapBytes: math.MaxUint64}
	require.Equal(t, "DISK", work.charge(model).storage, "a product larger than uint64 cannot fit")
}

func TestWeedoutColumnWidths(t *testing.T) {
	// Expanded MySQL column type widths for Weedout temp-table budgeting.
	for _, tc := range []struct {
		col  *db.TableColumnMeta
		want uint64
	}{
		{&db.TableColumnMeta{DataType: "bool"}, 1},
		{&db.TableColumnMeta{DataType: "boolean"}, 1},
		{&db.TableColumnMeta{DataType: "enum"}, 2},
		{&db.TableColumnMeta{DataType: "time"}, 3},
		{&db.TableColumnMeta{DataType: "timestamp"}, 4},
		{&db.TableColumnMeta{DataType: "datetime"}, 8},
		{&db.TableColumnMeta{DataType: "set"}, 8},
		{&db.TableColumnMeta{DataType: "decimal", NumericPrecision: 18}, 8},
		{&db.TableColumnMeta{DataType: "decimal", NumericPrecision: 10}, 8},
		{&db.TableColumnMeta{DataType: "bit", NumericPrecision: 16}, 2},
	} {
		require.Equal(t, tc.want, weedoutColumnWidth(tc.col), "type=%s", tc.col.DataType)
	}
}
