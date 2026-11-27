package explain

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// ErrExplainRelationAmbiguous identifies a native-plan relation that cannot be
// associated with exactly one physical relation.
var ErrExplainRelationAmbiguous = errors.New("EXPLAIN relation is ambiguous")

// ExplainRelationBindingStatus describes whether one physical relation was
// uniquely associated with a native EXPLAIN table access.
type ExplainRelationBindingStatus string

const (
	// ExplainRelationMapped means the relation has one unique plan access.
	ExplainRelationMapped ExplainRelationBindingStatus = "MAPPED"
	// ExplainRelationMissing means no plan access matched the relation.
	ExplainRelationMissing ExplainRelationBindingStatus = "MISSING"
	// ExplainRelationAmbiguous means more than one relation or plan access is a candidate.
	ExplainRelationAmbiguous ExplainRelationBindingStatus = "AMBIGUOUS"
)

// ExplainRelationBinding is the query-block-local mapping result for one
// physical relation.
type ExplainRelationBinding struct {
	QueryBlockID int                          `json:"query_block_id"`
	PlanPath     string                       `json:"plan_path,omitempty"`
	Relation     *relation.Identity           `json:"relation,omitempty"`
	Status       ExplainRelationBindingStatus `json:"status"`
	Reason       string                       `json:"reason,omitempty"`
	VirtualTable *VirtualTable                `json:"-"`
	TableAccess  *ExplainTableAccess          `json:"-"`
}

// RelationBindings returns a copy of the bindings saved by MapToExplain.
func (vt *VirtualTable) RelationBindings() []ExplainRelationBinding {
	if vt == nil {
		return nil
	}
	return append([]ExplainRelationBinding(nil), vt.ExplainBindings...)
}

type explainPlanAccess struct {
	queryBlockID int
	planPath     string
	access       *ExplainTableAccess
	used         bool
}

type explainPlanBlock struct {
	queryBlockID int
	planPath     string
	accesses     []*explainPlanAccess
}

func bindUniqueExplainRelations(vt *VirtualTable, result *ExplainResult) []ExplainRelationBinding {
	if vt == nil {
		return nil
	}

	physicalTables := vt.AllPhysicalTables()
	relationsByBlock := make(map[int][]*VirtualTable)
	for _, table := range physicalTables {
		if table == nil || !table.IsPhysical() {
			continue
		}
		table.TableAccess = nil
		table.ExplainBinding = nil
		blockID := table.QueryBlockID
		if blockID <= 0 {
			blockID = 1
		}
		relationsByBlock[blockID] = append(relationsByBlock[blockID], table)
	}

	blocks := collectExplainPlanBlocks(result)
	accessesByBlock := make(map[int][]*explainPlanAccess, len(blocks))
	var allAccesses []*explainPlanAccess
	for _, block := range blocks {
		accessesByBlock[block.queryBlockID] = append(accessesByBlock[block.queryBlockID], block.accesses...)
		allAccesses = append(allAccesses, block.accesses...)
	}
	blockIDs := make([]int, 0, len(relationsByBlock))
	for blockID := range relationsByBlock {
		blockIDs = append(blockIDs, blockID)
	}
	sort.Ints(blockIDs)
	for _, blockID := range blockIDs {
		bindQueryBlockRelations(relationsByBlock[blockID], accessesByBlock[blockID])
	}

	// Parser query-block offsets and MySQL select_id values are not guaranteed to
	// align after optimizer rewrites. A global fallback is safe only when both
	// the AST relation name and the remaining plan access are unique.
	reconcileGloballyUniqueMissingBindings(physicalTables, allAccesses)
	reconcileAlignedQueryBlockBindings(physicalTables, allAccesses)
	reconcileNestedSubqueryBindings(vt, allAccesses)

	bindings := make([]ExplainRelationBinding, 0, len(physicalTables))
	for _, table := range physicalTables {
		if table != nil && table.ExplainBinding != nil {
			bindings = append(bindings, *table.ExplainBinding)
		}
	}
	return bindings
}

