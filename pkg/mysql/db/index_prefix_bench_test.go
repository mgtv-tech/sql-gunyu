package db

import (
	"math/rand"
	"testing"
)

func BenchmarkSampledIndexPrefixesByEvidence(b *testing.B) {
	keys := []string{"k", "j", "l", "m"}
	cases := []struct {
		name    string
		width   int
		anchors int
		partial bool
	}{
		{name: "two_columns/no_anchor", width: 2},
		{name: "two_columns/one_anchor", width: 2, anchors: 1},
		{name: "two_columns/two_anchors", width: 2, anchors: 2},
		{name: "four_columns/four_anchors", width: 4, anchors: 4},
		{name: "four_columns/two_anchors_partial_projection", width: 4, anchors: 2, partial: true},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			names := keys[:tc.width]
			columns := make([]*ColumnStats, len(names))
			for i, name := range names {
				// Hold marginal NDVs fixed across the different anchor counts.
				columns[i] = &ColumnStats{Name: name, DistinctCount: 100, catalogAnchored: i < tc.anchors}
			}
			rows := make([]map[string]any, 1000)
			for i := range rows {
				// Ninety groups of eleven rows, then ten singletons.
				value := int64(i % 90)
				if i >= 990 {
					value = int64(i - 900)
				}
				row := map[string]any{"k": value, "j": value}
				if tc.width == 4 {
					row["l"] = (value + 10) % 100
					if !tc.partial || i%7 != 0 {
						row["m"] = (3*value + 1) % 100
					}
				}
				rows[i] = row
			}
			stats := &TableStats{
				TotalRows: 100000, TotalPages: 1000, Columns: columns,
				PageSamples: []*PageSample{{Rows: rows, RecordCount: len(rows)}},
			}
			benchmarkSampledPrefixes(b, names, stats)
		})
	}
}

func BenchmarkSampledIndexPrefixesBlockSample(b *testing.B) {
	// First draw from the independent_uniform_5 population in the accuracy test.
	const totalRows, users, strata, block = 200000, 50000, 20, 1000
	data := rand.New(rand.NewSource(42))
	attributes := make([]int64, totalRows)
	for i := range attributes {
		attributes[i] = int64(data.Intn(5))
	}
	sample := rand.New(rand.NewSource(99))
	pages := make([]*PageSample, strata)
	for i := range pages {
		const step = totalRows / strata
		start := i*step + sample.Intn(step-block)
		rows := make([]map[string]any, block)
		for j := range rows {
			id := start + j
			rows[j] = map[string]any{"user_id": int64(id%users) + 1, "attr": attributes[id]}
		}
		pages[i] = &PageSample{PageNumber: i + 1, Rows: rows, RecordCount: len(rows)}
	}
	stats := &TableStats{
		TotalRows: totalRows, TotalPages: 2000, PageSamples: pages,
		Columns: []*ColumnStats{
			{Name: "user_id", DistinctCount: users, catalogAnchored: true},
			{Name: "attr", DistinctCount: 5},
		},
	}
	benchmarkSampledPrefixes(b, []string{"user_id", "attr"}, stats)
}

func benchmarkSampledPrefixes(b *testing.B, names []string, stats *TableStats) {
	b.Helper()
	b.ReportAllocs()
	b.ResetTimer()
	var prefixes []int64
	for i := 0; i < b.N; i++ {
		prefixes = sampledIndexPrefixes(names, stats)
	}
	b.StopTimer()
	if len(prefixes) != len(names) {
		b.Fatalf("got %d prefix estimates for %d columns", len(prefixes), len(names))
	}
	b.ReportMetric(float64(prefixes[len(prefixes)-1]), "joint-NDV")
}
