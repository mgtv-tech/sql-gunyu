package internal

import (
	"math"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
)

// SeqScanInput contains the modeled cost_seqscan inputs.
type SeqScanInput struct {
	Relation        RelationStats
	Selectivity     float64
	QualOperators   int
	TargetOperators int
	ParallelWorkers int
}

// BTreeIndexInput contains the modeled cost_index/btcostestimate inputs.
type BTreeIndexInput struct {
	Relation    RelationStats
	Index       IndexStats
	Selectivity float64
	// LoopCount is PostgreSQL's estimate of how many times a parameterized
	// index path is scanned. Values smaller than one are invalid; zero means
	// the ordinary single-scan path for backwards-compatible callers.
	LoopCount       float64
	QualOperators   int
	TargetOperators int
	IndexOnly       bool
	Correlation     float64
	ParallelWorkers int
}

// BitmapHeapInput contains the modeled bitmap index/heap scan inputs.
type BitmapHeapInput struct {
	Relation RelationStats
	Index    IndexStats
	Bitmap   Estimate
	// Selectivity is the final output selectivity after residual heap quals.
	Selectivity float64
	// AccessSelectivity is the bitmap index selectivity that controls heap
	// pages and tuples fetched. Zero preserves the historical behavior and
	// uses Selectivity when no distinct access-path estimate is available.
	AccessSelectivity float64
	QualOperators     int
	Lossy             bool
}

// BitmapIndexInput contains the index-only portion of a bitmap access path.
type BitmapIndexInput struct {
	Index         IndexStats
	RelationRows  float64
	Selectivity   float64
	QualOperators int
}

// BitmapCombineInput contains already-costed bitmap index children and the
// combined selectivity. Lossy bitmap behavior is explicitly not evaluable.
type BitmapCombineInput struct {
	Children     []Estimate
	RelationRows float64
	Selectivity  float64
	Lossy        bool
}

// CostSeqScan models PostgreSQL cost_seqscan for a base relation.
func CostSeqScan(settings Settings, input SeqScanInput) Estimate {
	if !validateSettings(settings) || !validateRelation(input.Relation) || !validSelectivity(input.Selectivity) || input.QualOperators < 0 || input.TargetOperators < 0 || input.ParallelWorkers < 0 {
		return NotEvaluable(PathSeqScan, StatusNotEvaluableStats, "valid relation statistics, planner constants, selectivity, and operator counts are required")
	}
	rows := clampedRows(input.Relation.Tuples, input.Selectivity)
	cpu := input.Relation.Tuples * (settings.CPUTupleCost + float64(input.QualOperators)*settings.CPUOperatorCost)
	cpu += rows * float64(input.TargetOperators) * settings.CPUOperatorCost
	if input.ParallelWorkers > 0 {
		divisor := parallelDivisor(input.ParallelWorkers)
		cpu /= divisor
		rows = math.Max(1, math.Round(rows/divisor))
	}
	total := input.Relation.Pages*settings.SeqPageCost + cpu
	return evaluated(PathSeqScan, 0, total, rows, analysis.ConfidenceHigh, "cost_seqscan simplification using relation pages, tuples, qual CPU, and optional worker divisor")
}

func parallelDivisor(workers int) float64 {
	divisor := float64(workers)
	leaderContribution := 1 - 0.3*float64(workers)
	if leaderContribution > 0 {
		divisor += leaderContribution
	}
	return math.Max(1, divisor)
}

