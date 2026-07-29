package cost

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pginternal "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/internal"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
	pgprofile "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/profile"
)

type globalCostManifestCase struct {
	ID             string `json:"id"`
	GoldenFile     string `json:"golden_file"`
	CostRelation   string `json:"cost_relation"`
	CandidateIndex string `json:"candidate_index,omitempty"`
}

type globalCostSnapshot struct {
	CaseID           string                 `json:"case_id"`
	Profile          string                 `json:"profile"`
	ModelRevision    string                 `json:"model_revision"`
	PlanDigest       string                 `json:"plan_digest"`
	CostRelation     string                 `json:"cost_relation"`
	CandidateIndexes []string               `json:"candidate_indexes,omitempty"`
	Before           normalizedPlanSnapshot `json:"before"`
	After            normalizedPlanSnapshot `json:"after"`
}

type normalizedPlanSnapshot struct {
	Path        string                   `json:"path"`
	Operator    string                   `json:"operator"`
	Status      pginternal.Status        `json:"status"`
	StartupCost float64                  `json:"startup_cost"`
	TotalCost   float64                  `json:"total_cost"`
	OutputRows  float64                  `json:"output_rows"`
	PlanRows    int64                    `json:"plan_rows"`
	RowWidth    int64                    `json:"row_width"`
	RelationOID uint32                   `json:"relation_oid,omitempty"`
	UsedIndex   string                   `json:"used_index,omitempty"`
	Ordering    []string                 `json:"ordering,omitempty"`
	Confidence  analysis.Confidence      `json:"confidence"`
	Reason      string                   `json:"reason"`
	Children    []normalizedPlanSnapshot `json:"children,omitempty"`
}

func TestGlobalCostGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "global_cost_manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest []globalCostManifestCase
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	requests := globalGoldenRequests()
	if len(manifest) != len(requests) {
		t.Fatalf("global cost manifest has %d cases; requests have %d", len(manifest), len(requests))
	}
	for _, test := range manifest {
		t.Run(test.ID, func(t *testing.T) {
			request, ok := requests[test.ID]
			if !ok {
				t.Fatalf("case %q has no request", test.ID)
			}
			left := buildGlobalCostSnapshot(test.ID, request)
			reversed := reverseInternalRequest(request)
			right := buildGlobalCostSnapshot(test.ID, reversed)
			leftJSON, err := json.MarshalIndent(left, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			rightJSON, err := json.MarshalIndent(right, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if string(leftJSON) != string(rightJSON) {
				t.Fatalf("normalized plan depends on relation/candidate/statistics order\nleft:\n%s\nright:\n%s", leftJSON, rightJSON)
			}
			if left.CostRelation != test.CostRelation {
				t.Fatalf("cost relation=%q want=%q", left.CostRelation, test.CostRelation)
			}
			if test.CandidateIndex != "" && !containsString(left.CandidateIndexes, test.CandidateIndex) {
				t.Fatalf("candidate identities=%v want=%q", left.CandidateIndexes, test.CandidateIndex)
			}
			if left.Before.Status == pginternal.StatusEvaluable && left.After.Status == pginternal.StatusEvaluable && left.Before.OutputRows != left.After.OutputRows {
				t.Fatalf("logical output rows changed: before=%g after=%g", left.Before.OutputRows, left.After.OutputRows)
			}
			want, err := os.ReadFile(filepath.Join("testdata", "global_cost_golden", test.GoldenFile))
			if err != nil {
				t.Fatalf("read global cost golden: %v\ngot:\n%s\n", err, leftJSON)
			}
			var decoded globalCostSnapshot
			if err := json.Unmarshal(want, &decoded); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(left, decoded) {
				t.Fatalf("global cost golden mismatch\nwant:\n%s\ngot:\n%s", want, leftJSON)
			}
		})
	}
}

func TestLockRowsIsRetainedAcrossCandidateEvaluation(t *testing.T) {
	request := canonicalRequest()
	scan := request.Plan.Root
	scan.Path = "0.0"
	request.Plan.Root = &pgexplain.PlanNode{
		Path: "0", NodeType: "LockRows", Known: true, PlanRows: 10, PlanWidth: 32,
		Children: []*pgexplain.PlanNode{scan},
	}
	snapshot := buildGlobalCostSnapshot("PG-LOCK-01", request)
	if snapshot.Before.Status != pginternal.StatusEvaluable || snapshot.After.Status != pginternal.StatusEvaluable {
		t.Fatalf("lock rows snapshot=%#v", snapshot)
	}
	if snapshot.Before.Operator != "LOCKROWS" || snapshot.After.Operator != "LOCKROWS" || len(snapshot.After.Children) != 1 || snapshot.After.Children[0].UsedIndex != "idx_items_tenant_id" {
		t.Fatalf("LockRows was not preserved around the candidate access path: %#v", snapshot)
	}
	if snapshot.Before.OutputRows != snapshot.After.OutputRows {
		t.Fatalf("locking candidate changed output rows: before=%g after=%g", snapshot.Before.OutputRows, snapshot.After.OutputRows)
	}
	if containsInsensitive(snapshot.Before.Reason, "wait") || containsInsensitive(snapshot.After.Reason, "wait") {
		t.Fatalf("model claimed a runtime lock-wait estimate: %#v", snapshot)
	}
}

func TestBitmapAndPlanIsEvaluableAndLossyPlanDegrades(t *testing.T) {
	request := canonicalRequest()
	request.Relations[0].Indexes = []pgdb.Index{
		{Name: "idx_items_tenant", AccessMethod: "btree", Valid: true, Ready: true, Live: true, KeyColumns: []string{"tenant_id"}},
		{Name: "idx_items_payload", AccessMethod: "btree", Valid: true, Ready: true, Live: true, KeyColumns: []string{"payload"}},
	}
	request.Plan.Root = &pgexplain.PlanNode{
		Path: "0", NodeType: "Bitmap Heap Scan", Known: true, RelationOID: 42, Schema: "public", Relation: "items", PlanRows: 5, PlanWidth: 32,
		Children: []*pgexplain.PlanNode{{
			Path: "0.0", NodeType: "BitmapAnd", Known: true, PlanRows: 5,
			Children: []*pgexplain.PlanNode{
				{Path: "0.0.0", NodeType: "Bitmap Index Scan", Known: true, IndexName: "idx_items_tenant", PlanRows: 100},
				{Path: "0.0.1", NodeType: "Bitmap Index Scan", Known: true, IndexName: "idx_items_payload", PlanRows: 50},
			},
		}},
	}
	model := newPlanModel(request)
	baseline := model.estimate(request.Plan.Root, nil)
	if baseline.Status != pginternal.StatusEvaluable || baseline.Path != pginternal.PathBitmapHeapScan || baseline.Rows != 5 || baseline.TotalCost <= baseline.StartupCost {
		t.Fatalf("bitmap baseline=%#v", baseline)
	}
	evaluation := EvaluateInternal(request)
	if evaluation.Status != analysis.WhatIfComplete || evaluation.Baseline == nil || len(evaluation.Candidates) != 1 {
		t.Fatalf("bitmap whole-query evaluation=%#v", evaluation)
	}

	request.Plan.Root.NativeAttrs = map[string]json.RawMessage{"Lossy Heap Blocks": json.RawMessage("3")}
	lossy := newPlanModel(request).estimate(request.Plan.Root, nil)
	if lossy.Status != pginternal.StatusNotEvaluableOperator || lossy.StartupCost != 0 || lossy.TotalCost != 0 || lossy.Rows != 0 || lossy.Reason == "" {
		t.Fatalf("lossy bitmap=%#v", lossy)
	}
}

func TestTargetCandidateAddsDMLWriteMaintenanceCost(t *testing.T) {
	request := canonicalRequest()
	target := request.Relations[0]
	target.Name = "orders"
	source := &pgdb.Relation{
		OID: 43, Schema: "public", Name: "staging", Pages: 80, Tuples: 5000,
		Columns:    []pgdb.Column{{Name: "tenant_id", TypeName: "int4"}},
		Statistics: []pgdb.ColumnStatistics{{Column: "tenant_id", NDistinct: 100, AverageWidth: 4}},
	}
	request.Relations = []*pgdb.Relation{target, source}
	request.Candidates[0].Relation = target
	request.Candidates[0].Candidates[0].Design.Table = target.Name
	request.Candidates[0].Candidates[0].Design.Name = "idx_orders_tenant_id"
	request.Plan.Root = &pgexplain.PlanNode{
		Path: "0", NodeType: "ModifyTable", Operation: "Insert", Known: true,
		RelationOID: target.OID, Schema: target.Schema, Relation: target.Name, PlanRows: 1000,
		Children: []*pgexplain.PlanNode{{
			Path: "0.0", NodeType: "Seq Scan", Known: true, RelationOID: source.OID,
			Schema: source.Schema, Relation: source.Name, PlanRows: 1000, PlanWidth: 16,
		}},
	}
	model := newPlanModel(request)
	baseline := model.estimate(request.Plan.Root, nil)
	candidate := model.estimate(request.Plan.Root, &candidateReplacement{relation: target, design: request.Candidates[0].Candidates[0].Design})
	if baseline.Status != pginternal.StatusEvaluable || candidate.Status != pginternal.StatusEvaluable || candidate.Rows != baseline.Rows || candidate.TotalCost <= baseline.TotalCost || !containsInsensitive(candidate.Reason, "maintenance") {
		t.Fatalf("DML baseline=%#v candidate=%#v", baseline, candidate)
	}
	evaluation := EvaluateInternal(request)
	if evaluation.Status != analysis.WhatIfComplete || len(evaluation.Candidates) != 1 || evaluation.Candidates[0].Estimate == nil || evaluation.Candidates[0].Estimate.Cost <= evaluation.Baseline.Cost || len(evaluation.SelectedSuggestions) != 0 {
		t.Fatalf("DML public evaluation=%#v", evaluation)
	}
}

func TestUpdateFromMultiMatchIsLowConfidenceWithReason(t *testing.T) {
	request := canonicalRequest()
	target := request.Relations[0]
	source := &pgdb.Relation{
		OID: 43, Schema: "public", Name: "updates", Pages: 20, Tuples: 1000,
		Columns:    []pgdb.Column{{Name: "item_id", TypeName: "int8"}},
		Statistics: []pgdb.ColumnStatistics{{Column: "item_id", NDistinct: 500, AverageWidth: 8}},
	}
	request.Relations = append(request.Relations, source)
	request.Plan.Root = &pgexplain.PlanNode{
		Path: "0", NodeType: "ModifyTable", Operation: "Update", Known: true,
		RelationOID: target.OID, Schema: target.Schema, Relation: target.Name, PlanRows: 10,
		Children: []*pgexplain.PlanNode{{
			Path: "0.0", NodeType: "Hash Join", JoinType: "Inner", Known: true, PlanRows: 10,
			Children: []*pgexplain.PlanNode{
				{Path: "0.0.0", NodeType: "Seq Scan", Known: true, RelationOID: target.OID, Schema: target.Schema, Relation: target.Name, PlanRows: 10},
				{Path: "0.0.1", NodeType: "Seq Scan", Known: true, RelationOID: source.OID, Schema: source.Schema, Relation: source.Name, PlanRows: 20},
			},
		}},
	}
	baseline := newPlanModel(request).estimate(request.Plan.Root, nil)
	if baseline.Status != pginternal.StatusEvaluable || baseline.Confidence != analysis.ConfidenceLow || !containsInsensitive(baseline.Reason, "multi-match") {
		t.Fatalf("UPDATE FROM baseline=%#v", baseline)
	}
	evaluation := EvaluateInternal(request)
	if evaluation.Status != analysis.WhatIfComplete || evaluation.Baseline == nil || evaluation.Baseline.Confidence != analysis.ConfidenceLow || !containsInsensitive(evaluation.Baseline.Reason, "multi-match") {
		t.Fatalf("UPDATE FROM public evaluation=%#v", evaluation)
	}
}

func TestLeafResultModelsInsertValuesAndRejectsInvalidArity(t *testing.T) {
	request := canonicalRequest()
	request.Plan.Root = &pgexplain.PlanNode{Path: "0", NodeType: "Result", Known: true, PlanRows: 0, PlanWidth: 8}
	estimate := newPlanModel(request).estimate(request.Plan.Root, nil)
	if estimate.Status != pginternal.StatusEvaluable || estimate.Path != "RESULT" || estimate.Rows != 1 || estimate.TotalCost != request.Settings.CPUTupleCost {
		t.Fatalf("leaf Result estimate=%#v", estimate)
	}

	request.Plan.Root.Children = []*pgexplain.PlanNode{
		{Path: "0.0", NodeType: "Result", Known: true, PlanRows: 1},
		{Path: "0.1", NodeType: "Result", Known: true, PlanRows: 1},
	}
	invalid := newPlanModel(request).estimate(request.Plan.Root, nil)
	if invalid.Status != pginternal.StatusNotEvaluableOperator || invalid.Reason == "" {
		t.Fatalf("multi-child Result estimate=%#v", invalid)
	}
}

func TestKnownWrappersUseOperatorSpecificCosts(t *testing.T) {
	request := canonicalRequest()
	request.Relations[0].Pages = 10
	request.Relations[0].Tuples = 1000
	child := &pgexplain.PlanNode{
		Path: "0.0", NodeType: "Seq Scan", Known: true,
		RelationOID: request.Relations[0].OID, Schema: request.Relations[0].Schema, Relation: request.Relations[0].Name,
		PlanRows: 1000, PlanWidth: 16,
	}
	childEstimate := newPlanModel(request).estimate(child, nil)
	if childEstimate.Status != pginternal.StatusEvaluable {
		t.Fatalf("child estimate=%#v", childEstimate)
	}

	tests := []struct {
		name        string
		nodeType    string
		wantStartup float64
		wantTotal   float64
	}{
		{name: "hash charges build CPU once", nodeType: "Hash", wantStartup: childEstimate.TotalCost + childEstimate.Rows*request.Settings.CPUOperatorCost, wantTotal: childEstimate.TotalCost + childEstimate.Rows*request.Settings.CPUOperatorCost},
		{name: "materialize charges tuple storage without doubling child", nodeType: "Materialize", wantStartup: childEstimate.StartupCost, wantTotal: childEstimate.TotalCost + childEstimate.Rows*2*request.Settings.CPUOperatorCost},
		{name: "window charges tuple and function CPU", nodeType: "WindowAgg", wantStartup: childEstimate.StartupCost, wantTotal: childEstimate.TotalCost + childEstimate.Rows*(request.Settings.CPUTupleCost+2*request.Settings.CPUOperatorCost)},
		{name: "subquery scan charges projection CPU", nodeType: "Subquery Scan", wantStartup: childEstimate.StartupCost, wantTotal: childEstimate.TotalCost + childEstimate.Rows*request.Settings.CPUTupleCost},
		{name: "lock rows charges locking tuple CPU", nodeType: "LockRows", wantStartup: childEstimate.StartupCost, wantTotal: childEstimate.TotalCost + childEstimate.Rows*request.Settings.CPUTupleCost},
		{name: "modify table retains source path cost", nodeType: "ModifyTable", wantStartup: childEstimate.StartupCost, wantTotal: childEstimate.TotalCost},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			node := &pgexplain.PlanNode{Path: "0", NodeType: test.nodeType, Known: true, PlanRows: 1000, Children: []*pgexplain.PlanNode{child}}
			got := newPlanModel(request).estimate(node, nil)
			if got.Status != pginternal.StatusEvaluable || math.Abs(got.StartupCost-test.wantStartup) > 1e-9 || math.Abs(got.TotalCost-test.wantTotal) > 1e-9 {
				t.Fatalf("%s estimate=%#v want startup=%g total=%g", test.nodeType, got, test.wantStartup, test.wantTotal)
			}
		})
	}
}

