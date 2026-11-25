package db

import (
	"math"
	"slices"
	"testing"
)

func TestPartialSampleColumnEvidence(t *testing.T) {
	t.Run("partial_histogram_is_not_population_ndv", func(t *testing.T) {
		stats := &TableStats{TotalRows: 1000, TotalPages: 100,
			Columns: []*ColumnStats{{Name: "k", DistinctCount: 100}},
			Histograms: map[string]*Histogram{"k": {HistogramType: "singleton", SamplingRate: 0.01,
				Buckets: []HistogramBucket{{LowerBound: 1, UpperBound: 1, Frequency: .5, DistinctCount: 1},
					{LowerBound: 2, UpperBound: 2, Frequency: 1, DistinctCount: 1}}}},
			PageSamples: []*PageSample{{Rows: []map[string]any{{"k": 1}, {"k": 2}}}},
		}
		stats.InitColumnsMap()
		meta := &TableMeta{Columns: []*TableColumnMeta{{Name: "k", NameL: "k", DataType: "int"}}}
		key := &TableIndexMeta{Name: "idx", Columns: []*IndexColMeta{{ColumnName: "k"}}}
		for _, tc := range []struct {
			rate float64
			want int64
		}{{0.01, 100}, {1, 2}} {
			stats.Histograms["k"].SamplingRate = tc.rate
			existing := convertToIndexStats([]*TableIndexMeta{key}, stats, meta)[0]
			candidate, err := CreateVirtualIndex("t", []string{"k"}, stats, false)
			if err != nil || existing.Cardinality != tc.want || candidate.Statistics.Cardinality != tc.want {
				t.Errorf("sampling rate %v: existing %d, candidate %d, want %d", tc.rate, existing.Cardinality, candidate.Statistics.Cardinality, tc.want)
			}
		}
		stats.Columns = nil
		stats.InitColumnsMap()
		stats.Histograms["k"].SamplingRate = 0.01
		if got := sampledIndexPrefixes([]string{"k"}, stats); !slices.Equal(got, []int64{1000}) {
			t.Errorf("without a population NDV, use the singleton-frequency estimator: %v", got)
		}
	})
	columns := []*TableColumnMeta{{Name: "K", NameL: "k"}, {Name: "absent", NameL: "absent"}}
	pages := []*PageSample{{Rows: []map[string]any{{"other": 2}, {"K": nil}, {"K": 7}}}}
	info := &TableInfo{Stats: &TableStats{PageSamples: pages, TotalRows: 100}}
	dive := NewIndexDiveEstimator(info)
	for _, column := range []string{"k", "absent"} {
		for _, result := range []*IndexDiveResult{
			dive.EstimateEqualityRows(column, 7), dive.EstimateInListRows(column, []any{7, nil}),
			dive.EstimateRangeRows(column, 7, 7, true, true),
		} {
			if column == "k" {
				if !result.UsedIndexDive || result.TotalSampled != 2 || result.SampledMatches != 1 || result.Selectivity != 0.5 {
					t.Errorf("partial projection: %+v", result)
				}
			} else if result.UsedIndexDive || result.TotalSampled != 0 {
				t.Errorf("missing column supplied evidence: %+v", result)
			}
		}
	}
	stats80, histograms := CalculateColumnStatsWithHistogram(pages, columns, 1, 1, 100, nil)
	if histograms["k"] == nil || histograms["k"].SamplingRate != 0 {
		t.Errorf("one observed value cannot establish full-table histogram coverage: %+v", histograms["k"])
	}
	for _, stats := range [][]*ColumnStats{stats80, calculateColumnStatsFromPages(pages, columns, 1, 1, 100)} {
		if len(stats) != 1 || stats[0].Name != "K" || stats[0].NullCount != 50 {
			t.Errorf("column evidence: %+v", stats)
		}
	}
	// Repeated observed tuples let the estimator distinguish the two known
	// groups from a sample consisting entirely of singletons.
	pages[0].Rows = append(pages[0].Rows, map[string]any{"K": nil}, map[string]any{"K": 7})
	for _, tc := range []struct {
		columns []string
		want    []int64
	}{
		{[]string{"k", "absent"}, []int64{2}},
		{[]string{"absent", "k"}, nil},
	} {
		idx, err := info.BuildVirtualIndex("t", tc.columns, false)
		if err != nil || !slices.Equal(idx.Statistics.PrefixCardinalities, tc.want) || idx.Statistics.Cardinality != 0 {
			t.Errorf("partially sampled index %v: %+v, %v", tc.columns, idx, err)
		}
	}
	for _, rows := range []int64{0, -1} {
		empty := &TableStats{TotalRows: rows, PageSamples: pages, Columns: []*ColumnStats{{Name: "K", DistinctCount: 7}}}
		if got := sampledIndexPrefixes([]string{"k", "absent"}, empty); len(got) != 0 {
			t.Errorf("nonpositive population %d produced prefixes %v", rows, got)
		}
	}
}

