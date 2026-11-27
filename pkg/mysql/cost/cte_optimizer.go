package cost

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

const recursiveCTERowSafetyCap int64 = 1_000_000_000_000

func (b *InternalWhatIfBackend) optimizeSimpleCTE(ctx context.Context, query *LogicalQuery,
	design *PhysicalDesign, options OptimizeOptions) (*QueryPlanEstimate, error) {
	if query == nil || query.CTE == nil || query.CTE.Definition == nil {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"CTE definition is unavailable"}}, nil
	}
	definition, err := b.Optimize(ctx, query.CTE.Definition, design, options)
	if err != nil {
		return nil, err
	}
	if definition != nil && definition.UnsupportedScope {
		return definition, nil
	}
	if definition == nil || !definition.Valid || definition.Root == nil {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{fmt.Sprintf("CTE %s definition could not be optimized", query.CTE.Name)}}, nil
	}
	model := NewCostContext(b.DBCtx).Cost
	filterCost := float64(0)
	outputRows := definition.OutputRows
	if query.Root.GetWhereExpr() != nil && (!options.WholeQueryCost || definition.OutputRows > 0) {
		filterCost = float64(definition.OutputRows) * model.RowEvaluateCost
		outputRows = clampRows(float64(definition.OutputRows) * COND_FILTER_EQUALITY)
	}
	inlineTotal := definition.TotalCost + filterCost
	inline := &PlanNode{
		Operator:     PlanCTEInline,
		Children:     []*PlanNode{definition.Root},
		StartupCost:  definition.StartupCost,
		RunCost:      math.Max(inlineTotal-definition.StartupCost, 0),
		TotalCost:    inlineTotal,
		OutputRows:   outputRows,
		RowsExamined: definition.RowsExamined,
		UsedIndexes:  append([]IndexRef(nil), definition.UsedIndexes...),
		Details:      map[string]any{"cte": query.CTE.Name, "strategy": "INLINE", "ref_count": query.CTE.RefCount},
		Pipeline:     definition.Root.Pipeline,
	}

	writeCost := model.MemoryTempTableCreateCost + float64(definition.OutputRows)*model.MemoryTempTableRowCost
	readCost := float64(definition.OutputRows) * model.MemoryTempTableRowCost
	materializedTotal := definition.TotalCost + writeCost + readCost + filterCost
	materialized := &PlanNode{
		Operator:     PlanCTEMaterialize,
		Children:     []*PlanNode{definition.Root},
		StartupCost:  definition.TotalCost + writeCost,
		RunCost:      math.Max(materializedTotal-definition.TotalCost-writeCost, 0),
		TotalCost:    materializedTotal,
		OutputRows:   outputRows,
		RowsExamined: clampRows(float64(definition.RowsExamined) + float64(definition.OutputRows)),
		UsedIndexes:  append([]IndexRef(nil), definition.UsedIndexes...),
		Details:      map[string]any{"cte": query.CTE.Name, "strategy": "MATERIALIZED", "ref_count": query.CTE.RefCount},
		Pipeline:     false,
	}
	root := inline
	if query.CTE.RefCount > 1 && materialized.TotalCost < inline.TotalCost*float64(query.CTE.RefCount) {
		root = materialized
	}
	root = b.applyJoinRootOperatorsWithOptions(query, root, design, options)
	estimate := &QueryPlanEstimate{Valid: true, Root: root, Confidence: definition.Confidence, Warnings: definition.Warnings}
	finalizePlanEstimate(estimate)
	return estimate, nil
}