func TestScanAuxiliaryPlansAreCostedOrExplicitlyDegraded(t *testing.T) {
	request := canonicalRequest()
	outer := request.Relations[0]
	outer.Pages, outer.Tuples = 10, 1000
	inner := &pgdb.Relation{OID: 43, Schema: "public", Name: "inner_items", Pages: 20, Tuples: 2000}
	request.Relations = append(request.Relations, inner)

	newSubplan := func() *pgexplain.PlanNode {
		return &pgexplain.PlanNode{
			Path: "0.0", NodeType: "Seq Scan", Known: true, ParentRelationship: "SubPlan",
			RelationOID: inner.OID, Schema: inner.Schema, Relation: inner.Name,
			StartupCost: 0, TotalCost: 40, PlanRows: 1, PlanWidth: 8,
		}
	}
	newOuter := func(nativeTotal float64, children ...*pgexplain.PlanNode) *pgexplain.PlanNode {
		return &pgexplain.PlanNode{
			Path: "0", NodeType: "Seq Scan", Known: true,
			RelationOID: outer.OID, Schema: outer.Schema, Relation: outer.Name,
			StartupCost: 0, TotalCost: nativeTotal, PlanRows: 1000, PlanWidth: 8,
			Children: children,
		}
	}

	base := pginternal.CostSeqScan(request.Settings, pginternal.SeqScanInput{
		Relation: pginternal.RelationStats{Pages: float64(outer.Pages), Tuples: outer.Tuples}, Selectivity: 1,
	})
	innerEstimate := pginternal.CostSeqScan(request.Settings, pginternal.SeqScanInput{
		Relation: pginternal.RelationStats{Pages: float64(inner.Pages), Tuples: inner.Tuples}, Selectivity: 1.0 / inner.Tuples,
	})

	oneTime := newPlanModel(request).estimate(newOuter(base.TotalCost+40, newSubplan()), nil)
	if oneTime.Status != pginternal.StatusEvaluable || math.Abs(oneTime.TotalCost-(base.TotalCost+innerEstimate.TotalCost)) > 1e-9 {
		t.Fatalf("one-time SubPlan=%#v base=%#v child=%#v", oneTime, base, innerEstimate)
	}

	repeated := newPlanModel(request).estimate(newOuter(base.TotalCost+40*1000, newSubplan()), nil)
	if repeated.Status != pginternal.StatusEvaluable || math.Abs(repeated.TotalCost-(base.TotalCost+innerEstimate.TotalCost*1000)) > 1e-9 {
		t.Fatalf("repeated SubPlan=%#v base=%#v child=%#v", repeated, base, innerEstimate)
	}

	ambiguous := newPlanModel(request).estimate(newOuter(base.TotalCost+80, newSubplan(), newSubplan()), nil)
	if ambiguous.Status != pginternal.StatusNotEvaluableOperator || ambiguous.Reason == "" {
		t.Fatalf("ambiguous SubPlans=%#v", ambiguous)
	}
}