func TestCatalogPrefixEvidenceRequiresCompatibleKeys(t *testing.T) {
	columns := []*TableColumnMeta{{Name: "k", NameL: "k", DataType: "varchar"}, {Name: "id", NameL: "id", DataType: "int"}}
	meta := &TableMeta{Columns: columns}
	key := func(name string, card int64) *TableIndexMeta {
		return &TableIndexMeta{Name: name, Columns: []*IndexColMeta{{ColumnName: "k", Cardinality: card}}}
	}
	partial, full, other := key("partial", 2), key("full", 31), key("other", 43)
	full.Columns[0].fullWidth, other.Columns[0].fullWidth = true, true
	stats := &TableStats{TotalRows: 100}
	for _, tc := range []struct {
		keys []*TableIndexMeta
		want []int64
	}{
		{[]*TableIndexMeta{partial}, nil},
		{[]*TableIndexMeta{partial, full}, []int64{31}},
		{[]*TableIndexMeta{partial, full, other}, nil},
		{[]*TableIndexMeta{other, full}, nil},
	} {
		stats.Indexes = convertToIndexStats(tc.keys, stats, meta)
		snapshot := cloneTableInfo(&TableInfo{Meta: meta, Stats: stats})
		idx, err := snapshot.BuildVirtualIndex("t", []string{"k", "id"}, false)
		if err != nil || !slices.Equal(idx.Statistics.PrefixCardinalities, tc.want) || idx.Statistics.Cardinality != 0 {
			t.Errorf("catalog prefixes: got %v, want %v, err %v", idx.Statistics.PrefixCardinalities, tc.want, err)
		}
	}
	// Repeating the same key range can yield a large sample from one value.
	// Such a projection cannot measure the actual truncated string keys.
	stats.PageSamples = []*PageSample{{Rows: []map[string]any{{"k": "alpha"}, {"k": "alpha"}, {"k": "beta"}, {"k": "beta"}}}}
	stats.Indexes = convertToIndexStats([]*TableIndexMeta{partial, full}, stats, meta)
	if stats.Indexes[0].Cardinality != 2 || stats.Indexes[1].Cardinality != 2 {
		t.Fatalf("catalog and full-value sample: %d, %d", stats.Indexes[0].Cardinality, stats.Indexes[1].Cardinality)
	}
	partial.Columns[0].Cardinality = 1
	partialStats := convertToIndexStats([]*TableIndexMeta{partial}, stats, meta)[0]
	if partialStats.Cardinality != 1 || partialStats.ClusterFactorValid {
		t.Fatalf("truncated key used full-width sample evidence: %+v", partialStats)
	}
}

func BenchmarkSampledIndexPrefixes(b *testing.B) {
	rows := make([]map[string]any, 1000)
	for i := range rows {
		rows[i] = map[string]any{"k": int64(i % 100), "j": int64(i % 100)}
	}
	stats := &TableStats{TotalRows: 100000, TotalPages: 1000, PageSamples: []*PageSample{{Rows: rows}}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sampledIndexPrefixes([]string{"k", "j"}, stats)
	}
}

func TestEstimateIndexClusterFactorDistinguishesLocality(t *testing.T) {
	clustered := []*PageSample{
		{PageNumber: 1, PageSource: PageSampleSourcePhysical, Rows: []map[string]any{{"k": 1}, {"k": 2}, {"k": 3}}},
		{PageNumber: 2, PageSource: PageSampleSourcePhysical, Rows: []map[string]any{{"k": 4}, {"k": 5}, {"k": 6}}},
	}
	random := []*PageSample{
		{PageNumber: 1, PageSource: PageSampleSourcePhysical, Rows: []map[string]any{{"k": 1}, {"k": 3}, {"k": 5}}},
		{PageNumber: 2, PageSource: PageSampleSourcePhysical, Rows: []map[string]any{{"k": 2}, {"k": 4}, {"k": 6}}},
	}
	clusteredFactor, clusteredOK := estimateIndexClusterFactor([]string{"k"}, clustered)
	randomFactor, randomOK := estimateIndexClusterFactor([]string{"k"}, random)
	if !clusteredOK || !randomOK || clusteredFactor >= randomFactor {
		t.Fatalf("cluster factors clustered=%v/%v random=%v/%v", clusteredFactor, clusteredOK, randomFactor, randomOK)
	}
}

