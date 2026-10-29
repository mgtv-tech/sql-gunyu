package cost

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	workloads "git.imgo.tv/ft/sql-gunyu/internal/postgresqltestworkload"
	"git.imgo.tv/ft/sql-gunyu/internal/testdbversion"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pginternal "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/internal"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	pgprofile "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/profile"
)

const canonicalPG17PhysicalReplayGoldenFile = "canonical_pg17_physical_replay.golden.json"
const canonicalPG17PhysicalReplayInputFile = "canonical_pg17_physical_replay.input.json"
const canonicalPhysicalReplayFormatVersion = 3
const canonicalPG17DatabaseVersion = "17.10"
const canonicalPG17Profile = "postgresql/17/v1"

const (
	canonicalPG17CalibrationMaxErrorPercent     = 30.0
	canonicalPG17CalibrationCases               = 112
	canonicalPG17CalibrationBaselinesEvaluable  = 101
	canonicalPG17CalibrationCandidates          = 53
	canonicalPG17CalibrationCandidatesEvaluable = 51
)

func canonicalPG17PhysicalReplayFixturePath(name string) string {
	return filepath.Join("..", "..", "..", "tests", "postgresql", "workloads", "fixtures", "postgresql-"+canonicalPG17DatabaseVersion, name)
}

type canonicalPhysicalReplayInput struct {
	FormatVersion     int                           `json:"format_version"`
	PostgreSQLVersion string                        `json:"postgresql_version"`
	Profile           string                        `json:"profile"`
	ModelRevision     string                        `json:"model_revision"`
	Settings          pginternal.Settings           `json:"settings"`
	BaseRelations     []*pgdb.Relation              `json:"base_relations"`
	Cases             []canonicalPhysicalReplayCase `json:"cases"`
}

type canonicalPhysicalReplayCase struct {
	ID            string                             `json:"id"`
	Settings      *pginternal.Settings               `json:"settings,omitempty"`
	BeforePlan    *pgexplain.PlanNode                `json:"before_plan"`
	BeforeIndexes []canonicalReplayRelationIndexes   `json:"before_index_overrides,omitempty"`
	Candidates    []canonicalPhysicalReplayCandidate `json:"candidates,omitempty"`
}

type canonicalPhysicalReplayCandidate struct {
	Name              string                           `json:"name"`
	CreatedIndexNames []string                         `json:"created_index_names"`
	AfterPlan         *pgexplain.PlanNode              `json:"after_plan"`
	AfterIndexes      []canonicalReplayRelationIndexes `json:"after_index_overrides,omitempty"`
}

type canonicalReplayRelationIndexes struct {
	RelationOID uint32       `json:"relation_oid"`
	Indexes     []pgdb.Index `json:"indexes"`
}

type canonicalPhysicalReplayCapture struct {
	input  canonicalPhysicalReplayInput
	oidMap map[uint32]uint32
}

type canonicalPhysicalReplayGolden struct {
	PostgreSQLVersion           string                              `json:"postgresql_version"`
	Profile                     string                              `json:"profile"`
	Provider                    analysis.CostProvider               `json:"provider"`
	ModelRevision               string                              `json:"model_revision"`
	TotalCases                  int                                 `json:"total_cases"`
	ModelBaselinesEvaluable     int                                 `json:"model_baselines_evaluable"`
	BaselinePlanMatches         int                                 `json:"baseline_plan_matches"`
	DeclaredCandidates          int                                 `json:"declared_candidates"`
	PhysicalCandidatesEvaluable int                                 `json:"physical_model_candidates_evaluable"`
	CandidatePlanMatches        int                                 `json:"candidate_plan_matches"`
	WithinThirtyPercent         int                                 `json:"within_thirty_percent"`
	Cases                       []canonicalPhysicalReplayGoldenCase `json:"cases"`
}

type canonicalPhysicalReplayGoldenCase struct {
	ID         string                                   `json:"id"`
	Title      string                                   `json:"title"`
	Before     canonicalPhysicalReplayGoldenComparison  `json:"before"`
	Candidates []canonicalPhysicalReplayGoldenCandidate `json:"candidates,omitempty"`
}

type canonicalPhysicalReplayGoldenCandidate struct {
	Name                string                                  `json:"name"`
	NativeUsedCandidate bool                                    `json:"native_used_candidate"`
	After               canonicalPhysicalReplayGoldenComparison `json:"after"`
}

type canonicalPhysicalReplayGoldenComparison struct {
	PostgreSQLCost float64           `json:"postgresql_cost"`
	ModelStatus    pginternal.Status `json:"model_status"`
	ModelCost      *float64          `json:"model_cost,omitempty"`
	ErrorPercent   *float64          `json:"relative_error_percent,omitempty"`
	PlanMatches    bool              `json:"plan_matches"`
	PostgreSQLPlan string            `json:"postgresql_plan"`
	ModelPlan      string            `json:"model_plan"`
	Reason         string            `json:"reason,omitempty"`
}