func (b *InternalWhatIfBackend) optimizeRecursiveCTE(ctx context.Context, query *LogicalQuery,
	design *PhysicalDesign, options OptimizeOptions) (*QueryPlanEstimate, error) {
	if query == nil || query.CTE == nil || query.CTE.Recursive == nil {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"recursive CTE definition is unavailable"}}, nil
	}
	recursive := query.CTE.Recursive
	anchorPlans := make([]*QueryPlanEstimate, 0, len(recursive.AnchorMembers))
	confidence := float64(1)
	var warnings []string
	for i, anchor := range recursive.AnchorMembers {
		plan, err := b.Optimize(ctx, anchor, design, options)
		if err != nil {
			return nil, err
		}
		if plan == nil || !plan.Valid || plan.Root == nil {
			return &QueryPlanEstimate{Valid: false, Unsupported: []string{fmt.Sprintf("recursive CTE anchor member %d could not be optimized", i+1)}}, nil
		}
		anchorPlans = append(anchorPlans, plan)
		confidence = minFloat(confidence, plan.Confidence)
		warnings = append(warnings, plan.Warnings...)
	}
	anchorRoot := anchorPlans[0].Root
	for i := 1; i < len(anchorPlans); i++ {
		op := parser.UnionAll
		if recursive.UnionDistinct {
			op = parser.Union
		}
		anchorRoot = b.combineSetPlans(anchorRoot, anchorPlans[i].Root, op)
	}

	memberTemplates := make([]*recursiveMemberTemplate, 0, len(recursive.RecursiveMembers))
	for i, member := range recursive.RecursiveMembers {
		template, err := b.buildRecursiveMemberTemplate(ctx, member, design, options)
		if err != nil {
			return nil, err
		}
		if template == nil || template.root == nil {
			return &QueryPlanEstimate{Valid: false, Unsupported: []string{fmt.Sprintf("recursive CTE member %d could not be optimized", i+1)}}, nil
		}
		memberTemplates = append(memberTemplates, template)
		confidence = minFloat(confidence, template.confidence)
		warnings = append(warnings, template.warnings...)
	}

	iterations, termination := estimateRecursiveIterations(recursive, options.RecursiveCTEMaxIterations)
	if iterations >= options.RecursiveCTEMaxIterations && termination == "cte_max_recursion_depth" {
		warnings = append(warnings, fmt.Sprintf("recursive CTE has no statically provable termination bound; cost is capped at cte_max_recursion_depth=%d", options.RecursiveCTEMaxIterations))
		confidence = math.Min(confidence, 0.45)
	} else if iterations >= options.RecursiveCTEMaxIterations {
		warnings = append(warnings, fmt.Sprintf("estimated recursion exceeds cte_max_recursion_depth=%d and was capped", options.RecursiveCTEMaxIterations))
		confidence = math.Min(confidence, 0.55)
	}

	model := NewCostContext(b.DBCtx).Cost
	rowWidth := anchorRoot.RowWidth
	if rowWidth <= 0 {
		rowWidth = options.RecursiveCTEDefaultRowWidth
	}
	totalRows := anchorRoot.OutputRows
	deltaRows := anchorRoot.OutputRows
	rowsExamined := anchorRoot.RowsExamined
	totalCost := anchorRoot.TotalCost + model.MemoryTempTableCreateCost
	writeCost := float64(deltaRows) * model.MemoryTempTableRowCost
	totalCost += writeCost
	spilled := totalRows > 0 && totalRows > options.RecursiveCTEMemoryBytes/rowWidth
	if spilled {
		totalCost += model.DiskTempTableCreateCost
		writeCost = float64(deltaRows) * model.DiskTempTableRowCost
		totalCost = anchorRoot.TotalCost + model.DiskTempTableCreateCost + writeCost
	}
	deltaHistory := []int64{deltaRows}
	usedIndexes := append([]IndexRef(nil), anchorRoot.UsedIndexes...)
	children := []*PlanNode{anchorRoot}
	for _, template := range memberTemplates {
		children = append(children, template.root)
		usedIndexes = mergeIndexRefs(usedIndexes, template.root.UsedIndexes)
	}
	rowCapReached := false

	for round := 0; round < iterations && deltaRows > 0; round++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rowCost := model.MemoryTempTableRowCost
		if spilled {
			rowCost = model.DiskTempTableRowCost
		}
		totalCost += float64(deltaRows) * rowCost // read the previous round's delta table
		generated := int64(0)
		for _, template := range memberTemplates {
			totalCost += float64(deltaRows) * template.costPerInput
			rowsExamined = clampRows(float64(rowsExamined) + float64(deltaRows)*float64(template.rowsExaminedPerInput))
			memberRows := clampRows(float64(deltaRows) * template.rowsPerInput)
			generated = clampRows(float64(generated) + float64(memberRows))
		}
		if recursive.UnionDistinct && generated > 0 {
			totalCost += float64(generated) * model.KeyCompareCost
			generated = estimateRecursiveDistinctDelta(generated, totalRows, round)
		}
		if generated > recursiveCTERowSafetyCap-totalRows {
			generated = recursiveMaxInt64(recursiveCTERowSafetyCap-totalRows, 0)
			rowCapReached = true
		}
		if generated <= 0 {
			deltaRows = 0
			deltaHistory = append(deltaHistory, 0)
			break
		}
		willSpill := totalRows+generated > options.RecursiveCTEMemoryBytes/rowWidth
		if willSpill && !spilled {
			spilled = true
			totalCost += model.DiskTempTableCreateCost
		}
		if spilled {
			rowCost = model.DiskTempTableRowCost
		}
		totalCost += float64(generated) * rowCost
		totalRows += generated
		deltaRows = generated
		deltaHistory = append(deltaHistory, deltaRows)
		if rowCapReached {
			break
		}
	}
	if rowCapReached {
		warnings = append(warnings, fmt.Sprintf("recursive CTE cardinality reached the safety cap of %d rows", recursiveCTERowSafetyCap))
		confidence = math.Min(confidence, 0.35)
	}

	readCost := float64(totalRows) * map[bool]float64{false: model.MemoryTempTableRowCost, true: model.DiskTempTableRowCost}[spilled]
	filterCost := float64(0)
	outputRows := totalRows
	if query.Root.GetWhereExpr() != nil {
		filterCost = float64(totalRows) * model.RowEvaluateCost
		outputRows = clampRows(float64(totalRows) * COND_FILTER_EQUALITY)
	}
	totalCost += readCost + filterCost
	root := &PlanNode{
		Operator:     PlanRecursiveCTE,
		Children:     children,
		StartupCost:  totalCost,
		TotalCost:    totalCost,
		OutputRows:   outputRows,
		RowsExamined: clampRows(float64(rowsExamined) + float64(totalRows)),
		RowWidth:     rowWidth,
		Properties:   PhysicalProperties{Materialized: true},
		UsedIndexes:  usedIndexes,
		Details: map[string]any{
			"cte": query.CTE.Name, "strategy": "RECURSIVE_MATERIALIZED",
			"iterations": len(deltaHistory) - 1, "estimated_iterations": iterations,
			"delta_rows": deltaHistory, "total_rows": totalRows,
			"termination": termination, "cte_max_recursion_depth": options.RecursiveCTEMaxIterations,
			"union_distinct": recursive.UnionDistinct, "spilled_to_disk": spilled,
			"memory_limit_bytes": options.RecursiveCTEMemoryBytes,
		},
		Pipeline: false,
	}
	root = b.applyJoinRootOperatorsWithOptions(query, root, design, options)
	estimate := &QueryPlanEstimate{Valid: true, Root: root, Confidence: confidence, Warnings: uniqueCostStrings(warnings)}
	finalizePlanEstimate(estimate)
	return estimate, nil
}

