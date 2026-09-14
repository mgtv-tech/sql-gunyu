package cost

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pginternal "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/internal"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
	pgparser "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

type planModel struct {
	settings         pginternal.Settings
	relationsByOID   map[uint32]*pgdb.Relation
	relationsByName  map[string]*pgdb.Relation
	equalityColumns  map[*pgexplain.PlanNode]map[string]struct{}
	parallelWorkers  map[*pgexplain.PlanNode]int
	scanLoopCounts   map[*pgexplain.PlanNode]float64
	partitionParents map[uint32]uint32
	requiredColumns  map[*pgdb.Relation]map[string]struct{}
	coverageUnsafe   map[*pgdb.Relation]bool
	coverageEvidence bool
	evidenceRoot     *pgexplain.PlanNode
	predicateShapes  map[string]predicateShapeCache
	estimateDepth    int
}

type predicateShapeCache struct {
	shape pgparser.PlanPredicateShape
	ok    bool
}

type candidateReplacement struct {
	relation  *pgdb.Relation
	design    pgoptimizer.CandidateDesign
	force     bool
	forceHeap bool
}

func newPlanModel(request InternalRequest) *planModel {
	model := &planModel{
		settings:         request.Settings,
		relationsByOID:   make(map[uint32]*pgdb.Relation),
		relationsByName:  make(map[string]*pgdb.Relation),
		equalityColumns:  make(map[*pgexplain.PlanNode]map[string]struct{}),
		parallelWorkers:  make(map[*pgexplain.PlanNode]int),
		scanLoopCounts:   make(map[*pgexplain.PlanNode]float64),
		partitionParents: make(map[uint32]uint32),
		requiredColumns:  make(map[*pgdb.Relation]map[string]struct{}),
		coverageUnsafe:   make(map[*pgdb.Relation]bool),
		predicateShapes:  make(map[string]predicateShapeCache),
	}
	for _, relation := range request.Relations {
		if relation == nil {
			continue
		}
		model.relationsByOID[relation.OID] = relation
		model.relationsByName[relation.Schema+"\x00"+relation.Name] = relation
		for _, partition := range relation.Partitions {
			if partition.ParentOID != 0 {
				model.partitionParents[relation.OID] = partition.ParentOID
			}
		}
	}
	return model
}

func (model *planModel) estimate(node *pgexplain.PlanNode, replacement *candidateReplacement) pginternal.Estimate {
	if node == nil {
		return pginternal.NotEvaluable("", pginternal.StatusNotEvaluableOperator, "nil PostgreSQL plan node")
	}
	if model.estimateDepth == 0 && model.evidenceRoot != node {
		model.parallelWorkers = make(map[*pgexplain.PlanNode]int)
		model.captureParallelWorkers(node, 0)
		model.captureRequiredColumns(node)
		model.evidenceRoot = node
	}
	model.estimateDepth++
	defer func() { model.estimateDepth-- }()
	switch node.NodeType {
	case "Seq Scan", "Parallel Seq Scan":
		return model.costRelationScan(node, replacement, false, false)
	case "Index Scan", "Index Only Scan":
		return model.costRelationScan(node, replacement, node.NodeType == "Index Only Scan", false)
	case "Bitmap Heap Scan":
		return model.costRelationScan(node, replacement, false, true)
	case "Nested Loop":
		return model.costJoin(node, replacement, pginternal.PathNestedLoop)
	case "Hash Join":
		return model.costJoin(node, replacement, pginternal.PathHashJoin)
	case "Merge Join":
		return model.costJoin(node, replacement, pginternal.PathMergeJoin)
	case "Sort", "Incremental Sort":
		return model.costSort(node, replacement, 0)
	case "Aggregate":
		return model.costAggregate(node, replacement)
	case "Limit":
		return model.costLimit(node, replacement)
	case "Append", "Merge Append":
		return model.costAppend(node, replacement)
	case "Unique":
		return model.costUnique(node, replacement)
	case "Result":
		if len(node.Children) == 0 {
			rows := math.Max(1, float64(node.PlanRows))
			return safeComposite("RESULT", 0, rows*model.settings.CPUTupleCost, rows, analysis.ConfidenceHigh, "cost_result constant-tuple CPU")
		}
		return model.costKnownWrapper(node, replacement)
	case "Hash", "Materialize", "Memoize", "Gather", "Gather Merge", "WindowAgg", "SetOp", "ModifyTable", "LockRows", "Subquery Scan":
		return model.costKnownWrapper(node, replacement)
	default:
		return pginternal.NotEvaluable(pginternal.PathType(strings.ToUpper(strings.ReplaceAll(node.NodeType, " ", "_"))), pginternal.StatusNotEvaluableOperator, "PostgreSQL plan operator is not modeled: "+node.NodeType)
	}
}

func (model *planModel) costRelationScan(node *pgexplain.PlanNode, replacement *candidateReplacement, indexOnly, bitmap bool) pginternal.Estimate {
	relation := model.relation(node)
	if relation == nil {
		return pginternal.NotEvaluable(pginternal.PathSeqScan, pginternal.StatusNotEvaluableStats, "relation metadata is unavailable for "+node.Schema+"."+node.Relation)
	}
	relationStats := pginternal.RelationStats{Pages: float64(relation.Pages), Tuples: relation.Tuples, AllVisiblePages: float64(relation.AllVisiblePages)}
	selectivity := scanSelectivity(node, relation)
	workers := model.parallelWorkerCount(node)
	if workers > 0 {
		// Native parallel scan Plan Rows are per worker. Candidate paths are
		// serial alternatives, so recover the total logical selectivity before
		// CostSeqScan divides it back to the worker-local row count.
		selectivity = math.Min(1, selectivity*postgresParallelDivisor(workers))
	}
	qualOperators := max(0, len(node.Conditions))
	loopCount := model.scanLoopCounts[node]
	if loopCount < 1 {
		loopCount = 1
	}
	var estimate pginternal.Estimate
	if replacement != nil && model.replacementAppliesToRelation(relation, replacement) {
		baseline := model.costRelationScan(node, nil, indexOnly, bitmap)
		candidateSelectivity, applicable := model.candidateScanSelectivity(node, relation, replacement.design, selectivity)
		if !applicable {
			return baseline
		}
		indexStats := estimateCandidateIndex(relation, replacement.design)
		candidateWorkers := candidateParallelWorkers(model.settings, indexStats, candidateSelectivity, workers)
		indexOnlyCandidate := !replacement.forceHeap && model.candidateCanUseIndexOnly(node, relation, replacement.design)
		candidate := pginternal.CostBTreeIndex(model.settings, pginternal.BTreeIndexInput{
			Relation: relationStats, Index: indexStats, Selectivity: candidateSelectivity,
			LoopCount: loopCount, QualOperators: max(1, qualOperators), IndexOnly: indexOnlyCandidate,
			Correlation:     candidateIndexCorrelation(relation, replacement.design),
			ParallelWorkers: candidateWorkers,
		})
		if !indexOnlyCandidate {
			bitmapIndex := pginternal.CostBitmapIndex(model.settings, pginternal.BitmapIndexInput{
				Index: indexStats, RelationRows: relation.Tuples, Selectivity: candidateSelectivity,
				QualOperators: max(1, qualOperators),
			})
			bitmapCandidate := pginternal.CostBitmapHeapScan(model.settings, pginternal.BitmapHeapInput{
				Relation: relationStats, Bitmap: bitmapIndex, Selectivity: candidateSelectivity,
				QualOperators: qualOperators,
			})
			if bitmapCandidate.Status == pginternal.StatusEvaluable &&
				(candidate.Status != pginternal.StatusEvaluable || bitmapCandidate.TotalCost < candidate.TotalCost) {
				candidate = bitmapCandidate
			}
		}
		if candidate.Status == pginternal.StatusEvaluable {
			// Candidate-key selectivity controls access work. Residual filters
			// still preserve the baseline scan node's logical output rows for
			// every parent operator.
			candidate.Rows = math.Max(1, float64(node.PlanRows))
		}
		if candidate.Status == pginternal.StatusEvaluable {
			candidate = model.costScanAuxiliaryPlans(node, replacement, relation, candidate)
		}
		if candidate.Status == pginternal.StatusEvaluable && (replacement.force ||
			baseline.Status != pginternal.StatusEvaluable || candidate.TotalCost < baseline.TotalCost) {
			return candidate
		}
		return baseline
	} else if node.NodeType == "Seq Scan" || node.NodeType == "Parallel Seq Scan" {
		if relation.Pages == 0 && relation.Tuples == 0 {
			estimate = safeComposite(pginternal.PathSeqScan, 0, 0, math.Max(1, float64(node.PlanRows)), analysis.ConfidenceHigh,
				"catalog metadata proves the relation is empty")
		} else {
			estimate = pginternal.CostSeqScan(model.settings, pginternal.SeqScanInput{Relation: relationStats, Selectivity: selectivity, QualOperators: qualOperators, ParallelWorkers: workers})
		}
	} else if bitmap {
		bitmapEstimate := pginternal.Estimate{}
		bitmapAccessSelectivity := 0.0
		if len(node.Children) == 1 {
			bitmapEstimate = model.costBitmapTree(node.Children[0], relation)
			if relation.Tuples > 0 && node.Children[0].PlanRows > 0 {
				bitmapAccessSelectivity = math.Min(1, float64(node.Children[0].PlanRows)/relation.Tuples)
			}
		}
		if bitmapEstimate.Status != "" {
			estimate = pginternal.CostBitmapHeapScan(model.settings, pginternal.BitmapHeapInput{
				Relation: relationStats, Bitmap: bitmapEstimate, Selectivity: selectivity, AccessSelectivity: bitmapAccessSelectivity,
				QualOperators: qualOperators, Lossy: nativePositive(node.NativeAttrs["Lossy Heap Blocks"]),
			})
		}
		if estimate.Status == "" {
			index := findIndex(relation, node.IndexName)
			indexStats := estimateExistingIndex(relation, index)
			estimate = pginternal.CostBitmapHeapScan(model.settings, pginternal.BitmapHeapInput{Relation: relationStats, Index: indexStats, Selectivity: selectivity, QualOperators: qualOperators})
		}
	} else {
		index := findIndex(relation, node.IndexName)
		indexStats := estimateExistingIndex(relation, index)
		design := pgoptimizer.CandidateDesign{}
		if index != nil {
			for _, column := range index.KeyColumns {
				design.Keys = append(design.Keys, pgoptimizer.IndexColumn{Name: column})
			}
		}
		estimate = pginternal.CostBTreeIndex(model.settings, pginternal.BTreeIndexInput{
			Relation: relationStats, Index: indexStats, Selectivity: selectivity, QualOperators: qualOperators,
			LoopCount: loopCount, IndexOnly: indexOnly, Correlation: candidateIndexCorrelation(relation, design), ParallelWorkers: workers,
		})
	}
	if estimate.Status != pginternal.StatusEvaluable || bitmap {
		return estimate
	}
	return model.costScanAuxiliaryPlans(node, replacement, relation, estimate)
}

func candidateParallelWorkers(settings pginternal.Settings, index pginternal.IndexStats, selectivity float64, plannedWorkers int) int {
	if plannedWorkers <= 0 || index.Pages <= 0 || selectivity < 0 || selectivity > 1 {
		return 0
	}
	pages := math.Max(1, math.Ceil(index.Pages*selectivity))
	if pages < settings.MinParallelIndexPages {
		return 0
	}
	return plannedWorkers
}

func (model *planModel) candidateCanUseIndexOnly(node *pgexplain.PlanNode, relation *pgdb.Relation, design pgoptimizer.CandidateDesign) bool {
	if model.coverageEvidence && relation != nil && !model.coverageUnsafe[relation] {
		covered := make(map[string]struct{}, len(design.Keys)+len(design.Include))
		for _, key := range design.Keys {
			covered[key.Name] = struct{}{}
		}
		for _, include := range design.Include {
			covered[include] = struct{}{}
		}
		for column := range model.requiredColumns[relation] {
			if _, ok := covered[column]; !ok {
				return false
			}
		}
		return true
	}
	return standaloneCandidateCanUseIndexOnly(node, design)
}

