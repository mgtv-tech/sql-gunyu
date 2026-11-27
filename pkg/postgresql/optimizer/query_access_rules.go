package optimizer

import (
	"encoding/json"
	"math"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// QueryAccessRules returns the combined PostgreSQL query access diagnostics.
func QueryAccessRules() []Rule {
	return queryAccessRules(analysis.DefaultDiagnosticPolicy().Thresholds, DefaultRulePolicy())
}

func queryAccessRules(thresholds analysis.DiagnosticThresholds, policy RulePolicy) []Rule {
	return []Rule{
		filterColumnWithoutUsableIndexRule{minimumRows: thresholds.LargeTableRows, maximumFraction: policy.FilterColumnMaximumFraction},
		partitionKeyNotFilteredRule{},
	}
}

type filterColumnWithoutUsableIndexRule struct {
	minimumRows     int64
	maximumFraction float64
}

func (filterColumnWithoutUsableIndexRule) Name() string {
	return "PG.FILTER_COLUMN_WITHOUT_USABLE_INDEX"
}
func (filterColumnWithoutUsableIndexRule) SubRules() []string        { return nil }
func (filterColumnWithoutUsableIndexRule) Requirements() Requirement { return RequiresBoth }
func (rule filterColumnWithoutUsableIndexRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if !catalogContextAvailable(ctx) || ctx.Plan == nil || rule.minimumRows <= 0 ||
		math.IsNaN(rule.maximumFraction) || rule.maximumFraction <= 0 || rule.maximumFraction >= 1 {
		return nil
	}
	constrained := filterEqualityConstraints(ctx)
	seen := make(map[whereIndexKey]bool)
	var issues []*analysis.Issue
	for _, fact := range ctx.Statement.Conditions {
		if fact.Kind != parser.ConditionIndexPredicate || fact.Clause != "WHERE" {
			continue
		}
		column, ok := resolveCatalogColumn(ctx, fact.Column)
		if !ok || column.binding.Reference.HasColumnAliases {
			continue
		}
		key := whereIndexIdentity(column)
		if seen[key] || !catalogLargeRelation(column.relation, rule.minimumRows) ||
			filterCatalogPathMayApply(column, fact, constrained) {
			continue
		}
		scan, outputRows := matchingSelectiveSeqScan(ctx, column, fact, rule.maximumFraction)
		if scan == nil {
			continue
		}
		seen[key] = true
		issues = append(issues, catalogIssue(ctx, rule.Name(), "WHERE", "PERFORMANCE", column, fact.Location,
			filterColumnWithoutUsableIndexDescriptionMessage, map[string]any{
				"Column": column.column.Name, "Rows": int64(math.Ceil(outputRows)), "TableRows": int64(column.relation.Tuples),
			}))
	}
	return issues
}

func filterEqualityConstraints(ctx *AnalyzeContext) map[whereIndexKey]bool {
	result := make(map[whereIndexKey]bool)
	for _, fact := range ctx.Statement.Conditions {
		if fact.Kind != parser.ConditionIndexPredicate || (fact.Clause != "WHERE" && fact.Clause != "JOIN_ON") ||
			(fact.Operator != "=" && fact.Operator != "IS NULL") {
			continue
		}
		if column, ok := resolveCatalogColumn(ctx, fact.Column); ok && !column.binding.Reference.HasColumnAliases {
			result[whereIndexIdentity(column)] = true
		}
	}
	return result
}

func filterCatalogPathMayApply(column catalogColumn, fact parser.Condition, constrained map[whereIndexKey]bool) bool {
	for _, index := range column.relation.Indexes {
		if !liveCatalogIndex(index) {
			continue
		}
		if filterIndexExpressionUncertain(index, column.column.Name) || filterPartialIndexUncertain(index, column.column.Name) {
			return true
		}
		position := -1
		for i, key := range index.KeyColumns {
			if key == "" {
				if index.Expression == "" {
					return true
				}
				continue
			}
			if key == column.column.Name {
				position = i
				break
			}
		}
		if position < 0 {
			continue
		}
		// Non-B-tree access methods and non-default B-tree semantics may support
		// the predicate, but the available catalog model cannot prove they do not.
		if index.AccessMethod != "btree" || !ordinaryCatalogBTree(index, column.relation) {
			return true
		}
		usable := true
		for _, preceding := range index.KeyColumns[:position] {
			if !constrained[whereIndexKey{binding: column.binding, column: preceding}] {
				usable = false
				break
			}
		}
		if usable && filterBTreeOperator(fact.Operator) {
			return true
		}
	}
	return false
}

func filterIndexExpressionUncertain(index pgdb.Index, column string) bool {
	if index.Expression == "" {
		return false
	}
	refs, err := parser.ParsePlanColumnReferences(index.Expression)
	if err != nil || len(refs) == 0 {
		return true
	}
	for _, ref := range refs {
		if ref.Column == column {
			return true
		}
	}
	return false
}

func filterPartialIndexUncertain(index pgdb.Index, column string) bool {
	if index.Predicate == "" {
		return false
	}
	for _, key := range index.KeyColumns {
		if key == "" || key == column {
			return true
		}
	}
	refs, err := parser.ParsePlanColumnReferences(index.Predicate)
	if err != nil || len(refs) == 0 {
		return true
	}
	for _, ref := range refs {
		if ref.Column == column {
			return true
		}
	}
	return false
}

func filterBTreeOperator(operator string) bool {
	switch operator {
	case "=", "<", "<=", ">", ">=", "BETWEEN", "IS NULL":
		return true
	}
	return false
}

func matchingSelectiveSeqScan(ctx *AnalyzeContext, column catalogColumn, fact parser.Condition, maximumFraction float64) (*explain.PlanNode, float64) {
	var matched *explain.PlanNode
	matchedRows := math.Inf(1)
	walkPlanWithWorkers(ctx.Plan.Root, 0, true, func(node *explain.PlanNode, workers int, workerEvidence bool) {
		if !catalogSeqScan(node) || node.PlanRows <= 0 || !catalogPlanMatches(ctx, node, column) || !nativeFilterMatches(ctx, node, column, fact.Operator) {
			return
		}
		rows := float64(node.PlanRows)
		if node.NodeType == "Parallel Seq Scan" || node.ParallelAware {
			if !workerEvidence || workers <= 0 {
				return
			}
			rows *= postgresWorkerDivisor(workers)
		}
		if rows/column.relation.Tuples <= maximumFraction && rows < matchedRows {
			matched, matchedRows = node, rows
		}
	})
	return matched, matchedRows
}

func nativeFilterMatches(ctx *AnalyzeContext, node *explain.PlanNode, column catalogColumn, operator string) bool {
	for _, condition := range node.Conditions {
		if condition.Kind != "Filter" {
			continue
		}
		terms, ok := parser.ParsePlanFilterTerms(condition.Expression)
		if !ok {
			continue
		}
		operatorMatched := false
		allSameColumn := true
		for _, term := range terms {
			if !planFilterColumnMatches(ctx, term.Column, column) {
				allSameColumn = false
				break
			}
			operatorMatched = operatorMatched || filterOperatorsMatch(operator, term.Operator)
		}
		if allSameColumn && operatorMatched {
			return true
		}
	}
	return false
}

func planFilterColumnMatches(ctx *AnalyzeContext, ref parser.ColumnReference, column catalogColumn) bool {
	if ref.Column.Value != column.column.Name {
		return false
	}
	bindingName := column.binding.Reference.Alias.Value
	if bindingName == "" {
		bindingName = column.binding.Reference.Name.Value
	}
	if ref.Schema.Value != "" {
		return column.binding.Reference.Alias.Value == "" && ref.Schema.Value == column.relation.Schema && ref.Relation.Value == column.relation.Name
	}
	if ref.Relation.Value != "" {
		return ref.Relation.Value == bindingName
	}
	matches := 0
	for i := range ctx.Bound.Relations {
		if catalogRelation(ctx, &ctx.Bound.Relations[i]) == column.relation {
			matches++
		}
	}
	return matches == 1
}

func filterOperatorsMatch(source, planned string) bool {
	if source == planned {
		return true
	}
	if source == "BETWEEN" {
		return planned == "BETWEEN" || planned == ">=" || planned == "<="
	}
	return source == "<" && planned == ">" || source == ">" && planned == "<" ||
		source == "<=" && planned == ">=" || source == ">=" && planned == "<="
}

func walkPlanWithWorkers(node *explain.PlanNode, workers int, workerEvidence bool, visit func(*explain.PlanNode, int, bool)) {
	if node == nil {
		return
	}
	visit(node, workers, workerEvidence)
	nextWorkers, nextEvidence := workers, workerEvidence
	if node.NodeType == "Gather" || node.NodeType == "Gather Merge" {
		value, present, valid := nonNegativeNativeInteger(node.NativeAttrs["Workers Planned"])
		nextEvidence = present && valid && value > 0
		if nextEvidence {
			nextWorkers = int(value)
		}
	}
	for _, child := range node.Children {
		walkPlanWithWorkers(child, nextWorkers, nextEvidence, visit)
	}
}

func postgresWorkerDivisor(workers int) float64 {
	divisor := float64(workers)
	if leader := 1 - 0.3*float64(workers); leader > 0 {
		divisor += leader
	}
	return math.Max(1, divisor)
}

type partitionKeyNotFilteredRule struct{}

func (partitionKeyNotFilteredRule) Name() string { return "PG.PARTITION_KEY_NOT_FILTERED" }
func (partitionKeyNotFilteredRule) SubRules() []string {
	return nil
}
func (partitionKeyNotFilteredRule) Requirements() Requirement { return RequiresBoth }
func (rule partitionKeyNotFilteredRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if !catalogContextAvailable(ctx) || ctx.Plan == nil {
		return nil
	}
	var issues []*analysis.Issue
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		if node.NodeType != "Append" && node.NodeType != "Merge Append" {
			return
		}
		for _, relation := range ctx.Relations {
			evidence, ok := precisePartitionKeyNotFilteredEvidence(ctx, relation, node)
			if !ok {
				continue
			}
			message := partitionKeyNotFilteredEstimateDescriptionMessage
			if evidence.runtime {
				message = partitionKeyNotFilteredRuntimeDescriptionMessage
			}
			column := ""
			if len(evidence.keys) == 1 {
				column = evidence.keys[0]
			}
			issues = append(issues, describe(&analysis.Issue{
				Rule: rule.Name(), Source: analysis.IssueSourceCombined, Category: "PERFORMANCE",
				Type: "PARTITION_KEY_NOT_FILTERED", Severity: analysis.SeverityWarning, Clause: "WHERE",
				Schema: relation.Schema, Table: relation.Name, Column: column,
				Location: analysisLocation(evidence.binding.Reference.Location),
			}, ctx.Catalog, ctx.Language, message, map[string]any{
				"Keys": strings.Join(evidence.keys, ", "), "Table": relation.Schema + "." + relation.Name, "Total": evidence.total,
			}))
		}
	})
	return issues
}

