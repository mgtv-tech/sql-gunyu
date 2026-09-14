package cost

import (
	"encoding/json"
	"math"
	"testing"

	pginternal "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/internal"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
)

func TestCandidateAvailabilityRetainsCheaperBaselineAccess(t *testing.T) {
	relation := &pgdb.Relation{
		OID: 9001, Schema: "public", Name: "items",
		Pages: 1000, Tuples: 100000,
		Statistics: []pgdb.ColumnStatistics{{Column: "active", AverageWidth: 1}},
	}
	scan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: relation.OID, Schema: relation.Schema, Relation: relation.Name,
		PlanRows: 50000, PlanWidth: 1,
		Conditions: []pgexplain.Condition{{Kind: "Filter", Expression: "active"}},
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{relation}})
	baseline := model.estimate(scan, nil)
	candidate := model.estimate(scan, &candidateReplacement{
		relation: relation,
		design: pgoptimizer.CandidateDesign{
			Name: "idx_items_active", Table: relation.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
			Keys: []pgoptimizer.IndexColumn{{Name: "active"}},
		},
	})
	if baseline.Status != pginternal.StatusEvaluable || candidate.Status != pginternal.StatusEvaluable {
		t.Fatalf("baseline=%#v candidate=%#v", baseline, candidate)
	}
	if candidate.TotalCost != baseline.TotalCost {
		t.Fatalf("an available but more expensive candidate was forced: baseline=%g candidate=%g", baseline.TotalCost, candidate.TotalCost)
	}
}

func TestCatalogProvenEmptyRelationHasZeroScanWork(t *testing.T) {
	relation := &pgdb.Relation{OID: 9000, Schema: "public", Name: "empty_partition", Pages: 0, Tuples: 0}
	scan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: relation.OID, Schema: relation.Schema, Relation: relation.Name,
		PlanRows: 1, PlanWidth: 16, Conditions: []pgexplain.Condition{{Kind: "Filter", Expression: "created_at >= '2026-01-01'::date"}},
	}
	estimate := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{relation}}).estimate(scan, nil)
	if estimate.Status != pginternal.StatusEvaluable || estimate.TotalCost != 0 || estimate.Rows != 1 {
		t.Fatalf("catalog-proven empty relation was treated as missing statistics: %#v", estimate)
	}
}

func TestNativeCalibrationExcludesOnlyDMLTargetIndexScope(t *testing.T) {
	target := &pgdb.Relation{OID: 8997, Schema: "public", Name: "orders"}
	source := &pgdb.Relation{OID: 8998, Schema: "public", Name: "staging"}
	plan := &pgexplain.PlanNode{
		NodeType: "ModifyTable", Operation: "Insert", RelationOID: target.OID, Schema: target.Schema, Relation: target.Name,
		Children: []*pgexplain.PlanNode{{NodeType: "Seq Scan", RelationOID: source.OID, Schema: source.Schema, Relation: source.Name}},
	}
	if comparable, _ := nativeCandidateCalibrationComparable(plan, target); comparable {
		t.Fatal("target-index DML was treated as like-for-like native cost scope")
	}
	if comparable, reason := nativeCandidateCalibrationComparable(plan, source); !comparable || reason != "" {
		t.Fatalf("source read-path index was incorrectly excluded: comparable=%v reason=%q", comparable, reason)
	}
}

func TestMaterializedSharedCTEAggregateCostsProducerOnce(t *testing.T) {
	orders := &pgdb.Relation{
		OID: 8999, Schema: "public", Name: "orders", Pages: 60000, Tuples: 5000000, AllVisiblePages: 60000,
		Statistics: []pgdb.ColumnStatistics{
			{Column: "tenant_id", NDistinct: 20000, AverageWidth: 4},
			{Column: "id", AverageWidth: 8}, {Column: "account_id", AverageWidth: 8},
		},
	}
	producerScan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: orders.OID, Schema: orders.Schema, Relation: orders.Name, Alias: "orders",
		PlanRows: 104, PlanWidth: 16, ParallelAware: true, TotalCost: 137152.67,
		NativeAttrs: map[string]json.RawMessage{"Output": json.RawMessage(`["orders.id", "orders.account_id"]`)},
		Conditions:  []pgexplain.Condition{{Kind: "Filter", Expression: "(orders.tenant_id = 42)"}},
	}
	producer := &pgexplain.PlanNode{
		NodeType: "Gather", ParentRelationship: "InitPlan", PlanRows: 249, PlanWidth: 16, TotalCost: 138177.57,
		NativeAttrs: map[string]json.RawMessage{
			"Workers Planned": json.RawMessage("2"), "Subplan Name": json.RawMessage(`"CTE selected"`),
			"Output": json.RawMessage(`["orders.id", "orders.account_id"]`),
		},
		Children: []*pgexplain.PlanNode{producerScan},
	}
	cteScan := func(alias string) *pgexplain.PlanNode {
		return &pgexplain.PlanNode{NodeType: "CTE Scan", Alias: alias, PlanRows: 249, PlanWidth: 8, TotalCost: 4.98,
			NativeAttrs: map[string]json.RawMessage{"CTE Name": json.RawMessage(`"selected"`)}}
	}
	consumer := &pgexplain.PlanNode{
		NodeType: "Hash Join", PlanRows: 646, PlanWidth: 0, TotalCost: 21.09,
		Children: []*pgexplain.PlanNode{cteScan("s1"), {NodeType: "Hash", PlanRows: 249, TotalCost: 4.98, Children: []*pgexplain.PlanNode{cteScan("s2")}}},
	}
	root := &pgexplain.PlanNode{
		NodeType: "Aggregate", PlanRows: 1, PlanWidth: 8, TotalCost: 138200.28,
		NativeAttrs: map[string]json.RawMessage{"Strategy": json.RawMessage(`"Plain"`), "Output": json.RawMessage(`["count(*)"]`)},
		Children:    []*pgexplain.PlanNode{producer, consumer},
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{orders}})
	baseline := model.estimate(root, nil)
	candidate := model.estimate(root, &candidateReplacement{relation: orders, design: pgoptimizer.CandidateDesign{
		Name: "idx_orders_tenant", Table: orders.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
		Keys: []pgoptimizer.IndexColumn{{Name: "tenant_id"}}, Include: []string{"id", "account_id"},
	}})
	if baseline.Status != pginternal.StatusEvaluable || candidate.Status != pginternal.StatusEvaluable ||
		candidate.TotalCost >= baseline.TotalCost || candidate.TotalCost < 25 || candidate.TotalCost > 50 {
		t.Fatalf("materialized CTE producer was not costed once with stable consumer work: baseline=%#v candidate=%#v", baseline, candidate)
	}
}