type recursiveMemberTemplate struct {
	root                 *PlanNode
	costPerInput         float64
	rowsPerInput         float64
	rowsExaminedPerInput int64
	confidence           float64
	warnings             []string
}

func (b *InternalWhatIfBackend) buildRecursiveMemberTemplate(ctx context.Context,
	member *LogicalRecursiveMember, design *PhysicalDesign, options OptimizeOptions) (*recursiveMemberTemplate, error) {
	model := NewCostContext(b.DBCtx).Cost
	filterSelectivity := recursiveMemberSelectivity(member)
	if len(member.Tables) == 0 {
		costPerInput := model.RowEvaluateCost
		root := &PlanNode{
			Operator: PlanFilter, RunCost: costPerInput, TotalCost: costPerInput,
			OutputRows: 1, RowsExamined: 1,
			Details: map[string]any{"recursive_member": true, "per_delta_row": true}, Pipeline: true,
		}
		return &recursiveMemberTemplate{
			root: root, costPerInput: costPerInput, rowsPerInput: math.Max(filterSelectivity, 0.000001),
			rowsExaminedPerInput: 1, confidence: 0.7,
			warnings: []string{"recursive member cardinality uses a heuristic growth estimate"},
		}, nil
	}
	root, confidence, warnings, err := b.optimizeRecursiveMemberJoinGraph(ctx, member, design, options)
	if err != nil || root == nil {
		return nil, err
	}
	rowsPerInput := math.Max(float64(root.OutputRows)*filterSelectivity, 0.000001)
	costPerInput := root.TotalCost + model.RowEvaluateCost
	root.OutputRows = clampRows(rowsPerInput)
	root.CostRows = root.OutputRows
	root.TotalCost = costPerInput
	root.RunCost = math.Max(costPerInput-root.StartupCost, 0)
	if root.Details == nil {
		root.Details = make(map[string]any)
	}
	root.Details["recursive_member"] = true
	root.Details["per_delta_row"] = true
	root.Details["physical_table_count"] = len(member.Tables)
	return &recursiveMemberTemplate{
		root: root, costPerInput: costPerInput, rowsPerInput: rowsPerInput,
		rowsExaminedPerInput: root.RowsExamined,
		confidence:           minFloat(confidence, 0.65),
		warnings:             uniqueCostStrings(warnings),
	}, nil
}