// CostBTreeIndex models PostgreSQL cost_index plus genericcostestimate and
// btcostestimate for one B-tree path.
func CostBTreeIndex(settings Settings, input BTreeIndexInput) Estimate {
	path := PathBTreeIndexScan
	if input.IndexOnly {
		path = PathBTreeIndexOnlyScan
	}
	if input.LoopCount == 0 {
		input.LoopCount = 1
	}
	if !validateSettings(settings) || !validateRelation(input.Relation) || !validateIndex(input.Index) || !validSelectivity(input.Selectivity) || !finiteNonNegative(input.LoopCount) || input.LoopCount < 1 || input.QualOperators < 0 || input.TargetOperators < 0 || input.ParallelWorkers < 0 || !finiteNonNegative(math.Abs(input.Correlation)) || math.Abs(input.Correlation) > 1 {
		return NotEvaluable(path, StatusNotEvaluableStats, "valid relation/index statistics, B-tree inputs, and selectivity are required")
	}
	rows := clampedRows(input.Relation.Tuples, input.Selectivity)
	indexTuples := math.Max(1, math.Round(input.Index.Tuples*input.Selectivity))
	indexPages := math.Max(1, math.Ceil(indexTuples*input.Index.Pages/input.Index.Tuples))
	height := input.Index.TreeHeight
	confidence := analysis.ConfidenceHigh
	if height < 0 {
		height = estimatedTreeHeight(input.Index.Tuples)
		confidence = analysis.ConfidenceMedium
	}
	descent := math.Ceil(math.Log2(math.Max(2, input.Index.Tuples))) * settings.CPUOperatorCost
	descent += float64(height+1) * 50 * settings.CPUOperatorCost
	indexIOPages := indexPages
	if input.LoopCount > 1 {
		indexIOPages = cacheAdjustedPageFetches(indexPages*input.LoopCount, input.Index.Pages, input.Index.Pages, input.Relation.Pages, settings.EffectiveCachePages) / input.LoopCount
	}
	indexCost := indexIOPages*settings.RandomPageCost + indexTuples*(settings.CPUIndexTupleCost+float64(input.QualOperators)*settings.CPUOperatorCost)

	heapPagesMax := math.Min(input.Relation.Pages, math.Max(1, math.Ceil(rows)))
	heapPagesMin := math.Ceil(input.Selectivity * input.Relation.Pages)
	visibleFraction := 0.0
	if input.IndexOnly {
		visibleFraction = clampFraction(input.Relation.AllVisiblePages / math.Max(1, input.Relation.Pages))
	}
	if input.IndexOnly && input.LoopCount == 1 {
		heapPagesMax = math.Ceil(heapPagesMax * (1 - visibleFraction))
		heapPagesMin = math.Ceil(heapPagesMin * (1 - visibleFraction))
	}
	maxIO := heapPagesMax * settings.RandomPageCost
	minIO := 0.0
	if input.LoopCount > 1 {
		maxPages := cacheAdjustedPageFetches(rows*input.LoopCount, input.Relation.Pages, input.Index.Pages, input.Relation.Pages, settings.EffectiveCachePages) / input.LoopCount
		minPages := cacheAdjustedPageFetches(heapPagesMin*input.LoopCount, input.Relation.Pages, input.Index.Pages, input.Relation.Pages, settings.EffectiveCachePages) / input.LoopCount
		if input.IndexOnly {
			maxPages = math.Ceil(maxPages*(1-visibleFraction)*input.LoopCount) / input.LoopCount
			minPages = math.Ceil(minPages*(1-visibleFraction)*input.LoopCount) / input.LoopCount
		}
		maxIO = maxPages * settings.RandomPageCost
		minIO = minPages * settings.RandomPageCost
	} else if heapPagesMin > 0 {
		minIO = settings.RandomPageCost + math.Max(0, heapPagesMin-1)*settings.SeqPageCost
	}
	correlationSquared := input.Correlation * input.Correlation
	heapIO := maxIO + correlationSquared*(minIO-maxIO)
	cpu := rows * settings.CPUTupleCost
	cpu += rows * float64(input.TargetOperators) * settings.CPUOperatorCost
	if input.ParallelWorkers > 0 {
		divisor := parallelDivisor(input.ParallelWorkers)
		cpu /= divisor
		rows = math.Max(1, math.Round(rows/divisor))
	}
	total := descent + indexCost + heapIO + cpu
	reason := "cost_index/genericcostestimate/btcostestimate simplification; cache competition and AM internals are conservative"
	if input.LoopCount > 1 {
		reason = "loop-count-aware cost_index/genericcostestimate/btcostestimate simplification with Mackert-Lohman page-fetch amortization"
	}
	return evaluated(path, descent, total, rows, confidence, reason)
}

