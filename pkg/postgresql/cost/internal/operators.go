package internal

import (
	"math"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
)

// JoinInput contains two complete input paths and a join selectivity.
type JoinInput struct {
	Outer         Estimate
	Inner         Estimate
	Selectivity   float64
	QualOperators int
	Kind          JoinKind
	OutputRows    float64
	// ParameterizedInner means each outer tuple supplies a new inner index
	// parameter, so the inner startup and run cost are both paid per rescan.
	ParameterizedInner bool
}

// JoinKind identifies PostgreSQL logical row-preservation semantics.
type JoinKind string

const (
	JoinInner JoinKind = "INNER"
	JoinLeft  JoinKind = "LEFT"
	JoinRight JoinKind = "RIGHT"
	JoinFull  JoinKind = "FULL"
	JoinSemi  JoinKind = "SEMI"
	JoinAnti  JoinKind = "ANTI"
)

// SortInput contains a complete input path and sort shape.
type SortInput struct {
	Input           Estimate
	Width           float64
	KeyCount        int
	PresortedGroups float64
	// LimitRows selects PostgreSQL's bounded-heap sort shape when fewer than
	// half of the input tuples are required. Zero means an unbounded sort.
	LimitRows float64
}

// MergeAppendInput contains the summed cost of already ordered child streams.
type MergeAppendInput struct {
	Input   Estimate
	Streams int
}

// AggregateStrategy identifies the first aggregate cost families.
type AggregateStrategy string

const (
	AggregatePlain  AggregateStrategy = "PLAIN"
	AggregateSorted AggregateStrategy = "SORTED"
	AggregateHash   AggregateStrategy = "HASH"
)

// AggregateInput contains a complete input path and aggregate shape.
type AggregateInput struct {
	Input               Estimate
	Strategy            AggregateStrategy
	GroupColumns        int
	Groups              float64
	TransitionOperators int
	FinalOperators      int
	Width               float64
}

// CostNestedLoop models repeated inner execution and join-qual CPU.
func CostNestedLoop(settings Settings, input JoinInput) Estimate {
	if unavailable := validateJoin(settings, PathNestedLoop, input); unavailable != nil {
		return *unavailable
	}
	rows := joinRows(input)
	startup := input.Outer.StartupCost + input.Inner.StartupCost
	innerRescanRunCost := math.Max(0, input.Inner.TotalCost-input.Inner.StartupCost)
	if input.Inner.Path == PathMaterialize {
		innerRescanRunCost = input.Inner.Rows * settings.CPUOperatorCost
	} else if input.ParameterizedInner {
		innerRescanRunCost = input.Inner.TotalCost
	}
	total := input.Outer.TotalCost + input.Inner.TotalCost
	total += math.Max(0, input.Outer.Rows-1) * innerRescanRunCost
	processedRows := input.Outer.Rows * input.Inner.Rows
	if input.Kind == JoinSemi || input.Kind == JoinAnti {
		processedRows = math.Max(rows, input.Outer.Rows)
	}
	total += processedRows * float64(input.QualOperators) * settings.CPUOperatorCost
	total += processedRows * settings.CPUTupleCost
	return evaluated(PathNestedLoop, startup, total, rows, lowerConfidence(input.Outer.Confidence, input.Inner.Confidence), "initial/final cost_nestloop simplification")
}

// CostHashJoin models an in-memory hash join. Spill-dependent cases are
// conservatively medium confidence.
func CostHashJoin(settings Settings, input JoinInput) Estimate {
	if unavailable := validateJoin(settings, PathHashJoin, input); unavailable != nil {
		return *unavailable
	}
	rows := joinRows(input)
	startup := input.Inner.TotalCost + input.Inner.Rows*(settings.CPUOperatorCost+settings.CPUTupleCost)
	total := input.Outer.TotalCost + startup
	total += input.Outer.Rows*float64(input.QualOperators)*settings.CPUOperatorCost + rows*settings.CPUTupleCost
	confidence := lowerConfidence(input.Outer.Confidence, input.Inner.Confidence)
	if confidence == analysis.ConfidenceHigh {
		confidence = analysis.ConfidenceMedium
	}
	return evaluated(PathHashJoin, startup, total, rows, confidence, "initial/final cost_hashjoin in-memory simplification; batch spill is not modeled")
}

