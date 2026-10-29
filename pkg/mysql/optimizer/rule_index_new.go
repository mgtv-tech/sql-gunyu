package optimizer

import (
	"math"
	"sort"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
)

// 参考DB2（Index Selection in the DB2 Universal Database）和 SQL Server DTA 来生成候选索引

type candidateIndex struct {
	deferCost     bool     // Whole-query evaluation owns admission for generated alternatives.
	columnNames   []string // 原始列名（用于后续创建 VirtualIndex）
	coveringCols  []string // 覆盖列名
	joinCols      string
	candidateType string  // ESR / ERS / existing
	fastCost      float64 // 快速估算成本
	selectivity   float64 // 快速估算选择性
	sourceCNFIdxs []int   // Source conjuncts; this is not proof of predicate consumption.
}

const (
	maxRangeLeadingAlternatives = 3
)

// candidateIndexesForConjunct 根据单个 conjunct 生成候选索引，可能存在多个候选索引，后面再做剪枝
func candidateIndexesForConjunct(ctx *AdvisorContext, pt *explain.VirtualTable,
	tableInfo *db.TableInfo, conjunct *explain.Conjunct, existingIndexes []*db.VirtualIndex) ([]*candidateIndex, []*Issue) {

	if conjunct == nil || conjunct.OpConditions == nil || tableInfo == nil {
		return nil, nil
	}

	tableNameL := pt.GetRealNameL()
	supportsDescIdx := ctx.DBCtx != nil && ctx.DBCtx.Version.GEV8()

	// 1. 提取 conjunct 中的列分类
	cc, warnings := classifyColumnsFromConjunct(conjunct, pt, tableInfo, tableNameL, ctx.Language, ctx.Catalog, ctx.OptimizationConfig)
	if cc == nil || (len(cc.eqCols) == 0 && len(cc.inCols) == 0 && len(cc.rangeCols) == 0) {
		// 如果cc为nil且有warnings，warnings是IssueNotSuitableForIndex，则将warning的Severity改高优先级
		if cc == nil && len(warnings) > 0 {
			for _, warning := range warnings {
				if warning.Type == IssueNotSuitableForIndex {
					warning.Severity = analysis.SeverityWarning
				}
			}
		}
		return nil, warnings
	}

	// 1.5 PK-only 提前终止：当所有条件列都是 PK 列时，聚簇索引已最优，无需生成二级索引候选
	if allColumnsPK(pt, cc) {
		columns := make([]string, 0, len(cc.eqCols)+len(cc.inCols)+len(cc.rangeCols))
		for _, column := range append(append(append([]indexColumn(nil), cc.eqCols...), cc.inCols...), cc.rangeCols...) {
			columns = append(columns, column.name)
		}
		reason := CandidateReason{
			Code: "PRIMARY_KEY_ALREADY_SERVES", Stage: "ELIGIBILITY",
			Disposition: CandidateDispositionNoOpportunity, Rule: "table_index", Clause: "WHERE", Columns: columns,
		}
		setCandidateReasonMessage(ctx.AnalyzeContext, &reason, OptCandidatePrimaryKeyServes, map[string]any{"Table": pt.GetRealNameO()})
		recordCandidateReason(ctx.AnalyzeContext, pt, reason)
		return nil, warnings
	}

	// 2. 为多个范围条件分别生成有界首列候选。SQL 书写顺序不能
	// 决定持久索引设计，最终选择交给 whole-query what-if。
	tableRows := tableInfo.GetTableRows()
	costCtx := buildCostContext(ctx)
	var candidates []*candidateIndex
	for _, variant := range rangeLeadingVariants(cc, tableInfo) {
		esrCols, esrCoveringCols := generateESRCandidate(pt, variant, ctx.OptimizationConfig, supportsDescIdx, tableRows)
		var ersCols, ersCoveringCols []string
		if (len(variant.sortCols) > 0 || len(variant.groupCols) > 0) && len(variant.rangeCols) > 0 {
			ersCols, ersCoveringCols = generateERSCandidate(pt, variant, ctx.OptimizationConfig, supportsDescIdx, tableRows)
		}
		esrCols = append(esrCols, esrCoveringCols...)
		ersCols = append(ersCols, ersCoveringCols...)

		// 实际谁更优，还是要取决于成本的估算，这是最直接最准确的。
		// 在全局上讲：
		// • 如果是OLTP系统（高并发、低延迟，CPU 资源比 I/O 更珍贵）：则选择 ESR。
		// • 如果是OLAP系统（大批量、复杂过滤）：可以考虑 ERS，通过强化过滤能力来减少数据流转量。

		variantCandidates := make([]*candidateIndex, 0, 2)
		if candidate := estimateCandidateIndex(costCtx, "ESR", esrCols, esrCoveringCols, variant, conjunct, tableInfo, pt); candidate != nil {
			variantCandidates = append(variantCandidates, candidate)
		}
		if !columnsEqual(esrCols, ersCols) {
			if candidate := estimateCandidateIndex(costCtx, "ERS", ersCols, ersCoveringCols, variant, conjunct, tableInfo, pt); candidate != nil {
				variantCandidates = append(variantCandidates, candidate)
			}
		}

		candidates = append(candidates, variantCandidates...)
	}
	for _, columns := range cost.PatternIndexAlternatives(indexPatternForTable(pt, tableInfo, cc), candidateMaxColumns(ctx.OptimizationConfig)) {
		if candidate := estimateCandidateIndex(costCtx, "PATTERN", columns, nil, cc, conjunct, tableInfo, pt); candidate != nil {
			candidates = append(candidates, candidate)
		}
	}

	bounded := candidates[:0]
	for _, candidate := range candidates {
		if len(candidate.columnNames) <= candidateMaxColumns(ctx.OptimizationConfig) {
			candidate.deferCost = true
			bounded = append(bounded, candidate)
		}
	}
	candidates = deduplicateCandidatesByColumns(bounded)
	// Reject exact duplicates before spending the global search budget.
	if len(candidates) > 0 && ctx != nil && ctx.AnalyzeContext != nil {
		ctx.CandidateFunnel.OpportunitiesFound++
		ctx.CandidateFunnel.CandidatesGenerated += len(candidates)
	}
	for _, candidate := range candidates {
		columns := toLowerSlice(candidate.columnNames)
		if existingIndex := existingCoveringIndex(existingIndexes, columns); existingIndex != "" {
			reason := CandidateReason{
				Code: "EXISTING_INDEX_COVERS", Stage: "ELIGIBILITY",
				Disposition: CandidateDispositionNoOpportunity, Rule: "table_index", Clause: "WHERE",
				Columns: append([]string(nil), columns...), ExistingIndex: existingIndex,
				NextAction: "KEEP_EXISTING_INDEX",
			}
			setCandidateReasonMessage(ctx.AnalyzeContext, &reason, OptCandidateExistingIndexCovers, map[string]any{
				"Table": pt.GetRealNameO(), "Columns": strings.Join(columns, ", "),
			})
			recordCandidateReason(ctx.AnalyzeContext, pt, reason)
		}
	}
	candidates = filterDuplicateWithExisting(candidates, existingIndexes)

	return candidates, warnings
}

