package cost

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

type DMLKind string

const (
	DMLUpdate  DMLKind = "UPDATE"
	DMLDelete  DMLKind = "DELETE"
	DMLInsert  DMLKind = "INSERT"
	DMLReplace DMLKind = "REPLACE"
)

type LogicalDML struct {
	Kind           DMLKind
	TargetTable    string
	TargetRelation relation.Key
	Targets        []LogicalDMLTarget
	UpdatedColumns []string
	InsertedRows   int64
	OnDuplicate    bool
	InsertSelect   bool
	Source         *LogicalQuery
	Read           *LogicalQuery
}

type LogicalDMLTarget struct {
	TableID        int
	Table          string
	Relation       relation.Key
	Alias          string
	UpdatedColumns []string
}

func buildLogicalDML(stmt parser.StmtNode, root *explain.VirtualTable) (*LogicalQuery, error) {
	if root == nil {
		return nil, fmt.Errorf("DML virtual table is empty")
	}
	logical := &LogicalDML{}
	var table *explain.VirtualTable
	switch node := stmt.(type) {
	case *parser.UpdateStmt:
		logical.Kind = DMLUpdate
		read, err := buildDMLReadQuery(node.TableRefs, node.Where, node.Order, node.Limit, root)
		if err != nil {
			return nil, err
		}
		logical.Read = read
		logical.Targets, err = updateDMLTargets(node, read.Tables)
		if err != nil {
			return nil, err
		}
	case *parser.DeleteStmt:
		logical.Kind = DMLDelete
		read, err := buildDMLReadQuery(node.TableRefs, node.Where, node.Order, node.Limit, root)
		if err != nil {
			return nil, err
		}
		logical.Read = read
		logical.Targets, err = deleteDMLTargets(node, read.Tables)
		if err != nil {
			return nil, err
		}
	case *parser.InsertStmt:
		if node.IsReplace {
			logical.Kind = DMLReplace
		} else {
			logical.Kind = DMLInsert
		}
		logical.InsertedRows = int64(len(node.Lists))
		if len(node.Setlist) > 0 {
			logical.InsertedRows = 1
		}
		logical.OnDuplicate = len(node.OnDuplicate) > 0
		logical.InsertSelect = node.Select != nil
		if logical.InsertSelect {
			if len(root.Children) != 1 {
				return nil, fmt.Errorf("INSERT ... SELECT source plan is unavailable")
			}
			sourceStmt, ok := node.Select.(parser.StmtNode)
			if !ok {
				return nil, fmt.Errorf("INSERT ... SELECT source type %T is unsupported", node.Select)
			}
			source, err := BuildLogicalQuery(sourceStmt, root.Children[0])
			if err != nil {
				return nil, fmt.Errorf("build INSERT source query: %w", err)
			}
			logical.Source = source
		}
		if logical.InsertedRows == 0 && !logical.InsertSelect {
			return nil, fmt.Errorf("INSERT row count could not be determined")
		}
		table = root
	default:
		return nil, fmt.Errorf("statement type %T is not DML", stmt)
	}

	if table == nil {
		if len(logical.Targets) == 1 {
			for _, relation := range mainRelationLeaves(root) {
				if relation.IsPhysical() && dmlTableMatchesTarget(relation, logical.Targets[0]) {
					table = relation
					break
				}
			}
		}
	}
	if table != nil {
		logical.TargetRelation = physicalRelationKey(table)
		logical.TargetTable = table.GetRealNameL()
		if logical.TargetTable == "" {
			logical.TargetTable = table.GetNameL()
		}
	}
	if len(logical.Targets) == 0 && table != nil {
		logical.Targets = []LogicalDMLTarget{{TableID: 0, Table: logical.TargetTable, Relation: logical.TargetRelation, Alias: table.GetNameL()}}
	}
	if len(logical.Targets) == 1 {
		logical.TargetTable = logical.Targets[0].Table
		logical.TargetRelation = logical.Targets[0].Relation
		logical.UpdatedColumns = append([]string(nil), logical.Targets[0].UpdatedColumns...)
	} else if len(logical.Targets) > 1 {
		names := make([]string, 0, len(logical.Targets))
		for _, target := range logical.Targets {
			names = append(names, target.Table)
		}
		logical.TargetTable = strings.Join(names, ",")
	}
	tables := []*LogicalTable(nil)
	if logical.Read != nil {
		tables = logical.Read.Tables
	} else if table != nil {
		tables = []*LogicalTable{{ID: 0, Alias: table.GetNameO(), RealName: logical.TargetTable, Relation: logical.TargetRelation, CaseMode: table.Canonicalizer().Mode(), Node: table}}
	}
	return &LogicalQuery{
		Statement: stmt,
		Root:      root,
		Table:     table,
		Tables:    tables,
		DML:       logical,
	}, nil
}