// TestCanonicalPG17PhysicalReplayGolden recomputes every before/after internal
// estimate from committed plans, settings, metadata, and statistics. It never
// opens a database or reads a DSN.
func TestCanonicalPG17PhysicalReplayGolden(t *testing.T) {
	t.Setenv("SQL_GUNYU_POSTGRES_TEST_DSN", "offline-golden-must-not-read-dsn")
	input := readCanonicalPhysicalReplayInput(t)
	replayed := replayCanonicalPhysicalInput(t, input)
	assertCanonicalPG17CalibrationGate(t, replayed)
	got := buildCanonicalPhysicalReplayGolden(replayed)
	golden := readCanonicalPhysicalReplayGolden(t)
	if !bytes.Equal(marshalCanonicalPhysicalReplayGolden(t, golden), marshalCanonicalPhysicalReplayGolden(t, got)) {
		t.Fatal("offline PG17 physical replay differs from the reviewed golden")
	}
	manifest := loadCanonicalCostManifest(t)
	if golden.TotalCases != len(manifest.Cases) || len(golden.Cases) != len(manifest.Cases) {
		t.Fatalf("physical replay golden cases=%d/%d want=%d", golden.TotalCases, len(golden.Cases), len(manifest.Cases))
	}
	if golden.DeclaredCandidates != 53 || golden.PhysicalCandidatesEvaluable > golden.DeclaredCandidates || golden.CandidatePlanMatches > golden.DeclaredCandidates {
		t.Fatalf("physical replay golden candidate summary is invalid: %#v", golden)
	}

	definitions := make(map[string][]string, len(manifest.Cases))
	for _, definition := range manifest.Cases {
		definitions[definition.ID] = nil
		for _, candidate := range definition.CandidateIndexes {
			definitions[definition.ID] = append(definitions[definition.ID], candidate.Name)
		}
	}
	previousID := ""
	for _, item := range golden.Cases {
		wantCandidates, ok := definitions[item.ID]
		if !ok {
			t.Fatalf("physical replay golden contains unknown case %s", item.ID)
		}
		if item.ID <= previousID {
			t.Fatalf("physical replay golden cases are not strictly sorted: %s then %s", previousID, item.ID)
		}
		previousID = item.ID
		if len(item.Candidates) != len(wantCandidates) {
			t.Fatalf("physical replay golden %s candidates=%d want=%d", item.ID, len(item.Candidates), len(wantCandidates))
		}
		if item.Before.PostgreSQLPlan == "" || item.Before.ModelPlan == "" || item.Before.ModelStatus == "" {
			t.Fatalf("physical replay golden %s has incomplete baseline evidence", item.ID)
		}
		for candidateIndex, candidate := range item.Candidates {
			if candidate.Name != wantCandidates[candidateIndex] {
				t.Fatalf("physical replay golden %s candidate[%d]=%s want=%s", item.ID, candidateIndex, candidate.Name, wantCandidates[candidateIndex])
			}
			if candidate.Name == "" || candidate.After.PostgreSQLPlan == "" || candidate.After.ModelPlan == "" || candidate.After.ModelStatus == "" {
				t.Fatalf("physical replay golden %s has incomplete candidate evidence: %#v", item.ID, candidate)
			}
		}
	}
}

func TestCanonicalPG17CalibrationGateRejectsOutlierWithoutGoldenComparison(t *testing.T) {
	report := canonicalRealIndexReport{
		TotalCases: canonicalPG17CalibrationCases,
		Cases:      make([]canonicalRealIndexCaseReport, canonicalPG17CalibrationCases),
	}
	for i := range report.Cases {
		report.Cases[i].ID = fmt.Sprintf("PG-CAL-%03d", i)
		if i < canonicalPG17CalibrationBaselinesEvaluable {
			errorPercent := 10.0
			report.Cases[i].ModelBaseline.Status = pginternal.StatusEvaluable
			report.Cases[i].BaselineErrorPct = &errorPercent
		} else {
			report.Cases[i].ModelBaseline.Status = pginternal.StatusNotEvaluableOperator
			report.Cases[i].ModelBaseline.Reason = "unsupported test operator"
		}
	}
	for i := 0; i < canonicalPG17CalibrationCandidates; i++ {
		errorPercent := 10.0
		candidate := canonicalRealIndexCandidateReport{
			Name: fmt.Sprintf("idx_cal_%03d", i),
			PhysicalModel: canonicalModelEstimateReport{
				Status: pginternal.StatusEvaluable,
			},
			RelativeErrorPct: &errorPercent,
		}
		if i >= canonicalPG17CalibrationCandidatesEvaluable {
			candidate.PhysicalModel.Status = pginternal.StatusNotEvaluableStats
			candidate.PhysicalModel.Reason = "missing test statistics"
			candidate.RelativeErrorPct = nil
		}
		report.Cases[i].Candidates = append(report.Cases[i].Candidates, candidate)
	}
	if err := validateCanonicalPG17Calibration(report); err != nil {
		t.Fatalf("valid synthetic calibration report rejected: %v", err)
	}
	*report.Cases[0].Candidates[0].RelativeErrorPct = canonicalPG17CalibrationMaxErrorPercent + 0.01
	if err := validateCanonicalPG17Calibration(report); err == nil {
		t.Fatal("calibration gate accepted an outlier without consulting the golden")
	}
}

func TestCanonicalPhysicalReplayRejectsDifferentPostgreSQLVersion(t *testing.T) {
	if err := validateCanonicalPhysicalReplayVersion(canonicalPhysicalReplayInput{PostgreSQLVersion: canonicalPG17DatabaseVersion}); err != nil {
		t.Fatalf("matching PostgreSQL fixture version rejected: %v", err)
	}
	if err := validateCanonicalPhysicalReplayVersion(canonicalPhysicalReplayInput{PostgreSQLVersion: "16.12"}); err == nil {
		t.Fatal("PG16 input was accepted against PG17 expectations")
	}
}

func assertCanonicalPG17CalibrationGate(t *testing.T, report canonicalRealIndexReport) {
	t.Helper()
	if err := validateCanonicalPG17Calibration(report); err != nil {
		t.Fatalf("PG17 independent calibration gate failed: %v", err)
	}
}

func validateCanonicalPG17Calibration(report canonicalRealIndexReport) error {
	if report.TotalCases != canonicalPG17CalibrationCases || len(report.Cases) != canonicalPG17CalibrationCases {
		return fmt.Errorf("cases=%d/%d want=%d", report.TotalCases, len(report.Cases), canonicalPG17CalibrationCases)
	}
	seenCases := make(map[string]struct{}, len(report.Cases))
	baselinesEvaluable := 0
	candidates := 0
	candidatesEvaluable := 0
	for _, item := range report.Cases {
		if item.ID == "" {
			return fmt.Errorf("calibration report contains an empty case ID")
		}
		if _, duplicate := seenCases[item.ID]; duplicate {
			return fmt.Errorf("calibration report duplicates case %s", item.ID)
		}
		seenCases[item.ID] = struct{}{}
		if item.ModelBaseline.Status == pginternal.StatusEvaluable {
			baselinesEvaluable++
			if item.BaselineErrorPct == nil || *item.BaselineErrorPct > canonicalPG17CalibrationMaxErrorPercent {
				return fmt.Errorf("%s baseline error=%v exceeds %.0f%%", item.ID, item.BaselineErrorPct, canonicalPG17CalibrationMaxErrorPercent)
			}
		} else if item.BaselineErrorPct != nil || item.ModelBaseline.Reason == "" {
			return fmt.Errorf("%s non-evaluable baseline has error=%v reason=%q", item.ID, item.BaselineErrorPct, item.ModelBaseline.Reason)
		}
		for _, candidate := range item.Candidates {
			candidates++
			if candidate.Name == "" {
				return fmt.Errorf("%s has a candidate without a name", item.ID)
			}
			if candidate.PhysicalModel.Status == pginternal.StatusEvaluable {
				candidatesEvaluable++
				if candidate.RelativeErrorPct == nil || *candidate.RelativeErrorPct > canonicalPG17CalibrationMaxErrorPercent {
					return fmt.Errorf("%s/%s candidate error=%v exceeds %.0f%%", item.ID, candidate.Name, candidate.RelativeErrorPct, canonicalPG17CalibrationMaxErrorPercent)
				}
			} else if candidate.RelativeErrorPct != nil || candidate.PhysicalModel.Reason == "" {
				return fmt.Errorf("%s/%s non-evaluable candidate has error=%v reason=%q", item.ID, candidate.Name, candidate.RelativeErrorPct, candidate.PhysicalModel.Reason)
			}
		}
	}
	if baselinesEvaluable != canonicalPG17CalibrationBaselinesEvaluable {
		return fmt.Errorf("evaluable baselines=%d want=%d", baselinesEvaluable, canonicalPG17CalibrationBaselinesEvaluable)
	}
	if candidates != canonicalPG17CalibrationCandidates || candidatesEvaluable != canonicalPG17CalibrationCandidatesEvaluable {
		return fmt.Errorf("candidates=%d evaluable=%d want=%d/%d", candidates, candidatesEvaluable, canonicalPG17CalibrationCandidates, canonicalPG17CalibrationCandidatesEvaluable)
	}
	return nil
}