func (b *InternalWhatIfBackend) optimizeRecursiveMemberJoinGraph(ctx context.Context,
	member *LogicalRecursiveMember, design *PhysicalDesign, options OptimizeOptions) (*PlanNode, float64, []string, error) {
	model := NewCostContext(b.DBCtx).Cost
	self := &joinMemoEntry{plan: &PlanNode{
		Operator: PlanCTEInline, RunCost: model.RowEvaluateCost, TotalCost: model.RowEvaluateCost,
		OutputRows: 1, CostRows: 1, RowsExamined: 1,
		Details: map[string]any{"recursive_delta": true}, Pipeline: true,
	}, confidence: 0.75}
	base := make(map[int]*joinMemoEntry, len(member.Tables))
	for _, table := range member.Tables {
		entry, err := b.estimateJoinBaseTable(ctx, table, design, nil, options)
		if err != nil {
			return nil, 0, nil, err
		}
		if entry == nil || entry.plan == nil {
			return nil, 0, nil, fmt.Errorf("recursive member table %s has no access path", table.Alias)
		}
		base[table.ID] = entry
	}
	states := map[int]*joinMemoEntry{1: self}
	fullMask := (1 << (len(member.Tables) + 1)) - 1
	for mask := 1; mask <= fullMask; mask++ {
		state := states[mask]
		if state == nil || state.plan == nil {
			continue
		}
		for _, table := range member.Tables {
			bit := 1 << table.ID
			if mask&bit != 0 {
				continue
			}
			predicates := connectingJoinPredicates(member.Joins, mask, table.ID)
			if len(predicates) == 0 {
				continue
			}
			baseEntry := base[table.ID]
			lookup, lookupConfidence, lookupWarnings := b.parameterizedLookupPlanWithResiduals(
				table, predicates, member.Residuals, design, baseEntry.plan, options)
			rows, rowConfidence, rowWarnings := b.estimateRecursiveJoinRows(member, predicates,
				state.plan.OutputRows, baseEntry.plan.OutputRows)
			costRows, _, _ := b.estimateRecursiveJoinRows(member, predicates,
				planCostRows(state.plan), planCostRows(baseEntry.plan))
			plan := buildNestedLoopPlan(state.plan, lookup, rows, costRows, predicates)
			confidence := minFloat(state.confidence, baseEntry.confidence, lookupConfidence, rowConfidence)
			warnings := uniqueCostStrings(append(append(append(append([]string(nil), state.warnings...),
				baseEntry.warnings...), lookupWarnings...), rowWarnings...))
			if bka := b.buildBatchedKeyAccessPlan(state.plan, lookup, table, rows, costRows, predicates, options); bka != nil && bka.TotalCost < plan.TotalCost {
				plan = bka
				confidence = minFloat(confidence, 0.62)
			}
			if hasEquiJoinPredicate(predicates) {
				hash := b.buildHashJoinPlan(state.plan, baseEntry.plan, rows, costRows, predicates)
				if hash.TotalCost < plan.TotalCost {
					plan = hash
				}
			}
			nextMask := mask | bit
			candidate := &joinMemoEntry{plan: plan, confidence: confidence, warnings: warnings}
			if current := states[nextMask]; current == nil || candidate.plan.TotalCost < current.plan.TotalCost {
				states[nextMask] = candidate
			}
		}
	}
	best := states[fullMask]
	if best == nil || best.plan == nil {
		return nil, 0, nil, fmt.Errorf("recursive member JOIN graph could not be connected from the recursive input")
	}
	return best.plan, best.confidence, best.warnings, nil
}