func standaloneCandidateCanUseIndexOnly(node *pgexplain.PlanNode, design pgoptimizer.CandidateDesign) bool {
	// A zero-width scan feeds operators such as count(*) without requesting a
	// heap column. Otherwise INCLUDE is the model's conservative proof that the
	// generated persistent design covers the projected payload.
	if node == nil || node.PlanWidth == 0 {
		return node != nil
	}
	encoded := node.NativeAttrs["Output"]
	if len(encoded) == 0 {
		return len(design.Include) > 0
	}
	var outputs []string
	if json.Unmarshal(encoded, &outputs) != nil || len(outputs) == 0 {
		return false
	}
	covered := make(map[string]struct{}, len(design.Keys)+len(design.Include))
	for _, key := range design.Keys {
		covered[key.Name] = struct{}{}
	}
	for _, include := range design.Include {
		covered[include] = struct{}{}
	}
	for _, output := range outputs {
		column, ok := simpleOutputColumn(output)
		if !ok {
			return false
		}
		if _, ok := covered[column]; !ok {
			return false
		}
	}
	return true
}

func (model *planModel) candidateScanSelectivity(node *pgexplain.PlanNode, relation *pgdb.Relation, design pgoptimizer.CandidateDesign, overall float64) (float64, bool) {
	if node == nil || relation == nil || len(design.Keys) == 0 {
		return overall, false
	}
	firstKey := design.Keys[0].Name
	for _, condition := range node.Conditions {
		shape, ok := model.planPredicateShape(condition.Expression)
		if !ok || shape.Connector == pgparser.PlanPredicateOther || len(shape.Terms) == 0 {
			continue
		}
		firstTerm := -1
		allCovered := len(shape.Terms) > 0
		allFirstKey := true
		for i, term := range shape.Terms {
			if term.Column == firstKey {
				if firstTerm < 0 {
					firstTerm = i
				}
			} else {
				allFirstKey = false
			}
			if !candidateHasKey(design, term.Column) {
				allCovered = false
			}
		}
		switch shape.Connector {
		case pgparser.PlanPredicateSingle:
			if firstTerm < 0 {
				continue
			}
			// PostgreSQL's baseline row estimate already reflects the current
			// scalar value, MCVs, and casts. Re-estimating a single predicate
			// from incomplete catalog evidence can only discard that stronger
			// planner evidence.
			return overall, true
		case pgparser.PlanPredicateOr:
			// One B-tree path cannot satisfy a cross-column OR by itself.
			// Same-key numeric ranges can be combined from the column's own
			// histogram instead of borrowing a parallel baseline row clamp.
			if firstTerm < 0 {
				continue
			}
			if !allFirstKey {
				return overall, false
			}
			if fraction, ok := sameColumnRangeORSelectivity(relation, shape.Terms); ok {
				return fraction, true
			}
			return overall, true
		case pgparser.PlanPredicateAnd:
			if firstTerm < 0 {
				continue
			}
			term := shape.Terms[firstTerm]
			// Equality prefixes can use following key predicates. Multiple
			// bounds on the same first key also retain the native combined
			// estimate. A range on the first key cannot narrow its access work
			// with predicates on later B-tree keys.
			if allCovered && (term.Kind == pgparser.PredicateEquality || allFirstKey) {
				return overall, true
			}
			if fraction, _, ok := candidateColumnSelectivity(relation, term); ok {
				return fraction, true
			}
			return overall, true
		default:
			return overall, false
		}
	}
	return overall, true
}

func candidateHasKey(design pgoptimizer.CandidateDesign, column string) bool {
	for _, key := range design.Keys {
		if key.Name == column {
			return true
		}
	}
	return false
}

func (model *planModel) planPredicateShape(expression string) (pgparser.PlanPredicateShape, bool) {
	if cached, ok := model.predicateShapes[expression]; ok {
		return cached.shape, cached.ok
	}
	shape, err := pgparser.ParsePlanPredicateShape(expression)
	cached := predicateShapeCache{shape: shape, ok: err == nil}
	model.predicateShapes[expression] = cached
	return cached.shape, cached.ok
}

func candidateColumnSelectivity(relation *pgdb.Relation, term pgparser.PlanPredicateTerm) (float64, pginternal.SelectivitySource, bool) {
	if relation == nil || relation.Tuples <= 0 {
		return 0, "", false
	}
	for _, statistic := range relation.Statistics {
		if statistic.Column != term.Column {
			continue
		}
		kind := pginternal.PredicateEquality
		switch term.Kind {
		case pgparser.PredicateEquality:
			kind = pginternal.PredicateEquality
		case pgparser.PredicateRange:
			switch term.Operator {
			case "<", "<=":
				kind = pginternal.PredicateLessThan
			case ">", ">=":
				kind = pginternal.PredicateGreaterThan
			default:
				return 0, "", false
			}
		default:
			return 0, "", false
		}
		mostCommon := make([]pginternal.MCVEntry, 0, len(statistic.MostCommonValues))
		if term.HasValue {
			for i, value := range statistic.MostCommonValues {
				if i >= len(statistic.MostCommonFreqs) {
					break
				}
				mostCommon = append(mostCommon, pginternal.MCVEntry{Value: value, Frequency: statistic.MostCommonFreqs[i]})
			}
		}
		histogram := make([]float64, 0, len(statistic.HistogramBounds))
		if statistic.HasHistogram {
			for _, bound := range statistic.HistogramBounds {
				value, err := strconv.ParseFloat(bound, 64)
				if err != nil {
					histogram = nil
					break
				}
				histogram = append(histogram, value)
			}
		}
		estimate := pginternal.EstimateSelectivity(pginternal.SelectivityInput{
			Kind: kind, Value: term.Value, NumericValue: term.NumericValue,
			MCV: mostCommon, HistogramBounds: histogram, NDistinct: statistic.NDistinct,
			NullFraction: statistic.NullFraction, NullFractionKnown: true, RelationRows: relation.Tuples,
		})
		fraction := math.Min(1, math.Max(1/relation.Tuples, estimate.Fraction))
		return fraction, estimate.Source, true
	}
	return 0, "", false
}

func sameColumnRangeORSelectivity(relation *pgdb.Relation, terms []pgparser.PlanPredicateTerm) (float64, bool) {
	if relation == nil || relation.Tuples <= 0 || len(terms) == 0 {
		return 0, false
	}
	lessThreshold := math.Inf(-1)
	greaterThreshold := math.Inf(1)
	lessFraction, greaterFraction := 0.0, 0.0
	hasLess, hasGreater := false, false
	for _, term := range terms {
		if term.Kind != pgparser.PredicateRange || term.NumericValue == nil {
			return 0, false
		}
		fraction, source, ok := candidateColumnSelectivity(relation, term)
		if !ok || source != pginternal.SelectivityHistogram {
			return 0, false
		}
		switch term.Operator {
		case "<", "<=":
			hasLess = true
			if *term.NumericValue > lessThreshold {
				lessThreshold = *term.NumericValue
			}
			lessFraction = math.Max(lessFraction, fraction)
		case ">", ">=":
			hasGreater = true
			if *term.NumericValue < greaterThreshold {
				greaterThreshold = *term.NumericValue
			}
			greaterFraction = math.Max(greaterFraction, fraction)
		default:
			return 0, false
		}
	}
	fraction := lessFraction + greaterFraction
	if hasLess && hasGreater && lessThreshold > greaterThreshold {
		fraction = candidateColumnNonNullFraction(relation, terms[0].Column)
	}
	return math.Min(1, math.Max(1/relation.Tuples, fraction)), true
}

func candidateColumnNonNullFraction(relation *pgdb.Relation, column string) float64 {
	for _, statistic := range relation.Statistics {
		if statistic.Column == column {
			return math.Min(1, math.Max(0, 1-statistic.NullFraction))
		}
	}
	return 1
}

func simpleOutputColumn(expression string) (string, bool) {
	expression = strings.TrimSpace(expression)
	parts := strings.Split(expression, ".")
	value := strings.Trim(parts[len(parts)-1], `"`)
	if value == "" {
		return "", false
	}
	for _, character := range value {
		if character != '_' && character != '$' &&
			(character < '0' || character > '9') &&
			(character < 'A' || character > 'Z') &&
			(character < 'a' || character > 'z') {
			return "", false
		}
	}
	return value, true
}

func (model *planModel) costAggregate(node *pgexplain.PlanNode, replacement *candidateReplacement) pginternal.Estimate {
	var input pginternal.Estimate
	if len(node.Children) == 1 {
		input = model.estimate(node.Children[0], replacement)
	} else if materialized, ok := model.costMaterializedCTEInput(node, replacement); ok {
		input = materialized
	} else {
		return pginternal.NotEvaluable(pginternal.PathAggregate, pginternal.StatusNotEvaluableOperator, "aggregate requires one modeled child")
	}
	var unsortedCandidateInput *pgexplain.PlanNode
	if len(node.Children) == 1 && node.Children[0].NodeType == "Sort" && len(node.Children[0].Children) == 1 {
		unsortedCandidateInput = node.Children[0].Children[0]
	}
	if replacement != nil && strings.EqualFold(nativeString(node.NativeAttrs["Partial Mode"]), "Finalize") {
		if serialInput := finalizedParallelAggregateInput(node, replacement.relation); serialInput != nil {
			candidateInput := model.estimate(serialInput, replacement)
			baselineInput := model.estimate(serialInput, nil)
			if candidateInput.Status == pginternal.StatusEvaluable && baselineInput.Status == pginternal.StatusEvaluable &&
				candidateInput.TotalCost < baselineInput.TotalCost && candidateInput.TotalCost < input.TotalCost {
				// A selective non-parallel candidate makes the baseline's
				// partial Aggregate -> Gather -> finalize Aggregate scaffold
				// unnecessary. PostgreSQL replans this as one serial aggregate.
				input = candidateInput
				if serialInput.NodeType == "Sort" && len(serialInput.Children) == 1 {
					unsortedCandidateInput = serialInput.Children[0]
				}
			}
		}
	}
	strategy := pginternal.AggregateSorted
	switch strings.ToLower(nativeString(node.NativeAttrs["Strategy"])) {
	case "plain":
		strategy = pginternal.AggregatePlain
	case "hashed", "mixed":
		strategy = pginternal.AggregateHash
	}
	groupColumns := 1
	if strategy == pginternal.AggregatePlain {
		groupColumns = 0
	}
	aggregateInput := pginternal.AggregateInput{
		Input: input, Strategy: strategy,
		GroupColumns: groupColumns, Groups: math.Max(1, float64(node.PlanRows)), TransitionOperators: 1, Width: float64(max(1, node.PlanWidth)),
	}
	selected := pginternal.CostAggregate(model.settings, aggregateInput)
	if replacement != nil && strategy == pginternal.AggregateSorted && unsortedCandidateInput != nil && len(node.NativeAttrs["Group Key"]) > 0 {
		candidateInput := model.estimate(unsortedCandidateInput, replacement)
		baselineInput := model.estimate(unsortedCandidateInput, nil)
		if candidateInput.Status == pginternal.StatusEvaluable && baselineInput.Status == pginternal.StatusEvaluable &&
			candidateInput.TotalCost < baselineInput.TotalCost {
			aggregateInput.Input = candidateInput
			aggregateInput.Strategy = pginternal.AggregateHash
			hashed := pginternal.CostAggregate(model.settings, aggregateInput)
			if hashed.Status == pginternal.StatusEvaluable && hashed.Confidence != analysis.ConfidenceLow &&
				selected.Status == pginternal.StatusEvaluable && hashed.TotalCost < selected.TotalCost {
				hashed.Reason += "; candidate path makes in-memory HashAggregate cheaper than baseline sorted aggregation"
				return hashed
			}
		}
	}
	return selected
}

