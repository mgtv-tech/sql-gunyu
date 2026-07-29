//go:build postgresql_integration

package cost

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	pgtestenv "git.imgo.tv/ft/sql-gunyu/internal/postgresqltestenv"
	workloads "git.imgo.tv/ft/sql-gunyu/internal/postgresqltestworkload"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pginternal "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/internal"
	pgprofile "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/profile"
)

const (
	bulkLoadSchemaEnv = "SQL_GUNYU_POSTGRES_BULK_SCHEMA"
	bulkLoadReportEnv = "SQL_GUNYU_POSTGRES_BULK_REPORT"
)

type bulkLoadRealIndexReport struct {
	PostgreSQLVersion   string                   `json:"postgresql_version"`
	Database            string                   `json:"database"`
	Schema              string                   `json:"schema"`
	ExactRows           int64                    `json:"exact_rows"`
	InitialIndexes      []string                 `json:"initial_indexes"`
	CompatibleCaseIDs   []string                 `json:"compatible_case_ids"`
	IncompatibleCaseIDs []string                 `json:"incompatible_case_ids"`
	Matrix              canonicalRealIndexReport `json:"matrix"`
}

// TestCanonicalPG17BulkLoadAgainstRealIndexes reuses an existing, explicitly
// selected bulk schema. It never creates, drops, or repopulates the schema; it
// only creates declared idx_pg_* candidates one at a time and restores the
// exact baseline index-name set before returning.
func TestCanonicalPG17BulkLoadAgainstRealIndexes(t *testing.T) {
	dsn, _ := pgtestenv.IntegrationDSN()
	schema := strings.TrimSpace(os.Getenv(bulkLoadSchemaEnv))
	if dsn == "" || schema == "" {
		t.Skipf("set %s and %s to run the bulk real-index matrix", pgtestenv.IntegrationDSNEnv, bulkLoadSchemaEnv)
	}
	if err := pgtestenv.ValidateMutationTarget(dsn, schema, pgtestenv.AllowRemoteDDL()); err != nil {
		t.Fatal(err)
	}
	manifest := loadCanonicalCostManifest(t)
	definitions, expectedCandidates, err := selectBulkLoadCases(*manifest, os.Getenv(bulkLoadCaseSetEnv))
	if err != nil {
		t.Fatal(err)
	}
	declaredCandidates := 0
	for _, definition := range definitions {
		declaredCandidates += len(definition.CandidateIndexes)
	}
	if declaredCandidates != expectedCandidates {
		t.Fatalf("bulk canonical candidates=%d want=%d", declaredCandidates, expectedCandidates)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	database, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Errorf("close PostgreSQL bulk matrix database: %v", err)
		}
	})
	connection, err := database.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := connection.Close(); err != nil {
			t.Errorf("close PostgreSQL bulk matrix connection: %v", err)
		}
	})

	var versionNum int
	var version, databaseName string
	if err := connection.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int, current_setting('server_version'), current_database()`).Scan(&versionNum, &version, &databaseName); err != nil {
		t.Fatal(err)
	}
	if err := pgtestenv.ValidateServerMajor(versionNum / 10000); err != nil {
		t.Fatal(err)
	}
	if versionNum/10000 != 17 {
		t.Fatalf("bulk real-index matrix is PG17-only; connected major=%d", versionNum/10000)
	}
	if err := assertBulkSchemaExists(ctx, connection, schema); err != nil {
		t.Fatal(err)
	}
	initialIndexes, err := bulkSchemaIndexNames(ctx, connection, schema)
	if err != nil {
		t.Fatal(err)
	}
	if err := assertNoManagedCandidateIndexes(initialIndexes); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		if err := dropCanonicalRealIndex(cleanupCtx, connection, schema, "sql_gunyu_accounts_id_unique"); err != nil {
			t.Errorf("cleanup bulk conflict index: %v", err)
		}
	})
	rows, err := bulkSchemaExactRows(ctx, connection, schema)
	if err != nil {
		t.Fatal(err)
	}
	if rows < 10_000_000 {
		t.Fatalf("bulk schema catalog-estimated rows=%d want at least 10000000", rows)
	}
	if _, err := connection.ExecContext(ctx, `SET search_path = `+pgx.Identifier{schema}.Sanitize()+`, pg_catalog`); err != nil {
		t.Fatal(err)
	}

	report := bulkLoadRealIndexReport{
		PostgreSQLVersion:   version,
		Database:            databaseName,
		Schema:              schema,
		ExactRows:           rows,
		InitialIndexes:      append([]string(nil), initialIndexes...),
		CompatibleCaseIDs:   caseIDs(definitions),
		IncompatibleCaseIDs: incompatibleCanonicalCaseIDs(*manifest, definitions),
		Matrix: canonicalRealIndexReport{
			PostgreSQLVersion: version,
			Profile:           "postgresql/17/v1",
			Provider:          analysis.CostProviderPostgreSQLInternal,
			ModelRevision:     pgprofile.CostModelRevision,
			TotalCases:        len(definitions),
		},
	}
	for i := range definitions {
		definition := definitions[i]
		t.Run(definition.ID, func(t *testing.T) {
			caseReport := compareCanonicalCaseWithRealIndexes(ctx, t, database, connection, version, schema, definition, nil)
			report.Matrix.Cases = append(report.Matrix.Cases, caseReport)
		})
	}
	if len(report.Matrix.Cases) != len(definitions) {
		t.Fatalf("completed bulk comparisons=%d want=%d", len(report.Matrix.Cases), len(definitions))
	}
	sort.Slice(report.Matrix.Cases, func(i, j int) bool { return report.Matrix.Cases[i].ID < report.Matrix.Cases[j].ID })
	if err := summarizeBulkMatrix(&report.Matrix); err != nil {
		t.Fatal(err)
	}
	if report.Matrix.NativeBaselinePlans != len(definitions) || report.Matrix.DeclaredCandidates != expectedCandidates || report.Matrix.CreatedCandidateIndexes != expectedCandidates {
		t.Fatalf("incomplete bulk matrix summary: %#v", report.Matrix)
	}

	if err := dropCanonicalRealIndex(ctx, connection, schema, "sql_gunyu_accounts_id_unique"); err != nil {
		t.Fatal(err)
	}
	if _, err := connection.ExecContext(ctx, `RESET search_path`); err != nil {
		t.Fatal(err)
	}
	afterIndexes, err := bulkSchemaIndexNames(ctx, connection, schema)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(initialIndexes, "\x00") != strings.Join(afterIndexes, "\x00") {
		t.Fatalf("bulk schema index set changed: before=%v after=%v", initialIndexes, afterIndexes)
	}
	writeBulkLoadReport(t, report)
	t.Logf("PG17 bulk matrix: database=%s schema=%s exact_rows=%d cases=%d candidates=%d model_baselines=%d model_candidates=%d native_index_uses=%d",
		databaseName, schema, rows, report.Matrix.TotalCases, report.Matrix.DeclaredCandidates,
		report.Matrix.ModelBaselinesEvaluable, report.Matrix.ModelCandidatesEvaluable, report.Matrix.NativeCandidateUses)
}

func caseIDs(definitions []workloads.CaseDefinition) []string {
	ids := make([]string, 0, len(definitions))
	for _, definition := range definitions {
		ids = append(ids, definition.ID)
	}
	return ids
}

func incompatibleCanonicalCaseIDs(manifest workloads.Manifest, compatible []workloads.CaseDefinition) []string {
	selected := make(map[string]struct{}, len(compatible))
	for _, definition := range compatible {
		selected[definition.ID] = struct{}{}
	}
	result := make([]string, 0, len(manifest.Cases)-len(compatible))
	for _, definition := range manifest.Cases {
		if _, ok := selected[definition.ID]; !ok {
			result = append(result, definition.ID)
		}
	}
	return result
}

func assertBulkSchemaExists(ctx context.Context, connection *sql.Conn, schema string) error {
	var exists bool
	if err := connection.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname=$1)`, schema).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("PostgreSQL bulk schema %q does not exist", schema)
	}
	return nil
}

