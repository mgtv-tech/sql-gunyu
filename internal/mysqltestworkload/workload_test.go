package mysqltestworkload

import (
	"strings"
	"testing"
)

func TestDecodeCanonicalManifest(t *testing.T) {
	manifest, err := Decode([]byte(`
version: 1
cases:
  - id: JOIN-01
    title: join lookup
    tags: [select, join, index]
    tables: [gc_users, gc_orders]
    sql: SELECT u.id FROM gc_users u JOIN gc_orders o ON o.user_id = u.id
    candidate_indexes:
      - table: gc_orders
        name: idx_orders_user_id
        columns: [user_id, status]
`))
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Version != FormatVersion || len(manifest.Cases) != 1 {
		t.Fatalf("manifest=%+v", manifest)
	}
	caseDef := manifest.Cases[0]
	if caseDef.Title != "join lookup" || len(caseDef.CandidateIndexes) != 1 {
		t.Fatalf("case=%+v", caseDef)
	}
	columns := caseDef.CandidateIndexes[0].Columns
	if len(columns) != 2 || columns[0] != "user_id" || columns[1] != "status" {
		t.Fatalf("candidate index column order changed: %v", columns)
	}
}

func TestDecodeRejectsIncompleteOrAmbiguousCanonicalCases(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{name: "version", yaml: "version: 2\ncases: []\n", want: "format version"},
		{name: "missing tags", yaml: `version: 1
cases:
  - id: S-01
    title: scan
    tables: [gc_users]
    sql: SELECT id FROM gc_users
    candidate_indexes: [{table: gc_users, name: idx_id, columns: [id]}]
`, want: "at least one tag"},
		{name: "candidate table", yaml: `version: 1
cases:
  - id: S-01
    title: scan
    tags: [select]
    tables: [gc_users]
    sql: SELECT id FROM gc_users
    candidate_indexes: [{table: gc_orders, name: idx_id, columns: [id]}]
`, want: "is not declared in tables"},
		{name: "duplicate id", yaml: `version: 1
cases:
  - &case
    id: S-01
    title: scan
    tags: [select]
    tables: [gc_users]
    sql: SELECT id FROM gc_users
    candidate_indexes: [{table: gc_users, name: idx_id, columns: [id]}]
  - *case
`, want: "duplicate case id"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := Decode([]byte(test.yaml))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error=%v, want containing %q", err, test.want)
			}
		})
	}
}

func TestRepositoryCanonicalWorkload(t *testing.T) {
	manifest, err := Load("../../tests/mysql/workloads/canonical.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Cases) != 51 {
		t.Fatalf("canonical workload cases=%d, want 51", len(manifest.Cases))
	}
	wantTags := map[string]bool{
		"aggregation": false, "cte": false, "join": false,
		"dml": false, "generated-column": false, "json": false,
		"index-merge": false, "keyset-pagination": false,
		"non-sargable": false, "nullable": false, "partition": false,
		"recursive-cte": false, "row-constructor": false,
		"self-join": false, "set-operation": false, "subquery": false,
		"window": false,
	}
	requiredCases := map[string][]string{
		"GCX-IM-01":    {"index-merge"},
		"GCX-IM-02":    {"index-merge"},
		"GCX-PAGE-01":  {"keyset-pagination"},
		"GCX-RJ-01":    {"join", "outer-join"},
		"GCX-SELF-01":  {"join", "self-join"},
		"GCX-DIST-01":  {"distinct", "ordering"},
		"GCX-DML-01":   {"dml", "update"},
		"GCX-DML-02":   {"delete", "dml"},
		"GCX-NULL-01":  {"nullable", "subquery"},
		"GCX-PRED-01":  {"non-sargable"},
		"GCX-PRED-02":  {"sargable"},
		"GCX-RANGE-01": {"row-constructor"},
		"GCX-RCTE-01":  {"recursive-cte"},
		"GCX-JSON-01":  {"generated-column", "json"},
		"GCX-PART-01":  {"partition"},
	}
	for _, caseDef := range manifest.Cases {
		for _, tag := range caseDef.Tags {
			if _, tracked := wantTags[tag]; tracked {
				wantTags[tag] = true
			}
		}
		wantCaseTags, required := requiredCases[caseDef.ID]
		if !required {
			continue
		}
		for _, wantTag := range wantCaseTags {
			found := false
			for _, tag := range caseDef.Tags {
				if tag == wantTag {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("canonical workload case %s has no %s tag", caseDef.ID, wantTag)
			}
		}
		delete(requiredCases, caseDef.ID)
	}
	for tag, found := range wantTags {
		if !found {
			t.Errorf("canonical workload has no %s case", tag)
		}
	}
	for id := range requiredCases {
		t.Errorf("canonical workload has no %s case", id)
	}
}