func TestCoveringCandidateCollapsesParallelPartialAggregate(t *testing.T) {
	relation := &pgdb.Relation{
		OID: 9002, Schema: "public", Name: "orders",
		Pages: 111111, Tuples: 5000000, AllVisiblePages: 111111,
		Statistics: []pgdb.ColumnStatistics{{Column: "tenant_id", AverageWidth: 8}},
	}
	scan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: relation.OID, Schema: relation.Schema, Relation: relation.Name,
		ParallelAware: true, PlanRows: 104, PlanWidth: 0,
		Conditions: []pgexplain.Condition{{Kind: "Filter", Expression: "tenant_id = 42"}},
	}
	partial := &pgexplain.PlanNode{
		NodeType: "Aggregate", PlanRows: 1, PlanWidth: 8,
		NativeAttrs: map[string]json.RawMessage{
			"Strategy":     json.RawMessage(`"Plain"`),
			"Partial Mode": json.RawMessage(`"Partial"`),
		},
		Children: []*pgexplain.PlanNode{scan},
	}
	gather := &pgexplain.PlanNode{NodeType: "Gather", PlanRows: 2, PlanWidth: 8, Children: []*pgexplain.PlanNode{partial}}
	root := &pgexplain.PlanNode{
		NodeType: "Aggregate", PlanRows: 1, PlanWidth: 8,
		NativeAttrs: map[string]json.RawMessage{
			"Strategy":     json.RawMessage(`"Plain"`),
			"Partial Mode": json.RawMessage(`"Finalize"`),
		},
		Children: []*pgexplain.PlanNode{gather},
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{relation}})
	candidate := model.estimate(root, &candidateReplacement{
		relation: relation,
		design: pgoptimizer.CandidateDesign{
			Name: "idx_orders_tenant", Table: relation.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
			Keys: []pgoptimizer.IndexColumn{{Name: "tenant_id"}},
		},
	})
	if candidate.Status != pginternal.StatusEvaluable {
		t.Fatalf("candidate=%#v", candidate)
	}
	if candidate.Rows != 1 {
		t.Fatalf("candidate aggregate rows=%g want=1", candidate.Rows)
	}
	if candidate.TotalCost >= 12 {
		t.Fatalf("covering candidate retained obsolete parallel/partial overhead: %#v", candidate)
	}
}

func TestOrderedCandidateCompetesWithSortPath(t *testing.T) {
	relation := &pgdb.Relation{
		OID: 9003, Schema: "public", Name: "events",
		Pages: 1000, Tuples: 100000, AllVisiblePages: 1000,
		Statistics: []pgdb.ColumnStatistics{{Column: "created_at", AverageWidth: 8}},
	}
	output, err := json.Marshal([]string{"created_at"})
	if err != nil {
		t.Fatal(err)
	}
	scan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: relation.OID, Schema: relation.Schema, Relation: relation.Name,
		PlanRows: 100000, PlanWidth: 8, NativeAttrs: map[string]json.RawMessage{"Output": output},
	}
	sortNode := &pgexplain.PlanNode{
		NodeType: "Sort", PlanRows: 100000, PlanWidth: 8,
		SortKeys: []pgexplain.SortKey{{Expression: "events.created_at DESC NULLS FIRST"}},
		Children: []*pgexplain.PlanNode{scan},
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{relation}})
	baseline := model.estimate(sortNode, nil)
	matching := model.estimate(sortNode, &candidateReplacement{
		relation: relation,
		design: pgoptimizer.CandidateDesign{
			Name: "idx_events_created_at", Table: relation.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
			Keys: []pgoptimizer.IndexColumn{{Name: "created_at", Direction: pgoptimizer.DirectionDesc, Nulls: pgoptimizer.NullsFirst}},
		},
	})
	if matching.Status != pginternal.StatusEvaluable || matching.TotalCost >= baseline.TotalCost {
		t.Fatalf("ordered candidate did not compete with Sort: baseline=%#v candidate=%#v", baseline, matching)
	}
	mismatched := model.estimate(sortNode, &candidateReplacement{
		relation: relation,
		design: pgoptimizer.CandidateDesign{
			Name: "idx_events_created_at_asc", Table: relation.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
			Keys: []pgoptimizer.IndexColumn{{Name: "created_at", Direction: pgoptimizer.DirectionAsc, Nulls: pgoptimizer.NullsFirst}},
		},
	})
	if mismatched.Status != pginternal.StatusEvaluable || mismatched.TotalCost != baseline.TotalCost {
		t.Fatalf("mismatched ordering changed the retained Sort path: baseline=%#v candidate=%#v", baseline, mismatched)
	}
}

func TestEqualityPrefixCandidateCanProvideSuffixOrdering(t *testing.T) {
	relation := &pgdb.Relation{
		OID: 9004, Schema: "public", Name: "orders", Pages: 1000, Tuples: 100000, AllVisiblePages: 1000,
		Statistics: []pgdb.ColumnStatistics{{Column: "tenant_id", AverageWidth: 8}, {Column: "created_at", AverageWidth: 8}},
	}
	output, err := json.Marshal([]string{"created_at"})
	if err != nil {
		t.Fatal(err)
	}
	build := func(condition string) *pgexplain.PlanNode {
		scan := &pgexplain.PlanNode{
			NodeType: "Seq Scan", RelationOID: relation.OID, Schema: relation.Schema, Relation: relation.Name,
			PlanRows: 100, PlanWidth: 8, NativeAttrs: map[string]json.RawMessage{"Output": output},
			Conditions: []pgexplain.Condition{{Kind: "Filter", Expression: condition}},
		}
		return &pgexplain.PlanNode{
			NodeType: "Sort", PlanRows: 100, PlanWidth: 8,
			SortKeys: []pgexplain.SortKey{{Expression: "orders.created_at DESC NULLS FIRST"}}, Children: []*pgexplain.PlanNode{scan},
		}
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{relation}})
	replacement := &candidateReplacement{
		relation: relation,
		design: pgoptimizer.CandidateDesign{
			Name: "idx_orders_tenant_created", Table: relation.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
			Keys: []pgoptimizer.IndexColumn{
				{Name: "tenant_id", Direction: pgoptimizer.DirectionAsc, Nulls: pgoptimizer.NullsLast},
				{Name: "created_at", Direction: pgoptimizer.DirectionDesc, Nulls: pgoptimizer.NullsFirst},
			},
		},
	}
	equalityPlan := build("orders.tenant_id = 42")
	if columns := equalityColumnsInPlan(equalityPlan.Children[0]); len(columns) != 1 {
		t.Fatalf("parsed equality columns=%v", columns)
	}
	if columns := equalityColumnsInPlan(equalityPlan.Children[0]); !candidateProvidesSortOrder(equalityPlan.SortKeys, replacement.design.Keys, columns) {
		t.Fatalf("equality-constrained candidate order was not recognized: %v", columns)
	}
	equalityBaseline := model.estimate(equalityPlan, nil)
	equalityCandidate := model.estimate(equalityPlan, replacement)
	if equalityCandidate.TotalCost >= equalityBaseline.TotalCost || equalityCandidate.Path == pginternal.PathSort {
		t.Fatalf("equality-constrained prefix did not expose suffix ordering: baseline=%#v candidate=%#v", equalityBaseline, equalityCandidate)
	}
	rangePlan := build("orders.tenant_id >= 42")
	rangeBaseline := model.estimate(rangePlan, nil)
	rangeCandidate := model.estimate(rangePlan, replacement)
	if rangeCandidate.Path != pginternal.PathSort || rangeCandidate.TotalCost >= rangeBaseline.TotalCost {
		t.Fatalf("range-constrained prefix incorrectly removed Sort: baseline=%#v candidate=%#v", rangeBaseline, rangeCandidate)
	}
}