// CostMergeJoin models already-sorted inputs. Sort costs must be supplied as
// part of the input estimates when required.
func CostMergeJoin(settings Settings, input JoinInput) Estimate {
	if unavailable := validateJoin(settings, PathMergeJoin, input); unavailable != nil {
		return *unavailable
	}
	rows := joinRows(input)
	startup := input.Outer.StartupCost + input.Inner.StartupCost
	total := input.Outer.TotalCost + input.Inner.TotalCost
	total += (input.Outer.Rows+input.Inner.Rows)*float64(input.QualOperators)*settings.CPUOperatorCost + rows*settings.CPUTupleCost
	return evaluated(PathMergeJoin, startup, total, rows, lowerConfidence(input.Outer.Confidence, input.Inner.Confidence), "initial/final cost_mergejoin simplification for sorted inputs")
}

// CostMergeAppend models PostgreSQL's binary-heap merge and Append tuple
// management overhead on top of already ordered child paths.
func CostMergeAppend(settings Settings, input MergeAppendInput) Estimate {
	if input.Input.Status != StatusEvaluable {
		return NotEvaluable(PathMergeAppend, input.Input.Status, "Merge Append input is not evaluable: "+input.Input.Reason)
	}
	if !validateSettings(settings) || input.Streams <= 0 || !finiteNonNegative(input.Input.Rows) {
		return NotEvaluable(PathMergeAppend, StatusNotEvaluableStats, "Merge Append requires valid settings and at least one ordered stream")
	}
	streams := math.Max(2, float64(input.Streams))
	logStreams := math.Log2(streams)
	comparisonCost := 2 * settings.CPUOperatorCost
	startupOverhead := comparisonCost * streams * logStreams
	runOverhead := input.Input.Rows * comparisonCost * logStreams
	runOverhead += input.Input.Rows * settings.CPUTupleCost * 0.5
	return evaluated(PathMergeAppend, input.Input.StartupCost+startupOverhead,
		input.Input.TotalCost+startupOverhead+runOverhead, input.Input.Rows, input.Input.Confidence,
		"cost_merge_append binary-heap comparisons and tuple management")
}

func validateJoin(settings Settings, path PathType, input JoinInput) *Estimate {
	if input.Outer.Status != StatusEvaluable {
		result := NotEvaluable(path, input.Outer.Status, "outer path is not evaluable: "+input.Outer.Reason)
		return &result
	}
	if input.Inner.Status != StatusEvaluable {
		result := NotEvaluable(path, input.Inner.Status, "inner path is not evaluable: "+input.Inner.Reason)
		return &result
	}
	if !validateSettings(settings) || !validSelectivity(input.Selectivity) || input.QualOperators < 0 || !finiteNonNegative(input.Outer.Rows) || !finiteNonNegative(input.Inner.Rows) || !finiteNonNegative(input.OutputRows) {
		result := NotEvaluable(path, StatusNotEvaluableStats, "valid join inputs and selectivity are required")
		return &result
	}
	if !validJoinKind(input.Kind) {
		result := NotEvaluable(path, StatusNotEvaluableOperator, "PostgreSQL join kind is unsupported")
		return &result
	}
	return nil
}

func validJoinKind(kind JoinKind) bool {
	switch kind {
	case "", JoinInner, JoinLeft, JoinRight, JoinFull, JoinSemi, JoinAnti:
		return true
	default:
		return false
	}
}

func joinRows(input JoinInput) float64 {
	rows := clampedRows(input.Outer.Rows*input.Inner.Rows, input.Selectivity)
	if input.OutputRows > 0 {
		rows = input.OutputRows
	}
	switch input.Kind {
	case JoinLeft:
		rows = math.Max(rows, input.Outer.Rows)
	case JoinRight:
		rows = math.Max(rows, input.Inner.Rows)
	case JoinFull:
		rows = math.Max(rows, math.Max(input.Outer.Rows, input.Inner.Rows))
	case JoinSemi, JoinAnti:
		rows = math.Min(rows, input.Outer.Rows)
	}
	return rows
}

