package postgresql_test

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	workloads "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestworkload"
	"github.com/mgtv-tech/sql-gunyu/internal/testdbversion"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

const nativeFixtureVersion = "17.10"

// This projection reads only the native plan evidence in the archived capture.
type nativePlanFixture struct {
	FormatVersion     int    `json:"format_version"`
	PostgreSQLVersion string `json:"postgresql_version"`
	Profile           string `json:"profile"`
	Cases             []struct {
		ID         string              `json:"id"`
		BeforePlan *pgexplain.PlanNode `json:"before_plan"`
		Candidates []struct {
			Name              string              `json:"name"`
			CreatedIndexNames []string            `json:"created_index_names"`
			AfterPlan         *pgexplain.PlanNode `json:"after_plan"`
		} `json:"candidates"`
	} `json:"cases"`
}

func TestCanonicalPG17NativePlanFixture(t *testing.T) {
	path := filepath.Join("workloads", "fixtures", "postgresql-"+nativeFixtureVersion, "canonical_pg17_physical_replay.input.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fixture nativePlanFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.FormatVersion != 3 || fixture.Profile != "postgresql/17/v1" {
		t.Fatalf("unexpected native fixture identity: format=%d profile=%q", fixture.FormatVersion, fixture.Profile)
	}
	if err := checkNativeFixtureVersion(fixture.PostgreSQLVersion); err != nil {
		t.Fatal(err)
	}

	source, err := os.Open(filepath.Join("workloads", "canonical.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	manifest, err := workloads.Load(source)
	if err != nil {
		t.Fatal(err)
	}
	expected := make(map[string]workloads.CaseDefinition, len(manifest.Cases))
	for _, definition := range manifest.Cases {
		expected[definition.ID] = definition
	}
	if len(fixture.Cases) != 112 || len(fixture.Cases) != len(expected) {
		t.Fatalf("native baseline inventory: captured=%d declared=%d want=112", len(fixture.Cases), len(expected))
	}
	candidates := 0
	for _, captured := range fixture.Cases {
		caseDefinition, ok := expected[captured.ID]
		if !ok {
			t.Fatalf("unexpected or duplicate captured case %q", captured.ID)
		}
		delete(expected, captured.ID)
		t.Run(captured.ID, func(t *testing.T) {
			checkNativeFixturePlan(t, captured.BeforePlan)
			if root := caseDefinition.Expected.NativeBaselineRoot; root != "" && captured.BeforePlan.NodeType != root {
				t.Fatalf("native baseline root=%q want=%q", captured.BeforePlan.NodeType, root)
			}
			if len(captured.Candidates) != len(caseDefinition.CandidateIndexes) {
				t.Fatalf("captured candidates=%d want=%d", len(captured.Candidates), len(caseDefinition.CandidateIndexes))
			}
			for i, candidate := range captured.Candidates {
				if candidate.Name != caseDefinition.CandidateIndexes[i].Name || !slices.Contains(candidate.CreatedIndexNames, candidate.Name) {
					t.Fatalf("captured candidate %q disagrees with manifest: %#v", candidate.Name, caseDefinition.CandidateIndexes[i])
				}
				checkNativeFixturePlan(t, candidate.AfterPlan)
				wantUsed := []string(nil)
				if caseDefinition.Expected.NativeCandidateIndexRequired {
					wantUsed = []string{candidate.Name}
				}
				// Partitioned indexes can be selected only through the captured child indexes.
				switch captured.ID {
				case "PG-PART-01":
					wantUsed = []string{"pg_partitioned_orders_2026_created_at_id_idx"}
				case "PG-PART-03":
					wantUsed = []string{"pg_partitioned_orders_2026_created_at_id_idx", "pg_partitioned_orders_default_created_at_id_idx"}
				}
				if (len(wantUsed) > 0) != caseDefinition.Expected.NativeCandidateIndexRequired {
					t.Fatalf("required adoption disagrees with expected index names: %v", wantUsed)
				}
				if got := fixtureUsedIndexes(captured.BeforePlan, candidate.CreatedIndexNames); len(got) != 0 {
					t.Fatalf("candidate %q is already present in baseline: %v", candidate.Name, got)
				}
				if got := fixtureUsedIndexes(candidate.AfterPlan, candidate.CreatedIndexNames); !slices.Equal(got, wantUsed) {
					t.Fatalf("candidate %q used indexes = %v, want %v (%s)", candidate.Name, got, wantUsed, caseDefinition.Expected.NativeCandidateUnusedReason)
				}
				before, after := captured.BeforePlan, candidate.AfterPlan
				if len(wantUsed) == 0 && (after.TotalCost != before.TotalCost || after.PlanRows != before.PlanRows || after.NodeType != before.NodeType) {
					t.Fatalf("unused candidate %q changed baseline root, cost or rows", candidate.Name)
				}
				if len(wantUsed) > 0 && after.TotalCost >= before.TotalCost {
					t.Fatalf("adopted candidate %q: cost %.2f did not improve on baseline %.2f", candidate.Name, after.TotalCost, before.TotalCost)
				}
				if captured.ID == "PG-A1-02" && (before.NodeType != "Sort" || after.NodeType != "Sort") {
					t.Fatalf("aggregate case lost its captured explicit sort: %s -> %s", before.NodeType, after.NodeType)
				}
				if captured.ID == "PG-S2-02" && (before.PlanRows != 2 || after.PlanRows != 1) {
					t.Fatalf("range case lost its independent row estimates: %d -> %d", before.PlanRows, after.PlanRows)
				}
			}
		})
		candidates += len(captured.Candidates)
	}
	if candidates != 53 || len(expected) != 0 {
		t.Fatalf("native fixture inventory: captured candidates=%d missing cases=%d", candidates, len(expected))
	}
}

func TestCanonicalPG17NativeFixtureRejectsDifferentVersion(t *testing.T) {
	for _, version := range []string{"16.10", "17.9", "17.11", "17"} {
		if err := checkNativeFixtureVersion(version); err == nil {
			t.Errorf("accepted native fixture version %q", version)
		}
	}
}

func checkNativeFixtureVersion(version string) error {
	ok, err := (testdbversion.Constraint{Exact: nativeFixtureVersion}).Match(testdbversion.PostgreSQL, version)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("PostgreSQL native fixture version=%q, want %s", version, nativeFixtureVersion)
	}
	return nil
}

func checkNativeFixturePlan(t *testing.T, node *pgexplain.PlanNode) {
	t.Helper()
	if node == nil || strings.TrimSpace(node.NodeType) == "" || node.StartupCost < 0 || node.TotalCost < node.StartupCost || math.IsNaN(node.TotalCost) || math.IsInf(node.TotalCost, 0) || math.IsNaN(node.StartupCost) || math.IsInf(node.StartupCost, 0) || node.PlanRows < 0 {
		t.Fatalf("invalid captured native plan node: %+v", node)
	}
	for _, child := range node.Children {
		checkNativeFixturePlan(t, child)
	}
}

func fixtureUsedIndexes(root *pgexplain.PlanNode, created []string) []string {
	var names []string
	var visit func(*pgexplain.PlanNode)
	visit = func(node *pgexplain.PlanNode) {
		if slices.Contains(created, node.IndexName) {
			names = append(names, node.IndexName)
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(root)
	slices.Sort(names)
	return slices.Compact(names)
}
