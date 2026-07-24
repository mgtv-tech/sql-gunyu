package db

import "testing"

func TestEstimateIndexClusterFactorDistinguishesLocality(t *testing.T) {
	clustered := []*PageSample{
		{PageNumber: 1, Rows: []map[string]any{{"k": 1}, {"k": 2}, {"k": 3}}},
		{PageNumber: 2, Rows: []map[string]any{{"k": 4}, {"k": 5}, {"k": 6}}},
	}
	random := []*PageSample{
		{PageNumber: 1, Rows: []map[string]any{{"k": 1}, {"k": 3}, {"k": 5}}},
		{PageNumber: 2, Rows: []map[string]any{{"k": 2}, {"k": 4}, {"k": 6}}},
	}
	clusteredFactor, clusteredOK := estimateIndexClusterFactor([]string{"k"}, clustered)
	randomFactor, randomOK := estimateIndexClusterFactor([]string{"k"}, random)
	if !clusteredOK || !randomOK || clusteredFactor >= randomFactor {
		t.Fatalf("cluster factors clustered=%v/%v random=%v/%v", clusteredFactor, clusteredOK, randomFactor, randomOK)
	}
}