func (model *planModel) costMaterializedCTEInput(node *pgexplain.PlanNode, replacement *candidateReplacement) (pginternal.Estimate, bool) {
	if node == nil || len(node.Children) != 2 {
		return pginternal.Estimate{}, false
	}
	var producer, consumer *pgexplain.PlanNode
	for _, child := range node.Children {
		if strings.EqualFold(child.ParentRelationship, "InitPlan") && strings.HasPrefix(nativeString(child.NativeAttrs["Subplan Name"]), "CTE ") {
			producer = child
		} else {
			consumer = child
		}
	}
	if producer == nil || consumer == nil {
		return pginternal.Estimate{}, false
	}
	cteName := strings.TrimSpace(strings.TrimPrefix(nativeString(producer.NativeAttrs["Subplan Name"]), "CTE "))
	if cteName == "" || countNamedCTEScans(consumer, cteName) < 2 || consumer.TotalCost < 0 ||
		math.IsNaN(consumer.TotalCost) || math.IsInf(consumer.TotalCost, 0) {
		return pginternal.Estimate{}, false
	}
	producerEstimate := model.estimate(producer, replacement)
	if producerEstimate.Status != pginternal.StatusEvaluable {
		return producerEstimate, true
	}
	combined := safeComposite("MATERIALIZED_CTE", producerEstimate.StartupCost,
		producerEstimate.TotalCost+consumer.TotalCost, math.Max(1, float64(consumer.PlanRows)),
		lowerPublicConfidence(producerEstimate.Confidence, analysis.ConfidenceMedium),
		"materialized CTE producer is costed once; native consumer envelope is stable for unchanged CTE cardinality")
	return combined, true
}

func countNamedCTEScans(node *pgexplain.PlanNode, name string) int {
	if node == nil {
		return 0
	}
	count := 0
	if node.NodeType == "CTE Scan" && nativeString(node.NativeAttrs["CTE Name"]) == name {
		count++
	}
	for _, child := range node.Children {
		count += countNamedCTEScans(child, name)
	}
	return count
}

func finalizedParallelAggregateInput(node *pgexplain.PlanNode, target *pgdb.Relation) *pgexplain.PlanNode {
	if node == nil || len(node.Children) != 1 {
		return nil
	}
	gather := node.Children[0]
	if (gather.NodeType != "Gather" && gather.NodeType != "Gather Merge") || len(gather.Children) != 1 {
		return nil
	}
	partial := gather.Children[0]
	if partial.NodeType != "Aggregate" || len(partial.Children) != 1 ||
		!strings.EqualFold(nativeString(partial.NativeAttrs["Partial Mode"]), "Partial") {
		return nil
	}
	workers := nativeInteger(gather.NativeAttrs["Workers Planned"])
	if workers <= 0 {
		workers = 1
	}
	return cloneTargetRows(partial.Children[0], target, float64(workers)+math.Max(0, 1-0.3*float64(workers)))
}

func (model *planModel) costScanAuxiliaryPlans(node *pgexplain.PlanNode, replacement *candidateReplacement, relation *pgdb.Relation, local pginternal.Estimate) pginternal.Estimate {
	if len(node.Children) == 0 {
		if replacement == nil && len(node.Conditions) > 0 && node.TotalCost > local.TotalCost {
			unexplained := node.TotalCost - local.TotalCost
			allowance := relation.Tuples * (model.settings.CPUTupleCost + float64(len(node.Conditions))*model.settings.CPUOperatorCost)
			if unexplained > allowance {
				return pginternal.NotEvaluable(local.Path, pginternal.StatusNotEvaluableOperator, "scan expression cost exceeds the structured operator-cost inputs available from PostgreSQL EXPLAIN")
			}
		}
		return local
	}

	subplans := 0
	for _, child := range node.Children {
		if strings.EqualFold(child.ParentRelationship, "SubPlan") {
			subplans++
		} else if !strings.EqualFold(child.ParentRelationship, "InitPlan") {
			return pginternal.NotEvaluable(local.Path, pginternal.StatusNotEvaluableOperator, "relation scan has an unsupported non-auxiliary child plan")
		}
	}
	if subplans > 1 {
		return pginternal.NotEvaluable(local.Path, pginternal.StatusNotEvaluableOperator, "multiple scan SubPlans cannot be assigned stable execution counts from EXPLAIN cost structure")
	}

	baselineLocal := local
	if replacement != nil && model.replacementAppliesToRelation(relation, replacement) {
		relationStats := pginternal.RelationStats{Pages: float64(relation.Pages), Tuples: relation.Tuples, AllVisiblePages: float64(relation.AllVisiblePages)}
		workers := 0
		if node.NodeType == "Parallel Seq Scan" {
			workers = 1
		}
		baselineLocal = pginternal.CostSeqScan(model.settings, pginternal.SeqScanInput{
			Relation: relationStats, Selectivity: scanSelectivity(node, relation), QualOperators: len(node.Conditions), ParallelWorkers: workers,
		})
	}
	startup, total := local.StartupCost, local.TotalCost
	nativeRemaining := math.Max(0, node.TotalCost-baselineLocal.TotalCost)
	for _, child := range node.Children {
		if strings.EqualFold(child.ParentRelationship, "InitPlan") {
			nativeRemaining = math.Max(0, nativeRemaining-child.TotalCost)
		}
	}
	confidence := local.Confidence
	for _, childNode := range node.Children {
		multiplier := 1.0
		if strings.EqualFold(childNode.ParentRelationship, "SubPlan") {
			if childNode.TotalCost <= 0 || node.TotalCost <= 0 {
				return pginternal.NotEvaluable(local.Path, pginternal.StatusNotEvaluableOperator, "scan SubPlan execution count is absent from the native cost structure")
			}
			multiplier = math.Max(1, math.Round(nativeRemaining/childNode.TotalCost))
			confidence = lowerPublicConfidence(confidence, analysis.ConfidenceMedium)
		}
		child := model.estimate(childNode, replacement)
		if child.Status != pginternal.StatusEvaluable {
			return child
		}
		if replacement != nil && strings.EqualFold(childNode.ParentRelationship, "SubPlan") {
			if bounded, ok := model.costCandidateMinMaxSubPlan(childNode, replacement, multiplier); ok &&
				bounded.Status == pginternal.StatusEvaluable && bounded.TotalCost < child.TotalCost {
				child = bounded
			}
		}
		startup += child.StartupCost
		total += child.TotalCost * multiplier
	}
	return safeComposite(local.Path, startup, total, local.Rows, confidence, "relation access plus structured auxiliary plan costs")
}

func (model *planModel) costCandidateMinMaxSubPlan(node *pgexplain.PlanNode, replacement *candidateReplacement, loops float64) (pginternal.Estimate, bool) {
	if node == nil || replacement == nil || replacement.relation == nil || node.NodeType != "Aggregate" ||
		len(node.Children) != 1 || len(replacement.design.Keys) < 2 ||
		replacement.design.AccessMethod != pgoptimizer.AccessMethodBTree || replacement.design.Predicate != "" || replacement.design.Expression != "" || loops <= 1 {
		return pginternal.Estimate{}, false
	}
	targetScan := soleTargetRelationScan(node.Children[0], replacement.relation)
	if targetScan == nil || !correlatedEqualityUsesCandidateKey(targetScan, replacement.design.Keys[0].Name) {
		return pginternal.Estimate{}, false
	}
	var outputs []string
	if json.Unmarshal(node.NativeAttrs["Output"], &outputs) != nil || len(outputs) != 1 {
		return pginternal.Estimate{}, false
	}
	_, aggregateColumn, ok, err := pgparser.ParsePlanMinMaxExpression(outputs[0])
	if err != nil || !ok || !planColumnMatchesAnyScan(aggregateColumn, targetScan) ||
		aggregateColumn.Column != replacement.design.Keys[1].Name {
		return pginternal.Estimate{}, false
	}
	index := estimateCandidateIndex(replacement.relation, replacement.design)
	settings := model.settings
	if index.Pages <= settings.EffectiveCachePages && loops >= index.Pages {
		// Repeated correlated probes touch the same finite index working set.
		// PostgreSQL's loop_count-aware genericcostestimate amortizes those
		// pages; charging seq_page_cost once per bounded lookup is conservative
		// without pretending the cache eliminates I/O entirely.
		settings.RandomPageCost = settings.SeqPageCost
	}
	lookup := pginternal.CostBTreeIndex(settings, pginternal.BTreeIndexInput{
		Relation: pginternal.RelationStats{
			Pages: float64(replacement.relation.Pages), Tuples: replacement.relation.Tuples,
			AllVisiblePages: float64(replacement.relation.AllVisiblePages),
		},
		Index: index, Selectivity: 1 / replacement.relation.Tuples,
		QualOperators: 2, IndexOnly: true,
		Correlation: candidateIndexCorrelation(replacement.relation, replacement.design),
	})
	if lookup.Status != pginternal.StatusEvaluable {
		return lookup, false
	}
	total := lookup.TotalCost + model.settings.CPUTupleCost + model.settings.CPUOperatorCost
	result := safeComposite(pginternal.PathAggregate, lookup.StartupCost, total, 1, analysis.ConfidenceMedium,
		"correlated min/max uses one ordered B-tree tuple with loop-count-aware cache amortization")
	return result, result.Status == pginternal.StatusEvaluable
}

func correlatedEqualityUsesCandidateKey(scan *pgexplain.PlanNode, key string) bool {
	if scan == nil || key == "" {
		return false
	}
	for _, condition := range scan.Conditions {
		equalities, err := pgparser.ParsePlanJoinEqualities(condition.Expression)
		if err != nil {
			continue
		}
		for _, equality := range equalities {
			if planColumnMatchesScan(equality.Left, scan, key) && equality.Right.Qualifier != equality.Left.Qualifier {
				return true
			}
			if planColumnMatchesScan(equality.Right, scan, key) && equality.Left.Qualifier != equality.Right.Qualifier {
				return true
			}
		}
	}
	return false
}

func (model *planModel) costSort(node *pgexplain.PlanNode, replacement *candidateReplacement, limitRows float64) pginternal.Estimate {
	if len(node.Children) != 1 {
		return pginternal.NotEvaluable(pginternal.PathSort, pginternal.StatusNotEvaluableOperator, "sort requires one modeled child")
	}
	input := model.estimate(node.Children[0], replacement)
	sortInput := pginternal.SortInput{
		Input: input, Width: float64(max(1, node.PlanWidth)), KeyCount: max(1, len(node.SortKeys)), LimitRows: limitRows,
	}
	if node.NodeType == "Incremental Sort" {
		sortInput.PresortedGroups = math.Max(2, math.Sqrt(math.Max(1, input.Rows)))
		return model.cheaperOrderedCandidate(node, replacement, pginternal.CostIncrementalSort(model.settings, sortInput))
	}
	return model.cheaperOrderedCandidate(node, replacement, pginternal.CostSort(model.settings, sortInput))
}

func (model *planModel) cheaperOrderedCandidate(node *pgexplain.PlanNode, replacement *candidateReplacement, sorted pginternal.Estimate) pginternal.Estimate {
	if replacement == nil || len(node.Children) != 1 {
		return sorted
	}
	if node.Children[0].NodeType != "Merge Join" {
		orderedJoin, mergeOK := model.costCandidateMergeJoin(node.Children[0], replacement)
		if mergeOK && orderedJoin.Status == pginternal.StatusEvaluable &&
			model.candidateMergeJoinProvidesOrdering(node.SortKeys, node.Children[0], replacement) &&
			sorted.Status == pginternal.StatusEvaluable && orderedJoin.TotalCost < sorted.TotalCost {
			orderedJoin.Reason += "; merge-key ordering removes the explicit Sort path"
			return orderedJoin
		}
	}
	orderedByCandidate := candidateProvidesSortOrder(node.SortKeys, replacement.design.Keys, nil)
	if !orderedByCandidate {
		orderedByCandidate = candidateProvidesSortOrder(node.SortKeys, replacement.design.Keys, model.planEqualityColumns(node.Children[0]))
	}
	if !orderedByCandidate {
		return sorted
	}
	partitionAppend := (node.Children[0].NodeType == "Append" || node.Children[0].NodeType == "Merge Append") && len(node.Children[0].Children) > 1
	if partitionAppend && !model.replacementOnlyRelationSubtree(node.Children[0], replacement) {
		return sorted
	}
	forced := *replacement
	forced.force = true
	ordered := model.estimate(node.Children[0], &forced)
	if partitionAppend && ordered.Status == pginternal.StatusEvaluable && ordered.Path != pginternal.PathMergeAppend {
		ordered = pginternal.CostMergeAppend(model.settings, pginternal.MergeAppendInput{Input: ordered, Streams: len(node.Children[0].Children)})
	}
	if ordered.Status == pginternal.StatusEvaluable && sorted.Status == pginternal.StatusEvaluable && ordered.TotalCost < sorted.TotalCost {
		ordered.Reason += "; candidate B-tree ordering removes the explicit Sort path"
		return ordered
	}
	return sorted
}