func TestCandidateIndexSizeTracksBTreeTupleStorage(t *testing.T) {
	relation := &pgdb.Relation{
		Tuples:     5000000,
		Statistics: []pgdb.ColumnStatistics{{Column: "id", AverageWidth: 8}},
	}
	stats := estimateCandidateIndex(relation, pgoptimizer.CandidateDesign{Keys: []pgoptimizer.IndexColumn{{Name: "id"}}})
	const observedPG17Pages = 13713.0
	relative := (stats.Pages - observedPG17Pages) / observedPG17Pages
	if relative < 0 {
		relative = -relative
	}
	if relative > 0.03 {
		t.Fatalf("estimated B-tree pages=%g differ from PG17 catalog pages=%g by %.2f%%", stats.Pages, observedPG17Pages, relative*100)
	}
}

func TestCandidateCanSwitchSortedAggregateToHash(t *testing.T) {
	relation := &pgdb.Relation{
		OID: 9005, Schema: "public", Name: "orders", Pages: 111111, Tuples: 5000000, AllVisiblePages: 111111,
		Statistics: []pgdb.ColumnStatistics{{Column: "tenant_id", AverageWidth: 8}, {Column: "status", AverageWidth: 5}},
	}
	output, err := json.Marshal([]string{"status"})
	if err != nil {
		t.Fatal(err)
	}
	scan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: relation.OID, Schema: relation.Schema, Relation: relation.Name,
		PlanRows: 250, PlanWidth: 5, NativeAttrs: map[string]json.RawMessage{"Output": output},
		Conditions: []pgexplain.Condition{{Kind: "Filter", Expression: "orders.tenant_id = 42"}},
	}
	sortNode := &pgexplain.PlanNode{
		NodeType: "Sort", PlanRows: 250, PlanWidth: 5,
		SortKeys: []pgexplain.SortKey{{Expression: "orders.status"}}, Children: []*pgexplain.PlanNode{scan},
	}
	aggregate := &pgexplain.PlanNode{
		NodeType: "Aggregate", PlanRows: 2, PlanWidth: 13,
		NativeAttrs: map[string]json.RawMessage{
			"Strategy": json.RawMessage(`"Sorted"`), "Group Key": json.RawMessage(`["status"]`),
		}, Children: []*pgexplain.PlanNode{sortNode},
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{relation}})
	candidate := model.estimate(aggregate, &candidateReplacement{
		relation: relation,
		design: pgoptimizer.CandidateDesign{
			Name: "idx_orders_tenant", Table: relation.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
			Keys: []pgoptimizer.IndexColumn{{Name: "tenant_id"}}, Include: []string{"status"},
		},
	})
	if candidate.Status != pginternal.StatusEvaluable || candidate.TotalCost >= 13 {
		t.Fatalf("candidate did not select the cheaper in-memory hash aggregate path: %#v", candidate)
	}
}

func TestCandidateBTreeUsesCatalogCorrelation(t *testing.T) {
	build := func(correlation float64, present bool) (*pgdb.Relation, pgoptimizer.CandidateDesign) {
		relation := &pgdb.Relation{
			OID: 9006, Schema: "public", Name: "items", Pages: 1000, Tuples: 100000,
			Statistics: []pgdb.ColumnStatistics{{
				Column: "status", AverageWidth: 5, Correlation: correlation, HasCorrelation: present,
			}},
		}
		return relation, pgoptimizer.CandidateDesign{Keys: []pgoptimizer.IndexColumn{{Name: "status"}}}
	}
	estimate := func(correlation float64, present bool) pginternal.Estimate {
		relation, design := build(correlation, present)
		return pginternal.CostBTreeIndex(pginternal.DefaultSettings(), pginternal.BTreeIndexInput{
			Relation: pginternal.RelationStats{Pages: float64(relation.Pages), Tuples: relation.Tuples},
			Index:    estimateCandidateIndex(relation, design), Selectivity: 0.01, QualOperators: 1,
			Correlation: candidateIndexCorrelation(relation, design),
		})
	}
	missing := estimate(0, false)
	positive := estimate(0.8, true)
	negative := estimate(-0.8, true)
	if missing.Status != pginternal.StatusEvaluable || positive.Status != pginternal.StatusEvaluable || negative.Status != pginternal.StatusEvaluable {
		t.Fatalf("missing=%#v positive=%#v negative=%#v", missing, positive, negative)
	}
	if positive.TotalCost >= missing.TotalCost {
		t.Fatalf("catalog correlation did not reduce heap-page cost: missing=%g correlated=%g", missing.TotalCost, positive.TotalCost)
	}
	if positive.TotalCost != negative.TotalCost {
		t.Fatalf("B-tree correlation sign changed squared I/O interpolation: positive=%g negative=%g", positive.TotalCost, negative.TotalCost)
	}
}

func TestCandidateSelectivityUsesItsOwnANDTerm(t *testing.T) {
	relation := &pgdb.Relation{
		OID: 9007, Schema: "public", Name: "items", Pages: 30693, Tuples: 2000000,
		Statistics: []pgdb.ColumnStatistics{
			{Column: "tenant_id", AverageWidth: 8, NDistinct: 20000},
			{Column: "status", AverageWidth: 5, NDistinct: 2},
		},
	}
	scan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: relation.OID, Schema: relation.Schema, Relation: relation.Name,
		PlanRows: 80, PlanWidth: 8,
		Conditions: []pgexplain.Condition{{Kind: "Filter", Expression: "(tenant_id = 42) AND (status = 'open'::text)"}},
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{relation}})
	baseline := model.estimate(scan, nil)
	estimate := func(column string) pginternal.Estimate {
		return model.estimate(scan, &candidateReplacement{
			relation: relation,
			design: pgoptimizer.CandidateDesign{
				Name: "idx_items_" + column, Table: relation.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
				Keys: []pgoptimizer.IndexColumn{{Name: column}},
			},
		})
	}
	tenant := estimate("tenant_id")
	status := estimate("status")
	if tenant.Status != pginternal.StatusEvaluable || tenant.TotalCost >= baseline.TotalCost {
		t.Fatalf("selective AND term did not expose candidate path: baseline=%#v tenant=%#v", baseline, tenant)
	}
	if status.Status != pginternal.StatusEvaluable || status.TotalCost != baseline.TotalCost {
		t.Fatalf("low-selectivity AND term borrowed combined filter rows: baseline=%#v status=%#v", baseline, status)
	}
}