func reconcileGloballyUniqueMissingBindings(tables []*VirtualTable, accesses []*explainPlanAccess) {
	aliases := make(map[string]int)
	realNames := make(map[string]int)
	for _, table := range tables {
		if table == nil {
			continue
		}
		if table.HasExplicitAlias() {
			aliases[table.canonicalizer.Identifier(table.Alias.O)]++
		} else {
			realNames[table.RelationKey().Table]++
		}
	}
	for _, table := range tables {
		if table == nil || table.ExplainBinding == nil || table.ExplainBinding.Status != ExplainRelationMissing {
			continue
		}
		name := table.RelationKey().Table
		matchKind := "globally unique real name"
		displayName := table.RelationIdentity().DisplayTable
		if table.HasExplicitAlias() {
			name = table.canonicalizer.Identifier(table.Alias.O)
			matchKind = "globally unique explicit alias"
			displayName = table.Alias.O
			if aliases[name] != 1 {
				continue
			}
		} else if realNames[name] != 1 {
			continue
		}
		candidates := matchingPlanAccesses(table, accesses, name)
		if len(candidates) == 1 {
			bindCandidates(table, candidates, matchKind, displayName)
		}
	}
}

func reconcileNestedSubqueryBindings(root *VirtualTable, accesses []*explainPlanAccess) {
	accessBlocks := make(map[*ExplainTableAccess]int, len(accesses))
	for _, access := range accesses {
		if access != nil && access.access != nil {
			accessBlocks[access.access] = access.queryBlockID
		}
	}

	var visit func(*VirtualTable, []int)
	visit = func(node *VirtualTable, inherited []int) {
		if node == nil {
			return
		}
		scopeSet := make(map[int]bool)
		for _, blockID := range inherited {
			scopeSet[blockID] = true
		}
		collectMappedMainTreeBlocks(node, accessBlocks, scopeSet)
		scope := make([]int, 0, len(scopeSet))
		for blockID := range scopeSet {
			scope = append(scope, blockID)
		}
		sort.Ints(scope)

		for _, subquery := range append(append([]*VirtualTable(nil), node.SelectSubs...), node.WhereSubs...) {
			bindMissingMainTreeRelations(subquery, scope, accesses)
			visit(subquery, scope)
		}
		for _, child := range node.Children {
			visit(child, inherited)
		}
		for _, cte := range node.CTEDefs {
			visit(cte, nil)
		}
	}
	visit(root, nil)
}

func collectMappedMainTreeBlocks(node *VirtualTable, accessBlocks map[*ExplainTableAccess]int, blocks map[int]bool) {
	if node == nil {
		return
	}
	if node.ExplainBinding != nil && node.ExplainBinding.Status == ExplainRelationMapped && node.TableAccess != nil {
		if blockID, ok := accessBlocks[node.TableAccess]; ok {
			blocks[blockID] = true
		}
	}
	for _, child := range node.Children {
		collectMappedMainTreeBlocks(child, accessBlocks, blocks)
	}
}

func bindMissingMainTreeRelations(node *VirtualTable, planBlocks []int, accesses []*explainPlanAccess) {
	if node == nil || len(planBlocks) == 0 {
		return
	}
	allowed := make(map[int]bool, len(planBlocks))
	for _, blockID := range planBlocks {
		allowed[blockID] = true
	}
	var visit func(*VirtualTable)
	visit = func(table *VirtualTable) {
		if table == nil {
			return
		}
		if table.IsPhysical() && table.ExplainBinding != nil && table.ExplainBinding.Status == ExplainRelationMissing {
			name := table.RelationKey().Table
			matchKind := "parent-aligned subquery real name"
			displayName := table.RelationIdentity().DisplayTable
			if table.HasExplicitAlias() {
				name = table.canonicalizer.Identifier(table.Alias.O)
				matchKind = "parent-aligned subquery alias"
				displayName = table.Alias.O
			}
			var candidates []*explainPlanAccess
			for _, access := range accesses {
				if access != nil && allowed[access.queryBlockID] {
					candidates = append(candidates, access)
				}
			}
			matches := matchingPlanAccesses(table, candidates, name)
			if len(matches) == 1 {
				bindCandidates(table, matches, matchKind, displayName)
			}
		}
		for _, child := range table.Children {
			visit(child)
		}
	}
	visit(node)
}

