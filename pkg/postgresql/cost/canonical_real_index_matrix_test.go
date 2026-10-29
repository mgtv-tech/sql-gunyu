package cost

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	_ "github.com/jackc/pgx/v5/stdlib"

	pgtestenv "git.imgo.tv/ft/sql-gunyu/internal/postgresqltestenv"
	workloads "git.imgo.tv/ft/sql-gunyu/internal/postgresqltestworkload"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pginternal "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/internal"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
	pgprofile "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/profile"
)

const canonicalRealIndexSchema = "sql_gunyu_canonical_real_index"

type canonicalRealIndexReport struct {
	PostgreSQLVersion           string                         `json:"postgresql_version"`
	Profile                     string                         `json:"profile"`
	Provider                    analysis.CostProvider          `json:"provider"`
	ModelRevision               string                         `json:"model_revision"`
	TotalCases                  int                            `json:"total_cases"`
	NativeBaselinePlans         int                            `json:"native_baseline_plans"`
	ModelBaselinesEvaluable     int                            `json:"model_baselines_evaluable"`
	BaselinesWithinThirtyPct    int                            `json:"baselines_within_thirty_percent"`
	CandidateCases              int                            `json:"candidate_cases"`
	DeclaredCandidates          int                            `json:"declared_candidates"`
	CreatedCandidateIndexes     int                            `json:"created_candidate_indexes"`
	ModelCandidatesEvaluable    int                            `json:"pre_ddl_what_if_candidates_evaluable"`
	ProviderCompleteCases       int                            `json:"provider_complete_cases"`
	ProviderPartialCases        int                            `json:"provider_partial_cases"`
	ProviderNotEvaluableCases   int                            `json:"provider_not_evaluable_cases"`
	DirectionMatches            int                            `json:"direction_matches"`
	NativeCandidateUses         int                            `json:"native_candidate_uses"`
	WithinThirtyPercent         int                            `json:"within_thirty_percent"`
	UsedWithinThirtyPercent     int                            `json:"used_candidates_within_thirty_percent"`
	PhysicalCandidatesEvaluable int                            `json:"physical_model_candidates_evaluable"`
	BaselinePlanMatches         int                            `json:"baseline_plan_matches"`
	CandidatePlanMatches        int                            `json:"candidate_plan_matches"`
	Cases                       []canonicalRealIndexCaseReport `json:"cases"`
}

type canonicalRealIndexCaseReport struct {
	ID                  string                              `json:"id"`
	Title               string                              `json:"title"`
	SQL                 string                              `json:"sql"`
	CostClass           workloads.CostClass                 `json:"cost_class"`
	Recommendation      string                              `json:"recommendation"`
	NoCandidateReason   string                              `json:"no_candidate_reason,omitempty"`
	ProviderStatus      analysis.WhatIfStatus               `json:"provider_status"`
	ProviderVerified    bool                                `json:"provider_verified"`
	NativeBaseline      canonicalNativePlanReport           `json:"native_baseline"`
	ModelBaseline       canonicalModelEstimateReport        `json:"model_baseline"`
	BaselineErrorPct    *float64                            `json:"baseline_relative_error_percent,omitempty"`
	BaselinePlanMatches bool                                `json:"baseline_plan_matches"`
	Candidates          []canonicalRealIndexCandidateReport `json:"candidates,omitempty"`
	SetupLimitations    []string                            `json:"setup_limitations,omitempty"`
	AllComparisonsMade  bool                                `json:"all_comparisons_made"`
}

type canonicalRealIndexCandidateReport struct {
	Name                string                       `json:"name"`
	DDL                 string                       `json:"ddl"`
	CreatedIndexNames   []string                     `json:"created_index_names"`
	Model               canonicalModelEstimateReport `json:"pre_ddl_what_if_model"`
	Native              canonicalNativePlanReport    `json:"native_after_create_index"`
	PhysicalModel       canonicalModelEstimateReport `json:"physical_model_after_create_index"`
	PlanMatches         bool                         `json:"plan_matches_after_create_index"`
	ModelDirection      string                       `json:"model_direction"`
	NativeDirection     string                       `json:"native_direction"`
	DirectionMatches    bool                         `json:"direction_matches"`
	NativeUsedCandidate bool                         `json:"native_used_candidate"`
	RelativeErrorPct    *float64                     `json:"relative_error_percent,omitempty"`
}

type canonicalModelEstimateReport struct {
	RootOperator string                   `json:"root_operator,omitempty"`
	Status       pginternal.Status        `json:"status"`
	Cost         float64                  `json:"cost,omitempty"`
	OutputRows   float64                  `json:"output_rows,omitempty"`
	Confidence   analysis.Confidence      `json:"confidence"`
	Reason       string                   `json:"reason,omitempty"`
	Plan         *canonicalPlanNodeReport `json:"plan,omitempty"`
}

type canonicalNativePlanReport struct {
	RootOperator string                   `json:"root_operator"`
	TotalCost    float64                  `json:"total_cost"`
	OutputRows   int64                    `json:"output_rows"`
	UsedIndexes  []string                 `json:"used_indexes,omitempty"`
	Plan         *canonicalPlanNodeReport `json:"plan"`
}

type canonicalPlanNodeReport struct {
	Operator      string                    `json:"operator"`
	JoinType      string                    `json:"join_type,omitempty"`
	Operation     string                    `json:"operation,omitempty"`
	Relation      string                    `json:"relation,omitempty"`
	Index         string                    `json:"index,omitempty"`
	ScanDirection string                    `json:"scan_direction,omitempty"`
	Ordering      []string                  `json:"ordering,omitempty"`
	Children      []canonicalPlanNodeReport `json:"children,omitempty"`
}