func TestCanonicalPG17PhysicalReplayCostOutlierRegressions(t *testing.T) {
	replayed := replayCanonicalPhysicalInput(t, readCanonicalPhysicalReplayInput(t))
	wantCandidates := map[string]string{
		"PG-J2-01": "idx_pg_j2_01_account",
		"PG-O1-01": "idx_pg_o1_01_tenant",
		"PG-S7-01": "idx_pg_s7_01_status",
	}
	seen := make(map[string]bool, len(wantCandidates))
	for _, item := range replayed.Cases {
		wantCandidate, ok := wantCandidates[item.ID]
		if !ok {
			continue
		}
		for _, candidate := range item.Candidates {
			if candidate.Name != wantCandidate {
				continue
			}
			seen[item.ID] = true
			if candidate.PhysicalModel.Status != pginternal.StatusEvaluable || candidate.RelativeErrorPct == nil || *candidate.RelativeErrorPct > 30 {
				t.Fatalf("%s/%s physical replay remains outside 30%%: PG=%g model=%#v error=%v", item.ID, candidate.Name, candidate.Native.TotalCost, candidate.PhysicalModel, candidate.RelativeErrorPct)
			}
		}
	}
	for id := range wantCandidates {
		if !seen[id] {
			t.Fatalf("physical replay regression candidate for %s is absent", id)
		}
	}
}

func TestCanonicalPG17DiagnosticCasesHaveExplicitNoCandidateSemantics(t *testing.T) {
	replayed := replayCanonicalPhysicalInput(t, readCanonicalPhysicalReplayInput(t))
	seen := make(map[string]bool, 2)
	for _, item := range replayed.Cases {
		switch item.ID {
		case "PG-S7-03":
			seen[item.ID] = true
			if len(item.Candidates) != 0 || item.NativeBaseline.RootOperator != "Bitmap Heap Scan" || item.ModelBaseline.Status != pginternal.StatusNotEvaluableOperator || item.NoCandidateReason == "" {
				t.Fatalf("PG-S7-03 diagnostic contract=%#v", item)
			}
		case "PG-S8-01":
			seen[item.ID] = true
			if len(item.Candidates) != 0 || item.NativeBaseline.RootOperator != "Seq Scan" || item.ModelBaseline.Status != pginternal.StatusEvaluable || item.NoCandidateReason == "" {
				t.Fatalf("PG-S8-01 diagnostic contract=%#v", item)
			}
		}
	}
	if !seen["PG-S7-03"] || !seen["PG-S8-01"] {
		t.Fatalf("diagnostic physical replay cases are incomplete: %v", seen)
	}
}

func TestCanonicalPhysicalReplayGoldenProjectionPreservesUnavailableAndMismatch(t *testing.T) {
	report := canonicalRealIndexReport{
		PostgreSQLVersion: "17.test", Profile: "postgresql/17/v1",
		Provider: analysis.CostProviderPostgreSQLInternal, ModelRevision: "test-model", TotalCases: 1,
		Cases: []canonicalRealIndexCaseReport{{
			ID: "PG-TEST", Title: "boundary",
			NativeBaseline:   canonicalNativePlanReport{TotalCost: 10, Plan: &canonicalPlanNodeReport{Operator: "SEQ_SCAN"}},
			ModelBaseline:    canonicalModelEstimateReport{Status: pginternal.StatusEvaluable, Cost: 9, Plan: &canonicalPlanNodeReport{Operator: "INDEX_SCAN"}},
			BaselineErrorPct: float64Pointer(10), BaselinePlanMatches: false,
			Candidates: []canonicalRealIndexCandidateReport{{
				Name:   "idx_boundary",
				Native: canonicalNativePlanReport{TotalCost: 5, Plan: &canonicalPlanNodeReport{Operator: "INDEX_SCAN"}},
				PhysicalModel: canonicalModelEstimateReport{
					Status: pginternal.StatusNotEvaluableStats, Reason: "missing stats",
					Plan: &canonicalPlanNodeReport{Operator: "INDEX_SCAN"},
				},
				PlanMatches: true,
			}},
		}},
	}
	got := buildCanonicalPhysicalReplayGolden(report)
	same := buildCanonicalPhysicalReplayGolden(report)
	if !bytes.Equal(marshalCanonicalPhysicalReplayGolden(t, got), marshalCanonicalPhysicalReplayGolden(t, same)) {
		t.Fatal("identical physical replay reports did not produce identical golden bytes")
	}
	if got.Cases[0].Before.PlanMatches || got.Cases[0].Before.ModelCost == nil || *got.Cases[0].Before.ModelCost != 9 {
		t.Fatalf("baseline mismatch/evaluable cost was not preserved: %#v", got.Cases[0].Before)
	}
	same.Cases[0].Before.PostgreSQLCost++
	if bytes.Equal(marshalCanonicalPhysicalReplayGolden(t, got), marshalCanonicalPhysicalReplayGolden(t, same)) {
		t.Fatal("a changed PostgreSQL cost did not change the golden bytes")
	}
	after := got.Cases[0].Candidates[0].After
	if after.ModelCost != nil || after.ErrorPercent != nil || after.ModelStatus != pginternal.StatusNotEvaluableStats || after.Reason != "missing stats" {
		t.Fatalf("unavailable candidate boundary was not preserved: %#v", after)
	}
}