func (b *InternalWhatIfBackend) estimateRecursiveJoinRows(member *LogicalRecursiveMember,
	predicates []LogicalJoinPredicate, leftRows, rightRows int64) (int64, float64, []string) {
	rows := math.Max(float64(leftRows), 1) * math.Max(float64(rightRows), 1)
	confidence := 0.7
	var warnings []string
	for _, predicate := range predicates {
		if !isEquiJoinPredicate(predicate) {
			rows *= nonEquiJoinSelectivity(predicate.Op)
			confidence = minFloat(confidence, 0.45)
			warnings = append(warnings, fmt.Sprintf("recursive non-equality JOIN predicate %s uses heuristic selectivity", joinPredicateDetail(predicate)))
			continue
		}
		leftNDV := b.recursiveMemberColumnNDV(member, predicate.Left)
		rightNDV := b.recursiveMemberColumnNDV(member, predicate.Right)
		rows /= math.Max(math.Max(leftNDV, rightNDV), 1)
	}
	return clampRows(rows), confidence, warnings
}

func (b *InternalWhatIfBackend) recursiveMemberColumnNDV(member *LogicalRecursiveMember, ref ColumnRef) float64 {
	if ref.TableID == 0 {
		return 1
	}
	for _, table := range member.Tables {
		if table.ID == ref.TableID {
			if info := b.tableInfoForLogical(table); info != nil {
				if column := info.GetColumnStats(ref.Column); column != nil && column.DistinctCount > 0 {
					return float64(column.DistinctCount)
				}
			}
		}
	}
	return 10
}

func recursiveMemberSelectivity(member *LogicalRecursiveMember) float64 {
	stmt, ok := member.Statement.(*parser.SelectStmt)
	if !ok || stmt.Where == nil {
		return 1
	}
	// A statically bounded linear recursion is modeled round-by-round below;
	// applying the generic comparison selectivity as well would undercount it.
	if recursiveMemberHasLinearBound(stmt) || recursiveMemberHasDeterministicNumericBound(stmt) {
		return 1
	}
	return clampSelectivity(estimateExprTreeSelectivity(stmt.Where, nil))
}

func recursiveMemberHasDeterministicNumericBound(stmt *parser.SelectStmt) bool {
	if stmt == nil || stmt.Where == nil || stmt.Fields == nil || len(stmt.Fields.Fields) == 0 {
		return false
	}
	columns := expressionColumnNames(stmt.Fields.Fields[0].Expr)
	for _, column := range expressionColumnNames(stmt.Where) {
		if !containsCostString(columns, column) {
			columns = append(columns, column)
		}
	}
	if len(columns) != 1 {
		return false
	}
	env := map[string]float64{columns[0]: 1}
	_, stepOK := evalRecursiveNumericExpr(stmt.Fields.Fields[0].Expr, env)
	_, whereOK := evalRecursiveNumericExpr(stmt.Where, env)
	return stepOK && whereOK
}

