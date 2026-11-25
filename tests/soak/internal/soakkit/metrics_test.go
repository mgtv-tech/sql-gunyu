//go:build soak

package soakkit

import (
	"math"
	"testing"
)

func TestRegression(t *testing.T) {
	s, r := Regression([]float64{0, 1800, 3600, 5400}, []float64{100, 105, 110, 115})
	if math.Abs(s-10) > 1e-9 || math.Abs(r-1) > 1e-9 {
		t.Fatalf("slope=%v r2=%v", s, r)
	}
	s, r = Regression([]float64{0, 1, 2}, []float64{5, 5, 5})
	if s != 0 || r != 0 {
		t.Fatal(s, r)
	}
}
func TestHistogram(t *testing.T) {
	var h Histogram
	for i := 0; i < 100; i++ {
		h.Add(float64(i + 1))
	}
	s := h.Summary()
	if s["p50"] < 50 || s["p50"] > 50.6 || s["p99"] < 99 || s["p99"] > 100.1 || s["max"] != 100 {
		t.Fatal(s)
	}
	var empty Histogram
	if empty.Summary()["count"] != 0 {
		t.Fatal("empty")
	}
}