func TestCanonicalPhysicalReplayNormalizationUsesStableIdentities(t *testing.T) {
	relations := []*pgdb.Relation{
		{OID: 900, NamespaceOID: 2200, Schema: "fixture", Name: "z_items", Columns: []pgdb.Column{{Name: "id", TypeOID: 20, CollationOID: 100}}, PartitionInventory: []pgdb.Partition{
			{RelationOID: 900, Schema: "fixture", Name: "z_items"},
			{RelationOID: 777, ParentOID: 900, Schema: "fixture", Name: "z_items_p1"},
		}},
		{OID: 400, NamespaceOID: 2200, Schema: "fixture", Name: "a_accounts", Partitions: []pgdb.Partition{{RelationOID: 400, ParentOID: 900}}},
	}
	capture, err := newCanonicalPhysicalReplayCapture("17.test", pginternal.DefaultSettings(), relations)
	if err != nil {
		t.Fatal(err)
	}
	if capture.oidMap[400] != 10000 || capture.oidMap[900] != 10001 || capture.oidMap[777] != 10002 {
		t.Fatalf("stable OID map=%v", capture.oidMap)
	}
	if capture.input.BaseRelations[0].NamespaceOID != 0 || capture.input.BaseRelations[1].Columns[0].TypeOID != 0 || capture.input.BaseRelations[1].Columns[0].CollationOID != 0 ||
		capture.input.BaseRelations[0].Partitions[0].RelationOID != 10000 || capture.input.BaseRelations[1].PartitionInventory[1].RelationOID != 10002 || capture.input.BaseRelations[1].PartitionInventory[1].ParentOID != 10001 {
		t.Fatalf("unstable catalog identities survived normalization: %#v", capture.input.BaseRelations)
	}
	plan, err := normalizeCanonicalReplayPlan(&pgexplain.PlanNode{NodeType: "Seq Scan", RelationOID: 777}, capture.oidMap)
	if err != nil || plan.RelationOID != 10002 {
		t.Fatalf("normalized plan=%#v error=%v", plan, err)
	}
	if _, err := normalizeCanonicalReplayPlan(&pgexplain.PlanNode{NodeType: "Seq Scan", RelationOID: 123}, capture.oidMap); err == nil {
		t.Fatal("plan with an unknown live OID was accepted")
	}
}

func TestCanonicalPhysicalReplayPreservesCaseSpecificSettings(t *testing.T) {
	relations := []*pgdb.Relation{{OID: 900, Schema: "fixture", Name: "items"}}
	base := pginternal.DefaultSettings()
	capture, err := newCanonicalPhysicalReplayCapture("17.test", base, relations)
	if err != nil {
		t.Fatal(err)
	}
	constrained := base
	constrained.WorkMemBytes = 64 * 1024
	item, err := capture.captureCase("PG-TEST", &pgexplain.PlanNode{NodeType: "Seq Scan", RelationOID: 900}, constrained, relations)
	if err != nil {
		t.Fatal(err)
	}
	if item.Settings == nil || item.Settings.WorkMemBytes != constrained.WorkMemBytes {
		t.Fatalf("case-specific settings were not retained: %#v", item.Settings)
	}
	ordinary, err := capture.captureCase("PG-DEFAULT", &pgexplain.PlanNode{NodeType: "Seq Scan", RelationOID: 900}, base, relations)
	if err != nil {
		t.Fatal(err)
	}
	if ordinary.Settings != nil {
		t.Fatalf("base settings were redundantly copied: %#v", ordinary.Settings)
	}
}

func newCanonicalPhysicalReplayCapture(version string, settings pginternal.Settings, relations []*pgdb.Relation) (*canonicalPhysicalReplayCapture, error) {
	oidMap := make(map[uint32]uint32, len(relations))
	ordered := append([]*pgdb.Relation(nil), relations...)
	sort.Slice(ordered, func(i, j int) bool {
		left, right := ordered[i], ordered[j]
		if left.Schema != right.Schema {
			return left.Schema < right.Schema
		}
		if left.Name != right.Name {
			return left.Name < right.Name
		}
		return left.OID < right.OID
	})
	for index, relation := range ordered {
		if relation == nil || relation.OID == 0 {
			return nil, fmt.Errorf("physical replay base relation[%d] has no OID", index)
		}
		oidMap[relation.OID] = uint32(10000 + index)
	}
	type inventoryIdentity struct {
		oid          uint32
		schema, name string
	}
	inventoryByOID := make(map[uint32]inventoryIdentity)
	for _, relation := range ordered {
		if relation == nil {
			continue
		}
		for _, partition := range relation.PartitionInventory {
			if partition.RelationOID == 0 {
				continue
			}
			if _, base := oidMap[partition.RelationOID]; base {
				continue
			}
			inventoryByOID[partition.RelationOID] = inventoryIdentity{oid: partition.RelationOID, schema: partition.Schema, name: partition.Name}
		}
	}
	inventory := make([]inventoryIdentity, 0, len(inventoryByOID))
	for _, identity := range inventoryByOID {
		inventory = append(inventory, identity)
	}
	sort.Slice(inventory, func(i, j int) bool {
		if inventory[i].schema != inventory[j].schema {
			return inventory[i].schema < inventory[j].schema
		}
		if inventory[i].name != inventory[j].name {
			return inventory[i].name < inventory[j].name
		}
		return inventory[i].oid < inventory[j].oid
	})
	for index, identity := range inventory {
		oidMap[identity.oid] = uint32(10000 + len(ordered) + index)
	}
	normalized, err := normalizeCanonicalReplayRelations(relations, oidMap)
	if err != nil {
		return nil, err
	}
	return &canonicalPhysicalReplayCapture{
		oidMap: oidMap,
		input: canonicalPhysicalReplayInput{
			FormatVersion:     canonicalPhysicalReplayFormatVersion,
			PostgreSQLVersion: version, Profile: canonicalPG17Profile,
			ModelRevision: pgprofile.CostModelRevision, Settings: settings,
			BaseRelations: normalized,
		},
	}, nil
}

