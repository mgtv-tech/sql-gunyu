package cost

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	workloads "git.imgo.tv/ft/sql-gunyu/internal/postgresqltestworkload"
)

const bulkLoadCaseSetEnv = "SQL_GUNYU_POSTGRES_BULK_CASE_SET"

var bulkLoadCompatibleCaseIDs = strings.Fields(`
PG-S1-02 PG-S2-01 PG-S2-02 PG-S3-01 PG-S5-01 PG-S6-01 PG-S7-03
PG-J1-01 PG-J1-02 PG-J3-01 PG-J3-02 PG-J3-03 PG-J4-01 PG-J4-02 PG-J4-03 PG-J5-01 PG-J6-01
PG-Q1-01 PG-Q2-01 PG-Q2-02 PG-Q3-02
PG-C1-01 PG-C1-02 PG-C1-03 PG-C2-01
PG-O1-01 PG-O1-02 PG-O1-03 PG-A1-01 PG-A1-02 PG-A1-03 PG-W1-01 PG-W1-02 PG-W1-03 PG-DIST-01
PG-PAR-01 PG-PAR-02 PG-PART-01 PG-PART-02 PG-PART-03
PG-DML-01 PG-DML-02 PG-DML-04 PG-DML-07 PG-LOCK-01
PG-X-04 PG-X-05
PG-SYNTAX-10 PG-SYNTAX-11 PG-SYNTAX-12 PG-SYNTAX-13 PG-SYNTAX-14 PG-SYNTAX-15
PG-SYNTAX-16 PG-SYNTAX-17 PG-SYNTAX-19 PG-SYNTAX-20 PG-SYNTAX-22 PG-SYNTAX-23
PG-SYNTAX-24 PG-SYNTAX-25 PG-SYNTAX-28 PG-SYNTAX-34 PG-SYNTAX-35 PG-SYNTAX-37
PG-SYNTAX-39 PG-SYNTAX-40 PG-SYNTAX-42 PG-SYNTAX-45
`)

func selectBulkLoadCases(manifest workloads.Manifest, caseSet string) ([]workloads.CaseDefinition, int, error) {
	switch strings.ToLower(strings.TrimSpace(caseSet)) {
	case "", "compatible":
		definitions, err := selectCanonicalCasesByID(manifest, bulkLoadCompatibleCaseIDs)
		return definitions, 37, err
	case "full":
		return append([]workloads.CaseDefinition(nil), manifest.Cases...), 53, nil
	default:
		return nil, 0, fmt.Errorf("%s must be compatible or full", bulkLoadCaseSetEnv)
	}
}

func selectCanonicalCasesByID(manifest workloads.Manifest, ids []string) ([]workloads.CaseDefinition, error) {
	wanted := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, duplicate := wanted[id]; duplicate {
			return nil, fmt.Errorf("duplicate selected canonical case ID %q", id)
		}
		wanted[id] = struct{}{}
	}
	selected := make([]workloads.CaseDefinition, 0, len(ids))
	for _, definition := range manifest.Cases {
		if _, ok := wanted[definition.ID]; ok {
			selected = append(selected, definition)
			delete(wanted, definition.ID)
		}
	}
	if len(wanted) > 0 {
		unknown := make([]string, 0, len(wanted))
		for id := range wanted {
			unknown = append(unknown, id)
		}
		sort.Strings(unknown)
		return nil, fmt.Errorf("selected canonical case IDs are absent from manifest: %s", strings.Join(unknown, ", "))
	}
	return selected, nil
}

func TestSelectCanonicalCasesByID(t *testing.T) {
	manifest := workloads.Manifest{Cases: []workloads.CaseDefinition{
		{ID: "PG-A"},
		{ID: "PG-B"},
		{ID: "PG-C"},
	}}

	t.Run("preserves manifest order", func(t *testing.T) {
		got, err := selectCanonicalCasesByID(manifest, []string{"PG-C", "PG-A"})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].ID != "PG-A" || got[1].ID != "PG-C" {
			t.Fatalf("selected cases=%#v", got)
		}
	})

	t.Run("rejects an unknown case", func(t *testing.T) {
		if _, err := selectCanonicalCasesByID(manifest, []string{"PG-A", "PG-X"}); err == nil {
			t.Fatal("expected unknown case error")
		}
	})

	t.Run("rejects duplicate IDs", func(t *testing.T) {
		if _, err := selectCanonicalCasesByID(manifest, []string{"PG-A", "PG-A"}); err == nil {
			t.Fatal("expected duplicate case error")
		}
	})

	t.Run("empty selection is explicit", func(t *testing.T) {
		got, err := selectCanonicalCasesByID(manifest, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 {
			t.Fatalf("selected cases=%#v", got)
		}
	})
}

func TestSelectBulkLoadCases(t *testing.T) {
	manifest := *loadCanonicalCostManifest(t)

	full, candidates, err := selectBulkLoadCases(manifest, "full")
	if err != nil {
		t.Fatal(err)
	}
	if len(full) != 112 || candidates != 53 {
		t.Fatalf("full selection cases=%d candidates=%d", len(full), candidates)
	}

	compatible, candidates, err := selectBulkLoadCases(manifest, "compatible")
	if err != nil {
		t.Fatal(err)
	}
	if len(compatible) != 69 || candidates != 37 {
		t.Fatalf("compatible selection cases=%d candidates=%d", len(compatible), candidates)
	}

	if _, _, err := selectBulkLoadCases(manifest, "unknown"); err == nil {
		t.Fatal("expected invalid bulk case-set error")
	}
}