func recursiveMemberHasLinearBound(stmt *parser.SelectStmt) bool {
	if stmt == nil || stmt.Fields == nil || len(stmt.Fields.Fields) == 0 {
		return false
	}
	stepExpr, ok := stmt.Fields.Fields[0].Expr.(*parser.BinaryOperationExpr)
	if !ok || (stepExpr.Op != parser.OpPlus && stepExpr.Op != parser.OpMinus) {
		return false
	}
	column, ok := stepExpr.L.(*parser.ColumnNameExpr)
	return ok && column.Name != nil && findRecursiveBoundComparison(stmt.Where, column.Name.GetColumnNameL()) != nil
}

func estimateRecursiveIterations(recursive *LogicalRecursiveCTE, maxIterations int) (int, string) {
	best := -1
	for _, member := range recursive.RecursiveMembers {
		stmt, ok := member.Statement.(*parser.SelectStmt)
		if !ok {
			continue
		}
		anchor := firstAnchorSelect(recursive.AnchorMembers)
		if iterations, ok := inferLinearRecursiveIterations(stmt, anchor); ok && iterations > best {
			best = iterations
		}
		if iterations, ok := inferSimulatedRecursiveIterations(stmt, anchor, maxIterations); ok && iterations > best {
			best = iterations
		}
	}
	if best >= 0 {
		if best > maxIterations {
			return maxIterations, "linear_predicate_bound"
		}
		if anchor := firstAnchorSelect(recursive.AnchorMembers); anchor != nil {
			for _, member := range recursive.RecursiveMembers {
				if stmt, ok := member.Statement.(*parser.SelectStmt); ok {
					if simulated, ok := inferSimulatedRecursiveIterations(stmt, anchor, maxIterations); ok && simulated == best &&
						!recursiveMemberHasLinearBound(stmt) {
						return best, "simulated_nonlinear_predicate_bound"
					}
				}
			}
		}
		return best, "linear_predicate_bound"
	}
	return maxIterations, "cte_max_recursion_depth"
}

func firstAnchorSelect(anchors []*LogicalQuery) *parser.SelectStmt {
	for _, anchor := range anchors {
		if stmt, ok := anchor.Statement.(*parser.SelectStmt); ok {
			return stmt
		}
	}
	return nil
}

func inferLinearRecursiveIterations(recursive, anchor *parser.SelectStmt) (int, bool) {
	if recursive == nil || anchor == nil || recursive.Fields == nil || anchor.Fields == nil ||
		len(recursive.Fields.Fields) == 0 || len(anchor.Fields.Fields) == 0 {
		return 0, false
	}
	start, ok := numericExprValue(anchor.Fields.Fields[0].Expr)
	if !ok {
		return 0, false
	}
	stepExpr, ok := recursive.Fields.Fields[0].Expr.(*parser.BinaryOperationExpr)
	if !ok || (stepExpr.Op != parser.OpPlus && stepExpr.Op != parser.OpMinus) {
		return 0, false
	}
	column, ok := stepExpr.L.(*parser.ColumnNameExpr)
	if !ok || column.Name == nil {
		return 0, false
	}
	step, ok := numericExprValue(stepExpr.R)
	if !ok || step == 0 {
		return 0, false
	}
	if stepExpr.Op == parser.OpMinus {
		step = -step
	}
	comparison := findRecursiveBoundComparison(recursive.Where, column.Name.GetColumnNameL())
	if comparison == nil {
		return 0, false
	}
	bound, ok := numericExprValue(comparison.R)
	if !ok {
		return 0, false
	}
	distance := bound - start
	var rounds int64
	switch comparison.Op {
	case parser.OpLT:
		if step <= 0 || distance <= 0 {
			return 0, false
		}
		rounds = int64(math.Ceil(float64(distance) / float64(step)))
	case parser.OpLE:
		if step <= 0 || distance < 0 {
			return 0, false
		}
		rounds = distance/step + 1
	case parser.OpGT:
		if step >= 0 || distance >= 0 {
			return 0, false
		}
		rounds = int64(math.Ceil(float64(-distance) / float64(-step)))
	case parser.OpGE:
		if step >= 0 || distance > 0 {
			return 0, false
		}
		rounds = (-distance)/(-step) + 1
	default:
		return 0, false
	}
	if rounds < 0 || rounds > math.MaxInt32 {
		return 0, false
	}
	return int(rounds), true
}

