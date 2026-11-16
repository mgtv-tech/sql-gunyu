package postgresqltestworkload

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Check every source and every claimed evidence link. Open gaps are counted
// separately from covered cases and exclusions.
func TestSourceCoverageInventory(t *testing.T) {
	root := filepath.Join("..", "..")
	want := make(map[string]bool)
	add := func(kind, file, id string) { want[kind+":"+file+":"+id] = true }
	files, err := filepath.Glob(filepath.Join(root, "tests/mysql/testdata/scenarios/*/*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("scenario inventory: %v (%d files)", err, len(files))
	}
	for _, path := range files {
		var group struct{ Cases []struct{ ID string } }
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &group); err != nil {
			t.Fatal(err)
		}
		file, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range group.Cases {
			add("scenario", filepath.ToSlash(file), item.ID)
		}
	}
	const canonical = "tests/mysql/workloads/canonical.yaml"
	data, err := os.ReadFile(filepath.Join(root, canonical))
	if err != nil {
		t.Fatal(err)
	}
	var workload struct{ Cases []struct{ ID string } }
	if err := yaml.Unmarshal(data, &workload); err != nil {
		t.Fatal(err)
	}
	for _, item := range workload.Cases {
		add("canonical", canonical, item.ID)
	}
	for _, dir := range []string{"pkg/mysql", "tests/mysql"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			for name := range migrationTestFunctions(t, path) {
				add("go_test", filepath.ToSlash(file), name)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	ledgerFiles, err := filepath.Glob(filepath.Join(root, "tests/postgresql/source_coverage/*.json"))
	if err != nil || len(ledgerFiles) == 0 {
		t.Fatalf("migration ledger: %v (%d files)", err, len(ledgerFiles))
	}
	seen := make(map[string]bool)
	counts := make(map[string]int)
	evidence := make(map[string]map[string]bool)
	for _, path := range ledgerFiles {
		var entries []migrationEntry
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &entries); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		for _, item := range entries {
			key := item.SourceKind + ":" + item.SourceFile + ":" + item.SourceID
			if !want[key] {
				t.Errorf("unknown source: %s", key)
			}
			if seen[key] {
				t.Errorf("duplicate source: %s", key)
			}
			seen[key] = true
			counts[item.SourceKind+"/"+item.Classification]++
			for _, err := range validateMigrationEntry(item, func(path string) (map[string]bool, error) {
				if evidence[path] == nil {
					functions, err := readMigrationTestFunctions(filepath.Join(root, path))
					if err != nil {
						return nil, err
					}
					evidence[path] = functions
				}
				return evidence[path], nil
			}) {
				t.Errorf("%s: %v", key, err)
			}
		}
	}
	var missing []string
	for key := range want {
		if !seen[key] {
			missing = append(missing, key)
		}
	}
	sort.Strings(missing)
	for _, key := range missing {
		t.Errorf("unhandled MySQL source: %s", key)
	}
	var summary []string
	for key, n := range counts {
		summary = append(summary, fmt.Sprintf("%s=%d", key, n))
	}
	sort.Strings(summary)
	t.Logf("source=%d handled=%d missing=%d; %s", len(want), len(seen), len(missing), strings.Join(summary, ", "))
}

type migrationEvidence struct {
	File      string `json:"file"`
	Test      string `json:"test"`
	Assertion string `json:"assertion"`
}
type migrationEntry struct {
	SourceKind     string              `json:"source_kind"`
	SourceFile     string              `json:"source_file"`
	SourceID       string              `json:"source_id"`
	Classification string              `json:"classification"`
	ScopeBoundary  string              `json:"scope_boundary,omitempty"`
	Reason         string              `json:"reason"`
	PGTests        []migrationEvidence `json:"pg_tests"`
}

func validateMigrationEntry(item migrationEntry, evidence func(string) (map[string]bool, error)) []error {
	var failures []error
	fail := func(format string, args ...any) { failures = append(failures, fmt.Errorf(format, args...)) }
	switch item.Classification {
	case "existing_pg", "ported":
		if len(item.PGTests) == 0 {
			fail("missing PG evidence")
		}
	case "mysql_only", "capability_gap":
	case "out_of_scope":
		switch item.ScopeBoundary {
		case "internal_cost_model", "optimization_cache", "workload_design":
		default:
			fail("missing or unknown PostgreSQL scope boundary %q", item.ScopeBoundary)
		}
	default:
		fail("unhandled classification %q", item.Classification)
	}
	if item.Classification != "out_of_scope" && item.ScopeBoundary != "" {
		fail("scope boundary is only valid on out-of-scope entries")
	}
	if strings.TrimSpace(item.Reason) == "" {
		fail("missing reviewed rationale")
	}
	for _, ref := range item.PGTests {
		if filepath.IsAbs(ref.File) || strings.Contains(ref.File, "..") || !strings.HasSuffix(ref.File, "_test.go") {
			fail("invalid evidence path %q", ref.File)
			continue
		}
		if !strings.Contains(ref.File, "postgresql") && !strings.HasPrefix(ref.File, "pkg/analysis/") && !strings.HasPrefix(ref.File, "internal/cache/") && !strings.HasPrefix(ref.File, "internal/analysisreport/") {
			fail("evidence is not PG or a shared contract: %s", ref.File)
		}
		functions, err := evidence(ref.File)
		if err != nil {
			fail("read evidence: %v", err)
			continue
		}
		name := strings.Split(ref.Test, "/")[0]
		if !functions[name] {
			fail("missing test %s:%s", ref.File, name)
		}
		if strings.TrimSpace(ref.Assertion) == "" {
			fail("missing semantic assertion description")
		}
	}
	return failures
}

func migrationTestFunctions(t *testing.T, path string) map[string]bool {
	t.Helper()
	result, err := readMigrationTestFunctions(path)
	if err != nil {
		t.Fatal(err)
	}
	return result
}
func readMigrationTestFunctions(path string) (map[string]bool, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return nil, err
	}
	result := make(map[string]bool)
	for _, declaration := range file.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || fn.Name.Name == "TestMain" {
			continue
		}
		if result[fn.Name.Name] {
			return nil, fmt.Errorf("duplicate test declaration %s:%s", path, fn.Name.Name)
		}
		if len(fn.Type.Params.List) != 1 {
			return nil, fmt.Errorf("invalid test signature %s:%s", path, fn.Name.Name)
		}
		pointer, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
		if !ok {
			return nil, fmt.Errorf("invalid test argument %s:%s", path, fn.Name.Name)
		}
		selector, ok := pointer.X.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "T" {
			return nil, fmt.Errorf("test declaration is not testing.T: %s:%s", path, fn.Name.Name)
		}
		result[fn.Name.Name] = true
	}
	return result, nil
}