func (capture *canonicalPhysicalReplayCapture) captureCase(id string, plan *pgexplain.PlanNode, settings pginternal.Settings, relations []*pgdb.Relation) (canonicalPhysicalReplayCase, error) {
	if capture == nil {
		return canonicalPhysicalReplayCase{}, nil
	}
	overrides, err := capture.indexOverrides(relations)
	if err != nil {
		return canonicalPhysicalReplayCase{}, fmt.Errorf("physical replay case %s baseline metadata: %w", id, err)
	}
	normalizedPlan, err := normalizeCanonicalReplayPlan(plan, capture.oidMap)
	if err != nil {
		return canonicalPhysicalReplayCase{}, fmt.Errorf("physical replay case %s baseline plan: %w", id, err)
	}
	item := canonicalPhysicalReplayCase{ID: id, BeforePlan: normalizedPlan, BeforeIndexes: overrides}
	if !reflect.DeepEqual(settings, capture.input.Settings) {
		caseSettings := settings
		item.Settings = &caseSettings
	}
	return item, nil
}

func (capture *canonicalPhysicalReplayCapture) captureCandidate(item *canonicalPhysicalReplayCase, name string, createdIndexNames []string, plan *pgexplain.PlanNode, settings pginternal.Settings, relations []*pgdb.Relation) error {
	if capture == nil {
		return nil
	}
	if item == nil || item.ID == "" {
		return fmt.Errorf("physical replay candidate %s has no case", name)
	}
	wantSettings := capture.input.Settings
	if item.Settings != nil {
		wantSettings = *item.Settings
	}
	if !reflect.DeepEqual(settings, wantSettings) {
		return fmt.Errorf("physical replay candidate %s planner settings differ from the base capture", name)
	}
	overrides, err := capture.indexOverrides(relations)
	if err != nil {
		return fmt.Errorf("physical replay candidate %s metadata: %w", name, err)
	}
	normalizedPlan, err := normalizeCanonicalReplayPlan(plan, capture.oidMap)
	if err != nil {
		return fmt.Errorf("physical replay candidate %s plan: %w", name, err)
	}
	item.Candidates = append(item.Candidates, canonicalPhysicalReplayCandidate{
		Name: name, CreatedIndexNames: append([]string(nil), createdIndexNames...),
		AfterPlan: normalizedPlan, AfterIndexes: overrides,
	})
	return nil
}

func (capture *canonicalPhysicalReplayCapture) finishCase(item canonicalPhysicalReplayCase) {
	if capture == nil {
		return
	}
	capture.input.Cases = append(capture.input.Cases, item)
}

func (capture *canonicalPhysicalReplayCapture) indexOverrides(relations []*pgdb.Relation) ([]canonicalReplayRelationIndexes, error) {
	normalized, err := normalizeCanonicalReplayRelations(relations, capture.oidMap)
	if err != nil {
		return nil, err
	}
	if len(normalized) != len(capture.input.BaseRelations) {
		return nil, fmt.Errorf("relation count=%d want=%d", len(normalized), len(capture.input.BaseRelations))
	}
	var result []canonicalReplayRelationIndexes
	for index := range normalized {
		current, baseline := normalized[index], capture.input.BaseRelations[index]
		currentWithoutIndexes := *current
		baselineWithoutIndexes := *baseline
		currentWithoutIndexes.Indexes = nil
		baselineWithoutIndexes.Indexes = nil
		if !reflect.DeepEqual(currentWithoutIndexes, baselineWithoutIndexes) {
			return nil, fmt.Errorf("non-index metadata drifted for %s.%s", current.Schema, current.Name)
		}
		if reflect.DeepEqual(current.Indexes, baseline.Indexes) {
			continue
		}
		result = append(result, canonicalReplayRelationIndexes{
			RelationOID: current.OID, Indexes: append([]pgdb.Index(nil), current.Indexes...),
		})
	}
	return result, nil
}

func normalizeCanonicalReplayRelations(relations []*pgdb.Relation, oidMap map[uint32]uint32) ([]*pgdb.Relation, error) {
	cloned, err := cloneCanonicalReplayRelations(relations)
	if err != nil {
		return nil, err
	}
	for _, relation := range cloned {
		stableOID, ok := oidMap[relation.OID]
		if !ok {
			return nil, fmt.Errorf("relation %s.%s OID %d is outside the base snapshot", relation.Schema, relation.Name, relation.OID)
		}
		relation.OID = stableOID
		relation.NamespaceOID = 0
		relation.StatisticsMaintenance = pgdb.StatisticsMaintenance{}
		for columnIndex := range relation.Columns {
			relation.Columns[columnIndex].TypeOID = 0
			relation.Columns[columnIndex].CollationOID = 0
		}
		for indexIndex := range relation.Indexes {
			relation.Indexes[indexIndex].OID = 0
		}
		for partitionIndex := range relation.Partitions {
			if err := normalizeCanonicalPartition(&relation.Partitions[partitionIndex], oidMap); err != nil {
				return nil, err
			}
		}
		for partitionIndex := range relation.PartitionInventory {
			if err := normalizeCanonicalPartition(&relation.PartitionInventory[partitionIndex], oidMap); err != nil {
				return nil, err
			}
		}
		sort.Slice(relation.PartitionInventory, func(i, j int) bool {
			return relation.PartitionInventory[i].RelationOID < relation.PartitionInventory[j].RelationOID
		})
		sort.Slice(relation.Indexes, func(i, j int) bool { return relation.Indexes[i].Name < relation.Indexes[j].Name })
		sort.Slice(relation.Statistics, func(i, j int) bool { return relation.Statistics[i].Column < relation.Statistics[j].Column })
		sort.Slice(relation.ExtendedStatistics, func(i, j int) bool { return relation.ExtendedStatistics[i].Name < relation.ExtendedStatistics[j].Name })
	}
	sort.Slice(cloned, func(i, j int) bool { return cloned[i].OID < cloned[j].OID })
	return cloned, nil
}

func normalizeCanonicalPartition(partition *pgdb.Partition, oidMap map[uint32]uint32) error {
	if partition == nil {
		return nil
	}
	if partition.RelationOID != 0 {
		stable, ok := oidMap[partition.RelationOID]
		if !ok {
			return fmt.Errorf("partition relation OID %d is outside the base snapshot and inventory", partition.RelationOID)
		}
		partition.RelationOID = stable
	}
	if partition.ParentOID != 0 {
		stable, ok := oidMap[partition.ParentOID]
		if !ok {
			return fmt.Errorf("partition parent OID %d is outside the base snapshot and inventory", partition.ParentOID)
		}
		partition.ParentOID = stable
	}
	return nil
}