// inferSimulatedRecursiveIterations proves a bound for deterministic scalar
// numeric recurrences such as n*2, n+n, MOD/POWER, and compound predicates.
// It is intentionally conservative: expressions involving more than one state
// column or a physical-table value fall back to cte_max_recursion_depth.
func inferSimulatedRecursiveIterations(recursive, anchor *parser.SelectStmt, maxIterations int) (int, bool) {
	if recursive == nil || anchor == nil || recursive.Where == nil || recursive.Fields == nil || anchor.Fields == nil ||
		len(recursive.Fields.Fields) == 0 || len(anchor.Fields.Fields) == 0 || maxIterations <= 0 {
		return 0, false
	}
	step := recursive.Fields.Fields[0].Expr
	columns := expressionColumnNames(step)
	whereColumns := expressionColumnNames(recursive.Where)
	for _, column := range whereColumns {
		if !containsCostString(columns, column) {
			columns = append(columns, column)
		}
	}
	if len(columns) != 1 {
		return 0, false
	}
	start, ok := evalRecursiveNumericExpr(anchor.Fields.Fields[0].Expr, nil)
	if !ok || math.IsNaN(start) || math.IsInf(start, 0) {
		return 0, false
	}
	column := columns[0]
	current := start
	seen := make(map[string]bool)
	for round := 0; round < maxIterations; round++ {
		env := map[string]float64{column: current}
		condition, ok := evalRecursiveNumericExpr(recursive.Where, env)
		if !ok {
			return 0, false
		}
		if condition == 0 {
			return round, true
		}
		next, ok := evalRecursiveNumericExpr(step, env)
		if !ok || math.IsNaN(next) || math.IsInf(next, 0) {
			return 0, false
		}
		key := fmt.Sprintf("%.17g", next)
		if seen[key] {
			return 0, false
		}
		seen[key] = true
		current = next
	}
	return 0, false
}

func containsCostString(values []string, wanted string) bool {
	for _, value := range values {
		if strings.EqualFold(value, wanted) {
			return true
		}
	}
	return false
}

