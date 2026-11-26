package db

import (
	"math"
	"slices"
	"testing"
)

func TestSampledIndexPrefixCollisionsMatchRowPairs(t *testing.T) {
	const domain, tableRows = 200, 16000
	var tuples [][2]any
	pages := []*PageSample{nil}
	for rep := 0; rep < 4; rep++ {
		page := &PageSample{}
		for i := 0; i < 12; i++ {
			var a, b any = i, (i + rep/2) % 4
			if a == 0 {
				a = nil
			}
			if b == 0 {
				b = nil
			}
			tuples = append(tuples, [2]any{a, b})
			page.Rows = append(page.Rows, map[string]any{"a": a, "b": b})
		}
		// An absent key part must not create a tuple or add a row to either group.
		page.Rows = append(page.Rows, map[string]any{"a": nil}, map[string]any{"b": nil})
		pages = append(pages, page)
	}

	// Enumerate unordered row pairs independently of the production tuple counts.
	// Every tuple occurs twice, so the global estimate clamps to the marginal
	// domain. Every anchor group repeats, so the repeated-row share is one.
	expectedFromPairs := func(part int) int64 {
		type pairs struct{ equalTuples, sameAnchor int }
		groupPairs := make(map[any]pairs)
		for i, row := range tuples {
			counts := groupPairs[row[part]]
			for _, other := range tuples[:i] {
				if row[part] == other[part] {
					counts.sameAnchor++
					if row == other {
						counts.equalTuples++
					}
				}
			}
			groupPairs[row[part]] = counts
		}
		var collision float64
		for _, p := range groupPairs {
			collision += float64(p.equalTuples) / float64(p.sameAnchor)
		}
		groups := float64(len(groupPairs))
		collision /= groups
		occupancy := domain / collision * (1 - math.Pow(1-collision, tableRows/domain))
		weight := groups * groups / (groups*groups + 10*10) / (1 + 0.08*0.08)
		return int64(math.Round(domain * math.Pow(occupancy/domain, weight)))
	}
	a, b := expectedFromPairs(0), expectedFromPairs(1)
	for _, tc := range []struct {
		name             string
		anchorA, anchorB bool
		want             int64
	}{
		{"first anchor", true, false, a},
		{"second anchor", false, true, b},
		{"both anchors", true, true, min(a, b)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stats := &TableStats{
				TotalRows: tableRows, TotalPages: 200, PageSamples: pages,
				Columns: []*ColumnStats{
					{Name: "a", DistinctCount: domain - 1, NullCount: 1, catalogAnchored: tc.anchorA},
					{Name: "b", DistinctCount: domain - 1, NullCount: 1, catalogAnchored: tc.anchorB},
				},
			}
			want := []int64{domain, tc.want}
			if got := sampledIndexPrefixes([]string{"a", "b"}, stats); !slices.Equal(got, want) {
				t.Fatalf("prefix cardinalities = %v, want %v from enumerated row pairs", got, want)
			}
		})
	}
}

func TestSampledPrefixProjectionBatchesMatchRawRows(t *testing.T) {
	// Include explicit NULL versus absent, bytes versus strings, names with
	// different case, and pairs whose unframed concatenation would coincide.
	rows := []struct {
		values map[string]any
		repeat int
	}{
		{map[string]any{"A": "ab", "b": "c", "c": nil, "d": true}, 7},
		{map[string]any{"a": []byte("ab"), "b": "c", "c": nil, "d": true}, 1},
		{map[string]any{"a": "a", "b": "bc", "c": nil, "d": true}, 2},
		{map[string]any{"a": "ab", "b": "c", "d": true}, 4},
		{map[string]any{"a": "ab", "b": "c", "c": []byte{0, 1, 2}}, 2},
		{map[string]any{"a": nil, "b": "", "c": "", "d": false}, 1},
	}
	pages := []*PageSample{{}, nil, {}}
	var sampleRows int64
	for _, r := range rows {
		for i := 0; i < r.repeat; i++ {
			page := pages[2*(i%2)]
			page.Rows = append(page.Rows, r.values)
			sampleRows++
		}
	}
	stats := &TableStats{TotalRows: 1000, TotalPages: 100, PageSamples: pages}
	names := []string{"a", "b", "c", "d"}
	columns := make(map[string]*ColumnStats)
	for _, name := range names {
		columns[name] = &ColumnStats{Name: name, DistinctCount: 20, catalogAnchored: true}
	}
	raw := sampledPrefixEstimator{stats: stats, columns: columns, rows: sampleRows}
	batched := raw
	batched.wideKey = []string{"A", "b", "C", "d"}
	batched.estimate([]string{"a", "b"}, 20, 1000)
	if batched.batches != nil {
		t.Fatal("ordinary leading prefix unexpectedly grouped the sample")
	}
	batched.estimate([]string{"b", "c"}, 20, 1000)
	var counts []int
	for _, batch := range batched.batches {
		counts = append(counts, batch.count)
	}
	slices.Sort(counts)
	if !slices.Equal(counts, []int{1, 2, 2, 4, 8}) {
		t.Fatalf("grouped row counts = %v", counts)
	}
	for mask := 1; mask < 1<<len(names); mask++ {
		var projection []string
		for i, name := range names {
			if mask&(1<<i) != 0 {
				projection = append(projection, name)
			}
		}
		want, wantBound := raw.estimate(projection, 20, 1000)
		got, bound := batched.estimate(projection, 20, 1000)
		if got != want || bound != wantBound {
			t.Fatalf("%v with grouped rows = (%d,%d), with individual rows = (%d,%d)", projection, got, bound, want, wantBound)
		}
	}
}