func reconcileAlignedQueryBlockBindings(tables []*VirtualTable, accesses []*explainPlanAccess) {
	alignment := make(map[int]int)
	conflicts := make(map[int]bool)
	for _, table := range tables {
		if table == nil || table.ExplainBinding == nil || table.ExplainBinding.Status != ExplainRelationMapped || table.TableAccess == nil {
			continue
		}
		for _, access := range accesses {
			if access == nil || access.access != table.TableAccess {
				continue
			}
			astBlock := table.QueryBlockID
			if astBlock <= 0 {
				astBlock = 1
			}
			if existing, ok := alignment[astBlock]; ok && existing != access.queryBlockID {
				conflicts[astBlock] = true
			} else {
				alignment[astBlock] = access.queryBlockID
			}
			break
		}
	}
	for _, table := range tables {
		if table == nil || table.ExplainBinding == nil || table.ExplainBinding.Status != ExplainRelationMissing {
			continue
		}
		astBlock := table.QueryBlockID
		if astBlock <= 0 {
			astBlock = 1
		}
		planBlock, ok := alignment[astBlock]
		if !ok || conflicts[astBlock] {
			continue
		}
		name := table.RelationKey().Table
		matchKind := "aligned query-block real name"
		displayName := table.RelationIdentity().DisplayTable
		if table.HasExplicitAlias() {
			name = table.canonicalizer.Identifier(table.Alias.O)
			matchKind = "aligned query-block alias"
			displayName = table.Alias.O
		}
		var candidates []*explainPlanAccess
		for _, access := range accesses {
			if access != nil && access.queryBlockID == planBlock {
				candidates = append(candidates, access)
			}
		}
		matches := matchingPlanAccesses(table, candidates, name)
		if len(matches) == 1 {
			bindCandidates(table, matches, matchKind, displayName)
		}
	}
}

func bindQueryBlockRelations(tables []*VirtualTable, accesses []*explainPlanAccess) {
	aliases := make(map[string][]*VirtualTable)
	for _, table := range tables {
		if table == nil || table.ExplainBinding != nil || !table.HasExplicitAlias() {
			continue
		}
		alias := table.canonicalizer.Identifier(table.Alias.O)
		aliases[alias] = append(aliases[alias], table)
	}

	// Alias bindings are resolved before any real-name lookup can consume a
	// same-named plan entry.
	for _, table := range tables {
		if table == nil || table.ExplainBinding != nil || !table.HasExplicitAlias() {
			continue
		}
		alias := table.canonicalizer.Identifier(table.Alias.O)
		group := aliases[alias]
		if len(group) != 1 {
			for _, ambiguous := range group {
				if ambiguous.ExplainBinding == nil {
					setExplainBinding(ambiguous, nil, ExplainRelationAmbiguous,
						fmt.Sprintf("query block contains %d relations with alias %q: %v", len(group), ambiguous.Alias.O, ErrExplainRelationAmbiguous), "")
				}
			}
			continue
		}
		candidates := matchingPlanAccesses(table, accesses, alias)
		bindCandidates(table, candidates, "explicit alias", table.Alias.O)
	}

	realNames := make(map[string][]*VirtualTable)
	for _, table := range tables {
		if table == nil || table.ExplainBinding != nil || table.HasExplicitAlias() {
			continue
		}
		key := table.RelationKey()
		realNames[key.Table] = append(realNames[key.Table], table)
	}
	for _, table := range tables {
		if table == nil || table.ExplainBinding != nil || table.HasExplicitAlias() {
			continue
		}
		name := table.RelationKey().Table
		group := realNames[name]
		identity := table.RelationIdentity()
		if len(group) != 1 {
			paths := matchingPlanPaths(table, accesses, name)
			for _, ambiguous := range group {
				if ambiguous.ExplainBinding == nil {
					ambiguousIdentity := ambiguous.RelationIdentity()
					setExplainBinding(ambiguous, nil, ExplainRelationAmbiguous,
						fmt.Sprintf("query block contains %d remaining relations named %q: %v", len(group), ambiguousIdentity.DisplayTable, ErrExplainRelationAmbiguous), paths)
				}
			}
			continue
		}
		candidates := matchingPlanAccesses(table, accesses, name)
		bindCandidates(table, candidates, "unique real name", identity.DisplayTable)
	}
}

