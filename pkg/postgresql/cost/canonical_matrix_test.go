package cost

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	workloads "git.imgo.tv/ft/sql-gunyu/internal/postgresqltestworkload"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pginternal "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/internal"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
)

type canonicalGlobalCostGolden struct {
	ID               string                    `json:"id"`
	CostClass        workloads.CostClass       `json:"cost_class"`
	Recommendation   string                    `json:"recommendation"`
	ReasonCode       string                    `json:"reason_code,omitempty"`
	PublicStatus     analysis.WhatIfStatus     `json:"public_status"`
	UnsupportedCodes []analysis.DiagnosticCode `json:"unsupported_codes,omitempty"`
	Snapshot         globalCostSnapshot        `json:"snapshot"`
}

// TestCanonicalCostMatrixStructuralContract binds every canonical workload to
// an executable internal-model assertion. Native numeric calibration remains
// the responsibility of the PG16/PG17 replay and real-database suites.
func TestCanonicalCostMatrixStructuralContract(t *testing.T) {
	manifest := loadCanonicalCostManifest(t)
	if len(manifest.Cases) != 112 {
		t.Fatalf("canonical cost/syntax matrix has %d cases; want 112", len(manifest.Cases))
	}

	for _, caseDefinition := range manifest.Cases {
		caseDefinition := caseDefinition
		t.Run(caseDefinition.ID, func(t *testing.T) {
			request := canonicalMatrixRequest(caseDefinition)
			assertCanonicalRawEstimate(t, caseDefinition, request)
			assertCanonicalPublicEvaluation(t, caseDefinition, request)
		})
	}
}

func TestCanonicalGlobalCostMatrixGolden(t *testing.T) {
	manifest := loadCanonicalCostManifest(t)
	got := make([]canonicalGlobalCostGolden, 0, len(manifest.Cases))
	for _, definition := range manifest.Cases {
		request := canonicalMatrixRequest(definition)
		left := buildGlobalCostSnapshot(definition.ID, request)
		right := buildGlobalCostSnapshot(definition.ID, reverseInternalRequest(request))
		if !reflect.DeepEqual(left, right) {
			leftJSON, _ := json.MarshalIndent(left, "", "  ")
			rightJSON, _ := json.MarshalIndent(right, "", "  ")
			t.Fatalf("%s snapshot depends on relation/candidate/statistics input order\nleft:\n%s\nright:\n%s", definition.ID, leftJSON, rightJSON)
		}
		evaluation := EvaluateInternal(request)
		codes := make([]analysis.DiagnosticCode, 0, len(evaluation.Unsupported))
		for _, diagnostic := range evaluation.Unsupported {
			codes = append(codes, diagnostic.Code)
		}
		got = append(got, canonicalGlobalCostGolden{
			ID: definition.ID, CostClass: definition.Expected.CostClass,
			Recommendation: definition.Expected.Recommendation, ReasonCode: definition.Expected.ReasonCode,
			PublicStatus: evaluation.Status, UnsupportedCodes: codes, Snapshot: left,
		})
	}
	encoded, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	encoded = append(encoded, '\n')
	path := filepath.Join("testdata", "canonical_global_cost.golden.json")
	update := os.Getenv("SQL_GUNYU_UPDATE_POSTGRES_GOLDEN") == "1"
	if update {
		if err := os.WriteFile(path, encoded, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read canonical global-cost golden: %v\ngot:\n%s", err, encoded)
	}
	if !bytes.Equal(gotCanonicalJSON(t, want), encoded) {
		t.Fatalf("canonical global-cost golden mismatch; review the first semantic difference before updating with SQL_GUNYU_UPDATE_POSTGRES_GOLDEN=1")
	}
	assertCanonicalPerCaseGoldens(t, got, update)
}

func assertCanonicalPerCaseGoldens(t *testing.T, values []canonicalGlobalCostGolden, update bool) {
	t.Helper()
	directory := filepath.Join("testdata", "global_cost_golden", "canonical")
	if update {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatalf("create canonical per-case golden directory: %v", err)
		}
		for _, value := range values {
			encoded := marshalCanonicalGlobalCostGolden(t, value)
			path := filepath.Join(directory, value.ID+".golden.json")
			if err := os.WriteFile(path, encoded, 0o644); err != nil {
				t.Fatalf("write canonical per-case golden %s: %v", value.ID, err)
			}
		}
	}

	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatalf("read canonical per-case golden directory: %v", err)
	}
	wantFiles := make(map[string]canonicalGlobalCostGolden, len(values))
	for _, value := range values {
		wantFiles[value.ID+".golden.json"] = value
	}
	if len(entries) != len(wantFiles) {
		t.Fatalf("canonical per-case golden inventory has %d files; want %d", len(entries), len(wantFiles))
	}
	for _, entry := range entries {
		value, ok := wantFiles[entry.Name()]
		if entry.IsDir() || !ok {
			t.Fatalf("stale or unexpected canonical per-case golden %q", entry.Name())
		}
		raw, err := os.ReadFile(filepath.Join(directory, entry.Name()))
		if err != nil {
			t.Fatalf("read canonical per-case golden %s: %v", value.ID, err)
		}
		if !bytes.Equal(canonicalGlobalCostGoldenJSON(t, raw), marshalCanonicalGlobalCostGolden(t, value)) {
			t.Fatalf("canonical per-case golden %s mismatch; review the semantic difference before updating", value.ID)
		}
	}
}

