package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/mgtv-tech/sql-gunyu/internal/testdbversion"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	gunyudb "github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

var updatePlanDigests = flag.Bool(
	"update-plan-digests",
	false,
	"rewrite only expected before/after plan digests in recorded replay fixtures after non-digest gates pass",
)

func TestCandidateIndexUsageRequiresExactTableAndIndexSet(t *testing.T) {
	indexes := []benchIndex{
		{Table: "gc_users", Name: "idx_city", Columns: []string{"city"}},
		{Table: "gc_orders", Name: "idx_user", Columns: []string{"user_id"}},
	}
	mysqlUsed := mysqlUsedCandidateIndexes([]explainAccess{
		{Table: "u", Key: "idx_city"},
	}, indexes)
	internalUsed := internalUsedCandidateIndexes([]cost.IndexRef{
		{Table: "gc_orders", Name: "idx_user"},
	}, indexes)
	if equalStrings(mysqlUsed, internalUsed) {
		t.Fatalf("different candidate sets reported as equal: mysql=%v internal=%v", mysqlUsed, internalUsed)
	}

	internalUsed = internalUsedCandidateIndexes([]cost.IndexRef{
		{Table: "GC_USERS", Name: "IDX_CITY"},
	}, indexes)
	if !equalStrings(mysqlUsed, internalUsed) {
		t.Fatalf("case-insensitive candidate identity mismatch: mysql=%v internal=%v", mysqlUsed, internalUsed)
	}
}

func TestMySQLUsedCandidateIndexesParsesIndexMergeKeys(t *testing.T) {
	indexes := []benchIndex{
		{Table: "gc_users", Name: "idx_city", Columns: []string{"city"}},
		{Table: "gc_users", Name: "idx_age", Columns: []string{"age"}},
		{Table: "gc_users", Name: "idx_status", Columns: []string{"status"}},
	}
	for _, key := range []string{
		"union(idx_city,idx_age)",
		"intersect(idx_city,idx_age)",
		"sort_union(idx_city,idx_age)",
		"union(intersect(idx_city,idx_age),idx_status)",
	} {
		got := mysqlUsedCandidateIndexes([]explainAccess{{Table: "gc_users", Key: key}}, indexes)
		want := []string{"gc_users.idx_age", "gc_users.idx_city"}
		if strings.Contains(key, "idx_status") {
			want = append(want, "gc_users.idx_status")
		}
		if !equalStrings(got, want) {
			t.Errorf("key %q candidate indexes=%v, want %v", key, got, want)
		}
	}
}

func TestBaselinePlansEquivalentChecksShapeAndCostTolerance(t *testing.T) {
	before := mysqlPlan{
		QueryCost: 100,
		Accesses:  []explainAccess{{Table: "u", AccessType: "ALL"}, {Table: "o", AccessType: "eq_ref", Key: "PRIMARY", UsedKeyParts: []string{"id"}}},
		UsedKeys:  []string{"PRIMARY"},
	}
	restored := before
	restored.QueryCost = 109
	if !baselinePlansEquivalent(before, restored) {
		t.Fatal("equivalent plan inside cost tolerance was rejected")
	}
	restored.QueryCost = 111
	if baselinePlansEquivalent(before, restored) {
		t.Fatal("plan outside cost tolerance was accepted")
	}
	restored = before
	restored.Accesses = append([]explainAccess(nil), before.Accesses...)
	restored.Accesses[1].AccessType = "ALL"
	if baselinePlansEquivalent(before, restored) {
		t.Fatal("changed access path was accepted as restored baseline")
	}
}

func TestBaselinePlansEquivalentAllowsCostlessDMLShape(t *testing.T) {
	before := mysqlPlan{
		Accesses: []explainAccess{{Table: "gc_orders", AccessType: "index", Key: "PRIMARY", UsedKeyParts: []string{"id"}}},
		UsedKeys: []string{"PRIMARY"},
	}
	if !baselinePlansEquivalent(before, before) {
		t.Fatal("costless DML plan with restored access shape was rejected")
	}
	changed := before
	changed.Accesses = []explainAccess{{Table: "gc_orders", AccessType: "range", Key: "idx_gc_candidate"}}
	changed.UsedKeys = []string{"idx_gc_candidate"}
	if baselinePlansEquivalent(before, changed) {
		t.Fatal("costless DML plan with a residual candidate index was accepted")
	}
}