func TestCandidateCollapsesGatherOverTargetOnlyAppend(t *testing.T) {
	relation := &pgdb.Relation{
		OID: 9008, Schema: "public", Name: "orders", Pages: 111111, Tuples: 5000000, AllVisiblePages: 111111,
		Statistics: []pgdb.ColumnStatistics{{Column: "tenant_id", AverageWidth: 8}},
	}
	output, err := json.Marshal([]string{"id"})
	if err != nil {
		t.Fatal(err)
	}
	scan := func(value int) *pgexplain.PlanNode {
		return &pgexplain.PlanNode{
			NodeType: "Seq Scan", RelationOID: relation.OID, Schema: relation.Schema, Relation: relation.Name,
			PlanRows: 104, PlanWidth: 8, ParallelAware: true,
			NativeAttrs: map[string]json.RawMessage{"Output": output},
			Conditions:  []pgexplain.Condition{{Kind: "Filter", Expression: "tenant_id = " + string(rune('0'+value))}},
		}
	}
	appendNode := &pgexplain.PlanNode{NodeType: "Append", PlanRows: 208, PlanWidth: 8, Children: []*pgexplain.PlanNode{scan(1), scan(2)}}
	gather := &pgexplain.PlanNode{
		NodeType: "Gather", PlanRows: 498, PlanWidth: 8,
		NativeAttrs: map[string]json.RawMessage{"Workers Planned": json.RawMessage("2")}, Children: []*pgexplain.PlanNode{appendNode},
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{relation}})
	candidate := model.estimate(gather, &candidateReplacement{
		relation: relation,
		design: pgoptimizer.CandidateDesign{
			Name: "idx_orders_tenant", Table: relation.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
			Keys: []pgoptimizer.IndexColumn{{Name: "tenant_id"}}, Include: []string{"id"},
		},
	})
	if candidate.Status != pginternal.StatusEvaluable || candidate.TotalCost >= 30 || candidate.Rows != 498 {
		t.Fatalf("candidate retained Gather over target-only Append: %#v", candidate)
	}
}

func TestRootUniqueCanSwitchToHashDedup(t *testing.T) {
	relation := &pgdb.Relation{
		OID: 9009, Schema: "public", Name: "orders", Pages: 10000, Tuples: 1000000, AllVisiblePages: 10000,
		Statistics: []pgdb.ColumnStatistics{{Column: "tenant_id", AverageWidth: 8}, {Column: "id", AverageWidth: 8}},
	}
	output, err := json.Marshal([]string{"id"})
	if err != nil {
		t.Fatal(err)
	}
	scan := &pgexplain.PlanNode{
		Path: "0.0.0", NodeType: "Seq Scan", RelationOID: relation.OID, Schema: relation.Schema, Relation: relation.Name,
		PlanRows: 500, PlanWidth: 8, NativeAttrs: map[string]json.RawMessage{"Output": output},
		Conditions: []pgexplain.Condition{{Kind: "Filter", Expression: "tenant_id = 42"}},
	}
	sortNode := &pgexplain.PlanNode{
		Path: "0.0", NodeType: "Sort", PlanRows: 500, PlanWidth: 8,
		SortKeys: []pgexplain.SortKey{{Expression: "id"}}, Children: []*pgexplain.PlanNode{scan},
	}
	unique := &pgexplain.PlanNode{Path: "0", NodeType: "Unique", PlanRows: 500, PlanWidth: 8, Children: []*pgexplain.PlanNode{sortNode}}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{relation}})
	candidate := model.estimate(unique, &candidateReplacement{
		relation: relation,
		design: pgoptimizer.CandidateDesign{
			Name: "idx_orders_tenant", Table: relation.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
			Keys: []pgoptimizer.IndexColumn{{Name: "tenant_id"}}, Include: []string{"id"},
		},
	})
	if candidate.Status != pginternal.StatusEvaluable || candidate.TotalCost >= 35 || candidate.Path != pginternal.PathAggregate {
		t.Fatalf("root Unique did not choose cheaper hash deduplication: %#v", candidate)
	}
}

func TestCandidateEnumeratesBitmapHeapAlternative(t *testing.T) {
	relation := &pgdb.Relation{
		OID: 9010, Schema: "public", Name: "items", Pages: 30693, Tuples: 2000000,
		Statistics: []pgdb.ColumnStatistics{{Column: "optional_code", AverageWidth: 8, NullFraction: 0.1, NDistinct: 1000}},
	}
	scan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: relation.OID, Schema: relation.Schema, Relation: relation.Name,
		PlanRows: 200000, PlanWidth: 8,
		Conditions: []pgexplain.Condition{{Kind: "Filter", Expression: "optional_code IS NULL"}},
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{relation}})
	baseline := model.estimate(scan, nil)
	candidate := model.estimate(scan, &candidateReplacement{
		relation: relation,
		design: pgoptimizer.CandidateDesign{
			Name: "idx_items_optional_code", Table: relation.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
			Keys: []pgoptimizer.IndexColumn{{Name: "optional_code"}},
		},
	})
	if candidate.Status != pginternal.StatusEvaluable || candidate.TotalCost >= baseline.TotalCost || candidate.Path != pginternal.PathBitmapHeapScan {
		t.Fatalf("candidate did not enumerate the cheaper Bitmap Heap path: baseline=%#v candidate=%#v", baseline, candidate)
	}
}

func TestCandidateUsesNumericHistogramForSameColumnRangeOR(t *testing.T) {
	relation := &pgdb.Relation{
		OID: 9011, Schema: "public", Name: "orders", Pages: 111111, Tuples: 5000000,
		Statistics: []pgdb.ColumnStatistics{{
			Column: "amount", AverageWidth: 8, NDistinct: 1000000,
			HistogramBounds: []string{"0.00", "5000.00", "9999.99"}, HasHistogram: true,
		}},
	}
	scan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: relation.OID, Schema: relation.Schema, Relation: relation.Name,
		PlanRows: 100, PlanWidth: 8,
		Conditions: []pgexplain.Condition{{
			Kind: "Filter", Expression: "((amount < '-1'::numeric) OR (amount > '1000000'::numeric))",
		}},
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{relation}})
	candidate := model.estimate(scan, &candidateReplacement{
		relation: relation,
		design: pgoptimizer.CandidateDesign{
			Name: "idx_orders_amount", Table: relation.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
			Keys: []pgoptimizer.IndexColumn{{Name: "amount"}},
		},
	})
	if candidate.Status != pginternal.StatusEvaluable || candidate.TotalCost >= 30 {
		t.Fatalf("out-of-histogram range OR retained the baseline row estimate for index access: %#v", candidate)
	}
	if candidate.Rows != 100 {
		t.Fatalf("candidate access selectivity changed logical scan output rows: got=%g want=100", candidate.Rows)
	}
}

