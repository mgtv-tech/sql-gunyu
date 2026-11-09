package internal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type referenceFixture struct {
	Repository   string `json:"repository"`
	Tag          string `json:"tag"`
	Commit       string `json:"commit"`
	PG16Evidence string `json:"pg16_evidence"`
	References   []struct {
		File      string   `json:"file"`
		Functions []string `json:"functions"`
	} `json:"references"`
}

func TestPG17ReferenceMappingIsPinnedAndDocumented(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "reference_mapping.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture referenceFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Tag != "REL_17_10" || fixture.Commit != "25c49f3a4a742ba283f5cc43cc7f1d361552e917" {
		t.Fatalf("unpinned PostgreSQL reference: %#v", fixture)
	}
	required := map[string]bool{
		"cost_seqscan": false, "cost_index": false, "cost_bitmap_heap_scan": false,
		"cost_sort": false, "cost_agg": false, "clauselist_selectivity": false,
		"eqsel": false, "scalarineqsel": false, "get_relation_info": false,
		"statext_clauselist_selectivity": false,
	}
	for _, reference := range fixture.References {
		for _, function := range reference.Functions {
			if _, ok := required[function]; ok {
				required[function] = true
			}
		}
	}
	for function, found := range required {
		if !found {
			t.Errorf("reference mapping omits %s", function)
		}
	}
	if _, err := os.Stat(filepath.Clean(filepath.Join("testdata", fixture.PG16Evidence))); err != nil {
		t.Fatalf("PG16 evidence is missing: %v", err)
	}
	doc, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "docs", "postgresql", "postgresql_cost_model.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, requiredText := range []string{fixture.Tag, fixture.Commit, "cost_seqscan", "NOT_EVALUABLE_STATS", "not execution time"} {
		if !strings.Contains(string(doc), requiredText) {
			t.Errorf("cost model documentation omits %q", requiredText)
		}
	}
}
