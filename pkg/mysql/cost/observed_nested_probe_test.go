package cost

import (
	"context"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

// The census has no tenant link to the middle occurrence.
const nestedProbeEvidenceSQL = `SELECT c.id FROM customers c WHERE c.tenant_id=1001 AND EXISTS
		(SELECT 1 FROM orders o WHERE c.id=o.customer_id AND o.status='PAID' AND EXISTS
		 (SELECT 1 FROM order_items i WHERE o.id=i.order_id AND 9001=i.sku_id)) ORDER BY c.id LIMIT 2`

func setProbePrimaryDirection(t *testing.T, info *db.TableInfo, direction string) {
	t.Helper()
	meta := readOrderTestIndex(t, "PRIMARY", []string{"id"}, []string{direction}, []*bool{nil}, "BTREE").Meta
	info.Meta.Indexes.Set("PRIMARY", meta)
	for _, index := range info.Indexes {
		if index.Stats.IsPrimary {
			index.Meta = meta
		}
	}
}

func newNestedProbeFixture(t *testing.T) (map[string]*db.TableInfo, func(string) (*LogicalQuery, OptimizeOptions), OrderedProbeProfile) {
	t.Helper()
	tables := make(map[string]*db.TableInfo)
	for _, info := range indexmatrix.Infos(indexmatrix.ReviewCasesByPrefix("SQ09-B")[0]) {
		tables[info.Meta.Name] = info
	}
	tables["orders"].Stats.OptimizerSwitches.UseIndexExtensions = true
	setProbePrimaryDirection(t, tables["orders"], "A")
	infos := keyedTableInfos(tables)
	parse := func(s string) (*LogicalQuery, OptimizeOptions) {
		t.Helper()
		stmt := testParseSQLToNode(t, s)
		root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
		require.NoError(t, err)
		q, err := BuildLogicalQuery(stmt, root)
		require.NoError(t, err)
		opts := RecommendationOptimizeOptions()
		opts.PlanConstraints = BuildPlanConstraints(root)
		return q, opts
	}
	profile := OrderedProbeProfile{StatisticsIdentity: OrderedProbeStatisticsIdentity(infos), Required: 2, OuterKey: []string{"id"}, MiddleKey: []string{"id"},
		Full: ProbeWorkCounts{Bindings: 5, Hits: 3, LeafProbes: 8}, Prefix: ProbeWorkCounts{Bindings: 2, Hits: 2, LeafProbes: 4},
		Levels: []ProbeLevel{
			{Relation: relation.Key{Database: indexmatrix.Database, Table: "customers"}, Filters: []ProbeFilter{{Column: "tenant_id", Kind: "integer", Value: "1001"}}},
			{Relation: relation.Key{Database: indexmatrix.Database, Table: "orders"}, Filters: []ProbeFilter{{Column: "status", Kind: "string", Value: "PAID"}}, Links: []ProbeLink{{Column: "customer_id", ParentColumn: "id"}}},
			{Relation: relation.Key{Database: indexmatrix.Database, Table: "order_items"}, Filters: []ProbeFilter{{Column: "sku_id", Kind: "integer", Value: "9001"}}, Links: []ProbeLink{{Column: "order_id", ParentColumn: "id"}}},
		}}
	return tables, parse, profile
}

func TestOrderedProbeRequiresMatchingPopulationAndLookup(t *testing.T) {
	tables, parse, profile := newNestedProbeFixture(t)
	infos := keyedTableInfos(tables)
	const sql = nestedProbeEvidenceSQL
	ctx := &db.DBContext{Context: WithOrderedProbeProfile(context.Background(), profile)}
	b := NewInternalWhatIfBackend(ctx, infos)
	q, opts := parse(sql)
	require.NotNil(t, b.observedNestedPopulation(q, opts))
	for _, repl := range [][2]string{{"9001", "9002"}, {"c.id=o.customer_id", "c.tenant_id=o.tenant_id"}, {"1001", "1002"}, {"'PAID'", "'VOID'"}, {"9001=i.sku_id", "9001=i.sku_id LIMIT 1 OFFSET 1"}, {"c.tenant_id=1001 AND EXISTS", "c.tenant_id=1001 OR EXISTS"}} {
		other, opt := parse(strings.Replace(sql, repl[0], repl[1], 1))
		require.Nil(t, b.observedNestedPopulation(other, opt), repl)
	}
	design := NewPhysicalDesign(infos)
	middle := q.Subqueries[0].Query.Tables[0]
	// Eight first-match probes do not account for all matching leaf rows.
	// Ten eligible middle rows yield four witnesses, seven joined rows and
	// three different outer keys. Two outer bindings suffice for the limit.
	profile.Build = &MaterializeBuildCounts{EligibleRows: 10, MatchingRows: 4, JoinedRows: 7, DistinctKeys: 3}
	withBuild := NewInternalWhatIfBackend(&db.DBContext{Context: WithOrderedProbeProfile(context.Background(), profile)}, infos)
	outerBase, paths, err := withBuild.optimizeSingleTable(context.Background(), q, design, opts)
	require.NoError(t, err)
	driver, ok := withBuild.orderedExistenceDriver(q, design, opts)
	require.True(t, ok)
	observed := withBuild.observedNestedPopulation(q, opts)
	require.NotNil(t, observed)
	base, _ := detachPostFilterRootOperators(outerBase.Root)
	orderDriver, _, _ := withBuild.buildNestedExistsDriver(context.Background(), q, base, q.Subqueries[0], design, opts, observed)
	require.NotNil(t, orderDriver)
	witnesses := orderDriver.Children[0]
	joined, leaf := witnesses.Children[0], witnesses.Children[1]
	// Eight ordered probes can leave orders unvisited or outside the eligible
	// customer set. Charge up to all ten eligible orders, with at most four
	// successful first-match probes even though they produce seven leaf rows.
	require.EqualValues(t, 10, witnesses.Details["executions"])
	require.EqualValues(t, 10, witnesses.RowsExamined-joined.RowsExamined)
	require.EqualValues(t, 4, witnesses.OutputRows)
	require.EqualValues(t, 3, orderDriver.CostRows)
	coefficients := NewCostContext(withBuild.DBCtx).Cost
	require.InDelta(t, 10*coefficients.MemoryBlockReadCost+4*coefficients.RowEvaluateCost, witnesses.TotalCost-joined.TotalCost, 1e-8)
	require.Equal(t, "existing_item_order_sku", leaf.UsedIndexes[0].Name)
	withoutBuild, _, _ := b.buildNestedExistsDriver(context.Background(), q, base, q.Subqueries[0], design, opts, b.observedNestedPopulation(q, opts))
	require.NotNil(t, withoutBuild)
	require.Greater(t, withoutBuild.Children[0].Children[1].TotalCost, leaf.TotalCost)
	require.Equal(t, withoutBuild.Children[0].Children[0].TotalCost, joined.TotalCost, "same customer lookup work")
	plan, err := withBuild.observedMaterializeLookup(context.Background(), q, driver, paths, observed, 2, 0)
	require.NoError(t, err)
	require.NotNil(t, plan)
	require.EqualValues(t, 2, plan.OutputRows)
	join := plan.Children[0]
	require.EqualValues(t, 2, plan.Details["processed_outer_bindings"])
	temp := join.Children[1]
	require.EqualValues(t, PlanSubqueryMaterialize, temp.Operator)
	require.EqualValues(t, 3, temp.OutputRows)
	require.EqualValues(t, 7, temp.Children[0].OutputRows)
	require.EqualValues(t, 10, temp.Children[0].Details["executions"])
	require.EqualValues(t, 6, temp.Children[0].Children[1].Details["observed_empty_lookups"])
	require.GreaterOrEqual(t, plan.StartupCost, temp.TotalCost)
	for _, tc := range []struct {
		order, goal    string
		bindings, rows int64
		exact          bool
	}{
		{"c.id DESC", "2", 4, 2, true}, // Five bindings, three hits; forward hit two was at row two.
		{"c.id", "4", 5, 3, true},
		{"c.tenant_id", "2", 3, 2, false}, // All rows tie; the captured order cannot locate this prefix.
	} {
		variant, options := parse(strings.Replace(sql, "c.id LIMIT 2", tc.order+" LIMIT "+tc.goal, 1))
		_, alternatives, err := withBuild.optimizeSingleTable(context.Background(), variant, design, options)
		require.NoError(t, err)
		access, ok := withBuild.orderedExistenceDriver(variant, design, options)
		require.True(t, ok)
		census := withBuild.observedNestedPopulation(variant, options)
		require.NotNil(t, census)
		requested := int64(2)
		if tc.goal == "4" {
			requested = 4
		}
		alternative, err := withBuild.observedMaterializeLookup(context.Background(), variant, access, alternatives, census, requested, 0)
		require.NoError(t, err)
		require.NotNil(t, alternative)
		require.Equal(t, tc.rows, alternative.OutputRows)
		require.Equal(t, tc.bindings, alternative.Details["processed_outer_bindings"])
		require.Equal(t, tc.exact, alternative.Details["observed_prefix_hits"] != nil)
		require.Equal(t, temp.TotalCost, alternative.Children[0].Children[1].TotalCost)
	}
	// Changing only materialization permission on the same data snapshot
	// must remove this build while retaining the logical population.
	originalSwitches := tables["orders"].Stats.OptimizerSwitches
	tables["orders"].Stats.OptimizerSwitches = db.ParseOptimizerSwitch(enabledExistsStrategies + ",use_index_extensions=on,materialization=off")
	require.NotNil(t, withBuild.observedNestedPopulation(q, opts))
	require.True(t, withBuild.existsEligibility(q, q.Subqueries[0]).incomplete(), "parent and child captures disagree about materialization")
	disabled, err := withBuild.observedMaterializeLookup(context.Background(), q, driver, paths, observed, 2, 0)
	require.NoError(t, err)
	require.Nil(t, disabled)
	tables["orders"].Stats.OptimizerSwitches = originalSwitches
	// Compare the same completed alternative on either side of its cost.
	for _, extra := range []float64{-1, 1} {
		incumbent := *plan
		incumbent.TotalCost += extra
		estimate := &QueryPlanEstimate{Root: &incumbent}
		require.NoError(t, withBuild.compareObservedMaterialization(context.Background(), q, design, opts, paths, estimate))
		if extra < 0 {
			require.Same(t, &incumbent, estimate.Root)
		} else {
			require.Equal(t, plan.TotalCost, estimate.Root.TotalCost)
			require.Equal(t, plan.RowsExamined, estimate.Root.RowsExamined)
		}
	}
	noLeaf := design.Clone()
	leafTable := q.Subqueries[0].Query.Subqueries[0].Query.Tables[0]
	noLeaf.Tables[logicalRelationKey(leafTable)].RemovedIndexes["existing_item_order_sku"] = true
	driver.design = noLeaf
	unavailable, err := withBuild.observedMaterializeLookup(context.Background(), q, driver, paths, observed, 2, 0)
	require.NoError(t, err)
	require.Nil(t, unavailable)
	lookup := func(cols []string) bool {
		key, err := tables["orders"].BuildVirtualIndex("orders", cols, false)
		require.NoError(t, err)
		design.Tables[logicalRelationKey(middle)].AddedIndexes = []*db.VirtualIndex{key}
		probe := b.buildExistenceProbe(q.Subqueries[0], q.Tables[0], design, opts, 5)
		require.NotNil(t, probe)
		if len(cols) == 2 {
			leaf := q.Subqueries[0].Query.Subqueries[0].Query.Tables[0]
			require.NotNil(t, b.observedNestedPopulation(q, opts), "snapshot after building lookup")
			require.True(t, matchesObservedLookup(middle, tables["orders"], profile.Levels[1], probe.lookup, design, opts, []string{"id"}, true), "middle %v, %v, extensions %v", probe.lookup.UsedIndexes, probe.lookup.Details, tables["orders"].Stats.OptimizerSwitches)
			require.True(t, matchesObservedLookup(leaf, tables["order_items"], profile.Levels[2], probe.child.lookup, design, opts, []string{"id"}, false), "leaf %v, %v", probe.child.lookup.UsedIndexes, probe.child.lookup.Details)
		}
		return b.matchesObservedNestedLookups(q, design, opts, probe, b.observedNestedPopulation(q, opts))
	}
	require.True(t, lookup([]string{"customer_id", "status"}))
	require.False(t, lookup([]string{"customer_id", "status", "priority"}), "unbound order key changes the first witness")
	plain := NewInternalWhatIfBackend(nil, infos)
	require.NotEqual(t, plain.optimizationCacheKey(q, design, opts), b.optimizationCacheKey(q, design, opts))
	require.NotEqual(t, AnalysisTableStatsVersion(nil, infos), AnalysisTableStatsVersion(ctx, infos))
	// Backends support independent optimizations against refreshed caller
	// inputs. A per-call fingerprint must never outlive this root Optimize.
	require.True(t, lookup([]string{"customer_id", "status"}))
	oldPlan, err := b.Optimize(context.Background(), q, design, opts)
	require.NoError(t, err)
	require.Equal(t, profile.Full.Hits, oldPlan.Root.Children[0].OutputRows)
	tables["order_items"].Meta.Version++
	newPlan, err := b.Optimize(context.Background(), q, design, opts)
	require.NoError(t, err)
	require.NotEqual(t, profile.Full.Hits, newPlan.Root.Children[0].OutputRows)
	profile.StatisticsIdentity = "other capture"
	stale := NewInternalWhatIfBackend(&db.DBContext{Context: WithOrderedProbeProfile(context.Background(), profile)}, infos)
	require.Nil(t, stale.observedNestedPopulation(q, opts))
}

func TestOrderedProbeEvidenceScopes(t *testing.T) {
	tables, parse, profile := newNestedProbeFixture(t)
	infos := keyedTableInfos(tables)
	const sql = nestedProbeEvidenceSQL
	// One qualifying middle row for each outer key. Only keys 1,
	// 9999, and 10000 have a matching leaf. Enumerate the captured work.
	profile.Full, profile.Prefix = ProbeWorkCounts{}, ProbeWorkCounts{}
	for id := 1; id <= 10000; id++ {
		profile.Full.Bindings++
		profile.Full.LeafProbes++
		if id == 1 || id >= 9999 {
			profile.Full.Hits++
		}
		if profile.Prefix.Hits < profile.Required {
			profile.Prefix = profile.Full
		}
	}
	ctx := &db.DBContext{Context: WithOrderedProbeProfile(context.Background(), profile)}
	b := NewInternalWhatIfBackend(ctx, infos)

	for _, tc := range []struct {
		name, order, goal       string
		rows, bindings          int64
		exactRank, recordedWork bool
	}{
		{"recorded prefix", "c.id", "2", 2, 9999, true, true},
		{"redundant tie breaker after unique key", "c.id, c.tenant_id", "2", 2, 9999, true, true},
		{"nonunique key", "c.tenant_id", "2", 2, 5001, false, false},
		{"insufficient total hits", "c.id", "4", 3, 10000, true, true},
		{"offset counts against total", "c.id", "2 OFFSET 2", 1, 10000, true, true},
		{"reverse order", "c.id DESC", "2", 2, 2, true, false},
		{"only one possible earlier reverse rank", "c.id DESC", "1", 1, 1, true, false},
		{"unrecorded earlier prefix", "c.id", "1", 1, 5000, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, opts := parse(strings.Replace(sql, "c.id LIMIT 2", tc.order+" LIMIT "+tc.goal, 1))
			for _, cols := range [][]string{{"customer_id", "status"}, {"customer_id", "status", "priority"}} {
				t.Run(strings.Join(cols, "_"), func(t *testing.T) {
					design := NewPhysicalDesign(infos)
					key, err := tables["orders"].BuildVirtualIndex("orders", cols, false)
					require.NoError(t, err)
					design.Tables[logicalRelationKey(q.Subqueries[0].Query.Tables[0])].AddedIndexes = []*db.VirtualIndex{key}
					p, err := b.Optimize(context.Background(), q, design, opts)
					require.NoError(t, err)
					require.True(t, p.Valid, "%v", p.Unsupported)
					require.Equal(t, tc.rows, p.OutputRows)
					full := p.Root.Children[0]
					require.Equal(t, profile.Full.Hits, full.OutputRows)
					require.Equal(t, profile.Full.Hits, planCostRows(full))
					require.Equal(t, parameterizedExistenceStrategy, full.Details["strategy"])
					require.Equal(t, tc.bindings, p.Root.Details["processed_outer_bindings"])
					require.Equal(t, tc.exactRank, p.Root.Details["observed_prefix_hits"] != nil)
					if len(cols) == 2 && tc.recordedWork {
						require.NotContains(t, p.Warnings, estimatedCensusLookupWarning)
						require.Equal(t, tc.bindings, p.Root.Details["observed_leaf_probes"])
					} else {
						require.NotContains(t, p.Root.Details, "observed_leaf_probes")
					}
					// All legal blocking paths must consume their inputs to produce the same three matches.
					blocked, err := b.Optimize(context.Background(), q, NewPhysicalDesign(infos), opts)
					require.NoError(t, err)
					require.True(t, blocked.Valid)
					require.Equal(t, tc.rows, blocked.OutputRows)
					require.Equal(t, profile.Full.Hits, blocked.Root.Children[0].OutputRows)
				})
			}
		})
	}
	for _, changedPredicate := range []string{"9002=i.sku_id", "i.sku_id IS NULL"} {
		change, opt := parse(strings.Replace(sql, "9001=i.sku_id", changedPredicate, 1))
		design := NewPhysicalDesign(infos)
		got, err := b.Optimize(context.Background(), change, design, opt)
		require.NoError(t, err)
		plain, err := NewInternalWhatIfBackend(nil, infos).Optimize(context.Background(), change, design, opt)
		require.NoError(t, err)
		require.Equal(t, plain.Valid, got.Valid)
		require.Equal(t, plain.OutputRows, got.OutputRows)
		require.Equal(t, plain.PlanDigest, got.PlanDigest)
		require.Equal(t, plain.TotalCost, got.TotalCost)
	}
}

