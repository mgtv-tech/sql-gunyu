package internal

import (
	"math"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
)

func floatPointer(value float64) *float64 { return &value }

func TestSelectivityEvidencePriority(t *testing.T) {
	tests := []struct {
		name       string
		input      SelectivityInput
		wantSource SelectivitySource
		want       float64
		confidence analysis.Confidence
	}{
		{
			name:       "extended statistics overrides every lower source",
			input:      SelectivityInput{Kind: PredicateEquality, Value: "hot", Extended: floatPointer(0.18), MCV: []MCVEntry{{Value: "hot", Frequency: 0.12}}, HistogramBounds: []float64{0, 10}, NumericValue: floatPointer(5), NDistinct: 100, RelationRows: 1000},
			wantSource: SelectivityExtended, want: 0.18, confidence: analysis.ConfidenceHigh,
		},
		{
			name:       "MCV precedes histogram and NDV",
			input:      SelectivityInput{Kind: PredicateEquality, Value: "hot", MCV: []MCVEntry{{Value: "hot", Frequency: 0.12}}, HistogramBounds: []float64{0, 10}, NumericValue: floatPointer(5), NDistinct: 100, RelationRows: 1000},
			wantSource: SelectivityMCV, want: 0.12, confidence: analysis.ConfidenceHigh,
		},
		{
			name:       "numeric range uses histogram",
			input:      SelectivityInput{Kind: PredicateLessThan, HistogramBounds: []float64{0, 10, 20}, NumericValue: floatPointer(5), NDistinct: 100, RelationRows: 1000},
			wantSource: SelectivityHistogram, want: 0.25, confidence: analysis.ConfidenceMedium,
		},
		{
			name:       "equality falls back to NDV with null fraction",
			input:      SelectivityInput{Kind: PredicateEquality, NDistinct: 100, NullFraction: 0.1, RelationRows: 1000},
			wantSource: SelectivityNDV, want: 0.009, confidence: analysis.ConfidenceMedium,
		},
		{
			name:       "negative PostgreSQL NDV is a table fraction",
			input:      SelectivityInput{Kind: PredicateEquality, NDistinct: -0.2, RelationRows: 1000},
			wantSource: SelectivityNDV, want: 0.005, confidence: analysis.ConfidenceMedium,
		},
		{
			name:       "missing statistics uses conservative PostgreSQL fallback",
			input:      SelectivityInput{Kind: PredicateEquality},
			wantSource: SelectivityFallback, want: 0.005, confidence: analysis.ConfidenceLow,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := EstimateSelectivity(test.input)
			if got.Source != test.wantSource || got.Confidence != test.confidence || math.Abs(got.Fraction-test.want) > 1e-9 {
				t.Fatalf("want source=%s fraction=%g confidence=%s; got %#v", test.wantSource, test.want, test.confidence, got)
			}
		})
	}
}

func TestSelectivityGuardRejectsInvalidEvidence(t *testing.T) {
	for _, value := range []float64{math.NaN(), math.Inf(1), -1, 2} {
		got := EstimateSelectivity(SelectivityInput{Kind: PredicateEquality, Extended: floatPointer(value)})
		if got.Source != SelectivityFallback || !finiteNonNegative(got.Fraction) || got.Fraction > 1 {
			t.Fatalf("invalid evidence escaped guard: input=%v result=%#v", value, got)
		}
	}
}
