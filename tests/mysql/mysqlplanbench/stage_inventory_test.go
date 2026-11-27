package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/tests/mysql/testkit"
)

type stageTestEntry struct {
	ID             string `json:"id"`
	Source         string `json:"source"`
	Test           string `json:"test"`
	PreviousSource string `json:"previous_source"`
	PreviousTest   string `json:"previous_test"`
	Disposition    string `json:"disposition"`
}

type stageDeclaration struct {
	Integration bool
	Benchmark   bool
}

func validateStageInventory(entries []stageTestEntry, declarations map[string]stageDeclaration) error {
	if len(entries) == 0 || len(entries) != len(declarations) {
		return fmt.Errorf("stage inventory has %d entries for %d declarations", len(entries), len(declarations))
	}
	ids, sources, previous := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, entry := range entries {
		key := entry.Source + "#" + entry.Test
		old := entry.PreviousSource + "#" + entry.PreviousTest
		if entry.ID == "" || entry.PreviousSource == "" || entry.PreviousTest == "" || ids[entry.ID] || sources[key] || previous[old] {
			return fmt.Errorf("empty or duplicate stage identity: %s", entry.ID)
		}
		declaration, ok := declarations[key]
		if !ok {
			return fmt.Errorf("stage test is missing: %s", key)
		}
		wantIntegration, wantBenchmark := false, false
		switch entry.Disposition {
		case "root_cause_unit", "offline_contract":
		case "benchmark":
			wantBenchmark = true
		case "live_only", "private_replay":
			wantIntegration = true
		default:
			return fmt.Errorf("unknown stage disposition: %s", entry.Disposition)
		}
		if declaration.Integration != wantIntegration || declaration.Benchmark != wantBenchmark {
			return fmt.Errorf("execution boundary changed for %s", key)
		}
		ids[entry.ID], sources[key], previous[old] = true, true, true
	}
	return nil
}

// This independent source list prevents deleting both a test file and its
// inventory rows from silently reducing the maintained regression surface.
var maintainedRegressionSources = []string{
	"pkg/mysql/cost/access_cache_regression_test.go",
	"pkg/mysql/cost/access_evidence_bench_test.go",
	"pkg/mysql/cost/composite_access_regression_test.go",
	"pkg/mysql/cost/covering_access_regression_test.go",
	"pkg/mysql/cost/join_access_alternatives_test.go",
	"pkg/mysql/cost/join_predicate_regression_test.go",
	"pkg/mysql/cost/whole_query_work_bench_test.go",
	"pkg/mysql/cost/whole_query_work_test.go",
	"pkg/mysql/cost/work_access_test.go",
	"pkg/mysql/explain/predicate_pushdown_regression_test.go",
	"pkg/mysql/optimizer/candidate_combination_search_bench_test.go",
	"pkg/mysql/optimizer/candidate_combinations_test.go",
	"pkg/mysql/optimizer/candidate_generation_bench_test.go",
	"pkg/mysql/optimizer/candidate_rejection_bench_test.go",
	"pkg/mysql/optimizer/candidate_rejection_test.go",
	"pkg/mysql/optimizer/candidate_scenarios_public_test.go",
	"pkg/mysql/optimizer/global_search_bench_test.go",
	"pkg/mysql/optimizer/global_search_decisions_test.go",
	"pkg/mysql/optimizer/union_design_regression_test.go",
	"pkg/mysql/optimizer/whole_query_work_test.go",
	"tests/mysql/mysqlplanbench/qualification_contract_test.go",
	"tests/mysql/mysqlplanbench/qualification_fixture_test.go",
	"tests/mysql/mysqlplanbench/qualification_followup_integration_test.go",
	"tests/mysql/mysqlplanbench/qualification_integration_test.go",
	"tests/mysql/mysqlplanbench/qualification_measure_test.go",
	"tests/mysql/mysqlplanbench/qualification_plan_test.go",
	"tests/mysql/mysqlplanbench/qualification_public_test.go",
}

func readMaintainedDeclarations(root string, sources []string) (map[string]stageDeclaration, error) {
	if len(sources) == 0 {
		return nil, fmt.Errorf("empty maintained source list")
	}
	declarations := map[string]stageDeclaration{}
	seen := map[string]bool{}
	for _, source := range sources {
		if seen[source] {
			return nil, fmt.Errorf("duplicate maintained source: %s", source)
		}
		seen[source] = true
		path := filepath.Join(root, filepath.FromSlash(source))
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read maintained source %s: %w", source, err)
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, data, 0)
		if err != nil {
			return nil, fmt.Errorf("parse maintained source %s: %w", source, err)
		}
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || (!strings.HasPrefix(fn.Name.Name, "Test") && !strings.HasPrefix(fn.Name.Name, "Benchmark")) {
				continue
			}
			key := source + "#" + fn.Name.Name
			if _, exists := declarations[key]; exists {
				return nil, fmt.Errorf("duplicate maintained declaration: %s", key)
			}
			declarations[key] = stageDeclaration{
				Integration: strings.HasPrefix(string(data), "//go:build mysql_integration\n"),
				Benchmark:   strings.HasPrefix(fn.Name.Name, "Benchmark"),
			}
		}
	}
	return declarations, nil
}