func buildDMLReadQuery(refs *parser.TableRefsClause, where parser.ExprNode, order *parser.OrderByClause,
	limit *parser.Limit, root *explain.VirtualTable) (*LogicalQuery, error) {
	stmt := &parser.SelectStmt{From: refs, Where: where, OrderBy: order, Limit: limit}
	read, err := BuildLogicalQuery(stmt, root)
	if err != nil {
		return nil, fmt.Errorf("build DML read plan: %w", err)
	}
	return read, nil
}

func updateDMLTargets(stmt *parser.UpdateStmt, tables []*LogicalTable) ([]LogicalDMLTarget, error) {
	targets := make(map[int]*LogicalDMLTarget)
	for _, assignment := range stmt.List {
		if assignment == nil || assignment.Column == nil {
			continue
		}
		column := strings.ToLower(assignment.Column.Name.L)
		database := firstNonEmptyCostString(assignment.Column.ResolvedSchema.O, assignment.Column.Schema.O)
		tableID, err := resolveDMLTargetTable(database, assignment.Column.Table.O, column, tables)
		if err != nil {
			return nil, err
		}
		target := targets[tableID]
		if target == nil {
			table := tables[tableID]
			target = &LogicalDMLTarget{TableID: tableID, Table: table.RealName, Relation: logicalRelationKey(table), Alias: table.Alias}
			targets[tableID] = target
		}
		target.UpdatedColumns = appendUniqueDMLColumn(target.UpdatedColumns, column)
	}
	return orderedDMLTargets(targets)
}

func deleteDMLTargets(stmt *parser.DeleteStmt, tables []*LogicalTable) ([]LogicalDMLTarget, error) {
	if !stmt.IsMultiTable {
		if len(tables) != 1 {
			return nil, fmt.Errorf("single-table DELETE resolved %d relations", len(tables))
		}
		return []LogicalDMLTarget{{TableID: 0, Table: tables[0].RealName, Relation: logicalRelationKey(tables[0]), Alias: tables[0].Alias}}, nil
	}
	if stmt.Tables == nil || len(stmt.Tables.Tables) == 0 {
		return nil, fmt.Errorf("multi-table DELETE target list is empty")
	}
	targets := make(map[int]*LogicalDMLTarget)
	for _, named := range stmt.Tables.Tables {
		if named == nil {
			continue
		}
		tableID, err := resolveDMLTargetTable(named.Schema.O, named.Name.O, "", tables)
		if err != nil {
			return nil, err
		}
		table := tables[tableID]
		targets[tableID] = &LogicalDMLTarget{TableID: tableID, Table: table.RealName, Relation: logicalRelationKey(table), Alias: table.Alias}
	}
	return orderedDMLTargets(targets)
}

