package internal

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type accessGolden struct {
	Name          string        `json:"name"`
	Path          PathType      `json:"path"`
	Relation      RelationStats `json:"relation"`
	Index         IndexStats    `json:"index"`
	Selectivity   float64       `json:"selectivity"`
	QualOperators int           `json:"qual_operators"`
	WantStartup   float64       `json:"want_startup"`
	WantTotal     float64       `json:"want_total"`
	WantRows      float64       `json:"want_rows"`
	WantStatus    Status        `json:"want_status"`
}

func TestAccessPathGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "access_paths.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []accessGolden
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, test := range cases {
		t.Run(test.Name, func(t *testing.T) {
			var got Estimate
			switch test.Path {
			case PathSeqScan:
				got = CostSeqScan(DefaultSettings(), SeqScanInput{Relation: test.Relation, Selectivity: test.Selectivity, QualOperators: test.QualOperators})
			case PathBTreeIndexScan, PathBTreeIndexOnlyScan:
				got = CostBTreeIndex(DefaultSettings(), BTreeIndexInput{Relation: test.Relation, Index: test.Index, Selectivity: test.Selectivity, QualOperators: test.QualOperators, IndexOnly: test.Path == PathBTreeIndexOnlyScan})
			default:
				t.Fatalf("unsupported golden path %s", test.Path)
			}
			if got.Status != test.WantStatus || !near(got.StartupCost, test.WantStartup) || !near(got.TotalCost, test.WantTotal) || !near(got.Rows, test.WantRows) {
				t.Fatalf("want startup=%g total=%g rows=%g status=%s; got %#v", test.WantStartup, test.WantTotal, test.WantRows, test.WantStatus, got)
			}
		})
	}
}

func TestCostGuardsNeverReturnNaNInfNegativeOrOverflow(t *testing.T) {
	bad := []float64{math.NaN(), math.Inf(1), math.Inf(-1), -1, math.MaxFloat64}
	for _, value := range bad {
		estimates := []Estimate{
			CostSeqScan(DefaultSettings(), SeqScanInput{Relation: RelationStats{Pages: value, Tuples: value}, Selectivity: value, QualOperators: -1}),
			CostBTreeIndex(DefaultSettings(), BTreeIndexInput{Relation: RelationStats{Pages: value, Tuples: value}, Index: IndexStats{Pages: value, Tuples: value, TreeHeight: -1}, Selectivity: value}),
			CostBitmapHeapScan(DefaultSettings(), BitmapHeapInput{Relation: RelationStats{Pages: value, Tuples: value}, Index: IndexStats{Pages: value, Tuples: value}, Selectivity: value}),
		}
		for _, estimate := range estimates {
			if estimate.Status == StatusEvaluable || !finiteNonNegative(estimate.StartupCost) || !finiteNonNegative(estimate.TotalCost) || !finiteNonNegative(estimate.Rows) {
				t.Fatalf("invalid input %v produced unsafe estimate %#v", value, estimate)
			}
		}
	}
}

func TestMissingStatsAndUnsupportedAccessAreExplicit(t *testing.T) {
	missing := CostSeqScan(DefaultSettings(), SeqScanInput{})
	if missing.Status != StatusNotEvaluableStats || missing.Reason == "" {
		t.Fatalf("missing stats=%#v", missing)
	}
	unsupported := NotEvaluable(PathType("CUSTOM_SCAN"), StatusNotEvaluableOperator, "custom access method")
	if unsupported.Status != StatusNotEvaluableOperator || unsupported.Reason == "" {
		t.Fatalf("unsupported=%#v", unsupported)
	}
}

func TestParallelSeqScanUsesPostgreSQLLeaderParticipationDivisor(t *testing.T) {
	got := CostSeqScan(DefaultSettings(), SeqScanInput{
		Relation: RelationStats{Pages: 30693, Tuples: 2000000},
		// One hundred logical matches become about 42 rows per worker when
		// two workers and the leader participate: divisor = 2.4.
		Selectivity: 100.0 / 2000000, QualOperators: 1, ParallelWorkers: 2,
	})
	wantTotal := 30693.0 + 2000000.0*(0.01+0.0025)/2.4
	if got.Status != StatusEvaluable || !near(got.TotalCost, wantTotal) || got.Rows != 42 {
		t.Fatalf("parallel Seq Scan=%#v want total=%g rows=42", got, wantTotal)
	}
}

