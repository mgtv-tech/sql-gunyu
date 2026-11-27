package cost

import (
	"fmt"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// LogicalQuery is the stable input to a whole-query what-if optimization. The
// first implementation supports complete single-table SELECT plans; unsupported
// relational shapes are explicit rather than silently reduced to table deltas.
type LogicalQuery struct {
	Statement    parser.StmtNode
	Root         *explain.VirtualTable
	Table        *explain.VirtualTable
	Tables       []*LogicalTable
	Joins        []LogicalJoinPredicate
	Subqueries   []*LogicalSubquery
	CTE          *LogicalCTE
	CTEs         []*LogicalCTE
	SetOp        *LogicalSetOperation
	Windows      []LogicalWindow
	OuterJoin    *LogicalOuterJoin
	JoinTree     *LogicalJoinTree
	DML          *LogicalDML
	ConstantRows int64

	// Set only on a private planning copy when a mandatory EXISTS is proven false.
	emptyExistsFilter bool
	// Distinguishes a full EXISTS build input from its original standalone limited block.
	existsLimitRemoved bool
	// Distinguishes an EXISTS block whose ignorable DISTINCT/ORDER BY was normalized away.
	existsModifiersRemoved bool
	// Tracks idempotent duplicate positive WHERE EXISTS predicates removed after binding.
	redundantExistsExprs map[parser.ExprNode]bool
}

type ColumnRef struct {
	TableID int
	Table   string
	Column  string
}

type LogicalTable struct {
	ID          int
	Alias       string
	RealName    string
	Relation    relation.Key
	CaseMode    relation.CaseMode
	Node        *explain.VirtualTable
	SourceQuery *LogicalQuery
	CTEName     string
	DerivedName string
}

func physicalRelationKey(table *explain.VirtualTable) relation.Key {
	if table == nil {
		return relation.Key{}
	}
	key := table.RelationKey()
	if key.Table == "" {
		key.Database = table.GetSchemaL()
		key.Table = table.GetRealNameL()
	}
	return key
}

func logicalRelationKey(table *LogicalTable) relation.Key {
	if table == nil {
		return relation.Key{}
	}
	if table.Relation.Table != "" {
		return table.Relation
	}
	key := physicalRelationKey(table.Node)
	if key.Table == "" {
		key.Table = table.RealName
	}
	return key
}

type LogicalJoinPredicate struct {
	Left  ColumnRef
	Right ColumnRef
	Op    parser.Op
}

type LogicalJoinResidual struct {
	Expr     parser.ExprNode
	TableIDs []int
}

type LogicalOuterJoin struct {
	Type             parser.JoinType
	PreservedTableID int
	InnerTableID     int
	Predicates       []LogicalJoinPredicate
	Residuals        []LogicalJoinResidual
}

type LogicalJoinTree struct {
	TableID    int
	JoinType   parser.JoinType
	Left       *LogicalJoinTree
	Right      *LogicalJoinTree
	Predicates []LogicalJoinPredicate
	Residuals  []LogicalJoinResidual
}

type LogicalSubquery struct {
	Location               string
	Type                   SubqueryType
	PredicateExpr          parser.ExprNode
	Correlated             bool
	Correlations           []LogicalJoinPredicate
	HasResidualCorrelation bool
	CorrelationExpr        parser.ExprNode
	OuterTableNames        map[string]bool
	ReferencedOuterNames   map[string]bool
	Query                  *LogicalQuery
	OutputTableID          int
	OutputColumn           string
}

type LogicalCTE struct {
	Name       string
	Definition *LogicalQuery
	RefCount   int
	TableIDs   []int
	Recursive  *LogicalRecursiveCTE
}

type LogicalRecursiveCTE struct {
	AnchorMembers    []*LogicalQuery
	RecursiveMembers []*LogicalRecursiveMember
	UnionDistinct    bool
}

type LogicalRecursiveMember struct {
	Statement parser.StmtNode
	Root      *explain.VirtualTable
	SelfRef   *explain.VirtualTable
	Tables    []*LogicalTable
	Joins     []LogicalJoinPredicate
	Residuals []LogicalJoinResidual
}

type LogicalSetOperation struct {
	Branches  []*LogicalQuery
	Operators []parser.SetOprType
}

type LogicalWindow struct {
	PartitionColumns []string
	OrderColumns     []string
	HasFrame         bool
}

func BuildLogicalQuery(stmt parser.StmtNode, root *explain.VirtualTable) (*LogicalQuery, error) {
	return buildLogicalQueryWithAncestors(stmt, root, nil)
}

func buildLogicalQueryWithAncestors(stmt parser.StmtNode, root *explain.VirtualTable,
	ancestorNames map[string]bool) (*LogicalQuery, error) {
	if stmt == nil || root == nil {
		return nil, fmt.Errorf("missing statement or virtual table")
	}
	if setStmt, ok := stmt.(*parser.SetOprStmt); ok {
		return buildLogicalSetOperationWithAncestors(setStmt, root, ancestorNames)
	}
	switch stmt.(type) {
	case *parser.UpdateStmt, *parser.DeleteStmt, *parser.InsertStmt:
		return buildLogicalDML(stmt, root)
	}
	if _, ok := stmt.(*parser.SelectStmt); !ok {
		return nil, fmt.Errorf("statement type %T is not supported by the internal what-if model", stmt)
	}
	if root.IsCTERef() {
		return buildSimpleCTELogicalQueryWithAncestors(stmt, root, ancestorNames)
	}
	var query *LogicalQuery
	derivedQuery, handledDerived, err := buildLogicalQueryWithDerivedRelations(stmt, root)
	if err != nil {
		return nil, err
	}
	if handledDerived {
		query = derivedQuery
	} else {
		if hasUnsupportedMainRelationalNode(root) {
			return nil, fmt.Errorf("derived tables, set operations, and recursive queries are not supported yet")
		}
		relations := mainRelationLeaves(root)
		if len(relations) == 0 {
			query = &LogicalQuery{Statement: stmt, Root: root, ConstantRows: 1}
		} else if len(relations) == 1 && root.IsPhysical() {
			table := &LogicalTable{ID: 0, Alias: relations[0].GetNameO(), RealName: relations[0].GetRealNameO(), Relation: physicalRelationKey(relations[0]), CaseMode: relations[0].Canonicalizer().Mode(), Node: relations[0]}
			query = &LogicalQuery{Statement: stmt, Root: root, Table: relations[0], Tables: []*LogicalTable{table}}
		} else {
			if !root.IsJoin() || len(relations) < 2 || len(relations) > 5 {
				return nil, fmt.Errorf("INNER JOIN phase supports two to five physical/CTE relations, got %d", len(relations))
			}

			tables := make([]*LogicalTable, 0, len(relations))
			nameToIDs := make(map[string][]int)
			nodeToID := make(map[*explain.VirtualTable]int)
			cteByDef := make(map[*explain.VirtualTable]*LogicalCTE)
			for id, relation := range relations {
				logicalTable := &LogicalTable{ID: id, Alias: relation.GetNameO(), RealName: relation.GetRealNameO(), Relation: physicalRelationKey(relation), CaseMode: relation.Canonicalizer().Mode(), Node: relation}
				nodeToID[relation] = id
				if relation.IsCTERef() {
					cte, err := logicalCTEForReference(relation, cteByDef)
					if err != nil {
						return nil, err
					}
					logicalTable.SourceQuery = cte.Definition
					logicalTable.CTEName = cte.Name
					cte.RefCount++
					cte.TableIDs = append(cte.TableIDs, id)
				}
				tables = append(tables, logicalTable)
				for _, name := range []string{logicalTable.Alias, logicalTable.RealName} {
					name = strings.ToLower(name)
					if name != "" {
						nameToIDs[name] = appendUniqueInt(nameToIDs[name], id)
					}
				}
			}
			propagateRootProjectionToRelations(root, tables)

			ctes := sortedLogicalCTEs(cteByDef)
			if containsOuterJoin(root) {
				joinTree, outerJoin, err := buildMixedLogicalJoin(root, nameToIDs, nodeToID)
				if err != nil {
					return nil, err
				}
				joins := collectJoinTreePredicates(joinTree)
				query = &LogicalQuery{Statement: stmt, Root: root, Tables: tables, Joins: joins, CTEs: ctes, OuterJoin: outerJoin, JoinTree: joinTree}
			} else {
				var joins []LogicalJoinPredicate
				if err := collectLogicalJoinPredicates(root, nameToIDs, nodeToID, &joins); err != nil {
					return nil, err
				}
				if len(joins) == 0 {
					return nil, fmt.Errorf("INNER JOIN graph has no supported join predicates")
				}
				if !joinGraphConnected(len(tables), joins) {
					return nil, fmt.Errorf("disconnected JOIN graph and cartesian products are not supported")
				}
				query = &LogicalQuery{Statement: stmt, Root: root, Tables: tables, Joins: joins, CTEs: ctes}
			}
		}
	}

	subqueries, err := buildLogicalSubqueries(root, query.Tables, stmt, ancestorNames)
	if err != nil {
		return nil, err
	}
	query.Subqueries = subqueries
	query.Windows = collectLogicalWindows(stmt)
	return query, nil
}

func buildLogicalQueryWithDerivedRelations(stmt parser.StmtNode,
	root *explain.VirtualTable) (*LogicalQuery, bool, error) {
	selectStmt, ok := stmt.(*parser.SelectStmt)
	if !ok || selectStmt.From == nil || selectStmt.From.TableRefs == nil {
		return nil, false, nil
	}
	var sources []*parser.TableSource
	collectOuterTableSources(selectStmt.From.TableRefs, &sources)
	hasDerived := false
	for _, source := range sources {
		if isDerivedTableSource(source) {
			hasDerived = true
			break
		}
	}
	if !hasDerived {
		return nil, false, nil
	}
	relations := outerVirtualRelations(root, len(sources))
	if len(relations) != len(sources) {
		return nil, true, fmt.Errorf("derived relation mapping has %d AST sources but %d virtual relations",
			len(sources), len(relations))
	}

	tables := make([]*LogicalTable, 0, len(relations))
	nameToIDs := make(map[string][]int)
	nodeToID := make(map[*explain.VirtualTable]int)
	cteByDef := make(map[*explain.VirtualTable]*LogicalCTE)
	for id, relation := range relations {
		source := sources[id]
		alias := source.Alias().O
		if alias == "" {
			alias = relation.GetNameO()
		}
		logicalTable := &LogicalTable{
			ID: id, Alias: alias, RealName: relation.GetRealNameO(), Relation: physicalRelationKey(relation), CaseMode: relation.Canonicalizer().Mode(), Node: relation,
		}
		if isDerivedTableSource(source) {
			derivedStmt, ok := source.Source.(parser.StmtNode)
			if !ok {
				return nil, true, fmt.Errorf("derived relation %s has unsupported source %T", alias, source.Source)
			}
			definition, err := BuildLogicalQuery(derivedStmt, relation)
			if err != nil {
				return nil, true, fmt.Errorf("derived relation %s: %w", alias, err)
			}
			logicalTable.SourceQuery = definition
			logicalTable.DerivedName = alias
			logicalTable.RealName = alias
		} else if relation.IsCTERef() {
			cte, err := logicalCTEForReference(relation, cteByDef)
			if err != nil {
				return nil, true, err
			}
			logicalTable.SourceQuery = cte.Definition
			logicalTable.CTEName = cte.Name
			cte.RefCount++
			cte.TableIDs = append(cte.TableIDs, id)
		}
		tables = append(tables, logicalTable)
		nodeToID[relation] = id
		for _, name := range []string{logicalTable.Alias, logicalTable.RealName} {
			if name = strings.ToLower(name); name != "" {
				nameToIDs[name] = appendUniqueInt(nameToIDs[name], id)
			}
		}
	}
	propagateRootProjectionToRelations(root, tables)

	ctes := sortedLogicalCTEs(cteByDef)
	if len(tables) == 1 {
		return &LogicalQuery{Statement: stmt, Root: root, Tables: tables, CTEs: ctes}, true, nil
	}
	if !root.IsJoin() || len(tables) > 5 {
		return nil, true, fmt.Errorf("derived JOIN phase supports two to five relations, got %d", len(tables))
	}
	if containsOuterJoin(root) {
		joinTree, outerJoin, err := buildMixedLogicalJoin(root, nameToIDs, nodeToID)
		if err != nil {
			return nil, true, err
		}
		joins := collectJoinTreePredicates(joinTree)
		return &LogicalQuery{Statement: stmt, Root: root, Tables: tables, Joins: joins,
			CTEs: ctes, OuterJoin: outerJoin, JoinTree: joinTree}, true, nil
	}
	var joins []LogicalJoinPredicate
	if err := collectLogicalJoinPredicates(root, nameToIDs, nodeToID, &joins); err != nil {
		return nil, true, err
	}
	if len(joins) == 0 || !joinGraphConnected(len(tables), joins) {
		return nil, true, fmt.Errorf("derived JOIN graph has no connected supported predicates")
	}
	return &LogicalQuery{Statement: stmt, Root: root, Tables: tables, Joins: joins, CTEs: ctes}, true, nil
}

func collectOuterTableSources(node parser.ResultSetNode, result *[]*parser.TableSource) {
	switch relation := node.(type) {
	case *parser.Join:
		collectOuterTableSources(relation.Left, result)
		if relation.Right != nil {
			collectOuterTableSources(relation.Right, result)
		}
	case *parser.TableSource:
		if nested, ok := relation.Source.(*parser.Join); ok && !relation.IsDerivedTable {
			collectOuterTableSources(nested, result)
			return
		}
		*result = append(*result, relation)
	}
}

func isDerivedTableSource(source *parser.TableSource) bool {
	if source == nil {
		return false
	}
	if source.IsDerivedTable {
		return true
	}
	switch source.Source.(type) {
	case *parser.SelectStmt, *parser.SetOprStmt:
		return true
	default:
		return false
	}
}

func outerVirtualRelations(root *explain.VirtualTable, sourceCount int) []*explain.VirtualTable {
	if root == nil || sourceCount == 0 {
		return nil
	}
	if sourceCount == 1 && !root.IsJoin() {
		if root.IsSubquery() && len(root.Children) == 1 {
			return []*explain.VirtualTable{root.Children[0]}
		}
		return []*explain.VirtualTable{root}
	}
	var result []*explain.VirtualTable
	var visit func(*explain.VirtualTable)
	visit = func(node *explain.VirtualTable) {
		if node == nil {
			return
		}
		if node.IsJoin() {
			for _, child := range node.Children {
				visit(child)
			}
			return
		}
		result = append(result, node)
	}
	visit(root)
	return result
}

func propagateRootProjectionToRelations(root *explain.VirtualTable, tables []*LogicalTable) {
	if root == nil || root.SelectFields == nil {
		return
	}
	for _, field := range root.SelectFields.All() {
		if field == nil {
			continue
		}
		columns := field.Columns
		if field.Column != nil {
			columns = []*parser.ColumnName{field.Column}
		}
		for _, column := range columns {
			if column == nil {
				continue
			}
			for _, table := range tables {
				if table == nil || table.Node == nil || table.DerivedName != "" ||
					!columnMatchesLogicalTable(column, table) {
					continue
				}
				table.Node.SelectFields.Add(explain.NewVirtualField(column, explain.VFieldSelect))
			}
		}
	}
}

func columnMatchesLogicalTable(column *parser.ColumnName, table *LogicalTable) bool {
	if column == nil || table == nil {
		return false
	}
	wanted := map[string]bool{
		strings.ToLower(table.Alias):    true,
		strings.ToLower(table.RealName): true,
		strings.ToLower(table.CTEName):  true,
	}
	for _, name := range columnTableNames(column) {
		if wanted[name] {
			return true
		}
	}
	return false
}

func containsOuterJoin(node *explain.VirtualTable) bool {
	if node == nil || !node.IsJoin() {
		return false
	}
	if node.IsOuterJoin() {
		return true
	}
	for _, child := range node.Children {
		if containsOuterJoin(child) {
			return true
		}
	}
	return false
}

func buildMixedLogicalJoin(root *explain.VirtualTable, names map[string][]int,
	nodes map[*explain.VirtualTable]int) (*LogicalJoinTree, *LogicalOuterJoin, error) {
	tree, err := buildLogicalJoinTree(root, names, nodes)
	if err != nil || !root.IsOuterJoin() {
		return tree, nil, err
	}
	outer, err := logicalOuterJoinFromTree(tree)
	return tree, outer, err
}

func buildLogicalJoinTree(node *explain.VirtualTable, nameToIDs map[string][]int,
	nodeToID map[*explain.VirtualTable]int) (*LogicalJoinTree, error) {
	if node == nil {
		return nil, fmt.Errorf("JOIN tree node is missing")
	}
	if id, ok := nodeToID[node]; ok {
		return &LogicalJoinTree{TableID: id}, nil
	}
	if node.IsPhysical() || node.IsCTERef() {
		id, ok := nodeToID[node]
		if !ok {
			return nil, fmt.Errorf("JOIN relation %s is not registered", node.GetNameL())
		}
		return &LogicalJoinTree{TableID: id}, nil
	}
	if !node.IsJoin() || node.JoinInfo == nil || len(node.Children) != 2 {
		return nil, fmt.Errorf("nested relation %s is not a supported JOIN", node.GetNameL())
	}
	if node.JoinInfo.IsStraight {
		return nil, fmt.Errorf("STRAIGHT_JOIN is not supported by the internal JOIN optimizer")
	}
	left, err := buildLogicalJoinTree(node.Children[0], nameToIDs, nodeToID)
	if err != nil {
		return nil, err
	}
	right, err := buildLogicalJoinTree(node.Children[1], nameToIDs, nodeToID)
	if err != nil {
		return nil, err
	}
	predicates, residuals, err := predicatesForJoinNode(node, nameToIDs, nodeToID)
	if err != nil {
		return nil, err
	}
	return &LogicalJoinTree{TableID: -1, JoinType: node.JoinInfo.JoinType, Left: left, Right: right, Predicates: predicates, Residuals: residuals}, nil
}

func logicalOuterJoinFromTree(tree *LogicalJoinTree) (*LogicalOuterJoin, error) {
	if tree == nil {
		return nil, fmt.Errorf("OUTER JOIN tree is unavailable")
	}
	join := &LogicalOuterJoin{Type: tree.JoinType, Predicates: tree.Predicates, Residuals: tree.Residuals}
	switch tree.JoinType {
	case parser.LeftJoin:
		join.PreservedTableID, join.InnerTableID = firstJoinTreeTableID(tree.Left), firstJoinTreeTableID(tree.Right)
	case parser.RightJoin:
		join.PreservedTableID, join.InnerTableID = firstJoinTreeTableID(tree.Right), firstJoinTreeTableID(tree.Left)
	default:
		return nil, fmt.Errorf("root JOIN type %d is not an OUTER JOIN", tree.JoinType)
	}
	return join, nil
}

func firstJoinTreeTableID(tree *LogicalJoinTree) int {
	if tree == nil {
		return -1
	}
	if tree.TableID >= 0 {
		return tree.TableID
	}
	if id := firstJoinTreeTableID(tree.Left); id >= 0 {
		return id
	}
	return firstJoinTreeTableID(tree.Right)
}

func collectJoinTreePredicates(tree *LogicalJoinTree) []LogicalJoinPredicate {
	if tree == nil {
		return nil
	}
	result := append([]LogicalJoinPredicate(nil), tree.Predicates...)
	result = append(result, collectJoinTreePredicates(tree.Left)...)
	result = append(result, collectJoinTreePredicates(tree.Right)...)
	return result
}

func buildLogicalSetOperation(stmt *parser.SetOprStmt, root *explain.VirtualTable) (*LogicalQuery, error) {
	return buildLogicalSetOperationWithAncestors(stmt, root, nil)
}

func buildLogicalSetOperationWithAncestors(stmt *parser.SetOprStmt, root *explain.VirtualTable,
	ancestorNames map[string]bool) (*LogicalQuery, error) {
	if stmt == nil || root == nil || !root.IsUnion() || stmt.SelectList == nil {
		return nil, fmt.Errorf("set operation structure is unavailable")
	}
	if len(root.Children) < 2 || len(root.Children) != len(stmt.SelectList.Selects) {
		return nil, fmt.Errorf("set operation branch mapping is incomplete")
	}
	branches := make([]*LogicalQuery, 0, len(root.Children))
	operators := make([]parser.SetOprType, 0, len(root.Children)-1)
	for i, child := range root.Children {
		if child == nil || child.StmtNode == nil {
			return nil, fmt.Errorf("set operation branch %d is unavailable", i+1)
		}
		branch, err := buildLogicalQueryWithAncestors(child.StmtNode, child, ancestorNames)
		if err != nil {
			return nil, fmt.Errorf("set operation branch %d: %w", i+1, err)
		}
		branches = append(branches, branch)
		if i > 0 {
			operator, err := setOperatorForNode(stmt.SelectList.Selects[i])
			if err != nil {
				return nil, err
			}
			operators = append(operators, operator)
		}
	}
	return &LogicalQuery{
		Statement: stmt,
		Root:      root,
		SetOp:     &LogicalSetOperation{Branches: branches, Operators: operators},
	}, nil
}

func setOperatorForNode(node parser.Node) (parser.SetOprType, error) {
	switch item := node.(type) {
	case *parser.SelectStmt:
		if item.AfterSetOperator != nil {
			return *item.AfterSetOperator, nil
		}
	case *parser.SetOprSelectList:
		if item.AfterSetOperator != nil {
			return *item.AfterSetOperator, nil
		}
	}
	return parser.Union, fmt.Errorf("set operation type is unavailable")
}

func collectLogicalWindows(stmt parser.StmtNode) []LogicalWindow {
	selectStmt, ok := stmt.(*parser.SelectStmt)
	if !ok || selectStmt.Fields == nil {
		return nil
	}
	var result []LogicalWindow
	var visit func(parser.ExprNode)
	visit = func(expr parser.ExprNode) {
		switch e := expr.(type) {
		case *parser.WindowFuncExpr:
			window := LogicalWindow{HasFrame: e.Spec.Frame != nil}
			if e.Spec.PartitionBy != nil {
				for _, item := range e.Spec.PartitionBy.Items {
					if column := parser.ExtractColumn(item.Expr); column != nil {
						window.PartitionColumns = append(window.PartitionColumns, strings.ToLower(column.GetColumnNameL()))
					}
				}
			}
			if e.Spec.OrderBy != nil {
				for _, item := range e.Spec.OrderBy.Items {
					if column := parser.ExtractColumn(item.Expr); column != nil {
						window.OrderColumns = append(window.OrderColumns, strings.ToLower(column.GetColumnNameL()))
					}
				}
			}
			result = append(result, window)
			for _, arg := range e.Args {
				visit(arg)
			}
		case *parser.BinaryOperationExpr:
			visit(e.L)
			visit(e.R)
		case *parser.UnaryOperationExpr:
			visit(e.V)
		case *parser.ParenthesesExpr:
			visit(e.Expr)
		case *parser.FuncCallExpr:
			for _, arg := range e.Args {
				visit(arg)
			}
		case *parser.CaseExpr:
			visit(e.Value)
			for _, clause := range e.WhenClauses {
				visit(clause.Expr)
				visit(clause.Result)
			}
			visit(e.ElseClause)
		}
	}
	for _, field := range selectStmt.Fields.Fields {
		if field != nil {
			visit(field.Expr)
		}
	}
	return result
}

func buildSimpleCTELogicalQuery(stmt parser.StmtNode, root *explain.VirtualTable) (*LogicalQuery, error) {
	return buildSimpleCTELogicalQueryWithAncestors(stmt, root, nil)
}

func buildSimpleCTELogicalQueryWithAncestors(stmt parser.StmtNode, root *explain.VirtualTable,
	ancestorNames map[string]bool) (*LogicalQuery, error) {
	if root == nil || root.CTERef == nil {
		return nil, fmt.Errorf("CTE reference has no definition")
	}
	if root.CTERef.IsRecursiveCTE || root.IsRecursiveCTE {
		return buildRecursiveCTELogicalQuery(stmt, root)
	}
	if len(root.CTERef.Children) != 1 {
		return nil, fmt.Errorf("CTE %s must have exactly one query definition", root.GetRealNameL())
	}
	definitionRoot := root.CTERef.Children[0]
	if definitionRoot.StmtNode == nil {
		return nil, fmt.Errorf("CTE %s definition statement is unavailable", root.GetRealNameL())
	}
	definition, err := BuildLogicalQuery(definitionRoot.StmtNode, definitionRoot)
	if err != nil {
		return nil, fmt.Errorf("CTE %s: %w", root.GetRealNameL(), err)
	}
	query := &LogicalQuery{
		Statement: stmt,
		Root:      root,
		CTE:       &LogicalCTE{Name: root.GetRealNameL(), Definition: definition, RefCount: 1},
	}
	subqueries, err := buildLogicalSubqueries(root, nil, stmt, ancestorNames)
	if err != nil {
		return nil, err
	}
	query.Subqueries = subqueries
	query.Windows = collectLogicalWindows(stmt)
	return query, nil
}

func buildRecursiveCTELogicalQuery(stmt parser.StmtNode, root *explain.VirtualTable) (*LogicalQuery, error) {
	definition := root.CTERef
	if definition == nil || len(definition.Children) != 1 {
		return nil, fmt.Errorf("recursive CTE %s definition is unavailable", root.GetRealNameL())
	}
	setRoot := definition.Children[0]
	setStmt, ok := setRoot.StmtNode.(*parser.SetOprStmt)
	if !ok || setStmt.SelectList == nil || !setRoot.IsUnion() || len(setRoot.Children) < 2 || len(setRoot.Children) != len(setStmt.SelectList.Selects) {
		return nil, fmt.Errorf("recursive CTE %s must use a UNION between anchor and recursive members", root.GetRealNameL())
	}

	recursive := &LogicalRecursiveCTE{}
	foundRecursive := false
	for i, branchRoot := range setRoot.Children {
		branchStmt := branchRoot.StmtNode
		if branchStmt == nil {
			return nil, fmt.Errorf("recursive CTE %s branch %d statement is unavailable", root.GetRealNameL(), i+1)
		}
		selfRefs := recursiveSelfReferences(branchRoot, definition)
		if len(selfRefs) == 0 {
			if foundRecursive {
				return nil, fmt.Errorf("recursive CTE %s has an anchor member after a recursive member", root.GetRealNameL())
			}
			anchor, err := BuildLogicalQuery(branchStmt, branchRoot)
			if err != nil {
				return nil, fmt.Errorf("recursive CTE %s anchor member %d: %w", root.GetRealNameL(), i+1, err)
			}
			recursive.AnchorMembers = append(recursive.AnchorMembers, anchor)
			continue
		}
		foundRecursive = true
		if len(selfRefs) != 1 {
			return nil, fmt.Errorf("recursive CTE %s branch %d must reference itself exactly once", root.GetRealNameL(), i+1)
		}
		member, err := buildLogicalRecursiveMember(branchStmt, branchRoot, selfRefs[0])
		if err != nil {
			return nil, fmt.Errorf("recursive CTE %s member %d: %w", root.GetRealNameL(), i+1, err)
		}
		recursive.RecursiveMembers = append(recursive.RecursiveMembers, member)
	}
	if len(recursive.AnchorMembers) == 0 || len(recursive.RecursiveMembers) == 0 {
		return nil, fmt.Errorf("recursive CTE %s requires both anchor and recursive members", root.GetRealNameL())
	}
	for i := 1; i < len(setStmt.SelectList.Selects); i++ {
		op, err := setOperatorForNode(setStmt.SelectList.Selects[i])
		if err != nil {
			return nil, err
		}
		if op == parser.Union {
			recursive.UnionDistinct = true
		} else if op != parser.UnionAll {
			return nil, fmt.Errorf("recursive CTE %s only supports UNION or UNION ALL", root.GetRealNameL())
		}
	}

	query := &LogicalQuery{
		Statement: stmt,
		Root:      root,
		CTE: &LogicalCTE{
			Name: root.GetRealNameL(), RefCount: 1, Recursive: recursive,
		},
	}
	query.Windows = collectLogicalWindows(stmt)
	return query, nil
}

func recursiveSelfReferences(root, definition *explain.VirtualTable) []*explain.VirtualTable {
	var refs []*explain.VirtualTable
	var visit func(*explain.VirtualTable)
	visit = func(node *explain.VirtualTable) {
		if node == nil {
			return
		}
		if node.IsCTERef() && node.CTERef == definition {
			refs = append(refs, node)
			return
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(root)
	return refs
}

func buildLogicalRecursiveMember(stmt parser.StmtNode, root, selfRef *explain.VirtualTable) (*LogicalRecursiveMember, error) {
	member := &LogicalRecursiveMember{Statement: stmt, Root: root, SelfRef: selfRef}
	relations := mainRelationLeaves(root)
	nameToIDs := map[string][]int{}
	selfName := strings.ToLower(selfRef.GetNameL())
	nameToIDs[selfName] = []int{0}
	if realName := strings.ToLower(selfRef.GetRealNameL()); realName != "" {
		nameToIDs[realName] = []int{0}
	}
	for _, relation := range relations {
		if relation == selfRef {
			continue
		}
		if !relation.IsPhysical() {
			return nil, fmt.Errorf("nested derived tables and non-self CTE references are not supported")
		}
		id := len(member.Tables) + 1
		table := &LogicalTable{ID: id, Alias: relation.GetNameO(), RealName: relation.GetRealNameO(), Relation: physicalRelationKey(relation), CaseMode: relation.Canonicalizer().Mode(), Node: relation}
		member.Tables = append(member.Tables, table)
		for _, name := range []string{table.Alias, table.RealName} {
			name = strings.ToLower(name)
			if name != "" {
				nameToIDs[name] = appendUniqueInt(nameToIDs[name], id)
			}
		}
	}
	if len(member.Tables) > 0 {
		if !root.IsJoin() {
			return nil, fmt.Errorf("recursive member base tables must be joined to the recursive input")
		}
		nodeToID := map[*explain.VirtualTable]int{selfRef: 0}
		for _, table := range member.Tables {
			nodeToID[table.Node] = table.ID
		}
		if err := collectLogicalJoinPredicatesWithResiduals(root, nameToIDs, nodeToID, &member.Joins, &member.Residuals); err != nil {
			return nil, err
		}
		if !joinGraphConnected(len(member.Tables)+1, member.Joins) {
			return nil, fmt.Errorf("recursive input and base-table JOIN graph is disconnected")
		}
	}
	return member, nil
}

func hasUnsupportedMainRelationalNode(root *explain.VirtualTable) bool {
	var visit func(*explain.VirtualTable) bool
	visit = func(node *explain.VirtualTable) bool {
		if node == nil {
			return false
		}
		if node.IsCTERef() {
			return node.CTERef == nil || node.CTERef.IsRecursiveCTE
		}
		if node.IsUnion() || node.IsCTE() || node.IsRecursiveCTE || (node.IsSubquery() && node != root) {
			return true
		}
		for _, definition := range node.CTEDefs {
			if definition == nil || definition.IsRecursiveCTE {
				return true
			}
		}
		for _, child := range node.Children {
			if visit(child) {
				return true
			}
		}
		return false
	}
	return visit(root)
}

func mainRelationLeaves(root *explain.VirtualTable) []*explain.VirtualTable {
	var result []*explain.VirtualTable
	var visit func(*explain.VirtualTable)
	visit = func(node *explain.VirtualTable) {
		if node == nil {
			return
		}
		if node.IsPhysical() || node.IsCTERef() {
			result = append(result, node)
			return
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(root)
	return result
}

func sortedLogicalCTEs(cteByDef map[*explain.VirtualTable]*LogicalCTE) []*LogicalCTE {
	ctes := make([]*LogicalCTE, 0, len(cteByDef))
	for _, cte := range cteByDef {
		if cte != nil {
			ctes = append(ctes, cte)
		}
	}
	sort.Slice(ctes, func(i, j int) bool {
		if ctes[i].Name != ctes[j].Name {
			return ctes[i].Name < ctes[j].Name
		}
		if len(ctes[i].TableIDs) > 0 && len(ctes[j].TableIDs) > 0 && ctes[i].TableIDs[0] != ctes[j].TableIDs[0] {
			return ctes[i].TableIDs[0] < ctes[j].TableIDs[0]
		}
		return len(ctes[i].TableIDs) < len(ctes[j].TableIDs)
	})
	return ctes
}

func logicalCTEForReference(ref *explain.VirtualTable,
	cache map[*explain.VirtualTable]*LogicalCTE) (*LogicalCTE, error) {
	if ref == nil || ref.CTERef == nil {
		return nil, fmt.Errorf("CTE reference has no definition")
	}
	if existing := cache[ref.CTERef]; existing != nil {
		return existing, nil
	}
	if ref.CTERef.IsRecursiveCTE || len(ref.CTERef.Children) != 1 {
		return nil, fmt.Errorf("recursive or multi-branch CTE %s is not supported", ref.GetRealNameL())
	}
	definitionRoot := ref.CTERef.Children[0]
	if definitionRoot.StmtNode == nil {
		return nil, fmt.Errorf("CTE %s definition statement is unavailable", ref.GetRealNameL())
	}
	definition, err := BuildLogicalQuery(definitionRoot.StmtNode, definitionRoot)
	if err != nil {
		return nil, fmt.Errorf("CTE %s: %w", ref.GetRealNameL(), err)
	}
	cte := &LogicalCTE{Name: ref.GetRealNameL(), Definition: definition}
	cache[ref.CTERef] = cte
	return cte, nil
}

func collectLogicalJoinPredicates(node *explain.VirtualTable, nameToIDs map[string][]int,
	nodeToID map[*explain.VirtualTable]int, joins *[]LogicalJoinPredicate) error {
	return collectLogicalJoinPredicatesWithResiduals(node, nameToIDs, nodeToID, joins, nil)
}

func collectLogicalJoinPredicatesWithResiduals(node *explain.VirtualTable, nameToIDs map[string][]int,
	nodeToID map[*explain.VirtualTable]int, joins *[]LogicalJoinPredicate, residuals *[]LogicalJoinResidual) error {
	if node == nil {
		return nil
	}
	if _, ok := nodeToID[node]; ok {
		return nil
	}
	if node.IsPhysical() || node.IsCTERef() {
		return nil
	}
	if !node.IsJoin() || node.JoinInfo == nil {
		return fmt.Errorf("non-physical relation %s is not a supported INNER JOIN", node.GetNameL())
	}
	if node.IsOuterJoin() || node.JoinInfo.IsStraight {
		return fmt.Errorf("OUTER and STRAIGHT JOIN are not supported by the INNER JOIN optimizer")
	}
	predicates, nodeResiduals, err := predicatesForJoinNode(node, nameToIDs, nodeToID)
	if err != nil {
		return err
	}
	if len(predicates) == 0 {
		return fmt.Errorf("cartesian JOIN without an ON predicate is not supported")
	}
	*joins = append(*joins, predicates...)
	if residuals != nil {
		*residuals = append(*residuals, nodeResiduals...)
	}
	for _, child := range node.Children {
		if err := collectLogicalJoinPredicatesWithResiduals(child, nameToIDs, nodeToID, joins, residuals); err != nil {
			return err
		}
	}
	return nil
}

func predicatesForJoinNode(node *explain.VirtualTable, nameToIDs map[string][]int,
	nodeToID map[*explain.VirtualTable]int) ([]LogicalJoinPredicate, []LogicalJoinResidual, error) {
	if node == nil || node.JoinInfo == nil || len(node.Children) != 2 {
		return nil, nil, fmt.Errorf("JOIN node is incomplete")
	}
	var joins []LogicalJoinPredicate
	var residuals []LogicalJoinResidual
	if len(node.JoinInfo.UsingColumns) > 0 {
		for _, column := range node.JoinInfo.UsingColumns {
			name := strings.ToLower(column.GetColumnNameL())
			left, err := resolveRelationColumn(node.Children[0], name, nodeToID)
			if err != nil {
				return nil, nil, err
			}
			right, err := resolveRelationColumn(node.Children[1], name, nodeToID)
			if err != nil {
				return nil, nil, err
			}
			joins = append(joins, LogicalJoinPredicate{Left: left, Right: right, Op: parser.OpEQ})
		}
		return joins, nil, nil
	}
	if node.JoinInfo.IsNatural {
		common := commonRelationColumns(node.Children[0], node.Children[1])
		if len(common) == 0 {
			return nil, nil, fmt.Errorf("NATURAL JOIN has no common columns and would be a cartesian join")
		}
		for _, name := range common {
			left, err := resolveRelationColumn(node.Children[0], name, nodeToID)
			if err != nil {
				return nil, nil, err
			}
			right, err := resolveRelationColumn(node.Children[1], name, nodeToID)
			if err != nil {
				return nil, nil, err
			}
			joins = append(joins, LogicalJoinPredicate{Left: left, Right: right, Op: parser.OpEQ})
		}
		return joins, nil, nil
	}
	if node.JoinInfo.OnCondition == nil || node.JoinInfo.OnCondition.Expr == nil {
		return nil, nil, nil
	}
	if err := extractJoinPredicates(node.JoinInfo.OnCondition.Expr, nameToIDs, &joins, &residuals); err != nil {
		return nil, nil, err
	}
	return joins, residuals, nil
}

func extractJoinPredicates(expr parser.ExprNode, nameToIDs map[string][]int, joins *[]LogicalJoinPredicate,
	residuals *[]LogicalJoinResidual) error {
	switch e := expr.(type) {
	case *parser.ParenthesesExpr:
		return extractJoinPredicates(e.Expr, nameToIDs, joins, residuals)
	case *parser.BinaryOperationExpr:
		if e.Op == parser.OpLogicAnd {
			if err := extractJoinPredicates(e.L, nameToIDs, joins, residuals); err != nil {
				return err
			}
			return extractJoinPredicates(e.R, nameToIDs, joins, residuals)
		}
		if !isSupportedJoinPredicateOp(e.Op) {
			*residuals = append(*residuals, LogicalJoinResidual{Expr: expr, TableIDs: tableIDsForJoinExpr(expr, nameToIDs)})
			return nil
		}
		left, leftOK := e.L.(*parser.ColumnNameExpr)
		right, rightOK := e.R.(*parser.ColumnNameExpr)
		if !leftOK || !rightOK {
			*residuals = append(*residuals, LogicalJoinResidual{Expr: expr, TableIDs: tableIDsForJoinExpr(expr, nameToIDs)})
			return nil
		}
		leftRef, err := resolveLogicalColumn(left.Name, nameToIDs)
		if err != nil {
			*residuals = append(*residuals, LogicalJoinResidual{Expr: expr, TableIDs: tableIDsForJoinExpr(expr, nameToIDs)})
			return nil
		}
		rightRef, err := resolveLogicalColumn(right.Name, nameToIDs)
		if err != nil {
			*residuals = append(*residuals, LogicalJoinResidual{Expr: expr, TableIDs: tableIDsForJoinExpr(expr, nameToIDs)})
			return nil
		}
		if leftRef.TableID == rightRef.TableID {
			*residuals = append(*residuals, LogicalJoinResidual{Expr: expr, TableIDs: []int{leftRef.TableID}})
			return nil
		}
		*joins = append(*joins, LogicalJoinPredicate{Left: leftRef, Right: rightRef, Op: e.Op})
		return nil
	default:
		*residuals = append(*residuals, LogicalJoinResidual{Expr: expr, TableIDs: tableIDsForJoinExpr(expr, nameToIDs)})
		return nil
	}
}

func tableIDsForJoinExpr(expr parser.ExprNode, nameToIDs map[string][]int) []int {
	seen := make(map[int]bool)
	var visit func(parser.ExprNode)
	visit = func(node parser.ExprNode) {
		switch e := node.(type) {
		case *parser.ColumnNameExpr:
			ref, err := resolveLogicalColumn(e.Name, nameToIDs)
			if err == nil {
				seen[ref.TableID] = true
			}
		case *parser.ParenthesesExpr:
			visit(e.Expr)
		case *parser.BinaryOperationExpr:
			visit(e.L)
			visit(e.R)
		case *parser.UnaryOperationExpr:
			visit(e.V)
		case *parser.PatternInExpr:
			visit(e.Expr)
			for _, item := range e.List {
				visit(item)
			}
		case *parser.BetweenExpr:
			visit(e.Expr)
			visit(e.Left)
			visit(e.Right)
		case *parser.PatternLikeOrIlikeExpr:
			visit(e.Expr)
			visit(e.Pattern)
		case *parser.IsNullExpr:
			visit(e.Expr)
		}
	}
	visit(expr)
	ids := make([]int, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	return ids
}

func isSupportedJoinPredicateOp(op parser.Op) bool {
	switch op {
	case parser.OpEQ, parser.OpNullEQ, parser.OpNE, parser.OpLT, parser.OpLE, parser.OpGT, parser.OpGE:
		return true
	default:
		return false
	}
}

func resolveRelationColumn(node *explain.VirtualTable, column string, nodeToID map[*explain.VirtualTable]int) (ColumnRef, error) {
	if id, ok := nodeToID[node]; ok && relationHasColumn(node, column) {
		table := node.GetNameL()
		if table == "" {
			table = node.GetRealNameL()
		}
		return ColumnRef{TableID: id, Table: table, Column: strings.ToLower(column)}, nil
	}
	var matches []ColumnRef
	for _, leaf := range mainRelationLeaves(node) {
		if !relationHasColumn(leaf, column) {
			continue
		}
		id, ok := nodeToID[leaf]
		if !ok {
			continue
		}
		table := leaf.GetNameL()
		if table == "" {
			table = leaf.GetRealNameL()
		}
		matches = append(matches, ColumnRef{TableID: id, Table: strings.ToLower(table), Column: strings.ToLower(column)})
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) == 0 {
		return ColumnRef{}, fmt.Errorf("JOIN column %s does not exist on one side of the JOIN", column)
	}
	return ColumnRef{}, fmt.Errorf("JOIN column %s is ambiguous on one side of the JOIN", column)
}

func relationHasColumn(node *explain.VirtualTable, column string) bool {
	column = strings.ToLower(column)
	if node == nil {
		return false
	}
	if node.AvailableColumns != nil && node.AvailableColumns.ContainsColumn(column) {
		return true
	}
	if node.SelectFields != nil && node.SelectFields.FindFirstByColName(column) != nil {
		return true
	}
	return node.AllColumns != nil && node.AllColumns.Contains(column)
}

func commonRelationColumns(left, right *explain.VirtualTable) []string {
	leftColumns := relationColumns(left)
	rightColumns := relationColumns(right)
	var result []string
	for column := range leftColumns {
		if rightColumns[column] {
			result = append(result, column)
		}
	}
	sort.Strings(result)
	return result
}

func relationColumns(node *explain.VirtualTable) map[string]bool {
	result := make(map[string]bool)
	for _, leaf := range mainRelationLeaves(node) {
		if leaf.AvailableColumns != nil {
			for _, column := range leaf.AvailableColumns.GetColumnNames() {
				result[strings.ToLower(column)] = true
			}
		}
		if leaf.AllColumns != nil {
			for _, column := range leaf.AllColumns.Items() {
				result[strings.ToLower(column)] = true
			}
		}
	}
	return result
}

func resolveLogicalColumn(column *parser.ColumnName, nameToIDs map[string][]int) (ColumnRef, error) {
	if column == nil {
		return ColumnRef{}, fmt.Errorf("JOIN column is missing")
	}
	tableNames := []string{column.Table.L, column.ResolvedTable.L, column.ActualTable().L}
	for _, tableName := range tableNames {
		tableName = strings.ToLower(tableName)
		ids := nameToIDs[tableName]
		if tableName == "" || len(ids) == 0 {
			continue
		}
		if len(ids) > 1 {
			return ColumnRef{}, fmt.Errorf("JOIN column %s is ambiguous for self-join table %s", column.Name.L, tableName)
		}
		name := column.ResolvedName.L
		if name == "" {
			name = column.Name.L
		}
		return ColumnRef{TableID: ids[0], Table: tableName, Column: strings.ToLower(name)}, nil
	}
	return ColumnRef{}, fmt.Errorf("could not resolve JOIN column %s.%s", column.Table.L, column.Name.L)
}

func joinGraphConnected(tableCount int, joins []LogicalJoinPredicate) bool {
	if tableCount == 0 {
		return false
	}
	seen := map[int]bool{0: true}
	changed := true
	for changed {
		changed = false
		for _, join := range joins {
			if seen[join.Left.TableID] && !seen[join.Right.TableID] {
				seen[join.Right.TableID] = true
				changed = true
			}
			if seen[join.Right.TableID] && !seen[join.Left.TableID] {
				seen[join.Left.TableID] = true
				changed = true
			}
		}
	}
	return len(seen) == tableCount
}

func appendUniqueInt(values []int, value int) []int {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

func buildLogicalSubqueries(root *explain.VirtualTable, outerTables []*LogicalTable,
	statement parser.StmtNode, ancestorNames map[string]bool) ([]*LogicalSubquery, error) {
	if root == nil || (len(root.SelectSubs) == 0 && len(root.WhereSubs) == 0) {
		return nil, nil
	}
	outerNames := cloneStringBoolMap(ancestorNames)
	if outerNames == nil {
		outerNames = make(map[string]bool)
	}
	for _, table := range outerTables {
		for _, name := range []string{table.Alias, table.RealName} {
			if name = strings.ToLower(name); name != "" {
				outerNames[name] = true
			}
		}
	}
	if root.IsCTERef() {
		if name := strings.ToLower(root.GetNameL()); name != "" {
			outerNames[name] = true
		}
		if name := strings.ToLower(root.GetRealNameL()); name != "" {
			outerNames[name] = true
		}
	}

	whereTypes := collectWhereSubqueryTypes(root.WhereExpr)
	wherePredicates := collectWhereSubqueryPredicates(root.WhereExpr)
	selectCorrelationExprs := selectListSubqueryWhereExpressions(statement)
	result := make([]*LogicalSubquery, 0, len(root.SelectSubs)+len(root.WhereSubs))
	for i, subRoot := range root.SelectSubs {
		var correlationExpr parser.ExprNode
		if i < len(selectCorrelationExprs) {
			correlationExpr = selectCorrelationExprs[i]
		}
		subquery, err := buildOneLogicalSubquery("SELECT", SubqueryTypeScalar, subRoot, outerNames, correlationExpr)
		if err != nil {
			return nil, err
		}
		result = append(result, subquery)
	}
	for i, subRoot := range root.WhereSubs {
		subqueryType := SubqueryTypeScalar
		var predicateExpr parser.ExprNode
		if i < len(whereTypes) {
			subqueryType = whereTypes[i]
		}
		if i < len(wherePredicates) {
			predicateExpr = wherePredicates[i]
		}
		subquery, err := buildOneLogicalSubquery("WHERE", subqueryType, subRoot, outerNames, nil)
		if err != nil {
			return nil, err
		}
		subquery.PredicateExpr = predicateExpr
		result = append(result, subquery)
	}
	return result, nil
}

func buildOneLogicalSubquery(location string, subqueryType SubqueryType, subRoot *explain.VirtualTable,
	outerNames map[string]bool, correlationExpr parser.ExprNode) (*LogicalSubquery, error) {
	if subRoot == nil || subRoot.StmtNode == nil {
		return nil, fmt.Errorf("%s subquery statement is unavailable", location)
	}
	innerQuery, err := buildLogicalQueryWithAncestors(subRoot.StmtNode, subRoot, outerNames)
	if err != nil {
		return nil, fmt.Errorf("%s subquery: %w", location, err)
	}
	correlationTables := innerQuery.Tables
	if len(correlationTables) == 0 && innerQuery.CTE != nil && innerQuery.CTE.Definition != nil {
		correlationTables = innerQuery.CTE.Definition.Tables
	}
	if subRoot.IsCTERef() && len(correlationTables) > 0 {
		// The correlated predicate names the CTE consumer alias (p1/p2),
		// while the logical CTE definition exposes its physical source table.
		// Register the consumer alias against the source table id so
		// p1.user_id = outer.id is recognized as an inner/outer equality.
		proxy := *correlationTables[0]
		proxy.Alias = subRoot.GetNameL()
		proxy.RealName = subRoot.GetRealNameL()
		correlationTables = append(append([]*LogicalTable(nil), correlationTables...), &proxy)
	}
	if correlationExpr == nil {
		correlationExpr = subRoot.GetWhereExpr()
	}
	if correlationExpr == nil {
		if selectStmt, ok := subRoot.StmtNode.(*parser.SelectStmt); ok {
			correlationExpr = selectStmt.Where
		}
	}
	correlations, hasOuterRef, hasResidualCorrelation, referencedOuter, err := extractCorrelationPredicates(correlationExpr, correlationTables, outerNames)
	if err != nil {
		return nil, err
	}
	innerNames := buildInnerTableNameMap(correlationTables)
	if selectStmt, ok := subRoot.StmtNode.(*parser.SelectStmt); ok && selectStmt.From != nil {
		onCorrs, onHasOuter, onHasResidual, onOuterRefs, err := extractInnerJoinOnCorrelations(selectStmt.From.TableRefs, correlationTables, innerNames, outerNames)
		if err != nil {
			return nil, err
		}
		if len(onCorrs) > 0 {
			correlations = append(correlations, onCorrs...)
		}
		hasOuterRef = hasOuterRef || onHasOuter
		hasResidualCorrelation = hasResidualCorrelation || onHasResidual
		if len(onOuterRefs) > 0 {
			if referencedOuter == nil {
				referencedOuter = make(map[string]bool, len(onOuterRefs))
			}
			for name := range onOuterRefs {
				referencedOuter[name] = true
			}
		}
	}
	if nonWhereOuter := collectNonWhereOuterRefs(subRoot.StmtNode, innerQuery, innerNames, outerNames); len(nonWhereOuter) > 0 {
		hasOuterRef = true
		hasResidualCorrelation = true
		if referencedOuter == nil {
			referencedOuter = make(map[string]bool, len(nonWhereOuter))
		}
		for name := range nonWhereOuter {
			referencedOuter[name] = true
		}
	}
	if escapingOuter := collectEscapingSubqueryOuterRefs(innerQuery, innerNames, outerNames); len(escapingOuter) > 0 {
		hasOuterRef = true
		hasResidualCorrelation = true
		if referencedOuter == nil {
			referencedOuter = make(map[string]bool, len(escapingOuter))
		}
		for name := range escapingOuter {
			referencedOuter[name] = true
		}
	}
	if hasOuterRef && len(correlations) == 0 {
		var formatted strings.Builder
		if correlationExpr != nil {
			correlationExpr.Format(&formatted)
		}
		var innerAliases []string
		for _, table := range correlationTables {
			if table != nil {
				innerAliases = append(innerAliases, table.Alias+"/"+table.RealName)
			}
		}
		return nil, fmt.Errorf("correlated %s subquery requires a supported column equality predicate (expr=%s inner=%s)",
			location, formatted.String(), strings.Join(innerAliases, ","))
	}
	outputTableID, outputColumn := resolveSubqueryOutputColumn(subRoot, innerQuery)
	return &LogicalSubquery{
		Location:               location,
		Type:                   subqueryType,
		Correlated:             hasOuterRef,
		Correlations:           correlations,
		HasResidualCorrelation: hasResidualCorrelation,
		CorrelationExpr:        correlationExpr,
		OuterTableNames:        cloneStringBoolMap(outerNames),
		ReferencedOuterNames:   referencedOuter,
		Query:                  innerQuery,
		OutputTableID:          outputTableID,
		OutputColumn:           outputColumn,
	}, nil
}

func cloneStringBoolMap(values map[string]bool) map[string]bool {
	if len(values) == 0 {
		return nil
	}
	cloned := make(map[string]bool, len(values))
	for key, value := range values {
		cloned[key] = value
	}
	return cloned
}

func selectListSubqueryWhereExpressions(stmt parser.StmtNode) []parser.ExprNode {
	selectStmt, ok := stmt.(*parser.SelectStmt)
	if !ok || selectStmt.Fields == nil {
		return nil
	}
	var result []parser.ExprNode
	for _, field := range selectStmt.Fields.Fields {
		if field == nil || field.Expr == nil {
			continue
		}
		collectSelectSubqueryWhereExpressions(field.Expr, &result)
	}
	return result
}

func collectSelectSubqueryWhereExpressions(expr parser.ExprNode, result *[]parser.ExprNode) {
	switch node := expr.(type) {
	case *parser.SubqueryExpr:
		if selectStmt, ok := node.Query.(*parser.SelectStmt); ok {
			*result = append(*result, selectStmt.Where)
		}
	case *parser.ParenthesesExpr:
		collectSelectSubqueryWhereExpressions(node.Expr, result)
	case *parser.UnaryOperationExpr:
		collectSelectSubqueryWhereExpressions(node.V, result)
	case *parser.BinaryOperationExpr:
		collectSelectSubqueryWhereExpressions(node.L, result)
		collectSelectSubqueryWhereExpressions(node.R, result)
	}
}

func resolveSubqueryOutputColumn(root *explain.VirtualTable, query *LogicalQuery) (int, string) {
	if root == nil || root.SelectFields == nil || query == nil || len(query.Tables) == 0 {
		return -1, ""
	}
	field := root.SelectFields.Get(0)
	if field == nil || field.Column == nil {
		return -1, ""
	}
	column := strings.ToLower(field.Name())
	for _, tableName := range columnTableNames(field.Column) {
		for _, table := range query.Tables {
			if strings.EqualFold(tableName, table.Alias) || strings.EqualFold(tableName, table.RealName) {
				return table.ID, column
			}
		}
	}
	if len(query.Tables) == 1 {
		return query.Tables[0].ID, column
	}
	return -1, column
}

func collectWhereSubqueryTypes(expr parser.ExprNode) []SubqueryType {
	var result []SubqueryType
	var visit func(parser.ExprNode)
	visit = func(node parser.ExprNode) {
		switch e := node.(type) {
		case *parser.PatternInExpr:
			if e.Sel != nil {
				if e.Not {
					result = append(result, SubqueryTypeNotIn)
				} else {
					result = append(result, SubqueryTypeIn)
				}
				return
			}
			visit(e.Expr)
			for _, item := range e.List {
				visit(item)
			}
		case *parser.ExistsSubqueryExpr:
			if e.Not {
				result = append(result, SubqueryTypeNotExists)
			} else {
				result = append(result, SubqueryTypeExists)
			}
		case *parser.CompareSubqueryExpr:
			result = append(result, SubqueryTypeCompare)
		case *parser.SubqueryExpr:
			result = append(result, SubqueryTypeScalar)
		case *parser.BinaryOperationExpr:
			visit(e.L)
			visit(e.R)
		case *parser.UnaryOperationExpr:
			visit(e.V)
		case *parser.ParenthesesExpr:
			visit(e.Expr)
		}
	}
	visit(expr)
	return result
}

func collectWhereSubqueryPredicates(expr parser.ExprNode) []parser.ExprNode {
	var result []parser.ExprNode
	var visit func(parser.ExprNode, parser.ExprNode)
	visit = func(node parser.ExprNode, owner parser.ExprNode) {
		if node == nil {
			return
		}
		switch e := node.(type) {
		case *parser.PatternInExpr:
			if e.Sel != nil {
				result = append(result, e)
				return
			}
			visit(e.Expr, owner)
			for _, item := range e.List {
				visit(item, owner)
			}
		case *parser.ExistsSubqueryExpr:
			result = append(result, e)
		case *parser.CompareSubqueryExpr:
			result = append(result, e)
		case *parser.SubqueryExpr:
			if owner != nil {
				result = append(result, owner)
			} else {
				result = append(result, e)
			}
		case *parser.BinaryOperationExpr:
			if e.Op == parser.OpLogicAnd || e.Op == parser.OpLogicOr || e.Op == parser.OpLogicXor {
				visit(e.L, nil)
				visit(e.R, nil)
				return
			}
			visit(e.L, e)
			visit(e.R, e)
		case *parser.UnaryOperationExpr:
			if owner == nil {
				owner = e
			}
			visit(e.V, owner)
		case *parser.ParenthesesExpr:
			visit(e.Expr, owner)
		}
	}
	visit(expr, nil)
	return result
}

func buildInnerTableNameMap(innerTables []*LogicalTable) map[string]int {
	innerNames := make(map[string]int, len(innerTables)*2)
	for _, table := range innerTables {
		if table == nil {
			continue
		}
		for _, name := range []string{table.Alias, table.RealName} {
			name = strings.ToLower(name)
			if name != "" {
				innerNames[name] = table.ID
			}
		}
	}
	return innerNames
}

func extractCorrelationPredicates(expr parser.ExprNode, innerTables []*LogicalTable,
	outerNames map[string]bool) ([]LogicalJoinPredicate, bool, bool, map[string]bool, error) {
	innerNames := buildInnerTableNameMap(innerTables)
	var correlations []LogicalJoinPredicate
	referencedOuter := collectOuterTableRefs(expr, innerNames, outerNames)
	hasOuterRef := len(referencedOuter) > 0
	hasResidualCorrelation := false
	var visit func(parser.ExprNode) error
	visit = func(node parser.ExprNode) error {
		switch e := node.(type) {
		case *parser.ParenthesesExpr:
			return visit(e.Expr)
		case *parser.BinaryOperationExpr:
			if e.Op == parser.OpLogicAnd {
				if err := visit(e.L); err != nil {
					return err
				}
				return visit(e.R)
			}
			left, leftOK := e.L.(*parser.ColumnNameExpr)
			right, rightOK := e.R.(*parser.ColumnNameExpr)
			if !leftOK || !rightOK {
				if expressionReferencesOuterTables(e, innerNames, outerNames) {
					hasResidualCorrelation = true
				}
				return nil
			}
			leftKind, leftRef := classifyCorrelationColumn(left.Name, innerNames, outerNames)
			rightKind, rightRef := classifyCorrelationColumn(right.Name, innerNames, outerNames)
			crossesBoundary := (leftKind == "inner" && rightKind == "outer") ||
				(leftKind == "outer" && rightKind == "inner")
			if !crossesBoundary {
				if expressionReferencesOuterTables(e, innerNames, outerNames) {
					hasResidualCorrelation = true
				}
				return nil
			}
			if e.Op != parser.OpEQ {
				hasResidualCorrelation = true
				return nil
			}
			if leftKind == "inner" && rightKind == "outer" {
				correlations = append(correlations, LogicalJoinPredicate{Left: leftRef, Right: rightRef, Op: parser.OpEQ})
			}
			if leftKind == "outer" && rightKind == "inner" {
				correlations = append(correlations, LogicalJoinPredicate{Left: rightRef, Right: leftRef, Op: parser.OpEQ})
			}
		default:
			if expressionReferencesOuterTables(node, innerNames, outerNames) {
				hasResidualCorrelation = true
			}
		}
		return nil
	}
	if err := visit(expr); err != nil {
		return nil, hasOuterRef, hasResidualCorrelation, referencedOuter, err
	}
	return correlations, hasOuterRef, hasResidualCorrelation, referencedOuter, nil
}

// collectOuterTableRefs walks AST expressions and clauses read-only (avoiding
// parser.Node.Accept's in-place writes to shared AST nodes) and stops at nested
// query block boundaries so shadowed inner aliases are not misclassified.
func collectOuterTableRefs(node parser.Node, innerNames map[string]int, outerNames map[string]bool) map[string]bool {
	if node == nil || len(outerNames) == 0 {
		return nil
	}
	var refs map[string]bool
	var visit func(parser.Node)
	visit = func(n parser.Node) {
		if n == nil {
			return
		}
		switch e := n.(type) {
		case *parser.ColumnNameExpr:
			kind, ref := classifyCorrelationColumn(e.Name, innerNames, outerNames)
			if kind == "outer" {
				if refs == nil {
					refs = make(map[string]bool)
				}
				refs[strings.ToLower(ref.Table)] = true
			}
		case *parser.SubqueryExpr, *parser.ExistsSubqueryExpr, *parser.SelectStmt, *parser.SetOprStmt:
			// Nested query blocks carry their own lexical scope; their escaping
			// outer references are collected via collectEscapingSubqueryOuterRefs.
			return
		case *parser.BinaryOperationExpr:
			visit(e.L)
			visit(e.R)
		case *parser.UnaryOperationExpr:
			visit(e.V)
		case *parser.ParenthesesExpr:
			visit(e.Expr)
		case *parser.PatternInExpr:
			visit(e.Expr)
			for _, item := range e.List {
				visit(item)
			}
		case *parser.BetweenExpr:
			visit(e.Expr)
			visit(e.Left)
			visit(e.Right)
		case *parser.FuncCallExpr:
			for _, arg := range e.Args {
				visit(arg)
			}
		case *parser.AggregateFuncExpr:
			for _, arg := range e.Args {
				visit(arg)
			}
		case *parser.WindowFuncExpr:
			for _, arg := range e.Args {
				visit(arg)
			}
			if e.Spec.PartitionBy != nil {
				for _, item := range e.Spec.PartitionBy.Items {
					visit(item)
				}
			}
			if e.Spec.OrderBy != nil {
				visit(e.Spec.OrderBy)
			}
		case *parser.CaseExpr:
			visit(e.Value)
			for _, wc := range e.WhenClauses {
				if wc != nil {
					visit(wc.Expr)
					visit(wc.Result)
				}
			}
			visit(e.ElseClause)
		case *parser.WhenClause:
			visit(e.Expr)
			visit(e.Result)
		case *parser.IsNullExpr:
			visit(e.Expr)
		case *parser.IsTruthExpr:
			visit(e.Expr)
		case *parser.PatternLikeOrIlikeExpr:
			visit(e.Expr)
			visit(e.Pattern)
		case *parser.PatternRegexpExpr:
			visit(e.Expr)
			visit(e.Pattern)
		case *parser.FuncCastExpr:
			visit(e.Expr)
		case *parser.SetCollationExpr:
			visit(e.Expr)
		case *parser.RowExpr:
			for _, v := range e.Values {
				visit(v)
			}
		case *parser.CompareSubqueryExpr:
			visit(e.L)
		case *parser.MatchAgainst:
			for _, col := range e.ColumnNames {
				if col != nil {
					kind, ref := classifyCorrelationColumn(col, innerNames, outerNames)
					if kind == "outer" {
						if refs == nil {
							refs = make(map[string]bool)
						}
						refs[strings.ToLower(ref.Table)] = true
					}
				}
			}
			visit(e.Against)
		case *parser.ValuesExpr:
			if e.Column != nil {
				visit(e.Column)
			}
		case *parser.FieldList:
			for _, f := range e.Fields {
				if f != nil {
					visit(f.Expr)
				}
			}
		case *parser.SelectField:
			visit(e.Expr)
		case *parser.GroupByClause:
			for _, item := range e.Items {
				visit(item)
			}
		case *parser.HavingClause:
			visit(e.Expr)
		case *parser.OrderByClause:
			for _, item := range e.Items {
				visit(item)
			}
		case *parser.ByItem:
			visit(e.Expr)
		case *parser.Limit:
			visit(e.Count)
			visit(e.Offset)
		case *parser.TableRefsClause:
			visit(e.TableRefs)
		case *parser.Join:
			if e.On != nil {
				visit(e.On.Expr)
			}
			visit(e.Left)
			visit(e.Right)
		case *parser.OnCondition:
			visit(e.Expr)
		case *parser.TableSource:
			visit(e.Source)
		}
	}
	visit(node)
	return refs
}

func extractInnerJoinOnCorrelations(node parser.ResultSetNode, innerTables []*LogicalTable,
	innerNames map[string]int, outerNames map[string]bool) ([]LogicalJoinPredicate, bool, bool, map[string]bool, error) {
	if node == nil || len(outerNames) == 0 {
		return nil, false, false, nil, nil
	}
	var correlations []LogicalJoinPredicate
	var hasOuterRef, hasResidual bool
	var referencedOuter map[string]bool
	mergeRefs := func(found map[string]bool) {
		if len(found) == 0 {
			return
		}
		if referencedOuter == nil {
			referencedOuter = make(map[string]bool, len(found))
		}
		for name := range found {
			referencedOuter[name] = true
		}
	}
	var walk func(parser.ResultSetNode, bool) error
	walk = func(n parser.ResultSetNode, underOuterJoin bool) error {
		join, ok := n.(*parser.Join)
		if !ok || join == nil {
			return nil
		}
		isOuter := join.Tp == parser.LeftJoin || join.Tp == parser.RightJoin
		if join.On != nil && join.On.Expr != nil {
			if isOuter || underOuterJoin {
				if refs := collectOuterTableRefs(join.On.Expr, innerNames, outerNames); len(refs) > 0 {
					hasOuterRef = true
					hasResidual = true
					mergeRefs(refs)
				}
			} else {
				corrs, outer, residual, refs, err := extractCorrelationPredicates(join.On.Expr, innerTables, outerNames)
				if err != nil {
					return err
				}
				correlations = append(correlations, corrs...)
				hasOuterRef = hasOuterRef || outer
				hasResidual = hasResidual || residual
				mergeRefs(refs)
			}
		}
		if err := walk(join.Left, underOuterJoin || isOuter); err != nil {
			return err
		}
		return walk(join.Right, underOuterJoin || isOuter)
	}
	if err := walk(node, false); err != nil {
		return nil, hasOuterRef, hasResidual, referencedOuter, err
	}
	return correlations, hasOuterRef, hasResidual, referencedOuter, nil
}

func collectNonWhereOuterRefs(stmt parser.StmtNode, innerQuery *LogicalQuery,
	innerNames map[string]int, outerNames map[string]bool) map[string]bool {
	if stmt == nil || len(outerNames) == 0 {
		return nil
	}
	var refs map[string]bool
	merge := func(found map[string]bool) {
		if len(found) == 0 {
			return
		}
		if refs == nil {
			refs = make(map[string]bool, len(found))
		}
		for name := range found {
			refs[name] = true
		}
	}
	switch s := stmt.(type) {
	case *parser.SelectStmt:
		if s.Fields != nil {
			merge(collectOuterTableRefs(s.Fields, innerNames, outerNames))
		}
		if s.GroupBy != nil {
			merge(collectOuterTableRefs(s.GroupBy, innerNames, outerNames))
		}
		if s.Having != nil {
			merge(collectOuterTableRefs(s.Having, innerNames, outerNames))
		}
		if s.OrderBy != nil {
			merge(collectOuterTableRefs(s.OrderBy, innerNames, outerNames))
		}
		if s.Limit != nil {
			merge(collectOuterTableRefs(s.Limit, innerNames, outerNames))
		}
	case *parser.SetOprStmt:
		if innerQuery != nil && innerQuery.SetOp != nil {
			for _, branch := range innerQuery.SetOp.Branches {
				if branch == nil {
					continue
				}
				branchInner := buildInnerTableNameMap(branch.Tables)
				if selectBranch, ok := branch.Statement.(*parser.SelectStmt); ok {
					if selectBranch.Where != nil {
						merge(collectOuterTableRefs(selectBranch.Where, branchInner, outerNames))
					}
					if selectBranch.From != nil {
						merge(collectOuterTableRefs(selectBranch.From, branchInner, outerNames))
					}
				}
				merge(collectNonWhereOuterRefs(branch.Statement, branch, branchInner, outerNames))
			}
		}
	}
	return refs
}

func collectEscapingSubqueryOuterRefs(innerQuery *LogicalQuery,
	innerNames map[string]int, outerNames map[string]bool) map[string]bool {
	if innerQuery == nil || len(outerNames) == 0 {
		return nil
	}
	var refs map[string]bool
	record := func(nested *LogicalSubquery, scopeShadow map[string]int) {
		if nested == nil {
			return
		}
		for name := range nested.ReferencedOuterNames {
			if _, shadowed := scopeShadow[name]; shadowed {
				continue
			}
			if outerNames[name] {
				if refs == nil {
					refs = make(map[string]bool)
				}
				refs[name] = true
			}
		}
	}
	for _, nested := range innerQuery.Subqueries {
		record(nested, innerNames)
	}
	if innerQuery.SetOp != nil {
		for _, branch := range innerQuery.SetOp.Branches {
			if branch == nil {
				continue
			}
			branchShadow := buildInnerTableNameMap(branch.Tables)
			for _, nested := range branch.Subqueries {
				record(nested, branchShadow)
			}
		}
	}
	return refs
}

func expressionReferencesTables(expr parser.ExprNode, names map[string]bool) bool {
	return expressionReferencesOuterTables(expr, nil, names)
}

func expressionReferencesOuterTables(expr parser.ExprNode, innerNames map[string]int, names map[string]bool) bool {
	return len(collectOuterTableRefs(expr, innerNames, names)) > 0
}

func classifyCorrelationColumn(column *parser.ColumnName, innerNames map[string]int,
	outerNames map[string]bool) (string, ColumnRef) {
	if column == nil {
		return "", ColumnRef{}
	}
	columnName := strings.ToLower(column.GetColumnNameL())
	names := columnTableNames(column)
	// An explicit qualifier identifies an occurrence, not every occurrence of
	// its resolved physical table. Inner aliases also shadow outer aliases.
	qualifier := column.Table
	if qualifier.L == "" && column.CachedTableRef != nil {
		qualifier = column.CachedTableRef.AsName
	}
	if qualifier.L != "" {
		names = []string{strings.ToLower(qualifier.L)}
	} else {
		qualifier = column.ResolvedTable
	}
	for _, tableName := range names {
		if tableID, ok := innerNames[tableName]; ok {
			return "inner", ColumnRef{TableID: tableID, Table: tableName, Column: columnName}
		}
		if outerNames[tableName] {
			// Membership uses a folded key. Preserve the visible qualifier so
			// consumers can verify the occurrence using the session's case mode.
			if qualifier.L == tableName && qualifier.O != "" {
				tableName = qualifier.O
			}
			return "outer", ColumnRef{TableID: -1, Table: tableName, Column: columnName}
		}
	}
	return "", ColumnRef{}
}

func columnTableNames(column *parser.ColumnName) []string {
	if column == nil {
		return nil
	}
	var result []string
	seen := make(map[string]bool)
	for _, name := range []string{column.Table.L, column.ResolvedTable.L, column.ActualTable().L, column.GetOriginalTableNameL()} {
		name = strings.ToLower(strings.TrimSpace(name))
		if name != "" && !seen[name] {
			seen[name] = true
			result = append(result, name)
		}
	}
	return result
}
