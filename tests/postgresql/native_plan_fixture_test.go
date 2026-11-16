package postgresql_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	workloads "git.imgo.tv/ft/sql-gunyu/internal/postgresqltestworkload"
	"git.imgo.tv/ft/sql-gunyu/internal/testdbversion"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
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
				if candidate.Name != caseDefinition.CandidateIndexes[i].Name || len(candidate.CreatedIndexNames) == 0 {
					t.Fatalf("captured candidate %q disagrees with manifest: %#v", candidate.Name, caseDefinition.CandidateIndexes[i])
				}
				checkNativeFixturePlan(t, candidate.AfterPlan)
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
	if node == nil || strings.TrimSpace(node.NodeType) == "" || node.StartupCost < 0 || node.TotalCost < node.StartupCost || node.PlanRows < 0 {
		t.Fatalf("invalid captured native plan node: %+v", node)
	}
	for _, child := range node.Children {
		checkNativeFixturePlan(t, child)
	}
}