func cloneCanonicalReplayRelations(relations []*pgdb.Relation) ([]*pgdb.Relation, error) {
	encoded, err := json.Marshal(relations)
	if err != nil {
		return nil, fmt.Errorf("encode physical replay relations: %w", err)
	}
	var result []*pgdb.Relation
	if err := json.Unmarshal(encoded, &result); err != nil {
		return nil, fmt.Errorf("decode physical replay relations: %w", err)
	}
	return result, nil
}

func normalizeCanonicalReplayPlan(node *pgexplain.PlanNode, oidMap map[uint32]uint32) (*pgexplain.PlanNode, error) {
	if node == nil {
		return nil, fmt.Errorf("plan root is nil")
	}
	result := *node
	result.Children = nil
	if node.RelationOID != 0 {
		stableOID, ok := oidMap[node.RelationOID]
		if !ok {
			return nil, fmt.Errorf("plan relation OID %d is outside the base snapshot", node.RelationOID)
		}
		result.RelationOID = stableOID
	}
	if node.NativeAttrs != nil {
		result.NativeAttrs = make(map[string]json.RawMessage, len(node.NativeAttrs))
		for key, value := range node.NativeAttrs {
			result.NativeAttrs[key] = append(json.RawMessage(nil), value...)
		}
	}
	for _, child := range node.Children {
		normalizedChild, err := normalizeCanonicalReplayPlan(child, oidMap)
		if err != nil {
			return nil, err
		}
		result.Children = append(result.Children, normalizedChild)
	}
	return &result, nil
}

func replayCanonicalPhysicalInput(t *testing.T, input canonicalPhysicalReplayInput) canonicalRealIndexReport {
	t.Helper()
	manifest := loadCanonicalCostManifest(t)
	definitions := make(map[string]workloads.CaseDefinition, len(manifest.Cases))
	manifestCandidates := make(map[string][]string, len(manifest.Cases))
	for _, definition := range manifest.Cases {
		definitions[definition.ID] = definition
		for _, candidate := range definition.CandidateIndexes {
			manifestCandidates[definition.ID] = append(manifestCandidates[definition.ID], candidate.Name)
		}
	}

	report := canonicalRealIndexReport{
		PostgreSQLVersion: input.PostgreSQLVersion, Profile: input.Profile,
		Provider: analysis.CostProviderPostgreSQLInternal, ModelRevision: input.ModelRevision,
		TotalCases: len(input.Cases),
	}
	for _, replayCase := range input.Cases {
		definition, ok := definitions[replayCase.ID]
		if !ok {
			t.Fatalf("offline physical replay contains unknown case %s", replayCase.ID)
		}
		beforeRelations := applyCanonicalReplayIndexOverrides(t, input.BaseRelations, replayCase.BeforeIndexes)
		settings := input.Settings
		if replayCase.Settings != nil {
			settings = *replayCase.Settings
		}
		beforeModel := newPlanModel(InternalRequest{Settings: settings, Relations: beforeRelations})
		beforeEstimate := beforeModel.estimate(replayCase.BeforePlan, nil)
		caseReport := canonicalRealIndexCaseReport{
			ID: replayCase.ID, Title: definition.Title, NoCandidateReason: definition.Expected.NoCandidateReason,
			NativeBaseline:     nativePlanReport(&pgexplain.NativePlan{Version: input.PostgreSQLVersion, Root: replayCase.BeforePlan}),
			ModelBaseline:      modelPlanEstimateReport(beforeModel, replayCase.BeforePlan, beforeEstimate),
			AllComparisonsMade: true,
		}
		if want := definition.Expected.NativeBaselineRoot; want != "" && replayCase.BeforePlan.NodeType != want {
			t.Fatalf("offline physical replay native baseline root for %s=%s want=%s", replayCase.ID, replayCase.BeforePlan.NodeType, want)
		}
		caseReport.BaselinePlanMatches = plansMatch(caseReport.NativeBaseline.Plan, caseReport.ModelBaseline.Plan)
		if beforeEstimate.Status == pginternal.StatusEvaluable {
			value := relativeErrorPercent(beforeEstimate.TotalCost, replayCase.BeforePlan.TotalCost)
			caseReport.BaselineErrorPct = &value
		}
		wantCandidates := manifestCandidates[replayCase.ID]
		if len(replayCase.Candidates) != len(wantCandidates) {
			t.Fatalf("offline physical replay %s candidates=%d want=%d", replayCase.ID, len(replayCase.Candidates), len(wantCandidates))
		}
		for candidateIndex, replayCandidate := range replayCase.Candidates {
			if replayCandidate.Name != wantCandidates[candidateIndex] {
				t.Fatalf("offline physical replay %s candidate[%d]=%s want=%s", replayCase.ID, candidateIndex, replayCandidate.Name, wantCandidates[candidateIndex])
			}
			afterRelations := applyCanonicalReplayIndexOverrides(t, input.BaseRelations, replayCandidate.AfterIndexes)
			afterModel := newPlanModel(InternalRequest{Settings: settings, Relations: afterRelations})
			afterEstimate := afterModel.estimate(replayCandidate.AfterPlan, nil)
			native := nativePlanReport(&pgexplain.NativePlan{Version: input.PostgreSQLVersion, Root: replayCandidate.AfterPlan})
			candidateReport := canonicalRealIndexCandidateReport{
				Name: replayCandidate.Name, CreatedIndexNames: append([]string(nil), replayCandidate.CreatedIndexNames...),
				Native: native, PhysicalModel: modelPlanEstimateReport(afterModel, replayCandidate.AfterPlan, afterEstimate),
				NativeUsedCandidate: nativePlanUsesAnyIndex(&pgexplain.NativePlan{Root: replayCandidate.AfterPlan}, replayCandidate.CreatedIndexNames),
			}
			candidateReport.PlanMatches = plansMatch(candidateReport.Native.Plan, candidateReport.PhysicalModel.Plan)
			if afterEstimate.Status == pginternal.StatusEvaluable {
				value := relativeErrorPercent(afterEstimate.TotalCost, replayCandidate.AfterPlan.TotalCost)
				candidateReport.RelativeErrorPct = &value
			}
			caseReport.Candidates = append(caseReport.Candidates, candidateReport)
		}
		report.Cases = append(report.Cases, caseReport)
	}
	sort.Slice(report.Cases, func(i, j int) bool { return report.Cases[i].ID < report.Cases[j].ID })
	summarizeCanonicalPhysicalReplay(&report)
	return report
}

