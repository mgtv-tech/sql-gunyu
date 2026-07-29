// Package internal implements sql-gunyu's PostgreSQL-only internal cost
// model. Its estimates are comparable only within one complete PostgreSQL
// internal model identity; they are neither execution time nor native planner
// cost.
package internal

import (
	"math"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
)

// Status describes whether a cost is safe to use in a comparison.
type Status string

const (
	// StatusEvaluable identifies a modeled path with sufficient inputs.
	StatusEvaluable Status = "EVALUABLE"
	// StatusNotEvaluableStats identifies missing or invalid statistics.
	StatusNotEvaluableStats Status = "NOT_EVALUABLE_STATS"
	// StatusNotEvaluableOperator identifies an unsupported physical operator.
	StatusNotEvaluableOperator Status = "NOT_EVALUABLE_OPERATOR"
	// StatusNotEvaluableOverflow identifies unsafe numeric computation.
	StatusNotEvaluableOverflow Status = "NOT_EVALUABLE_OVERFLOW"
)

// PathType identifies a PostgreSQL internal physical path.
type PathType string

const (
	PathSeqScan            PathType = "SEQ_SCAN"
	PathBTreeIndexScan     PathType = "BTREE_INDEX_SCAN"
	PathBTreeIndexOnlyScan PathType = "BTREE_INDEX_ONLY_SCAN"
	PathBitmapHeapScan     PathType = "BITMAP_HEAP_SCAN"
	PathBitmapIndexScan    PathType = "BITMAP_INDEX_SCAN"
	PathBitmapAnd          PathType = "BITMAP_AND"
	PathBitmapOr           PathType = "BITMAP_OR"
	PathNestedLoop         PathType = "NESTED_LOOP"
	PathHashJoin           PathType = "HASH_JOIN"
	PathMergeJoin          PathType = "MERGE_JOIN"
	PathSort               PathType = "SORT"
	PathIncrementalSort    PathType = "INCREMENTAL_SORT"
	PathAggregate          PathType = "AGGREGATE"
	PathMaterialize        PathType = "MATERIALIZE"
	PathMergeAppend        PathType = "MERGE_APPEND"
)

// Settings is the subset of PostgreSQL planner constants consumed by the
// first internal model revision.
type Settings struct {
	SeqPageCost           float64
	RandomPageCost        float64
	CPUTupleCost          float64
	CPUIndexTupleCost     float64
	CPUOperatorCost       float64
	EffectiveCachePages   float64
	WorkMemBytes          float64
	ParallelSetupCost     float64
	ParallelTupleCost     float64
	MinParallelIndexPages float64
}

// DefaultSettings returns PostgreSQL 16/17 default planner cost constants.
func DefaultSettings() Settings {
	return Settings{
		SeqPageCost: 1, RandomPageCost: 4, CPUTupleCost: 0.01,
		CPUIndexTupleCost: 0.005, CPUOperatorCost: 0.0025,
		EffectiveCachePages: 524288, WorkMemBytes: 4 * 1024 * 1024,
		ParallelSetupCost: 1000, ParallelTupleCost: 0.1,
		MinParallelIndexPages: 64,
	}
}

// RelationStats contains planner catalog statistics for one relation.
type RelationStats struct {
	Pages           float64 `json:"pages"`
	Tuples          float64 `json:"tuples"`
	AllVisiblePages float64 `json:"all_visible_pages"`
}

// IndexStats contains B-tree catalog statistics. TreeHeight is the B-tree
// metapage level; -1 requests a size-based conservative estimate.
type IndexStats struct {
	Pages      float64 `json:"pages"`
	Tuples     float64 `json:"tuples"`
	TreeHeight int     `json:"tree_height"`
}

// Estimate is one local or whole-query estimate in the internal cost unit.
type Estimate struct {
	Path        PathType
	Status      Status
	StartupCost float64
	TotalCost   float64
	Rows        float64
	Confidence  analysis.Confidence
	Reason      string
}

// NotEvaluable constructs a finite, canonical unavailable estimate.
func NotEvaluable(path PathType, status Status, reason string) Estimate {
	if status == "" || status == StatusEvaluable {
		status = StatusNotEvaluableOperator
	}
	return Estimate{Path: path, Status: status, Confidence: analysis.ConfidenceLow, Reason: reason}
}

func evaluated(path PathType, startup, total, rows float64, confidence analysis.Confidence, reason string) Estimate {
	if !finiteNonNegative(startup) || !finiteNonNegative(total) || !finiteNonNegative(rows) || total < startup {
		return NotEvaluable(path, StatusNotEvaluableOverflow, "cost arithmetic produced a non-finite, negative, or inconsistent result")
	}
	if confidence == "" {
		confidence = analysis.ConfidenceMedium
	}
	return Estimate{Path: path, Status: StatusEvaluable, StartupCost: startup, TotalCost: total, Rows: rows, Confidence: confidence, Reason: reason}
}

func validateSettings(settings Settings) bool {
	values := []float64{
		settings.SeqPageCost, settings.RandomPageCost, settings.CPUTupleCost,
		settings.CPUIndexTupleCost, settings.CPUOperatorCost,
		settings.EffectiveCachePages, settings.WorkMemBytes,
		settings.ParallelSetupCost, settings.ParallelTupleCost,
		settings.MinParallelIndexPages,
	}
	for _, value := range values {
		if !finiteNonNegative(value) {
			return false
		}
	}
	return true
}

func validateRelation(stats RelationStats) bool {
	return finiteNonNegative(stats.Pages) && finiteNonNegative(stats.Tuples) &&
		finiteNonNegative(stats.AllVisiblePages) && stats.Tuples > 0 &&
		stats.AllVisiblePages <= math.Max(1, stats.Pages)
}

func validateIndex(stats IndexStats) bool {
	return finiteNonNegative(stats.Pages) && finiteNonNegative(stats.Tuples) &&
		stats.Pages > 0 && stats.Tuples > 0 && stats.TreeHeight >= -1
}

func validSelectivity(value float64) bool {
	return finiteNonNegative(value) && value <= 1
}

func finiteNonNegative(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0
}

func clampedRows(tuples, selectivity float64) float64 {
	rows := math.Round(tuples * selectivity)
	if rows < 1 {
		return 1
	}
	if rows > tuples {
		return tuples
	}
	return rows
}

func lowerConfidence(left, right analysis.Confidence) analysis.Confidence {
	rank := func(value analysis.Confidence) int {
		switch value {
		case analysis.ConfidenceHigh:
			return 3
		case analysis.ConfidenceMedium:
			return 2
		default:
			return 1
		}
	}
	if rank(left) <= rank(right) {
		return left
	}
	return right
}
