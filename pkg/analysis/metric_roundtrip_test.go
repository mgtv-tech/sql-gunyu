package analysis

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"
)

func TestMetricDifferenceStorageRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		baseline, candidate, delta float64
		valid                      bool
	}{
		{"exact improvement", 100, 75, -25, true},
		{"exact regression", 75, 100, 25, true},
		{"one ULP storage drift", 104207.2, 476.71085131717291, -103730.48914868284, true},
		{"two ULP storage drift", 104207.2, 0.35045892042071836, -104206.8495410796, true},
		{"opposite rounding direction", 12434.2, 48.8, -12385.4, true},
		{"zero baseline", 0, 10, 10, true},
		{"zero difference", 100, 100, 0, true},
		{"four ULP boundary", 100, 75, -25 + 4*(100-math.Nextafter(100, 0)), true},
		{"outside ULP boundary", 100, 75, -25 + 5*(100-math.Nextafter(100, 0)), false},
		{"materially incorrect delta", 100, 75, -24.99, false},
		{"tiny values have no absolute tolerance floor", 1e-200, 5e-201, -4e-201, false},
		{"invented change at equality", 100, 100, 1e-15, false},
		{"lost change", 100, math.Nextafter(100, 0), 0, false},
		{"wrong sign under cancellation", 100, math.Nextafter(100, 0), 1e-15, false},
		{"subnormal exact", 2 * math.SmallestNonzeroFloat64, math.SmallestNonzeroFloat64, -math.SmallestNonzeroFloat64, true},
		{"largest finite exact", math.MaxFloat64, 0, -math.MaxFloat64, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, kind := range []string{"MODEL_COST", "NATIVE_PLANNER_COST", "ESTIMATED_ROWS_EXAMINED"} {
				m, e := roundTripMetric(tc.baseline, tc.candidate, tc.delta, kind)
				raw, err := json.Marshal(m)
				if err != nil {
					t.Fatal(err)
				}
				var restored MetricComparison
				if err := json.Unmarshal(raw, &restored); err != nil {
					t.Fatal(err)
				}
				err = validateMetric(restored, e)
				if (err == nil) != tc.valid {
					t.Fatalf("%s: valid=%v, error=%v", kind, tc.valid, err)
				}
				if !reflect.DeepEqual(restored, m) {
					t.Fatal("validation changed recorded metrics")
				}
			}
		})
	}
}

func TestMetricDifferenceRejectsNonFiniteAndMissingValues(t *testing.T) {
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		for _, field := range []string{"baseline", "candidate", "delta"} {
			m, e := roundTripMetric(100, 75, -25, "MODEL_COST")
			switch field {
			case "baseline":
				*m.Baseline = value
				e.Baseline.Plan.Summary.TotalCost = value
			case "candidate":
				*m.Candidate = value
				e.Candidate.Plan.Summary.TotalCost = value
			case "delta":
				*m.AbsoluteChange = value
			}
			if err := validateMetric(m, e); err == nil {
				t.Fatalf("accepted non-finite %s", field)
			}
		}
	}
	for _, field := range []string{"baseline", "candidate", "delta"} {
		m, e := roundTripMetric(100, 75, -25, "MODEL_COST")
		switch field {
		case "baseline":
			m.Baseline = nil
		case "candidate":
			m.Candidate = nil
		case "delta":
			m.AbsoluteChange = nil
		}
		if err := validateMetric(m, e); err == nil {
			t.Fatalf("accepted missing %s", field)
		}
	}
}

func roundTripMetric(baseline, candidate, delta float64, kind string) (MetricComparison, EvaluationReport) {
	m := MetricComparison{Metric: kind, Unit: "WORK_UNITS", Scope: BenefitScope{Kind: "WHOLE_QUERY"}, Status: "COMPARABLE", Baseline: &baseline, Candidate: &candidate, AbsoluteChange: &delta}
	e := EvaluationReport{ID: "round-trip-evaluation", Baseline: &EvaluationAlternative{Plan: &EstimatedPlan{Summary: PlanSummary{TotalCost: baseline, RowsExamined: &baseline}}}, Candidate: &EvaluationAlternative{Plan: &EstimatedPlan{Summary: PlanSummary{TotalCost: candidate, RowsExamined: &candidate}}}}
	e.Baseline.Context.ModelIdentity.Unit = m.Unit
	if kind == "NATIVE_PLANNER_COST" {
		e.Baseline.Context.Provider = CostProviderPostgreSQLNativeHypoPG
	}
	if kind == "ESTIMATED_ROWS_EXAMINED" {
		m.Unit = "ROWS"
	}
	if baseline == 0 {
		m.ReasonCode = "ZERO_BASELINE"
	}
	return m, e
}
