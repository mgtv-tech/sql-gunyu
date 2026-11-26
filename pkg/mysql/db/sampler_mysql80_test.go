package db

import (
	"math/rand"
	"testing"
)

func TestEstimateDistinctFromSampleFrequencies(t *testing.T) {
	t.Run("saturated low cardinality", func(t *testing.T) {
		frequencies := map[string]int{"a": 100, "b": 100, "c": 100, "d": 100, "e": 100}
		if got := estimateDistinctFromSampleFrequencies(frequencies, 200000); got != 5 {
			t.Fatalf("distinct=%d, want 5", got)
		}
	})

	t.Run("repeated foreign key domain", func(t *testing.T) {
		frequencies := make(map[string]int, 27500)
		for i := 0; i < 18000; i++ {
			frequencies["s"+itoaForSamplerTest(i)] = 1
		}
		for i := 0; i < 7000; i++ {
			frequencies["d"+itoaForSamplerTest(i)] = 2
		}
		for i := 0; i < 2500; i++ {
			frequencies["t"+itoaForSamplerTest(i)] = 3
		}
		got := estimateDistinctFromSampleFrequencies(frequencies, 200000)
		if got < 45000 || got > 55000 {
			t.Fatalf("distinct=%d, want approximately 50000", got)
		}
	})

	t.Run("unique sample", func(t *testing.T) {
		frequencies := make(map[string]int, 1000)
		for i := 0; i < 1000; i++ {
			frequencies[itoaForSamplerTest(i)] = 1
		}
		if got := estimateDistinctFromSampleFrequencies(frequencies, 10000); got != 10000 {
			t.Fatalf("distinct=%d, want table-row bound 10000", got)
		}
	})

	t.Run("high coverage skewed domain with single rare value and zero doubletons", func(t *testing.T) {
		frequencies := map[string]int{"North": 1, "South": 989}
		if got := estimateDistinctFromSampleFrequencies(frequencies, 100000); got != 2 {
			t.Fatalf("distinct=%d, want 2 (lone singleton in high-coverage sample must not jump to totalRows)", got)
		}
	})

	t.Run("finite population WOR simulation is unbiased", func(t *testing.T) {
		const (
			totalRows  = 200000
			domainSize = 50000
			sampleSize = 20000
			draws      = 20
		)
		rng := rand.New(rand.NewSource(42))
		pop := make([]int, totalRows)
		for i := range pop {
			pop[i] = i % domainSize
		}
		var sum float64
		for d := 0; d < draws; d++ {
			// Partial Fisher-Yates draw of sampleSize elements without replacement.
			freq := make(map[string]int, sampleSize)
			for i := 0; i < sampleSize; i++ {
				j := i + rng.Intn(totalRows-i)
				pop[i], pop[j] = pop[j], pop[i]
				freq[itoaForSamplerTest(pop[i])]++
			}
			est := estimateDistinctFromSampleFrequencies(freq, totalRows)
			sum += float64(est)
		}
		mean := sum / float64(draws)
		if mean < float64(domainSize)*0.95 || mean > float64(domainSize)*1.05 {
			t.Fatalf("WOR mean distinct estimate = %.1f, want within ±5%% of %d ([%.0f, %.0f])",
				mean, domainSize, float64(domainSize)*0.95, float64(domainSize)*1.05)
		}
	})

	t.Run("WOR boundary and counterexample cases", func(t *testing.T) {
		if got := estimateDistinctFromCounts(1, 1, 1, 0, 100000); got != 100000 {
			t.Fatalf("n=1, f1=1, f2=0: got %d, want 100000", got)
		}
		if got := estimateDistinctFromCounts(2, 1000, 2, 0, 100000); got != 3 {
			t.Fatalf("observed=2, n=1000, f1=2, f2=0, N=100000: got %d, want 3", got)
		}
		if got := estimateDistinctFromCounts(500, 1000, 100, 50, 1000); got != 500 {
			t.Fatalf("sampledRows == totalRows: got %d, want 500", got)
		}
		if got := estimateDistinctFromCounts(1200, 1500, 100, 50, 1000); got != 1000 {
			t.Fatalf("sampledRows > totalRows: got %d, want min(observed, totalRows)=1000", got)
		}
		if got := estimateDistinctFromCounts(12, 1000, 0, 0, 100000); got != 12 {
			t.Fatalf("f1=0: got %d, want 12", got)
		}
		if got := estimateDistinctFromCounts(10, 10, 5, 2, 0); got != 0 {
			t.Fatalf("totalRows=0: got %d, want 0", got)
		}
		if got := estimateDistinctFromCounts(10, 10, 5, 2, -5); got != 0 {
			t.Fatalf("totalRows=-5: got %d, want 0", got)
		}
	})
}