func bindCandidates(table *VirtualTable, candidates []*explainPlanAccess, matchKind, displayName string) {
	switch len(candidates) {
	case 0:
		setExplainBinding(table, nil, ExplainRelationMissing,
			fmt.Sprintf("no EXPLAIN table access matched %s %q", matchKind, displayName), "")
	case 1:
		candidate := candidates[0]
		candidate.used = true
		setExplainBinding(table, candidate.access, ExplainRelationMapped,
			fmt.Sprintf("matched by %s", matchKind), candidate.planPath)
	default:
		paths := make([]string, 0, len(candidates))
		for _, candidate := range candidates {
			paths = append(paths, candidate.planPath)
		}
		setExplainBinding(table, nil, ExplainRelationAmbiguous,
			fmt.Sprintf("%d EXPLAIN table accesses matched %s %q: %v", len(candidates), matchKind, displayName, ErrExplainRelationAmbiguous), strings.Join(paths, ","))
	}
}

func matchingPlanAccesses(table *VirtualTable, accesses []*explainPlanAccess, name string) []*explainPlanAccess {
	var matches []*explainPlanAccess
	for _, candidate := range accesses {
		if candidate == nil || candidate.used || candidate.access == nil {
			continue
		}
		if table.canonicalizer.Identifier(candidate.access.TableName) == name {
			matches = append(matches, candidate)
		}
	}
	return matches
}

func matchingPlanPaths(table *VirtualTable, accesses []*explainPlanAccess, name string) string {
	matches := matchingPlanAccesses(table, accesses, name)
	paths := make([]string, 0, len(matches))
	for _, match := range matches {
		paths = append(paths, match.planPath)
	}
	return strings.Join(paths, ",")
}

func setExplainBinding(table *VirtualTable, access *ExplainTableAccess, status ExplainRelationBindingStatus, reason, planPath string) {
	identity := table.RelationIdentity()
	binding := &ExplainRelationBinding{
		QueryBlockID: table.QueryBlockID,
		PlanPath:     planPath,
		Relation:     &identity,
		Status:       status,
		Reason:       reason,
		VirtualTable: table,
		TableAccess:  access,
	}
	if binding.QueryBlockID <= 0 {
		binding.QueryBlockID = 1
	}
	table.TableAccess = access
	table.ExplainBinding = binding
}

func collectExplainPlanBlocks(result *ExplainResult) []*explainPlanBlock {
	if result == nil || result.QueryBlock == nil {
		return nil
	}
	var blocks []*explainPlanBlock
	seen := make(map[*ExplainQueryBlock]bool)
	collectExplainPlanBlock(result.QueryBlock, "query_block", 1, seen, &blocks)

	hasAccess := false
	for _, block := range blocks {
		if len(block.accesses) > 0 {
			hasAccess = true
			break
		}
	}
	if !hasAccess && len(result.RawJSON) > 0 {
		fallback := collectTableAccessListFromRawJSON(result.RawJSON)
		if fallback != nil {
			root := blocks[0]
			for i, entry := range fallback.entries {
				root.accesses = append(root.accesses, &explainPlanAccess{
					queryBlockID: root.queryBlockID,
					planPath:     fmt.Sprintf("%s/raw_table[%d]", root.planPath, i),
					access:       entry.access,
				})
			}
		}
	}
	return blocks
}