// TestCanonicalPG17InternalProviderAgainstRealIndexes compares every
// canonical SQL baseline with the registered PostgreSQL 17.10 fixture version and creates each declared index
// physically before capturing its native candidate plan and recollecting the
// physical index metadata for an internal replay. It never executes EXPLAIN
// ANALYZE or submitted DML and does not initialize HypoPG.
func TestCanonicalPG17InternalProviderAgainstRealIndexes(t *testing.T) {
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s to run the canonical real-index matrix", pgtestenv.IntegrationDSNEnv)
	}
	if err := pgtestenv.ValidateMutationTarget(dsn, canonicalRealIndexSchema, pgtestenv.AllowRemoteDDL()); err != nil {
		t.Fatal(err)
	}
	manifest := loadCanonicalCostManifest(t)
	if len(manifest.Cases) != 112 {
		t.Fatalf("canonical case count=%d want=112", len(manifest.Cases))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	database, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Errorf("close PostgreSQL canonical matrix database: %v", err)
		}
	})
	connection, err := database.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := connection.Close(); err != nil {
			t.Errorf("close PostgreSQL canonical matrix connection: %v", err)
		}
	})

	var versionNum int
	var version string
	if err := connection.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int, current_setting('server_version')`).Scan(&versionNum, &version); err != nil {
		t.Fatal(err)
	}
	if err := pgtestenv.ValidateServerMajor(versionNum / 10000); err != nil {
		t.Fatal(err)
	}
	if versionNum/10000 != 17 {
		t.Fatalf("canonical real-index matrix is PG17-only; connected major=%d", versionNum/10000)
	}
	if err := validateCanonicalPhysicalReplayVersion(canonicalPhysicalReplayInput{PostgreSQLVersion: version}); err != nil {
		t.Fatalf("canonical real-index matrix requires the exact registered capture version: %v", err)
	}
	cleanupCanonicalRealIndexSchema(t, database)
	t.Cleanup(func() { cleanupCanonicalRealIndexSchema(t, database) })
	for _, statement := range canonicalRealIndexSetupSQL() {
		if _, err := connection.ExecContext(ctx, statement); err != nil {
			t.Fatalf("set up canonical real-index matrix: %v\nSQL: %s", err, statement)
		}
	}
	if _, err := connection.ExecContext(ctx, `SET search_path = `+pgx.Identifier{canonicalRealIndexSchema}.Sanitize()+`, pg_catalog`); err != nil {
		t.Fatal(err)
	}
	baseRelations, _, err := collectCanonicalRealRelations(ctx, database, canonicalRealIndexSchema)
	if err != nil {
		t.Fatalf("collect canonical physical replay base metadata: %v", err)
	}
	basePlanning, err := pgdb.CapturePlanningContext(ctx, connection)
	if err != nil {
		t.Fatalf("capture canonical physical replay base planning context: %v", err)
	}
	baseSettings, err := SettingsFromPlanningContext(basePlanning)
	if err != nil {
		t.Fatalf("read canonical physical replay base planner settings: %v", err)
	}
	replayCapture, err := newCanonicalPhysicalReplayCapture(version, baseSettings, baseRelations)
	if err != nil {
		t.Fatalf("initialize canonical physical replay capture: %v", err)
	}

	report := canonicalRealIndexReport{
		PostgreSQLVersion: version, Profile: "postgresql/17/v1",
		Provider: analysis.CostProviderPostgreSQLInternal, ModelRevision: pgprofile.CostModelRevision,
		TotalCases: len(manifest.Cases),
	}
	for i := range manifest.Cases {
		definition := manifest.Cases[i]
		t.Run(definition.ID, func(t *testing.T) {
			caseReport := compareCanonicalCaseWithRealIndexes(ctx, t, database, connection, version, canonicalRealIndexSchema, definition, replayCapture)
			report.Cases = append(report.Cases, caseReport)
		})
	}
	if len(report.Cases) != len(manifest.Cases) {
		t.Fatalf("completed canonical comparisons=%d want=%d", len(report.Cases), len(manifest.Cases))
	}
	sort.Slice(report.Cases, func(i, j int) bool { return report.Cases[i].ID < report.Cases[j].ID })
	for _, caseReport := range report.Cases {
		report.NativeBaselinePlans++
		switch caseReport.ProviderStatus {
		case analysis.WhatIfComplete:
			report.ProviderCompleteCases++
		case analysis.WhatIfPartial:
			report.ProviderPartialCases++
		case analysis.WhatIfNotEvaluable:
			report.ProviderNotEvaluableCases++
		default:
			t.Fatalf("case %s returned unknown provider status %q", caseReport.ID, caseReport.ProviderStatus)
		}
		if !caseReport.ProviderVerified {
			t.Fatalf("case %s did not verify the internal provider identity", caseReport.ID)
		}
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
			if candidate.Model.Status == pginternal.StatusEvaluable {
				report.ModelCandidatesEvaluable++
			}
			if candidate.PhysicalModel.Status == pginternal.StatusEvaluable {
				report.PhysicalCandidatesEvaluable++
			}
			if candidate.PlanMatches {
				report.CandidatePlanMatches++
			}
			if candidate.DirectionMatches {
				report.DirectionMatches++
			}
			if candidate.NativeUsedCandidate {
				report.NativeCandidateUses++
			}
			if candidate.RelativeErrorPct != nil && *candidate.RelativeErrorPct <= 30 {
				report.WithinThirtyPercent++
				if candidate.NativeUsedCandidate {
					report.UsedWithinThirtyPercent++
				}
			}
		}
	}
	if report.NativeBaselinePlans != 112 || report.DeclaredCandidates != 53 || report.CreatedCandidateIndexes != 53 {
		t.Fatalf("incomplete canonical matrix summary: %#v", report)
	}
	assertCanonicalPhysicalReplayInput(t, replayCapture.input)
	assertCanonicalPG17CalibrationGate(t, report)
	assertCanonicalPhysicalReplayGolden(t, report)
	writeCanonicalRealIndexReport(t, report)
	writeCanonicalRealIndexMarkdownReport(t, report)
	t.Logf("PG17 canonical real-index matrix: cases=%d model_baselines=%d/%d candidates=%d model_candidates=%d direction_matches=%d native_index_uses=%d within_30_percent=%d",
		report.TotalCases, report.ModelBaselinesEvaluable, report.TotalCases, report.DeclaredCandidates,
		report.ModelCandidatesEvaluable, report.DirectionMatches, report.NativeCandidateUses, report.WithinThirtyPercent)

	if _, err := connection.ExecContext(ctx, `RESET search_path`); err != nil {
		t.Fatal(err)
	}
	cleanupCanonicalRealIndexSchema(t, database)
	var remaining int
	if err := database.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1`, canonicalRealIndexSchema).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("canonical real-index schema survived cleanup: %d", remaining)
	}
}