func TestObservedLookupRequiresAscendingWitnessOrder(t *testing.T) {
	for _, tc := range []struct {
		name, primary, declared, designPrimary string
		exact                                  bool
	}{
		{"implicit ascending", "A", "", "", true},
		{"implicit descending", "D", "", "", false},
		{"implicit unknown", "", "", "", false},
		{"explicit ascending outranks descending clustered key", "D", "A", "", true},
		{"explicit descending", "A", "D", "", false},
		{"hypothetical design has descending clustered key", "A", "", "D", false},
		{"hypothetical design removes clustered key", "A", "", "removed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tables, parse, profile := newNestedProbeFixture(t)
			orders := tables["orders"]
			setProbePrimaryDirection(t, orders, tc.primary)
			infos := keyedTableInfos(tables)
			profile.StatisticsIdentity = OrderedProbeStatisticsIdentity(infos)
			ctx := WithOrderedProbeProfile(context.Background(), profile)
			backend := NewInternalWhatIfBackend(&db.DBContext{Context: ctx}, infos)
			q, opts := parse(nestedProbeEvidenceSQL)
			design := NewPhysicalDesign(infos)
			cols := []string{"customer_id", "status"}
			if tc.declared != "" {
				cols = append(cols, "id")
			}
			key, err := orders.BuildVirtualIndex("orders", cols, false)
			require.NoError(t, err)
			middle := design.Tables[logicalRelationKey(q.Subqueries[0].Query.Tables[0])]
			if tc.designPrimary == "removed" {
				middle.RemovedIndexes["primary"] = true
			} else if tc.designPrimary != "" {
				pk := readOrderTestIndex(t, "PRIMARY", []string{"id"}, []string{tc.designPrimary}, []*bool{nil}, "BTREE")
				for n, index := range middle.ExistingIndexes {
					if index.IsPrimary {
						pk.Stats = index.Statistics
						middle.ExistingIndexes[n] = db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{pk})[0]
					}
				}
			}
			if tc.declared != "" {
				fullWidth := true
				captured := readOrderTestIndex(t, key.Name, cols, []string{"A", "A", tc.declared}, []*bool{&fullWidth, &fullWidth, &fullWidth}, "BTREE")
				captured.Stats = key.Statistics
				middle.ExistingIndexes = append(middle.ExistingIndexes, db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{captured})...)
			} else {
				middle.AddedIndexes = []*db.VirtualIndex{key}
			}
			p, err := backend.Optimize(ctx, q, design, opts)
			require.NoError(t, err)
			require.True(t, p.Valid, "%v", p.Unsupported)
			require.Equal(t, parameterizedExistenceStrategy, p.Root.Children[0].Details["strategy"])
			require.Equal(t, profile.Prefix.Bindings, p.Root.Details["processed_outer_bindings"])
			require.Equal(t, profile.Prefix.Hits, p.Root.Details["observed_prefix_hits"])
			if tc.exact {
				require.Equal(t, profile.Prefix.LeafProbes, p.Root.Details["observed_leaf_probes"])
			} else {
				require.NotContains(t, p.Root.Details, "observed_leaf_probes")
				require.Contains(t, p.Warnings, estimatedCensusLookupWarning)
			}
		})
	}
}