func TestIncompleteAppendAndOpaqueExpressionCostDegrade(t *testing.T) {
	request := canonicalRequest()
	request.Relations[0].Pages = 10
	request.Relations[0].Tuples = 1000
	scan := &pgexplain.PlanNode{
		Path: "0.0", NodeType: "Seq Scan", Known: true,
		RelationOID: request.Relations[0].OID, Schema: request.Relations[0].Schema, Relation: request.Relations[0].Name,
		StartupCost: 0, TotalCost: 20, PlanRows: 1000, PlanWidth: 8,
	}

	appendNode := &pgexplain.PlanNode{Path: "0", NodeType: "Append", Known: true, TotalCost: 1000, PlanRows: 1000, Children: []*pgexplain.PlanNode{scan}}
	appendEstimate := newPlanModel(request).estimate(appendNode, nil)
	if appendEstimate.Status != pginternal.StatusNotEvaluableOperator || appendEstimate.Reason == "" {
		t.Fatalf("incomplete Append=%#v", appendEstimate)
	}

	scan.Path = "0"
	scan.TotalCost = 270
	scan.Conditions = []pgexplain.Condition{{Kind: "Filter", Expression: "opaque structured expression unavailable"}}
	opaque := newPlanModel(request).estimate(scan, nil)
	if opaque.Status != pginternal.StatusNotEvaluableOperator || opaque.Reason == "" {
		t.Fatalf("opaque expression estimate=%#v", opaque)
	}

	scan.TotalCost = 22.5
	typical := newPlanModel(request).estimate(scan, nil)
	if typical.Status != pginternal.StatusEvaluable {
		t.Fatalf("ordinary predicate should remain evaluable: %#v", typical)
	}
}

