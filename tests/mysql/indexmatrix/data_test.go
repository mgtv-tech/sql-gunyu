package indexmatrix

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func TestIndexRecommendationMatrixData(t *testing.T) {
	cases := Cases()
	if err := Validate(cases); err != nil {
		t.Fatal(err)
	}
	groups, agent := map[int]bool{}, map[int]bool{}
	for _, s := range cases {
		groups[s.Group] = true
		if s.Agent {
			agent[s.Group] = true
		}
	}
	t.Logf("%d groups, %d distinct scenarios, %d paired Agent groups", len(groups), len(cases), len(agent))
	prefix := os.Getenv("INDEX_CASE")
	review := reviewCases()
	if prefix != "" && !slices.ContainsFunc(append(cases, review...), func(s Scenario) bool { return strings.HasPrefix(s.ID, prefix) }) {
		t.Fatalf("INDEX_CASE=%q matched no index-matrix scenarios", prefix)
	}
	validateReview(t, prefix, false)
	t.Logf("%d new review groups, %d core scenarios, %d boundaries", 52, 104, len(review)-104)
}

// The cached synthetic snapshot must never share mutable evidence between
// requests, even when both requests select the same profile.
func TestReviewSnapshotIsolation(t *testing.T) {
	var scenario Scenario
	for _, s := range reviewCases() {
		if s.ID == "P03-A" {
			scenario = s
			break
		}
	}
	if scenario.ID == "" {
		t.Fatal("missing sampled review case")
	}
	a, b := Infos(scenario)[0], Infos(scenario)[0]
	a.Meta.Columns[0].Name = "changed"
	a.Stats.Columns[0].DistinctCount = 1
	a.Stats.Histograms["tenant_id"].Buckets[0].Frequency = 0
	a.Stats.PageSamples[0].Rows[0]["tenant_id"] = int64(999)
	a.Stats.Indexes[0].PrefixCardinalities[0] = 1
	if b.Meta.Columns[0].Name != "id" || b.Stats.Columns[0].DistinctCount != 240000 ||
		b.Stats.Histograms["tenant_id"].Buckets[0].Frequency != 0.5 ||
		b.Stats.PageSamples[0].Rows[0]["tenant_id"] == int64(999) ||
		b.Stats.Indexes[0].PrefixCardinalities[0] != 240000 {
		t.Fatal("mutation escaped the request's fixture snapshot")
	}
}

func TestVersionDerivedOptimizerSwitchesAreUniformAcrossMatrix(t *testing.T) {
	v568 := DefaultOptimizerSwitchString(util.ParseVersion("5.6.8"))
	if strings.Contains(v568, "use_index_extensions=on") || strings.Contains(v568, "use_invisible_indexes") {
		t.Fatalf("MySQL 5.6.8 must not enable 5.6.9+/8.0+ switches: %s", v568)
	}
	v57 := DefaultOptimizerSwitchString(util.ParseVersion("5.7.44"))
	if !strings.Contains(v57, "use_index_extensions=on") || !strings.Contains(v57, "block_nested_loop=on") || strings.Contains(v57, "use_invisible_indexes") {
		t.Fatalf("MySQL 5.7.44 switch baseline mismatch: %s", v57)
	}
	v80 := DefaultOptimizerSwitchString(util.ParseVersion("8.0.45"))
	for _, want := range []string{"semijoin=on", "firstmatch=on", "loosescan=on", "duplicateweedout=on", "materialization=on", "block_nested_loop=on", "use_index_extensions=on", "use_invisible_indexes=off"} {
		if !strings.Contains(v80, want) {
			t.Fatalf("MySQL 8.0.45 switch baseline missing %q: %s", want, v80)
		}
	}
	v84 := DefaultOptimizerSwitchString(util.ParseVersion("8.4.0"))
	if strings.Contains(v84, "block_nested_loop=on") || !strings.Contains(v84, "use_index_extensions=on") || !strings.Contains(v84, "use_invisible_indexes=off") {
		t.Fatalf("MySQL 8.4.0 switch baseline mismatch: %s", v84)
	}

	// Verify Infos populates version-derived switches uniformly across non-SQ09
	// scenarios and non-customers tables rather than patching by group or table name.
	checked := 0
	for _, s := range append(Cases()[:2], reviewCases()[:6]...) {
		if s.SemijoinSwitches() != v80 {
			t.Fatalf("scenario %s SemijoinSwitches() = %q, want %q", s.ID, s.SemijoinSwitches(), v80)
		}
		for _, info := range Infos(s) {
			sw := info.Stats.OptimizerSwitches
			if sw == nil {
				t.Fatalf("scenario %s table %s missing OptimizerSwitches", s.ID, info.Meta.Name)
			}
			if !sw.UsesIndexExtensions() {
				t.Fatalf("scenario %s table %s expected UseIndexExtensions=true from MySQL %s defaults", s.ID, info.Meta.Name, Version)
			}
			if sw.UseInvisibleIndexes {
				t.Fatalf("scenario %s table %s expected UseInvisibleIndexes=false from MySQL %s defaults", s.ID, info.Meta.Name, Version)
			}
			if sw.SemijoinKnown == 0 || sw.SemijoinEnabled == 0 {
				t.Fatalf("scenario %s table %s expected version-derived semijoin switches", s.ID, info.Meta.Name)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("expected to check at least one table")
	}
}
