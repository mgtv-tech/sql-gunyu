package cost

import (
	"slices"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// SemiJoinOrigin records the source SQL syntax of a semijoin/antijoin edge.
// MySQL enables IN semijoin from 5.6+, whereas EXISTS semijoin requires 8.0.16+.
type SemiJoinOrigin uint8

const (
	OriginExists SemiJoinOrigin = iota // EXISTS / NOT EXISTS
	OriginIn                           // IN / NOT IN
)

// SemiJoinPolarity distinguishes positive semijoins from antijoins.
// SemiJoinAnti permanently disables LooseScan, DuplicateWeedout, and MaterializeScan.
type SemiJoinPolarity uint8

const (
	SemiJoinPositive SemiJoinPolarity = iota // EXISTS / IN
	SemiJoinAnti                             // NOT EXISTS / provably non-null NOT IN
)

// OuterRowIdentity captures the complete clustered row identity required by
// reverse DuplicateWeedout to preserve outer join row multiplicity without
// collapsing valid duplicate rows (for example A(1 row) JOIN B(2 rows) + EXISTS).
type OuterRowIdentity struct {
	Valid         bool            // True iff a provably multiplicity-preserving clustered identity exists
	Tables        []*LogicalTable // Outer table instances contributing independent row multiplicity
	KeyColumns    []string        // Canonicalized identity columns (e.g. ["a.id", "b.id"])
	TotalKeyBytes uint64          // Sum of clustered PK byte widths (0 => unknown width -> conservative MEMORY_OR_DISK interval)
}

// SemiJoinEdge describes one directed semijoin/antijoin edge from ParentBlock
// to ChildSubquery with its per-edge strategy eligibility and upward PK proof.
type SemiJoinEdge struct {
	ParentBlock       *LogicalQuery
	CorrelatedTables  []*LogicalTable
	ChildSubquery     *LogicalSubquery
	Origin            SemiJoinOrigin
	Polarity          SemiJoinPolarity
	AllowedStrategies db.SemijoinSwitch
	SessionIncomplete bool
	UpwardPKBound     bool
	Children          []*SemiJoinEdge
}

// SemiJoinScope represents a structured semijoin/antijoin evaluation context
// preserving outer join topology, outer row identity, and per-edge strategy gates.
type SemiJoinScope struct {
	OuterQuery *LogicalQuery
	OuterRoot  *PlanNode
	OuterRowID OuterRowIdentity
	RootEdge   *SemiJoinEdge
}

// buildOuterRowIdentity constructs the multiplicity-preserving outer row
// identity for reverse DuplicateWeedout.
//
// Invariants:
//   - Outer queries containing LEFT/RIGHT JOIN (OuterJoin != nil) ALWAYS return
//     Valid=false: null-extended rows cannot participate in reverse Weedout/LooseScan.
//   - Single-table outer queries require an unpartitioned InnoDB non-null PK.
//   - Multi-table INNER JOIN outer queries include every table instance that can
//     amplify row multiplicity (omitting only strictly N:1 dimension tables
//     uniquely determined via an acyclic non-null PK/unique key join edge from
//     an already-included outer table). Every included instance must have an
//     unpartitioned InnoDB non-null clustered PK.
func queryHasOuterJoin(query *LogicalQuery) bool {
	if query == nil {
		return false
	}
	if query.OuterJoin != nil {
		return true
	}
	var walk func(*LogicalJoinTree) bool
	walk = func(n *LogicalJoinTree) bool {
		if n == nil {
			return false
		}
		if n.JoinType == parser.LeftJoin || n.JoinType == parser.RightJoin {
			return true
		}
		return walk(n.Left) || walk(n.Right)
	}
	return walk(query.JoinTree)
}

func clusteredPKColumnsForIdentity(info *db.TableInfo, table *LogicalTable, design *PhysicalDesign) []string {
	if design != nil && table != nil {
		for _, idx := range design.AvailableIndexes(logicalRelationKey(table)) {
			if idx != nil && idx.IsPrimary && len(idx.ColumnsL) > 0 {
				return idx.ColumnsL
			}
		}
	}
	if info != nil {
		return info.GetPrimaryKeyColumns("", "")
	}
	return nil
}

func (b *InternalWhatIfBackend) buildOuterRowIdentity(query *LogicalQuery, design *PhysicalDesign) OuterRowIdentity {
	if query == nil || queryHasOuterJoin(query) || len(query.Tables) == 0 {
		return OuterRowIdentity{}
	}
	if len(query.Tables) == 1 {
		tbl := query.Tables[0]
		info := b.tableInfoForLogical(tbl)
		if !tableSupportsClusteredIdentity(info) {
			return OuterRowIdentity{}
		}
		pk := clusteredPKColumnsForIdentity(info, tbl, design)
		if len(pk) == 0 || !columnsAllNonNull(info, pk) {
			return OuterRowIdentity{}
		}
		cols := make([]string, 0, len(pk))
		for _, c := range pk {
			cols = append(cols, tbl.Alias+"."+c)
		}
		return OuterRowIdentity{
			Valid:         true,
			Tables:        []*LogicalTable{tbl},
			KeyColumns:    cols,
			TotalKeyBytes: weedoutRowIDWidth(info, tbl, design),
		}
	}

	// Multi-table INNER JOIN outer: identify tables functionally determined
	// (N:1) by another outer table via non-null unique/PK equality join predicates.
	tableByID := make(map[int]*LogicalTable, len(query.Tables))
	for _, tbl := range query.Tables {
		if tbl == nil {
			return OuterRowIdentity{}
		}
		tableByID[tbl.ID] = tbl
	}
	// Group equality join predicates between ordered pairs (srcID -> dstID).
	type pairKey struct{ src, dst int }
	pairCols := make(map[pairKey][]string)
	for _, jp := range query.Joins {
		if jp.Op != parser.OpEQ || jp.Left.TableID == jp.Right.TableID {
			continue
		}
		leftTbl, okL := tableByID[jp.Left.TableID]
		rightTbl, okR := tableByID[jp.Right.TableID]
		if !okL || !okR {
			continue
		}
		leftInfo, rightInfo := b.tableInfoForLogical(leftTbl), b.tableInfoForLogical(rightTbl)
		if leftInfo == nil || rightInfo == nil {
			continue
		}
		compat := CheckCorrelationCompatibility(leftInfo.GetColumn(jp.Left.Column), rightInfo.GetColumn(jp.Right.Column), jp.Op)
		if !compat.IndexRefUsable || !compat.IndexEqRefUnique || compat.HasNullableSide {
			continue
		}
		pairCols[pairKey{src: leftTbl.ID, dst: rightTbl.ID}] = append(pairCols[pairKey{src: leftTbl.ID, dst: rightTbl.ID}], jp.Right.Column)
		pairCols[pairKey{src: rightTbl.ID, dst: leftTbl.ID}] = append(pairCols[pairKey{src: rightTbl.ID, dst: leftTbl.ID}], jp.Left.Column)
	}

	// Build functional dependency edges: src -> dst iff the non-null eq join
	// columns cover a full-width non-null unique/PK of dst (so each src row
	// matches at most one dst row).
	detBy := make(map[int][]int)
	for pair, cols := range pairCols {
		dstTbl := tableByID[pair.dst]
		dstInfo := b.tableInfoForLogical(dstTbl)
		if tableColumnsCoverNonNullUniqueKey(dstInfo, cols) {
			detBy[pair.dst] = append(detBy[pair.dst], pair.src)
		}
	}

	// Iteratively prune strictly N:1 leaf dimension tables whose determiners
	// remain included, breaking mutual 1:1 cycles deterministically by keeping
	// the lower TableID.
	included := make(map[int]bool, len(query.Tables))
	for _, tbl := range query.Tables {
		included[tbl.ID] = true
	}
	changed := true
	for changed {
		changed = false
		for i := len(query.Tables) - 1; i >= 0; i-- {
			tbl := query.Tables[i]
			if !included[tbl.ID] {
				continue
			}
			// Only prune tbl if some OTHER currently included table determines
			// tbl AND tbl does not uniquely determine all remaining included tables
			// with a lower ID (breaking 1:1 cycles deterministically).
			hasDet := false
			for _, srcID := range detBy[tbl.ID] {
				if srcID != tbl.ID && included[srcID] {
					// If mutual 1:1 (src is also determined by tbl), keep lower ID.
					if slices.Contains(detBy[srcID], tbl.ID) && tbl.ID < srcID {
						continue
					}
					hasDet = true
					break
				}
			}
			if hasDet && len(included) > 1 {
				// Ensure pruning tbl does not break dependency chain for another
				// already-pruned table: only prune tables with out-degree 0 among
				// currently-pruned dependents (safe conservative N:1 leaf rule).
				dependedOn := false
				for otherID, srcs := range detBy {
					if !included[otherID] && slices.Contains(srcs, tbl.ID) {
						dependedOn = true
						break
					}
				}
				if !dependedOn {
					delete(included, tbl.ID)
					changed = true
				}
			}
		}
	}

	tables := make([]*LogicalTable, 0, len(included))
	for _, tbl := range query.Tables {
		if included[tbl.ID] {
			tables = append(tables, tbl)
		}
	}
	sort.Slice(tables, func(i, j int) bool {
		if tables[i].ID != tables[j].ID {
			return tables[i].ID < tables[j].ID
		}
		return tables[i].Alias < tables[j].Alias
	})

	var keyCols []string
	var totalBytes uint64
	widthKnown := true
	for _, tbl := range tables {
		info := b.tableInfoForLogical(tbl)
		if !tableSupportsClusteredIdentity(info) {
			return OuterRowIdentity{}
		}
		pk := clusteredPKColumnsForIdentity(info, tbl, design)
		if len(pk) == 0 || !columnsAllNonNull(info, pk) {
			return OuterRowIdentity{}
		}
		for _, c := range pk {
			keyCols = append(keyCols, tbl.Alias+"."+c)
		}
		w := weedoutRowIDWidth(info, tbl, design)
		if w == 0 {
			widthKnown = false
		} else if widthKnown {
			totalBytes += w
		}
	}
	if !widthKnown {
		totalBytes = 0
	}
	return OuterRowIdentity{
		Valid:         len(tables) > 0 && len(keyCols) > 0,
		Tables:        tables,
		KeyColumns:    keyCols,
		TotalKeyBytes: totalBytes,
	}
}

func tableSupportsClusteredIdentity(info *db.TableInfo) bool {
	return info != nil && info.Meta != nil &&
		strings.EqualFold(info.Meta.Engine, "InnoDB") &&
		len(info.Meta.Partitions) == 0
}

func columnsAllNonNull(info *db.TableInfo, cols []string) bool {
	if info == nil || len(cols) == 0 {
		return false
	}
	for _, col := range cols {
		meta := info.GetColumn(col)
		if meta == nil || meta.IsNullable {
			return false
		}
	}
	return true
}

func tableColumnsCoverNonNullUniqueKey(info *db.TableInfo, cols []string) bool {
	if info == nil || len(cols) == 0 {
		return false
	}
	colSet := make(map[string]bool, len(cols))
	for _, c := range cols {
		colSet[strings.ToLower(c)] = true
	}
	if pk := info.GetPrimaryKeyColumns("", ""); len(pk) > 0 && columnsAllNonNull(info, pk) {
		allCovered := true
		for _, c := range pk {
			if !colSet[strings.ToLower(c)] {
				allCovered = false
				break
			}
		}
		if allCovered {
			return true
		}
	}
	for _, idx := range info.GetVirtualIndexes() {
		if idx == nil || !idx.IsUnique || len(idx.ColumnsL) == 0 {
			continue
		}
		allCovered := true
		for i, c := range idx.ColumnsL {
			if !colSet[c] || !info.IndexPartCoversValue(idx, i) {
				allCovered = false
				break
			}
			meta := info.GetColumn(c)
			if meta == nil || meta.IsNullable {
				allCovered = false
				break
			}
		}
		if allCovered {
			return true
		}
	}
	return false
}

// buildSemiJoinScope builds the structured SemiJoinScope for one outer block
// and target WHERE subquery, enforcing version, switch, polarity, and outer
// row-identity invariants.
func (b *InternalWhatIfBackend) buildSemiJoinScope(query *LogicalQuery, outer *PlanNode,
	subquery *LogicalSubquery, design *PhysicalDesign, options OptimizeOptions) *SemiJoinScope {
	if query == nil || subquery == nil || subquery.Query == nil {
		return nil
	}
	rootEdge := b.buildSemiJoinEdge(query, subquery, options, maxExistenceProbeDepth)
	if rootEdge == nil {
		return nil
	}
	return &SemiJoinScope{
		OuterQuery: query,
		OuterRoot:  outer,
		OuterRowID: b.buildOuterRowIdentity(query, design),
		RootEdge:   rootEdge,
	}
}

func (b *InternalWhatIfBackend) buildSemiJoinEdge(parentBlock *LogicalQuery, subquery *LogicalSubquery,
	options OptimizeOptions, depth int) *SemiJoinEdge {
	if parentBlock == nil || subquery == nil || subquery.Query == nil || depth <= 0 {
		return nil
	}
	edge := &SemiJoinEdge{
		ParentBlock:   parentBlock,
		ChildSubquery: subquery,
	}
	switch subquery.Type {
	case SubqueryTypeExists:
		edge.Origin = OriginExists
		edge.Polarity = SemiJoinPositive
	case SubqueryTypeNotExists:
		edge.Origin = OriginExists
		edge.Polarity = SemiJoinAnti
	case SubqueryTypeIn:
		edge.Origin = OriginIn
		edge.Polarity = SemiJoinPositive
	case SubqueryTypeNotIn:
		edge.Origin = OriginIn
		if b.notInBothSidesNonNull(parentBlock, subquery) {
			edge.Polarity = SemiJoinAnti
		} else {
			// Nullable NOT IN must NOT enter pure AntiJoin; keep AllowedStrategies=0.
			edge.Polarity = SemiJoinAnti
			return edge
		}
	default:
		return nil
	}

	// Collect correlated outer table instances referenced by subquery.
	seenOuter := make(map[int]bool)
	for _, corr := range subquery.Correlations {
		_, outerRef, ok := splitInnerOuterCorrelation(corr)
		if !ok {
			continue
		}
		for _, tbl := range parentBlock.Tables {
			if tbl == nil || seenOuter[tbl.ID] {
				continue
			}
			if tbl.Node != nil && tbl.Node.Canonicalizer().Identifier(outerRef.Table) == tbl.Node.Canonicalizer().Identifier(tbl.Alias) {
				seenOuter[tbl.ID] = true
				edge.CorrelatedTables = append(edge.CorrelatedTables, tbl)
			}
		}
	}

	// Compute per-edge AllowedStrategies respecting Origin, Polarity, version, and switches.
	if edge.Origin == OriginExists {
		elig := b.existsEligibility(parentBlock, subquery)
		edge.SessionIncomplete = elig.incomplete()
		for _, flag := range []db.SemijoinSwitch{
			db.SemijoinFirstMatch,
			db.SemijoinMaterialize,
			db.SemijoinLooseScan,
			db.SemijoinWeedout,
			db.SemijoinBuffer,
		} {
			if elig.allows(flag) {
				edge.AllowedStrategies |= flag
			}
		}
	} else {
		// OriginIn (IN / provably non-null NOT IN).
		if edge.Polarity == SemiJoinPositive {
			for _, flag := range []db.SemijoinSwitch{
				db.SemijoinFirstMatch,
				db.SemijoinMaterialize,
				db.SemijoinLooseScan,
				db.SemijoinWeedout,
				db.SemijoinBuffer,
			} {
				if !options.WholeQueryCost || b.allowsInSemijoinSwitch(parentBlock, subquery, flag) {
					edge.AllowedStrategies |= flag
				}
			}
		} else if b.notInAntiJoinVersionSupported(parentBlock, subquery) {
			for _, flag := range []db.SemijoinSwitch{
				db.SemijoinFirstMatch,
				db.SemijoinMaterialize,
				db.SemijoinBuffer,
			} {
				if b.allowsInSemijoinSwitch(parentBlock, subquery, flag) {
					edge.AllowedStrategies |= flag
				}
			}
		}
	}

	// Invariant: SemiJoinAnti permanently disables LooseScan and DuplicateWeedout.
	if edge.Polarity == SemiJoinAnti {
		edge.AllowedStrategies &^= db.SemijoinLooseScan | db.SemijoinWeedout
	}

	// Check UpwardPKBound when correlating to a single outer table and single inner table.
	if len(edge.CorrelatedTables) == 1 && len(subquery.Query.Tables) == 1 {
		outerTbl := edge.CorrelatedTables[0]
		innerTbl := subquery.Query.Tables[0]
		outerInfo, innerInfo := b.tableInfoForLogical(outerTbl), b.tableInfoForLogical(innerTbl)
		if outerInfo != nil && innerInfo != nil {
			_, _, edge.UpwardPKBound = nestedDriverReversePredicates(subquery, outerTbl, innerTbl, outerInfo, innerInfo)
		}
	}

	// Only recurse into nested positive EXISTS conjuncts (SemiJoinAnti is a flattening barrier).
	if edge.Polarity == SemiJoinPositive && edge.Origin == OriginExists && depth > 1 {
		if innerStmt, ok := simpleExistsSelect(subquery.Query); ok && len(subquery.Query.Subqueries) > 0 {
			for _, childSub := range subquery.Query.Subqueries {
				if childSub == nil || childSub.Type != SubqueryTypeExists || !isPositiveExistsConjunct(innerStmt.Where, childSub) {
					continue
				}
				if childEdge := b.buildSemiJoinEdge(subquery.Query, childSub, options, depth-1); childEdge != nil {
					edge.Children = append(edge.Children, childEdge)
				}
			}
		}
	}
	return edge
}
