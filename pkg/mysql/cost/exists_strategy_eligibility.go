package cost

import (
	"fmt"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

// A native EXISTS semijoin requires a legal transformation in both query
// blocks and a permitted implementation. A dependent lookup does not flatten
// the subquery and needs none of these switches.
func (b *InternalWhatIfBackend) allowsExistsStrategy(parent *LogicalQuery, sub *LogicalSubquery, requested db.SemijoinSwitch) bool {
	return b.existsEligibility(parent, sub).allows(requested)
}

// Each capture must describe the same session. Only switches unanimously
// observed on (or off) are known; disagreement and missing captures remain unknown.
type existsEligibility struct {
	available, hash bool
	on, off         db.SemijoinSwitch
}

const existsSessionWarning = "Target-session semijoin settings are missing or inconsistent. EXISTS comparisons include only strategies with confirmed eligibility."

func (b *InternalWhatIfBackend) existsEligibility(parent *LogicalQuery, sub *LogicalSubquery) existsEligibility {
	if !existsConvertibleBlocks(parent, sub) || logicalQueryLimit(sub.Query.Statement) != nil {
		return existsEligibility{}
	}
	// MySQL 8.0.16 added EXISTS transformation, 8.0.17 added antijoins,
	// and 8.0.20 added hash execution for semijoins and antijoins.
	patch := 16
	if sub.Type == SubqueryTypeNotExists {
		patch = 17
	}
	state := existsEligibility{available: true, hash: true, on: ^db.SemijoinSwitch(0), off: ^db.SemijoinSwitch(0)}
	observe := func(v util.MySQLVersion, switches *db.OptimizerSwitches) {
		state.hash = state.hash && mysqlExistsVersion(v, 20)
		if switches == nil {
			state.on, state.off = 0, 0
			return
		}
		state.on &= switches.SemijoinKnown & switches.SemijoinEnabled
		state.off &= switches.SemijoinKnown &^ switches.SemijoinEnabled
	}
	if b.DBCtx != nil && b.DBCtx.HasOnlineSession() {
		if !mysqlExistsVersion(b.DBCtx.Version, patch) {
			return existsEligibility{}
		}
		switches, _ := b.DBCtx.SessionSemijoinSwitches()
		observe(b.DBCtx.Version, &switches)
		return state
	}
	for _, block := range []*LogicalQuery{parent, sub.Query} {
		if len(block.Tables) == 0 {
			return existsEligibility{}
		}
		for _, table := range block.Tables {
			info := b.tableInfoForLogical(table)
			if info == nil || info.Stats == nil || !mysqlExistsVersion(info.Stats.MySQLVersion, patch) {
				return existsEligibility{}
			}
			observe(info.Stats.MySQLVersion, info.Stats.OptimizerSwitches)
		}
	}
	return state
}

// LIMIT is checked at the membership boundary; other block properties also
// determine whether this comparison needs the pinned session's settings.
func existsConvertibleBlocks(parent *LogicalQuery, sub *LogicalSubquery) bool {
	if parent == nil || sub == nil || sub.Query == nil || sub.Location != "WHERE" ||
		(sub.Type != SubqueryTypeExists && sub.Type != SubqueryTypeNotExists) {
		return false
	}
	if !sub.Correlated && !stableExistsInput(sub.Query) {
		return false
	}
	outer, outerOK := parent.Statement.(*parser.SelectStmt)
	inner, innerOK := sub.Query.Statement.(*parser.SelectStmt)
	return outerOK && innerOK && requiredWhereTerm(outer.Where, sub.PredicateExpr) &&
		inner.Having == nil && inner.GroupBy == nil && sub.Query.SetOp == nil &&
		queryAggregateCount(sub.Query) == 0 && len(sub.Query.Windows) == 0 &&
		(outer.SelectStmtOpts == nil || !outer.StraightJoin) && (inner.SelectStmtOpts == nil || !inner.StraightJoin)
}

func (s existsEligibility) allows(requested db.SemijoinSwitch) bool {
	if !s.available || (requested&db.SemijoinBuffer != 0 && !s.hash) || s.on&db.SemijoinTransform == 0 {
		return false
	}
	if s.on&requested == requested {
		return true
	}
	// MySQL retains weedout as a fallback when all alternatives were switched off.
	const alternatives = db.SemijoinFirstMatch | db.SemijoinLooseScan | db.SemijoinMaterialize
	return requested == db.SemijoinWeedout && s.off&(requested|alternatives) == requested|alternatives
}

func (s existsEligibility) incomplete() bool {
	if !s.available || s.off&db.SemijoinTransform != 0 {
		return false
	}
	required := db.SemijoinTransform | db.SemijoinFirstMatch | db.SemijoinLooseScan | db.SemijoinWeedout | db.SemijoinMaterialize
	if s.hash && s.off&db.SemijoinFirstMatch == 0 {
		required |= db.SemijoinBuffer
	}
	return required&^(s.on|s.off) != 0
}

// The data fingerprint used to validate a census is unchanged when the
// session permits a different strategy. Only plans containing an EXISTS
// filter and their enclosing blocks depend on these switches.
func (b *InternalWhatIfBackend) existsSessionIdentity() string {
	descriptor := func(version util.MySQLVersion, switches *db.OptimizerSwitches) string {
		var known, enabled db.SemijoinSwitch
		if switches != nil {
			known, enabled = switches.SemijoinKnown, switches.SemijoinEnabled
		}
		return fmt.Sprintf("%v:%d:%d", version, known, enabled&known)
	}
	if b.DBCtx != nil && b.DBCtx.HasOnlineSession() {
		if !mysqlExistsVersion(b.DBCtx.Version, 16) {
			return descriptor(b.DBCtx.Version, nil)
		}
		s, _ := b.DBCtx.SessionSemijoinSwitches()
		return descriptor(b.DBCtx.Version, &s)
	}
	var parts []string
	for key, info := range b.TableInfos {
		if info != nil && info.Stats != nil {
			parts = append(parts, key.Encode()+":"+descriptor(info.Stats.MySQLVersion, info.Stats.OptimizerSwitches))
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, "|")
}

func mysqlExistsVersion(version util.MySQLVersion, patch int) bool {
	return version.IsMySQL() && (version.Major > 8 || version.Major == 8 && (version.Minor > 0 || version.Patch >= patch))
}

func mysqlHashJoinVersion(version util.MySQLVersion) bool {
	return version.IsMySQL() && (version.Major > 8 || version.Major == 8 && (version.Minor > 0 || version.Patch >= 18))
}

// allowsHashJoin checks whether the target MySQL version and recorded switches
// permit hash join execution (MySQL 8.0.18+, with hash_join and
// block_nested_loop enabled). It reads only in-memory version and table stats
// so ordinary JOIN optimization never triggers extra live DB round trips.
func (b *InternalWhatIfBackend) allowsHashJoin(query *LogicalQuery) bool {
	if b == nil {
		return true
	}
	if b.DBCtx != nil && b.DBCtx.HasOnlineSession() && b.DBCtx.Version.IsMySQL() && !mysqlHashJoinVersion(b.DBCtx.Version) {
		return false
	}
	if query == nil {
		return true
	}
	for _, table := range query.Tables {
		info := b.tableInfoForLogical(table)
		if info == nil || info.Stats == nil {
			continue
		}
		version := info.Stats.MySQLVersion
		switches := info.Stats.OptimizerSwitches
		if version.IsMySQL() {
			if !mysqlHashJoinVersion(version) {
				return false
			}
			if switches != nil && (!switches.HashJoin || !switches.BlockNestedLoop) {
				return false
			}
		} else if switches != nil && switches.SemijoinKnown&db.SemijoinBuffer != 0 && switches.SemijoinEnabled&db.SemijoinBuffer == 0 {
			return false
		}
	}
	return true
}

// allowsInSemijoinSwitch returns false when session switches are explicitly
// observed to disable semijoin transformation or the requested strategy.
// Unlike EXISTS (8.0.16+), IN semijoin strategies exist since MySQL 5.6; when
// switches were not captured, offline callers keep default eligibility.
func (b *InternalWhatIfBackend) allowsInSemijoinSwitch(query *LogicalQuery, sub *LogicalSubquery, requested db.SemijoinSwitch) bool {
	if b == nil {
		return true
	}
	var known, enabled db.SemijoinSwitch
	have := false
	observe := func(switches *db.OptimizerSwitches) {
		if switches == nil || switches.SemijoinKnown == 0 {
			return
		}
		if !have {
			known = switches.SemijoinKnown
			enabled = switches.SemijoinEnabled & switches.SemijoinKnown
			have = true
			return
		}
		known &= switches.SemijoinKnown
		enabled &= switches.SemijoinEnabled & switches.SemijoinKnown
	}
	if b.DBCtx != nil && b.DBCtx.HasOnlineSession() {
		if switches, live := b.DBCtx.SessionSemijoinSwitches(); live {
			observe(&switches)
		}
	} else {
		for _, block := range []*LogicalQuery{query, sub.Query} {
			if block == nil {
				continue
			}
			for _, table := range block.Tables {
				if info := b.tableInfoForLogical(table); info != nil && info.Stats != nil {
					observe(info.Stats.OptimizerSwitches)
				}
			}
		}
	}
	if !have {
		return true
	}
	off := known &^ enabled
	if off&db.SemijoinTransform != 0 {
		return false
	}
	if requested == 0 {
		return true
	}
	if off&requested == 0 {
		return true
	}
	// MySQL retains DuplicateWeedout as a fallback when all alternatives are off.
	const alternatives = db.SemijoinFirstMatch | db.SemijoinLooseScan | db.SemijoinMaterialize
	return requested == db.SemijoinWeedout && off&(requested|alternatives) == requested|alternatives
}

// stableExistsInput proves the value of an uncorrelated membership test can
// be reused for the statement. Every expression must depend only on literals
// and the local base relations. Opaque functions (including RAND and UDFs),
// locks and unknown query sources keep per-outer-row evaluation.
func stableExistsInput(query *LogicalQuery) bool {
	stmt, ok := query.Statement.(*parser.SelectStmt)
	if !ok || stmt.LockInfo != nil || stmt.With != nil || stmt.Fields == nil || len(stmt.Lists) != 0 ||
		len(query.Windows) != 0 || len(query.Subqueries) != 0 {
		return false
	}
	var stable func(parser.ExprNode) bool
	stable = func(expr parser.ExprNode) bool {
		switch e := expr.(type) {
		case nil, *parser.ValueExpr:
			return true
		case *parser.ColumnNameExpr:
			for _, table := range query.Tables {
				if table != nil && table.Node != nil && table.Node.IsPhysical() && existenceColumnBelongsTo(e.Name, table) {
					return true
				}
			}
		case *parser.ParenthesesExpr:
			return stable(e.Expr)
		case *parser.BinaryOperationExpr:
			return stable(e.L) && stable(e.R)
		case *parser.UnaryOperationExpr:
			return stable(e.V)
		case *parser.IsNullExpr:
			return stable(e.Expr)
		case *parser.IsTruthExpr:
			return stable(e.Expr)
		case *parser.BetweenExpr:
			return stable(e.Expr) && stable(e.Left) && stable(e.Right)
		case *parser.PatternInExpr:
			if e.Sel != nil || !stable(e.Expr) {
				return false
			}
			for _, item := range e.List {
				if !stable(item) {
					return false
				}
			}
			return true
		case *parser.PatternLikeOrIlikeExpr:
			return stable(e.Expr) && stable(e.Pattern)
		case *parser.CaseExpr:
			if !stable(e.Value) || !stable(e.ElseClause) {
				return false
			}
			for _, clause := range e.WhenClauses {
				if clause == nil || !stable(clause.Expr) || !stable(clause.Result) {
					return false
				}
			}
			return true
		}
		return false
	}
	var baseRefs func(parser.ResultSetNode) bool
	baseRefs = func(node parser.ResultSetNode) bool {
		switch n := node.(type) {
		case nil, *parser.TableName:
			return true
		case *parser.TableSource:
			return baseRefs(n.Source)
		case *parser.Join:
			return (n.On == nil || stable(n.On.Expr)) && baseRefs(n.Left) && baseRefs(n.Right)
		}
		return false
	}
	if stmt.From != nil && !baseRefs(stmt.From.TableRefs) || !stable(stmt.Where) || stmt.Having != nil && !stable(stmt.Having.Expr) {
		return false
	}
	for _, field := range stmt.Fields.Fields {
		if field == nil || !stable(field.Expr) {
			return false
		}
	}
	if stmt.GroupBy != nil {
		for _, g := range stmt.GroupBy.Items {
			if !stable(g.Expr) {
				return false
			}
		}
	}
	if stmt.OrderBy != nil {
		for _, o := range stmt.OrderBy.Items {
			if !stable(o.Expr) {
				return false
			}
		}
	}
	return stmt.Limit == nil || stable(stmt.Limit.Count) && stable(stmt.Limit.Offset)
}