func TestJoinCandidateCanChooseParameterizedNestedLoop(t *testing.T) {
	orders := &pgdb.Relation{
		OID: 9012, Schema: "public", Name: "orders", Pages: 111111, Tuples: 5000000, AllVisiblePages: 111111,
		Statistics: []pgdb.ColumnStatistics{{Column: "account_id", AverageWidth: 8, NDistinct: 2000000}, {Column: "id", AverageWidth: 8}},
	}
	accounts := &pgdb.Relation{
		OID: 9013, Schema: "public", Name: "accounts", Pages: 30693, Tuples: 2000000,
		Statistics: []pgdb.ColumnStatistics{{Column: "id", AverageWidth: 8, NDistinct: -1}, {Column: "tenant_id", AverageWidth: 8, NDistinct: 20000}},
	}
	output, err := json.Marshal([]string{"o.id"})
	if err != nil {
		t.Fatal(err)
	}
	orderScan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: orders.OID, Schema: orders.Schema, Relation: orders.Name, Alias: "o",
		PlanRows: 2083333, PlanWidth: 8, ParallelAware: true, NativeAttrs: map[string]json.RawMessage{"Output": output},
	}
	accountScan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: accounts.OID, Schema: accounts.Schema, Relation: accounts.Name, Alias: "a",
		PlanRows: 42, PlanWidth: 8, ParallelAware: true,
		Conditions: []pgexplain.Condition{{Kind: "Filter", Expression: "tenant_id = 42"}},
	}
	hash := &pgexplain.PlanNode{NodeType: "Hash", PlanRows: 42, PlanWidth: 8, Children: []*pgexplain.PlanNode{accountScan}}
	join := &pgexplain.PlanNode{
		NodeType: "Hash Join", JoinType: "Inner", PlanRows: 104, PlanWidth: 8,
		Conditions: []pgexplain.Condition{{Kind: "Hash Cond", Expression: "(o.account_id = a.id)"}},
		Children:   []*pgexplain.PlanNode{orderScan, hash},
	}
	gather := &pgexplain.PlanNode{
		NodeType: "Gather", PlanRows: 250, PlanWidth: 8,
		NativeAttrs: map[string]json.RawMessage{"Workers Planned": json.RawMessage("2")},
		Children:    []*pgexplain.PlanNode{join},
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{orders, accounts}})
	baseline := model.estimate(gather, nil)
	replacement := &candidateReplacement{
		relation: orders,
		design: pgoptimizer.CandidateDesign{
			Name: "idx_orders_account", Table: orders.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
			Keys: []pgoptimizer.IndexColumn{{Name: "account_id"}}, Include: []string{"id"},
		},
	}
	candidate := model.estimate(gather, replacement)
	if baseline.Status != pginternal.StatusEvaluable || candidate.Status != pginternal.StatusEvaluable {
		t.Fatalf("baseline=%#v candidate=%#v", baseline, candidate)
	}
	if candidate.TotalCost >= 45000 || candidate.Rows != 250 {
		t.Fatalf("join candidate did not choose parameterized lookup: baseline=%#v candidate=%#v", baseline, candidate)
	}
}

func TestParameterizedNestedLoopCanRemoveObsoleteGather(t *testing.T) {
	orders := &pgdb.Relation{
		OID: 9014, Schema: "public", Name: "orders", Pages: 111111, Tuples: 5000000,
		Statistics: []pgdb.ColumnStatistics{{Column: "account_id", AverageWidth: 8, NDistinct: 2000000}, {Column: "id", AverageWidth: 8}},
	}
	accounts := &pgdb.Relation{
		OID: 9015, Schema: "public", Name: "accounts", Pages: 30693, Tuples: 2000000, AllVisiblePages: 30693,
		Indexes: []pgdb.Index{{
			Name: "accounts_pkey", AccessMethod: "btree", Primary: true, Unique: true,
			Valid: true, Ready: true, Live: true, KeyColumns: []string{"id"},
		}},
		Statistics: []pgdb.ColumnStatistics{{Column: "id", AverageWidth: 8, NDistinct: -1}},
	}
	orderScan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: orders.OID, Schema: orders.Schema, Relation: orders.Name, Alias: "o",
		PlanRows: 2083333, PlanWidth: 8, ParallelAware: true,
	}
	accountScan := &pgexplain.PlanNode{
		NodeType: "Index Only Scan", RelationOID: accounts.OID, Schema: accounts.Schema, Relation: accounts.Name, Alias: "a",
		IndexName: "accounts_pkey", PlanRows: 105, PlanWidth: 8,
		Conditions: []pgexplain.Condition{{Kind: "Index Cond", Expression: "(id < 100)"}},
	}
	hash := &pgexplain.PlanNode{NodeType: "Hash", PlanRows: 105, PlanWidth: 8, Children: []*pgexplain.PlanNode{accountScan}}
	join := &pgexplain.PlanNode{
		NodeType: "Hash Join", JoinType: "Inner", PlanRows: 109, PlanWidth: 8,
		Conditions: []pgexplain.Condition{{Kind: "Hash Cond", Expression: "(o.account_id = a.id)"}},
		Children:   []*pgexplain.PlanNode{orderScan, hash},
	}
	gather := &pgexplain.PlanNode{
		NodeType: "Gather", PlanRows: 262, PlanWidth: 8,
		NativeAttrs: map[string]json.RawMessage{"Workers Planned": json.RawMessage("2")}, Children: []*pgexplain.PlanNode{join},
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{orders, accounts}})
	replacement := &candidateReplacement{
		relation: orders,
		design: pgoptimizer.CandidateDesign{
			Name: "idx_orders_account", Table: orders.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
			Keys: []pgoptimizer.IndexColumn{{Name: "account_id"}},
		},
	}
	candidate := model.estimate(gather, replacement)
	if candidate.Status != pginternal.StatusEvaluable || candidate.TotalCost >= 2000 || candidate.Rows != 262 {
		t.Fatalf("serial parameterized join retained obsolete Gather: %#v", candidate)
	}
}

func TestJoinAggregateCandidateUsesPlanLevelIndexOnlyProof(t *testing.T) {
	orders := &pgdb.Relation{
		OID: 9016, Schema: "public", Name: "orders", Pages: 111111, Tuples: 5000000, AllVisiblePages: 111111,
		Statistics: []pgdb.ColumnStatistics{{Column: "account_id", AverageWidth: 8, NDistinct: 2000000}},
	}
	accounts := &pgdb.Relation{
		OID: 9017, Schema: "public", Name: "accounts", Pages: 30693, Tuples: 2000000,
		Statistics: []pgdb.ColumnStatistics{{Column: "id", AverageWidth: 8, NDistinct: -1}},
	}
	orderScan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: orders.OID, Schema: orders.Schema, Relation: orders.Name, Alias: "o",
		PlanRows: 5000000, PlanWidth: 8,
	}
	accountScan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: accounts.OID, Schema: accounts.Schema, Relation: accounts.Name, Alias: "a",
		PlanRows: 2000000, PlanWidth: 8,
	}
	hash := &pgexplain.PlanNode{NodeType: "Hash", PlanRows: 2000000, PlanWidth: 8, Children: []*pgexplain.PlanNode{accountScan}}
	join := &pgexplain.PlanNode{
		NodeType: "Hash Join", JoinType: "Inner", PlanRows: 5000000, PlanWidth: 0,
		Conditions: []pgexplain.Condition{{Kind: "Hash Cond", Expression: "(o.account_id = a.id)"}},
		Children:   []*pgexplain.PlanNode{orderScan, hash},
	}
	aggregate := &pgexplain.PlanNode{
		NodeType: "Aggregate", PlanRows: 1, PlanWidth: 8,
		NativeAttrs: map[string]json.RawMessage{"Strategy": json.RawMessage(`"Plain"`), "Output": json.RawMessage(`["count(*)"]`)},
		Children:    []*pgexplain.PlanNode{join},
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{orders, accounts}})
	baseline := model.estimate(aggregate, nil)
	candidate := model.estimate(aggregate, &candidateReplacement{
		relation: orders,
		design: pgoptimizer.CandidateDesign{
			Name: "idx_orders_account", Table: orders.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
			Keys: []pgoptimizer.IndexColumn{{Name: "account_id"}},
		},
	})
	if baseline.Status != pginternal.StatusEvaluable || candidate.Status != pginternal.StatusEvaluable || candidate.TotalCost >= baseline.TotalCost {
		t.Fatalf("plan-level required columns did not prove index-only join input: baseline=%#v candidate=%#v", baseline, candidate)
	}
}