func TestLimitPropagatesBoundThroughGatherMergeToWorkerSort(t *testing.T) {
	request := canonicalRequest()
	request.Relations[0].Pages = 2000
	request.Relations[0].Tuples = 100000
	scan := &pgexplain.PlanNode{
		Path: "0.0.0", NodeType: "Parallel Seq Scan", Known: true,
		RelationOID: request.Relations[0].OID, Schema: request.Relations[0].Schema, Relation: request.Relations[0].Name,
		PlanRows: 58824, PlanWidth: 16,
	}
	sortNode := &pgexplain.PlanNode{
		Path: "0.0", NodeType: "Sort", Known: true, PlanRows: 58824, PlanWidth: 16,
		SortKeys: []pgexplain.SortKey{{Expression: "amount DESC"}}, Children: []*pgexplain.PlanNode{scan},
	}
	gather := &pgexplain.PlanNode{
		Path: "0", NodeType: "Gather Merge", Known: true, PlanRows: 58824, PlanWidth: 16,
		Children: []*pgexplain.PlanNode{sortNode},
	}
	limit := &pgexplain.PlanNode{
		Path: "0", NodeType: "Limit", Known: true, PlanRows: 10, PlanWidth: 16,
		Children: []*pgexplain.PlanNode{gather},
	}

	model := newPlanModel(request)
	unbounded := model.estimate(gather, nil)
	bounded := model.estimate(limit, nil)
	if bounded.Status != pginternal.StatusEvaluable || unbounded.Status != pginternal.StatusEvaluable || bounded.StartupCost >= unbounded.StartupCost {
		t.Fatalf("Limit bound was not propagated through Gather Merge: bounded=%#v unbounded=%#v", bounded, unbounded)
	}

	limit.PlanRows = gather.PlanRows
	boundary := model.estimate(limit, nil)
	if boundary.Status != pginternal.StatusEvaluable || boundary.StartupCost != unbounded.StartupCost {
		t.Fatalf("non-selective Limit should retain the unbounded worker sort: boundary=%#v unbounded=%#v", boundary, unbounded)
	}

	gather.StartupCost = 100
	gather.TotalCost = 1100
	limit.PlanRows = 20
	offsetRows := 50000.0
	limit.StartupCost = gather.StartupCost + (gather.TotalCost-gather.StartupCost)*offsetRows/float64(gather.PlanRows)
	withOffset := model.estimate(limit, nil)
	wantStartup := unbounded.StartupCost + (unbounded.TotalCost-unbounded.StartupCost)*offsetRows/unbounded.Rows
	if withOffset.Status != pginternal.StatusEvaluable || math.Abs(withOffset.StartupCost-wantStartup) > 1e-9 || withOffset.TotalCost <= withOffset.StartupCost {
		t.Fatalf("Limit offset was not included in bound and startup: estimate=%#v want startup=%g", withOffset, wantStartup)
	}
}