func TestOrderedCensusPricesOrdinaryDependentCandidate(t *testing.T) {
	tables, parse, profile := newNestedProbeFixture(t)
	for _, info := range tables {
		info.Stats.OptimizerSwitches = db.ParseOptimizerSwitch("semijoin=off,use_index_extensions=on")
	}
	infos := keyedTableInfos(tables)
	profile.StatisticsIdentity = OrderedProbeStatisticsIdentity(infos)
	profile.Full = ProbeWorkCounts{Bindings: 10000, Hits: 3, LeafProbes: 10000}
	profile.Prefix = ProbeWorkCounts{Bindings: 9999, Hits: 2, LeafProbes: 9999}
	ctx := WithOrderedProbeProfile(context.Background(), profile)
	b := NewInternalWhatIfBackend(&db.DBContext{Context: ctx}, infos)
	for _, tc := range []struct {
		order    string
		bindings int64
		sort     bool
	}{
		{"c.id", 9999, false}, {"c.id DESC", 2, false}, {"c.email", 10000, true},
	} {
		t.Run(tc.order, func(t *testing.T) {
			q, opts := parse(strings.Replace(nestedProbeEvidenceSQL, "ORDER BY c.id", "ORDER BY "+tc.order, 1))
			p, err := b.Optimize(ctx, q, NewPhysicalDesign(infos), opts)
			require.NoError(t, err)
			require.True(t, p.Valid)
			root := p.Root.Children[0]
			if tc.sort {
				require.Equal(t, PlanSort, root.Operator)
				require.Equal(t, root.RowsExamined, p.Root.RowsExamined)
				root = root.Children[0]
			} else {
				require.Equal(t, tc.bindings, p.Root.Details["processed_outer_bindings"])
			}
			require.Equal(t, "DEPENDENT_EXISTS", root.Details["strategy"])
			require.Equal(t, profile.Full.Bindings, root.Details["executions"])
			require.Equal(t, profile.Full.Hits, root.OutputRows)
			outer, inner := root.Children[0], root.Children[1]
			require.InDelta(t, outer.TotalCost+float64(profile.Full.Bindings)*inner.TotalCost, root.TotalCost, 1e-6)
			require.Equal(t, outer.RowsExamined+profile.Full.Bindings*inner.RowsExamined, root.RowsExamined)
			require.GreaterOrEqual(t, p.RowsExamined, tc.bindings*inner.RowsExamined)
			require.NotContains(t, p.Root.Details, "observed_leaf_probes")
		})
	}
	t.Run("empty full population without an ordered LIMIT", func(t *testing.T) {
		profile.Full, profile.Prefix = ProbeWorkCounts{}, ProbeWorkCounts{}
		ctx := WithOrderedProbeProfile(context.Background(), profile)
		backend := NewInternalWhatIfBackend(&db.DBContext{Context: ctx}, infos)
		base := strings.Replace(nestedProbeEvidenceSQL, "ORDER BY c.id LIMIT 2", "", 1)
		for _, force := range []bool{false, true} {
			sql := base
			if force {
				sql = strings.Replace(base, "customers c", "customers c FORCE INDEX (PRIMARY)", 1)
			}
			q, opts := parse(sql)
			plan, err := backend.Optimize(ctx, q, NewPhysicalDesign(infos), opts)
			require.NoError(t, err)
			require.True(t, plan.Valid)
			require.Zero(t, plan.OutputRows)
			require.Equal(t, int64(0), plan.Root.Details["executions"])
			require.Len(t, plan.Root.Children, 1)
			outer := plan.Root.Children[0]
			require.Equal(t, outer.TotalCost, plan.TotalCost)
			require.Equal(t, outer.RowsExamined, plan.RowsExamined)
			if force {
				require.Greater(t, plan.RowsExamined, int64(1))
			} else {
				require.EqualValues(t, 1, plan.RowsExamined)
			}
		}
	})
}