func TestEstimateIndexClusterFactorCountsRepeatedRows(t *testing.T) {
	pages := []*PageSample{
		nil,
		{PageSource: PageSampleSourcePhysical, Rows: []map[string]any{
			{"k": 1, "suffix": "x"}, {"k": 1, "suffix": "x"},
			{"k": 2, "suffix": nil}, {"k": 1},
		}},
		{PageNumber: 3, PageSource: PageSampleSourcePhysical, Rows: []map[string]any{
			{"k": 1, "suffix": "x"}, {"k": 1, "suffix": "y"},
			{"k": 1, "suffix": "y"}, {"k": 2, "suffix": nil},
		}},
	}
	// The seven complete records have three page transitions after sorting.
	if factor, valid := estimateIndexClusterFactor([]string{"K", "suffix"}, pages); !valid || factor != 0.4 {
		t.Fatalf("factor = %v/%v, want 0.4/true", factor, valid)
	}
	sameKey := map[string]any{"k": "1"}
	pages = []*PageSample{
		{PageNumber: 1, PageSource: PageSampleSourcePhysical, Rows: []map[string]any{sameKey, sameKey}},
		{PageNumber: 2, PageSource: PageSampleSourcePhysical, Rows: []map[string]any{sameKey}},
	}
	if factor, valid := estimateIndexClusterFactor([]string{"k"}, pages); !valid || factor != 0 {
		t.Fatalf("factor = %v/%v, want 0/true", factor, valid)
	}
	pages[1].Rows[0] = map[string]any{}
	if _, valid := estimateIndexClusterFactor([]string{"k"}, pages); valid {
		t.Fatal("an incomplete key on a second page did not supply locality evidence")
	}
}

func TestEstimateIndexClusterFactorReusesRepeatedKeys(t *testing.T) {
	const rowsPerPage = 512
	key := map[string]any{"k": "1"}
	pages := []*PageSample{
		{PageNumber: 1, PageSource: PageSampleSourcePhysical, Rows: make([]map[string]any, rowsPerPage)},
		{PageNumber: 2, PageSource: PageSampleSourcePhysical, Rows: make([]map[string]any, rowsPerPage)},
	}
	for _, page := range pages {
		for i := range page.Rows {
			page.Rows[i] = key
		}
	}
	allocs := testing.AllocsPerRun(5, func() {
		if factor, valid := estimateIndexClusterFactor([]string{"k"}, pages); !valid || factor != 0 {
			t.Fatalf("factor = %v/%v, want 0/true", factor, valid)
		}
	})
	if allocs >= rowsPerPage {
		t.Fatalf("repeated keys allocated %.0f times for %d rows", allocs, 2*rowsPerPage)
	}
}

func TestAppendSortableSampleValuePreservesEncoding(t *testing.T) {
	for _, tc := range []struct {
		value any
		want  string
	}{
		{nil, "s:<nil>"},
		{"South", "s:South"},
		{[]byte{0, 'x'}, "s:\x00x"},
		{"  1e  ", "s:  1e  "},
		{[]byte(" 0x1p0 "), "n:bff0000000000000"},
		{"\u00a0-.5", "n:401fffffffffffff"},
		{"-0", "n:7fffffffffffffff"},
		{"+Infinity", "n:fff0000000000000"},
		{"nan", "n:fff8000000000001"},
	} {
		if got := string(appendSortableSampleValue([]byte("prefix:"), tc.value)); got != "prefix:"+tc.want {
			t.Errorf("encoding of %v = %q, want %q", tc.value, got, "prefix:"+tc.want)
		}
	}
}