func TestBaselineRestoredAfterCleanupToleratesBenignTieBreaksAndCacheShifts(t *testing.T) {
	t.Run("symmetric_join_order_flip_accepted", func(t *testing.T) {
		before := mysqlPlan{
			QueryCost: 4066826.09,
			Accesses: []explainAccess{
				{Table: "l", AccessType: "ALL"},
				{Table: "u", AccessType: "eq_ref", Key: "PRIMARY", UsedKeyParts: []string{"id"}},
				{Table: "o", AccessType: "ALL"},
			},
			UsedKeys: []string{"PRIMARY"},
		}
		restored := mysqlPlan{
			QueryCost: 4084926.35,
			Accesses: []explainAccess{
				{Table: "o", AccessType: "ALL"},
				{Table: "u", AccessType: "eq_ref", Key: "PRIMARY", UsedKeyParts: []string{"id"}},
				{Table: "l", AccessType: "ALL"},
			},
			UsedKeys: []string{"PRIMARY"},
		}
		if err := baselineRestoredAfterCleanup(before, restored); err != nil {
			t.Fatalf("symmetric join-order flip rejected: %v", err)
		}
	})

	t.Run("semijoin_materialization_tie_and_buffer_pool_shift_accepted", func(t *testing.T) {
		before := mysqlPlan{
			QueryCost: 23861.21,
			Accesses: []explainAccess{
				{Table: "gc_orders", AccessType: "ALL"},
				{Table: "gc_users", AccessType: "eq_ref", Key: "PRIMARY", UsedKeyParts: []string{"id"}},
			},
			UsedKeys: []string{"PRIMARY"},
		}
		restored := mysqlPlan{
			QueryCost: 29463.26,
			Accesses: []explainAccess{
				{Table: "<subquery2>", AccessType: "ALL"},
				{Table: "gc_orders", AccessType: "ALL"},
				{Table: "gc_users", AccessType: "eq_ref", Key: "PRIMARY", UsedKeyParts: []string{"id"}},
			},
			UsedKeys: []string{"PRIMARY"},
		}
		if err := baselineRestoredAfterCleanup(before, restored); err != nil {
			t.Fatalf("semijoin tie-break + buffer-pool cost shift rejected: %v", err)
		}
	})

	t.Run("costless_dml_restored_accepted", func(t *testing.T) {
		before := mysqlPlan{
			Accesses: []explainAccess{{Table: "gc_orders", AccessType: "index", Key: "PRIMARY", UsedKeyParts: []string{"id"}}},
			UsedKeys: []string{"PRIMARY"},
		}
		if err := baselineRestoredAfterCleanup(before, before); err != nil {
			t.Fatalf("costless DML restored plan rejected: %v", err)
		}
	})

	t.Run("residual_candidate_index_rejected", func(t *testing.T) {
		before := mysqlPlan{
			QueryCost: 5068.95,
			Accesses:  []explainAccess{{Table: "gc_users", AccessType: "ALL"}},
		}
		restored := mysqlPlan{
			QueryCost: 5068.95,
			Accesses:  []explainAccess{{Table: "gc_users", AccessType: "ref", Key: "idx_gc_city", UsedKeyParts: []string{"city"}}},
			UsedKeys:  []string{"idx_gc_city"},
		}
		if err := baselineRestoredAfterCleanup(before, restored); err == nil {
			t.Fatal("plan still using residual candidate index was accepted")
		}
	})

	t.Run("changed_base_table_access_type_rejected", func(t *testing.T) {
		before := mysqlPlan{
			QueryCost: 5068.95,
			Accesses:  []explainAccess{{Table: "gc_users", AccessType: "ALL"}},
		}
		restored := mysqlPlan{
			QueryCost: 5068.95,
			Accesses:  []explainAccess{{Table: "gc_users", AccessType: "index", Key: "PRIMARY", UsedKeyParts: []string{"id"}}},
			UsedKeys:  []string{"PRIMARY"},
		}
		if err := baselineRestoredAfterCleanup(before, restored); err == nil {
			t.Fatal("plan with changed base-table access path was accepted")
		}
	})

	t.Run("cost_drift_beyond_cache_bound_rejected", func(t *testing.T) {
		before := mysqlPlan{
			QueryCost: 100,
			Accesses:  []explainAccess{{Table: "gc_users", AccessType: "ALL"}},
		}
		for _, badCost := range []float64{0, 20, 450} {
			restored := before
			restored.QueryCost = badCost
			if err := baselineRestoredAfterCleanup(before, restored); err == nil {
				t.Fatalf("restored query_cost=%.2f beyond [0.25x, 4.0x] bound was accepted", badCost)
			}
		}
	})
}