func TestCensusMatchesLogicalIdentityIndependentlyOfInnerStorage(t *testing.T) {
	tables, parse, profile := newNestedProbeFixture(t)
	outer, middle := tables["customers"], tables["orders"]
	middle.Meta.Engine = "MyISAM"
	profile.OuterKey, profile.MiddleKey = []string{"email"}, []string{"priority"}
	fullWidth := true
	idx := readOrderTestIndex(t, "unique_email", []string{"email"}, []string{"A"}, []*bool{&fullWidth}, "BTREE")
	idx.Meta.Table = outer.Meta.Name
	idx.Meta.Columns[0].IsUnique = true
	outer.Indexes = append(outer.Indexes, idx)
	infos := keyedTableInfos(tables)
	q, opts := parse(strings.Replace(nestedProbeEvidenceSQL, "ORDER BY c.id", "ORDER BY c.email", 1))
	for _, tc := range []struct{ nullable, unique, match bool }{{false, true, true}, {true, true, false}, {false, false, false}} {
		outer.GetColumn("email").IsNullable = tc.nullable
		idx.Meta.Columns[0].IsUnique = tc.unique
		profile.StatisticsIdentity = OrderedProbeStatisticsIdentity(infos)
		ctx := WithOrderedProbeProfile(context.Background(), profile)
		b := NewInternalWhatIfBackend(&db.DBContext{Context: ctx}, infos)
		require.Equal(t, tc.match, b.observedNestedPopulation(q, opts) != nil)
		if tc.match {
			result, err := b.Optimize(ctx, q, NewPhysicalDesign(infos), opts)
			require.NoError(t, err)
			require.True(t, result.Valid)
			require.Equal(t, profile.Full.Hits, result.Root.Children[0].OutputRows)
			require.NotContains(t, result.Root.Details, "observed_leaf_probes")
		}
	}
}