// CostSort models an in-memory or external comparison sort.
func CostSort(settings Settings, input SortInput) Estimate {
	path := PathSort
	if input.PresortedGroups > 1 {
		path = PathIncrementalSort
	}
	if input.Input.Status != StatusEvaluable {
		return NotEvaluable(path, input.Input.Status, "sort input is not evaluable: "+input.Input.Reason)
	}
	if !validateSettings(settings) || !finiteNonNegative(input.Width) || input.Width <= 0 || input.KeyCount <= 0 || !finiteNonNegative(input.PresortedGroups) || !finiteNonNegative(input.LimitRows) {
		return NotEvaluable(path, StatusNotEvaluableStats, "valid sort width, key count, and planner settings are required")
	}
	tuples := math.Max(2, input.Input.Rows)
	groups := math.Max(1, input.PresortedGroups)
	tuplesPerGroup := math.Max(2, tuples/groups)
	outputTuples := tuples
	comparisonTuples := tuplesPerGroup
	if input.LimitRows > 0 && tuples > 2*input.LimitRows {
		outputTuples = input.LimitRows
		comparisonTuples = math.Max(2, 2*input.LimitRows/groups)
	}
	comparisonCPU := 2 * groups * tuplesPerGroup * math.Log2(comparisonTuples) * settings.CPUOperatorCost
	// PostgreSQL charges extraction for all input tuples here; the upper
	// Limit node prorates this run cost and would otherwise count the bound
	// twice.
	runCPU := tuples * settings.CPUOperatorCost
	startup := input.Input.TotalCost + comparisonCPU
	total := startup + runCPU
	bytes := outputTuples * input.Width
	confidence := input.Input.Confidence
	if bytes > settings.WorkMemBytes && settings.WorkMemBytes > 0 {
		pages := math.Ceil(bytes / 8192)
		passes := math.Max(1, math.Ceil(math.Log2(bytes/settings.WorkMemBytes)))
		io := 2 * pages * passes * (0.75*settings.SeqPageCost + 0.25*settings.RandomPageCost)
		startup += io
		total += io
		confidence = lowerConfidence(confidence, analysis.ConfidenceMedium)
	}
	return evaluated(path, startup, total, input.Input.Rows, confidence, "cost_sort/cost_tuplesort simplification; incremental sort uses equal presorted groups")
}

// CostIncrementalSort requires a positive presorted-group estimate and then
// applies the same guarded sort model to each estimated group.
func CostIncrementalSort(settings Settings, input SortInput) Estimate {
	if input.PresortedGroups <= 1 {
		return NotEvaluable(PathIncrementalSort, StatusNotEvaluableStats, "incremental sort requires more than one presorted group")
	}
	return CostSort(settings, input)
}

// CostAggregate models plain, sorted, and in-memory hash aggregate CPU.
func CostAggregate(settings Settings, input AggregateInput) Estimate {
	if input.Input.Status != StatusEvaluable {
		return NotEvaluable(PathAggregate, input.Input.Status, "aggregate input is not evaluable: "+input.Input.Reason)
	}
	if !validateSettings(settings) || input.GroupColumns < 0 || input.TransitionOperators < 0 || input.FinalOperators < 0 || !finiteNonNegative(input.Groups) || !finiteNonNegative(input.Width) {
		return NotEvaluable(PathAggregate, StatusNotEvaluableStats, "valid aggregate counts and planner settings are required")
	}
	groups := input.Groups
	if input.Strategy == AggregatePlain {
		groups = 1
	} else if groups < 1 {
		return NotEvaluable(PathAggregate, StatusNotEvaluableStats, "grouped aggregate requires an estimated group count")
	}
	transition := input.Input.Rows * float64(input.TransitionOperators+input.GroupColumns) * settings.CPUOperatorCost
	final := groups * (settings.CPUTupleCost + float64(input.FinalOperators)*settings.CPUOperatorCost)
	startup := input.Input.StartupCost
	confidence := input.Input.Confidence
	switch input.Strategy {
	case AggregatePlain, AggregateHash:
		startup = input.Input.TotalCost + transition
	case AggregateSorted:
	default:
		return NotEvaluable(PathAggregate, StatusNotEvaluableOperator, "unknown aggregate strategy")
	}
	total := input.Input.TotalCost + transition + final
	if input.Strategy == AggregateHash && groups*math.Max(1, input.Width+64) > settings.WorkMemBytes {
		confidence = lowerConfidence(confidence, analysis.ConfidenceLow)
		return evaluated(PathAggregate, startup, total, groups, confidence, "cost_agg hash spill dependencies are not modeled; estimate is low confidence")
	}
	return evaluated(PathAggregate, startup, total, groups, confidence, "cost_agg CPU simplification")
}
