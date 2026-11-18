package indexmatrix

import (
	"os"
	"slices"
	"strings"
	"testing"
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