type partitionKeyFilterEvidence struct {
	binding *parser.RelationBinding
	keys    []string
	total   int
	runtime bool
}

// precisePartitionKeyNotFilteredMatch is also used by the broader ineffective
// pruning rule to suppress only an overlapping, more specific root cause.
func precisePartitionKeyNotFilteredMatch(ctx *AnalyzeContext, relation *pgdb.Relation, node *explain.PlanNode) bool {
	_, ok := precisePartitionKeyNotFilteredEvidence(ctx, relation, node)
	return ok
}

func precisePartitionKeyNotFilteredEvidence(ctx *AnalyzeContext, relation *pgdb.Relation, node *explain.PlanNode) (partitionKeyFilterEvidence, bool) {
	if !catalogContextAvailable(ctx) || relation == nil || relation.Kind != "p" || relation.OID == 0 || node == nil {
		return partitionKeyFilterEvidence{}, false
	}
	definition := rootPartitionKeyDefinition(relation)
	key, ok := parser.ParsePartitionKeyDefinition(definition)
	if !ok {
		return partitionKeyFilterEvidence{}, false
	}
	leaves := partitionLeafOIDs(relation)
	if len(leaves) < 2 {
		return partitionKeyFilterEvidence{}, false
	}
	binding := uniquePartitionAppendBinding(ctx, relation, node, leaves)
	if binding == nil || binding.Reference.HasColumnAliases || partitionBindingHasPruningFilter(ctx, binding, key) {
		return partitionKeyFilterEvidence{}, false
	}
	nodes, ok := exactPartitionScanNodes(node, leaves)
	if !ok || len(nodes) != len(leaves) {
		return partitionKeyFilterEvidence{}, false
	}
	removed, present, valid := nonNegativeNativeInteger(node.NativeAttrs["Subplans Removed"])
	if present && (!valid || removed > 0) {
		return partitionKeyFilterEvidence{}, false
	}
	runtimeFields := 0
	started := 0
	for _, scan := range nodes {
		loops := scan.Runtime().ActualLoops
		if !loops.Present {
			continue
		}
		runtimeFields++
		if !loops.Valid {
			return partitionKeyFilterEvidence{}, false
		}
		if loops.Value > 0 {
			started++
		}
	}
	if runtimeFields != 0 && runtimeFields != len(nodes) {
		return partitionKeyFilterEvidence{}, false
	}
	if node.Runtime().ActualLoops.Present && runtimeFields == 0 {
		return partitionKeyFilterEvidence{}, false
	}
	if runtimeFields == len(nodes) && started != len(leaves) {
		return partitionKeyFilterEvidence{}, false
	}
	return partitionKeyFilterEvidence{binding: binding, keys: key.Columns, total: len(leaves), runtime: runtimeFields == len(nodes)}, true
}