func containsInsensitive(value, part string) bool {
	return strings.Contains(strings.ToLower(value), strings.ToLower(part))
}

func globalGoldenRequests() map[string]InternalRequest {
	improved := canonicalRequest()
	baselineBest := canonicalRequest()
	baselineBest.Plan.Root.PlanRows = 9000
	unsupported := canonicalRequest()
	unsupported.Plan.Root = &pgexplain.PlanNode{Path: "0", NodeType: "Foreign Scan", Known: false, RelationOID: 42, Schema: "public", Relation: "items", PlanRows: 10, PlanWidth: 32}
	return map[string]InternalRequest{
		"PG-S1-01": improved,
		"PG-S1-02": baselineBest,
		"PG-X-01":  unsupported,
	}
}

func buildGlobalCostSnapshot(id string, request InternalRequest) globalCostSnapshot {
	model := newPlanModel(request)
	var replacement *candidateReplacement
	identities := make([]string, 0)
	for _, item := range flattenCandidates(request.Candidates) {
		identities = append(identities, item.candidate.Design.Name)
		if replacement == nil && item.candidate.Safe && item.relation != nil {
			replacement = &candidateReplacement{relation: item.relation, design: item.candidate.Design}
		}
	}
	before := snapshotPlanNode(model, request.Plan.Root, nil)
	after := snapshotPlanNode(model, request.Plan.Root, replacement)
	logical, _ := json.Marshal(normalizeLogicalPlan(request.Plan.Root))
	digest := sha256.Sum256(logical)
	return globalCostSnapshot{
		CaseID: id, Profile: request.Profile, ModelRevision: pgprofile.CostModelRevision, PlanDigest: hex.EncodeToString(digest[:]),
		CostRelation: compareSnapshotCosts(before, after), CandidateIndexes: identities, Before: before, After: after,
	}
}