func applyCanonicalReplayIndexOverrides(t *testing.T, base []*pgdb.Relation, overrides []canonicalReplayRelationIndexes) []*pgdb.Relation {
	t.Helper()
	result, err := cloneCanonicalReplayRelations(base)
	if err != nil {
		t.Fatal(err)
	}
	byOID := make(map[uint32]*pgdb.Relation, len(result))
	for _, relation := range result {
		byOID[relation.OID] = relation
	}
	for _, override := range overrides {
		relation := byOID[override.RelationOID]
		if relation == nil {
			t.Fatalf("offline physical replay index override relation %d is absent", override.RelationOID)
		}
		relation.Indexes = append([]pgdb.Index(nil), override.Indexes...)
	}
	return result
}

func summarizeCanonicalPhysicalReplay(report *canonicalRealIndexReport) {
	for _, caseReport := range report.Cases {
		report.NativeBaselinePlans++
		if caseReport.ModelBaseline.Status == pginternal.StatusEvaluable {
			report.ModelBaselinesEvaluable++
		}
		if caseReport.BaselinePlanMatches {
			report.BaselinePlanMatches++
		}
		if caseReport.BaselineErrorPct != nil && *caseReport.BaselineErrorPct <= 30 {
			report.BaselinesWithinThirtyPct++
		}
		if len(caseReport.Candidates) > 0 {
			report.CandidateCases++
		}
		for _, candidate := range caseReport.Candidates {
			report.DeclaredCandidates++
			report.CreatedCandidateIndexes++
			if candidate.PhysicalModel.Status == pginternal.StatusEvaluable {
				report.PhysicalCandidatesEvaluable++
			}
			if candidate.PlanMatches {
				report.CandidatePlanMatches++
			}
			if candidate.NativeUsedCandidate {
				report.NativeCandidateUses++
			}
			if candidate.RelativeErrorPct != nil && *candidate.RelativeErrorPct <= 30 {
				report.WithinThirtyPercent++
			}
		}
	}
}

func assertCanonicalPhysicalReplayInput(t *testing.T, input canonicalPhysicalReplayInput) {
	t.Helper()
	sort.Slice(input.Cases, func(i, j int) bool { return input.Cases[i].ID < input.Cases[j].ID })
	encoded := marshalCanonicalPhysicalReplayInput(t, input)
	path := canonicalPG17PhysicalReplayFixturePath(canonicalPG17PhysicalReplayInputFile)
	if os.Getenv("SQL_GUNYU_UPDATE_POSTGRES_GOLDEN") == "1" {
		if err := os.WriteFile(path, encoded, 0o644); err != nil {
			t.Fatalf("update PG17 physical replay input: %v", err)
		}
	}
	want := marshalCanonicalPhysicalReplayInput(t, readCanonicalPhysicalReplayInput(t))
	if !bytes.Equal(want, encoded) {
		t.Fatal("PG17 physical replay input differs from the committed offline fixture; review native plan or metadata/statistics drift before updating")
	}
}