func TestStageInventoryMatchesMaintainedTests(t *testing.T) {
	data, err := os.ReadFile("testdata/stage-test-inventory.json")
	if err != nil {
		t.Fatal(err)
	}
	var entries []stageTestEntry
	if err := testkit.Decode(data, &entries); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join("..", "..", "..")
	for _, directory := range []string{"pkg/mysql/cost", "pkg/mysql/optimizer", "pkg/mysql/explain", "tests/mysql/mysqlplanbench"} {
		paths, err := filepath.Glob(filepath.Join(root, directory, "phase*_test.go"))
		if err != nil {
			t.Fatal(err)
		}
		if len(paths) != 0 {
			t.Fatalf("stage-named tests must have permanent behavior names: %v", paths)
		}
	}
	declarations, err := readMaintainedDeclarations(root, maintainedRegressionSources)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateStageInventory(entries, declarations); err != nil {
		t.Fatal(err)
	}
}

func TestStageInventoryRejectsSourceDrift(t *testing.T) {
	root := t.TempDir()
	for name, source := range map[string]string{
		"unit_test.go":      "package fixture\nfunc TestUnit(t *testing.T) {}\n",
		"live_test.go":      "//go:build mysql_integration\n\npackage fixture\nfunc TestLive(t *testing.T) {}\n",
		"bench_test.go":     "package fixture\nfunc BenchmarkWork(b *testing.B) {}\n",
		"invalid_test.go":   "package fixture\nfunc broken",
		"duplicate_test.go": "package fixture\nfunc TestUnit(t *testing.T) {}\nfunc TestUnit(t *testing.T) {}\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		sources []string
	}{
		{"empty", nil},
		{"missing", []string{"missing_test.go"}},
		{"duplicate_source", []string{"unit_test.go", "unit_test.go"}},
		{"invalid_source", []string{"invalid_test.go"}},
		{"duplicate_declaration", []string{"duplicate_test.go"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := readMaintainedDeclarations(root, tc.sources); err == nil {
				t.Fatal("source drift was accepted")
			}
		})
	}
	declarations, err := readMaintainedDeclarations(root, []string{"unit_test.go", "live_test.go", "bench_test.go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(declarations) != 3 || declarations["unit_test.go#TestUnit"] != (stageDeclaration{}) ||
		declarations["live_test.go#TestLive"] != (stageDeclaration{Integration: true}) ||
		declarations["bench_test.go#BenchmarkWork"] != (stageDeclaration{Benchmark: true}) {
		t.Fatalf("execution boundaries changed: %+v", declarations)
	}
}

func TestStageInventoryRejectsCoverageAndBoundaryDrift(t *testing.T) {
	for _, mutation := range []string{"none", "empty", "missing", "duplicate_id", "duplicate_previous", "unknown", "live_as_offline", "benchmark_as_test", "extra_test"} {
		t.Run(mutation, func(t *testing.T) {
			entries := []stageTestEntry{
				{"cost.unit", "unit_test.go", "TestUnit", "unit_test.go", "TestUnit", "root_cause_unit"},
				{"cost.live", "live_test.go", "TestLive", "live_test.go", "TestLive", "live_only"},
			}
			declarations := map[string]stageDeclaration{"unit_test.go#TestUnit": {}, "live_test.go#TestLive": {Integration: true}}
			switch mutation {
			case "empty":
				entries = nil
			case "missing":
				entries[0].Test = "TestMissing"
			case "duplicate_id":
				entries[1].ID = entries[0].ID
			case "duplicate_previous":
				entries[1].PreviousSource, entries[1].PreviousTest = entries[0].PreviousSource, entries[0].PreviousTest
			case "unknown":
				entries[0].Disposition = "deleted"
			case "live_as_offline":
				entries[1].Disposition = "offline_contract"
			case "benchmark_as_test":
				declarations["unit_test.go#TestUnit"] = stageDeclaration{Benchmark: true}
			case "extra_test":
				declarations["extra_test.go#TestExtra"] = stageDeclaration{}
			}
			if err := validateStageInventory(entries, declarations); (err != nil) != (mutation != "none") {
				t.Fatalf("mutation=%s error=%v", mutation, err)
			}
		})
	}
}