// cacheAdjustedPageFetches mirrors PostgreSQL's Mackert-Lohman approximation
// used by index_pages_fetched. totalTablePages is the known table working set;
// competingIndexPages adds the current index to that cache competition.
func cacheAdjustedPageFetches(fetches, pages, competingIndexPages, totalTablePages, effectiveCachePages float64) float64 {
	if fetches <= 0 {
		return 0
	}
	tablePages := math.Max(1, pages)
	totalPages := math.Max(tablePages, totalTablePages+competingIndexPages)
	cachePages := effectiveCachePages * tablePages / totalPages
	if cachePages <= 1 {
		cachePages = 1
	} else {
		cachePages = math.Ceil(cachePages)
	}
	var fetched float64
	if tablePages <= cachePages {
		fetched = 2 * tablePages * fetches / (2*tablePages + fetches)
		if fetched >= tablePages {
			return tablePages
		}
		return math.Ceil(fetched)
	}
	limit := 2 * tablePages * cachePages / (2*tablePages - cachePages)
	if fetches <= limit {
		fetched = 2 * tablePages * fetches / (2*tablePages + fetches)
	} else {
		fetched = cachePages + (fetches-limit)*(tablePages-cachePages)/tablePages
	}
	return math.Ceil(math.Min(tablePages, fetched))
}

// CostBitmapHeapScan models one B-tree bitmap index followed by a heap scan.
func CostBitmapHeapScan(settings Settings, input BitmapHeapInput) Estimate {
	if input.Lossy {
		return NotEvaluable(PathBitmapHeapScan, StatusNotEvaluableOperator, "lossy PostgreSQL bitmap heap behavior is not modeled")
	}
	if !validateSettings(settings) || !validateRelation(input.Relation) || !validSelectivity(input.Selectivity) || input.QualOperators < 0 {
		return NotEvaluable(PathBitmapHeapScan, StatusNotEvaluableStats, "valid relation/index statistics and bitmap selectivity are required")
	}
	rows := clampedRows(input.Relation.Tuples, input.Selectivity)
	accessSelectivity := input.AccessSelectivity
	if accessSelectivity == 0 {
		accessSelectivity = input.Selectivity
	}
	if !validSelectivity(accessSelectivity) || accessSelectivity < input.Selectivity {
		return NotEvaluable(PathBitmapHeapScan, StatusNotEvaluableStats, "bitmap access selectivity must be valid and cannot be smaller than final output selectivity")
	}
	accessRows := clampedRows(input.Relation.Tuples, accessSelectivity)
	indexCost := 0.0
	confidence := analysis.ConfidenceMedium
	if input.Bitmap.Status != "" {
		if input.Bitmap.Status != StatusEvaluable {
			return NotEvaluable(PathBitmapHeapScan, input.Bitmap.Status, "bitmap index tree is not evaluable: "+input.Bitmap.Reason)
		}
		indexCost = input.Bitmap.TotalCost
		confidence = lowerConfidence(confidence, input.Bitmap.Confidence)
	} else {
		if !validateIndex(input.Index) {
			return NotEvaluable(PathBitmapHeapScan, StatusNotEvaluableStats, "valid relation/index statistics and bitmap selectivity are required")
		}
		bitmap := CostBitmapIndex(settings, BitmapIndexInput{Index: input.Index, RelationRows: input.Relation.Tuples, Selectivity: input.Selectivity, QualOperators: input.QualOperators})
		if bitmap.Status != StatusEvaluable {
			return NotEvaluable(PathBitmapHeapScan, bitmap.Status, bitmap.Reason)
		}
		indexCost = bitmap.TotalCost
		confidence = lowerConfidence(confidence, bitmap.Confidence)
	}
	heapPages := math.Min(input.Relation.Pages, math.Max(1, math.Ceil(accessRows)))
	if bitmapEstimatedLossyPages(settings.WorkMemBytes, heapPages) > 0 {
		return NotEvaluable(PathBitmapHeapScan, StatusNotEvaluableOperator, "PostgreSQL planner inputs indicate estimated lossy bitmap heap pages under work_mem; lossy recheck cost is not modeled")
	}
	costPerPage := settings.RandomPageCost
	if heapPages >= 2 {
		costPerPage -= (settings.RandomPageCost - settings.SeqPageCost) * math.Sqrt(heapPages/math.Max(1, input.Relation.Pages))
	}
	total := indexCost + heapPages*costPerPage + accessRows*(settings.CPUTupleCost+float64(input.QualOperators)*settings.CPUOperatorCost)
	return evaluated(PathBitmapHeapScan, indexCost, total, rows, confidence, "cost_bitmap_heap_scan interpolation using distinct bitmap-access and final-output selectivity; lossy bitmap memory behavior is not modeled")
}