func TestPrepareLocalFixtureStatementsPinDeterministicInnoDBStats(t *testing.T) {
	stmts := prepareLocalFixtureStatements("target_schema", "source_schema")
	createCount := 0
	for _, stmt := range stmts {
		if !strings.HasPrefix(stmt, "CREATE TABLE ") {
			continue
		}
		createCount++
		for _, want := range []string{"STATS_PERSISTENT=1", "STATS_AUTO_RECALC=0", "STATS_SAMPLE_PAGES=1000"} {
			if !strings.Contains(stmt, want) {
				t.Errorf("CREATE TABLE statement missing %q: %s", want, stmt)
			}
		}
	}
	if createCount != 4 {
		t.Fatalf("CREATE TABLE count=%d, want 4", createCount)
	}
}

func TestQueryHasResultOrderOnlyUsesOutermostOrdering(t *testing.T) {
	tests := []struct {
		sql  string
		want bool
	}{
		{"SELECT id FROM users", false},
		{"SELECT id FROM users ORDER BY id", true},
		{"SELECT ROW_NUMBER() OVER (ORDER BY id) FROM users", false},
		{"SELECT id FROM users UNION ALL SELECT id FROM users ORDER BY id", true},
	}
	for _, test := range tests {
		got, err := queryHasResultOrder(test.sql)
		if err != nil {
			t.Fatalf("%s: %v", test.sql, err)
		}
		if got != test.want {
			t.Fatalf("%s: ordered=%t, want %t", test.sql, got, test.want)
		}
	}
}