func (model *planModel) candidateMergeJoinProvidesOrdering(sortKeys []pgexplain.SortKey, joinNode *pgexplain.PlanNode, replacement *candidateReplacement) bool {
	if len(sortKeys) == 0 || replacement == nil || len(replacement.design.Keys) < len(sortKeys) {
		return false
	}
	targetScan, otherScan, _, otherColumn, ok := model.candidateJoinScans(joinNode, replacement)
	if !ok {
		return false
	}
	otherIndex := leadingBTreeIndex(model.relation(otherScan), otherColumn)
	if otherIndex == nil {
		return false
	}
	otherDesign := existingIndexDesign(otherIndex)
	if len(otherDesign.Keys) == 0 {
		return false
	}
	firstReference, firstDirection, firstNulls, ok := parseQualifiedPlanSortKey(sortKeys[0].Expression)
	if !ok || !planColumnMatchesAnyScan(firstReference, otherScan) || firstReference.Column != otherColumn {
		return false
	}
	direct := sortRequestMatchesIndexKey(firstDirection, firstNulls, otherDesign.Keys[0], false) &&
		sortRequestMatchesIndexKey(firstDirection, firstNulls, replacement.design.Keys[0], false)
	backward := sortRequestMatchesIndexKey(firstDirection, firstNulls, otherDesign.Keys[0], true) &&
		sortRequestMatchesIndexKey(firstDirection, firstNulls, replacement.design.Keys[0], true)
	for i := 1; i < len(sortKeys); i++ {
		reference, direction, nulls, ok := parseQualifiedPlanSortKey(sortKeys[i].Expression)
		if !ok || !planColumnMatchesAnyScan(reference, targetScan) || reference.Column != replacement.design.Keys[i].Name {
			return false
		}
		direct = direct && sortRequestMatchesIndexKey(direction, nulls, replacement.design.Keys[i], false)
		backward = backward && sortRequestMatchesIndexKey(direction, nulls, replacement.design.Keys[i], true)
	}
	return direct || backward
}

func parseQualifiedPlanSortKey(expression string) (pgparser.PlanQualifiedColumn, pgoptimizer.SortDirection, pgoptimizer.NullOrdering, bool) {
	_, direction, nulls, ok := parseSortKey(expression)
	if !ok {
		return pgparser.PlanQualifiedColumn{}, "", "", false
	}
	references, err := pgparser.ParsePlanColumnReferences(expression)
	if err != nil || len(references) != 1 {
		return pgparser.PlanQualifiedColumn{}, "", "", false
	}
	return references[0], direction, nulls, true
}

func sortRequestMatchesIndexKey(direction pgoptimizer.SortDirection, nulls pgoptimizer.NullOrdering, key pgoptimizer.IndexColumn, backward bool) bool {
	keyDirection := key.Direction
	if keyDirection == "" {
		keyDirection = pgoptimizer.DirectionAsc
	}
	keyNulls := key.Nulls
	if keyNulls == "" {
		keyNulls = pgoptimizer.NullsLast
	}
	if backward {
		keyDirection = reverseDirection(keyDirection)
		keyNulls = reverseNullOrdering(keyNulls)
	}
	return direction == keyDirection && nulls == keyNulls
}

func (model *planModel) planEqualityColumns(node *pgexplain.PlanNode) map[string]struct{} {
	if cached, ok := model.equalityColumns[node]; ok {
		return cached
	}
	result := equalityColumnsInPlan(node)
	model.equalityColumns[node] = result
	return result
}

func candidateProvidesSortOrder(sortKeys []pgexplain.SortKey, indexKeys []pgoptimizer.IndexColumn, equalityColumns map[string]struct{}) bool {
	if len(sortKeys) == 0 || len(sortKeys) > len(indexKeys) {
		return false
	}
	for offset := 0; offset+len(sortKeys) <= len(indexKeys); offset++ {
		prefixConstrained := true
		for i := 0; i < offset; i++ {
			if _, ok := equalityColumns[indexKeys[i].Name]; !ok {
				prefixConstrained = false
				break
			}
		}
		if prefixConstrained && sortOrderMatchesAtOffset(sortKeys, indexKeys, offset) {
			return true
		}
	}
	return false
}

func sortOrderMatchesAtOffset(sortKeys []pgexplain.SortKey, indexKeys []pgoptimizer.IndexColumn, offset int) bool {
	direct, backward := true, true
	for i, sortKey := range sortKeys {
		column, direction, nulls, ok := parseSortKey(sortKey.Expression)
		indexKey := indexKeys[offset+i]
		if !ok || column != indexKey.Name {
			return false
		}
		indexDirection := indexKey.Direction
		if indexDirection == "" {
			indexDirection = pgoptimizer.DirectionAsc
		}
		indexNulls := indexKey.Nulls
		if indexNulls == "" {
			indexNulls = pgoptimizer.NullsLast
		}
		direct = direct && direction == indexDirection && nulls == indexNulls
		backward = backward && direction == reverseDirection(indexDirection) && nulls == reverseNullOrdering(indexNulls)
	}
	return direct || backward
}

func equalityColumnsInPlan(node *pgexplain.PlanNode) map[string]struct{} {
	result := make(map[string]struct{})
	var visit func(*pgexplain.PlanNode)
	visit = func(current *pgexplain.PlanNode) {
		if current == nil {
			return
		}
		for _, condition := range current.Conditions {
			statement, err := pgparser.Parse("SELECT 1 WHERE " + condition.Expression)
			if err != nil || len(statement.Predicates) != 1 {
				continue
			}
			predicate := statement.Predicates[0]
			if predicate.Kind == pgparser.PredicateEquality && !predicate.ColumnComparison && !predicate.NullComparison {
				result[predicate.Column.Column.Value] = struct{}{}
			}
		}
		for _, child := range current.Children {
			visit(child)
		}
	}
	visit(node)
	return result
}

func parseSortKey(expression string) (string, pgoptimizer.SortDirection, pgoptimizer.NullOrdering, bool) {
	fields := strings.Fields(strings.TrimSpace(expression))
	if len(fields) == 0 {
		return "", "", "", false
	}
	direction := pgoptimizer.DirectionAsc
	nulls := pgoptimizer.NullsLast
	explicitNulls := false
	if len(fields) >= 2 && strings.EqualFold(fields[len(fields)-2], "NULLS") {
		switch strings.ToUpper(fields[len(fields)-1]) {
		case "FIRST":
			nulls = pgoptimizer.NullsFirst
		case "LAST":
			nulls = pgoptimizer.NullsLast
		default:
			return "", "", "", false
		}
		explicitNulls = true
		fields = fields[:len(fields)-2]
	}
	if len(fields) >= 2 {
		switch strings.ToUpper(fields[len(fields)-1]) {
		case "ASC":
			direction = pgoptimizer.DirectionAsc
			fields = fields[:len(fields)-1]
		case "DESC":
			direction = pgoptimizer.DirectionDesc
			if !explicitNulls {
				nulls = pgoptimizer.NullsFirst
			}
			fields = fields[:len(fields)-1]
		}
	}
	if len(fields) != 1 {
		return "", "", "", false
	}
	column, ok := simpleOutputColumn(fields[0])
	return column, direction, nulls, ok
}

func reverseDirection(direction pgoptimizer.SortDirection) pgoptimizer.SortDirection {
	if direction == pgoptimizer.DirectionDesc {
		return pgoptimizer.DirectionAsc
	}
	return pgoptimizer.DirectionDesc
}

func reverseNullOrdering(nulls pgoptimizer.NullOrdering) pgoptimizer.NullOrdering {
	if nulls == pgoptimizer.NullsFirst {
		return pgoptimizer.NullsLast
	}
	return pgoptimizer.NullsFirst
}

func (model *planModel) costBitmapTree(node *pgexplain.PlanNode, relation *pgdb.Relation) pginternal.Estimate {
	if node == nil || relation == nil {
		return pginternal.NotEvaluable(pginternal.PathBitmapIndexScan, pginternal.StatusNotEvaluableStats, "bitmap plan relation or node is unavailable")
	}
	selectivity := scanSelectivity(node, relation)
	switch node.NodeType {
	case "Bitmap Index Scan":
		index := findIndex(relation, node.IndexName)
		if index == nil {
			return pginternal.NotEvaluable(pginternal.PathBitmapIndexScan, pginternal.StatusNotEvaluableStats, "bitmap index metadata is unavailable for "+node.IndexName)
		}
		return pginternal.CostBitmapIndex(model.settings, pginternal.BitmapIndexInput{
			Index: estimateExistingIndex(relation, index), RelationRows: relation.Tuples,
			Selectivity: selectivity, QualOperators: max(1, len(node.Conditions)),
		})
	case "BitmapAnd", "BitmapOr":
		children := make([]pginternal.Estimate, 0, len(node.Children))
		for _, child := range node.Children {
			children = append(children, model.costBitmapTree(child, relation))
		}
		input := pginternal.BitmapCombineInput{Children: children, RelationRows: relation.Tuples, Selectivity: selectivity}
		if node.NodeType == "BitmapAnd" {
			return pginternal.CostBitmapAnd(model.settings, input)
		}
		return pginternal.CostBitmapOr(model.settings, input)
	default:
		return pginternal.NotEvaluable(pginternal.PathBitmapIndexScan, pginternal.StatusNotEvaluableOperator, "unsupported PostgreSQL bitmap child: "+node.NodeType)
	}
}

func (model *planModel) costJoin(node *pgexplain.PlanNode, replacement *candidateReplacement, path pginternal.PathType) pginternal.Estimate {
	if len(node.Children) != 2 {
		return pginternal.NotEvaluable(path, pginternal.StatusNotEvaluableOperator, "join requires exactly two modeled children")
	}
	outer := model.estimate(node.Children[0], replacement)
	inner := pginternal.Estimate{}
	parameterizedInner := false
	if path == pginternal.PathNestedLoop {
		if scan, loopCount, ok := model.nativeParameterizedInnerLoop(node.Children[1], node.Children[0]); ok {
			previous, hadPrevious := model.scanLoopCounts[scan]
			model.scanLoopCounts[scan] = loopCount
			inner = model.estimate(node.Children[1], replacement)
			if hadPrevious {
				model.scanLoopCounts[scan] = previous
			} else {
				delete(model.scanLoopCounts, scan)
			}
			parameterizedInner = true
		}
	}
	if inner.Status == "" {
		inner = model.estimate(node.Children[1], replacement)
	}
	selectivity := 1.0
	product := outer.Rows * inner.Rows
	if product > 0 && node.PlanRows > 0 {
		selectivity = math.Min(1, float64(node.PlanRows)/product)
	}
	input := pginternal.JoinInput{
		Outer: outer, Inner: inner, Selectivity: selectivity, QualOperators: max(1, len(node.Conditions)),
		Kind: joinKind(node.JoinType), OutputRows: float64(node.PlanRows), ParameterizedInner: parameterizedInner,
	}
	var estimate pginternal.Estimate
	switch path {
	case pginternal.PathNestedLoop:
		estimate = pginternal.CostNestedLoop(model.settings, input)
	case pginternal.PathHashJoin:
		estimate = pginternal.CostHashJoin(model.settings, input)
	default:
		estimate = pginternal.CostMergeJoin(model.settings, input)
	}
	if replacement != nil && joinKind(node.JoinType) == pginternal.JoinInner {
		if parameterized, ok := model.costParameterizedNestedLoop(node, replacement); ok &&
			parameterized.Status == pginternal.StatusEvaluable &&
			(estimate.Status != pginternal.StatusEvaluable || parameterized.TotalCost < estimate.TotalCost) {
			estimate = parameterized
		}
		if merged, ok := model.costCandidateMergeJoin(node, replacement); ok &&
			merged.Status == pginternal.StatusEvaluable &&
			(estimate.Status != pginternal.StatusEvaluable || merged.TotalCost < estimate.TotalCost) {
			estimate = merged
		}
	}
	return estimate
}