func rootPartitionKeyDefinition(relation *pgdb.Relation) string {
	definition := ""
	for _, partition := range relation.PartitionInventory {
		if partition.RelationOID != relation.OID || partition.Strategy == "" || partition.KeyDefinition == "" {
			continue
		}
		if definition != "" && definition != partition.KeyDefinition {
			return ""
		}
		definition = partition.KeyDefinition
	}
	return definition
}

func uniquePartitionAppendBinding(ctx *AnalyzeContext, relation *pgdb.Relation, node *explain.PlanNode, leaves map[uint32]pgdb.Partition) *parser.RelationBinding {
	var bindings []*parser.RelationBinding
	for i := range ctx.Bound.Relations {
		binding := &ctx.Bound.Relations[i]
		if catalogRelation(ctx, binding) == relation {
			bindings = append(bindings, binding)
		}
	}
	if len(bindings) == 1 {
		return bindings[0]
	}
	byName := partitionLeafNames(leaves)
	var result *parser.RelationBinding
	for _, binding := range bindings {
		name := binding.Reference.Alias.Value
		if name == "" {
			name = binding.Reference.Name.Value
		}
		matched := false
		valid := true
		walkPartitionPlan(node, func(scan *explain.PlanNode) {
			if scannedPartitionOID(scan, leaves, byName) == 0 {
				return
			}
			if !partitionScanAliasMatches(scan.Alias, name) {
				valid = false
				return
			}
			matched = true
		})
		if valid && matched {
			if result != nil {
				return nil
			}
			result = binding
		}
	}
	return result
}