func TestConsumeQueryChecksumDistinguishesNullEmptyAndOrdering(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	mock.ExpectQuery(regexp.QuoteMeta("SELECT null_value")).
		WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(nil))
	_, nullChecksum, err := consumeQuery(context.Background(), db, "SELECT null_value", false)
	if err != nil {
		t.Fatal(err)
	}
	mock.ExpectQuery(regexp.QuoteMeta("SELECT empty_value")).
		WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(""))
	_, emptyChecksum, err := consumeQuery(context.Background(), db, "SELECT empty_value", false)
	if err != nil {
		t.Fatal(err)
	}
	if nullChecksum == emptyChecksum {
		t.Fatal("NULL and empty string produced the same checksum")
	}

	mock.ExpectQuery(regexp.QuoteMeta("SELECT ordered_a")).
		WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow("a").AddRow("b"))
	_, orderedA, err := consumeQuery(context.Background(), db, "SELECT ordered_a", true)
	if err != nil {
		t.Fatal(err)
	}
	mock.ExpectQuery(regexp.QuoteMeta("SELECT ordered_b")).
		WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow("b").AddRow("a"))
	_, orderedB, err := consumeQuery(context.Background(), db, "SELECT ordered_b", true)
	if err != nil {
		t.Fatal(err)
	}
	if orderedA == orderedB {
		t.Fatal("explicitly ordered result checksum ignored row order")
	}

	mock.ExpectQuery(regexp.QuoteMeta("SELECT unordered_a")).
		WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow("a").AddRow("b"))
	_, unorderedA, err := consumeQuery(context.Background(), db, "SELECT unordered_a", false)
	if err != nil {
		t.Fatal(err)
	}
	mock.ExpectQuery(regexp.QuoteMeta("SELECT unordered_b")).
		WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow("b").AddRow("a"))
	_, unorderedB, err := consumeQuery(context.Background(), db, "SELECT unordered_b", false)
	if err != nil {
		t.Fatal(err)
	}
	if unorderedA != unorderedB {
		t.Fatal("unordered result checksum changed with row order")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestReplayFixtureOmitsSamplesAndReplaysDeterministically(t *testing.T) {
	info := replayTestTableInfo()
	caseDef := benchCase{
		ID: "REPLAY-S1", Title: "single table", Tags: []string{"filter", "index", "select"}, Tables: []string{"gc_users"},
		SQL:              "SELECT id FROM gc_users WHERE city = 'city_0042'",
		CandidateIndexes: []benchIndex{{Table: "gc_users", Name: "idx_replay_city", Columns: []string{"city"}}},
	}
	infos := map[string]*gunyudb.TableInfo{"gc_users": info}
	tables, candidates, err := captureReplayInputs(caseDef, relationTableInfosFromBare(infos))
	if err != nil {
		t.Fatal(err)
	}
	beforePlan, afterPlan, err := optimizeReplayPlans(context.Background(), replayFixture{
		Version: replayFixtureVersion, Case: caseDef, Tables: tables, Candidates: candidates,
	})
	if err != nil {
		t.Fatal(err)
	}
	before, after := rawFromEstimate(beforePlan), rawFromEstimate(afterPlan)
	result := caseResult{
		Case: caseDef,
		MySQLBefore: mysqlPlan{QueryCost: before.TotalCost, Accesses: []explainAccess{{Table: "gc_users", AccessType: "ALL"}},
			Raw: map[string]any{"attached_condition": "`TEST_SCHEMA`.`gc_users`.`city` = 'city_0042'"}},
		MySQLAfter: mysqlPlan{QueryCost: after.TotalCost, Accesses: []explainAccess{{Table: "gc_users", AccessType: "ref", Key: "idx_replay_city"}},
			UsedKeys: []string{"idx_replay_city"}},
		InternalBaselineRaw: before, InternalCandidateRaw: after,
		DirectionMatch: true, IndexUsageMatch: true, OutputRowsEqual: before.OutputRows == after.OutputRows,
		InternalUsedCandidates: []string{"gc_users.idx_replay_city"},
		replayTables:           tables, replayCandidates: candidates,
	}
	fixture, err := buildReplayFixture(context.Background(), environment{Schema: "test_schema", MySQL: "8.0.45", VCSRevision: "test"}, result)
	if err != nil {
		t.Fatal(err)
	}
	if fixture.Expected.DatabaseVersions == nil || fixture.Expected.DatabaseVersions.Exact != "8.0.45" {
		t.Fatalf("fixture expectation is not bound to captured MySQL version: %#v", fixture.Expected.DatabaseVersions)
	}
	directory := t.TempDir()
	if err := writeReplayFixture(directory, fixture); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, caseDef.ID+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "SECRET_RAW_SAMPLE") {
		t.Fatal("raw sampled value leaked into replay fixture")
	}
	if strings.Contains(string(data), "test_schema") {
		t.Fatal("schema name leaked into replay fixture")
	}
	loaded, err := loadReplayFixture(path)
	if err != nil {
		t.Fatal(err)
	}
	report := replayOneFixture(context.Background(), loaded)
	if len(report.Errors) > 0 {
		t.Fatalf("replay errors: %v", report.Errors)
	}
}

func TestReplayFixtureVersionIdentity(t *testing.T) {
	legacy := replayFixture{Source: replayFixtureSource{MySQLVersion: "8.0.45-0ubuntu0.24.04.1"}}
	if err := validateReplayFixtureVersion(filepath.Join(t.TempDir(), "mysql-8.0.45", "case.json"), legacy); err != nil {
		t.Fatalf("matching legacy fixture directory rejected: %v", err)
	}
	if err := validateReplayFixtureVersion(filepath.Join(t.TempDir(), "mysql-8.4.3", "case.json"), legacy); err == nil {
		t.Fatal("fixture stored under a different MySQL version was accepted")
	}

	versioned := legacy
	versioned.Expected.DatabaseVersions = &testdbversion.Constraint{MinInclusive: "8.4.0", MaxExclusive: "9.0.0"}
	if err := validateReplayFixtureVersion(filepath.Join(t.TempDir(), "case.json"), versioned); err == nil {
		t.Fatal("expectation range that excludes the captured MySQL version was accepted")
	}
}