// bitmapEstimatedLossyPages mirrors PostgreSQL's cost_bitmap_heap_scan
// capacity boundary for the standard 64-bit, 8 KiB-page PostgreSQL 16/17
// layout. One TID bitmap entry consumes 64 bytes: one PagetableEntry plus the
// two pointer arrays used during iteration. This is a planning-risk estimate;
// actual exact/lossy block counts remain execution-time evidence.
func bitmapEstimatedLossyPages(workMemBytes, heapPages float64) float64 {
	if !finiteNonNegative(workMemBytes) || !finiteNonNegative(heapPages) || heapPages == 0 {
		return 0
	}
	maxEntries := math.Max(16, math.Floor(workMemBytes/64))
	if maxEntries >= heapPages {
		return 0
	}
	return math.Max(0, heapPages-maxEntries/2)
}

// CostBitmapIndex models the index-page and tuple work that produces a bitmap
// before heap access or BitmapAnd/BitmapOr combination.
func CostBitmapIndex(settings Settings, input BitmapIndexInput) Estimate {
	if !validateSettings(settings) || !validateIndex(input.Index) || !finiteNonNegative(input.RelationRows) || input.RelationRows <= 0 || !validSelectivity(input.Selectivity) || input.QualOperators < 0 {
		return NotEvaluable(PathBitmapIndexScan, StatusNotEvaluableStats, "valid bitmap index statistics, relation rows, and selectivity are required")
	}
	rows := clampedRows(input.RelationRows, input.Selectivity)
	indexTuples := math.Max(1, math.Round(input.Index.Tuples*input.Selectivity))
	indexPages := math.Max(1, math.Ceil(indexTuples*input.Index.Pages/input.Index.Tuples))
	total := indexPages*settings.RandomPageCost + indexTuples*(settings.CPUIndexTupleCost+float64(input.QualOperators)*settings.CPUOperatorCost)
	total += 0.1 * settings.CPUOperatorCost * rows
	return evaluated(PathBitmapIndexScan, 0, total, rows, analysis.ConfidenceMedium, "PostgreSQL bitmap index path simplification")
}

// CostBitmapAnd combines two or more bitmap index paths by intersection.
func CostBitmapAnd(settings Settings, input BitmapCombineInput) Estimate {
	return costBitmapCombine(settings, PathBitmapAnd, input)
}

// CostBitmapOr combines two or more bitmap index paths by union.
func CostBitmapOr(settings Settings, input BitmapCombineInput) Estimate {
	return costBitmapCombine(settings, PathBitmapOr, input)
}

func costBitmapCombine(settings Settings, path PathType, input BitmapCombineInput) Estimate {
	if input.Lossy {
		return NotEvaluable(path, StatusNotEvaluableOperator, "lossy PostgreSQL bitmap memory behavior is not modeled")
	}
	if !validateSettings(settings) || len(input.Children) < 2 || !finiteNonNegative(input.RelationRows) || input.RelationRows <= 0 || !validSelectivity(input.Selectivity) {
		return NotEvaluable(path, StatusNotEvaluableStats, "bitmap combination requires two complete index paths, relation rows, and selectivity")
	}
	total := 0.0
	confidence := analysis.ConfidenceHigh
	for _, child := range input.Children {
		if child.Status != StatusEvaluable {
			return NotEvaluable(path, child.Status, "bitmap child is not evaluable: "+child.Reason)
		}
		if !finiteNonNegative(child.TotalCost) || !finiteNonNegative(child.Rows) {
			return NotEvaluable(path, StatusNotEvaluableStats, "bitmap child cost or rows are invalid")
		}
		total += child.TotalCost
		confidence = lowerConfidence(confidence, child.Confidence)
	}
	rows := clampedRows(input.RelationRows, input.Selectivity)
	total += rows * float64(len(input.Children)-1) * settings.CPUOperatorCost
	return evaluated(path, total, total, rows, confidence, "PostgreSQL bitmap index combination CPU simplification")
}

func estimatedTreeHeight(tuples float64) int {
	if tuples <= 1 {
		return 0
	}
	return max(0, int(math.Ceil(math.Log(tuples)/math.Log(100)))-1)
}