func readCanonicalPhysicalReplayInput(t *testing.T) canonicalPhysicalReplayInput {
	t.Helper()
	path := canonicalPG17PhysicalReplayFixturePath(canonicalPG17PhysicalReplayInputFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read PG17 physical replay input: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var result canonicalPhysicalReplayInput
	if err := decoder.Decode(&result); err != nil {
		t.Fatalf("decode PG17 physical replay input: %v", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		t.Fatalf("PG17 physical replay input contains trailing JSON: %v", err)
	}
	if !bytes.Equal(raw, marshalCanonicalPhysicalReplayInput(t, result)) {
		t.Fatal("PG17 physical replay input is not canonical JSON")
	}
	validateCanonicalPhysicalReplayInput(t, result)
	return result
}

func validateCanonicalPhysicalReplayInput(t *testing.T, input canonicalPhysicalReplayInput) {
	t.Helper()
	if input.FormatVersion != canonicalPhysicalReplayFormatVersion || input.Profile != canonicalPG17Profile || input.ModelRevision != pgprofile.CostModelRevision {
		t.Fatalf("PG17 physical replay input identity is invalid: format=%d profile=%s revision=%s", input.FormatVersion, input.Profile, input.ModelRevision)
	}
	if err := validateCanonicalPhysicalReplayVersion(input); err != nil {
		t.Fatal(err)
	}
	if len(input.BaseRelations) == 0 || len(input.Cases) != 112 {
		t.Fatalf("PG17 physical replay input has relations=%d cases=%d", len(input.BaseRelations), len(input.Cases))
	}
	seenOIDs := make(map[uint32]struct{}, len(input.BaseRelations))
	for _, relation := range input.BaseRelations {
		if relation == nil || relation.OID == 0 || relation.Schema != canonicalRealIndexSchema || relation.Name == "" {
			t.Fatalf("PG17 physical replay input contains an invalid base relation: %#v", relation)
		}
		if _, duplicate := seenOIDs[relation.OID]; duplicate {
			t.Fatalf("PG17 physical replay input duplicates relation OID %d", relation.OID)
		}
		seenOIDs[relation.OID] = struct{}{}
		if relation.NamespaceOID != 0 || !relation.StatisticsMaintenance.LastAnalyze.IsZero() || !relation.StatisticsMaintenance.LastAutoAnalyze.IsZero() {
			t.Fatalf("PG17 physical replay input retains unstable catalog identity/time for %s.%s", relation.Schema, relation.Name)
		}
		for _, column := range relation.Columns {
			if column.TypeOID != 0 || column.CollationOID != 0 {
				t.Fatalf("PG17 physical replay input retains unstable type/collation OID for %s.%s.%s", relation.Schema, relation.Name, column.Name)
			}
		}
		for _, index := range relation.Indexes {
			if index.OID != 0 {
				t.Fatalf("PG17 physical replay input retains unstable index OID for %s", index.Name)
			}
		}
	}
	manifest := loadCanonicalCostManifest(t)
	type expectedCase struct {
		candidates []string
		root       string
	}
	expected := make(map[string]expectedCase, len(manifest.Cases))
	for _, definition := range manifest.Cases {
		item := expectedCase{root: definition.Expected.NativeBaselineRoot}
		for _, candidate := range definition.CandidateIndexes {
			item.candidates = append(item.candidates, candidate.Name)
		}
		expected[definition.ID] = item
	}
	previous := ""
	candidates := 0
	for _, item := range input.Cases {
		want, ok := expected[item.ID]
		if !ok || item.ID <= previous || item.BeforePlan == nil || len(item.Candidates) != len(want.candidates) {
			t.Fatalf("PG17 physical replay input case contract failed for %s", item.ID)
		}
		if want.root != "" && item.BeforePlan.NodeType != want.root {
			t.Fatalf("PG17 physical replay input native baseline root for %s=%s want=%s", item.ID, item.BeforePlan.NodeType, want.root)
		}
		previous = item.ID
		for index, candidate := range item.Candidates {
			if candidate.Name != want.candidates[index] || candidate.AfterPlan == nil || len(candidate.CreatedIndexNames) == 0 {
				t.Fatalf("PG17 physical replay input candidate contract failed for %s/%s", item.ID, candidate.Name)
			}
			candidates++
		}
	}
	if candidates != 53 {
		t.Fatalf("PG17 physical replay input candidates=%d want=53", candidates)
	}
}

func validateCanonicalPhysicalReplayVersion(input canonicalPhysicalReplayInput) error {
	matches, err := (testdbversion.Constraint{Exact: canonicalPG17DatabaseVersion}).Match(
		testdbversion.PostgreSQL,
		input.PostgreSQLVersion,
	)
	if err != nil {
		return fmt.Errorf("PG17 physical replay database version is invalid: %w", err)
	}
	if !matches {
		return fmt.Errorf("PG17 physical replay database version=%q, want exact fixture version %s", input.PostgreSQLVersion, canonicalPG17DatabaseVersion)
	}
	return nil
}

func marshalCanonicalPhysicalReplayInput(t *testing.T, input canonicalPhysicalReplayInput) []byte {
	t.Helper()
	encoded, err := json.MarshalIndent(input, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(encoded, '\n')
}

func assertCanonicalPhysicalReplayGolden(t *testing.T, report canonicalRealIndexReport) {
	t.Helper()
	got := buildCanonicalPhysicalReplayGolden(report)
	encoded := marshalCanonicalPhysicalReplayGolden(t, got)
	path := canonicalPG17PhysicalReplayFixturePath(canonicalPG17PhysicalReplayGoldenFile)
	if os.Getenv("SQL_GUNYU_UPDATE_POSTGRES_GOLDEN") == "1" {
		if err := os.WriteFile(path, encoded, 0o644); err != nil {
			t.Fatalf("update PG17 physical replay golden: %v", err)
		}
	}
	want := marshalCanonicalPhysicalReplayGolden(t, readCanonicalPhysicalReplayGolden(t))
	if !bytes.Equal(want, encoded) {
		t.Fatalf("PG17 physical replay golden mismatch; review per-case PostgreSQL/model cost and plan changes before updating with SQL_GUNYU_UPDATE_POSTGRES_GOLDEN=1")
	}
}

func buildCanonicalPhysicalReplayGolden(report canonicalRealIndexReport) canonicalPhysicalReplayGolden {
	result := canonicalPhysicalReplayGolden{
		PostgreSQLVersion: report.PostgreSQLVersion, Profile: report.Profile,
		Provider: report.Provider, ModelRevision: report.ModelRevision,
		TotalCases: report.TotalCases, ModelBaselinesEvaluable: report.ModelBaselinesEvaluable,
		BaselinePlanMatches: report.BaselinePlanMatches, DeclaredCandidates: report.DeclaredCandidates,
		PhysicalCandidatesEvaluable: report.PhysicalCandidatesEvaluable,
		CandidatePlanMatches:        report.CandidatePlanMatches, WithinThirtyPercent: report.WithinThirtyPercent,
	}
	for _, caseReport := range report.Cases {
		item := canonicalPhysicalReplayGoldenCase{
			ID: caseReport.ID, Title: caseReport.Title,
			Before: physicalReplayGoldenComparison(caseReport.NativeBaseline, caseReport.ModelBaseline, caseReport.BaselineErrorPct, caseReport.BaselinePlanMatches),
		}
		for _, candidate := range caseReport.Candidates {
			item.Candidates = append(item.Candidates, canonicalPhysicalReplayGoldenCandidate{
				Name: candidate.Name, NativeUsedCandidate: candidate.NativeUsedCandidate,
				After: physicalReplayGoldenComparison(candidate.Native, candidate.PhysicalModel, candidate.RelativeErrorPct, candidate.PlanMatches),
			})
		}
		result.Cases = append(result.Cases, item)
	}
	sort.Slice(result.Cases, func(i, j int) bool { return result.Cases[i].ID < result.Cases[j].ID })
	return result
}

func physicalReplayGoldenComparison(native canonicalNativePlanReport, model canonicalModelEstimateReport, errorPercent *float64, planMatches bool) canonicalPhysicalReplayGoldenComparison {
	result := canonicalPhysicalReplayGoldenComparison{
		PostgreSQLCost: native.TotalCost, ModelStatus: model.Status,
		ErrorPercent: errorPercent, PlanMatches: planMatches,
		PostgreSQLPlan: renderPlan(native.Plan), ModelPlan: renderPlan(model.Plan), Reason: model.Reason,
	}
	if model.Status == pginternal.StatusEvaluable {
		value := model.Cost
		result.ModelCost = &value
	}
	return result
}

func readCanonicalPhysicalReplayGolden(t *testing.T) canonicalPhysicalReplayGolden {
	t.Helper()
	path := canonicalPG17PhysicalReplayFixturePath(canonicalPG17PhysicalReplayGoldenFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read PG17 physical replay golden: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var result canonicalPhysicalReplayGolden
	if err := decoder.Decode(&result); err != nil {
		t.Fatalf("decode PG17 physical replay golden: %v", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		t.Fatalf("PG17 physical replay golden contains trailing JSON: %v", err)
	}
	if !bytes.Equal(raw, marshalCanonicalPhysicalReplayGolden(t, result)) {
		t.Fatal("PG17 physical replay golden is not canonical JSON")
	}
	return result
}

func marshalCanonicalPhysicalReplayGolden(t *testing.T, golden canonicalPhysicalReplayGolden) []byte {
	t.Helper()
	encoded, err := json.MarshalIndent(golden, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(encoded, '\n')
}