func TestParallelBTreeDividesHeapTupleCPUButNotIndexAMCost(t *testing.T) {
	input := BTreeIndexInput{
		Relation:    RelationStats{Pages: 111111, Tuples: 5000000, AllVisiblePages: 111111},
		Index:       IndexStats{Pages: 13565, Tuples: 5000000, TreeHeight: -1},
		Selectivity: 1, QualOperators: 1, IndexOnly: true,
	}
	serial := CostBTreeIndex(DefaultSettings(), input)
	input.ParallelWorkers = 2
	parallel := CostBTreeIndex(DefaultSettings(), input)
	wantReduction := 5000000.0 * 0.01 * (1 - 1/2.4)
	if serial.Status != StatusEvaluable || parallel.Status != StatusEvaluable ||
		!near(serial.TotalCost-parallel.TotalCost, wantReduction) || parallel.Rows != 2083333 {
		t.Fatalf("serial=%#v parallel=%#v want reduction=%g rows=2083333", serial, parallel, wantReduction)
	}
}

func TestBTreeLoopCountAmortizesRepeatedHeapAndIndexPageFetches(t *testing.T) {
	settings := DefaultSettings()
	input := BTreeIndexInput{
		Relation:    RelationStats{Pages: 2000, Tuples: 100000},
		Index:       IndexStats{Pages: 273, Tuples: 100000, TreeHeight: -1},
		Selectivity: 0.0001, QualOperators: 1, Correlation: 0.1,
	}
	cold := CostBTreeIndex(settings, input)
	input.LoopCount = 10000
	repeated := CostBTreeIndex(settings, input)
	if cold.Status != StatusEvaluable || repeated.Status != StatusEvaluable {
		t.Fatalf("cold=%#v repeated=%#v", cold, repeated)
	}
	if repeated.TotalCost >= cold.TotalCost/4 {
		t.Fatalf("loop-count-aware probe did not amortize cacheable page fetches: cold=%#v repeated=%#v", cold, repeated)
	}
	if repeated.TotalCost <= repeated.StartupCost || repeated.Rows != cold.Rows {
		t.Fatalf("loop-count-aware probe lost mandatory CPU/startup or rows: cold=%#v repeated=%#v", cold, repeated)
	}
}

func TestBitmapHeapScanRejectsPlannerEstimatedLossyWorkMem(t *testing.T) {
	input := BitmapHeapInput{
		Relation:      RelationStats{Pages: 1031, Tuples: 100000},
		Index:         IndexStats{Pages: 86, Tuples: 100000, TreeHeight: 2},
		Selectivity:   0.9,
		QualOperators: 2,
	}

	defaultWorkMem := CostBitmapHeapScan(DefaultSettings(), input)
	if defaultWorkMem.Status != StatusEvaluable {
		t.Fatalf("default work_mem bitmap should remain evaluable: %#v", defaultWorkMem)
	}

	constrained := DefaultSettings()
	constrained.WorkMemBytes = 64 * 1024
	lossy := CostBitmapHeapScan(constrained, input)
	if lossy.Status != StatusNotEvaluableOperator || !strings.Contains(lossy.Reason, "estimated lossy") {
		t.Fatalf("constrained bitmap was not explicitly degraded: %#v", lossy)
	}
}

func TestBitmapHeapScanUsesAccessSelectivityBeforeResidualFilter(t *testing.T) {
	input := BitmapHeapInput{
		Relation:          RelationStats{Pages: 1000, Tuples: 100000},
		Index:             IndexStats{Pages: 100, Tuples: 100000, TreeHeight: 2},
		Selectivity:       0.005,
		AccessSelectivity: 0.5,
		QualOperators:     2,
	}
	withResidual := CostBitmapHeapScan(DefaultSettings(), input)
	withoutDistinctAccess := input
	withoutDistinctAccess.AccessSelectivity = 0
	legacy := CostBitmapHeapScan(DefaultSettings(), withoutDistinctAccess)
	if withResidual.Status != StatusEvaluable || withResidual.Rows != 500 || legacy.Status != StatusEvaluable || withResidual.TotalCost <= legacy.TotalCost {
		t.Fatalf("bitmap access/output selectivity was not separated: access=%#v legacy=%#v", withResidual, legacy)
	}

	invalid := input
	invalid.AccessSelectivity = 0.001
	if got := CostBitmapHeapScan(DefaultSettings(), invalid); got.Status != StatusNotEvaluableStats {
		t.Fatalf("access selectivity below output was accepted: %#v", got)
	}
}

func near(left, right float64) bool { return math.Abs(left-right) <= 1e-6 }