func itoaForSamplerTest(value int) string {
	if value == 0 {
		return "0"
	}
	var digits [20]byte
	position := len(digits)
	for value > 0 {
		position--
		digits[position] = byte('0' + value%10)
		value /= 10
	}
	return string(digits[position:])
}

func TestCalculateColumnStatsSingletonDoesNotScaleDistinctByPageRatio(t *testing.T) {
	columns := []*TableColumnMeta{{Name: "status", NameL: "status", DataType: "tinyint", DataTypeClass: ColumnDataTypeInt}}
	samples := []*PageSample{
		{Rows: []map[string]any{{"status": 0}, {"status": 1}, {"status": 0}}},
		{Rows: []map[string]any{{"status": 1}, {"status": 0}, {"status": 1}}},
	}
	stats, histograms := CalculateColumnStatsWithHistogram(samples, columns, 1000, 2, 100, &HistogramConfig{NumBuckets: 100})
	if histograms["status"] == nil || histograms["status"].HistogramType != "singleton" {
		t.Fatalf("expected singleton histogram, got %#v", histograms["status"])
	}
	if len(stats) != 1 || stats[0].DistinctCount != 2 {
		t.Fatalf("distinct count = %d, want 2", stats[0].DistinctCount)
	}
}

func TestAdjustDistinctForDenseIntegerRange(t *testing.T) {
	if got := adjustDistinctForDenseIntegerRange(10, 8, int64(2), int64(9), 100); got != 8 {
		t.Fatalf("dense range adjustment=%d, want 8", got)
	}
	if got := adjustDistinctForDenseIntegerRange(8, 8, int64(1), int64(100), 1000); got != 8 {
		t.Fatalf("sparse range adjustment=%d, want unchanged 8", got)
	}
}

func TestDecimalStringsUseNumericOrderingAndRangeDive(t *testing.T) {
	columns := []*TableColumnMeta{{Name: "amount", NameL: "amount", DataType: "decimal", DataTypeClass: ColumnDataTypeFloat}}
	samples := []*PageSample{{Rows: []map[string]any{
		{"amount": "9500.00"},
		{"amount": "999.90"},
		{"amount": "100.00"},
		{"amount": "9000.00"},
	}}}
	stats, _ := CalculateColumnStatsWithHistogram(samples, columns, 1, 1, 4, &HistogramConfig{NumBuckets: 100})
	if len(stats) != 1 || stats[0].MinValue != "100.00" || stats[0].MaxValue != "9500.00" {
		t.Fatalf("decimal bounds=(%v,%v), want numeric (100.00,9500.00)", stats[0].MinValue, stats[0].MaxValue)
	}

	info := &TableInfo{
		Meta:  &TableMeta{Name: "orders", Rows: 4},
		Stats: &TableStats{Table: "orders", TotalRows: 4, PageSamples: samples},
	}
	dive := NewIndexDiveEstimator(info).EstimateRangeRows("amount", float64(9000), nil, true, false)
	if !dive.UsedIndexDive || dive.SampledMatches != 2 || dive.TotalSampled != 4 || dive.Selectivity != 0.5 {
		t.Fatalf("decimal range dive=%#v, want 2/4 numeric matches", dive)
	}
}

