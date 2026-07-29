package internal

import (
	"math"
	"sort"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
)

// PredicateKind identifies the selectivity formula family.
type PredicateKind string

const (
	PredicateEquality    PredicateKind = "EQUALITY"
	PredicateLessThan    PredicateKind = "LESS_THAN"
	PredicateGreaterThan PredicateKind = "GREATER_THAN"
	PredicateIsNull      PredicateKind = "IS_NULL"
	PredicateIsNotNull   PredicateKind = "IS_NOT_NULL"
)

// SelectivitySource records the strongest evidence used by an estimate.
type SelectivitySource string

const (
	SelectivityExtended     SelectivitySource = "EXTENDED_STATISTICS"
	SelectivityMCV          SelectivitySource = "MCV"
	SelectivityHistogram    SelectivitySource = "HISTOGRAM"
	SelectivityNDV          SelectivitySource = "NDV"
	SelectivityNullFraction SelectivitySource = "NULL_FRACTION"
	SelectivityFallback     SelectivitySource = "FALLBACK"
)

// MCVEntry is one value/frequency pair from pg_stats.
type MCVEntry struct {
	Value     string
	Frequency float64
}

// SelectivityInput contains typed evidence for one predicate. Extended is an
// already-applicable multi-column estimate; lower-priority evidence is used
// only when stronger evidence is absent or invalid.
type SelectivityInput struct {
	Kind              PredicateKind
	Value             string
	NumericValue      *float64
	Extended          *float64
	MCV               []MCVEntry
	HistogramBounds   []float64
	NDistinct         float64
	NullFraction      float64
	NullFractionKnown bool
	RelationRows      float64
}

// SelectivityEstimate is a bounded fraction and its evidence quality.
type SelectivityEstimate struct {
	Fraction   float64
	Source     SelectivitySource
	Confidence analysis.Confidence
	Reason     string
}

// EstimateSelectivity applies PostgreSQL's evidence priority without using a
// predicate value to change the persistent index design.
func EstimateSelectivity(input SelectivityInput) SelectivityEstimate {
	if input.Kind == PredicateIsNull || input.Kind == PredicateIsNotNull {
		if input.NullFractionKnown && validSelectivity(input.NullFraction) {
			fraction := input.NullFraction
			if input.Kind == PredicateIsNotNull {
				fraction = 1 - fraction
			}
			return SelectivityEstimate{Fraction: fraction, Source: SelectivityNullFraction, Confidence: analysis.ConfidenceHigh, Reason: "pg_stats null fraction"}
		}
		return SelectivityEstimate{Fraction: 0.005, Source: SelectivityFallback, Confidence: analysis.ConfidenceLow, Reason: "NULL fraction statistics unavailable or invalid"}
	}
	if validFractionPointer(input.Extended) {
		return SelectivityEstimate{Fraction: *input.Extended, Source: SelectivityExtended, Confidence: analysis.ConfidenceHigh, Reason: "applicable extended statistics"}
	}
	for _, entry := range input.MCV {
		if entry.Value == input.Value && validSelectivity(entry.Frequency) {
			return SelectivityEstimate{Fraction: entry.Frequency, Source: SelectivityMCV, Confidence: analysis.ConfidenceHigh, Reason: "matching pg_stats most-common value"}
		}
	}
	if input.Kind != PredicateEquality && input.NumericValue != nil && finite(*input.NumericValue) {
		if fraction, ok := histogramFraction(input.HistogramBounds, *input.NumericValue, input.Kind); ok {
			return SelectivityEstimate{Fraction: fraction, Source: SelectivityHistogram, Confidence: analysis.ConfidenceMedium, Reason: "linear interpolation of numeric histogram bounds"}
		}
	}
	if input.Kind == PredicateEquality {
		if distinct := absoluteNDistinct(input.NDistinct, input.RelationRows); distinct > 0 {
			nonNull := 1 - clampFraction(input.NullFraction)
			if fraction, ok := mcvRemainder(input.MCV, distinct, nonNull); ok {
				return SelectivityEstimate{Fraction: fraction, Source: SelectivityMCV, Confidence: analysis.ConfidenceMedium, Reason: "remaining non-MCV probability mass distributed by pg_stats n_distinct"}
			}
			return SelectivityEstimate{Fraction: clampFraction(nonNull / distinct), Source: SelectivityNDV, Confidence: analysis.ConfidenceMedium, Reason: "pg_stats n_distinct and null fraction"}
		}
		return SelectivityEstimate{Fraction: 0.005, Source: SelectivityFallback, Confidence: analysis.ConfidenceLow, Reason: "PostgreSQL DEFAULT_EQ_SEL; column statistics unavailable"}
	}
	return SelectivityEstimate{Fraction: 1.0 / 3.0, Source: SelectivityFallback, Confidence: analysis.ConfidenceLow, Reason: "PostgreSQL DEFAULT_INEQ_SEL; usable histogram unavailable"}
}

func mcvRemainder(entries []MCVEntry, distinct, nonNull float64) (float64, bool) {
	if len(entries) == 0 || distinct <= float64(len(entries)) || !validSelectivity(nonNull) {
		return 0, false
	}
	seen := make(map[string]struct{}, len(entries))
	sum := 0.0
	for _, entry := range entries {
		if _, duplicate := seen[entry.Value]; duplicate || !validSelectivity(entry.Frequency) {
			return 0, false
		}
		seen[entry.Value] = struct{}{}
		sum += entry.Frequency
		if !finite(sum) || sum > nonNull {
			return 0, false
		}
	}
	return clampFraction((nonNull - sum) / (distinct - float64(len(entries)))), true
}

func histogramFraction(bounds []float64, value float64, kind PredicateKind) (float64, bool) {
	if len(bounds) < 2 {
		return 0, false
	}
	ordered := append([]float64(nil), bounds...)
	for _, bound := range ordered {
		if math.IsNaN(bound) || math.IsInf(bound, 0) {
			return 0, false
		}
	}
	sort.Float64s(ordered)
	minimum, maximum := ordered[0], ordered[len(ordered)-1]
	if maximum <= minimum {
		return 0, false
	}
	fraction := clampFraction((value - minimum) / (maximum - minimum))
	if kind == PredicateGreaterThan {
		fraction = 1 - fraction
	}
	return fraction, true
}

func absoluteNDistinct(ndistinct, rows float64) float64 {
	if math.IsNaN(ndistinct) || math.IsInf(ndistinct, 0) || math.IsNaN(rows) || math.IsInf(rows, 0) {
		return 0
	}
	if ndistinct > 0 {
		return ndistinct
	}
	if ndistinct < 0 && rows > 0 {
		return -ndistinct * rows
	}
	return 0
}

func validFractionPointer(value *float64) bool {
	return value != nil && validSelectivity(*value)
}

func finite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func clampFraction(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}