func estimateCandidateIndex(costCtx *cost.CostContext, candidateType string, columns, covering []string,
	cc *classifiedColumns, conjunct *explain.Conjunct, tableInfo *db.TableInfo, pt *explain.VirtualTable) *candidateIndex {
	if len(columns) == 0 {
		return nil
	}
	index := buildCandidateIndexColumns(columns, cc)
	if index == nil || len(index.Columns) == 0 {
		return nil
	}
	selectivity := cost.FastEstimateSelectivityForCandidate(costCtx, index, tableInfo)
	return &candidateIndex{
		columnNames:   columns,
		coveringCols:  covering,
		joinCols:      joinColsToString(columns),
		candidateType: candidateType,
		fastCost:      cost.FastEstimateForCandidate(costCtx, index, conjunct, tableInfo, pt, selectivity),
		selectivity:   selectivity,
	}
}

func rangeLeadingVariants(cc *classifiedColumns, tableInfo *db.TableInfo) []*classifiedColumns {
	if cc == nil || len(cc.rangeCols) <= 1 {
		return []*classifiedColumns{cc}
	}

	ranges := append([]indexColumn(nil), cc.rangeCols...)
	sort.SliceStable(ranges, func(i, j int) bool {
		left := columnDistinctCount(tableInfo, ranges[i].name)
		right := columnDistinctCount(tableInfo, ranges[j].name)
		if left != right {
			return left > right
		}
		return strings.ToLower(ranges[i].name) < strings.ToLower(ranges[j].name)
	})
	if len(ranges) > maxRangeLeadingAlternatives {
		ranges = ranges[:maxRangeLeadingAlternatives]
	}

	variants := make([]*classifiedColumns, 0, len(ranges))
	for _, leader := range ranges {
		variant := *cc
		variant.rangeCols = make([]indexColumn, 0, len(cc.rangeCols))
		variant.rangeCols = append(variant.rangeCols, leader)
		for _, column := range cc.rangeCols {
			if !strings.EqualFold(column.name, leader.name) {
				variant.rangeCols = append(variant.rangeCols, column)
			}
		}
		variants = append(variants, &variant)
	}
	return variants
}

func columnDistinctCount(tableInfo *db.TableInfo, column string) int64 {
	if tableInfo == nil {
		return 0
	}
	stats := tableInfo.GetColumnStats(strings.ToLower(column))
	if stats == nil {
		return 0
	}
	return stats.GetDistinctCount()
}

// candidateIndexesForConjuncts retains bounded alternatives for each conjunct.
// Only identical keys are merged; global search owns design selection.
func candidateIndexesForConjuncts(ctx *AdvisorContext, pt *explain.VirtualTable,
	tableInfo *db.TableInfo, conjuncts []*explain.Conjunct, existingIndexes []*db.VirtualIndex) ([]*candidateIndex, []*Issue) {

	if len(conjuncts) == 0 || tableInfo == nil {
		return nil, nil
	}

	// Phase 1: 按每个 conjunct 生成候选索引
	var allCandidates []*candidateIndex
	var warnings []*Issue
	for source, conj := range conjuncts {
		perConj, perWarnings := candidateIndexesForConjunct(ctx, pt, tableInfo, conj, existingIndexes)
		for _, candidate := range perConj {
			candidate.sourceCNFIdxs = []int{source}
		}
		allCandidates = append(allCandidates, perConj...)
		warnings = append(warnings, perWarnings...)
	}

	if len(allCandidates) == 0 {
		return nil, warnings
	}

	// Phase 2: 去重 — 相同列组合只保留成本更低的，合并 CNF 来源
	allCandidates = deduplicateCandidatesByColumns(allCandidates)

	// Keep physical alternatives for whole-query comparison. A local prefix,
	// covering score, or set-cover decision cannot establish global dominance.
	sort.SliceStable(allCandidates, func(i, j int) bool { return allCandidates[i].joinCols < allCandidates[j].joinCols })

	return allCandidates, warnings
}