func compareCanonicalCaseWithRealIndexes(ctx context.Context, t *testing.T, database *sql.DB, connection *sql.Conn, version, schema string, definition workloads.CaseDefinition, replayCapture *canonicalPhysicalReplayCapture) canonicalRealIndexCaseReport {
	t.Helper()
	if err := configureCanonicalConflictIndex(ctx, connection, schema, definition.ID); err != nil {
		t.Fatal(err)
	}
	cleanupDiagnostic, err := configureCanonicalDiagnosticCase(ctx, connection, schema, definition.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cleanupDiagnostic(); err != nil {
			t.Errorf("clean up canonical diagnostic case %s: %v", definition.ID, err)
		}
	}()
	baseline, err := pgexplain.Execute(ctx, connection, definition.SQL, version)
	if err != nil {
		t.Fatalf("native baseline EXPLAIN: %v", err)
	}
	relations, byName, err := collectCanonicalRealRelations(ctx, database, schema)
	if err != nil {
		t.Fatal(err)
	}
	planning, err := pgdb.CapturePlanningContext(ctx, connection)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := SettingsFromPlanningContext(planning)
	if err != nil {
		t.Fatal(err)
	}
	replayCase, err := replayCapture.captureCase(definition.ID, baseline.Root, settings, relations)
	if err != nil {
		t.Fatal(err)
	}
	request := InternalRequest{
		Profile: "postgresql/17/v1", ServerVersion: version,
		Identity: planning.Identity("postgresql/17/v1", pgdb.SnapshotDigest(relations)),
		Settings: settings, Plan: baseline, Relations: relations,
	}
	request.Candidates = canonicalRealIndexCandidateGroups(definition, byName, schema)
	model := newPlanModel(request)
	baselineEstimate := model.estimate(baseline.Root, nil)
	providerEvaluation := EvaluateInternal(request)
	if providerEvaluation.Provider != analysis.CostProviderPostgreSQLInternal ||
		providerEvaluation.ModelIdentity.Provider != analysis.CostProviderPostgreSQLInternal ||
		providerEvaluation.ModelIdentity.Unit != "INTERNAL_COST_UNIT" ||
		providerEvaluation.ModelIdentity.Revision != pgprofile.CostModelRevision {
		t.Fatalf("unexpected provider identity: %#v", providerEvaluation.ModelIdentity)
	}
	if providerEvaluation.Baseline != nil && baselineEstimate.Status == pginternal.StatusEvaluable &&
		providerEvaluation.Baseline.Cost != baselineEstimate.TotalCost {
		t.Fatalf("public/internal baseline differs: public=%v internal=%v", providerEvaluation.Baseline.Cost, baselineEstimate.TotalCost)
	}
	caseReport := canonicalRealIndexCaseReport{
		ID: definition.ID, Title: definition.Title, SQL: definition.SQL,
		CostClass: definition.Expected.CostClass, Recommendation: definition.Expected.Recommendation,
		NoCandidateReason: definition.Expected.NoCandidateReason,
		ProviderStatus:    providerEvaluation.Status, ProviderVerified: true,
		NativeBaseline: nativePlanReport(baseline), ModelBaseline: modelPlanEstimateReport(model, baseline.Root, baselineEstimate),
		AllComparisonsMade: true,
	}
	if want := definition.Expected.NativeBaselineRoot; want != "" && baseline.Root.NodeType != want {
		t.Fatalf("native baseline root for %s=%s want=%s", definition.ID, baseline.Root.NodeType, want)
	}
	caseReport.BaselinePlanMatches = plansMatch(caseReport.NativeBaseline.Plan, caseReport.ModelBaseline.Plan)
	if baselineEstimate.Status == pginternal.StatusEvaluable {
		value := relativeErrorPercent(baselineEstimate.TotalCost, baseline.Root.TotalCost)
		caseReport.BaselineErrorPct = &value
	}
	if definition.ID == "PG-X-01" && baseline.Root.NodeType != "Foreign Scan" {
		caseReport.SetupLimitations = append(caseReport.SetupLimitations, "pg_foreign_orders is a controlled ordinary table; no FDW extension is installed by tests")
	}
	if definition.ID == "PG-X-02" {
		caseReport.SetupLimitations = append(caseReport.SetupLimitations, "pg_custom_orders is a controlled ordinary table; no custom-scan extension is installed by tests")
	}
	if definition.ID == "PG-X-04" || definition.ID == "PG-X-05" {
		caseReport.SetupLimitations = append(caseReport.SetupLimitations, "the manifest's synthetic failure injection is not present in a normal connected planning identity")
	}
	if definition.ID == "PG-S7-03" {
		caseReport.SetupLimitations = append(caseReport.SetupLimitations, "the diagnostic tenant_id index, work_mem=64kB, and enable_seqscan=off force stable Bitmap Heap Scan coverage; no candidate recommendation is evaluated")
	}

	for _, declared := range definition.CandidateIndexes {
		relation := byName[declared.Table]
		if relation == nil {
			t.Fatalf("candidate table %s is absent from collected metadata", declared.Table)
		}
		design := canonicalRealIndexDesign(declared, schema)
		ddl, err := pgoptimizer.RenderCreateIndex(design)
		if err != nil {
			t.Fatal(err)
		}
		candidateEstimate := model.estimate(baseline.Root, &candidateReplacement{relation: relation, design: design})
		assertCanonicalPublicCandidateMatches(t, providerEvaluation, declared.Name, candidateEstimate)
		if _, err := connection.ExecContext(ctx, ddl); err != nil {
			t.Fatalf("create real candidate index %s: %v", declared.Name, err)
		}
		candidatePresent := true
		t.Cleanup(func() {
			if !candidatePresent {
				return
			}
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := dropCanonicalRealIndex(cleanupCtx, connection, schema, declared.Name); err != nil {
				t.Errorf("cleanup real candidate index %s: %v", declared.Name, err)
			}
		})
		if err := assertCanonicalIndexCount(ctx, connection, schema, declared.Name, 1); err != nil {
			t.Fatal(err)
		}
		createdIndexNames, err := canonicalIndexFamily(ctx, connection, schema, declared.Name)
		if err != nil {
			t.Fatal(err)
		}
		after, explainErr := pgexplain.Execute(ctx, connection, definition.SQL, version)
		if explainErr != nil {
			t.Fatalf("native candidate EXPLAIN for %s: %v", declared.Name, explainErr)
		}
		afterRelations, _, err := collectCanonicalRealRelations(ctx, database, schema)
		if err != nil {
			t.Fatalf("collect physical candidate metadata for %s: %v", declared.Name, err)
		}
		afterPlanning, err := pgdb.CapturePlanningContext(ctx, connection)
		if err != nil {
			t.Fatalf("capture physical candidate planning context for %s: %v", declared.Name, err)
		}
		afterSettings, err := SettingsFromPlanningContext(afterPlanning)
		if err != nil {
			t.Fatalf("read physical candidate planner settings for %s: %v", declared.Name, err)
		}
		afterRequest := InternalRequest{
			Profile: "postgresql/17/v1", ServerVersion: version,
			Identity: afterPlanning.Identity("postgresql/17/v1", pgdb.SnapshotDigest(afterRelations)),
			Settings: afterSettings, Plan: after, Relations: afterRelations,
		}
		afterModel := newPlanModel(afterRequest)
		physicalEstimate := afterModel.estimate(after.Root, nil)
		if err := replayCapture.captureCandidate(&replayCase, declared.Name, createdIndexNames, after.Root, afterSettings, afterRelations); err != nil {
			t.Fatal(err)
		}
		if err := dropCanonicalRealIndex(ctx, connection, schema, declared.Name); err != nil {
			t.Fatal(err)
		}
		candidatePresent = false
		if err := assertCanonicalIndexCount(ctx, connection, schema, declared.Name, 0); err != nil {
			t.Fatal(err)
		}

		modelDirection := estimateDirection(baselineEstimate, physicalEstimate)
		nativeDirection := numericDirection(baseline.Root.TotalCost, after.Root.TotalCost)
		used := nativePlanUsesAnyIndex(after, createdIndexNames)
		candidateReport := canonicalRealIndexCandidateReport{
			Name: declared.Name, DDL: ddl, CreatedIndexNames: createdIndexNames,
			Model: modelEstimateReport(candidateEstimate), Native: nativePlanReport(after),
			PhysicalModel:  modelPlanEstimateReport(afterModel, after.Root, physicalEstimate),
			ModelDirection: modelDirection, NativeDirection: nativeDirection,
			DirectionMatches:    modelDirection != "not_evaluable" && modelDirection == nativeDirection,
			NativeUsedCandidate: used,
		}
		candidateReport.PlanMatches = plansMatch(candidateReport.Native.Plan, candidateReport.PhysicalModel.Plan)
		if physicalEstimate.Status == pginternal.StatusEvaluable {
			value := relativeErrorPercent(physicalEstimate.TotalCost, after.Root.TotalCost)
			candidateReport.RelativeErrorPct = &value
		}
		caseReport.Candidates = append(caseReport.Candidates, candidateReport)
	}
	replayCapture.finishCase(replayCase)
	return caseReport
}

