package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gunyuoptimizer "github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
)

func TestCandidateIndexFingerprintIsOrderIndependent(t *testing.T) {
	left := []benchIndex{
		{Table: "GC_ORDERS", Name: "IDX_B", Columns: []string{"Status", "Created_At"}},
		{Table: "gc_users", Name: "idx_a", Columns: []string{"City"}},
	}
	right := []benchIndex{left[1], left[0]}
	if got, want := candidateIndexFingerprint(left), candidateIndexFingerprint(right); got != want {
		t.Fatalf("fingerprint changed with index order: %s != %s", got, want)
	}
	if candidateIndexFingerprint(left) == candidateIndexFingerprint(left[:1]) {
		t.Fatal("fingerprint did not change when an index was removed")
	}
	renamed := append([]benchIndex(nil), left...)
	renamed[0].Name = "another_name"
	if candidateIndexFingerprint(left) != candidateIndexFingerprint(renamed) {
		t.Fatal("physical-design fingerprint changed when only the index name changed")
	}
	unique := append([]benchIndex(nil), left...)
	unique[0].Unique = true
	if candidateIndexFingerprint(left) == candidateIndexFingerprint(unique) {
		t.Fatal("physical-design fingerprint ignored unique index semantics")
	}
}

func TestCaseTablesUsesCanonicalDeclarations(t *testing.T) {
	caseDef := benchCase{
		Tables: []string{"accounts", "events"}, SQL: "SELECT a.id FROM accounts a JOIN events e ON e.account_id = a.id",
		CandidateIndexes: []benchIndex{{Table: "events", Name: "idx_events_account", Columns: []string{"account_id"}}},
	}
	if got, want := caseTables(caseDef), []string{"accounts", "events"}; !equalStrings(got, want) {
		t.Fatalf("case tables=%v, want canonical declarations %v", got, want)
	}
}

func TestAnalysisCandidateFingerprintUsesStructuredPureIndexSuggestions(t *testing.T) {
	result := &gunyuoptimizer.OptimizeResult{Issues: []*gunyuoptimizer.Issue{{
		Suggestions: []*gunyuoptimizer.Suggestion{
			{Table: "gc_users", IndexColumns: []string{"city"}, Actions: []*gunyuoptimizer.SugAction{{Type: gunyuoptimizer.SugCreateIndex}}},
			{Table: "gc_orders", IndexColumns: []string{"user_id"}, Actions: []*gunyuoptimizer.SugAction{{Type: gunyuoptimizer.SugCoveringIndex}}},
			{Table: "gc_logs", IndexColumns: []string{"level"}, Actions: []*gunyuoptimizer.SugAction{{Type: gunyuoptimizer.SugRewriteSQL}}},
		},
	}}}
	want := candidateIndexFingerprint([]benchIndex{
		{Table: "gc_users", Columns: []string{"city"}},
		{Table: "gc_orders", Columns: []string{"user_id"}},
	})
	if got := analysisCandidateFingerprint(result); got != want {
		t.Fatalf("Analyze candidate fingerprint=%s, want %s", got, want)
	}
}

func TestCanonicalWorkloadLoads(t *testing.T) {
	cases, err := loadCases(canonicalWorkloadFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 51 {
		t.Fatalf("canonical workload case count=%d, want 51", len(cases))
	}
	if cases[0].ID != "GC-S1-01" || cases[len(cases)-1].ID != "GCX-PART-01" {
		t.Fatalf("unexpected canonical workload boundaries: first=%s last=%s", cases[0].ID, cases[len(cases)-1].ID)
	}
	assertUniqueCaseIDs(t, cases)
}

func TestCanonicalWorkloadOptimizesOfflineDeterministically(t *testing.T) {
	cases, err := loadCases(canonicalWorkloadFile)
	if err != nil {
		t.Fatal(err)
	}
	infos := offlineP0TableInfos()
	for _, caseDef := range cases {
		caseDef := caseDef
		t.Run(caseDef.ID, func(t *testing.T) {
			tables, candidates, err := captureReplayInputs(caseDef, relationTableInfosFromBare(infos))
			if err != nil {
				t.Fatal(err)
			}
			fixture := replayFixture{Version: replayFixtureVersion, Case: caseDef, Tables: tables, Candidates: candidates}
			before, after, err := optimizeReplayPlans(context.Background(), fixture)
			if err != nil {
				t.Fatal(err)
			}
			if before.OutputRows != after.OutputRows {
				t.Fatalf("logical output rows changed: before=%d after=%d", before.OutputRows, after.OutputRows)
			}
			beforeAgain, afterAgain, err := optimizeReplayPlans(context.Background(), fixture)
			if err != nil {
				t.Fatal(err)
			}
			if before.PlanDigest != beforeAgain.PlanDigest || after.PlanDigest != afterAgain.PlanDigest ||
				before.TotalCost != beforeAgain.TotalCost || after.TotalCost != afterAgain.TotalCost {
				t.Fatalf("offline optimization is not deterministic: before=%s/%v vs %s/%v after=%s/%v vs %s/%v",
					before.PlanDigest, before.TotalCost, beforeAgain.PlanDigest, beforeAgain.TotalCost,
					after.PlanDigest, after.TotalCost, afterAgain.PlanDigest, afterAgain.TotalCost)
			}
		})
	}
}

func TestPrepareLocalFixtureIncludesSecondBatchEventTable(t *testing.T) {
	joined := strings.Join(prepareLocalFixtureStatements("target_schema", "source_schema"), "\n")
	for _, want := range []string{
		"DROP TABLE IF EXISTS `target_schema`.gc_events",
		"CREATE TABLE `target_schema`.gc_events",
		"user_id bigint NULL",
		"attributes json NOT NULL",
		"priority varchar(16) GENERATED ALWAYS AS",
		"PARTITION BY RANGE COLUMNS(created_at)",
		"INSERT INTO `target_schema`.gc_events",
		"FROM `source_schema`.orders",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("fixture preparation has no %q statement fragment", want)
		}
	}
}

func TestOfflineP0TableInfosIncludeSecondBatchEventSemantics(t *testing.T) {
	info := offlineP0TableInfos()["gc_events"]
	if info == nil || info.Meta == nil || info.Stats == nil {
		t.Fatal("offline gc_events metadata or statistics are missing")
	}
	if len(info.Meta.Partitions) != 5 {
		t.Fatalf("gc_events partitions=%d, want 5", len(info.Meta.Partitions))
	}
	userID := info.Meta.GetColumn("user_id")
	if userID == nil || !userID.IsNullable {
		t.Fatalf("gc_events.user_id=%+v, want nullable metadata", userID)
	}
	attributes := info.Meta.GetColumn("attributes")
	if attributes == nil || attributes.DataType != "json" {
		t.Fatalf("gc_events.attributes=%+v, want JSON metadata", attributes)
	}
	priority := info.Meta.GetColumn("priority")
	if priority == nil || priority.GenerationExpression == "" {
		t.Fatalf("gc_events.priority=%+v, want generated-column metadata", priority)
	}
}

func TestLoadCasesRejectsIndexSyntaxTheModelCannotReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cases.yaml")
	data := []byte("version: 1\ncases:\n  - id: bad\n    title: bad\n    tags: [select]\n    tables: [users]\n    sql: SELECT id FROM users\n    candidate_indexes:\n      - table: users\n        name: idx_bad\n        columns: ['name(10)']\n")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCases(path); err == nil || !strings.Contains(err.Error(), "unsupported prefix length or direction") {
		t.Fatalf("loadCases error=%v", err)
	}
}