func snapshotPlanNode(model *planModel, node *pgexplain.PlanNode, replacement *candidateReplacement) normalizedPlanSnapshot {
	estimate := model.estimate(node, replacement)
	operator := string(estimate.Path)
	if operator == "" {
		operator = node.NodeType
	}
	result := normalizedPlanSnapshot{
		Path: node.Path, Operator: operator, Status: estimate.Status,
		StartupCost: roundGolden(estimate.StartupCost), TotalCost: roundGolden(estimate.TotalCost), OutputRows: roundGolden(estimate.Rows),
		PlanRows: node.PlanRows, RowWidth: node.PlanWidth, RelationOID: node.RelationOID, Ordering: normalizeSortKeys(node.SortKeys),
		Confidence: estimate.Confidence, Reason: estimate.Reason,
	}
	if replacement != nil && node.RelationOID != 0 && replacement.relation != nil && sameRelation(model.relation(node), replacement.relation) &&
		estimate.Status == pginternal.StatusEvaluable && (estimate.Path == pginternal.PathBTreeIndexScan || estimate.Path == pginternal.PathBTreeIndexOnlyScan) {
		result.UsedIndex = replacement.design.Name
	} else {
		result.UsedIndex = node.IndexName
	}
	for _, child := range node.Children {
		result.Children = append(result.Children, snapshotPlanNode(model, child, replacement))
	}
	return result
}

func normalizeLogicalPlan(node *pgexplain.PlanNode) any {
	if node == nil {
		return nil
	}
	children := make([]any, 0, len(node.Children))
	for _, child := range node.Children {
		children = append(children, normalizeLogicalPlan(child))
	}
	return struct {
		Path, NodeType, Schema, Relation, IndexName string
		RelationOID                                 uint32
		PlanRows, PlanWidth                         int64
		SortKeys                                    []pgexplain.SortKey
		Children                                    []any
	}{node.Path, node.NodeType, node.Schema, node.Relation, node.IndexName, node.RelationOID, node.PlanRows, node.PlanWidth, node.SortKeys, children}
}

func normalizeSortKeys(values []pgexplain.SortKey) []string {
	if len(values) == 0 {
		return nil
	}
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value.Presorted {
			result = append(result, "PRESORTED:"+value.Expression)
		} else {
			result = append(result, value.Expression)
		}
	}
	return result
}

func compareSnapshotCosts(before, after normalizedPlanSnapshot) string {
	if before.Status != pginternal.StatusEvaluable || after.Status != pginternal.StatusEvaluable {
		return "not_comparable"
	}
	switch {
	case after.TotalCost < before.TotalCost:
		return "less"
	case after.TotalCost > before.TotalCost:
		return "greater"
	default:
		return "equal"
	}
}

func roundGolden(value float64) float64 {
	return math.Round(value*1e6) / 1e6
}

func reverseInternalRequest(request InternalRequest) InternalRequest {
	result := request
	result.Relations = append([]*pgdb.Relation(nil), request.Relations...)
	reverseSlice(result.Relations)
	for i, relation := range result.Relations {
		copyRelation := *relation
		copyRelation.Statistics = append([]pgdb.ColumnStatistics(nil), relation.Statistics...)
		reverseSlice(copyRelation.Statistics)
		result.Relations[i] = &copyRelation
	}
	result.Candidates = append([]pgoptimizer.RelationCandidates(nil), request.Candidates...)
	reverseSlice(result.Candidates)
	for i := range result.Candidates {
		result.Candidates[i].Candidates = append([]pgoptimizer.IndexCandidate(nil), result.Candidates[i].Candidates...)
		reverseSlice(result.Candidates[i].Candidates)
		for _, relation := range result.Relations {
			if result.Candidates[i].Relation != nil && relation.OID == result.Candidates[i].Relation.OID {
				result.Candidates[i].Relation = relation
			}
		}
	}
	return result
}

func reverseSlice[T any](values []T) {
	for left, right := 0, len(values)-1; left < right; left, right = left+1, right-1 {
		values[left], values[right] = values[right], values[left]
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