// greedySetCover 贪心集合覆盖：选择最少的候选索引集合覆盖所有 CNF，且无冗余
func greedySetCover(candidates []*candidateIndex, totalCNFs int, maxIndexes int) []*candidateIndex {
	if len(candidates) == 0 || totalCNFs == 0 {
		return nil
	}

	uncovered := make(map[int]bool)
	for i := 0; i < totalCNFs; i++ {
		uncovered[i] = true
	}

	used := make([]bool, len(candidates))
	var selected []*candidateIndex

	for len(uncovered) > 0 && len(selected) < maxIndexes {
		// 选择覆盖最多未覆盖 CNF 的候选，平局选 cost 更低的
		bestIdx := -1
		bestGain := 0
		bestCost := math.MaxFloat64

		for i, c := range candidates {
			if used[i] {
				continue
			}
			gain := 0
			for _, cnfIdx := range c.sourceCNFIdxs {
				if uncovered[cnfIdx] {
					gain++
				}
			}
			if gain > bestGain || (gain == bestGain && gain > 0 && c.fastCost < bestCost) {
				bestIdx = i
				bestGain = gain
				bestCost = c.fastCost
			}
		}

		if bestIdx < 0 || bestGain == 0 {
			break // 没有候选能覆盖更多 CNF
		}

		used[bestIdx] = true
		selected = append(selected, candidates[bestIdx])
		for _, cnfIdx := range candidates[bestIdx].sourceCNFIdxs {
			delete(uncovered, cnfIdx)
		}
	}

	// 贪心算法每步只看"当前边际增益最大"，不考虑后续选择可能回头覆盖早期选择的 CNF。
	// SourceCNFIdxs 是静态的完整覆盖集（不只是增量），所以后续选的索引可能"顺带"覆盖了早期索引的所有 CNF，使其变成冗余。
	/*
	  假设有 5 个 CNF（{0,1,2,3,4}）和 3 个候选索引：
	  ┌──────┬────────────┬──────┐
	  │ 候选  │ 覆盖的 CNF  │ cost │
	  ├──────┼────────────┼──────┤
	  │ A    │ {0, 1, 2}  │ 1    │
	  ├──────┼────────────┼──────┤
	  │ B    │ {0, 1, 3}  │ 1    │
	  ├──────┼────────────┼──────┤
	  │ C    │ {2, 4}     │ 1    │
	  └──────┴────────────┴──────┘
	  贪心过程：
	  1. Step 1: A gain=3, B gain=3, C gain=2 → 选 A。未覆盖：{3, 4}
	  2. Step 2: B gain=1({3}), C gain=1({4}) → 选 B。未覆盖：{4}
	  3. Step 3: C gain=1({4}) → 选 C。全部覆盖。

	  结果 selected = {A, B, C}。但此时 A 是冗余的：B 覆盖了 {0,1}，C 覆盖了 {2}，B∪C = {0,1,2,3,4} 已经覆盖全部 CNF。
	*/
	// 去冗余：检查每个 selected，如果移除后仍全覆盖则移除
	selected = removeRedundantIndexes(selected)

	return selected
}

// removeRedundantIndexes 移除冗余索引（移除后仍能覆盖所有已覆盖的 CNF）
func removeRedundantIndexes(selected []*candidateIndex) []*candidateIndex {
	if len(selected) <= 1 {
		return selected
	}

	// 按 cost 降序排序，优先移除 cost 高的冗余索引
	sorted := make([]*candidateIndex, len(selected))
	copy(sorted, selected)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].fastCost > sorted[j].fastCost
	})

	// 计算当前覆盖集
	coveredByAll := make(map[int]bool)
	for _, c := range sorted {
		for _, idx := range c.sourceCNFIdxs {
			coveredByAll[idx] = true
		}
	}

	kept := make([]bool, len(sorted))
	for i := range kept {
		kept[i] = true
	}

	for i, c := range sorted {
		// 尝试移除 i，看其他保留的索引是否仍覆盖 c 的所有 CNF
		allCoveredByOthers := true
		for _, cnfIdx := range c.sourceCNFIdxs {
			coveredByOther := false
			for j, other := range sorted {
				if j == i || !kept[j] {
					continue
				}
				for _, otherCNF := range other.sourceCNFIdxs {
					if otherCNF == cnfIdx {
						coveredByOther = true
						break
					}
				}
				if coveredByOther {
					break
				}
			}
			if !coveredByOther {
				allCoveredByOthers = false
				break
			}
		}
		if allCoveredByOthers {
			kept[i] = false
		}
	}

	var result []*candidateIndex
	for i, c := range sorted {
		if kept[i] {
			result = append(result, c)
		}
	}
	return result
}

// ==================== 辅助函数 ====================

// buildCandidateIndexColumns 将列名序列映射为 CandidateIndexColumn 类型
func buildCandidateIndexColumns(colNames []string, cc *classifiedColumns) *cost.CandidateIndex {
	if len(colNames) == 0 || cc == nil {
		return nil
	}

	// 建立列分类查找表
	eqSet := make(map[string]bool)
	for _, c := range cc.eqCols {
		eqSet[strings.ToLower(c.name)] = true
	}
	inSet := make(map[string]bool)
	subquerySet := make(map[string]bool)
	for _, c := range cc.inCols {
		inSet[strings.ToLower(c.name)] = true
		subquerySet[strings.ToLower(c.name)] = c.colType == "subquery_in"
	}
	rangeSet := make(map[string]bool)
	for _, c := range cc.rangeCols {
		rangeSet[strings.ToLower(c.name)] = true
	}
	sortSet := make(map[string]bool)
	for _, c := range cc.sortCols {
		sortSet[strings.ToLower(c.name)] = true
	}
	groupSet := make(map[string]bool)
	for _, c := range cc.groupCols {
		groupSet[strings.ToLower(c.name)] = true
	}

	var cols []cost.CandidateIndexColumn
	for _, name := range colNames {
		nameL := strings.ToLower(name)
		var colType cost.CandidateIndexColumnType

		switch {
		case eqSet[nameL]:
			colType = cost.CandidateIndexColumnTypeEq
		case subquerySet[nameL]:
			colType = cost.CandidateIndexColumnTypeSubqueryIn
		case inSet[nameL]:
			colType = cost.CandidateIndexColumnTypeIn
		case rangeSet[nameL]:
			colType = cost.CandidateIndexColumnTypeRange
		case groupSet[nameL]:
			colType = cost.CandidateIndexColumnTypeGroup
		case sortSet[nameL]:
			colType = cost.CandidateIndexColumnTypeSort
		default:
			// An unconstrained payload key stops the usable access prefix.
			colType = cost.CandidateIndexColumnTypeSort
		}

		cols = append(cols, cost.CandidateIndexColumn{
			NameL: nameL,
			Type:  colType,
		})
	}

	return &cost.CandidateIndex{Columns: cols}
}

// buildCostContext 从 AdvisorContext 构建 CostContext
func buildCostContext(ctx *AdvisorContext) *cost.CostContext {
	return cost.NewCostContext(ctx.DBCtx)
}

// significantCostGap 判断两个成本之间是否存在显著差距
// 差距 >= 2*MinImprovementPercent 时认为显著
func significantCostGap(costA, costB float64, config *OptimizationConfig) bool {
	minCost := math.Min(costA, costB)
	maxCost := math.Max(costA, costB)
	if minCost <= 0 {
		return maxCost > 0
	}
	threshold := 10.53 // 2 * 5.26 (default MinImprovementPercent)
	if config != nil && config.MinImprovementPercent > 0 {
		threshold = 2 * config.MinImprovementPercent
	}
	gap := improvementPercent(maxCost, minCost)
	return gap >= threshold
}