func partitionScanAliasMatches(planAlias, bindingName string) bool {
	if planAlias == bindingName {
		return true
	}
	if !strings.HasPrefix(planAlias, bindingName+"_") {
		return false
	}
	suffix := strings.TrimPrefix(planAlias, bindingName+"_")
	if suffix == "" {
		return false
	}
	for _, char := range suffix {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

func partitionBindingHasPruningFilter(ctx *AnalyzeContext, binding *parser.RelationBinding, key parser.PartitionKeyDefinition) bool {
	operators := make(map[string][]string, len(key.Columns))
	for _, fact := range ctx.Statement.Conditions {
		if fact.Kind != parser.ConditionIndexPredicate || fact.Clause != "WHERE" {
			continue
		}
		column, ok := resolveCatalogColumn(ctx, fact.Column)
		if !ok || column.binding != binding || column.binding.Reference.HasColumnAliases {
			continue
		}
		operators[column.column.Name] = append(operators[column.column.Name], fact.Operator)
	}
	if len(key.Columns) == 0 {
		return false
	}
	switch key.Strategy {
	case "RANGE", "LIST":
		// RANGE pruning requires a constrained leading key. LIST keys are a
		// single column in supported PostgreSQL versions.
		return len(operators[key.Columns[0]]) > 0
	case "HASH":
		for _, column := range key.Columns {
			usable := false
			for _, operator := range operators[column] {
				if operator == "=" || operator == "IS NULL" {
					usable = true
					break
				}
			}
			if !usable {
				return false
			}
		}
		return true
	}
	return false
}

func exactPartitionScanNodes(node *explain.PlanNode, leaves map[uint32]pgdb.Partition) ([]*explain.PlanNode, bool) {
	byName := partitionLeafNames(leaves)
	seen := make(map[uint32]struct{}, len(leaves))
	var result []*explain.PlanNode
	valid := true
	walkPartitionPlan(node, func(scan *explain.PlanNode) {
		if !partitionPhysicalScan(scan) {
			return
		}
		oid := scannedPartitionOID(scan, leaves, byName)
		if oid == 0 {
			valid = false
			return
		}
		if _, duplicate := seen[oid]; duplicate {
			valid = false
			return
		}
		seen[oid] = struct{}{}
		result = append(result, scan)
	})
	return result, valid && len(result) > 0
}

func partitionLeafNames(leaves map[uint32]pgdb.Partition) map[string]uint32 {
	byName := make(map[string]uint32, len(leaves))
	for oid, partition := range leaves {
		if partition.Schema == "" || partition.Name == "" {
			continue
		}
		key := partition.Schema + "\x00" + partition.Name
		if _, duplicate := byName[key]; duplicate {
			byName[key] = 0
		} else {
			byName[key] = oid
		}
	}
	return byName
}

func partitionPhysicalScan(node *explain.PlanNode) bool {
	if node == nil || node.Relation == "" && node.RelationOID == 0 {
		return false
	}
	switch node.NodeType {
	case "Seq Scan", "Parallel Seq Scan", "Index Scan", "Index Only Scan", "Bitmap Heap Scan", "Foreign Scan", "Tid Scan", "Tid Range Scan":
		return true
	}
	return false
}

func nonNegativeNativeInteger(raw json.RawMessage) (int64, bool, bool) {
	if len(raw) == 0 {
		return 0, false, false
	}
	var value *int64
	if json.Unmarshal(raw, &value) != nil || value == nil || *value < 0 {
		return 0, true, false
	}
	return *value, true, true
}