func bulkSchemaExactRows(ctx context.Context, connection *sql.Conn, schema string) (int64, error) {
	result, err := connection.QueryContext(ctx, `SELECT c.relname FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
WHERE n.nspname=$1 AND c.relkind='r' ORDER BY c.relname`, schema)
	if err != nil {
		return 0, err
	}
	var tables []string
	for result.Next() {
		var table string
		if err := result.Scan(&table); err != nil {
			result.Close()
			return 0, err
		}
		tables = append(tables, table)
	}
	if err := result.Close(); err != nil {
		return 0, err
	}
	var total int64
	for _, table := range tables {
		var count int64
		if err := connection.QueryRowContext(ctx, `SELECT count(*) FROM `+pgx.Identifier{schema, table}.Sanitize()).Scan(&count); err != nil {
			return 0, fmt.Errorf("count PostgreSQL bulk table %s: %w", table, err)
		}
		total += count
	}
	return total, nil
}

func bulkSchemaIndexNames(ctx context.Context, connection *sql.Conn, schema string) ([]string, error) {
	rows, err := connection.QueryContext(ctx, `SELECT c.relname FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
WHERE n.nspname=$1 AND c.relkind IN ('i','I') ORDER BY c.relname`, schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func assertNoManagedCandidateIndexes(indexes []string) error {
	for _, name := range indexes {
		if strings.HasPrefix(name, "idx_pg_") || name == "sql_gunyu_accounts_id_unique" {
			return fmt.Errorf("bulk schema contains stale managed candidate index %q", name)
		}
	}
	return nil
}

func summarizeBulkMatrix(report *canonicalRealIndexReport) error {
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
			return fmt.Errorf("case %s returned unknown provider status %q", caseReport.ID, caseReport.ProviderStatus)
		}
		if !caseReport.ProviderVerified {
			return fmt.Errorf("case %s did not verify the internal provider identity", caseReport.ID)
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
	return nil
}

func writeBulkLoadReport(t *testing.T, report bulkLoadRealIndexReport) {
	t.Helper()
	path := os.Getenv(bulkLoadReportEnv)
	if path == "" {
		return
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("%s must be an absolute path", bulkLoadReportEnv)
	}
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(encoded, '\n'), 0o644); err != nil {
		t.Fatalf("write PostgreSQL bulk report: %v", err)
	}
}