func collectExplainPlanBlock(qb *ExplainQueryBlock, path string, fallbackID int, seen map[*ExplainQueryBlock]bool, blocks *[]*explainPlanBlock) {
	if qb == nil || seen[qb] {
		return
	}
	seen[qb] = true
	blockID := qb.SelectID
	if blockID <= 0 {
		blockID = fallbackID
	}
	block := &explainPlanBlock{queryBlockID: blockID, planPath: path}
	list := collectTableAccessListFromQB(qb)
	nested := nestedMaterializedAccesses(list)
	seenAccesses := make(map[*ExplainTableAccess]bool)
	if list != nil {
		for _, entry := range list.entries {
			if entry == nil || entry.access == nil || seenAccesses[entry.access] {
				continue
			}
			if nested[entry.access] {
				continue
			}
			seenAccesses[entry.access] = true
			index := len(block.accesses)
			block.accesses = append(block.accesses, &explainPlanAccess{
				queryBlockID: blockID,
				planPath:     fmt.Sprintf("%s/table[%d]", path, index),
				access:       entry.access,
			})
		}
	}
	*blocks = append(*blocks, block)

	for i, access := range block.accesses {
		if access.access.MaterializedFromSubquery != nil {
			collectExplainPlanBlock(access.access.MaterializedFromSubquery.Explain,
				fmt.Sprintf("%s/table[%d]/materialized/query_block", path, i), blockID, seen, blocks)
		}
	}
	for i, subquery := range qb.SelectListSubqueries {
		if subquery != nil {
			collectExplainPlanBlock(subquery.Explain, fmt.Sprintf("%s/select_list_subqueries[%d]/query_block", path, i), blockID, seen, blocks)
		}
	}
	for i, subquery := range qb.AttachedSubqueries {
		if subquery != nil {
			collectExplainPlanBlock(subquery.Explain, fmt.Sprintf("%s/attached_subqueries[%d]/query_block", path, i), blockID, seen, blocks)
		}
	}
	for i, subquery := range qb.Subqueries {
		if subquery != nil {
			collectExplainPlanBlock(subquery.Explain, fmt.Sprintf("%s/subqueries[%d]/query_block", path, i), blockID, seen, blocks)
		}
	}
	if qb.UnionResult != nil {
		for i, specification := range qb.UnionResult.QuerySpecifications {
			if specification != nil {
				collectExplainPlanBlock(specification.Explain, fmt.Sprintf("%s/union_result/query_specifications[%d]/query_block", path, i), blockID, seen, blocks)
			}
		}
	}
	collectOperationSubqueryBlocks(qb, path, blockID, seen, blocks)
}

func nestedMaterializedAccesses(list *tableAccessList) map[*ExplainTableAccess]bool {
	nested := make(map[*ExplainTableAccess]bool)
	if list == nil {
		return nested
	}
	for _, entry := range list.entries {
		if entry == nil || entry.access == nil || entry.access.MaterializedFromSubquery == nil {
			continue
		}
		for _, access := range collectTableAccessListFromQB(entry.access.MaterializedFromSubquery.Explain).entries {
			if access != nil && access.access != nil {
				nested[access.access] = true
			}
		}
	}
	return nested
}

func collectOperationSubqueryBlocks(qb *ExplainQueryBlock, path string, fallbackID int, seen map[*ExplainQueryBlock]bool, blocks *[]*explainPlanBlock) {
	collectAttached := func(subqueries []*ExplainAttachedSubquery, base string) {
		for i, subquery := range subqueries {
			if subquery != nil {
				collectExplainPlanBlock(subquery.Explain, fmt.Sprintf("%s/%s[%d]/query_block", path, base, i), fallbackID, seen, blocks)
			}
		}
	}
	if qb.OrderingOperation != nil {
		collectAttached(qb.OrderingOperation.SelectListSubqueries, "ordering_operation/select_list_subqueries")
	}
	if qb.GroupingOperation != nil {
		collectAttached(qb.GroupingOperation.SelectListSubqueries, "grouping_operation/select_list_subqueries")
	}
	if qb.DuplicatesRemoval != nil {
		collectAttached(qb.DuplicatesRemoval.SelectListSubqueries, "duplicates_removal/select_list_subqueries")
	}
}