// filterDuplicateWithExisting removes exact existing keys, not narrower prefixes.
func filterDuplicateWithExisting(candidates []*candidateIndex, existing []*db.VirtualIndex) []*candidateIndex {
	if len(existing) == 0 {
		return candidates
	}

	var result []*candidateIndex
	for _, c := range candidates {
		candidateColsL := toLowerSlice(c.columnNames)
		isDup := false
		for _, idx := range existing {
			if columnsEqual(candidateColsL, idx.ColumnsL) {
				isDup = true
				break
			}
		}
		if !isDup {
			result = append(result, c)
		}
	}
	return result
}

// deduplicateCandidatesByColumns 对相同列组合的候选去重，保留成本更低的，合并 CNF 来源
func deduplicateCandidatesByColumns(candidates []*candidateIndex) []*candidateIndex {
	type dedupKey = string // 用小写列名拼接作为 key

	best := make(map[dedupKey]*candidateIndex)
	order := make([]dedupKey, 0) // 保持顺序

	for _, c := range candidates {
		key := c.joinCols
		if existing, ok := best[key]; ok {
			pattern := existing.candidateType == "PATTERN" || c.candidateType == "PATTERN"
			sources := append(append([]int(nil), existing.sourceCNFIdxs...), c.sourceCNFIdxs...)
			sort.Ints(sources)
			merged := sources[:0]
			for _, source := range sources {
				if len(merged) == 0 || merged[len(merged)-1] != source {
					merged = append(merged, source)
				}
			}
			// 保留成本更低的
			if c.fastCost < existing.fastCost {
				*existing = *c
			}
			if pattern {
				existing.candidateType = "PATTERN"
			}
			existing.sourceCNFIdxs = merged
		} else {
			best[key] = c
			order = append(order, key)
		}
	}

	result := make([]*candidateIndex, 0, len(order))
	for _, key := range order {
		result = append(result, best[key])
	}
	return result
}

// computeCandidateCNFCoverage 计算候选索引的列能覆盖哪些 CNF（前缀列匹配）
func computeCandidateCNFCoverage(columns []string, conjuncts []*explain.Conjunct, tableNameL string) []int {
	if len(columns) == 0 || len(conjuncts) == 0 {
		return nil
	}
	firstColL := strings.ToLower(columns[0])

	var covered []int
	for idx, conj := range conjuncts {
		if conj.OpConditions == nil {
			continue
		}
		for _, op := range conj.OpConditions.Data() {
			if (op.RealTableL == "" || strings.EqualFold(op.RealTableL, tableNameL)) &&
				strings.EqualFold(op.ColumnL, firstColL) {
				covered = append(covered, idx)
				break
			}
		}
	}
	return covered
}

// pruneByPrefix 前缀剪枝：如果 index(a,b,c) 的 cost <= index(a,b)，则剪掉 (a,b)
func pruneByPrefix(candidates []*candidateIndex) []*candidateIndex {
	if len(candidates) <= 1 {
		return candidates
	}

	pruned := make(map[int]bool)
	for i := 0; i < len(candidates); i++ {
		if pruned[i] {
			continue
		}
		for j := 0; j < len(candidates); j++ {
			if i == j || pruned[j] {
				continue
			}
			// 如果 j 是 i 的前缀，且 i 的 cost <= j 的 cost，则剪掉 j
			iColsL := toLowerSlice(candidates[i].columnNames)
			jColsL := toLowerSlice(candidates[j].columnNames)
			if len(iColsL) >= len(jColsL) && isPrefixOfL(jColsL, iColsL) && candidates[i].fastCost <= candidates[j].fastCost {
				pruned[j] = true
			}
		}
	}

	var result []*candidateIndex
	for i, c := range candidates {
		if !pruned[i] {
			result = append(result, c)
		}
	}
	return result
}