func TestSourceCoverageRejectsInvalidEvidence(t *testing.T) {
	valid := migrationEntry{SourceKind: "go_test", SourceFile: "pkg/mysql/example_test.go", SourceID: "TestSource", Classification: "ported", Reason: "exact semantic contract", PGTests: []migrationEvidence{{File: "pkg/postgresql/example_test.go", Test: "TestEquivalent/subcase", Assertion: "preserves NULL and duplicates"}}}
	evidence := func(path string) (map[string]bool, error) {
		if path != "pkg/postgresql/example_test.go" {
			return nil, os.ErrNotExist
		}
		return map[string]bool{"TestEquivalent": true}, nil
	}
	if errs := validateMigrationEntry(valid, evidence); len(errs) != 0 {
		t.Fatal(errs)
	}
	for _, scoped := range []migrationEntry{
		{Classification: "capability_gap", Reason: "No native candidate adoption evidence yet"},
		{Classification: "out_of_scope", ScopeBoundary: "internal_cost_model", Reason: "Source verifies an internal join enumerator"},
	} {
		if errs := validateMigrationEntry(scoped, evidence); len(errs) != 0 {
			t.Fatal(errs)
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*migrationEntry)
	}{
		{"pending", func(e *migrationEntry) { e.Classification = "pending" }},
		{"unexplained_gap", func(e *migrationEntry) { e.Classification = "capability_gap"; e.Reason = "" }},
		{"missing_scope_boundary", func(e *migrationEntry) { e.Classification = "out_of_scope" }},
		{"unknown_scope_boundary", func(e *migrationEntry) { e.Classification = "out_of_scope"; e.ScopeBoundary = "other" }},
		{"inconsistent_scope_boundary", func(e *migrationEntry) { e.ScopeBoundary = "internal_cost_model" }},
		{"unknown_disposition", func(e *migrationEntry) { e.Classification = "pass" }},
		{"empty_rationale", func(e *migrationEntry) { e.Reason = "" }},
		{"missing_evidence", func(e *migrationEntry) { e.PGTests = nil }},
		{"non_pg_evidence", func(e *migrationEntry) { e.PGTests[0].File = "pkg/mysql/example_test.go" }},
		{"escaping_path", func(e *migrationEntry) { e.PGTests[0].File = "../pkg/postgresql/example_test.go" }},
		{"missing_file", func(e *migrationEntry) { e.PGTests[0].File = "pkg/postgresql/absent_test.go" }},
		{"missing_test", func(e *migrationEntry) { e.PGTests[0].Test = "TestMissing" }},
		{"benchmark_as_test", func(e *migrationEntry) { e.PGTests[0].Test = "BenchmarkEquivalent" }},
		{"missing_assertion", func(e *migrationEntry) { e.PGTests[0].Assertion = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := valid
			item.PGTests = append([]migrationEvidence(nil), valid.PGTests...)
			tc.mutate(&item)
			if len(validateMigrationEntry(item, evidence)) == 0 {
				t.Fatal("invalid evidence accepted")
			}
		})
	}
	for _, tc := range []struct {
		name, source string
		bad          bool
	}{
		{"invalid_go", "package p; func Test", true},
		{"duplicate_declaration", "package p; import \"testing\"; func TestOne(t *testing.T){};func TestOne(t *testing.T){}", true},
		{"wrong_signature", "package p; import \"testing\"; func TestOne(b *testing.B){}", true},
		{"benchmark_not_inventory", "package p; import \"testing\"; func BenchmarkOne(b *testing.B){}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "evidence_test.go")
			if err := os.WriteFile(path, []byte(tc.source), 0600); err != nil {
				t.Fatal(err)
			}
			names, err := readMigrationTestFunctions(path)
			if (err != nil) != tc.bad {
				t.Fatalf("error=%v want bad=%t", err, tc.bad)
			}
			if !tc.bad && len(names) != 0 {
				t.Fatalf("unexpected tests: %v", names)
			}
		})
	}
}