func canonicalRealIndexCandidateGroups(definition workloads.CaseDefinition, relations map[string]*pgdb.Relation, schema string) []pgoptimizer.RelationCandidates {
	byTable := make(map[string]*pgoptimizer.RelationCandidates)
	for _, declared := range definition.CandidateIndexes {
		design := canonicalRealIndexDesign(declared, schema)
		group := byTable[declared.Table]
		if group == nil {
			group = &pgoptimizer.RelationCandidates{Relation: relations[declared.Table]}
			byTable[declared.Table] = group
		}
		group.Candidates = append(group.Candidates, pgoptimizer.IndexCandidate{
			Design: design, Safe: true,
			Suggestion: &analysis.Suggestion{ID: "PG.INDEX." + declared.Name, Type: analysis.SuggestionIndex},
		})
	}
	tables := make([]string, 0, len(byTable))
	for table := range byTable {
		tables = append(tables, table)
	}
	sort.Strings(tables)
	result := make([]pgoptimizer.RelationCandidates, 0, len(tables))
	for _, table := range tables {
		result = append(result, *byTable[table])
	}
	return result
}

func assertCanonicalPublicCandidateMatches(t *testing.T, evaluation *analysis.WhatIfEvaluation, name string, estimate pginternal.Estimate) {
	t.Helper()
	for _, candidate := range evaluation.Candidates {
		if candidate.ID != name {
			continue
		}
		if estimate.Status == pginternal.StatusEvaluable {
			if candidate.Status != analysis.WhatIfComplete || candidate.Estimate == nil || candidate.Estimate.Cost != estimate.TotalCost {
				t.Fatalf("public/internal candidate %s differs: public=%#v internal=%#v", name, candidate, estimate)
			}
		} else if candidate.Status == analysis.WhatIfComplete || candidate.Estimate != nil {
			t.Fatalf("public candidate %s unexpectedly evaluable: public=%#v internal=%#v", name, candidate, estimate)
		}
		return
	}
	if evaluation.Status != analysis.WhatIfNotEvaluable {
		t.Fatalf("public provider omitted candidate %s: %#v", name, evaluation)
	}
}

func canonicalRealIndexDesign(candidate workloads.CandidateIndex, schema string) pgoptimizer.CandidateDesign {
	design := pgoptimizer.CandidateDesign{
		Name: candidate.Name, Schema: schema, Table: candidate.Table,
		AccessMethod: pgoptimizer.AccessMethod(candidate.Method), Include: append([]string(nil), candidate.Include...),
	}
	for _, key := range candidate.Keys {
		design.Keys = append(design.Keys, pgoptimizer.IndexColumn{
			Name: key.Column, Direction: pgoptimizer.SortDirection(key.Direction),
			Nulls: pgoptimizer.NullOrdering("NULLS " + key.Nulls),
		})
	}
	return design
}

func collectCanonicalRealRelations(ctx context.Context, database *sql.DB, schema string) ([]*pgdb.Relation, map[string]*pgdb.Relation, error) {
	rows, err := database.QueryContext(ctx, `SELECT c.oid FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relkind IN ('r','p','f') ORDER BY c.oid`, schema)
	if err != nil {
		return nil, nil, err
	}
	var oids []uint32
	for rows.Next() {
		var oid uint32
		if err := rows.Scan(&oid); err != nil {
			rows.Close()
			return nil, nil, err
		}
		oids = append(oids, oid)
	}
	if err := rows.Close(); err != nil {
		return nil, nil, err
	}
	relations, err := pgdb.NewCollector(database).Collect(ctx, oids, pgdb.MetadataStats)
	if err != nil {
		return nil, nil, err
	}
	byName := make(map[string]*pgdb.Relation, len(relations))
	for _, relation := range relations {
		byName[relation.Name] = relation
	}
	return relations, byName, nil
}

func configureCanonicalConflictIndex(ctx context.Context, connection *sql.Conn, schema, caseID string) error {
	const name = "sql_gunyu_accounts_id_unique"
	if err := dropCanonicalRealIndex(ctx, connection, schema, name); err != nil {
		return err
	}
	if caseID != "PG-DML-07" && caseID != "PG-SYNTAX-42" {
		return nil
	}
	var existingUnique bool
	if err := connection.QueryRowContext(ctx, `SELECT EXISTS (
SELECT 1 FROM pg_catalog.pg_index i
JOIN pg_catalog.pg_class t ON t.oid=i.indrelid
JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace
JOIN pg_catalog.pg_attribute a ON a.attrelid=t.oid AND a.attname='id'
WHERE n.nspname=$1 AND t.relname='pg_accounts' AND i.indisunique AND i.indisvalid
  AND i.indnkeyatts=1 AND i.indkey[0]=a.attnum
)`, schema).Scan(&existingUnique); err != nil {
		return err
	}
	if existingUnique {
		return nil
	}
	_, err := connection.ExecContext(ctx, `CREATE UNIQUE INDEX `+pgx.Identifier{name}.Sanitize()+` ON `+pgx.Identifier{schema, "pg_accounts"}.Sanitize()+` ("id")`)
	return err
}

func configureCanonicalDiagnosticCase(ctx context.Context, connection *sql.Conn, schema, caseID string) (func() error, error) {
	const indexName = "sql_gunyu_s7_03_tenant"
	noCleanup := func() error { return nil }
	if caseID != "PG-S7-03" {
		return noCleanup, nil
	}
	var previousWorkMem, previousEnableSeqScan string
	if err := connection.QueryRowContext(ctx, `SELECT current_setting('work_mem'), current_setting('enable_seqscan')`).Scan(&previousWorkMem, &previousEnableSeqScan); err != nil {
		return noCleanup, fmt.Errorf("capture PG-S7-03 planner settings: %w", err)
	}
	cleanup := func() error {
		var failures []string
		if _, err := connection.ExecContext(ctx, `SELECT pg_catalog.set_config('work_mem', $1, false)`, previousWorkMem); err != nil {
			failures = append(failures, "restore work_mem: "+err.Error())
		}
		if _, err := connection.ExecContext(ctx, `SELECT pg_catalog.set_config('enable_seqscan', $1, false)`, previousEnableSeqScan); err != nil {
			failures = append(failures, "restore enable_seqscan: "+err.Error())
		}
		if err := dropCanonicalRealIndex(ctx, connection, schema, indexName); err != nil {
			failures = append(failures, "drop diagnostic index: "+err.Error())
		}
		if len(failures) != 0 {
			return fmt.Errorf("%s", strings.Join(failures, "; "))
		}
		return nil
	}
	if err := dropCanonicalRealIndex(ctx, connection, schema, indexName); err != nil {
		return cleanup, err
	}
	ddl := `CREATE INDEX ` + pgx.Identifier{indexName}.Sanitize() + ` ON ` + pgx.Identifier{schema, "pg_items"}.Sanitize() + ` ("tenant_id")`
	if _, err := connection.ExecContext(ctx, ddl); err != nil {
		_ = cleanup()
		return cleanup, fmt.Errorf("create PG-S7-03 diagnostic index: %w", err)
	}
	if _, err := connection.ExecContext(ctx, `SET work_mem = '64kB'`); err != nil {
		_ = cleanup()
		return cleanup, fmt.Errorf("set PG-S7-03 work_mem: %w", err)
	}
	if _, err := connection.ExecContext(ctx, `SET enable_seqscan = off`); err != nil {
		_ = cleanup()
		return cleanup, fmt.Errorf("set PG-S7-03 enable_seqscan: %w", err)
	}
	return cleanup, nil
}