// mergeByCommonPrefix 贪心地将共享最长公共前缀的候选合并为单个索引，以减少索引数量
//
// 算法：
//  1. 按首列分组，只在同组内尝试合并
//  2. 每轮在组内通过配对找到最长公共前缀，然后收集所有共享该前缀的候选一起合并
//  3. 构建合并候选 = 公共前缀 + 最优候选的剩余列（+ 覆盖索引列）
//  4. 比较：合并方案总成本 vs 原方案总成本（N 个独立索引 + index merge 惩罚）
//  5. 更低则采纳（移除子集全部候选，加入合并候选），继续下一轮
//  6. 否则标记此前缀不再尝试，继续寻找其他前缀
//
// 举例说明：
//
//	输入候选（Phase 1+2 生成）:
//	  候选0: (a, b, x)  CNF1  cost=0.5
//	  候选1: (a, b, y)  CNF2  cost=0.6
//	  候选2: (a, c, z)  CNF3  cost=0.7
//	  候选3: (d, e)     CNF4  cost=0.8
//
//	Step 1 — 按首列分组:
//	  组"a": [候选0, 候选1, 候选2]
//	  组"d": [候选3]（< 2 个，跳过）
//
//	Step 2 — 组"a"内贪心迭代:
//
//	  Round 1: 枚举所有活跃对的公共前缀
//	    pair(0,1): prefix = (a, b), len=2
//	    pair(0,2): prefix = (a),    len=1
//	    pair(1,2): prefix = (a),    len=1
//	    → 最长前缀 = (a, b)
//	    → 收集所有以 (a, b) 开头的候选 = {候选0, 候选1}
//
//	    构建合并候选: prefix(a,b) + 候选0(cost更低) 的剩余列(x) → (a, b, x)
//	    成本估算: merged 对 CNF1 和 CNF2 分别估算，取最差 → mergedCost=0.55
//	    成本比较:
//	      原方案:   (0.5 + 0.6) + (0.5+0.6)*0.15 = 1.265（2 个索引 + index merge 惩罚）
//	      合并方案: 0.55（单个索引）
//	    → 合并更优，采纳。移除候选0、1，加入 merged(a,b,x)
//
//	  Round 2: 活跃候选 = [merged(a,b,x), 候选2(a,c,z)]
//	    pair(merged, 2): prefix = (a), len=1
//	    → 收集所有以 (a) 开头的候选 = {merged, 候选2}（2 个）
//
//	    构建合并候选: prefix(a) + merged 的剩余列(b,x) → (a, b, x)
//	    成本估算: merged2 对 CNF3 的成本很高（c 列不在前部）→ mergedCost=4.0
//	    成本比较:
//	      原方案:   (0.55 + 0.7) + (0.55+0.7)*0.15 = 1.44
//	      合并方案: 4.0
//	    → 不合并，标记前缀 (a) 跳过。无更多前缀可尝试，结束。
//
//	输出: [merged(a,b,x), 候选2(a,c,z), 候选3(d,e)]
//	效果: 3 个首列相同的候选缩减为 2 个索引
func mergeByCommonPrefix(ctx *AdvisorContext, pt *explain.VirtualTable,
	tableInfo *db.TableInfo, candidates []*candidateIndex, conjuncts []*explain.Conjunct) []*candidateIndex {
	if len(candidates) <= 1 {
		return candidates
	}

	// ---- 第一步：按首列（小写）分组 ----
	// 首列不同的候选不可能共享任何前缀，分组后只在组内尝试合并
	type group struct {
		indices []int // 该组在 candidates 切片中的下标集合（会动态追加合并产物）
	}
	groups := make(map[string]*group)
	var groupOrder []string // 保持遍历顺序稳定

	for i, c := range candidates {
		if len(c.columnNames) == 0 {
			continue
		}
		firstColL := strings.ToLower(c.columnNames[0])
		g, ok := groups[firstColL]
		if !ok {
			g = &group{}
			groups[firstColL] = g
			groupOrder = append(groupOrder, firstColL)
		}
		g.indices = append(g.indices, i)
	}

	maxCols := 10
	if ctx.OptimizationConfig != nil && ctx.OptimizationConfig.MaxIndexColumns > 0 {
		maxCols = ctx.OptimizationConfig.MaxIndexColumns
	}

	costCtx := buildCostContext(ctx)
	tableNameL := pt.GetRealNameL()

	// index merge 惩罚系数：MySQL 用多个索引做 sort-union / intersect 时的额外 I/O + CPU 开销比例
	const indexMergePenaltyFactor = 0.15

	// removed[i] = true 表示 candidates[i] 已被合并消耗，最终输出时跳过
	removed := make(map[int]bool)
	// newCandidates 记录新增的合并候选，仅用于判断"是否发生过合并"
	var newCandidates []*candidateIndex

	// ---- 第二步：对每个组独立做贪心迭代合并 ----
	for _, firstColL := range groupOrder {
		g := groups[firstColL]
		if len(g.indices) < 2 {
			continue
		}

		// 记录已尝试但放弃的前缀（用前缀的列拼接 key 标识）
		skipPrefixes := make(map[string]bool)

		// 贪心循环：每轮合并一批共享最长前缀的候选，直到无法继续
		for {
			// 2a. 收集组内所有未被移除的活跃候选下标
			activeIndices := make([]int, 0, len(g.indices))
			for _, idx := range g.indices {
				if !removed[idx] {
					activeIndices = append(activeIndices, idx)
				}
			}
			if len(activeIndices) < 2 {
				break
			}

			// 2b. 枚举所有活跃对的公共前缀，收集去重后的不同前缀
			//     例: (a,b,x) 和 (a,b,y) → 前缀 "a,b"
			//         (a,b,x) 和 (a,c,z) → 前缀 "a"
			type prefixInfo struct {
				cols   []string // 前缀列
				length int      // 前缀长度
			}
			distinctPrefixes := make(map[string]*prefixInfo) // key → prefixInfo

			for ai := 0; ai < len(activeIndices); ai++ {
				for aj := ai + 1; aj < len(activeIndices); aj++ {
					i, j := activeIndices[ai], activeIndices[aj]
					pLen := commonPrefixLen(candidates[i].columnNames, candidates[j].columnNames)
					if pLen < 1 {
						continue
					}
					pCols := candidates[i].columnNames[:pLen]
					pKey := joinColsToString(pCols)
					if skipPrefixes[pKey] {
						continue
					}
					if _, ok := distinctPrefixes[pKey]; !ok {
						distinctPrefixes[pKey] = &prefixInfo{cols: pCols, length: pLen}
					}
				}
			}

			if len(distinctPrefixes) == 0 {
				break // 没有可用的公共前缀
			}

			// 2c. 对每个不同前缀，收集所有共享该前缀的活跃候选，计算总成本
			//     选择最优前缀：最长优先，平局选总成本最高（合并收益潜力最大）
			type mergeGroup struct {
				prefix  *prefixInfo
				key     string
				indices []int   // 共享此前缀的活跃候选下标
				sumCost float64 // 这些候选的 fastCost 之和
			}

			var bestGroup *mergeGroup
			for key, pInfo := range distinctPrefixes {
				mg := &mergeGroup{prefix: pInfo, key: key}
				prefixColsL := pInfo.cols
				for _, idx := range activeIndices {
					candColsL := candidates[idx].columnNames
					if isPrefixOfL(prefixColsL, candColsL) {
						mg.indices = append(mg.indices, idx)
						mg.sumCost += candidates[idx].fastCost
					}
				}
				if len(mg.indices) < 2 {
					continue // 前缀至少需要匹配 2 个候选
				}
				if bestGroup == nil ||
					pInfo.length > bestGroup.prefix.length ||
					(pInfo.length == bestGroup.prefix.length && mg.sumCost > bestGroup.sumCost) {
					bestGroup = mg
				}
			}

			if bestGroup == nil {
				break // 没有前缀能匹配 >= 2 个候选
			}

			// 2d. 用选中的前缀和候选子集构建合并候选
			//     = 公共前缀 + 最优候选(fastCost 最低)的剩余列
			//     + 如果追加其他候选的列后能形成覆盖索引，则追加
			subset := make([]*candidateIndex, len(bestGroup.indices))
			for i, idx := range bestGroup.indices {
				subset[i] = candidates[idx]
			}
			mergedCols := buildMergedColumns(subset, bestGroup.prefix.length, pt, maxCols)

			// 2e. 去重：如果合并结果和某个现有活跃候选完全相同，跳过
			if isDuplicateCandidate(mergedCols, candidates, removed) {
				skipPrefixes[bestGroup.key] = true
				continue
			}

			// 2f. 快速估算合并候选的成本
			//     对每个覆盖的 CNF 分别估算，取最差（最大）成本
			mergedFastCost, mergedSel := estimateMergedCost(costCtx, mergedCols, conjuncts, tableNameL, pt, tableInfo, ctx.OptimizationConfig)
			if mergedFastCost <= 0 {
				skipPrefixes[bestGroup.key] = true
				continue
			}

			// 2g. 核心决策：比较两个方案的总成本
			//
			//     原方案（保留 N 个独立索引）:
			//       sum(cost_i) + sum(cost_i) * 0.15
			//       其中 0.15 是 index merge 的额外开销比例
			//       sum 已隐含 N 的影响：候选越多，总成本越高，惩罚也越高
			//
			//     合并方案（单个索引）:
			//       mergedFastCost（对所有覆盖 CNF 的最差成本）
			separateCost := bestGroup.sumCost + bestGroup.sumCost*indexMergePenaltyFactor

			if mergedFastCost <= separateCost {
				// ---- 合并更优，采纳 ----
				// 标记子集中所有候选为已移除
				for _, idx := range bestGroup.indices {
					removed[idx] = true
				}

				mc := &candidateIndex{
					columnNames:   mergedCols,
					joinCols:      joinColsToString(mergedCols),
					candidateType: "MERGED",
					fastCost:      mergedFastCost,
					selectivity:   mergedSel,
				}

				// 将合并候选追加到 candidates 切片末尾，并记录其下标到组内
				// 这样下一轮迭代中，合并产物可以继续与组内其他活跃候选配对
				newIdx := len(candidates)
				candidates = append(candidates, mc)
				g.indices = append(g.indices, newIdx)
				newCandidates = append(newCandidates, mc)
				// continue → 进入下一轮
			} else {
				// ---- 合并不划算，标记此前缀不再尝试 ----
				skipPrefixes[bestGroup.key] = true
				// continue → 尝试其他前缀
			}
		}
	}

	// ---- 第三步：输出结果 ----
	if len(newCandidates) == 0 {
		return candidates // 没有发生任何合并，原样返回
	}

	// 收集所有未被移除的候选（原有未参与合并的 + 新增的合并产物）
	var result []*candidateIndex
	for i, c := range candidates {
		if !removed[i] {
			result = append(result, c)
		}
	}
	return result
}