func (model *planModel) nativeParameterizedInnerLoop(innerNode, outerNode *pgexplain.PlanNode) (*pgexplain.PlanNode, float64, bool) {
	scan := solePlanRelationScan(innerNode)
	if scan == nil || scan != innerNode || (scan.NodeType != "Index Scan" && scan.NodeType != "Index Only Scan") {
		return nil, 0, false
	}
	loopCount := 0.0
	for _, condition := range scan.Conditions {
		if condition.Kind != "Index Cond" {
			continue
		}
		equalities, err := pgparser.ParsePlanJoinEqualities(condition.Expression)
		if err != nil {
			continue
		}
		for _, equality := range equalities {
			outerQualifier := ""
			if planColumnMatchesAnyScan(equality.Left, scan) && planSubtreeHasQualifier(outerNode, equality.Right.Qualifier) {
				outerQualifier = equality.Right.Qualifier
			} else if planColumnMatchesAnyScan(equality.Right, scan) && planSubtreeHasQualifier(outerNode, equality.Left.Qualifier) {
				outerQualifier = equality.Left.Qualifier
			}
			if outerQualifier == "" {
				continue
			}
			relation := model.planSubtreeRelationForQualifier(outerNode, outerQualifier)
			if relation != nil && relation.Tuples > 0 && (loopCount == 0 || relation.Tuples < loopCount) {
				// PostgreSQL get_loop_count uses the smallest base-relation row
				// estimate supplying a runtime index key, not the filtered join
				// path's output row count.
				loopCount = relation.Tuples
			}
		}
	}
	return scan, loopCount, loopCount > 1
}

func (model *planModel) planSubtreeRelationForQualifier(node *pgexplain.PlanNode, qualifier string) *pgdb.Relation {
	if node == nil || qualifier == "" {
		return nil
	}
	if qualifier == node.Alias || qualifier == node.Relation {
		return model.relation(node)
	}
	for _, child := range node.Children {
		if relation := model.planSubtreeRelationForQualifier(child, qualifier); relation != nil {
			return relation
		}
	}
	return nil
}

func (model *planModel) costCandidateMergeJoin(node *pgexplain.PlanNode, replacement *candidateReplacement) (pginternal.Estimate, bool) {
	targetScan, otherScan, targetColumn, otherColumn, ok := model.candidateJoinScans(node, replacement)
	if !ok {
		return pginternal.Estimate{}, false
	}
	otherRelation := model.relation(otherScan)
	otherIndex := leadingBTreeIndex(otherRelation, otherColumn)
	if otherRelation == nil || otherIndex == nil {
		return pginternal.Estimate{}, false
	}
	targetSelectivity := model.serialScanSelectivity(targetScan, replacement.relation)
	targetSelectivity, applicable := model.candidateScanSelectivity(targetScan, replacement.relation, replacement.design, targetSelectivity)
	if !applicable {
		return pginternal.Estimate{}, false
	}
	target := pginternal.CostBTreeIndex(model.settings, pginternal.BTreeIndexInput{
		Relation: pginternal.RelationStats{
			Pages: float64(replacement.relation.Pages), Tuples: replacement.relation.Tuples,
			AllVisiblePages: float64(replacement.relation.AllVisiblePages),
		},
		Index: estimateCandidateIndex(replacement.relation, replacement.design), Selectivity: targetSelectivity,
		QualOperators: max(1, len(targetScan.Conditions)+1),
		IndexOnly:     model.candidateCanUseIndexOnly(targetScan, replacement.relation, replacement.design),
		Correlation:   candidateIndexCorrelation(replacement.relation, replacement.design),
	})
	otherDesign := existingIndexDesign(otherIndex)
	otherSelectivity := model.serialScanSelectivity(otherScan, otherRelation)
	other := pginternal.CostBTreeIndex(model.settings, pginternal.BTreeIndexInput{
		Relation: pginternal.RelationStats{
			Pages: float64(otherRelation.Pages), Tuples: otherRelation.Tuples,
			AllVisiblePages: float64(otherRelation.AllVisiblePages),
		},
		Index: estimateExistingIndex(otherRelation, otherIndex), Selectivity: otherSelectivity,
		QualOperators: max(1, len(otherScan.Conditions)),
		IndexOnly:     model.candidateCanUseIndexOnly(otherScan, otherRelation, otherDesign),
		Correlation:   candidateIndexCorrelation(otherRelation, otherDesign),
	})
	if target.Status != pginternal.StatusEvaluable || other.Status != pginternal.StatusEvaluable {
		return pginternal.Estimate{}, false
	}
	outputRows := math.Max(1, float64(node.PlanRows)*model.joinParallelDivisor(targetScan, otherScan))
	selectivity := 1.0
	if product := target.Rows * other.Rows; product > 0 {
		selectivity = math.Min(1, outputRows/product)
	}
	estimate := pginternal.CostMergeJoin(model.settings, pginternal.JoinInput{
		Outer: other, Inner: target, Selectivity: selectivity,
		QualOperators: max(1, len(node.Conditions)), Kind: pginternal.JoinInner, OutputRows: outputRows,
	})
	if estimate.Status == pginternal.StatusEvaluable {
		estimate.Reason += "; candidate and existing B-tree inputs provide AST-proven merge keys " + targetColumn + "=" + otherColumn
	}
	return estimate, estimate.Status == pginternal.StatusEvaluable
}

func (model *planModel) candidateJoinScans(node *pgexplain.PlanNode, replacement *candidateReplacement) (*pgexplain.PlanNode, *pgexplain.PlanNode, string, string, bool) {
	if node == nil || replacement == nil || replacement.relation == nil || len(node.Children) != 2 ||
		replacement.design.AccessMethod != pgoptimizer.AccessMethodBTree || len(replacement.design.Keys) == 0 {
		return nil, nil, "", "", false
	}
	leftTarget := targetOnlyRelationSubtree(node.Children[0], replacement.relation)
	rightTarget := targetOnlyRelationSubtree(node.Children[1], replacement.relation)
	if leftTarget == rightTarget {
		return nil, nil, "", "", false
	}
	targetNode, otherNode := node.Children[0], node.Children[1]
	if rightTarget {
		targetNode, otherNode = node.Children[1], node.Children[0]
	}
	targetScan := soleTargetRelationScan(targetNode, replacement.relation)
	otherScan := solePlanRelationScan(unwrapJoinHashInput(otherNode))
	if targetScan == nil || otherScan == nil {
		return nil, nil, "", "", false
	}
	targetKey := replacement.design.Keys[0].Name
	for _, condition := range node.Conditions {
		equalities, err := pgparser.ParsePlanJoinEqualities(condition.Expression)
		if err != nil {
			continue
		}
		for _, equality := range equalities {
			if planColumnMatchesScan(equality.Left, targetScan, targetKey) && planColumnMatchesAnyScan(equality.Right, otherScan) {
				return targetScan, otherScan, equality.Left.Column, equality.Right.Column, true
			}
			if planColumnMatchesScan(equality.Right, targetScan, targetKey) && planColumnMatchesAnyScan(equality.Left, otherScan) {
				return targetScan, otherScan, equality.Right.Column, equality.Left.Column, true
			}
		}
	}
	return nil, nil, "", "", false
}

func solePlanRelationScan(node *pgexplain.PlanNode) *pgexplain.PlanNode {
	if node == nil {
		return nil
	}
	if node.Relation != "" || node.RelationOID != 0 {
		return node
	}
	var result *pgexplain.PlanNode
	for _, child := range node.Children {
		found := solePlanRelationScan(child)
		if found == nil {
			continue
		}
		if result != nil {
			return nil
		}
		result = found
	}
	return result
}

func planColumnMatchesAnyScan(column pgparser.PlanQualifiedColumn, scan *pgexplain.PlanNode) bool {
	if scan == nil || column.Column == "" {
		return false
	}
	return column.Qualifier == scan.Alias || column.Qualifier == scan.Relation
}

func leadingBTreeIndex(relation *pgdb.Relation, column string) *pgdb.Index {
	if relation == nil || column == "" {
		return nil
	}
	for i := range relation.Indexes {
		index := &relation.Indexes[i]
		if index.AccessMethod == "btree" && index.Valid && index.Ready && index.Live && len(index.KeyColumns) > 0 && index.KeyColumns[0] == column {
			return index
		}
	}
	return nil
}

func existingIndexDesign(index *pgdb.Index) pgoptimizer.CandidateDesign {
	design := pgoptimizer.CandidateDesign{AccessMethod: pgoptimizer.AccessMethodBTree}
	if index == nil {
		return design
	}
	for i, column := range index.KeyColumns {
		direction := pgoptimizer.DirectionAsc
		if i < len(index.Directions) && strings.EqualFold(index.Directions[i], string(pgoptimizer.DirectionDesc)) {
			direction = pgoptimizer.DirectionDesc
		}
		nulls := pgoptimizer.NullsLast
		if i < len(index.NullOrdering) && strings.EqualFold(index.NullOrdering[i], "FIRST") {
			nulls = pgoptimizer.NullsFirst
		}
		design.Keys = append(design.Keys, pgoptimizer.IndexColumn{Name: column, Direction: direction, Nulls: nulls})
	}
	design.Include = append([]string(nil), index.IncludeColumns...)
	return design
}

func (model *planModel) serialScanSelectivity(node *pgexplain.PlanNode, relation *pgdb.Relation) float64 {
	selectivity := scanSelectivity(node, relation)
	if workers := model.parallelWorkerCount(node); workers > 0 {
		selectivity = math.Min(1, selectivity*postgresParallelDivisor(workers))
	}
	return selectivity
}

func (model *planModel) joinParallelDivisor(nodes ...*pgexplain.PlanNode) float64 {
	workers := 0
	for _, node := range nodes {
		workers = max(workers, model.parallelWorkerCount(node))
	}
	if workers == 0 {
		return 1
	}
	return postgresParallelDivisor(workers)
}

func (model *planModel) costParameterizedNestedLoop(node *pgexplain.PlanNode, replacement *candidateReplacement) (pginternal.Estimate, bool) {
	if node == nil || replacement == nil || replacement.relation == nil || len(node.Children) != 2 ||
		replacement.design.AccessMethod != pgoptimizer.AccessMethodBTree || len(replacement.design.Keys) == 0 {
		return pginternal.Estimate{}, false
	}
	leftTarget := targetOnlyRelationSubtree(node.Children[0], replacement.relation)
	rightTarget := targetOnlyRelationSubtree(node.Children[1], replacement.relation)
	if leftTarget == rightTarget {
		return pginternal.Estimate{}, false
	}
	targetNode, outerNode := node.Children[0], node.Children[1]
	if rightTarget {
		targetNode, outerNode = node.Children[1], node.Children[0]
	}
	targetScan := soleTargetRelationScan(targetNode, replacement.relation)
	if targetScan == nil || !joinConditionUsesCandidateKey(node, targetScan, outerNode, replacement.design.Keys[0].Name) {
		return pginternal.Estimate{}, false
	}
	outerNode = unwrapJoinHashInput(outerNode)
	outer := model.estimate(outerNode, nil)
	if outer.Status != pginternal.StatusEvaluable || outer.Rows <= 0 {
		return pginternal.Estimate{}, false
	}
	selectivity, ok := parameterizedCandidateSelectivity(replacement.relation, replacement.design, targetScan)
	if !ok {
		return pginternal.Estimate{}, false
	}
	relationStats := pginternal.RelationStats{
		Pages: float64(replacement.relation.Pages), Tuples: replacement.relation.Tuples,
		AllVisiblePages: float64(replacement.relation.AllVisiblePages),
	}
	loopCount := model.parameterizedJoinLoopCount(node, targetScan, outerNode, replacement.design.Keys[0].Name)
	inner := pginternal.CostBTreeIndex(model.settings, pginternal.BTreeIndexInput{
		Relation: relationStats, Index: estimateCandidateIndex(replacement.relation, replacement.design),
		Selectivity: selectivity, LoopCount: loopCount, QualOperators: max(1, len(targetScan.Conditions)+1),
		IndexOnly:   model.candidateCanUseIndexOnly(targetScan, replacement.relation, replacement.design),
		Correlation: candidateIndexCorrelation(replacement.relation, replacement.design),
	})
	if inner.Status != pginternal.StatusEvaluable {
		return inner, false
	}
	joinSelectivity := 1.0
	if product := outer.Rows * inner.Rows; product > 0 && node.PlanRows > 0 {
		joinSelectivity = math.Min(1, float64(node.PlanRows)/product)
	}
	estimate := pginternal.CostNestedLoop(model.settings, pginternal.JoinInput{
		Outer: outer, Inner: inner, Selectivity: joinSelectivity,
		QualOperators: max(1, len(node.Conditions)), Kind: pginternal.JoinInner,
		OutputRows: float64(node.PlanRows), ParameterizedInner: true,
	})
	if estimate.Status == pginternal.StatusEvaluable {
		estimate.Reason += "; AST-proven join equality enables candidate parameterized index lookup"
	}
	return estimate, estimate.Status == pginternal.StatusEvaluable
}