func TestEstimateIndexClusterFactorZeroBasedPages(t *testing.T) {
	// 0-based page numbers (0, 1) from calibrated proxies (e.g. indexmatrix)
	// must not collide by remapping 0 -> 1.
	orderedZeroBased := []*PageSample{
		{PageNumber: 0, PageSource: PageSampleSourceCalibratedProxy, Rows: []map[string]any{{"k": 1}, {"k": 2}, {"k": 3}}},
		{PageNumber: 1, PageSource: PageSampleSourceCalibratedProxy, Rows: []map[string]any{{"k": 4}, {"k": 5}, {"k": 6}}},
	}
	factor, ok := estimateIndexClusterFactor([]string{"k"}, orderedZeroBased)
	if !ok {
		t.Fatal("0-based 2-page calibrated sample must produce a valid cluster factor")
	}
	if math.Abs(factor-0.0) > 1e-9 {
		t.Fatalf("ordered 0-based factor = %v, want 0.0", factor)
	}

	interleavedZeroBased := []*PageSample{
		{PageNumber: 0, PageSource: PageSampleSourceCalibratedProxy, Rows: []map[string]any{{"k": 1}, {"k": 3}, {"k": 5}}},
		{PageNumber: 1, PageSource: PageSampleSourceCalibratedProxy, Rows: []map[string]any{{"k": 2}, {"k": 4}, {"k": 6}}},
	}
	factor, ok = estimateIndexClusterFactor([]string{"k"}, interleavedZeroBased)
	if !ok {
		t.Fatal("interleaved 0-based 2-page calibrated sample must produce a valid cluster factor")
	}
	if math.Abs(factor-1.0) > 1e-9 {
		t.Fatalf("interleaved 0-based factor = %v, want 1.0", factor)
	}

	// Counterexample: duplicate non-zero page numbers cannot distinguish >= 2 pages.
	sameExplicitPage := []*PageSample{
		{PageNumber: 3, PageSource: PageSampleSourcePhysical, Rows: []map[string]any{{"k": 1}, {"k": 2}}},
		{PageNumber: 3, PageSource: PageSampleSourcePhysical, Rows: []map[string]any{{"k": 3}, {"k": 4}}},
	}
	if _, ok := estimateIndexClusterFactor([]string{"k"}, sameExplicitPage); ok {
		t.Fatal("duplicate non-zero page numbers must not report a cluster factor")
	}

	// Fallback: unset (all-zero) page numbers on physical pages remain distinguishable by position.
	unsetPages := []*PageSample{
		{PageNumber: 0, PageSource: PageSampleSourcePhysical, Rows: []map[string]any{{"k": 1}, {"k": 2}}},
		{PageNumber: 0, PageSource: PageSampleSourcePhysical, Rows: []map[string]any{{"k": 3}, {"k": 4}}},
	}
	factor, ok = estimateIndexClusterFactor([]string{"k"}, unsetPages)
	if !ok {
		t.Fatal("unset page numbers on physical pages should fall back to slice position")
	}
	if math.Abs(factor-0.0) > 1e-9 {
		t.Fatalf("unset page factor = %v, want 0.0", factor)
	}
}

// P2-06: Logical SQL sampling window ordinals from sampler.go and unknown
// page-number provenance do not prove distinct physical InnoDB pages and must
// fall back rather than produce a valid cluster factor.
func TestEstimateIndexClusterFactorRejectsLogicalWindows(t *testing.T) {
	samePhysicalPageRows := []map[string]any{
		{"k": int64(1)},
		{"k": int64(2)},
		{"k": int64(3)},
		{"k": int64(4)},
	}
	// Reading the same 4 rows twice across two logical sampler windows (0 and 1)
	// previously produced ClusterFactor=1.0, valid=true.
	logicalWindows := []*PageSample{
		newPageSample(samePhysicalPageRows, 0),
		newPageSample(samePhysicalPageRows, 1),
	}
	if factor, ok := estimateIndexClusterFactor([]string{"k"}, logicalWindows); ok {
		t.Fatalf("logical sampling windows must not produce a valid cluster factor, got factor=%v", factor)
	}

	// Unknown provenance must also fall back.
	unknownPages := []*PageSample{
		{PageNumber: 1, Rows: samePhysicalPageRows},
		{PageNumber: 2, Rows: samePhysicalPageRows},
	}
	if factor, ok := estimateIndexClusterFactor([]string{"k"}, unknownPages); ok {
		t.Fatalf("unknown page provenance must not produce a valid cluster factor, got factor=%v", factor)
	}

	// Counterexample: calibrated proxy pages still produce a valid cluster factor.
	calibrated := []*PageSample{
		{PageNumber: 0, PageSource: PageSampleSourceCalibratedProxy, Rows: []map[string]any{{"k": int64(1)}, {"k": int64(2)}}},
		{PageNumber: 1, PageSource: PageSampleSourceCalibratedProxy, Rows: []map[string]any{{"k": int64(3)}, {"k": int64(4)}}},
	}
	if factor, ok := estimateIndexClusterFactor([]string{"k"}, calibrated); !ok || math.Abs(factor-0.0) > 1e-9 {
		t.Fatalf("calibrated proxy pages = (%v, %v), want (0, true)", factor, ok)
	}
}