func evalRecursiveNumericExpr(expr parser.ExprNode, env map[string]float64) (float64, bool) {
	switch node := expr.(type) {
	case *parser.ValueExpr:
		return numericValue(node.GetValue())
	case *parser.ColumnNameExpr:
		if node.Name == nil || env == nil {
			return 0, false
		}
		value, ok := env[strings.ToLower(node.Name.GetColumnNameL())]
		return value, ok
	case *parser.ParenthesesExpr:
		return evalRecursiveNumericExpr(node.Expr, env)
	case *parser.UnaryOperationExpr:
		value, ok := evalRecursiveNumericExpr(node.V, env)
		if !ok {
			return 0, false
		}
		switch node.Op {
		case parser.OpPlus:
			return value, true
		case parser.OpMinus:
			return -value, true
		case parser.OpNot, parser.OpNot2:
			if value == 0 {
				return 1, true
			}
			return 0, true
		default:
			return 0, false
		}
	case *parser.BinaryOperationExpr:
		left, leftOK := evalRecursiveNumericExpr(node.L, env)
		right, rightOK := evalRecursiveNumericExpr(node.R, env)
		if !leftOK || !rightOK {
			return 0, false
		}
		switch node.Op {
		case parser.OpPlus:
			return left + right, true
		case parser.OpMinus:
			return left - right, true
		case parser.OpMul:
			return left * right, true
		case parser.OpDiv:
			if right == 0 {
				return 0, false
			}
			return left / right, true
		case parser.OpIntDiv:
			if right == 0 {
				return 0, false
			}
			return math.Trunc(left / right), true
		case parser.OpMod:
			if right == 0 {
				return 0, false
			}
			return math.Mod(left, right), true
		case parser.OpLT:
			return boolCostNumber(left < right), true
		case parser.OpLE:
			return boolCostNumber(left <= right), true
		case parser.OpGT:
			return boolCostNumber(left > right), true
		case parser.OpGE:
			return boolCostNumber(left >= right), true
		case parser.OpEQ, parser.OpNullEQ:
			return boolCostNumber(left == right), true
		case parser.OpNE:
			return boolCostNumber(left != right), true
		case parser.OpLogicAnd:
			return boolCostNumber(left != 0 && right != 0), true
		case parser.OpLogicOr:
			return boolCostNumber(left != 0 || right != 0), true
		default:
			return 0, false
		}
	case *parser.BetweenExpr:
		value, valueOK := evalRecursiveNumericExpr(node.Expr, env)
		lower, lowerOK := evalRecursiveNumericExpr(node.Left, env)
		upper, upperOK := evalRecursiveNumericExpr(node.Right, env)
		if !valueOK || !lowerOK || !upperOK {
			return 0, false
		}
		matched := value >= lower && value <= upper
		if node.Not {
			matched = !matched
		}
		return boolCostNumber(matched), true
	case *parser.PatternInExpr:
		value, ok := evalRecursiveNumericExpr(node.Expr, env)
		if !ok || node.Sel != nil {
			return 0, false
		}
		matched := false
		for _, item := range node.List {
			candidate, ok := evalRecursiveNumericExpr(item, env)
			if !ok {
				return 0, false
			}
			matched = matched || candidate == value
		}
		if node.Not {
			matched = !matched
		}
		return boolCostNumber(matched), true
	case *parser.FuncCallExpr:
		args := make([]float64, len(node.Args))
		for i, arg := range node.Args {
			value, ok := evalRecursiveNumericExpr(arg, env)
			if !ok {
				return 0, false
			}
			args[i] = value
		}
		switch strings.ToLower(node.FnName.L) {
		case "abs":
			if len(args) == 1 {
				return math.Abs(args[0]), true
			}
		case "ceil", "ceiling":
			if len(args) == 1 {
				return math.Ceil(args[0]), true
			}
		case "floor":
			if len(args) == 1 {
				return math.Floor(args[0]), true
			}
		case "power", "pow":
			if len(args) == 2 {
				return math.Pow(args[0], args[1]), true
			}
		}
		return 0, false
	default:
		return 0, false
	}
}

func boolCostNumber(value bool) float64 {
	if value {
		return 1
	}
	return 0
}

func findRecursiveBoundComparison(expr parser.ExprNode, column string) *parser.BinaryOperationExpr {
	switch e := expr.(type) {
	case *parser.ParenthesesExpr:
		return findRecursiveBoundComparison(e.Expr, column)
	case *parser.BinaryOperationExpr:
		if e.Op == parser.OpLogicAnd {
			if found := findRecursiveBoundComparison(e.L, column); found != nil {
				return found
			}
			return findRecursiveBoundComparison(e.R, column)
		}
		if e.Op != parser.OpLT && e.Op != parser.OpLE && e.Op != parser.OpGT && e.Op != parser.OpGE {
			return nil
		}
		left, ok := e.L.(*parser.ColumnNameExpr)
		if ok && left.Name != nil && strings.EqualFold(left.Name.GetColumnNameL(), column) {
			return e
		}
	}
	return nil
}

func numericExprValue(expr parser.ExprNode) (int64, bool) {
	return integerExprValue(expr)
}

func estimateRecursiveDistinctDelta(generated, totalRows int64, round int) int64 {
	if generated <= 0 {
		return 0
	}
	if totalRows <= 0 {
		return generated
	}
	survival := 1 / math.Sqrt(float64(round+1))
	if survival < 0.1 {
		survival = 0.1
	}
	return clampRows(float64(generated) * survival)
}

func recursiveMaxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