func (model *planModel) parameterizedJoinLoopCount(node, targetScan, outerNode *pgexplain.PlanNode, key string) float64 {
	if node == nil || targetScan == nil || outerNode == nil || key == "" {
		return 1
	}
	loopCount := 0.0
	for _, condition := range node.Conditions {
		equalities, err := pgparser.ParsePlanJoinEqualities(condition.Expression)
		if err != nil {
			continue
		}
		for _, equality := range equalities {
			outerQualifier := ""
			if planColumnMatchesScan(equality.Left, targetScan, key) && planSubtreeHasQualifier(outerNode, equality.Right.Qualifier) {
				outerQualifier = equality.Right.Qualifier
			} else if planColumnMatchesScan(equality.Right, targetScan, key) && planSubtreeHasQualifier(outerNode, equality.Left.Qualifier) {
				outerQualifier = equality.Left.Qualifier
			}
			relation := model.planSubtreeRelationForQualifier(outerNode, outerQualifier)
			if relation != nil && relation.Tuples > 0 && (loopCount == 0 || relation.Tuples < loopCount) {
				loopCount = relation.Tuples
			}
		}
	}
	return math.Max(1, loopCount)
}

func soleTargetRelationScan(node *pgexplain.PlanNode, target *pgdb.Relation) *pgexplain.PlanNode {
	if node == nil || target == nil {
		return nil
	}
	if node.Relation != "" || node.RelationOID != 0 {
		if sameRelation(target, &pgdb.Relation{OID: node.RelationOID, Schema: node.Schema, Name: node.Relation}) {
			return node
		}
		return nil
	}
	var result *pgexplain.PlanNode
	for _, child := range node.Children {
		found := soleTargetRelationScan(child, target)
		if found == nil {
			continue
		}
		if result != nil {
			return nil
		}
		result = found
	}
	return result
}

func unwrapJoinHashInput(node *pgexplain.PlanNode) *pgexplain.PlanNode {
	if node != nil && node.NodeType == "Hash" && len(node.Children) == 1 {
		return node.Children[0]
	}
	return node
}

func joinConditionUsesCandidateKey(node, targetScan, outerNode *pgexplain.PlanNode, key string) bool {
	if node == nil || targetScan == nil || outerNode == nil || key == "" {
		return false
	}
	for _, condition := range node.Conditions {
		equalities, err := pgparser.ParsePlanJoinEqualities(condition.Expression)
		if err != nil {
			continue
		}
		for _, equality := range equalities {
			if planColumnMatchesScan(equality.Left, targetScan, key) && planSubtreeHasQualifier(outerNode, equality.Right.Qualifier) {
				return true
			}
			if planColumnMatchesScan(equality.Right, targetScan, key) && planSubtreeHasQualifier(outerNode, equality.Left.Qualifier) {
				return true
			}
		}
	}
	return false
}

func planColumnMatchesScan(column pgparser.PlanQualifiedColumn, scan *pgexplain.PlanNode, key string) bool {
	if scan == nil || column.Column != key {
		return false
	}
	return column.Qualifier == scan.Alias || column.Qualifier == scan.Relation
}

func planSubtreeHasQualifier(node *pgexplain.PlanNode, qualifier string) bool {
	if node == nil || qualifier == "" {
		return false
	}
	if qualifier == node.Alias || qualifier == node.Relation {
		return true
	}
	for _, child := range node.Children {
		if planSubtreeHasQualifier(child, qualifier) {
			return true
		}
	}
	return false
}

func parameterizedCandidateSelectivity(relation *pgdb.Relation, design pgoptimizer.CandidateDesign, scan *pgexplain.PlanNode) (float64, bool) {
	if relation == nil || relation.Tuples <= 0 || len(design.Keys) == 0 {
		return 0, false
	}
	first := pgparser.PlanPredicateTerm{Column: design.Keys[0].Name, Operator: "=", Kind: pgparser.PredicateEquality}
	selectivity, _, ok := candidateColumnSelectivity(relation, first)
	if !ok {
		return 0, false
	}
	keyPositions := make(map[string]int, len(design.Keys))
	for i, key := range design.Keys {
		keyPositions[key.Name] = i
	}
	seen := make(map[string]struct{}, len(design.Keys))
	for _, condition := range scan.Conditions {
		shape, err := pgparser.ParsePlanPredicateShape(condition.Expression)
		if err != nil || (shape.Connector != pgparser.PlanPredicateSingle && shape.Connector != pgparser.PlanPredicateAnd) {
			continue
		}
		for _, term := range shape.Terms {
			position, indexed := keyPositions[term.Column]
			if !indexed || position == 0 {
				continue
			}
			if _, duplicate := seen[term.Column]; duplicate {
				continue
			}
			fraction, _, ok := candidateColumnSelectivity(relation, term)
			if !ok {
				continue
			}
			selectivity *= fraction
			seen[term.Column] = struct{}{}
		}
	}
	return math.Min(1, math.Max(1/relation.Tuples, selectivity)), true
}

func joinKind(value string) pginternal.JoinKind {
	switch strings.ToLower(value) {
	case "left":
		return pginternal.JoinLeft
	case "right":
		return pginternal.JoinRight
	case "full":
		return pginternal.JoinFull
	case "semi":
		return pginternal.JoinSemi
	case "anti":
		return pginternal.JoinAnti
	default:
		return pginternal.JoinInner
	}
}

func (model *planModel) costLimit(node *pgexplain.PlanNode, replacement *candidateReplacement) pginternal.Estimate {
	if len(node.Children) != 1 {
		return pginternal.NotEvaluable("LIMIT", pginternal.StatusNotEvaluableOperator, "limit requires one modeled child")
	}
	childNode := node.Children[0]
	offsetRows := limitOffsetRows(node, childNode)
	boundRows := float64(node.PlanRows) + offsetRows
	child := model.estimateLimitChild(childNode, replacement, boundRows)
	if child.Status != pginternal.StatusEvaluable {
		return child
	}
	offsetRows = math.Min(offsetRows, child.Rows)
	rows := math.Min(math.Max(0, child.Rows-offsetRows), math.Max(1, float64(node.PlanRows)))
	runCost := child.TotalCost - child.StartupCost
	startup := child.StartupCost + runCost*offsetRows/math.Max(1, child.Rows)
	total := startup + runCost*rows/math.Max(1, child.Rows)
	return safeComposite("LIMIT", startup, total, rows, child.Confidence, "cost_limit proportional offset and output run-cost simplification")
}

func limitOffsetRows(node, child *pgexplain.PlanNode) float64 {
	if node == nil || child == nil || child.PlanRows <= 0 || child.TotalCost <= child.StartupCost || node.StartupCost <= child.StartupCost {
		return 0
	}
	offset := (node.StartupCost - child.StartupCost) * float64(child.PlanRows) / (child.TotalCost - child.StartupCost)
	if math.IsNaN(offset) || math.IsInf(offset, 0) || offset <= 0 {
		return 0
	}
	return math.Min(offset, float64(child.PlanRows))
}

func (model *planModel) estimateLimitChild(node *pgexplain.PlanNode, replacement *candidateReplacement, limitRows float64) pginternal.Estimate {
	if node == nil {
		return pginternal.NotEvaluable("LIMIT", pginternal.StatusNotEvaluableOperator, "limit child is unavailable")
	}
	if node.NodeType == "Sort" && limitRows > 0 {
		return model.costSort(node, replacement, limitRows)
	}
	if node.NodeType == "Gather Merge" && len(node.Children) == 1 {
		child := model.estimateLimitChild(node.Children[0], replacement, limitRows)
		return model.costKnownWrapperEstimate(node, replacement, child)
	}
	return model.estimate(node, replacement)
}

func (model *planModel) costAppend(node *pgexplain.PlanNode, replacement *candidateReplacement) pginternal.Estimate {
	if len(node.Children) == 0 {
		return pginternal.NotEvaluable("APPEND", pginternal.StatusNotEvaluableOperator, "append has no modeled children")
	}
	startup, total, rows := 0.0, 0.0, 0.0
	nonPartialTotal, largestNonPartial, partialTotal := 0.0, 0.0, 0.0
	confidence := analysis.ConfidenceHigh
	for i, childNode := range node.Children {
		child := model.estimate(childNode, replacement)
		if child.Status != pginternal.StatusEvaluable {
			return child
		}
		if i == 0 {
			startup = child.StartupCost
		} else if node.ParallelAware && replacement == nil {
			startup = math.Min(startup, child.StartupCost)
		}
		total += child.TotalCost
		rows += child.Rows
		if childNode.ParallelAware {
			partialTotal += child.TotalCost
		} else {
			nonPartialTotal += child.TotalCost
			largestNonPartial = math.Max(largestNonPartial, child.TotalCost)
		}
		confidence = lowerPublicConfidence(confidence, child.Confidence)
	}
	if replacement == nil && node.TotalCost > 0 {
		nativeChildren := 0.0
		for _, child := range node.Children {
			nativeChildren += child.TotalCost
		}
		unexplained := node.TotalCost - nativeChildren
		allowance := math.Max(1, float64(node.PlanRows)) * model.settings.CPUTupleCost
		if unexplained > allowance {
			if pruned, ok := model.costRuntimePrunedAppend(node); ok {
				return pruned
			}
			return pginternal.NotEvaluable("APPEND", pginternal.StatusNotEvaluableOperator, "Append native cost includes pruned or otherwise unrepresented child work")
		}
	}
	reason := "cost_append sum of child paths"
	if node.ParallelAware && replacement == nil {
		workers := model.parallelWorkerCount(node)
		balancedNonPartial := nonPartialTotal
		if workers > 0 {
			balancedNonPartial = math.Max(largestNonPartial, nonPartialTotal/postgresParallelDivisor(workers))
		}
		total = partialTotal + balancedNonPartial
		if node.PlanRows > 0 {
			rows = float64(node.PlanRows)
		}
		reason = "cost_parallel_append balances non-partial members across workers and sums shared partial paths"
		confidence = lowerPublicConfidence(confidence, analysis.ConfidenceMedium)
	}
	result := safeComposite("APPEND", startup, total, rows, confidence, reason)
	if node.NodeType == "Merge Append" && result.Status == pginternal.StatusEvaluable {
		return pginternal.CostMergeAppend(model.settings, pginternal.MergeAppendInput{Input: result, Streams: len(node.Children)})
	}
	return result
}

func (model *planModel) costRuntimePrunedAppend(node *pgexplain.PlanNode) (pginternal.Estimate, bool) {
	if node == nil || len(node.Children) == 0 || nativeInteger(node.NativeAttrs["Subplans Removed"]) <= 0 {
		return pginternal.Estimate{}, false
	}
	var childNode *pgexplain.PlanNode
	parentOID := uint32(0)
	for _, child := range node.Children {
		relation := model.relation(child)
		if relation == nil || child.NodeType != "Seq Scan" || model.partitionParents[relation.OID] == 0 {
			return pginternal.Estimate{}, false
		}
		if parentOID == 0 {
			parentOID = model.partitionParents[relation.OID]
		} else if model.partitionParents[relation.OID] != parentOID {
			return pginternal.Estimate{}, false
		}
		if childNode == nil || (relation.Tuples > 0 && relation.Pages > 0) {
			childNode = child
		}
	}
	if childNode == nil || parentOID == 0 {
		return pginternal.Estimate{}, false
	}
	siblings := make([]*pgdb.Relation, 0)
	allChildren := 0
	for _, relation := range model.relationsByOID {
		if model.partitionParents[relation.OID] != parentOID {
			continue
		}
		allChildren++
		if relation.Tuples > 0 && relation.Pages > 0 {
			siblings = append(siblings, relation)
		}
	}
	if allChildren < len(node.Children)+nativeInteger(node.NativeAttrs["Subplans Removed"]) || len(siblings) == 0 {
		return pginternal.Estimate{}, false
	}
	sort.Slice(siblings, func(i, j int) bool { return siblings[i].OID < siblings[j].OID })
	qualOperators := 0
	for _, condition := range childNode.Conditions {
		shape, ok := model.planPredicateShape(condition.Expression)
		if ok && len(shape.Terms) > 0 {
			qualOperators += len(shape.Terms)
		} else {
			qualOperators++
		}
	}
	workers := model.parallelWorkerCount(childNode)
	total := 0.0
	for _, sibling := range siblings {
		selectivity := 0.005
		if workers > 0 {
			selectivity = math.Min(1, selectivity*postgresParallelDivisor(workers))
		}
		estimate := pginternal.CostSeqScan(model.settings, pginternal.SeqScanInput{
			Relation: pginternal.RelationStats{
				Pages: float64(sibling.Pages), Tuples: sibling.Tuples, AllVisiblePages: float64(sibling.AllVisiblePages),
			},
			Selectivity: selectivity, QualOperators: qualOperators, ParallelWorkers: workers,
		})
		if estimate.Status != pginternal.StatusEvaluable {
			return pginternal.Estimate{}, false
		}
		total += estimate.TotalCost
	}
	result := safeComposite("APPEND", 0, total, math.Max(1, float64(node.PlanRows)), analysis.ConfidenceMedium,
		"runtime-pruned Append includes modeled scan work for catalog-known nonempty siblings")
	return result, result.Status == pginternal.StatusEvaluable
}