func TestObservedMaterializationUsesLocalIndexAndRejectsExternalOnlyRef(t *testing.T) {
	tables, parse, profile := newNestedProbeFixture(t)
	infos := keyedTableInfos(tables)
	profile.Build = &MaterializeBuildCounts{EligibleRows: 10, MatchingRows: 4, JoinedRows: 7, DistinctKeys: 3}
	ctx := &db.DBContext{Context: WithOrderedProbeProfile(context.Background(), profile)}
	b := NewInternalWhatIfBackend(ctx, infos)
	q, opts := parse(nestedProbeEvidenceSQL)
	middle := q.Subqueries[0].Query.Tables[0]

	materialize := func(t *testing.T, design *PhysicalDesign) *PlanNode {
		t.Helper()
		_, paths, err := b.optimizeSingleTable(context.Background(), q, design, opts)
		require.NoError(t, err)
		driver, ok := b.orderedExistenceDriver(q, design, opts)
		require.True(t, ok)
		observed := b.observedNestedPopulation(q, opts)
		require.NotNil(t, observed)
		plan, err := b.observedMaterializeLookup(context.Background(), q, driver, paths, observed, 2, 0)
		require.NoError(t, err)
		return plan
	}

	baselineDesign := NewPhysicalDesign(infos)
	baselinePlan := materialize(t, baselineDesign)
	require.NotNil(t, baselinePlan)
	require.Equal(t, "MATERIALIZE_LOOKUP", baselinePlan.Children[0].Details["strategy"])
	require.EqualValues(t, 2, baselinePlan.OutputRows)
	require.EqualValues(t, 3, baselinePlan.Children[0].Children[1].OutputRows)
	require.EqualValues(t, 7, baselinePlan.Children[0].Children[1].Children[0].OutputRows)
	require.EqualValues(t, 10, baselinePlan.Children[0].Children[1].Children[0].Details["executions"])

	t.Run("adding local filter index keeps materialization and does not increase cost", func(t *testing.T) {
		withLocal := baselineDesign.Clone()
		statusKey, err := tables["orders"].BuildVirtualIndex("orders", []string{"status"}, false)
		require.NoError(t, err)
		withLocal.Tables[logicalRelationKey(middle)].AddedIndexes = []*db.VirtualIndex{statusKey}

		localPlan := materialize(t, withLocal)
		require.NotNil(t, localPlan, "adding orders(status) must not drop MATERIALIZE_LOOKUP")
		require.Equal(t, "MATERIALIZE_LOOKUP", localPlan.Children[0].Details["strategy"])
		require.Equal(t, baselinePlan.OutputRows, localPlan.OutputRows)
		temp := localPlan.Children[0].Children[1]
		require.EqualValues(t, 3, temp.OutputRows)
		require.EqualValues(t, 7, temp.Children[0].OutputRows)
		require.EqualValues(t, 10, temp.Children[0].Details["executions"])
		require.LessOrEqual(t, localPlan.TotalCost, baselinePlan.TotalCost)
		// Verify the build side can use the local ref index when cheaper, or keep the full scan.
		buildAccess := temp.Children[0].Children[0]
		require.Empty(t, buildAccess.Properties.ParameterizedBy)
	})

	t.Run("index led by unbound outer column cannot be used as independent ref", func(t *testing.T) {
		withExternalOnly := baselineDesign.Clone()
		extKey, err := tables["orders"].BuildVirtualIndex("orders", []string{"customer_id"}, false)
		require.NoError(t, err)
		withExternalOnly.Tables[logicalRelationKey(middle)].AddedIndexes = []*db.VirtualIndex{extKey}

		extPlan := materialize(t, withExternalOnly)
		require.NotNil(t, extPlan, "full scan must remain available when index only matches unbound outer column")
		buildAccess := extPlan.Children[0].Children[1].Children[0].Children[0]
		method, _ := buildAccess.Details["access_method"].(string)
		require.NotEqual(t, string(AccessMethodIndexRef), method)
		require.NotEqual(t, string(AccessMethodIndexEqRef), method)
		require.Empty(t, buildAccess.Properties.ParameterizedBy)
	})
}