func resolveDMLTargetTable(database, name, column string, tables []*LogicalTable) (int, error) {
	database = strings.TrimSpace(database)
	name = strings.TrimSpace(name)
	if name != "" {
		matches := make([]int, 0, 1)
		for _, table := range tables {
			key := logicalRelationKey(table)
			caseSensitive := table != nil && table.Node != nil && table.CaseMode == relation.CaseSensitive
			if database != "" && !dmlIdentifierEqual(database, key.Database, caseSensitive) {
				continue
			}
			if dmlIdentifierEqual(name, table.Alias, caseSensitive) || dmlIdentifierEqual(name, table.RealName, caseSensitive) {
				matches = appendUniqueInt(matches, table.ID)
			}
		}
		if len(matches) == 1 {
			return matches[0], nil
		}
		if len(matches) > 1 {
			return 0, fmt.Errorf("DML target table %s is ambiguous", name)
		}
		return 0, fmt.Errorf("DML target table %s is not part of the read plan", name)
	}
	if len(tables) == 1 {
		return tables[0].ID, nil
	}
	var matches []int
	for _, table := range tables {
		if table.Node != nil && table.Node.AvailableColumns != nil &&
			table.Node.AvailableColumns.FindFirstByColName(column) != nil {
			matches = append(matches, table.ID)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	return 0, fmt.Errorf("unqualified DML target column %s is ambiguous", column)
}

func dmlIdentifierEqual(left, right string, caseSensitive bool) bool {
	if caseSensitive {
		return left == right
	}
	return strings.EqualFold(left, right)
}

func orderedDMLTargets(byID map[int]*LogicalDMLTarget) ([]LogicalDMLTarget, error) {
	if len(byID) == 0 {
		return nil, fmt.Errorf("DML target table could not be determined")
	}
	ids := make([]int, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	result := make([]LogicalDMLTarget, 0, len(ids))
	for _, id := range ids {
		result = append(result, *byID[id])
	}
	return result, nil
}

func dmlTableMatchesTarget(table *explain.VirtualTable, target LogicalDMLTarget) bool {
	if table == nil {
		return false
	}
	if target.Relation.Table != "" {
		return physicalRelationKey(table) == target.Relation
	}
	return strings.EqualFold(table.GetNameL(), target.Alias) || strings.EqualFold(table.GetRealNameL(), target.Table)
}

func appendUniqueDMLColumn(columns []string, column string) []string {
	for _, existing := range columns {
		if existing == column {
			return columns
		}
	}
	return append(columns, column)
}

func (b *InternalWhatIfBackend) optimizeDML(ctx context.Context, query *LogicalQuery, design *PhysicalDesign,
	options OptimizeOptions) (*QueryPlanEstimate, error) {
	if query == nil || query.DML == nil || len(query.DML.Targets) == 0 {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"DML logical plan is incomplete"}}, nil
	}
	for _, target := range query.DML.Targets {
		info := b.tableInfoForRelation(target.Relation, target.Table, target.Alias)
		if info == nil || !info.HasStats() {
			return &QueryPlanEstimate{Valid: false, Unsupported: []string{
				fmt.Sprintf("target table statistics are unavailable for %s", target.Table)}}, nil
		}
	}

	var readRoot *PlanNode
	var affectedRows int64
	affectedByTarget := make(map[int]int64, len(query.DML.Targets))
	if query.DML.InsertSelect {
		sourcePlan, err := b.Optimize(ctx, query.DML.Source, design, options)
		if err != nil || sourcePlan == nil || !sourcePlan.Valid {
			return sourcePlan, err
		}
		readRoot = sourcePlan.Root
		affectedRows = sourcePlan.OutputRows
		affectedByTarget[query.DML.Targets[0].TableID] = affectedRows
	} else if query.DML.Kind == DMLInsert || query.DML.Kind == DMLReplace {
		affectedRows = query.DML.InsertedRows
		affectedByTarget[query.DML.Targets[0].TableID] = affectedRows
	} else {
		if query.DML.Read == nil {
			return &QueryPlanEstimate{Valid: false, Unsupported: []string{"DML read plan is unavailable"}}, nil
		}
		readPlan, err := b.Optimize(ctx, query.DML.Read, design, options)
		if err != nil || readPlan == nil || !readPlan.Valid {
			return readPlan, err
		}
		readRoot = readPlan.Root
		for _, target := range query.DML.Targets {
			targetRows := estimateDMLTargetRows(readRoot, readPlan.OutputRows, target)
			if limit := dmlLimit(query.Statement); limit >= 0 && targetRows > limit {
				targetRows = limit
			}
			affectedByTarget[target.TableID] = targetRows
			affectedRows += targetRows
		}
		if len(query.DML.Targets) == 1 {
			limit := dmlLimit(query.Statement)
			if limit >= 0 && readPlan.OutputRows > limit {
				costForRows := readRoot.CostForRows(limit)
				readRoot = &PlanNode{
					Operator: PlanLimit, Children: []*PlanNode{readRoot}, StartupCost: readRoot.StartupCost,
					RunCost: math.Max(costForRows-readRoot.StartupCost, 0), TotalCost: costForRows,
					OutputRows: limit, RowsExamined: minInt64(readRoot.RowsExamined, limit),
					UsedIndexes: append([]IndexRef(nil), readRoot.UsedIndexes...), Details: map[string]any{"count": limit}, Pipeline: readRoot.Pipeline,
				}
			}
		}
	}

	writeCost, maintained, uniqueChecks := float64(0), 0, 0
	targetDetails := make([]map[string]any, 0, len(query.DML.Targets))
	for _, target := range query.DML.Targets {
		rows := affectedByTarget[target.TableID]
		info := b.tableInfoForRelation(target.Relation, target.Table, target.Alias)
		targetDML := *query.DML
		targetDML.TargetTable = target.Table
		targetDML.TargetRelation = target.Relation
		targetDML.UpdatedColumns = target.UpdatedColumns
		cost, indexes, checks := b.estimateDMLWriteCost(&targetDML, rows, info, design)
		writeCost += cost
		maintained += indexes
		uniqueChecks += checks
		targetDetails = append(targetDetails, map[string]any{
			"database": target.Relation.Database, "table": target.Table, "alias": target.Alias, "affected_rows": rows,
			"write_cost": cost, "maintained_indexes": indexes, "unique_checks": checks,
		})
	}
	operator := PlanOperator(PlanUpdate)
	switch query.DML.Kind {
	case DMLDelete:
		operator = PlanOperator(PlanDelete)
	case DMLInsert:
		operator = PlanOperator(PlanInsert)
	case DMLReplace:
		operator = PlanOperator(PlanReplace)
	}
	children := []*PlanNode(nil)
	readCost, rowsExamined := float64(0), int64(0)
	used := []IndexRef(nil)
	if readRoot != nil {
		children = []*PlanNode{readRoot}
		readCost = readRoot.TotalCost
		rowsExamined = readRoot.RowsExamined
		used = append(used, readRoot.UsedIndexes...)
	}
	total := readCost + writeCost
	root := &PlanNode{
		Operator: operator, Children: children, StartupCost: total, TotalCost: total,
		OutputRows: affectedRows, RowsExamined: rowsExamined, UsedIndexes: used, Pipeline: false,
		Details: map[string]any{
			"database": query.DML.TargetRelation.Database,
			"table":    query.DML.TargetTable, "affected_rows": affectedRows, "target_writes": targetDetails,
			"read_cost": readCost, "write_cost": writeCost,
			"maintained_indexes": maintained, "unique_checks": uniqueChecks,
		},
	}
	estimate := &QueryPlanEstimate{
		Valid: true, Root: root, Confidence: 0.6,
		Warnings: []string{"DML write cost uses page, index-height, locking, and logging heuristics"},
	}
	if len(query.DML.Targets) > 1 {
		estimate.Confidence = 0.5
		estimate.Warnings = append(estimate.Warnings,
			"multi-table DML affected rows are estimated as distinct target rows bounded by join output")
	}
	finalizePlanEstimate(estimate)
	return estimate, nil
}

func (b *InternalWhatIfBackend) estimateDMLWriteCost(dml *LogicalDML, rows int64, info *db.TableInfo, design *PhysicalDesign) (float64, int, int) {
	if rows <= 0 {
		return 0, 0, 0
	}
	model := NewCostContext(b.DBCtx).Cost
	rowCost := model.RowEvaluateCost * 2.5 // lock/version + undo/redo bookkeeping
	pageWrites := math.Ceil(float64(rows) / math.Max(info.GetRowsPerPage(), 1))
	cost := float64(rows)*rowCost + pageWrites*model.IOBlockReadCost
	updated := make(map[string]bool, len(dml.UpdatedColumns))
	for _, column := range dml.UpdatedColumns {
		updated[strings.ToLower(column)] = true
	}
	maintained, uniqueChecks := 0, 0
	for _, index := range design.AvailableIndexes(dml.TargetRelation) {
		if index == nil || index.IsPrimary {
			continue
		}
		maintain := dml.Kind != DMLUpdate
		if dml.Kind == DMLUpdate {
			for _, column := range index.ColumnsL {
				if updated[column] {
					maintain = true
					break
				}
			}
		}
		if !maintain {
			continue
		}
		maintained++
		height := 2
		if index.Statistics != nil && index.Statistics.TreeHeight > 0 {
			height = index.Statistics.TreeHeight
		}
		cost += float64(rows) * (float64(height)*model.MemoryBlockReadCost + model.KeyCompareCost + model.RowEvaluateCost)
		cost += math.Ceil(float64(rows)/math.Max(info.GetRowsPerPage(), 1)) * model.IOBlockReadCost
		if index.IsUnique {
			uniqueChecks++
			cost += float64(rows) * (float64(height)*model.MemoryBlockReadCost + model.KeyCompareCost)
		}
	}
	if dml.Kind == DMLReplace || dml.OnDuplicate {
		cost *= 1.5
	}
	return cost, maintained, uniqueChecks
}

func estimateDMLTargetRows(root *PlanNode, joinRows int64, target LogicalDMLTarget) int64 {
	baseRows := int64(0)
	var visit func(*PlanNode)
	visit = func(node *PlanNode) {
		if node == nil || baseRows > 0 {
			return
		}
		database, _ := node.Details["database"].(string)
		table, _ := node.Details["table"].(string)
		alias, _ := node.Details["alias"].(string)
		relationMatches := target.Relation.Table != "" &&
			strings.EqualFold(database, target.Relation.Database) && strings.EqualFold(table, target.Relation.Table)
		legacyTableMatches := target.Relation.Table == "" && strings.EqualFold(table, target.Table)
		aliasMatches := target.Relation.Table == "" && target.Alias != "" && strings.EqualFold(alias, target.Alias)
		if (relationMatches || legacyTableMatches || aliasMatches) &&
			(node.Operator == PlanTableScan || node.Operator == PlanIndexScan || node.Operator == PlanCTEInline) {
			baseRows = node.OutputRows
			return
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(root)
	if baseRows <= 0 {
		baseRows = joinRows
	}
	return minInt64(baseRows, joinRows)
}

func dmlLimit(stmt parser.StmtNode) int64 {
	var limit *parser.Limit
	switch node := stmt.(type) {
	case *parser.UpdateStmt:
		limit = node.Limit
	case *parser.DeleteStmt:
		limit = node.Limit
	}
	if limit == nil {
		return -1
	}
	count, ok := integerExprValue(limit.Count)
	if !ok || count < 0 {
		return -1
	}
	return count
}