func (model *planModel) costUnique(node *pgexplain.PlanNode, replacement *candidateReplacement) pginternal.Estimate {
	selected := model.costKnownWrapper(node, replacement)
	if replacement == nil || node.Path != "0" || len(node.Children) != 1 ||
		node.Children[0].NodeType != "Sort" || len(node.Children[0].Children) != 1 {
		return selected
	}
	unsortedNode := node.Children[0].Children[0]
	candidateInput := model.estimate(unsortedNode, replacement)
	baselineInput := model.estimate(unsortedNode, nil)
	if candidateInput.Status != pginternal.StatusEvaluable || baselineInput.Status != pginternal.StatusEvaluable ||
		candidateInput.TotalCost >= baselineInput.TotalCost {
		return selected
	}
	hashed := pginternal.CostAggregate(model.settings, pginternal.AggregateInput{
		Input: candidateInput, Strategy: pginternal.AggregateHash,
		GroupColumns: 1, Groups: math.Max(1, float64(node.PlanRows)), Width: float64(max(1, node.PlanWidth)),
	})
	if hashed.Status == pginternal.StatusEvaluable && hashed.Confidence != analysis.ConfidenceLow &&
		selected.Status == pginternal.StatusEvaluable && hashed.TotalCost < selected.TotalCost {
		hashed.Reason += "; root duplicate elimination uses in-memory HashAggregate instead of Sort plus Unique"
		return hashed
	}
	return selected
}

func (model *planModel) costKnownWrapper(node *pgexplain.PlanNode, replacement *candidateReplacement) pginternal.Estimate {
	if len(node.Children) != 1 {
		return pginternal.NotEvaluable(pginternal.PathType(strings.ToUpper(strings.ReplaceAll(node.NodeType, " ", "_"))), pginternal.StatusNotEvaluableOperator, node.NodeType+" requires one modeled child")
	}
	childReplacement := replacement
	if node.NodeType == "LockRows" && replacement != nil {
		copy := *replacement
		copy.forceHeap = true
		childReplacement = &copy
	}
	return model.costKnownWrapperEstimate(node, childReplacement, model.estimate(node.Children[0], childReplacement))
}

func (model *planModel) costKnownWrapperEstimate(node *pgexplain.PlanNode, replacement *candidateReplacement, child pginternal.Estimate) pginternal.Estimate {
	if child.Status != pginternal.StatusEvaluable {
		return child
	}
	if replacement != nil && (node.NodeType == "Gather" || node.NodeType == "Gather Merge") &&
		len(node.Children) == 1 && child.Path == pginternal.PathMergeJoin &&
		node.Children[0].NodeType == "Sort" {
		// The only way a baseline Sort subtree returns a MergeJoin estimate is
		// the structured two-index ordering proof above. Both inputs are serial
		// B-tree paths, so the parallel Sort/Gather Merge scaffold is obsolete.
		child.Rows = math.Max(1, float64(node.PlanRows))
		child.Reason += "; ordered serial join removes obsolete Gather Merge"
		return child
	}
	if replacement != nil && (node.NodeType == "Gather" || node.NodeType == "Gather Merge") &&
		len(node.Children) == 1 && child.Path == pginternal.PathNestedLoop &&
		node.Children[0].NodeType != "Nested Loop" &&
		!parallelAwareOutsideTarget(node.Children[0], replacement.relation) {
		// A candidate-driven parameterized Nested Loop can make the baseline
		// parallel Hash/Merge join scaffold obsolete. Collapse only when no
		// non-target relation still supplies a parallel-aware path.
		child.Rows = math.Max(1, float64(node.PlanRows))
		child.Reason += "; candidate serial join removes obsolete Gather"
		return child
	}
	if replacement != nil && (node.NodeType == "Gather" || node.NodeType == "Gather Merge") &&
		len(node.Children) == 1 && (child.Path == pginternal.PathType("APPEND") || child.Path == pginternal.PathMergeAppend) &&
		model.replacementOnlyRelationSubtree(node.Children[0], replacement) {
		baseline := model.estimate(node.Children[0], nil)
		childRows := math.Max(1, float64(node.Children[0].PlanRows))
		rowMultiplier := math.Max(1, float64(node.PlanRows)/childRows)
		serialNode := model.cloneReplacementRows(node.Children[0], replacement, rowMultiplier)
		serialChild := model.estimate(serialNode, replacement)
		if baseline.Status == pginternal.StatusEvaluable && serialChild.Status == pginternal.StatusEvaluable &&
			serialChild.TotalCost < baseline.TotalCost {
			serialChild.Rows = math.Max(1, float64(node.PlanRows))
			serialChild.Reason += "; partition-child serial index paths remove obsolete Gather"
			return serialChild
		}
	}
	if replacement != nil && (node.NodeType == "Gather" || node.NodeType == "Gather Merge") &&
		targetOnlyRelationSubtree(node.Children[0], replacement.relation) && !planContainsAggregate(node.Children[0]) {
		serialNode := cloneTargetRows(node.Children[0], replacement.relation, float64(max(1, node.PlanRows))/math.Max(1, targetSubtreeRows(node.Children[0], replacement.relation)))
		serialChild := model.estimate(serialNode, replacement)
		baselineChild := model.estimate(serialNode, nil)
		if serialChild.Status == pginternal.StatusEvaluable && baselineChild.Status == pginternal.StatusEvaluable && serialChild.TotalCost < baselineChild.TotalCost {
			// A Gather over one target-relation access path is a property of
			// the baseline parallel path, not a semantic query operator. Once
			// the candidate wins with a serial index path, retain neither the
			// parallel setup nor tuple-transfer charge.
			return serialChild
		}
	}
	startup, total := child.StartupCost, child.TotalCost
	reason := "modeled PostgreSQL wrapper overhead"
	switch node.NodeType {
	case "Hash":
		total = child.TotalCost + child.Rows*model.settings.CPUOperatorCost
		startup = total
		reason = "hash build CPU is charged once without duplicating the child path"
	case "Materialize":
		total += child.Rows * 2 * model.settings.CPUOperatorCost
		reason = "materialized tuple storage CPU; spill remains outside the model"
	case "WindowAgg":
		total += child.Rows * (model.settings.CPUTupleCost + 2*model.settings.CPUOperatorCost)
		reason = "cost_windowagg tuple and window-function CPU simplification"
	case "Subquery Scan", "LockRows":
		total += child.Rows * model.settings.CPUTupleCost
		reason = "PostgreSQL per-output-tuple wrapper CPU"
	case "ModifyTable":
		reason = "ModifyTable retains its source path cost; runtime writes are not execution-time estimates"
	case "Gather", "Gather Merge":
		startup += model.settings.ParallelSetupCost
		transferRows := child.Rows
		if node.PlanRows > 0 {
			transferRows = float64(node.PlanRows)
		}
		total += model.settings.ParallelSetupCost + transferRows*model.settings.ParallelTupleCost
	case "Unique", "SetOp", "Memoize":
		total += child.Rows * model.settings.CPUOperatorCost
	default:
		total += child.Rows * model.settings.CPUOperatorCost
	}
	rows := child.Rows
	if node.PlanRows > 0 {
		rows = float64(node.PlanRows)
	}
	confidence := lowerPublicConfidence(child.Confidence, analysis.ConfidenceMedium)
	if node.NodeType == "ModifyTable" && (strings.EqualFold(node.Operation, "Update") || strings.EqualFold(node.Operation, "Delete")) && planContainsJoin(node.Children[0]) {
		confidence = analysis.ConfidenceLow
		reason = strings.ToUpper(node.Operation) + " source multi-match cardinality and target-row semantics are not proven"
	}
	if node.NodeType == "ModifyTable" && len(node.NativeAttrs["Conflict Resolution"]) > 0 {
		confidence = analysis.ConfidenceLow
		reason = "INSERT ON CONFLICT lookup and target write costs are only partially modeled"
	}
	if node.NodeType == "ModifyTable" && replacement != nil {
		target := model.relation(node)
		if target == nil {
			return pginternal.NotEvaluable("MODIFYTABLE", pginternal.StatusNotEvaluableStats, "DML target relation metadata is unavailable for candidate write-maintenance cost")
		}
		if sameRelation(target, replacement.relation) {
			heightCPU := math.Ceil(math.Log2(math.Max(2, target.Tuples))) * model.settings.CPUOperatorCost
			total += rows * (model.settings.CPUIndexTupleCost + heightCPU)
			reason += "; candidate index write maintenance is included"
		}
	}
	return safeComposite(pginternal.PathType(strings.ToUpper(strings.ReplaceAll(node.NodeType, " ", "_"))), startup, total, rows, confidence, reason)
}

func (model *planModel) replacementOnlyRelationSubtree(node *pgexplain.PlanNode, replacement *candidateReplacement) bool {
	if node == nil || replacement == nil {
		return false
	}
	switch node.NodeType {
	case "Nested Loop", "Hash Join", "Merge Join":
		return false
	}
	if node.Relation != "" || node.RelationOID != 0 {
		return model.replacementAppliesToRelation(model.relation(node), replacement)
	}
	if len(node.Children) == 0 {
		return false
	}
	for _, child := range node.Children {
		if !model.replacementOnlyRelationSubtree(child, replacement) {
			return false
		}
	}
	return true
}

func (model *planModel) cloneReplacementRows(node *pgexplain.PlanNode, replacement *candidateReplacement, multiplier float64) *pgexplain.PlanNode {
	if node == nil {
		return nil
	}
	clone := *node
	clone.Children = append([]*pgexplain.PlanNode(nil), node.Children...)
	if node.Relation != "" || node.RelationOID != 0 {
		if model.replacementAppliesToRelation(model.relation(node), replacement) {
			clone.PlanRows = int64(math.Max(1, math.Round(float64(node.PlanRows)*math.Max(1, multiplier))))
			clone.ParallelAware = false
		}
		return &clone
	}
	for i, child := range node.Children {
		clone.Children[i] = model.cloneReplacementRows(child, replacement, multiplier)
	}
	return &clone
}

func parallelAwareOutsideTarget(node *pgexplain.PlanNode, target *pgdb.Relation) bool {
	if node == nil {
		return false
	}
	if node.Relation != "" || node.RelationOID != 0 {
		if sameRelation(target, &pgdb.Relation{OID: node.RelationOID, Schema: node.Schema, Name: node.Relation}) {
			return false
		}
	}
	if node.ParallelAware {
		return true
	}
	for _, child := range node.Children {
		if parallelAwareOutsideTarget(child, target) {
			return true
		}
	}
	return false
}

func cloneTargetRows(node *pgexplain.PlanNode, target *pgdb.Relation, multiplier float64) *pgexplain.PlanNode {
	if node == nil {
		return nil
	}
	clone := *node
	clone.Children = append([]*pgexplain.PlanNode(nil), node.Children...)
	if node.Relation != "" || node.RelationOID != 0 {
		if sameRelation(target, &pgdb.Relation{OID: node.RelationOID, Schema: node.Schema, Name: node.Relation}) {
			clone.PlanRows = int64(math.Max(1, math.Round(float64(node.PlanRows)*math.Max(1, multiplier))))
			clone.ParallelAware = false
		}
		return &clone
	}
	for i, child := range node.Children {
		clone.Children[i] = cloneTargetRows(child, target, multiplier)
	}
	return &clone
}