// commonPrefixLen 计算两个列名序列的公共前缀长度
func commonPrefixLen(a, b []string) int {
	minLen := len(a)
	if len(b) < minLen {
		minLen = len(b)
	}
	for i := 0; i < minLen; i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return minLen
}

// buildMergedColumns 从 N 个候选构建合并候选的列序列
// 公共前缀 + 最优候选(fastCost 最低)的剩余列 + 如果能形成覆盖索引则追加其他候选的列
func buildMergedColumns(subset []*candidateIndex, prefixLen int, pt *explain.VirtualTable, maxCols int) []string {
	if len(subset) == 0 {
		return nil
	}

	// 选 fastCost 最低的作为主候选
	best := subset[0]
	for _, c := range subset[1:] {
		if c.fastCost < best.fastCost {
			best = c
		}
	}

	// 公共前缀 + 主候选的剩余列
	mergedCols := make([]string, len(best.columnNames))
	copy(mergedCols, best.columnNames)

	seen := make(map[string]bool)
	for _, col := range mergedCols {
		seen[strings.ToLower(col)] = true
	}

	// 收集所有其他候选的前缀后剩余列
	var extraCols []string
	for _, c := range subset {
		if c == best {
			continue
		}
		for i := prefixLen; i < len(c.columnNames); i++ {
			colL := strings.ToLower(c.columnNames[i])
			if !seen[colL] {
				extraCols = append(extraCols, c.columnNames[i])
				seen[colL] = true
			}
		}
	}

	// 只有当追加额外列后能形成覆盖索引（避免回表）时才追加
	if len(extraCols) > 0 {
		tryCols := make([]string, len(mergedCols))
		copy(tryCols, mergedCols)
		for _, col := range extraCols {
			if len(tryCols) < maxCols {
				tryCols = append(tryCols, col)
			}
		}
		coveringCols := getCoveringColumns(tryCols, pt, maxCols)
		tryCols = append(tryCols, coveringCols...)
		if wouldBeCovering(tryCols, pt) {
			mergedCols = tryCols
		}
	}

	return mergedCols
}

// wouldBeCovering 检查列集合是否能覆盖查询所需的所有列
// InnoDB 二级索引隐式包含主键列，因此 PK 列不计入需要覆盖的列数
func wouldBeCovering(cols []string, pt *explain.VirtualTable) bool {
	if pt == nil || !pt.CoveringIndexEligible || pt.HasWildcardProjection || pt.ProjectedColumns == nil {
		return false
	}
	indexed := collections.NewSet[string]()
	for _, col := range cols {
		indexed.Add(strings.ToLower(col))
	}
	for _, col := range pt.ProjectedColumns.Items() {
		if pt.PKColumns != nil && pt.PKColumns.Contains(col) {
			continue
		}
		if !indexed.Contains(col) {
			return false
		}
	}
	return true
}

// isDuplicateCandidate 检查合并候选是否与现有候选重复
func isDuplicateCandidate(mergedCols []string, candidates []*candidateIndex, removed map[int]bool) bool {
	mergedKey := joinColsToString(mergedCols)
	for i, c := range candidates {
		if removed[i] {
			continue
		}
		if c.joinCols == mergedKey {
			return true
		}
	}
	return false
}

// estimateMergedCost 估算合并候选对每个覆盖 CNF 的最差成本
// 返回最差成本和对应的选择性
func estimateMergedCost(costCtx *cost.CostContext, mergedCols []string,
	conjuncts []*explain.Conjunct, tableNameL string,
	pt *explain.VirtualTable, tableInfo *db.TableInfo, config *OptimizationConfig) (float64, float64) {

	coveredCNFs := computeCandidateCNFCoverage(mergedCols, conjuncts, tableNameL)
	if len(coveredCNFs) < 2 {
		return 0, 0 // 合并候选至少要覆盖 2 个 CNF 才有意义
	}

	var maxCost float64
	var maxCostSel float64

	for _, cnfIdx := range coveredCNFs {
		if cnfIdx >= len(conjuncts) {
			continue
		}
		cc, _ := classifyColumnsFromConjunct(conjuncts[cnfIdx], pt, tableInfo, tableNameL, "", nil, config)
		if cc == nil {
			continue
		}
		cidx := buildCandidateIndexColumns(mergedCols, cc)
		if cidx == nil || len(cidx.Columns) == 0 {
			continue
		}
		sel := cost.FastEstimateSelectivityForCandidate(costCtx, cidx, tableInfo)
		c := cost.FastEstimateForCandidate(costCtx, cidx, conjuncts[cnfIdx], tableInfo, pt, sel)
		if c > maxCost {
			maxCost = c
			maxCostSel = sel
		}
	}

	return maxCost, maxCostSel
}