func TestFullRangeIndexOnlyCandidateKeepsCheaperParallelAggregate(t *testing.T) {
	relation := &pgdb.Relation{
		OID: 9018, Schema: "public", Name: "orders", Pages: 111111, Tuples: 5000000, AllVisiblePages: 111111,
		Statistics: []pgdb.ColumnStatistics{{Column: "account_id", AverageWidth: 8, NDistinct: 2000000}},
	}
	scan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: relation.OID, Schema: relation.Schema, Relation: relation.Name, Alias: "o",
		PlanRows: 2083333, PlanWidth: 8, ParallelAware: true,
	}
	partial := &pgexplain.PlanNode{
		NodeType: "Aggregate", PlanRows: 1, PlanWidth: 8,
		NativeAttrs: map[string]json.RawMessage{"Strategy": json.RawMessage(`"Plain"`), "Partial Mode": json.RawMessage(`"Partial"`)},
		Children:    []*pgexplain.PlanNode{scan},
	}
	gather := &pgexplain.PlanNode{
		NodeType: "Gather", PlanRows: 3, PlanWidth: 8,
		NativeAttrs: map[string]json.RawMessage{"Workers Planned": json.RawMessage("2")}, Children: []*pgexplain.PlanNode{partial},
	}
	finalize := &pgexplain.PlanNode{
		NodeType: "Aggregate", PlanRows: 1, PlanWidth: 8,
		NativeAttrs: map[string]json.RawMessage{
			"Strategy": json.RawMessage(`"Plain"`), "Partial Mode": json.RawMessage(`"Finalize"`), "Output": json.RawMessage(`["count(*)"]`),
		},
		Children: []*pgexplain.PlanNode{gather},
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{relation}})
	candidate := model.estimate(finalize, &candidateReplacement{
		relation: relation,
		design: pgoptimizer.CandidateDesign{
			Name: "idx_orders_account", Table: relation.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
			Keys: []pgoptimizer.IndexColumn{{Name: "account_id"}},
		},
	})
	if candidate.Status != pginternal.StatusEvaluable || candidate.TotalCost >= 140000 {
		t.Fatalf("full-range candidate forced a more expensive serial aggregate: %#v", candidate)
	}
}

func TestCandidateParallelWorkersRespectMinimumIndexScanSize(t *testing.T) {
	settings := pginternal.DefaultSettings()
	index := pginternal.IndexStats{Pages: 1000, Tuples: 100000}
	if got := candidateParallelWorkers(settings, index, 0.01, 2); got != 0 {
		t.Fatalf("small index range retained %d parallel workers", got)
	}
	if got := candidateParallelWorkers(settings, index, 0.1, 2); got != 2 {
		t.Fatalf("large index range workers=%d want=2", got)
	}
}

func TestCompositeJoinCandidateCanChooseOrderedSerialMergeJoin(t *testing.T) {
	orders := &pgdb.Relation{
		OID: 9019, Schema: "public", Name: "orders", Pages: 111111, Tuples: 5000000, AllVisiblePages: 111111,
		Statistics: []pgdb.ColumnStatistics{{Column: "account_id", AverageWidth: 8, NDistinct: 2000000}, {Column: "id", AverageWidth: 8, NDistinct: -1}},
	}
	accounts := &pgdb.Relation{
		OID: 9020, Schema: "public", Name: "accounts", Pages: 30693, Tuples: 2000000, AllVisiblePages: 30693,
		Indexes: []pgdb.Index{{
			Name: "accounts_pkey", AccessMethod: "btree", Primary: true, Unique: true,
			Valid: true, Ready: true, Live: true, KeyColumns: []string{"id"},
			Directions: []string{"ASC"}, NullOrdering: []string{"LAST"},
		}},
		Statistics: []pgdb.ColumnStatistics{{Column: "id", AverageWidth: 8, NDistinct: -1}},
	}
	orderScan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: orders.OID, Schema: orders.Schema, Relation: orders.Name, Alias: "o",
		PlanRows: 2083333, PlanWidth: 16, ParallelAware: true,
	}
	accountScan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: accounts.OID, Schema: accounts.Schema, Relation: accounts.Name, Alias: "a",
		PlanRows: 833333, PlanWidth: 8, ParallelAware: true,
	}
	hash := &pgexplain.PlanNode{NodeType: "Hash", PlanRows: 833333, PlanWidth: 8, Children: []*pgexplain.PlanNode{accountScan}}
	join := &pgexplain.PlanNode{
		NodeType: "Hash Join", JoinType: "Inner", PlanRows: 2083333, PlanWidth: 16,
		Conditions: []pgexplain.Condition{{Kind: "Hash Cond", Expression: "(o.account_id = a.id)"}},
		Children:   []*pgexplain.PlanNode{orderScan, hash},
	}
	sortNode := &pgexplain.PlanNode{
		NodeType: "Sort", PlanRows: 2083333, PlanWidth: 16,
		SortKeys: []pgexplain.SortKey{{Expression: "a.id"}, {Expression: "o.id"}}, Children: []*pgexplain.PlanNode{join},
	}
	gather := &pgexplain.PlanNode{
		NodeType: "Gather Merge", PlanRows: 4166666, PlanWidth: 16,
		NativeAttrs: map[string]json.RawMessage{
			"Workers Planned": json.RawMessage("2"), "Output": json.RawMessage(`["a.id", "o.id"]`),
		},
		Children: []*pgexplain.PlanNode{sortNode},
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{orders, accounts}})
	replacement := &candidateReplacement{
		relation: orders,
		design: pgoptimizer.CandidateDesign{
			Name: "idx_orders_account_id", Table: orders.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
			Keys: []pgoptimizer.IndexColumn{
				{Name: "account_id", Direction: pgoptimizer.DirectionAsc, Nulls: pgoptimizer.NullsLast},
				{Name: "id", Direction: pgoptimizer.DirectionAsc, Nulls: pgoptimizer.NullsLast},
			},
		},
	}
	candidate := model.estimate(gather, replacement)
	if candidate.Status != pginternal.StatusEvaluable || candidate.TotalCost >= 320000 || candidate.Rows != 4166666 {
		t.Fatalf("ordered candidate did not choose serial Merge Join without Sort/Gather: %#v", candidate)
	}
}