func TestReplayFixtureExpectationsUseSerializedStatistics(t *testing.T) {
	info := offlineP0TableInfos()["gc_orders"]
	info.Stats.OptimizerSwitches = gunyudb.ParseOptimizerSwitch("use_index_extensions=on")
	createdAt := info.Stats.GetColumnStats("created_at")
	createdAt.MinValue = []byte("2024-01-01 00:00:00")
	createdAt.MaxValue = []byte("2024-12-31 23:59:59")
	caseDef := benchCase{
		ID: "REPLAY-RANGE", Title: "range", Tags: []string{"filter", "index", "select"}, Tables: []string{"gc_orders"},
		SQL:              "SELECT id FROM gc_orders WHERE created_at >= '2024-06-01'",
		CandidateIndexes: []benchIndex{{Table: "gc_orders", Name: "idx_replay_created", Columns: []string{"created_at"}}},
	}
	tables, candidates, err := captureReplayInputs(caseDef, relationTableInfosFromBare(map[string]*gunyudb.TableInfo{"gc_orders": info}))
	if err != nil {
		t.Fatal(err)
	}
	before, after, err := optimizeReplayPlans(context.Background(), replayFixture{
		Version: replayFixtureVersion, Case: caseDef, Tables: tables, Candidates: candidates,
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := buildReplayFixture(context.Background(), environment{Schema: "test_schema", MySQL: "8.0.45"}, caseResult{
		Case:        caseDef,
		MySQLBefore: mysqlPlan{QueryCost: before.TotalCost, Accesses: []explainAccess{{Table: "gc_orders", AccessType: "ALL"}}},
		MySQLAfter: mysqlPlan{QueryCost: after.TotalCost, Accesses: []explainAccess{{
			Table: "gc_orders", AccessType: "range", Key: "idx_replay_created",
		}}},
		replayTables: tables, replayCandidates: candidates,
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var serialized replayFixture
	if err := json.Unmarshal(data, &serialized); err != nil {
		t.Fatal(err)
	}
	if !serialized.Tables["gc_orders"].Stats.OptimizerSwitches.UsesIndexExtensions() {
		t.Fatal("serialized replay inputs lost the enabled index extensions setting")
	}
	var legacy gunyudb.OptimizerSwitches
	if err := json.Unmarshal([]byte(`{"IndexMerge":true}`), &legacy); err != nil || legacy.UsesIndexExtensions() {
		t.Fatalf("legacy statistics without an index extensions setting must require explicit evidence: %v", err)
	}
	if report := replayOneFixture(context.Background(), serialized); len(report.Errors) > 0 {
		t.Fatalf("serialized replay errors: %v", report.Errors)
	}
}

func TestRecordedReplayFixtures(t *testing.T) {
	if *updatePlanDigests {
		t.Log("-update-plan-digests rewrites only expected before_plan_digest/after_plan_digest after cost/direction/index/output gates pass")
		t.Cleanup(func() {
			t.Log("re-run TestRecordedReplayFixtures without -update-plan-digests to review rewritten digests")
		})
	}
	cases, err := loadCases(canonicalWorkloadFile)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob("../workloads/fixtures/*/*.json")
	if err != nil {
		t.Fatal(err)
	}
	runRecordedReplayFixtures(t, cases, paths)
}

func runRecordedReplayFixtures(t *testing.T, cases []benchCase, paths []string) {
	t.Helper()
	if len(paths) != len(cases) {
		t.Fatalf("recorded replay fixture count=%d, want one for each of %d canonical cases", len(paths), len(cases))
	}
	wantCases := make(map[string]benchCase, len(cases))
	for _, caseDef := range cases {
		wantCases[caseDef.ID] = caseDef
	}
	seenCases := make(map[string]bool, len(paths))
	for _, path := range paths {
		path := path
		fixture, err := loadReplayFixture(path)
		if err != nil {
			t.Fatal(err)
		}
		// Inventory is independent of product success and subtest selection.
		wantCase, ok := wantCases[fixture.Case.ID]
		if !ok {
			t.Fatalf("fixture case %s is not in the canonical regression suite", fixture.Case.ID)
		}
		if fixture.Case.SQL != wantCase.SQL ||
			!equalStrings(fixture.Case.Tables, wantCase.Tables) ||
			!equalCandidateIndexes(fixture.Case.CandidateIndexes, wantCase.CandidateIndexes) {
			t.Fatalf("fixture case %s does not match its canonical SQL and candidate indexes", fixture.Case.ID)
		}
		if seenCases[fixture.Case.ID] {
			t.Fatalf("duplicate fixture for canonical case %s", fixture.Case.ID)
		}
		seenCases[fixture.Case.ID] = true
		t.Run(filepath.Base(path), func(t *testing.T) {
			report := replayOneFixture(context.Background(), fixture)
			digestErrors, otherErrors := splitReplayDigestErrors(report.Errors)
			if *updatePlanDigests {
				if len(otherErrors) > 0 {
					t.Fatalf("%s: refusing -update-plan-digests while non-digest gates fail: %v", report.CaseID, report.Errors)
				}
				if len(digestErrors) > 0 {
					if err := updateReplayFixturePlanDigests(path, report.Result.InternalBaselineRaw.PlanDigest, report.Result.InternalCandidateRaw.PlanDigest); err != nil {
						t.Fatalf("%s: update plan digests: %v", report.CaseID, err)
					}
					t.Logf("%s: rewrote before_plan_digest=%s after_plan_digest=%s",
						report.CaseID, report.Result.InternalBaselineRaw.PlanDigest, report.Result.InternalCandidateRaw.PlanDigest)
				}
			} else if len(report.Errors) > 0 {
				t.Fatalf("%s: %v", report.CaseID, report.Errors)
			}
		})
	}
	for _, caseDef := range cases {
		if !seenCases[caseDef.ID] {
			t.Errorf("canonical case %s has no recorded replay fixture", caseDef.ID)
		}
	}
}

func TestRewriteReplayFixturePlanDigestsOnlyChangesDigestFields(t *testing.T) {
	original := []byte(`{
  "version": 2,
  "expected": {
    "after_output_rows": 50,
    "after_plan_digest": "old-after",
    "before_output_rows": 50,
    "before_plan_digest": "old-before",
    "direction_match": true,
    "index_usage_match": true
  }
}
`)
	got, err := rewriteReplayFixturePlanDigests(original, "new-before", "new-after")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(got, []byte(`"before_plan_digest": "old-before"`)) || bytes.Contains(got, []byte(`"after_plan_digest": "old-after"`)) {
		t.Fatalf("digest values were not replaced: %s", got)
	}
	if !bytes.Contains(got, []byte(`"before_plan_digest": "new-before"`)) || !bytes.Contains(got, []byte(`"after_plan_digest": "new-after"`)) {
		t.Fatalf("updated digest values missing: %s", got)
	}
	if !bytes.Contains(got, []byte(`"version": 2`)) || !bytes.Contains(got, []byte(`"direction_match": true`)) || !bytes.Contains(got, []byte(`"index_usage_match": true`)) {
		t.Fatalf("non-digest fields changed: %s", got)
	}
	strippedOriginal := bytes.ReplaceAll(bytes.ReplaceAll(original, []byte("old-before"), nil), []byte("old-after"), nil)
	strippedGot := bytes.ReplaceAll(bytes.ReplaceAll(got, []byte("new-before"), nil), []byte("new-after"), nil)
	if !bytes.Equal(strippedOriginal, strippedGot) {
		t.Fatalf("rewrite changed fields other than digest values:\noriginal remainder:\n%s\ngot remainder:\n%s", strippedOriginal, strippedGot)
	}

	if _, err := rewriteReplayFixturePlanDigests([]byte(`{"before_plan_digest":"a"}`), "b", "c"); err == nil {
		t.Fatal("missing after_plan_digest must be rejected")
	}
}

func splitReplayDigestErrors(errors []string) (digestErrors, otherErrors []string) {
	for _, err := range errors {
		if isPlanDigestMismatch(err) {
			digestErrors = append(digestErrors, err)
			continue
		}
		otherErrors = append(otherErrors, err)
	}
	return digestErrors, otherErrors
}

func isPlanDigestMismatch(err string) bool {
	return strings.Contains(err, "baseline plan digest=") || strings.Contains(err, "candidate plan digest=")
}

func updateReplayFixturePlanDigests(path, beforeDigest, afterDigest string) error {
	if strings.TrimSpace(beforeDigest) == "" || strings.TrimSpace(afterDigest) == "" {
		return fmt.Errorf("refusing to write empty plan digest before=%q after=%q", beforeDigest, afterDigest)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	updated, err := rewriteReplayFixturePlanDigests(data, beforeDigest, afterDigest)
	if err != nil {
		return err
	}
	if bytes.Equal(data, updated) {
		return nil
	}
	return os.WriteFile(path, updated, 0o644)
}

func rewriteReplayFixturePlanDigests(data []byte, beforeDigest, afterDigest string) ([]byte, error) {
	updated, err := replaceUniqueJSONStringField(data, "before_plan_digest", beforeDigest)
	if err != nil {
		return nil, err
	}
	return replaceUniqueJSONStringField(updated, "after_plan_digest", afterDigest)
}

func replaceUniqueJSONStringField(data []byte, field, value string) ([]byte, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	pattern := regexp.MustCompile(`("` + regexp.QuoteMeta(field) + `"\s*:\s*)"[^"]*"`)
	count := 0
	out := pattern.ReplaceAllFunc(data, func(match []byte) []byte {
		count++
		parts := pattern.FindSubmatch(match)
		return append(append([]byte{}, parts[1]...), encoded...)
	})
	if count != 1 {
		return nil, fmt.Errorf("fixture JSON has %d %q fields, want 1", count, field)
	}
	return out, nil
}

func TestCalibratedReplayCostsStayWithinMySQLTolerance(t *testing.T) {
	const maxCostErrorPct = 30.0
	caseIDs := []string{
		"GC-J1-01",
		"GC-J1-02",
		"GC-J2-01",
		"GC-J3-01",
		"GC-Q1-01",
		"GC-S2-01",
		"GC-S3-01",
		"GCX-CTE-01",
		"GCX-CTE-03",
		"GCX-JS-01",
		"GCX-JS-03",
		"GCX-JS-04",
		"GCX-O-02",
		"GCX-SG-01",
		"GCX-SG-02",
		"GCX-SG-03",
		"GCX-SG-04",
		"GCX-UNION-01",
		"GCX-WIN-01",
	}
	for _, caseID := range caseIDs {
		caseID := caseID
		t.Run(caseID, func(t *testing.T) {
			fixture, err := loadReplayFixture("../workloads/fixtures/mysql-8.0.45/" + caseID + ".json")
			if err != nil {
				t.Fatal(err)
			}
			report := replayOneFixture(context.Background(), fixture)
			if len(report.Errors) > 0 {
				t.Fatalf("%s: %v", report.CaseID, report.Errors)
			}

			comparisons := []struct {
				name    string
				project float64
				mysql   float64
			}{
				{name: "before", project: report.Result.InternalBaselineRaw.TotalCost, mysql: fixture.MySQLBefore.QueryCost},
				{name: "after", project: report.Result.InternalCandidateRaw.TotalCost, mysql: fixture.MySQLAfter.QueryCost},
			}
			for _, comparison := range comparisons {
				if drift := ratioError(comparison.project, comparison.mysql); drift > maxCostErrorPct {
					t.Errorf("%s cost drift %.2f%% exceeds %.2f%%: project=%.2f mysql=%.2f",
						comparison.name, drift, maxCostErrorPct, comparison.project, comparison.mysql)
				}
			}
		})
	}
}