// toLowerSlice 将字符串切片转换为小写
func toLowerSlice(ss []string) []string {
	result := make([]string, len(ss))
	for i, s := range ss {
		result[i] = strings.ToLower(s)
	}
	return result
}

func joinColsToString(cols []string) string {
	return strings.Join(toLowerSlice(cols), ",")
}

// isPrefixOfL 检查 prefix 是否是 full 的前缀（都已小写）
func isPrefixOfL(prefix, full []string) bool {
	if len(prefix) > len(full) {
		return false
	}
	for i, p := range prefix {
		if p != full[i] {
			return false
		}
	}
	return true
}

// handleMissingIndexByNew 使用新算法（DB2/DTA 风格）处理缺失索引场景
// 1. 按每个 conjunct 生成候选索引（快速代价估算）
// 2. 去重、前缀剪枝、贪心集合覆盖
// 3. quickValidateCandidate 快速筛选有价值的候选
// 4. 对通过校验的候选构建建议；完整收益由 WhatIf 统一评估
func handleMissingIndexByNew(ctx *AdvisorContext, pt *explain.VirtualTable,
	tableInfo *db.TableInfo, uncoveredCNFs []*explain.Conjunct, existingIndexes []*db.VirtualIndex) []*Issue {

	if len(uncoveredCNFs) == 0 {
		return nil
	}
	tableNameO := pt.GetRealNameO()
	lang := ctx.Language

	// 使用新算法生成候选索引
	candidates, warnings := candidateIndexesForConjuncts(ctx, pt, tableInfo, uncoveredCNFs, existingIndexes)
	if len(candidates) == 0 {
		return []*Issue{buildMissingIndexBlockedIssue(ctx, pt, tableNameO, uncoveredCNFs, lang,
			blockedReasonsWithWarnings(warnings, ctx.Localize(OptMissingIndexBlockedReasonNoCandidate, nil)))}
	}

	// Phase 1: 快速筛选
	var passed []*candidateIndex
	for _, c := range candidates {
		if quickValidateCandidate(ctx, c, uncoveredCNFs, existingIndexes, pt, tableInfo) {
			passed = append(passed, c)
		}
	}
	if len(passed) == 0 {
		return []*Issue{buildMissingIndexBlockedIssue(ctx, pt, tableNameO, uncoveredCNFs, lang,
			blockedReasonsWithWarnings(warnings, ctx.Localize(OptMissingIndexBlockedReasonQuickRejected, nil)))}
	}

	// Keep one diagnostic for a single conjunct; physical compatibility is
	// decided separately by global search, not by issue membership.
	if len(uncoveredCNFs) == 1 {
		issueType := IssueFullTableScan
		severity := analysis.SeverityError
		if pt.TableAccess != nil && !pt.TableAccess.AccessIsAll() {
			issueType = IssueOptIndexScan
			severity = analysis.SeverityWarning
		}
		issue := buildMissingIndexIssue(tableNameO, []int{0}, lang, ctx.Catalog, issueType, severity)
		for _, candidate := range passed {
			if suggestion := buildIndexSuggestion(ctx, tableNameO, candidate, issue, tableInfo); suggestion != nil {
				issue.Suggestions = append(issue.Suggestions, suggestion)
			}
		}
		if len(issue.Suggestions) > 0 {
			return []*Issue{issue}
		}
		return []*Issue{buildMissingIndexBlockedIssue(ctx, pt, tableNameO, uncoveredCNFs, lang,
			blockedReasonsWithWarnings(warnings, ctx.Localize(OptMissingIndexBlockedReasonNoSuggestion, nil)))}
	}

	var issues []*Issue

	for _, c := range passed {
		issueType := IssueFullTableScan
		severity := analysis.SeverityError
		if pt.TableAccess != nil && !pt.TableAccess.AccessIsAll() {
			issueType = IssueOptIndexScan
			severity = analysis.SeverityWarning
		}

		issue := buildMissingIndexIssue(tableNameO, c.sourceCNFIdxs, lang, ctx.Catalog, issueType, severity)
		sug := buildIndexSuggestion(ctx, tableNameO, c, issue, tableInfo)
		if sug == nil {
			continue
		}
		issue.Suggestions = append(issue.Suggestions, sug)
		// Each passed candidate covers a different conjunct and must be eligible
		// for combination. Record its column identity so deduplicateIssues does
		// not fold these issues into one mutually exclusive suggestion group.
		stampCombinableIndexIssue(issue, sug.IndexColumns)
		issues = append(issues, issue)
	}

	if len(issues) == 0 {
		return []*Issue{buildMissingIndexBlockedIssue(ctx, pt, tableNameO, uncoveredCNFs, lang,
			blockedReasonsWithWarnings(warnings, ctx.Localize(OptMissingIndexBlockedReasonNoSuggestion, nil)))}
	}
	return issues
}

// stampCombinableIndexIssue keeps one physical index candidate distinct from
// other candidates that the whole-query search is allowed to apply together.
// This only fills an empty diagnostic identity. Column order is retained in
// ExprSQL because MergeKey
// sorts Columns, and different orders of the same set can still be different
// indexes (for example (a,id,b) and (b,id,a) for two OR branches).
func stampCombinableIndexIssue(issue *Issue, columns []string) {
	if issue == nil || len(columns) == 0 || len(issue.Columns) > 0 {
		return
	}
	issue.Columns = append([]string(nil), columns...)
	if strings.TrimSpace(issue.ExprSQL) == "" {
		issue.ExprSQL = strings.Join(columns, ",")
	}
}