func TestCorrelatedMinMaxCandidateUsesBoundedCachedLookup(t *testing.T) {
	orders := &pgdb.Relation{
		OID: 9021, Schema: "public", Name: "orders", Pages: 111111, Tuples: 5000000, AllVisiblePages: 111111,
		Columns:    []pgdb.Column{{Name: "account_id", Nullable: false}, {Name: "amount", Nullable: false}},
		Statistics: []pgdb.ColumnStatistics{{Column: "account_id", AverageWidth: 8, NDistinct: 2000000}, {Column: "amount", AverageWidth: 8, NDistinct: 1000000}},
	}
	accounts := &pgdb.Relation{
		OID: 9022, Schema: "public", Name: "accounts", Pages: 30693, Tuples: 2000000,
		Statistics: []pgdb.ColumnStatistics{{Column: "id", AverageWidth: 8, NDistinct: -1}},
	}
	orderScan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: orders.OID, Schema: orders.Schema, Relation: orders.Name, Alias: "o",
		PlanRows: 3, PlanWidth: 8, TotalCost: 173611,
		Conditions: []pgexplain.Condition{{Kind: "Filter", Expression: "(o.account_id = a.id)"}},
	}
	aggregate := &pgexplain.PlanNode{
		NodeType: "Aggregate", ParentRelationship: "SubPlan", PlanRows: 1, PlanWidth: 8, TotalCost: 173611.02,
		NativeAttrs: map[string]json.RawMessage{"Strategy": json.RawMessage(`"Plain"`), "Output": json.RawMessage(`["max(o.amount)"]`)},
		Children:    []*pgexplain.PlanNode{orderScan},
	}
	outer := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: accounts.OID, Schema: accounts.Schema, Relation: accounts.Name, Alias: "a",
		PlanRows: 2000000, PlanWidth: 16, TotalCost: 347222085693,
		NativeAttrs: map[string]json.RawMessage{"Output": json.RawMessage(`["a.id", "(SubPlan 1)"]`)},
		Children:    []*pgexplain.PlanNode{aggregate},
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{orders, accounts}})
	candidate := model.estimate(outer, &candidateReplacement{
		relation: orders,
		design: pgoptimizer.CandidateDesign{
			Name: "idx_orders_account_amount", Table: orders.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
			Keys: []pgoptimizer.IndexColumn{
				{Name: "account_id", Direction: pgoptimizer.DirectionAsc, Nulls: pgoptimizer.NullsLast},
				{Name: "amount", Direction: pgoptimizer.DirectionDesc, Nulls: pgoptimizer.NullsFirst},
			},
		},
	})
	if candidate.Status != pginternal.StatusEvaluable || candidate.TotalCost < 2500000 || candidate.TotalCost > 4000000 {
		t.Fatalf("correlated min/max did not use one cache-aware ordered lookup per outer row: %#v", candidate)
	}
}

func TestRuntimePrunedPartitionAppendModelsSiblingWorkAndChildCandidate(t *testing.T) {
	parent := &pgdb.Relation{OID: 9023, Schema: "public", Name: "partitioned_orders", Kind: "p", Tuples: 2000000}
	child2025 := &pgdb.Relation{
		OID: 9024, Schema: "public", Name: "partitioned_orders_2025", Pages: 10000, Tuples: 1000000, AllVisiblePages: 10000,
		Partitions: []pgdb.Partition{{ParentOID: parent.OID, Strategy: "r", Bound: "2025"}},
		Statistics: []pgdb.ColumnStatistics{{Column: "created_at", AverageWidth: 8}, {Column: "id", AverageWidth: 8}},
	}
	child2026 := &pgdb.Relation{
		OID: 9025, Schema: "public", Name: "partitioned_orders_2026", Pages: 10000, Tuples: 1000000, AllVisiblePages: 10000,
		Partitions: []pgdb.Partition{{ParentOID: parent.OID, Strategy: "r", Bound: "2026"}},
		Statistics: []pgdb.ColumnStatistics{{Column: "created_at", AverageWidth: 8}, {Column: "id", AverageWidth: 8}},
	}
	emptyDefault := &pgdb.Relation{
		OID: 9026, Schema: "public", Name: "partitioned_orders_default", Pages: 0, Tuples: 0,
		Partitions: []pgdb.Partition{{ParentOID: parent.OID, Strategy: "r", Bound: "default"}},
	}
	output, err := json.Marshal([]string{"p.id"})
	if err != nil {
		t.Fatal(err)
	}
	scan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: child2026.OID, Schema: child2026.Schema, Relation: child2026.Name, Alias: "p",
		PlanRows: 10000, PlanWidth: 8, ParallelAware: true, TotalCost: 15000,
		NativeAttrs: map[string]json.RawMessage{"Output": output},
		Conditions: []pgexplain.Condition{{
			Kind: "Filter", Expression: "(created_at >= '2026-01-01'::date) AND (created_at < '2026-02-01'::date)",
		}},
	}
	emptyScan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: emptyDefault.OID, Schema: emptyDefault.Schema, Relation: emptyDefault.Name, Alias: "p",
		PlanRows: 1, PlanWidth: 8, ParallelAware: true, TotalCost: 0,
		NativeAttrs: map[string]json.RawMessage{"Output": output}, Conditions: append([]pgexplain.Condition(nil), scan.Conditions...),
	}
	appendNode := &pgexplain.PlanNode{
		NodeType: "Append", PlanRows: 10000, PlanWidth: 8, ParallelAware: true, TotalCost: 30000,
		NativeAttrs: map[string]json.RawMessage{"Subplans Removed": json.RawMessage("1")}, Children: []*pgexplain.PlanNode{scan, emptyScan},
	}
	gather := &pgexplain.PlanNode{
		NodeType: "Gather", PlanRows: 24000, PlanWidth: 8,
		NativeAttrs: map[string]json.RawMessage{"Workers Planned": json.RawMessage("2"), "Output": output}, Children: []*pgexplain.PlanNode{appendNode},
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{parent, child2025, child2026, emptyDefault}})
	baseline := model.estimate(gather, nil)
	replacement := &candidateReplacement{
		relation: parent,
		design: pgoptimizer.CandidateDesign{
			Name: "idx_partitioned_created", Table: parent.Name, AccessMethod: pgoptimizer.AccessMethodBTree,
			Keys: []pgoptimizer.IndexColumn{{Name: "created_at"}}, Include: []string{"id"},
		},
	}
	candidate := model.estimate(gather, replacement)
	if baseline.Status != pginternal.StatusEvaluable || candidate.Status != pginternal.StatusEvaluable {
		t.Fatalf("baseline=%#v candidate=%#v", baseline, candidate)
	}
	if candidate.TotalCost >= baseline.TotalCost || candidate.Rows != 24000 || candidate.Path != pginternal.PathType("APPEND") {
		t.Fatalf("partition child candidate did not replace the pruned parallel Append/Gather path: baseline=%#v candidate=%#v", baseline, candidate)
	}
	expectedSerial := pginternal.CostBTreeIndex(model.settings, pginternal.BTreeIndexInput{
		Relation: pginternal.RelationStats{Pages: float64(child2026.Pages), Tuples: child2026.Tuples, AllVisiblePages: float64(child2026.AllVisiblePages)},
		Index: estimateCandidateIndex(child2026, pgoptimizer.CandidateDesign{
			Keys: []pgoptimizer.IndexColumn{{Name: "created_at"}}, Include: []string{"id"},
		}),
		Selectivity: 0.024, QualOperators: 1, IndexOnly: true,
	})
	if math.Abs(candidate.TotalCost-expectedSerial.TotalCost) > 1e-9 {
		t.Fatalf("Gather removal retained parallel worker discount: candidate=%#v expected_serial=%#v", candidate, expectedSerial)
	}

	sortNode := &pgexplain.PlanNode{
		NodeType: "Sort", PlanRows: 10000, PlanWidth: 16, TotalCost: 40000,
		SortKeys: []pgexplain.SortKey{{Expression: "created_at ASC NULLS LAST"}}, Children: []*pgexplain.PlanNode{appendNode},
	}
	gatherMerge := &pgexplain.PlanNode{
		NodeType: "Gather Merge", PlanRows: 24000, PlanWidth: 16,
		NativeAttrs: map[string]json.RawMessage{"Workers Planned": json.RawMessage("2"), "Output": output}, Children: []*pgexplain.PlanNode{sortNode},
	}
	ordered := model.estimate(gatherMerge, replacement)
	expectedMergeInput := expectedSerial
	expectedMergeInput.Rows += 2 // The empty default partition keeps one planner row per worker before the root clamp.
	expectedMerge := pginternal.CostMergeAppend(model.settings, pginternal.MergeAppendInput{Input: expectedMergeInput, Streams: 2})
	expectedMerge.Rows = 24000
	if ordered.Status != pginternal.StatusEvaluable || ordered.Path != pginternal.PathMergeAppend ||
		math.Abs(ordered.TotalCost-expectedMerge.TotalCost) > 1e-9 || ordered.Rows != 24000 {
		t.Fatalf("partition ordering did not charge Merge Append heap maintenance: ordered=%#v expected=%#v", ordered, expectedMerge)
	}
}