func TestObservedMaterializationTempTableHeapBoundaryAndInterval(t *testing.T) {
	const distinctKeys = int64(4096)
	const joinedRows = int64(8192)
	const keyWidth = uint64(8) // orders.customer_id is BIGINT NOT NULL
	const stateBytes = uint64(distinctKeys) * keyWidth

	tables, parse, profile := newNestedProbeFixture(t)
	profile.Full = ProbeWorkCounts{Bindings: 100, Hits: 40, MiddleMisses: 60, LeafProbes: 40}
	profile.Prefix = ProbeWorkCounts{Bindings: 10, Hits: 2, MiddleMisses: 8, LeafProbes: 2}
	profile.Build = &MaterializeBuildCounts{
		EligibleRows: joinedRows,
		MatchingRows: joinedRows,
		JoinedRows:   joinedRows,
		DistinctKeys: distinctKeys,
	}
	q, opts := parse(nestedProbeEvidenceSQL)
	rates := NewCostContext(nil).Cost
	keyCost := float64(len(profile.Levels[1].Links)) * rates.KeyCompareCost
	memBuild := rates.MemoryTempTableCreateCost + float64(joinedRows)*keyCost + float64(distinctKeys)*rates.MemoryTempTableRowCost
	diskBuild := rates.DiskTempTableCreateCost + float64(joinedRows)*keyCost + float64(distinctKeys)*rates.DiskTempTableRowCost
	memProbe := float64(profile.Prefix.Bindings)*keyCost + float64(profile.Prefix.Hits)*rates.MemoryTempTableRowCost
	diskProbe := float64(profile.Prefix.Bindings)*keyCost + float64(profile.Prefix.Hits)*rates.DiskTempTableRowCost

	for _, tc := range []struct {
		name                         string
		heap                         uint64
		wantStorage                  string
		wantBuildLower, wantBuildUpp float64
		wantProbeInterval            bool
	}{
		{"fits", stateBytes + 1024, "MEMORY", memBuild, memBuild, false},
		{"equal", stateBytes, "DISK", diskBuild, diskBuild, false},
		{"spills", stateBytes - 1024, "DISK", diskBuild, diskBuild, false},
		{"uncaptured", 0, "MEMORY_OR_DISK", memBuild, diskBuild, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, table := range tables {
				table.Stats.MaxHeapTableSize = tc.heap
			}
			infos := keyedTableInfos(tables)
			profile.StatisticsIdentity = OrderedProbeStatisticsIdentity(infos)
			ctx := &db.DBContext{Context: WithOrderedProbeProfile(context.Background(), profile)}
			b := NewInternalWhatIfBackend(ctx, infos)
			design := NewPhysicalDesign(infos)
			_, paths, err := b.optimizeSingleTable(context.Background(), q, design, opts)
			require.NoError(t, err)
			driver, ok := b.orderedExistenceDriver(q, design, opts)
			require.True(t, ok)
			observed := b.observedNestedPopulation(q, opts)
			require.NotNil(t, observed)

			plan, err := b.observedMaterializeLookup(context.Background(), q, driver, paths, observed, 2, 0)
			require.NoError(t, err)
			require.NotNil(t, plan)
			temp := plan.Children[0].Children[1]
			require.EqualValues(t, PlanSubqueryMaterialize, temp.Operator)
			require.Equal(t, tc.wantStorage, temp.Details["temp_storage"])
			require.InDelta(t, tc.wantBuildLower, temp.Details["temp_cost_lower"], 1e-6)
			require.InDelta(t, tc.wantBuildUpp, temp.Details["temp_cost_upper"], 1e-6)
			require.InDelta(t, tc.wantBuildUpp, temp.TotalCost-temp.Children[0].TotalCost, 1e-6)
			if tc.wantProbeInterval {
				require.InDelta(t, memProbe, plan.Details["probe_temp_cost_lower"], 1e-6)
				require.InDelta(t, diskProbe, plan.Details["probe_temp_cost_upper"], 1e-6)
			} else {
				require.Nil(t, plan.Details["probe_temp_cost_lower"])
				require.Nil(t, plan.Details["probe_temp_cost_upper"])
			}

			// When compareObservedMaterialization keeps incumbent (incumbent cost is
			// between candidate's lower and upper bounds), incumbent must preserve
			// candidate's lower bound via competing_cost_lower_delta.
			if tc.wantProbeInterval {
				candSlack := (diskBuild - memBuild) + (diskProbe - memProbe)
				incumbent := &PlanNode{
					Operator:   PlanLimit,
					OutputRows: plan.OutputRows,
					TotalCost:  plan.TotalCost - candSlack/2,
					Details:    map[string]any{"count": int64(2), "offset": int64(0)},
				}
				est := &QueryPlanEstimate{Root: incumbent}
				require.NoError(t, b.compareObservedMaterialization(context.Background(), q, design, opts, paths, est))
				require.Same(t, incumbent, est.Root)
				require.InDelta(t, candSlack/2, incumbent.Details["competing_cost_lower_delta"], 1e-6)
			}
		})
	}

	t.Run("materialization-only fingerprint tracks MaxHeapTableSize", func(t *testing.T) {
		for _, table := range tables {
			table.Stats.OptimizerSwitches = db.ParseOptimizerSwitch("semijoin=on,materialization=on,duplicateweedout=off,firstmatch=off,loosescan=off,use_index_extensions=on")
		}
		infos := keyedTableInfos(tables)
		design := NewPhysicalDesign(infos)
		b := NewInternalWhatIfBackend(nil, infos)
		for _, table := range tables {
			table.Stats.MaxHeapTableSize = 16384
		}
		fp1 := b.weedoutInputFingerprint(q, design)
		require.Contains(t, fp1, "mat=8")
		for _, table := range tables {
			table.Stats.MaxHeapTableSize = 32768
		}
		fp2 := b.weedoutInputFingerprint(q, design)
		require.NotEqual(t, fp1, fp2)
	})
}