func TestCalculateColumnStatsWithHistogramStaleRowEstimateDoesNotTruncateDistinct(t *testing.T) {
	t.Run("stale TABLE_ROWS smaller than observed rows preserves observed distinct count and null count", func(t *testing.T) {
		columns := []*TableColumnMeta{
			{Name: "user_id", NameL: "user_id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt},
		}
		rows := make([]map[string]any, 0, 100)
		// 80 distinct non-null values (70 singletons + 10 repeated twice = 90 non-null) + 10 NULLs = 100 observed rows.
		for i := 1; i <= 70; i++ {
			rows = append(rows, map[string]any{"user_id": int64(i)})
		}
		for i := 71; i <= 80; i++ {
			rows = append(rows, map[string]any{"user_id": int64(i)})
			rows = append(rows, map[string]any{"user_id": int64(i)})
		}
		for i := 0; i < 10; i++ {
			rows = append(rows, map[string]any{"user_id": nil})
		}
		samples := []*PageSample{{Rows: rows, RecordCount: len(rows)}}

		// totalPages * rowsPerPage = 10, far below observedRows = 100 and observedDistinct = 80.
		stats, _ := CalculateColumnStatsWithHistogram(samples, columns, 1, 1, 10, &HistogramConfig{NumBuckets: 100})
		if len(stats) != 1 {
			t.Fatalf("got %d column stats, want 1", len(stats))
		}
		if stats[0].DistinctCount != 80 {
			t.Fatalf("DistinctCount=%d, want >= observed distinct 80 (must not truncate to stale totalPages*rowsPerPage=10)", stats[0].DistinctCount)
		}
		if stats[0].NullCount != 10 {
			t.Fatalf("NullCount=%d, want 10", stats[0].NullCount)
		}
	})

	t.Run("zero estimated total rows still preserves observed distinct count", func(t *testing.T) {
		columns := []*TableColumnMeta{
			{Name: "code", NameL: "code", DataType: "varchar", DataTypeClass: ColumnDataTypeString},
		}
		rows := make([]map[string]any, 0, 50)
		for i := 0; i < 25; i++ {
			val := "k" + itoaForSamplerTest(i)
			rows = append(rows, map[string]any{"code": val}, map[string]any{"code": val})
		}
		samples := []*PageSample{{Rows: rows, RecordCount: len(rows)}}

		stats, _ := CalculateColumnStatsWithHistogram(samples, columns, 0, 1, 0, &HistogramConfig{NumBuckets: 100})
		if len(stats) != 1 || stats[0].DistinctCount != 25 {
			t.Fatalf("stats=%+v, want DistinctCount=25", stats)
		}
	})

	t.Run("counterexample: when estimated total rows exceeds observed rows, unique extrapolation uses row bound", func(t *testing.T) {
		columns := []*TableColumnMeta{
			{Name: "order_no", NameL: "order_no", DataType: "varchar", DataTypeClass: ColumnDataTypeString},
		}
		rows := make([]map[string]any, 0, 100)
		for i := 0; i < 100; i++ {
			rows = append(rows, map[string]any{"order_no": "ORD-" + itoaForSamplerTest(i)})
		}
		samples := []*PageSample{{Rows: rows, RecordCount: len(rows)}}

		stats, _ := CalculateColumnStatsWithHistogram(samples, columns, 100, 1, 100, &HistogramConfig{NumBuckets: 100})
		if len(stats) != 1 || stats[0].DistinctCount != 10000 {
			t.Fatalf("stats=%+v, want DistinctCount=10000", stats)
		}
	})
}

// P1-12: Histogram bucket cumulative frequencies must represent unconditional
// full-table probabilities (including NULL rows in the denominator), matching
// MySQL 8.0's null-values + cumulative_frequency = 1.0 contract.
func TestBuildHistogramNormalizesFrequencyOverAllObservedRows(t *testing.T) {
	col := &TableColumnMeta{Name: "k", NameL: "k", DataType: "bigint", DataTypeClass: ColumnDataTypeInt, IsNullable: true}

	t.Run("singleton histogram with 90 NULLs and 10 copies of 7 reports 0.1 full-table frequency", func(t *testing.T) {
		rows := make([]map[string]any, 0, 100)
		for i := 0; i < 90; i++ {
			rows = append(rows, map[string]any{"k": nil})
		}
		for i := 0; i < 10; i++ {
			rows = append(rows, map[string]any{"k": int64(7)})
		}
		pages := []*PageSample{{Rows: rows, RecordCount: len(rows)}}
		hist := buildHistogram(col, pages, DefaultHistogramConfig())
		if hist == nil || hist.HistogramType != "singleton" || len(hist.Buckets) != 1 {
			t.Fatalf("unexpected histogram: %+v", hist)
		}
		if diff := hist.Buckets[0].Frequency - 0.1; diff < -1e-9 || diff > 1e-9 {
			t.Fatalf("bucket[0].Frequency = %v, want 0.1 (10 non-NULL out of 100 observed rows)", hist.Buckets[0].Frequency)
		}
		if got := EstimateSelectivityWithHistogram(hist, "=", int64(7)); got < 0.099 || got > 0.101 {
			t.Fatalf("EstimateSelectivityWithHistogram(=7) = %v, want 0.1", got)
		}
		if got := EstimateSelectivityWithHistogram(hist, ">=", int64(7)); got < 0.099 || got > 0.101 {
			t.Fatalf("EstimateSelectivityWithHistogram(>=7) = %v, want 0.1", got)
		}
		if got := EstimateSelectivityWithHistogram(hist, ">", int64(7)); got != 0 {
			t.Fatalf("EstimateSelectivityWithHistogram(>7) = %v, want 0", got)
		}
		if got := EstimateSelectivityWithHistogram(hist, "<=", int64(7)); got < 0.099 || got > 0.101 {
			t.Fatalf("EstimateSelectivityWithHistogram(<=7) = %v, want 0.1", got)
		}
	})

	t.Run("equi-height histogram with 50% NULLs caps cumulative mass at 0.5", func(t *testing.T) {
		rows := make([]map[string]any, 0, 100)
		for i := 0; i < 50; i++ {
			rows = append(rows, map[string]any{"k": nil})
		}
		for i := 1; i <= 50; i++ {
			rows = append(rows, map[string]any{"k": int64(i)})
		}
		pages := []*PageSample{{Rows: rows, RecordCount: len(rows)}}
		hist := buildHistogram(col, pages, &HistogramConfig{NumBuckets: 5})
		if hist == nil || hist.HistogramType != "equi-height" || len(hist.Buckets) != 5 {
			t.Fatalf("unexpected equi-height histogram: %+v", hist)
		}
		lastFreq := hist.Buckets[len(hist.Buckets)-1].Frequency
		if diff := lastFreq - 0.5; diff < -1e-9 || diff > 1e-9 {
			t.Fatalf("last equi-height bucket Frequency = %v, want 0.5", lastFreq)
		}
		if got := EstimateSelectivityWithHistogram(hist, ">=", int64(1)); got < 0.499 || got > 0.501 {
			t.Fatalf("EstimateSelectivityWithHistogram(>=1) = %v, want 0.5", got)
		}
	})

	t.Run("counterexample: zero NULLs still sums to 1.0", func(t *testing.T) {
		rows := []map[string]any{{"k": int64(1)}, {"k": int64(1)}, {"k": int64(2)}, {"k": int64(2)}}
		hist := buildHistogram(col, []*PageSample{{Rows: rows, RecordCount: len(rows)}}, DefaultHistogramConfig())
		if hist == nil || len(hist.Buckets) != 2 || hist.Buckets[1].Frequency != 1.0 {
			t.Fatalf("expected non-null histogram cumulative mass 1.0, got %+v", hist)
		}
	})
}
