package internal

import (
	"math"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
)

func TestNullAndMCVRemainderSelectivity(t *testing.T) {
	tests := []struct {
		name       string
		input      SelectivityInput
		want       float64
		wantSource SelectivitySource
		confidence analysis.Confidence
	}{
		{name: "is null", input: SelectivityInput{Kind: PredicateIsNull, NullFraction: 0.2, NullFractionKnown: true}, want: 0.2, wantSource: SelectivityNullFraction, confidence: analysis.ConfidenceHigh},
		{name: "is not null", input: SelectivityInput{Kind: PredicateIsNotNull, NullFraction: 0.2, NullFractionKnown: true}, want: 0.8, wantSource: SelectivityNullFraction, confidence: analysis.ConfidenceHigh},
		{
			name: "non MCV equality distributes remaining non-null mass",
			input: SelectivityInput{
				Kind: PredicateEquality, Value: "cold", NDistinct: 10, NullFraction: 0.1, RelationRows: 1000,
				MCV: []MCVEntry{{Value: "hot", Frequency: 0.3}, {Value: "warm", Frequency: 0.2}},
			},
			want: 0.05, wantSource: SelectivityMCV, confidence: analysis.ConfidenceMedium,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := EstimateSelectivity(test.input)
			if math.Abs(got.Fraction-test.want) > 1e-12 || got.Source != test.wantSource || got.Confidence != test.confidence || got.Reason == "" {
				t.Fatalf("estimate=%#v want fraction=%g source=%s confidence=%s", got, test.want, test.wantSource, test.confidence)
			}
		})
	}
}

func TestHistogramBoundaryAndNegativeValueSelectivity(t *testing.T) {
	tests := []struct {
		name  string
		kind  PredicateKind
		value float64
		want  float64
	}{
		{name: "less below minimum", kind: PredicateLessThan, value: -20, want: 0},
		{name: "greater below minimum", kind: PredicateGreaterThan, value: -20, want: 1},
		{name: "less at minimum", kind: PredicateLessThan, value: -10, want: 0},
		{name: "greater at maximum", kind: PredicateGreaterThan, value: 10, want: 0},
		{name: "less above maximum", kind: PredicateLessThan, value: 20, want: 1},
		{name: "greater above maximum", kind: PredicateGreaterThan, value: 20, want: 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := EstimateSelectivity(SelectivityInput{Kind: test.kind, NumericValue: &test.value, HistogramBounds: []float64{-10, 0, 10}})
			if got.Source != SelectivityHistogram || got.Confidence != analysis.ConfidenceMedium || math.Abs(got.Fraction-test.want) > 1e-12 {
				t.Fatalf("estimate=%#v want=%g", got, test.want)
			}
		})
	}
}

func TestInvalidNullAndMCVEvidenceFallsBackSafely(t *testing.T) {
	for _, value := range []float64{-0.1, 1.1, math.NaN(), math.Inf(1)} {
		got := EstimateSelectivity(SelectivityInput{Kind: PredicateIsNull, NullFraction: value, NullFractionKnown: true})
		if got.Source != SelectivityFallback || got.Confidence != analysis.ConfidenceLow || !validSelectivity(got.Fraction) {
			t.Fatalf("invalid null fraction %v produced %#v", value, got)
		}
	}
	got := EstimateSelectivity(SelectivityInput{
		Kind: PredicateEquality, Value: "cold", NDistinct: 10, RelationRows: 1000,
		MCV: []MCVEntry{{Value: "hot", Frequency: math.NaN()}},
	})
	if got.Source != SelectivityNDV || math.Abs(got.Fraction-0.1) > 1e-12 {
		t.Fatalf("invalid MCV should be ignored in favor of NDV: %#v", got)
	}
}