func targetSubtreeRows(node *pgexplain.PlanNode, target *pgdb.Relation) float64 {
	if node == nil {
		return 0
	}
	if node.Relation != "" || node.RelationOID != 0 {
		if sameRelation(target, &pgdb.Relation{OID: node.RelationOID, Schema: node.Schema, Name: node.Relation}) {
			return float64(node.PlanRows)
		}
		return 0
	}
	rows := 0.0
	for _, child := range node.Children {
		rows += targetSubtreeRows(child, target)
	}
	return rows
}

func targetOnlyRelationSubtree(node *pgexplain.PlanNode, target *pgdb.Relation) bool {
	if node == nil || target == nil {
		return false
	}
	switch node.NodeType {
	case "Nested Loop", "Hash Join", "Merge Join":
		return false
	}
	if node.Relation != "" || node.RelationOID != 0 {
		return sameRelation(target, &pgdb.Relation{OID: node.RelationOID, Schema: node.Schema, Name: node.Relation})
	}
	if len(node.Children) == 0 {
		return false
	}
	for _, child := range node.Children {
		if !targetOnlyRelationSubtree(child, target) {
			return false
		}
	}
	return true
}

func planContainsJoin(node *pgexplain.PlanNode) bool {
	if node == nil {
		return false
	}
	switch node.NodeType {
	case "Nested Loop", "Hash Join", "Merge Join":
		return true
	}
	for _, child := range node.Children {
		if planContainsJoin(child) {
			return true
		}
	}
	return false
}

func planContainsAggregate(node *pgexplain.PlanNode) bool {
	if node == nil {
		return false
	}
	if node.NodeType == "Aggregate" {
		return true
	}
	for _, child := range node.Children {
		if planContainsAggregate(child) {
			return true
		}
	}
	return false
}

func safeComposite(path pginternal.PathType, startup, total, rows float64, confidence analysis.Confidence, reason string) pginternal.Estimate {
	if startup < 0 || total < startup || rows < 0 || math.IsNaN(startup) || math.IsNaN(total) || math.IsNaN(rows) || math.IsInf(startup, 0) || math.IsInf(total, 0) || math.IsInf(rows, 0) {
		return pginternal.NotEvaluable(path, pginternal.StatusNotEvaluableOverflow, "composite cost arithmetic is unsafe")
	}
	return pginternal.Estimate{Path: path, Status: pginternal.StatusEvaluable, StartupCost: startup, TotalCost: total, Rows: rows, Confidence: confidence, Reason: reason}
}

func (model *planModel) relation(node *pgexplain.PlanNode) *pgdb.Relation {
	if node.RelationOID != 0 {
		if relation := model.relationsByOID[node.RelationOID]; relation != nil {
			return relation
		}
	}
	return model.relationsByName[node.Schema+"\x00"+node.Relation]
}

func (model *planModel) captureParallelWorkers(node *pgexplain.PlanNode, inherited int) {
	if node == nil {
		return
	}
	workers := inherited
	if node.NodeType == "Gather" || node.NodeType == "Gather Merge" {
		if planned := nativeInteger(node.NativeAttrs["Workers Planned"]); planned > 0 {
			workers = planned
		}
	}
	if node.ParallelAware && workers > 0 {
		model.parallelWorkers[node] = workers
	}
	for _, child := range node.Children {
		model.captureParallelWorkers(child, workers)
	}
}

func (model *planModel) captureRequiredColumns(root *pgexplain.PlanNode) {
	model.requiredColumns = make(map[*pgdb.Relation]map[string]struct{})
	model.coverageUnsafe = make(map[*pgdb.Relation]bool)
	model.coverageEvidence = false
	if root == nil {
		return
	}
	encoded, hasOutput := root.NativeAttrs["Output"]
	if !hasOutput {
		return
	}
	var outputs []string
	if json.Unmarshal(encoded, &outputs) != nil {
		return
	}
	model.coverageEvidence = true
	aliases := make(map[string][]*pgdb.Relation)
	var collectAliases func(*pgexplain.PlanNode)
	collectAliases = func(node *pgexplain.PlanNode) {
		if node == nil {
			return
		}
		if relation := model.relation(node); relation != nil {
			for _, qualifier := range []string{node.Alias, node.Relation} {
				if qualifier == "" {
					continue
				}
				aliases[qualifier] = appendUniqueRelation(aliases[qualifier], relation)
			}
		}
		for _, child := range node.Children {
			collectAliases(child)
		}
	}
	collectAliases(root)

	for _, output := range outputs {
		references, err := pgparser.ParsePlanColumnReferences(output)
		if err != nil {
			model.coverageEvidence = false
			return
		}
		for _, reference := range references {
			if !model.addRequiredColumn(reference, root, aliases) {
				model.markSubtreeCoverageUnsafe(root)
			}
		}
	}

	var visit func(*pgexplain.PlanNode)
	visit = func(node *pgexplain.PlanNode) {
		if node == nil {
			return
		}
		for _, condition := range node.Conditions {
			references, err := pgparser.ParsePlanColumnReferences(condition.Expression)
			if err != nil {
				model.markSubtreeCoverageUnsafe(node)
				continue
			}
			for _, reference := range references {
				if !model.addRequiredColumn(reference, node, aliases) {
					model.markSubtreeCoverageUnsafe(node)
				}
			}
		}
		for _, key := range node.SortKeys {
			references, err := pgparser.ParsePlanColumnReferences(key.Expression)
			if err != nil {
				model.markSubtreeCoverageUnsafe(node)
				continue
			}
			for _, reference := range references {
				if !model.addRequiredColumn(reference, node, aliases) {
					model.markSubtreeCoverageUnsafe(node)
				}
			}
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(root)
}

func appendUniqueRelation(relations []*pgdb.Relation, relation *pgdb.Relation) []*pgdb.Relation {
	for _, existing := range relations {
		if existing == relation {
			return relations
		}
	}
	return append(relations, relation)
}

func (model *planModel) addRequiredColumn(reference pgparser.PlanQualifiedColumn, context *pgexplain.PlanNode, aliases map[string][]*pgdb.Relation) bool {
	if reference.Column == "" {
		return false
	}
	var relation *pgdb.Relation
	if reference.Qualifier != "" {
		matches := aliases[reference.Qualifier]
		if len(matches) != 1 {
			for _, match := range matches {
				model.coverageUnsafe[match] = true
			}
			return false
		}
		relation = matches[0]
	} else if direct := model.relation(context); direct != nil {
		relation = direct
	} else {
		relations := model.planSubtreeRelations(context)
		if len(relations) != 1 {
			return false
		}
		relation = relations[0]
	}
	if model.requiredColumns[relation] == nil {
		model.requiredColumns[relation] = make(map[string]struct{})
	}
	model.requiredColumns[relation][reference.Column] = struct{}{}
	return true
}

func (model *planModel) planSubtreeRelations(node *pgexplain.PlanNode) []*pgdb.Relation {
	result := make([]*pgdb.Relation, 0, 2)
	var visit func(*pgexplain.PlanNode)
	visit = func(current *pgexplain.PlanNode) {
		if current == nil {
			return
		}
		if relation := model.relation(current); relation != nil {
			result = appendUniqueRelation(result, relation)
		}
		for _, child := range current.Children {
			visit(child)
		}
	}
	visit(node)
	return result
}

func (model *planModel) markSubtreeCoverageUnsafe(node *pgexplain.PlanNode) {
	for _, relation := range model.planSubtreeRelations(node) {
		model.coverageUnsafe[relation] = true
	}
}

func (model *planModel) parallelWorkerCount(node *pgexplain.PlanNode) int {
	if node == nil {
		return 0
	}
	if workers := model.parallelWorkers[node]; workers > 0 {
		return workers
	}
	if node.ParallelAware || node.NodeType == "Parallel Seq Scan" {
		// Retain a conservative fallback for isolated/synthetic subtrees that
		// do not carry their parent Gather's Workers Planned attribute.
		return 1
	}
	return 0
}

func postgresParallelDivisor(workers int) float64 {
	divisor := float64(workers)
	leaderContribution := 1 - 0.3*float64(workers)
	if leaderContribution > 0 {
		divisor += leaderContribution
	}
	return math.Max(1, divisor)
}

func scanSelectivity(node *pgexplain.PlanNode, relation *pgdb.Relation) float64 {
	if relation == nil || relation.Tuples <= 0 || node.PlanRows <= 0 {
		return 0.005
	}
	return math.Min(1, math.Max(0, float64(node.PlanRows)/relation.Tuples))
}

func sameRelation(left, right *pgdb.Relation) bool {
	if left == nil || right == nil {
		return false
	}
	if left.OID != 0 && right.OID != 0 {
		return left.OID == right.OID
	}
	return left.Schema == right.Schema && left.Name == right.Name
}

func (model *planModel) replacementAppliesToRelation(relation *pgdb.Relation, replacement *candidateReplacement) bool {
	if relation == nil || replacement == nil || replacement.relation == nil {
		return false
	}
	if sameRelation(relation, replacement.relation) {
		return true
	}
	return relation.OID != 0 && replacement.relation.OID != 0 &&
		model.partitionParents[relation.OID] == replacement.relation.OID
}

func estimateCandidateIndex(relation *pgdb.Relation, design pgoptimizer.CandidateDesign) pginternal.IndexStats {
	// PostgreSQL B-tree leaf tuples carry an index-tuple header and heap TID
	// in addition to key/include datums. A 12-byte fixed allowance, combined
	// with the AM's default 90% leaf fill factor below, tracks catalog relpages
	// for both one-key and composite PG17 fixtures without treating heap tuple
	// headers as index storage.
	width := 12.0
	for _, key := range design.Keys {
		width += columnWidth(relation, key.Name)
	}
	for _, include := range design.Include {
		width += columnWidth(relation, include)
	}
	pages := math.Max(1, math.Ceil(relation.Tuples*width/(8192*0.9))+1)
	return pginternal.IndexStats{Pages: pages, Tuples: relation.Tuples, TreeHeight: -1}
}

func candidateIndexCorrelation(relation *pgdb.Relation, design pgoptimizer.CandidateDesign) float64 {
	if relation == nil || len(design.Keys) == 0 {
		return 0
	}
	column := design.Keys[0].Name
	for _, statistic := range relation.Statistics {
		if statistic.Column == column && statistic.HasCorrelation &&
			!math.IsNaN(statistic.Correlation) && !math.IsInf(statistic.Correlation, 0) && math.Abs(statistic.Correlation) <= 1 {
			return statistic.Correlation
		}
	}
	return 0
}

func estimateExistingIndex(relation *pgdb.Relation, index *pgdb.Index) pginternal.IndexStats {
	if index == nil {
		return pginternal.IndexStats{}
	}
	if index.Pages > 0 && index.Tuples > 0 {
		return pginternal.IndexStats{Pages: float64(index.Pages), Tuples: index.Tuples, TreeHeight: -1}
	}
	design := pgoptimizer.CandidateDesign{}
	for _, column := range index.KeyColumns {
		design.Keys = append(design.Keys, pgoptimizer.IndexColumn{Name: column})
	}
	design.Include = append([]string(nil), index.IncludeColumns...)
	return estimateCandidateIndex(relation, design)
}

func findIndex(relation *pgdb.Relation, name string) *pgdb.Index {
	if relation == nil {
		return nil
	}
	for i := range relation.Indexes {
		if relation.Indexes[i].Name == name && relation.Indexes[i].AccessMethod == "btree" && relation.Indexes[i].Valid && relation.Indexes[i].Ready && relation.Indexes[i].Live {
			return &relation.Indexes[i]
		}
	}
	return nil
}

func columnWidth(relation *pgdb.Relation, name string) float64 {
	for _, statistic := range relation.Statistics {
		if statistic.Column == name && statistic.AverageWidth > 0 {
			return float64(statistic.AverageWidth)
		}
	}
	return 8
}

func nativeString(raw json.RawMessage) string {
	var result string
	_ = json.Unmarshal(raw, &result)
	return result
}

func nativePositive(raw json.RawMessage) bool {
	var value float64
	return json.Unmarshal(raw, &value) == nil && value > 0
}

func nativeInteger(raw json.RawMessage) int {
	var value int
	_ = json.Unmarshal(raw, &value)
	return value
}