func dropCanonicalRealIndex(ctx context.Context, connection *sql.Conn, schema, name string) error {
	_, err := connection.ExecContext(ctx, `DROP INDEX IF EXISTS `+pgx.Identifier{schema, name}.Sanitize())
	return err
}

func assertCanonicalIndexCount(ctx context.Context, connection *sql.Conn, schema, name string, want int) error {
	var got int
	err := connection.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname=$2 AND c.relkind IN ('i','I')`, schema, name).Scan(&got)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("candidate index %s count=%d want=%d", name, got, want)
	}
	return nil
}

func nativePlanReport(plan *pgexplain.NativePlan) canonicalNativePlanReport {
	result := canonicalNativePlanReport{
		RootOperator: plan.Root.NodeType, TotalCost: plan.Root.TotalCost,
		OutputRows: plan.Root.PlanRows, Plan: nativePlanNodeReport(plan.Root),
	}
	collectNativeIndexNames(plan.Root, &result.UsedIndexes)
	sort.Strings(result.UsedIndexes)
	result.UsedIndexes = compactStrings(result.UsedIndexes)
	return result
}

func collectNativeIndexNames(node *pgexplain.PlanNode, names *[]string) {
	if node == nil {
		return
	}
	if node.IndexName != "" {
		*names = append(*names, node.IndexName)
	}
	for _, child := range node.Children {
		collectNativeIndexNames(child, names)
	}
}

func nativePlanUsesAnyIndex(plan *pgexplain.NativePlan, candidates []string) bool {
	usedNames := nativePlanReport(plan).UsedIndexes
	for _, used := range usedNames {
		for _, candidate := range candidates {
			if used == candidate {
				return true
			}
		}
	}
	return false
}

func canonicalIndexFamily(ctx context.Context, connection *sql.Conn, schema, parentName string) ([]string, error) {
	rows, err := connection.QueryContext(ctx, `WITH RECURSIVE indexes(oid) AS (
  SELECT c.oid FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=$1 AND c.relname=$2 AND c.relkind IN ('i','I')
  UNION ALL
  SELECT i.inhrelid FROM pg_catalog.pg_inherits i JOIN indexes p ON p.oid=i.inhparent
)
SELECT c.relname FROM indexes i JOIN pg_catalog.pg_class c ON c.oid=i.oid ORDER BY c.relname`, schema, parentName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		result = append(result, name)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("created candidate index family %s is empty", parentName)
	}
	return result, nil
}

func compactStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	result := values[:1]
	for _, value := range values[1:] {
		if value != result[len(result)-1] {
			result = append(result, value)
		}
	}
	return result
}

func modelEstimateReport(estimate pginternal.Estimate) canonicalModelEstimateReport {
	return canonicalModelEstimateReport{
		RootOperator: string(estimate.Path), Status: estimate.Status, Cost: estimate.TotalCost, OutputRows: estimate.Rows,
		Confidence: estimate.Confidence, Reason: estimate.Reason,
	}
}

func modelPlanEstimateReport(model *planModel, node *pgexplain.PlanNode, estimate pginternal.Estimate) canonicalModelEstimateReport {
	result := modelEstimateReport(estimate)
	result.Plan = modelPlanNodeReport(model, node)
	return result
}

func nativePlanNodeReport(node *pgexplain.PlanNode) *canonicalPlanNodeReport {
	if node == nil {
		return nil
	}
	result := planNodeReport(node, normalizePlanOperator(node.NodeType))
	for _, child := range node.Children {
		if childReport := nativePlanNodeReport(child); childReport != nil {
			result.Children = append(result.Children, *childReport)
		}
	}
	return &result
}

func modelPlanNodeReport(model *planModel, node *pgexplain.PlanNode) *canonicalPlanNodeReport {
	if model == nil || node == nil {
		return nil
	}
	estimate := model.estimate(node, nil)
	result := planNodeReport(node, normalizePlanOperator(string(estimate.Path)))
	for _, child := range node.Children {
		if childReport := modelPlanNodeReport(model, child); childReport != nil {
			result.Children = append(result.Children, *childReport)
		}
	}
	return &result
}

func planNodeReport(node *pgexplain.PlanNode, operator string) canonicalPlanNodeReport {
	result := canonicalPlanNodeReport{
		Operator: operator, JoinType: node.JoinType, Operation: node.Operation,
		Index: node.IndexName, ScanDirection: node.ScanDirection,
	}
	if node.Relation != "" {
		result.Relation = node.Relation
		if node.Schema != "" {
			result.Relation = node.Schema + "." + node.Relation
		}
	}
	result.Ordering = normalizeSortKeys(node.SortKeys)
	return result
}

func normalizePlanOperator(operator string) string {
	normalized := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(operator), " ", "_"))
	switch normalized {
	case string(pginternal.PathBTreeIndexScan):
		return "INDEX_SCAN"
	case string(pginternal.PathBTreeIndexOnlyScan):
		return "INDEX_ONLY_SCAN"
	default:
		return normalized
	}
}

func plansMatch(native, model *canonicalPlanNodeReport) bool {
	nativeJSON, nativeErr := json.Marshal(native)
	modelJSON, modelErr := json.Marshal(model)
	return nativeErr == nil && modelErr == nil && string(nativeJSON) == string(modelJSON)
}

func renderPlan(node *canonicalPlanNodeReport) string {
	if node == nil {
		return "N/A"
	}
	var builder strings.Builder
	builder.WriteString(node.Operator)
	if node.Relation != "" {
		builder.WriteString("[")
		builder.WriteString(node.Relation)
		if node.Index != "" {
			builder.WriteString(" via ")
			builder.WriteString(node.Index)
		}
		builder.WriteString("]")
	}
	if len(node.Children) > 0 {
		builder.WriteString("{")
		for index := range node.Children {
			if index > 0 {
				builder.WriteString(", ")
			}
			builder.WriteString(renderPlan(&node.Children[index]))
		}
		builder.WriteString("}")
	}
	return builder.String()
}

func estimateDirection(before, after pginternal.Estimate) string {
	if before.Status != pginternal.StatusEvaluable || after.Status != pginternal.StatusEvaluable {
		return "not_evaluable"
	}
	return numericDirection(before.TotalCost, after.TotalCost)
}

func numericDirection(before, after float64) string {
	const epsilon = 1e-9
	if after < before-epsilon {
		return "less"
	}
	if after > before+epsilon {
		return "greater"
	}
	return "equal"
}

func relativeErrorPercent(model, native float64) float64 {
	if native == 0 {
		if model == 0 {
			return 0
		}
		return math.Inf(1)
	}
	return math.Abs(model-native) / math.Abs(native) * 100
}

func writeCanonicalRealIndexReport(t *testing.T, report canonicalRealIndexReport) {
	t.Helper()
	path := os.Getenv("SQL_GUNYU_POSTGRES_REAL_INDEX_REPORT")
	if path == "" {
		return
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("SQL_GUNYU_POSTGRES_REAL_INDEX_REPORT must be an absolute path")
	}
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(encoded, '\n'), 0o644); err != nil {
		t.Fatalf("write canonical real-index report: %v", err)
	}
}

func writeCanonicalRealIndexMarkdownReport(t *testing.T, report canonicalRealIndexReport) {
	t.Helper()
	path := os.Getenv("SQL_GUNYU_POSTGRES_REAL_INDEX_MARKDOWN_REPORT")
	if path == "" {
		return
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("SQL_GUNYU_POSTGRES_REAL_INDEX_MARKDOWN_REPORT must be an absolute path")
	}
	if err := os.WriteFile(path, []byte(buildCanonicalRealIndexMarkdownReport(report)), 0o644); err != nil {
		t.Fatalf("write canonical real-index Markdown report: %v", err)
	}
}

func buildCanonicalRealIndexMarkdownReport(report canonicalRealIndexReport) string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "# PostgreSQL 17 Canonical 真实索引复测报告\n\n")
	fmt.Fprintf(&builder, "本报告由 PG17 全量真实索引矩阵生成。PostgreSQL 版本为 `%s`，内部模型为 `%s` / `%s`。成本均为规划成本单位，不是执行时间；测试只执行不带 `ANALYZE` 的 EXPLAIN，不执行 workload DML。\n\n", report.PostgreSQLVersion, report.Provider, report.ModelRevision)
	builder.WriteString("## 测试流程\n\n")
	builder.WriteString("1. 在独立的 `sql_gunyu_canonical_real_index` schema 中创建固定数据，关闭 fixture 表 autovacuum，并执行受控 ANALYZE，避免采集过程中 catalog 漂移。\n")
	builder.WriteString("2. 对每个 case 执行 `EXPLAIN (FORMAT JSON)`，取得优化前 PostgreSQL 完整计划和 total cost。\n")
	builder.WriteString("3. 收集同一时点的 catalog、统计信息和 planner settings，让内部模型重放该计划并估算优化前成本。\n")
	builder.WriteString("4. 对每个候选索引逐个执行真实 `CREATE INDEX`，校验 catalog 后再次执行 PostgreSQL EXPLAIN。\n")
	builder.WriteString("5. 索引仍存在时重新收集 index/table metadata 和 statistics，让内部模型重放优化后的 PostgreSQL 计划并估算优化后成本。\n")
	builder.WriteString("6. 比较两阶段的成本相对差异 `abs(internal-pg)/abs(pg)*100%`，并比较完整 operator/relation/index/order 树；随后删除索引并确认无残留。\n\n")
	builder.WriteString("> “计划一致”表示内部成本模型对该 PostgreSQL 计划的结构化重放与 PG operator tree 一致；内部模型当前不是独立的 PostgreSQL 查询优化器，因此该字段不代表它独立搜索出了相同计划。\n\n")
	builder.WriteString("## 结果摘要\n\n")
	builder.WriteString("| 指标 | 结果 |\n|---|---:|\n")
	fmt.Fprintf(&builder, "| Canonical cases | %d / %d |\n", report.NativeBaselinePlans, report.TotalCases)
	fmt.Fprintf(&builder, "| 优化前内部成本可估算 | %d / %d |\n", report.ModelBaselinesEvaluable, report.TotalCases)
	fmt.Fprintf(&builder, "| 优化前计划一致 | %d / %d |\n", report.BaselinePlanMatches, report.TotalCases)
	fmt.Fprintf(&builder, "| 真实创建并删除候选索引 | %d / %d |\n", report.CreatedCandidateIndexes, report.DeclaredCandidates)
	fmt.Fprintf(&builder, "| 优化后物理统计重放可估算 | %d / %d |\n", report.PhysicalCandidatesEvaluable, report.DeclaredCandidates)
	fmt.Fprintf(&builder, "| 优化后计划一致 | %d / %d |\n", report.CandidatePlanMatches, report.DeclaredCandidates)
	fmt.Fprintf(&builder, "| 优化后成本差异不超过 30%% | %d / %d |\n\n", report.WithinThirtyPercent, report.PhysicalCandidatesEvaluable)

	builder.WriteString("## 每个 case 的优化前后结果\n\n")
	builder.WriteString("`不适用（未声明候选索引）` 表示诊断型或边界 case 没有优化后阶段；`N/A (状态码)` 只表示内部模型因缺少统计或未建模算子而拒绝估算。多候选 case 每次只创建一个索引，因此每个候选各占一行。\n\n")
	builder.WriteString("| Case | 测试内容 | 候选索引 | 优化前 PG cost | 优化前 internal cost | 优化前差异 | 优化前计划 | 优化后 PG cost | 优化后 internal cost | 优化后差异 | 优化后计划 |\n")
	builder.WriteString("|---|---|---|---:|---:|---:|---|---:|---:|---:|---|\n")
	for caseIndex := range report.Cases {
		caseReport := &report.Cases[caseIndex]
		if len(caseReport.Candidates) == 0 {
			writeCanonicalMarkdownRow(&builder, caseReport, nil)
			continue
		}
		for candidateIndex := range caseReport.Candidates {
			writeCanonicalMarkdownRow(&builder, caseReport, &caseReport.Candidates[candidateIndex])
		}
	}

	builder.WriteString("\n## 执行计划不一致明细\n\n")
	mismatches := 0
	for caseIndex := range report.Cases {
		caseReport := &report.Cases[caseIndex]
		if !caseReport.BaselinePlanMatches {
			mismatches++
			fmt.Fprintf(&builder, "- `%s` 优化前：PG=`%s`；internal=`%s`。\n", caseReport.ID, escapeMarkdownCode(renderPlan(caseReport.NativeBaseline.Plan)), escapeMarkdownCode(renderPlan(caseReport.ModelBaseline.Plan)))
		}
		for candidateIndex := range caseReport.Candidates {
			candidate := &caseReport.Candidates[candidateIndex]
			if candidate.PlanMatches {
				continue
			}
			mismatches++
			fmt.Fprintf(&builder, "- `%s` / `%s` 优化后：PG=`%s`；internal=`%s`。\n", caseReport.ID, candidate.Name, escapeMarkdownCode(renderPlan(candidate.Native.Plan)), escapeMarkdownCode(renderPlan(candidate.PhysicalModel.Plan)))
		}
	}
	if mismatches == 0 {
		builder.WriteString("全部可记录计划的完整结构均一致。\n")
	}

	builder.WriteString("\n## 内部成本不可估算明细\n\n")
	unavailable := 0
	for caseIndex := range report.Cases {
		caseReport := &report.Cases[caseIndex]
		if caseReport.ModelBaseline.Status != pginternal.StatusEvaluable {
			unavailable++
			fmt.Fprintf(&builder, "- `%s` 优化前：`%s`；%s。\n", caseReport.ID, caseReport.ModelBaseline.Status, escapeMarkdownText(caseReport.ModelBaseline.Reason))
		}
		for candidateIndex := range caseReport.Candidates {
			candidate := &caseReport.Candidates[candidateIndex]
			if candidate.PhysicalModel.Status == pginternal.StatusEvaluable {
				continue
			}
			unavailable++
			fmt.Fprintf(&builder, "- `%s` / `%s` 优化后：`%s`；%s。\n", caseReport.ID, candidate.Name, candidate.PhysicalModel.Status, escapeMarkdownText(candidate.PhysicalModel.Reason))
		}
	}
	if unavailable == 0 {
		builder.WriteString("无。\n")
	}

	builder.WriteString("\n## 无候选索引明细\n\n")
	withoutCandidates := 0
	for caseIndex := range report.Cases {
		caseReport := &report.Cases[caseIndex]
		if len(caseReport.Candidates) != 0 || caseReport.NoCandidateReason == "" {
			continue
		}
		withoutCandidates++
		fmt.Fprintf(&builder, "- `%s`：%s\n", caseReport.ID, escapeMarkdownText(caseReport.NoCandidateReason))
	}
	if withoutCandidates == 0 {
		builder.WriteString("无。\n")
	}

	builder.WriteString("\n## Golden 回归合约\n\n")
	builder.WriteString("Golden 测试完全离线运行。`tests/postgresql/workloads/fixtures/postgresql-17.10/canonical_pg17_physical_replay.input.json` 保存规范化的优化前后 PG plan、planner settings、脱敏 metadata/statistics 和候选索引 metadata delta；离线测试从这些输入重新运行内部模型的 112 个 baseline 和 53 个优化后估算，再与同目录的 `canonical_pg17_physical_replay.golden.json` 中的 cost、误差、状态和计划结果精确比较。离线测试不连接 PG，也不读取 DSN。真实 PG17 矩阵仅负责采集和核验 fixture 新鲜度；只有显式设置 `SQL_GUNYU_UPDATE_POSTGRES_GOLDEN=1` 才会同时更新输入和期望结果。\n")

	builder.WriteString("\n## 限制与解释\n\n")
	builder.WriteString("- 优化后 internal cost 使用真实索引存在时重新采集的 catalog/统计信息，并重放 PG 优化后计划；它用于校验已知计划形状下的成本公式。\n")
	builder.WriteString("- 当前 fixture 已重新采集物理索引 `pg_class.relpages/reltuples`；`pg-cost-v4` 不再对这些候选索引使用列宽估算降级。\n")
	builder.WriteString("- `PG-S7-03` 使用受控诊断索引、`work_mem=64kB` 和 `enable_seqscan=off` 稳定覆盖 Bitmap Heap Scan；该索引不是优化建议，正式矩阵仍不执行 `EXPLAIN ANALYZE`。\n")
	builder.WriteString("- 推荐阶段的 pre-DDL what-if 仍保存在机器可读 JSON 的 `pre_ddl_what_if_model` 字段，但不替代本报告要求的优化后 physical replay。\n")
	builder.WriteString("- 没有执行 `EXPLAIN ANALYZE`，因此不能把 cost 差异表述为真实耗时差异。\n")
	builder.WriteString("- 无候选索引的 case 没有“优化后”阶段；多候选设计仍按单索引隔离测试。\n")
	return builder.String()
}

func writeCanonicalMarkdownRow(builder *strings.Builder, caseReport *canonicalRealIndexCaseReport, candidate *canonicalRealIndexCandidateReport) {
	beforeModel := formatModelCost(caseReport.ModelBaseline)
	beforeError := formatErrorPercent(caseReport.BaselineErrorPct)
	beforePlan := formatPlanMatch(caseReport.BaselinePlanMatches)
	if candidate == nil {
		fmt.Fprintf(builder, "| %s | %s | — | %.6f | %s | %s | %s | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |\n",
			caseReport.ID, escapeMarkdownText(caseReport.Title), caseReport.NativeBaseline.TotalCost, beforeModel, beforeError, beforePlan)
		return
	}
	fmt.Fprintf(builder, "| %s | %s | `%s` | %.6f | %s | %s | %s | %.6f | %s | %s | %s |\n",
		caseReport.ID, escapeMarkdownText(caseReport.Title), candidate.Name, caseReport.NativeBaseline.TotalCost, beforeModel, beforeError, beforePlan,
		candidate.Native.TotalCost, formatModelCost(candidate.PhysicalModel), formatErrorPercent(candidate.RelativeErrorPct), formatPlanMatch(candidate.PlanMatches))
}

func formatModelCost(report canonicalModelEstimateReport) string {
	if report.Status != pginternal.StatusEvaluable {
		return "N/A (" + string(report.Status) + ")"
	}
	return fmt.Sprintf("%.6f", report.Cost)
}

func formatErrorPercent(value *float64) string {
	if value == nil {
		return "N/A"
	}
	return fmt.Sprintf("%.2f%%", *value)
}

func formatPlanMatch(matches bool) string {
	if matches {
		return "一致"
	}
	return "不一致（见明细）"
}

func escapeMarkdownCode(value string) string {
	return strings.ReplaceAll(value, "`", "\\`")
}

func escapeMarkdownText(value string) string {
	value = strings.ReplaceAll(value, "\n", " ")
	return strings.ReplaceAll(value, "|", "\\|")
}

func cleanupCanonicalRealIndexSchema(t *testing.T, database *sql.DB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := database.ExecContext(ctx, `DROP SCHEMA IF EXISTS "sql_gunyu_canonical_real_index" CASCADE`); err != nil {
		t.Errorf("drop canonical real-index schema: %v", err)
	}
}

func canonicalRealIndexSetupSQL() []string {
	return []string{
		`CREATE SCHEMA "sql_gunyu_canonical_real_index"`,
		`SET default_statistics_target = 1000`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_items (id bigint, tenant_id bigint, payload text, active boolean, status text, optional_code text)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_orders (id bigint, tenant_id bigint, region_id bigint, account_id bigint, nullable_account_id bigint, status text, created_at timestamptz, amount numeric, payload text, tag_ids integer[])`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_accounts (id bigint, tenant_id bigint, created_at timestamptz, disabled boolean, display_name text, optional_code text, previous_code text, active boolean)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_tenants (id bigint, slug text)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_large_events (id bigint, tenant_id bigint, created_at timestamptz)`,
		`CREATE TABLE "sql_gunyu_canonical_real_index".pg_partitioned_orders (id bigint, tenant_id bigint, created_at timestamptz) PARTITION BY RANGE (created_at)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_partitioned_orders_2024 PARTITION OF "sql_gunyu_canonical_real_index".pg_partitioned_orders FOR VALUES FROM ('2024-01-01') TO ('2025-01-01')`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_partitioned_orders_2025 PARTITION OF "sql_gunyu_canonical_real_index".pg_partitioned_orders FOR VALUES FROM ('2025-01-01') TO ('2026-01-01')`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_partitioned_orders_2026 PARTITION OF "sql_gunyu_canonical_real_index".pg_partitioned_orders FOR VALUES FROM ('2026-01-01') TO ('2027-01-01')`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_partitioned_orders_default PARTITION OF "sql_gunyu_canonical_real_index".pg_partitioned_orders DEFAULT`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_order_archive (id bigint, tenant_id bigint, payload text)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_order_status_updates (order_id bigint, status text)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_foreign_orders (id bigint, tenant_id bigint)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_custom_orders (id bigint, tenant_id bigint)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_unanalyzed_orders (id bigint, tenant_id bigint)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_events (id bigint, metadata jsonb, tag_ids integer[], created_at timestamptz)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_campaigns (id bigint, active_period daterange)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_account_updates (id bigint, tenant_id bigint)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_nodes (id bigint, parent_id bigint)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_documents (id bigint, body text)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_network_events (id bigint, network cidr, ip_address inet)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_places (id bigint, location point)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_xml_messages (payload text)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_reservations (id bigint, starts_at timestamptz, ends_at timestamptz)`,
		`CREATE UNLOGGED TABLE "sql_gunyu_canonical_real_index".pg_audit_events (id bigint GENERATED BY DEFAULT AS IDENTITY, created_at timestamptz DEFAULT clock_timestamp())`,
		`DO $canonical$
DECLARE fixture record;
BEGIN
  FOR fixture IN
    SELECT c.relname FROM pg_catalog.pg_class c
    JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
    WHERE n.nspname='sql_gunyu_canonical_real_index' AND c.relkind='r'
    ORDER BY c.relname
  LOOP
    EXECUTE format('ALTER TABLE %I.%I SET (autovacuum_enabled=false, toast.autovacuum_enabled=false)', 'sql_gunyu_canonical_real_index', fixture.relname);
  END LOOP;
END
$canonical$`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_items SELECT g, g % 100, repeat('x', 32), g % 10 <> 0, CASE WHEN g % 1000 = 0 THEN 'rare' WHEN g % 2 = 0 THEN 'open' ELSE 'closed' END, CASE WHEN g % 10 = 0 THEN NULL ELSE 'code-' || (g % 100)::text END FROM generate_series(1, 100000) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_accounts SELECT g, g % 100, TIMESTAMPTZ '2024-01-01 00:00:00+00' + (g % 1000) * INTERVAL '1 day', g % 20 = 0, CASE WHEN g % 2 = 0 THEN 'Acme_' ELSE 'Example ' END || g, CASE WHEN g % 7 = 0 THEN NULL ELSE (g % 50)::text END, CASE WHEN g % 11 = 0 THEN NULL ELSE (g % 50)::text END, CASE WHEN g % 3 = 0 THEN NULL ELSE g % 2 = 0 END FROM generate_series(1, 10000) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_tenants SELECT g, CASE WHEN g = 42 THEN 'selected' ELSE 'tenant-' || g END FROM generate_series(1, 100) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_orders SELECT g, g % 100, g % 10, (g % 10000) + 1, CASE WHEN g % 20 = 0 THEN NULL ELSE (g % 10000) + 1 END, CASE WHEN g % 5 = 0 THEN 'closed' ELSE 'open' END, TIMESTAMPTZ '2024-01-01 00:00:00+00' + (g % 1000) * INTERVAL '1 day', (g % 100000)::numeric / 10, repeat(chr(97 + (g % 20)::int), 32), ARRAY[(g % 100)::int, ((g + 1) % 100)::int, ((g + 2) % 100)::int] FROM generate_series(1, 100000) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_large_events SELECT g, g % 100, TIMESTAMPTZ '2024-01-01 00:00:00+00' + (g % 1000) * INTERVAL '1 day' FROM generate_series(1, 200000) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_partitioned_orders SELECT g, g % 100, TIMESTAMPTZ '2024-01-01 00:00:00+00' + (g % 1095) * INTERVAL '1 day' FROM generate_series(1, 100000) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_order_status_updates SELECT g, CASE WHEN g % 2 = 0 THEN 'open' ELSE 'closed' END FROM generate_series(1, 1000) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_foreign_orders SELECT g, g % 100 FROM generate_series(1, 1000) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_custom_orders SELECT g, g % 100 FROM generate_series(1, 1000) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_unanalyzed_orders SELECT g, g % 100 FROM generate_series(1, 1000) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_events SELECT g, jsonb_build_object('kind', CASE WHEN g % 2 = 0 THEN 'login' ELSE 'purchase' END, 'amount', g % 200, 'source', 'canonical'), ARRAY[(g % 100)::int, ((g + 1) % 100)::int, ((g + 2) % 100)::int], TIMESTAMPTZ '2025-01-01 00:00:00+00' + g * INTERVAL '1 hour' FROM generate_series(1, 1000) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_campaigns SELECT g, daterange(DATE '2026-01-01' + (g % 20)::int, DATE '2026-02-01' + (g % 20)::int, '[)') FROM generate_series(1, 100) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_account_updates SELECT g, (g + 1) % 100 FROM generate_series(1, 100) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_nodes SELECT g, CASE WHEN g = 1 THEN NULL ELSE g / 2 END FROM generate_series(1, 100) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_documents SELECT g, CASE WHEN g % 2 = 0 THEN 'database tuning and query planning' ELSE 'ordinary document' END FROM generate_series(1, 1000) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_network_events SELECT g, cidr '10.0.0.0/8', inet '10.0.0.1' + g FROM generate_series(1, 1000) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_places SELECT g, point((g % 20)::float8, (g % 20)::float8) FROM generate_series(1, 1000) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_xml_messages SELECT '<order><id>' || g || '</id></order>' FROM generate_series(1, 100) AS g`,
		`INSERT INTO "sql_gunyu_canonical_real_index".pg_reservations SELECT g, TIMESTAMPTZ '2026-01-01 00:00:00+00' + g * INTERVAL '1 hour', TIMESTAMPTZ '2026-01-01 00:00:00+00' + (g + 2) * INTERVAL '1 hour' FROM generate_series(1, 1000) AS g`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_items`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_orders`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_accounts`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_tenants`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_large_events`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_partitioned_orders`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_order_status_updates`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_foreign_orders`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_custom_orders`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_events`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_campaigns`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_account_updates`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_nodes`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_documents`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_network_events`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_places`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_xml_messages`,
		`ANALYZE "sql_gunyu_canonical_real_index".pg_reservations`,
	}
}