func marshalCanonicalGlobalCostGolden(t *testing.T, value canonicalGlobalCostGolden) []byte {
	t.Helper()
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(encoded, '\n')
}

func canonicalGlobalCostGoldenJSON(t *testing.T, raw []byte) []byte {
	t.Helper()
	var decoded canonicalGlobalCostGolden
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		t.Fatalf("decode canonical per-case golden: %v", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		t.Fatalf("canonical per-case golden contains trailing JSON: %v", err)
	}
	return marshalCanonicalGlobalCostGolden(t, decoded)
}

func loadCanonicalCostManifest(t *testing.T) *workloads.Manifest {
	t.Helper()
	file, err := os.Open(filepath.Join("..", "..", "..", "tests", "postgresql", "workloads", "canonical.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	manifest, err := workloads.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func gotCanonicalJSON(t *testing.T, raw []byte) []byte {
	t.Helper()
	var decoded []canonicalGlobalCostGolden
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		t.Fatalf("decode canonical global-cost golden: %v", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		t.Fatalf("canonical global-cost golden contains trailing JSON: %v", err)
	}
	canonical, err := json.MarshalIndent(decoded, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(canonical, '\n')
}

func assertCanonicalRawEstimate(t *testing.T, definition workloads.CaseDefinition, request InternalRequest) {
	t.Helper()
	estimate := newPlanModel(request).estimate(request.Plan.Root, nil)
	if definition.ID == "PG-X-05" {
		if estimate.Status != pginternal.StatusEvaluable {
			t.Fatalf("%s local estimate should be valid before public identity comparison: %#v", definition.ID, estimate)
		}
		return
	}
	if estimate.Status == pginternal.StatusEvaluable {
		if estimate.TotalCost < estimate.StartupCost || estimate.Rows < 0 || math.IsNaN(estimate.TotalCost) || math.IsInf(estimate.TotalCost, 0) {
			t.Fatalf("%s returned unsafe raw estimate %#v", definition.ID, estimate)
		}
	}

	switch definition.Expected.CostClass {
	case workloads.CostClassCalibrated30Percent, workloads.CostClassDirectionAndShape:
		// Explicitly degraded cases have no supported candidate/operator and
		// are permitted by the plan to remain structurally not evaluable.
		if definition.Expected.Recommendation == "ACTION" && estimate.Status != pginternal.StatusEvaluable {
			t.Fatalf("%s action baseline is not evaluable: %#v", definition.ID, estimate)
		}
	case workloads.CostClassLowConfidence:
		if estimate.Status == pginternal.StatusEvaluable {
			if estimate.Confidence != analysis.ConfidenceLow || estimate.Reason == "" {
				t.Fatalf("%s low-confidence case lacks a stable reason: %#v", definition.ID, estimate)
			}
		} else if estimate.Reason == "" {
			t.Fatalf("%s degraded low-confidence case lacks a reason: %#v", definition.ID, estimate)
		}
	case workloads.CostClassNotEvaluableStats:
		if estimate.Status != pginternal.StatusNotEvaluableStats || estimate.Reason == "" {
			t.Fatalf("%s stats degradation=%#v", definition.ID, estimate)
		}
	case workloads.CostClassNotEvaluableOp:
		if estimate.Status != pginternal.StatusNotEvaluableOperator || estimate.Reason == "" {
			t.Fatalf("%s operator degradation=%#v", definition.ID, estimate)
		}
	case workloads.CostClassNotEvaluableOverflow:
		if estimate.Status != pginternal.StatusNotEvaluableOverflow || estimate.Reason == "" || estimate.TotalCost != 0 || estimate.Rows != 0 {
			t.Fatalf("%s overflow degradation=%#v", definition.ID, estimate)
		}
	default:
		t.Fatalf("%s has unhandled cost class %q", definition.ID, definition.Expected.CostClass)
	}
}

func assertCanonicalPublicEvaluation(t *testing.T, definition workloads.CaseDefinition, request InternalRequest) {
	t.Helper()
	evaluation := EvaluateInternal(request)
	if definition.Expected.Recommendation != "ACTION" {
		if len(evaluation.SelectedSuggestions) != 0 {
			t.Fatalf("%s selected an undeclared recommendation: %#v", definition.ID, evaluation.SelectedSuggestions)
		}
		assertCanonicalDiagnostic(t, definition, evaluation)
		return
	}
	if evaluation.Status != analysis.WhatIfComplete || evaluation.Baseline == nil {
		t.Fatalf("%s action evaluation=%#v", definition.ID, evaluation)
	}
	if len(evaluation.Candidates) != len(definition.CandidateIndexes) {
		t.Fatalf("%s candidate count=%d want=%d", definition.ID, len(evaluation.Candidates), len(definition.CandidateIndexes))
	}
	wantIDs := make([]string, 0, len(definition.CandidateIndexes))
	for _, candidate := range definition.CandidateIndexes {
		wantIDs = append(wantIDs, candidate.Name)
	}
	sort.Strings(wantIDs)
	gotIDs := make([]string, 0, len(evaluation.Candidates))
	bestCandidateCost := math.Inf(1)
	for _, candidate := range evaluation.Candidates {
		gotIDs = append(gotIDs, candidate.ID)
		if candidate.Status != analysis.WhatIfComplete || candidate.Estimate == nil {
			t.Fatalf("%s candidate is incomplete: %#v", definition.ID, candidate)
		}
		if definition.Expected.OutputRowsEqual && candidate.Estimate.OutputRows != evaluation.Baseline.OutputRows {
			t.Fatalf("%s changed logical output rows: baseline=%g candidate=%g", definition.ID, evaluation.Baseline.OutputRows, candidate.Estimate.OutputRows)
		}
		if candidate.Design == "" || !strings.HasPrefix(candidate.Design, "CREATE INDEX ") {
			t.Fatalf("%s candidate has no executable structured DDL: %#v", definition.ID, candidate)
		}
		bestCandidateCost = math.Min(bestCandidateCost, candidate.Estimate.Cost)
	}
	sort.Strings(gotIDs)
	if strings.Join(gotIDs, "\x00") != strings.Join(wantIDs, "\x00") {
		t.Fatalf("%s candidate identities=%v want=%v", definition.ID, gotIDs, wantIDs)
	}
	switch definition.ID {
	case "PG-S1-01":
		if bestCandidateCost >= evaluation.Baseline.Cost {
			t.Fatalf("high-selectivity candidate did not improve: baseline=%g candidate=%g", evaluation.Baseline.Cost, bestCandidateCost)
		}
	case "PG-S1-02":
		if bestCandidateCost < evaluation.Baseline.Cost || len(evaluation.SelectedSuggestions) != 0 {
			t.Fatalf("low-selectivity baseline was not retained: baseline=%g candidate=%g selected=%v", evaluation.Baseline.Cost, bestCandidateCost, evaluation.SelectedSuggestions)
		}
	case "PG-DML-04":
		if bestCandidateCost <= evaluation.Baseline.Cost || len(evaluation.SelectedSuggestions) != 0 {
			t.Fatalf("target index write maintenance did not increase cost: baseline=%g candidate=%g selected=%v", evaluation.Baseline.Cost, bestCandidateCost, evaluation.SelectedSuggestions)
		}
	}
}

func assertCanonicalDiagnostic(t *testing.T, definition workloads.CaseDefinition, evaluation *analysis.WhatIfEvaluation) {
	t.Helper()
	want := analysis.DiagnosticCode("")
	switch definition.Expected.CostClass {
	case workloads.CostClassNotEvaluableStats:
		want = analysis.DiagnosticNotEvaluableStats
	case workloads.CostClassNotEvaluableOverflow:
		want = analysis.DiagnosticNotEvaluableOverflow
	case workloads.CostClassNotEvaluableOp:
		if definition.ID == "PG-X-05" {
			want = analysis.DiagnosticPlanningContextMismatch
		} else {
			want = analysis.DiagnosticNotEvaluablePlan
		}
	}
	if want == "" {
		return
	}
	if evaluation.Status != analysis.WhatIfNotEvaluable || len(evaluation.Unsupported) == 0 || evaluation.Unsupported[0].Code != want || evaluation.Unsupported[0].Message == "" {
		t.Fatalf("%s public degradation=%#v want code=%s", definition.ID, evaluation, want)
	}
}

func canonicalMatrixRequest(definition workloads.CaseDefinition) InternalRequest {
	relations, byName := canonicalMatrixRelations(definition)
	request := InternalRequest{
		Profile: "postgresql/17/v1", ServerVersion: "17.synthetic-structural",
		Identity: pgdb.PlanningIdentity{
			Profile: "postgresql/17/v1", DatabaseOID: 1, EffectiveRoleOID: 10,
			SearchPathDigest: "canonical", RLSContextDigest: "canonical", PlannerSettingsDigest: "canonical", SnapshotDigest: "canonical",
		},
		Settings:  pginternal.DefaultSettings(),
		Relations: relations,
	}
	request.Candidates = canonicalMatrixCandidates(definition, byName)
	request.Plan = &pgexplain.NativePlan{Version: "17.synthetic-structural", Root: canonicalMatrixPlan(definition, relations)}

	switch definition.ID {
	case "PG-S1-02":
		request.Plan.Root.PlanRows = 90000
	case "PG-X-03":
		request.Relations = nil
	case "PG-X-04":
		if len(request.Relations) == 0 {
			request.Relations = []*pgdb.Relation{canonicalMatrixRelation(901, "pg_overflow", nil)}
		}
		request.Relations[0].Pages = math.MaxInt64
		request.Relations[0].Tuples = math.MaxFloat64
		request.Plan.Root.RelationOID = request.Relations[0].OID
		request.Plan.Root.Schema = request.Relations[0].Schema
		request.Plan.Root.Relation = request.Relations[0].Name
		request.Plan.Root.PlanRows = math.MaxInt64
		request.Settings.SeqPageCost = math.MaxFloat64
	case "PG-X-05":
		request.Identity.Profile = "postgresql/16/v1"
	}
	return request
}

func canonicalMatrixRelations(definition workloads.CaseDefinition) ([]*pgdb.Relation, map[string]*pgdb.Relation) {
	columns := make(map[string]map[string]struct{})
	for _, table := range definition.Tables {
		columns[table] = map[string]struct{}{"id": {}, "payload": {}, "tenant_id": {}, "status": {}, "created_at": {}, "account_id": {}, "amount": {}}
	}
	for _, candidate := range definition.CandidateIndexes {
		if columns[candidate.Table] == nil {
			columns[candidate.Table] = make(map[string]struct{})
		}
		for _, key := range candidate.Keys {
			columns[candidate.Table][key.Column] = struct{}{}
		}
		for _, include := range candidate.Include {
			columns[candidate.Table][include] = struct{}{}
		}
	}
	relations := make([]*pgdb.Relation, 0, len(definition.Tables))
	byName := make(map[string]*pgdb.Relation, len(definition.Tables))
	for i, table := range definition.Tables {
		names := make([]string, 0, len(columns[table]))
		for name := range columns[table] {
			names = append(names, name)
		}
		sort.Strings(names)
		relation := canonicalMatrixRelation(uint32(100+i), table, names)
		relations = append(relations, relation)
		byName[table] = relation
	}
	return relations, byName
}

func canonicalMatrixRelation(oid uint32, name string, columns []string) *pgdb.Relation {
	relation := &pgdb.Relation{OID: oid, NamespaceOID: 2200, Schema: "sql_gunyu_fixture", Name: name, Pages: 1000, Tuples: 100000, AllVisiblePages: 500}
	for i, name := range columns {
		relation.Columns = append(relation.Columns, pgdb.Column{AttributeNumber: int16(i + 1), Name: name, TypeName: "int8"})
		relation.Statistics = append(relation.Statistics, pgdb.ColumnStatistics{Column: name, AverageWidth: 8, NDistinct: float64(1000 + i)})
	}
	return relation
}

func canonicalMatrixCandidates(definition workloads.CaseDefinition, relations map[string]*pgdb.Relation) []pgoptimizer.RelationCandidates {
	groups := make(map[string]*pgoptimizer.RelationCandidates)
	for _, candidate := range definition.CandidateIndexes {
		design := pgoptimizer.CandidateDesign{
			Name: candidate.Name, Schema: "sql_gunyu_fixture", Table: candidate.Table,
			AccessMethod: pgoptimizer.AccessMethod(candidate.Method), Include: append([]string(nil), candidate.Include...),
		}
		for _, key := range candidate.Keys {
			design.Keys = append(design.Keys, pgoptimizer.IndexColumn{
				Name: key.Column, Direction: pgoptimizer.SortDirection(key.Direction), Nulls: pgoptimizer.NullOrdering("NULLS " + key.Nulls),
			})
		}
		group := groups[candidate.Table]
		if group == nil {
			group = &pgoptimizer.RelationCandidates{Relation: relations[candidate.Table]}
			groups[candidate.Table] = group
		}
		group.Candidates = append(group.Candidates, pgoptimizer.IndexCandidate{
			Design: design, Safe: candidate.Method == "btree",
			Suggestion: &analysis.Suggestion{ID: "PG.INDEX." + candidate.Name, Type: analysis.SuggestionIndex},
		})
	}
	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)
	result := make([]pgoptimizer.RelationCandidates, 0, len(names))
	for _, name := range names {
		result = append(result, *groups[name])
	}
	return result
}

func canonicalMatrixPlan(definition workloads.CaseDefinition, relations []*pgdb.Relation) *pgexplain.PlanNode {
	if definition.ID == "PG-X-01" {
		return &pgexplain.PlanNode{Path: "0", NodeType: "Foreign Scan", Known: false, PlanRows: 10}
	}
	if definition.ID == "PG-X-02" {
		return &pgexplain.PlanNode{Path: "0", NodeType: "Custom Scan", Known: false, PlanRows: 10}
	}
	if definition.ID == "PG-X-03" {
		return &pgexplain.PlanNode{Path: "0", NodeType: "Seq Scan", Known: true, RelationOID: 9999, Schema: "sql_gunyu_fixture", Relation: "missing", PlanRows: 10, PlanWidth: 32}
	}
	if definition.ID == "PG-S7-03" {
		scan := canonicalMatrixScan(relations[0], "0")
		scan.NodeType = "Bitmap Heap Scan"
		scan.NativeAttrs = map[string]json.RawMessage{"Lossy Heap Blocks": json.RawMessage("3")}
		relations[0].Indexes = []pgdb.Index{{
			Name: "idx_pg_lossy_bitmap", AccessMethod: "btree", Valid: true, Ready: true, Live: true,
			KeyColumns: []string{"tenant_id"},
		}}
		scan.Children = []*pgexplain.PlanNode{{
			Path: "0.0", NodeType: "Bitmap Index Scan", Known: true,
			IndexName: "idx_pg_lossy_bitmap", PlanRows: 10000,
		}}
		return scan
	}
	if definition.ID == "PG-Q3-01" || definition.ID == "PG-C2-01" {
		return &pgexplain.PlanNode{Path: "0", NodeType: "Recursive Union", Known: false, PlanRows: 100}
	}
	if definition.ID == "PG-S8-01" || definition.ID == "PG-J5-01" || definition.ID == "PG-PART-02" {
		return &pgexplain.PlanNode{Path: "0", NodeType: "Custom Scan", Known: false, PlanRows: 10}
	}

	root := canonicalMatrixJoinTree(definition, relations)
	switch {
	case strings.HasPrefix(definition.ID, "PG-A1-"):
		attrs := map[string]json.RawMessage{"Strategy": json.RawMessage(`"Plain"`)}
		if definition.ID == "PG-A1-03" || definition.ID == "PG-A1-04" {
			attrs["Strategy"] = json.RawMessage(`"Hashed"`)
		}
		root = canonicalMatrixWrapper("Aggregate", root, attrs)
		if definition.ID == "PG-A1-04" {
			root.PlanRows = 100000
			root.PlanWidth = 4096
		}
	case definition.ID == "PG-S5-01":
		root = canonicalMatrixWrapper("Sort", root, nil)
		root.SortKeys = []pgexplain.SortKey{{Expression: "created_at DESC NULLS FIRST"}}
		root = canonicalMatrixWrapper("Limit", root, nil)
		root.PlanRows = 20
	case definition.ID == "PG-S5-02":
		root = canonicalMatrixWrapper("Incremental Sort", root, nil)
		root.SortKeys = []pgexplain.SortKey{{Expression: "region_id", Presorted: true}, {Expression: "created_at DESC"}}
	case definition.ID == "PG-S6-01":
		root = canonicalMatrixWrapper("Limit", canonicalMatrixWrapper("Sort", root, nil), nil)
		root.PlanRows = 20
	case definition.ID == "PG-S7-01" || definition.ID == "PG-S7-02":
		// The standalone bitmap formula is covered separately; retain a
		// relation access baseline here so each declared candidate is ranked.
	case strings.HasPrefix(definition.ID, "PG-C1-"):
		if definition.ID == "PG-C1-02" {
			root = canonicalMatrixWrapper("Materialize", root, nil)
		} else {
			root = canonicalMatrixWrapper("Subquery Scan", root, nil)
		}
	case definition.ID == "PG-O1-01":
		root = canonicalMatrixWrapper("Append", root, nil)
	case definition.ID == "PG-O1-02":
		root = canonicalMatrixWrapper("Unique", root, nil)
	case definition.ID == "PG-O1-03":
		root = canonicalMatrixWrapper("SetOp", root, nil)
	case strings.HasPrefix(definition.ID, "PG-W1-") || definition.ID == "PG-DIST-01":
		root = canonicalMatrixWrapper("WindowAgg", root, nil)
		if definition.ID == "PG-W1-02" {
			root.Children[0] = canonicalMatrixWrapper("Sort", root.Children[0], nil)
		}
		if definition.ID == "PG-DIST-01" {
			root = canonicalMatrixWrapper("Unique", root, nil)
		}
	case definition.ID == "PG-PAR-01":
		if len(relations) > 0 {
			root.NodeType = "Parallel Seq Scan"
		}
		root = canonicalMatrixWrapper("Gather", root, nil)
	case definition.ID == "PG-PAR-02":
		root = canonicalMatrixWrapper("Gather Merge", canonicalMatrixWrapper("Sort", root, nil), nil)
	case strings.HasPrefix(definition.ID, "PG-PART-"):
		root = canonicalMatrixWrapper("Append", root, nil)
	case strings.HasPrefix(definition.ID, "PG-DML-"):
		operation := "Update"
		if definition.ID == "PG-DML-02" || definition.ID == "PG-DML-06" {
			operation = "Delete"
		} else if definition.ID == "PG-DML-03" || definition.ID == "PG-DML-04" || definition.ID == "PG-DML-07" {
			operation = "Insert"
		}
		if definition.ID == "PG-DML-03" && len(relations) > 1 {
			root = canonicalMatrixScan(relations[1], "0")
		}
		if definition.ID == "PG-DML-04" || definition.ID == "PG-DML-07" {
			root = &pgexplain.PlanNode{Path: "0", NodeType: "Result", Known: true, PlanRows: 1, PlanWidth: 24}
		}
		root = canonicalMatrixWrapper("ModifyTable", root, nil)
		root.Operation = operation
		if len(relations) > 0 {
			root.RelationOID, root.Schema, root.Relation = relations[0].OID, relations[0].Schema, relations[0].Name
		}
		if definition.ID == "PG-DML-05" && len(relations) == 1 {
			root.Children[0] = &pgexplain.PlanNode{Path: "0.0", NodeType: "Hash Join", JoinType: "Inner", Known: true, PlanRows: 10, Children: []*pgexplain.PlanNode{root.Children[0], canonicalMatrixScan(relations[0], "0.0.1")}}
		}
		if definition.ID == "PG-DML-07" {
			root.NativeAttrs = map[string]json.RawMessage{"Conflict Resolution": json.RawMessage(`"UPDATE"`)}
		}
	case definition.ID == "PG-LOCK-01":
		root = canonicalMatrixWrapper("LockRows", root, nil)
	}
	return root
}

func canonicalMatrixJoinTree(definition workloads.CaseDefinition, relations []*pgdb.Relation) *pgexplain.PlanNode {
	if len(relations) == 0 {
		return &pgexplain.PlanNode{Path: "0", NodeType: "Result", Known: true, PlanRows: 1, PlanWidth: 8}
	}
	root := canonicalMatrixScan(relations[0], "0")
	for i := 1; i < len(relations); i++ {
		joinType := "Inner"
		switch definition.ID {
		case "PG-J4-01":
			joinType = "Left"
		case "PG-J4-02":
			joinType = "Right"
		case "PG-J4-03":
			joinType = "Full"
		case "PG-Q1-01":
			joinType = "Semi"
		case "PG-Q3-02":
			joinType = "Anti"
		}
		nodeType := "Nested Loop"
		if strings.HasPrefix(definition.ID, "PG-J3-01") {
			nodeType = "Hash Join"
		} else if definition.ID == "PG-J3-02" {
			nodeType = "Merge Join"
		}
		root.Path = "0.0"
		right := canonicalMatrixScan(relations[i], "0.1")
		root = &pgexplain.PlanNode{Path: "0", NodeType: nodeType, JoinType: joinType, Known: true, PlanRows: 10, PlanWidth: 32, Children: []*pgexplain.PlanNode{root, right}}
	}
	return root
}

func canonicalMatrixScan(relation *pgdb.Relation, path string) *pgexplain.PlanNode {
	return &pgexplain.PlanNode{
		Path: path, NodeType: "Seq Scan", Known: true, RelationOID: relation.OID,
		Schema: relation.Schema, Relation: relation.Name, PlanRows: 100, PlanWidth: 32,
		Conditions: []pgexplain.Condition{{Kind: "Filter", Expression: "canonical structural predicate"}},
	}
}

func canonicalMatrixWrapper(nodeType string, child *pgexplain.PlanNode, attrs map[string]json.RawMessage) *pgexplain.PlanNode {
	child.Path = "0.0"
	return &pgexplain.PlanNode{Path: "0", NodeType: nodeType, Known: true, PlanRows: child.PlanRows, PlanWidth: max(8, child.PlanWidth), Children: []*pgexplain.PlanNode{child}, NativeAttrs: attrs}
}