// buildMissingIndexIssue 构建缺失索引 Issue
func buildMissingIndexIssue(tableNameO string, coversCNFs []int, lang string, catalog *sqli18n.Catalog, issueType IssueType, severity analysis.Severity) *Issue {
	messageArgs := map[string]interface{}{"Table": tableNameO}
	detailArgs := map[string]interface{}{"Count": len(coversCNFs)}
	return &Issue{
		ID:         nextIssueID("OPT"),
		Source:     SourceExplain,
		Category:   IssueCategoryIndex,
		Type:       issueType,
		Severity:   severity,
		Clause:     "WHERE",
		Table:      tableNameO,
		Message:    sqli18n.LocalizeWithCatalog(catalog, lang, OptMissingIndexMessage, messageArgs),
		Detail:     sqli18n.LocalizeWithCatalog(catalog, lang, OptMissingIndexDetail, detailArgs),
		MessageRef: NewMessageRef(OptMissingIndexMessage, messageArgs),
		DetailRef:  NewMessageRef(OptMissingIndexDetail, detailArgs),
	}
}

func buildMissingIndexBlockedIssue(ctx *AdvisorContext, pt *explain.VirtualTable,
	tableNameO string, uncoveredCNFs []*explain.Conjunct, lang string, reasons []string) *Issue {
	reasonText := strings.Join(reasons, "; ")
	if strings.TrimSpace(reasonText) == "" {
		reasonText = ctx.Localize(OptMissingIndexBlockedReasonNoCandidate, nil)
	}
	tableNameL := ""
	issueType := IssueMissingIndexBlocked
	severity := analysis.SeverityError
	if pt != nil {
		tableNameL = pt.GetRealNameL()
		if pt.TableAccess != nil && pt.TableAccess.AccessIsAll() &&
			fullScanEvidenceRows(ctx, pt) >= criticalFullScanRows(ctx) {
			severity = analysis.SeverityCritical
		}
	}
	missingCols := collectUncoveredColumns(uncoveredCNFs, tableNameL)
	colsText := strings.Join(missingCols, ", ")
	if strings.TrimSpace(colsText) == "" {
		colsText = "-"
	}
	messageArgs := map[string]any{"Table": tableNameO}
	detailArgs := map[string]any{
		"Count":   len(uncoveredCNFs),
		"Columns": colsText,
		"Reasons": reasonText,
	}
	message, messageRef := localized(ctx.AnalyzeContext, OptMissingIndexBlockedMessage, messageArgs)
	detail, detailRef := localized(ctx.AnalyzeContext, OptMissingIndexBlockedDetail, detailArgs)
	return &Issue{
		ID:         nextIssueID("OPT"),
		Source:     SourceExplain,
		Category:   IssueCategoryIndex,
		Type:       issueType,
		Severity:   severity,
		Clause:     "WHERE",
		Table:      tableNameO,
		Columns:    missingCols,
		ExprSQL:    colsText,
		AccessType: accessTypeOf(pt),
		Rows:       rowsOf(pt),
		Filtered:   filteredOf(pt),
		Message:    message,
		MessageRef: messageRef,
		Detail:     detail,
		DetailRef:  detailRef,
	}
}

func fullScanEvidenceRows(ctx *AdvisorContext, pt *explain.VirtualTable) int64 {
	if pt == nil {
		return 0
	}
	rows := int64(0)
	if pt.TableAccess != nil {
		rows = pt.TableAccess.RowsExaminedPerScan
	}
	if ctx != nil && ctx.AnalyzeContext != nil {
		if tableInfo := ctx.TableInfoOf(pt); tableInfo != nil && tableInfo.GetTableRows() > rows {
			rows = tableInfo.GetTableRows()
		}
	}
	return rows
}

func criticalFullScanRows(ctx *AdvisorContext) int64 {
	if ctx != nil && ctx.AnalyzeContext != nil {
		policy := resolvedDiagnosticPolicy(ctx.AnalyzeContext.DiagnosticPolicy)
		if policy.Thresholds.LargeTableRows > policy.Thresholds.LargeScanRows {
			return policy.Thresholds.LargeTableRows
		}
		return policy.Thresholds.LargeScanRows
	}
	policy := analysis.DefaultDiagnosticPolicy()
	if policy.Thresholds.LargeTableRows > policy.Thresholds.LargeScanRows {
		return policy.Thresholds.LargeTableRows
	}
	return policy.Thresholds.LargeScanRows
}

func accessTypeOf(pt *explain.VirtualTable) string {
	if pt == nil || pt.TableAccess == nil {
		return ""
	}
	return pt.TableAccess.AccessType
}

func rowsOf(pt *explain.VirtualTable) int64 {
	if pt == nil || pt.TableAccess == nil {
		return 0
	}
	return pt.TableAccess.RowsExaminedPerScan
}

func filteredOf(pt *explain.VirtualTable) float64 {
	if pt == nil || pt.TableAccess == nil {
		return 0
	}
	return pt.TableAccess.Filtered
}

func blockedReasonsWithWarnings(warnings []*Issue, fallback string) []string {
	seen := make(map[string]bool, len(warnings)+1)
	reasons := make([]string, 0, len(warnings)+1)
	appendReason := func(text string) {
		text = strings.TrimSpace(text)
		if text == "" || seen[text] {
			return
		}
		seen[text] = true
		reasons = append(reasons, text)
	}

	for _, warning := range warnings {
		if warning == nil {
			continue
		}
		appendReason(warning.Message)
	}
	appendReason(fallback)
	return reasons
}

func collectUncoveredColumns(conjuncts []*explain.Conjunct, tableNameL string) []string {
	seen := make(map[string]bool)
	cols := make([]string, 0)
	for _, conj := range conjuncts {
		if conj == nil || conj.OpConditions == nil {
			continue
		}
		for _, op := range conj.OpConditions.Data() {
			if op == nil {
				continue
			}
			colL := strings.TrimSpace(op.ColumnL)
			if colL == "" {
				continue
			}
			if op.RealTableL != "" && tableNameL != "" && !strings.EqualFold(op.RealTableL, tableNameL) {
				continue
			}
			colL = strings.ToLower(colL)
			if seen[colL] {
				continue
			}
			seen[colL] = true
			cols = append(cols, colL)
		}
	}
	return cols
}