func TestNativeParameterizedNestedLoopUsesLoopCountAwareInnerIndexCost(t *testing.T) {
	tenantOutput, _ := json.Marshal([]string{"t.id"})
	accountOutput, _ := json.Marshal([]string{"a.id"})
	orderOutput, _ := json.Marshal([]string{"o.id"})
	tenant := &pgdb.Relation{OID: 9101, Schema: "public", Name: "tenants", Pages: 1, Tuples: 100}
	accounts := &pgdb.Relation{OID: 9102, Schema: "public", Name: "accounts", Pages: 67, Tuples: 10000}
	orders := &pgdb.Relation{
		OID: 9103, Schema: "public", Name: "orders", Pages: 2000, Tuples: 100000,
		Indexes: []pgdb.Index{{
			OID: 9201, Name: "orders_account_idx", AccessMethod: "btree", Valid: true, Ready: true, Live: true,
			Pages: 273, Tuples: 100000, KeyColumns: []string{"account_id"},
		}},
		Statistics: []pgdb.ColumnStatistics{{Column: "account_id", NDistinct: 10000, AverageWidth: 8, Correlation: 0.1, HasCorrelation: true}},
	}
	tenantScan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: tenant.OID, Schema: tenant.Schema, Relation: tenant.Name, Alias: "t",
		PlanRows: 1, PlanWidth: 8, NativeAttrs: map[string]json.RawMessage{"Output": tenantOutput},
	}
	accountScan := &pgexplain.PlanNode{
		NodeType: "Seq Scan", RelationOID: accounts.OID, Schema: accounts.Schema, Relation: accounts.Name, Alias: "a",
		PlanRows: 10000, PlanWidth: 8, NativeAttrs: map[string]json.RawMessage{"Output": accountOutput},
	}
	hash := &pgexplain.PlanNode{NodeType: "Hash", PlanRows: 1, PlanWidth: 8, Children: []*pgexplain.PlanNode{tenantScan}}
	outer := &pgexplain.PlanNode{
		NodeType: "Hash Join", JoinType: "Inner", PlanRows: 100, PlanWidth: 8,
		Conditions: []pgexplain.Condition{{Kind: "Hash Cond", Expression: "(a.tenant_id = t.id)"}},
		Children:   []*pgexplain.PlanNode{accountScan, hash},
	}
	inner := &pgexplain.PlanNode{
		NodeType: "Index Scan", RelationOID: orders.OID, Schema: orders.Schema, Relation: orders.Name, Alias: "o",
		IndexName: "orders_account_idx", PlanRows: 10, PlanWidth: 8, ParentRelationship: "Inner",
		Conditions:  []pgexplain.Condition{{Kind: "Index Cond", Expression: "(o.account_id = a.id)"}},
		NativeAttrs: map[string]json.RawMessage{"Output": orderOutput},
	}
	root := &pgexplain.PlanNode{NodeType: "Nested Loop", JoinType: "Inner", PlanRows: 1000, PlanWidth: 8, Children: []*pgexplain.PlanNode{outer, inner}}

	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{tenant, accounts, orders}})
	got := model.estimate(root, nil)
	if got.Status != pginternal.StatusEvaluable || got.Rows != 1000 || got.TotalCost >= 600 {
		t.Fatalf("parameterized nested loop retained cold-cache inner probes: %#v", got)
	}

	inner.Conditions[0].Expression = "(o.account_id = 42)"
	nonParameterized := model.estimate(root, nil)
	if nonParameterized.Status != pginternal.StatusEvaluable || nonParameterized.TotalCost <= got.TotalCost*2 {
		t.Fatalf("constant inner scan unexpectedly received parameterized loop amortization: parameterized=%#v constant=%#v", got, nonParameterized)
	}
}

func TestParallelAppendBalancesMemberWorkAndGatherUsesRootRows(t *testing.T) {
	relation := &pgdb.Relation{
		OID: 9301, Schema: "public", Name: "orders", Pages: 2000, Tuples: 100000,
		Indexes: []pgdb.Index{{
			OID: 9302, Name: "orders_tenant_idx", AccessMethod: "btree", Valid: true, Ready: true, Live: true,
			Pages: 381, Tuples: 100000, KeyColumns: []string{"tenant_id"}, IncludeColumns: []string{"id"},
		}},
	}
	bitmapMember := func(path, alias string) *pgexplain.PlanNode {
		index := &pgexplain.PlanNode{
			Path: path + ".0", NodeType: "Bitmap Index Scan", IndexName: "orders_tenant_idx", PlanRows: 1000,
			Conditions: []pgexplain.Condition{{Kind: "Index Cond", Expression: "(" + alias + ".tenant_id = 1)"}},
		}
		return &pgexplain.PlanNode{
			Path: path, NodeType: "Bitmap Heap Scan", RelationOID: relation.OID, Schema: relation.Schema, Relation: relation.Name,
			Alias: alias, PlanRows: 1000, PlanWidth: 8, Children: []*pgexplain.PlanNode{index},
			Conditions: []pgexplain.Condition{{Kind: "Recheck Cond", Expression: "(" + alias + ".tenant_id = 1)"}},
		}
	}
	appendNode := &pgexplain.PlanNode{
		NodeType: "Append", ParallelAware: true, PlanRows: 832, PlanWidth: 8,
		Children: []*pgexplain.PlanNode{bitmapMember("0.0", "o1"), bitmapMember("0.1", "o2")},
	}
	gather := &pgexplain.PlanNode{
		NodeType: "Gather", PlanRows: 2000, PlanWidth: 8,
		NativeAttrs: map[string]json.RawMessage{"Workers Planned": json.RawMessage("2")}, Children: []*pgexplain.PlanNode{appendNode},
	}
	model := newPlanModel(InternalRequest{Settings: pginternal.DefaultSettings(), Relations: []*pgdb.Relation{relation}})
	oneMember := model.estimate(appendNode.Children[0], nil)
	got := model.estimate(gather, nil)
	wantUpperBound := oneMember.TotalCost + model.settings.ParallelSetupCost + 2000*model.settings.ParallelTupleCost
	if got.Status != pginternal.StatusEvaluable || got.Rows != 2000 || got.TotalCost > wantUpperBound*1.05 {
		t.Fatalf("parallel Append summed all member paths or Gather used worker-local rows: member=%#v gather=%#v upper_bound=%g", oneMember, got, wantUpperBound)
	}
}
