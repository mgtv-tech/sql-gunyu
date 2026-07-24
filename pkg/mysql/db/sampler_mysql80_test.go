package db

import (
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
