package db

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
)

// VirtualIndex represents a hypothetical index that doesn't exist yet
type VirtualIndex struct {
	TableO       string
	TableL       string
	Name         string
	ColumnsL     []string // lower column name
	ColumnsO     []string
	columnSet    *collections.Set[string]
	catalogParts []*IndexColMeta // immutable, in declared key order
	IsUnique     bool
	IsPrimary    bool
	Statistics   *IndexStats
	Exist        bool
}

func (vi *VirtualIndex) ContainsColumn(columnL string) bool {
	return vi.columnSet.Exists(columnL)
}

func NewVirtualIndex(table, name string, columnO []string, stats *IndexStats) *VirtualIndex {
	columnL := make([]string, len(columnO))
	for i, col := range columnO {
		columnL[i] = strings.ToLower(col)
	}
	tableL := strings.ToLower(table)
	columnSet := collections.NewSetFromSlice(columnL)
	return &VirtualIndex{
		TableO:     table,
		TableL:     tableL,
		Name:       name,
		ColumnsL:   columnL,
		ColumnsO:   columnO,
		columnSet:  columnSet,
		IsUnique:   stats.IsUnique,
		IsPrimary:  stats.IsPrimary,
		Statistics: stats,
	}
}

func (index *VirtualIndex) GetStatistics() *IndexStats {
	if index.Statistics == nil {
		return nil
	}
	return index.Statistics
}

// CreateVirtualIndex creates a virtual index based on column statistics and sampled data
func CreateVirtualIndex(tableName string, columns []string, tableStats *TableStats, isUnique bool) (*VirtualIndex, error) {
	return createVirtualIndex(tableName, columns, tableStats, isUnique, nil, nil)
}

func createVirtualIndex(tableName string, columns []string, tableStats *TableStats, isUnique bool, sampled *IndexStats, existingNames map[string]bool) (*VirtualIndex, error) {
	if len(columns) == 0 {
		return nil, fmt.Errorf("virtual index must have at least one column")
	}

	// Generate index name from table and columns, avoiding collisions with existing
	// catalog indexes (such as prefix, DESC, or non-BTREE indexes) on the same table.
	baseName := fmt.Sprintf("idx_%s_%s", tableName, strings.Join(columns, "_"))
	indexName := uniqueVirtualIndexName(baseName, mergeExistingIndexNames(existingNames, tableStats))

	// Normalize column names to lowercase for case-insensitive matching
	normalizedColumns := make([]string, len(columns))
	for i, col := range columns {
		normalizedColumns[i] = strings.ToLower(col)
	}

	var indexStats IndexStats

	// Prefer sample-based calculation for composite indexes
	// This is the MySQL-accurate approach: extract prefix combinations and deduplicate
	if sampled != nil && tableStats != nil && len(tableStats.PageSamples) > 0 {
		indexStats = *sampled
		indexStats.PrefixCardinalities = slices.Clone(sampled.PrefixCardinalities)
	} else if tableStats != nil && len(tableStats.PageSamples) > 0 {
		indexStats = calculateIndexStatisticsFromSamples(columns, tableStats, tableStats.TotalRows)
	} else if tableStats != nil {
		// Fallback to column-based estimation if no sample data available
		indexStats = calculateIndexStatistics(indexName, columns, tableStats, isUnique, len(columns))
	}
	if tableStats != nil {
		indexStats.reuseKnownPrefixes(normalizedColumns, tableStats)
	}
	columnSet := collections.NewSetFromSlice(normalizedColumns)

	return &VirtualIndex{
		TableO:     tableName,
		TableL:     strings.ToLower(tableName),
		Name:       indexName,
		ColumnsO:   columns,
		ColumnsL:   normalizedColumns,
		columnSet:  columnSet,
		IsUnique:   isUnique,
		IsPrimary:  false,
		Statistics: &indexStats,
	}, nil
}

func mergeExistingIndexNames(existingNames map[string]bool, tableStats *TableStats) map[string]bool {
	if len(existingNames) == 0 && (tableStats == nil || len(tableStats.Indexes) == 0) {
		return nil
	}
	used := make(map[string]bool, len(existingNames))
	for name := range existingNames {
		if name != "" {
			used[strings.ToLower(name)] = true
		}
	}
	if tableStats != nil {
		for _, idx := range tableStats.Indexes {
			if idx != nil && idx.Name != "" {
				used[strings.ToLower(idx.Name)] = true
			}
		}
	}
	return used
}

// uniqueVirtualIndexName returns baseName unchanged unless an existing index on
// the same table already uses that name case-insensitively, in which case it
// returns the first unused deterministic suffixed name (<base>_2, <base>_3, ...).
func uniqueVirtualIndexName(baseName string, usedNames map[string]bool) string {
	if len(usedNames) == 0 || !usedNames[strings.ToLower(baseName)] {
		return baseName
	}
	for suffix := 2; ; suffix++ {
		candidate := fmt.Sprintf("%s_%d", baseName, suffix)
		if !usedNames[strings.ToLower(candidate)] {
			return candidate
		}
	}
}

// reuseKnownPrefixes preserves captured joint statistics after the sample cache
// expires and fills prefixes absent from a partial sample with catalog evidence.
func (stats *IndexStats) reuseKnownPrefixes(columns []string, table *TableStats) {
	measured := 0
	if len(table.PageSamples) > 0 {
		measured = len(stats.PrefixCardinalities)
		if measured == len(columns) {
			return
		}
	}
	var known []int64
	for _, idx := range table.Indexes {
		if idx == nil {
			continue
		}
		n := min(len(columns), len(idx.Columns), len(idx.PrefixCardinalities))
		for i := 0; i < n; i++ {
			if idx.Columns[i] == nil || !idx.Columns[i].fullWidth || !strings.EqualFold(idx.Columns[i].Name, columns[i]) {
				break
			}
			card := idx.PrefixCardinalities[i]
			if i < measured || card <= 0 || card > table.TotalRows {
				continue
			}
			// Conflicting estimates from different indexes do not establish a shared value.
			if known == nil {
				known = make([]int64, len(columns))
			}
			if known[i] == 0 {
				known[i] = card
			} else if known[i] != card {
				known[i] = -1
			}
		}
	}
	for i, card := range known {
		if card > 0 {
			stats.setPrefixCardinality(i, card)
		}
	}
	if len(stats.PrefixCardinalities) == len(columns) {
		setIndexCardinality(stats, stats.PrefixCardinalities[len(columns)-1], table.TotalRows)
	}
}

// reuseSameMultisetCatalogGeometry aligns a hypothetical secondary B-tree
// index's physical leaf-page geometry with an existing full-width catalog
// secondary B-tree index on the exact same column multiset and uniqueness.
// Permuting full-width key parts stores the same explicit columns and implicit
// primary-key suffix per leaf record, so comparing observed catalog pages
// against an idealized compact sample formula would invent a phantom I/O gain.
func (ti *TableInfo) reuseSameMultisetCatalogGeometry(index *VirtualIndex) {
	if ti == nil || index == nil || index.Statistics == nil || index.IsPrimary || len(index.ColumnsL) == 0 {
		return
	}
	wantCols := slices.Clone(index.ColumnsL)
	sort.Strings(wantCols)
	var matched *IndexStats
	for _, existing := range ti.Indexes {
		if existing == nil || existing.Meta == nil || existing.Stats == nil || existing.Stats.LeafPages <= 0 {
			continue
		}
		vi := tableIndexInfo2VirtualIndex(existing)
		if vi == nil || vi.IsPrimary || vi.IsUnique != index.IsUnique || len(vi.ColumnsL) != len(wantCols) {
			continue
		}
		compatible := true
		for i := range vi.ColumnsL {
			if vi.ColumnsL[i] == "" || vi.PartOrder(i).Unordered || !ti.IndexPartCoversValue(vi, i) {
				compatible = false
				break
			}
		}
		if !compatible {
			continue
		}
		existingCols := slices.Clone(vi.ColumnsL)
		sort.Strings(existingCols)
		if !slices.Equal(existingCols, wantCols) {
			continue
		}
		if matched == nil || catalogIndexGeometryGreater(existing.Stats, matched) {
			matched = existing.Stats
		}
	}
	if matched == nil {
		return
	}
	index.Statistics.LeafPages = matched.LeafPages
	if matched.IndexPages > 0 {
		index.Statistics.IndexPages = matched.IndexPages
	} else {
		nonLeafPages := int64(math.Ceil(float64(index.Statistics.LeafPages) / 100.0))
		index.Statistics.IndexPages = index.Statistics.LeafPages + nonLeafPages
	}
	if matched.TreeHeight > 0 {
		index.Statistics.TreeHeight = matched.TreeHeight
	} else if index.Statistics.IndexPages > 0 {
		height := int(math.Ceil(math.Log(float64(index.Statistics.IndexPages)) / math.Log(150.0)))
		if height < 1 {
			height = 1
		}
		index.Statistics.TreeHeight = height
	} else {
		index.Statistics.TreeHeight = 1
	}
}

func catalogIndexGeometryGreater(a, b *IndexStats) bool {
	if a.LeafPages != b.LeafPages {
		return a.LeafPages > b.LeafPages
	}
	if a.IndexPages != b.IndexPages {
		return a.IndexPages > b.IndexPages
	}
	return a.TreeHeight > b.TreeHeight
}

func nonNullKey(meta *TableMeta, columns []string) bool {
	for _, name := range columns {
		col := meta.GetColumn(strings.ToLower(name))
		if col == nil || col.IsNullable {
			return false
		}
	}
	return len(columns) > 0
}

func (stats *IndexStats) setPrefixCardinality(i int, card int64) {
	if len(stats.PrefixCardinalities) <= i {
		stats.PrefixCardinalities = append(stats.PrefixCardinalities, make([]int64, i+1-len(stats.PrefixCardinalities))...)
	}
	stats.PrefixCardinalities[i] = card
}

func setUniqueIndexCardinality(stats *IndexStats, width int, rows int64) {
	if rows <= 0 || width == 0 {
		return
	}
	stats.setPrefixCardinality(width-1, rows)
	setIndexCardinality(stats, rows, rows)
}

func setIndexCardinality(stats *IndexStats, card, rows int64) {
	if card > 0 && rows > 0 {
		stats.Cardinality = card
		stats.AvgRowsPerKey = float64(rows) / float64(card)
		stats.Selectivity = float64(card) / float64(rows)
	}
}

// calculateIndexStatistics prices a catalog key or a key with marginal column
// statistics only. Raw samples provide joint prefix populations when available.
func calculateIndexStatistics(indexName string, columns []string, tableStats *TableStats, isUnique bool, fullWidthPrefix int) IndexStats {

	indexStats := IndexStats{
		Name:      indexName,
		IsUnique:  isUnique,
		IsPrimary: false,
	}

	// Keep the column identity at each key position even if its statistics are missing.
	for i, colName := range columns {
		indexStats.Columns = append(indexStats.Columns, &IndexColumn{Name: colName, NameL: strings.ToLower(colName), Position: i + 1})
		if col := tableStats.GetColumnStats(colName); col != nil {
			indexStats.columnStats = append(indexStats.columnStats, col)
		}
	}

	totalRows := tableStats.TotalRows
	if totalRows <= 0 {
		return indexStats
	}
	if len(tableStats.PageSamples) > 0 {
		indexStats.PrefixCardinalities = sampledIndexPrefixes(columns[:fullWidthPrefix], tableStats)
	} else {
		// With marginal statistics only, stop when a key part lacks a population estimate.
		for _, colName := range columns[:fullWidthPrefix] {
			col := tableStats.GetColumnStats(colName)
			if col == nil || col.DistinctCount <= 0 {
				break
			}
			card := min(col.DistinctCount, totalRows)
			if n := len(indexStats.PrefixCardinalities); n > 0 {
				prev := indexStats.PrefixCardinalities[n-1]
				distinctPerPrefix := math.Min(float64(card), float64(totalRows)/float64(prev))
				card = max(prev, int64(float64(prev)*distinctPerPrefix*0.75))
			}
			indexStats.PrefixCardinalities = append(indexStats.PrefixCardinalities, card)
		}
	}
	if len(indexStats.PrefixCardinalities) == len(columns) && len(columns) > 0 {
		indexStats.Cardinality = indexStats.PrefixCardinalities[len(columns)-1]
	}
	if len(indexStats.columnStats) == 0 && len(tableStats.PageSamples) == 0 {
		return indexStats
	}

	setIndexCardinality(&indexStats, indexStats.Cardinality, totalRows)

	if fullWidthPrefix == len(columns) {
		indexStats.ClusterFactor, indexStats.ClusterFactorValid = estimateIndexClusterFactor(columns, tableStats.PageSamples)
	}
	if strings.EqualFold(indexName, "PRIMARY") {
		indexStats.IsPrimary = true
		indexStats.ClusterFactor = 0
		indexStats.ClusterFactorValid = true
	}

	// TreeHeight = ceil(log(IndexPages) / log(avgFanout))
	// Assume an average B+Tree fan-out of ~100 for non-leaf (internal) pages.
	//
	// Rationale:
	//   fanout ≈ (page_size * fill_factor) / internal_entry_size
	//
	// For a typical InnoDB-like layout:
	//   page_size            ≈ 16 KB
	//   internal_entry_size  ≈ key_bytes (20~40) + child_ptr (4~8) + overhead (~8)
	//                        ≈ 40~60 bytes
	//   fill_factor          ≈ 0.6 (pages are not kept fully packed to reduce splits)
	//   InnoDB 设计时的理论填充率，预留 1/16 空间用于增长
	//   0.6 是一个保守的工程估算值
	//
	// So the theoretical fan-out is:
	//   fanout ≈ (16384 * 0.6) / 60 ≈ 160
	//
	// In the cost model we intentionally use a lower, conservative value (~100)
	// to account for larger keys (composite / varchar indexes), fragmentation,
	// and to avoid optimistic underestimation of index height and I/O cost.
	// The constant 100 is used as a conservative estimate of how many leaf pages
	//	an internal B+Tree page can reference.
	avgNonLeafFanout := 100.0

	// Estimate index pages using calculated entries per page based on index column sizes
	avgEntriesPerPage := estimateIndexEntriesPerPageFromColumnStats(indexStats.columnStats)
	indexStats.LeafPages = int64(math.Ceil(float64(totalRows) / avgEntriesPerPage))
	nonLeafPages := int64(math.Ceil(float64(indexStats.LeafPages) / avgNonLeafFanout))
	indexStats.IndexPages = indexStats.LeafPages + nonLeafPages

	// Estimate tree height
	// avgFanout models the average branching factor of internal nodes when
	// 	estimating tree height.
	// 150 is a typical average branching factor for
	//  internal B+Tree nodes, reflecting that internal pages are more compact and can
	//  point to more child pages than leaf pages.
	avgFanout := 150.0
	if indexStats.IndexPages > 0 {
		// height = ⌈log_fanout(IndexPages)⌉
		// log_fanout(IndexPages) = ln(IndexPages) / ln(fanout)
		indexStats.TreeHeight = int(math.Ceil(math.Log(float64(indexStats.IndexPages)) / math.Log(avgFanout)))
		if indexStats.TreeHeight < 1 {
			indexStats.TreeHeight = 1
		}
	} else {
		indexStats.TreeHeight = 1
	}

	return indexStats
}

// calculateIndexStatisticsFromSamples prices the hypothetical key using its sampled width and locality.
func calculateIndexStatisticsFromSamples(columns []string, tableStats *TableStats,
	totalRows int64) IndexStats {
	indexStats := IndexStats{}

	pageSamples := tableStats.PageSamples
	if len(columns) == 0 || totalRows <= 0 || len(pageSamples) == 0 {
		return indexStats
	}

	indexStats.PrefixCardinalities = sampledIndexPrefixes(columns, tableStats)
	if len(indexStats.PrefixCardinalities) == len(columns) {
		indexStats.Cardinality = indexStats.PrefixCardinalities[len(columns)-1]
	}

	setIndexCardinality(&indexStats, indexStats.Cardinality, totalRows)

	indexStats.ClusterFactor, indexStats.ClusterFactorValid = estimateIndexClusterFactor(columns, pageSamples)

	// Estimate index pages using calculated entries per page based on index column sizes
	avgEntriesPerPage := estimateIndexEntriesPerPage(columns, pageSamples)
	indexStats.LeafPages = int64(math.Ceil(float64(totalRows) / avgEntriesPerPage))
	nonLeafPages := int64(math.Ceil(float64(indexStats.LeafPages) / 100.0))
	indexStats.IndexPages = indexStats.LeafPages + nonLeafPages

	// Estimate tree height
	avgFanout := 150.0
	if indexStats.IndexPages > 0 {
		indexStats.TreeHeight = int(math.Ceil(math.Log(float64(indexStats.IndexPages)) / math.Log(avgFanout)))
		if indexStats.TreeHeight < 1 {
			indexStats.TreeHeight = 1
		}
	} else {
		indexStats.TreeHeight = 1
	}

	return indexStats
}

// sampledIndexPrefixes uses complete tuples from the same sample for both catalog and
// hypothetical indexes. A missing projected column supplies no evidence for that prefix.
func sampledIndexPrefixes(columns []string, stats *TableStats) []int64 {
	if stats == nil || stats.TotalRows <= 0 || len(columns) == 0 || len(stats.PageSamples) == 0 {
		return nil
	}
	// Public what-if callers may supply standalone column slices.
	columnStats := make(map[string]*ColumnStats, len(stats.Columns))
	for _, col := range stats.Columns {
		if col != nil {
			columnStats[strings.ToLower(col.Name)] = col
		}
	}
	var prefixes []int64
	var key []byte
	for i, col := range columns {
		hist := stats.Histograms[strings.ToLower(col)]
		column := columnStats[strings.ToLower(col)]
		if i == 0 {
			var card int64
			if hist != nil && hist.HistogramType == "singleton" && hist.SamplingRate == 1 && len(hist.Buckets) > 0 {
				// Only full-population singleton buckets enumerate the whole domain.
				card = int64(len(hist.Buckets))
			} else if column != nil {
				card = column.DistinctCount
			}
			if column != nil && column.NullCount > 0 && card < stats.TotalRows {
				card++
			}
			if card > 0 {
				prefixes = append(prefixes, min(card, stats.TotalRows))
				continue
			}
		}
		// Keep the encoded bytes only on the first occurrence of a key.
		frequencies := make(map[string]*int)
		var sampledRows, singletons, doubletons int64
		for _, page := range stats.PageSamples {
			if page == nil {
				continue
			}
			for _, row := range page.Rows {
				key = key[:0]
				for _, name := range columns[:i+1] {
					v, ok := sampledColumnValue(row, name)
					if !ok {
						key = key[:0]
						break
					}
					key = appendSampleKeyPart(key, v)
				}
				if len(key) == 0 {
					continue
				}
				count := frequencies[string(key)]
				if count == nil {
					count = new(int)
					frequencies[string(key)] = count
				}
				*count++
				sampledRows++
				switch *count {
				case 1:
					singletons++
				case 2:
					singletons--
					doubletons++
				case 3:
					doubletons--
				}
			}
		}
		observed := int64(len(frequencies))
		if observed == 0 {
			break
		}
		// Preserve the sampled estimator's saturation bound. Include observed NULL
		// groups, and cap products before multiplying to avoid wide-key overflow.
		maxKeys := int64(1)
		for _, name := range columns[:i+1] {
			cs := columnStats[strings.ToLower(name)]
			if cs == nil || cs.DistinctCount <= 0 {
				maxKeys = stats.TotalRows
				break
			}
			card := min(cs.DistinctCount, stats.TotalRows)
			if cs.NullCount > 0 && card < stats.TotalRows {
				card++
			}
			if maxKeys > stats.TotalRows/card {
				maxKeys = stats.TotalRows
				break
			}
			maxKeys *= card
		}
		maxKeys = max(observed, maxKeys)
		card := observed
		if i == 0 || (int64(len(stats.PageSamples)) < stats.TotalPages && float64(observed) < 0.8*float64(maxKeys)) {
			card = min(estimateDistinctFromCounts(observed, sampledRows, singletons, doubletons, stats.TotalRows), maxKeys)
		}
		card = min(card, stats.TotalRows)
		if n := len(prefixes); n > 0 && card < prefixes[n-1] {
			card = prefixes[n-1]
		}
		prefixes = append(prefixes, card)
	}
	return prefixes
}

// appendSampleKeyPart length-frames each component and reserves a separate tag for NULL.
func appendSampleKeyPart(key []byte, v any) []byte {
	if v == nil {
		return append(key, 0)
	}
	start := len(key)
	key = binary.LittleEndian.AppendUint64(append(key, 1), 0)
	switch value := v.(type) {
	case string:
		key = append(key, value...)
	case []byte:
		key = append(key, value...)
	case int64:
		key = strconv.AppendInt(key, value, 10)
	case int:
		key = strconv.AppendInt(key, int64(value), 10)
	default:
		key = fmt.Append(key, value)
	}
	binary.LittleEndian.PutUint64(key[start+1:], uint64(len(key)-start-9))
	return key
}

type sampledIndexLocation struct {
	key  string
	page int
}

// estimateIndexClusterFactor estimates the correlation between index-key order
// and physical page order. It deliberately uses only pages carrying physical
// or calibrated physical-layout page identities (ignoring logical SQL sampling
// windows and unknown-provenance samples); when fewer than two distinct
// physical pages are proven, the cluster factor is unknown and callers fall
// back to their default lookup model.
func estimateIndexClusterFactor(columns []string, pages []*PageSample) (float64, bool) {
	if len(columns) == 0 || len(pages) == 0 {
		return 0, false
	}
	hasExplicitPageNumber := false
	for _, page := range pages {
		if page != nil && page.PageSource.HasPhysicalPageOrder() && page.PageNumber != 0 {
			hasExplicitPageNumber = true
			break
		}
	}
	locations := make([]sampledIndexLocation, 0)
	distinctPages := make(map[int]struct{})
	seenOnPage := make(map[string]struct{})
	var key []byte
	completeRows := 0
	for pagePosition, page := range pages {
		if page == nil || !page.PageSource.HasPhysicalPageOrder() {
			continue
		}
		pageNumber := page.PageNumber
		if !hasExplicitPageNumber {
			pageNumber = pagePosition + 1
		}
		clear(seenOnPage)
		for _, row := range page.Rows {
			key = key[:0]
			complete := true
			for i, column := range columns {
				value, ok := sampledColumnValue(row, column)
				if !ok {
					complete = false
					break
				}
				if i != 0 {
					key = append(key, 0)
				}
				key = appendSortableSampleValue(key, value)
			}
			if !complete {
				continue
			}
			// Equal key-page pairs are adjacent after sorting. Keep their row
			// count for normalization, but store only one copy per sampled page.
			completeRows++
			if _, seen := seenOnPage[string(key)]; !seen {
				encoded := string(key)
				seenOnPage[encoded] = struct{}{}
				locations = append(locations, sampledIndexLocation{key: encoded, page: pageNumber})
			}
		}
		if len(seenOnPage) > 0 {
			distinctPages[pageNumber] = struct{}{}
		}
	}
	if completeRows < 3 || len(distinctPages) < 2 {
		return 0, false
	}
	sort.SliceStable(locations, func(i, j int) bool {
		if locations[i].key == locations[j].key {
			return locations[i].page < locations[j].page
		}
		return locations[i].key < locations[j].key
	})
	transitions := 0
	for i := 1; i < len(locations); i++ {
		if locations[i].page != locations[i-1].page {
			transitions++
		}
	}
	ideal := len(distinctPages) - 1
	worst := completeRows - 1
	if worst <= ideal {
		return 0, true
	}
	factor := float64(transitions-ideal) / float64(worst-ideal)
	return math.Max(0, math.Min(factor, 1)), true
}

func appendSortableSampleValue(key []byte, value any) []byte {
	var text string
	switch raw := value.(type) {
	case string:
		text = raw
	case []byte:
		text = string(raw)
	default:
		text = fmt.Sprint(value)
	}
	trimmed := strings.TrimSpace(text)
	// A float can only start with a digit, sign, decimal point, Inf, or NaN.
	// Skip building a strconv error for ordinary text keys.
	if trimmed != "" && strings.IndexByte("0123456789+-.iInN", trimmed[0]) >= 0 {
		if number, err := strconv.ParseFloat(trimmed, 64); err == nil {
			bits := math.Float64bits(number)
			if bits&(uint64(1)<<63) != 0 {
				bits = ^bits
			} else {
				bits ^= uint64(1) << 63
			}
			var encoded [8]byte
			binary.BigEndian.PutUint64(encoded[:], bits)
			return hex.AppendEncode(append(key, "n:"...), encoded[:])
		}
	}
	return append(append(key, "s:"...), text...)
}

// estimateIndexEntriesPerPageFromColumnStats calculates entries per page using column statistics
// Used when sample data is not available
func estimateIndexEntriesPerPageFromColumnStats(columnStats []*ColumnStats) float64 {
	if len(columnStats) == 0 {
		return 300.0 // Fallback default
	}

	// Calculate total average key length from column stats
	var avgKeyLength float64
	for _, colStat := range columnStats {
		if colStat.AvgLength > 0 {
			avgKeyLength += colStat.AvgLength
		} else {
			// Estimate based on data type if AvgLength not available
			avgKeyLength += estimateColumnSizeByType(colStat.DataType)
		}
	}

	// InnoDB index entry size
	indexEntrySize := avgKeyLength + 6 + 5 // key + PK pointer + overhead
	if indexEntrySize < 10 {
		indexEntrySize = 10
	}

	const pageSize = 16384
	const pageOverhead = 46
	// Default value of page's entries in InnoDB is 15/16
	const fillFactor = 0.9375

	usableSpace := float64(pageSize-pageOverhead) * fillFactor
	entriesPerPage := usableSpace / indexEntrySize

	if entriesPerPage < 10 {
		entriesPerPage = 10
	}
	if entriesPerPage > 1000 {
		entriesPerPage = 1000
	}

	return entriesPerPage
}

// estimateColumnSizeByType estimates column size based on MySQL data type
func estimateColumnSizeByType(dataType string) float64 {
	dataType = strings.ToUpper(dataType)

	switch {
	case strings.HasPrefix(dataType, "TINYINT"):
		return 1
	case strings.HasPrefix(dataType, "SMALLINT"):
		return 2
	case strings.HasPrefix(dataType, "MEDIUMINT"):
		return 3
	case strings.HasPrefix(dataType, "INT"), strings.HasPrefix(dataType, "INTEGER"):
		return 4
	case strings.HasPrefix(dataType, "BIGINT"):
		return 8
	case strings.HasPrefix(dataType, "FLOAT"):
		return 4
	case strings.HasPrefix(dataType, "DOUBLE"), strings.HasPrefix(dataType, "REAL"):
		return 8
	case strings.HasPrefix(dataType, "DECIMAL"), strings.HasPrefix(dataType, "NUMERIC"):
		return 8 // Varies, use average
	case strings.HasPrefix(dataType, "DATE"):
		return 3
	case strings.HasPrefix(dataType, "TIME"):
		return 3
	case strings.HasPrefix(dataType, "DATETIME"):
		return 8
	case strings.HasPrefix(dataType, "TIMESTAMP"):
		return 4
	case strings.HasPrefix(dataType, "YEAR"):
		return 1
	case strings.HasPrefix(dataType, "CHAR"), strings.HasPrefix(dataType, "VARCHAR"):
		return 20 // Average assumption for string columns
	case strings.HasPrefix(dataType, "BINARY"), strings.HasPrefix(dataType, "VARBINARY"):
		return 20
	case strings.HasPrefix(dataType, "ENUM"):
		return 2
	case strings.HasPrefix(dataType, "SET"):
		return 8
	default:
		return 20 // Default for unknown types
	}
}

// estimateIndexEntriesPerPage calculates the average number of index entries per page
// based on the index columns and sampled data
func estimateIndexEntriesPerPage(columns []string, pageSamples []*PageSample) float64 {
	if len(columns) == 0 || len(pageSamples) == 0 {
		return 300.0 // Fallback default
	}

	// Calculate average key length from sampled data
	var totalKeySize int64
	var rowCount int64

	for _, page := range pageSamples {
		if page == nil {
			continue
		}
		for _, row := range page.Rows {
			var entrySize int64
			allColsPresent := true

			for _, colName := range columns {
				val, exists := sampledColumnValue(row, colName)
				if !exists {
					allColsPresent = false
					break
				}
				entrySize += int64(estimateValueSize(val))
			}

			if allColsPresent {
				totalKeySize += entrySize
				rowCount++
			}
		}
	}

	if rowCount == 0 {
		return 300.0 // Fallback default
	}

	avgKeyLength := float64(totalKeySize) / float64(rowCount)

	// InnoDB index entry size:
	// - Key columns: avgKeyLength
	// - Primary key pointer: ~6 bytes (for secondary indexes)
	// - Record header overhead: ~5 bytes
	indexEntrySize := avgKeyLength + 6 + 5
	if indexEntrySize < 10 {
		indexEntrySize = 10 // Minimum entry size
	}

	// InnoDB page layout:
	// - Page size: 16KB (default)
	// - Page overhead: 38 bytes header + 8 bytes trailer = 46 bytes
	// - Fill factor: ~93.75% (15/16, InnoDB keeps 1/16 free)
	const pageSize = 16384
	const pageOverhead = 46
	const fillFactor = 0.9375

	usableSpace := float64(pageSize-pageOverhead) * fillFactor
	entriesPerPage := usableSpace / indexEntrySize

	// Ensure reasonable bounds
	if entriesPerPage < 10 {
		entriesPerPage = 10
	}
	if entriesPerPage > 1000 {
		entriesPerPage = 1000
	}

	return entriesPerPage
}

// estimateValueSize estimates the storage size of a value in bytes
// This is used to calculate index entry sizes
func estimateValueSize(val interface{}) int {
	if val == nil {
		return 0
	}

	switch v := val.(type) {
	case bool:
		return 1
	case int8, uint8:
		return 1
	case int16, uint16:
		return 2
	case int32, uint32, float32:
		return 4
	case int, int64, uint, uint64, float64:
		return 8
	case string:
		return len(v)
	case []byte:
		return len(v)
	default:
		// For unknown types, use string representation length
		return len(fmt.Sprintf("%v", val))
	}
}

// IndexPartCoversValue reports whether a lookup compares the whole column.
// Hypothetical keys are built from full columns. Old catalog entries can only
// prove this property for types MySQL does not allow to be prefix-indexed.
func (ti *TableInfo) IndexPartCoversValue(index *VirtualIndex, part int) bool {
	if ti == nil || index == nil || part < 0 || part >= len(index.ColumnsL) {
		return false
	}
	order := index.PartOrder(part)
	if order.WidthKnown {
		return order.FullWidth
	}
	return ti.GetColumn(index.ColumnsL[part]).IndexKeyAlwaysFullWidth()
}

// HasFullWidthPart reports whether index statistics record full-width coverage
// for this specific key part. Missing historical evidence returns false.
func (index *VirtualIndex) HasFullWidthPart(part int) bool {
	if index == nil || part < 0 || part >= len(index.ColumnsL) {
		return false
	}
	return statsPartFullWidth(index.Statistics, part, index.ColumnsL[part])
}

func statsPartFullWidth(s *IndexStats, part int, name string) bool {
	if strings.TrimSpace(name) == "" {
		return false
	}
	return s != nil && part < len(s.Columns) && s.Columns[part] != nil && s.Columns[part].fullWidth &&
		strings.EqualFold(s.Columns[part].Name, name)
}

// IndexPartOrder records physical key properties known from the catalog.
// An empty direction or an unknown width is possible for a historical snapshot.
type IndexPartOrder struct {
	FullWidth   bool
	WidthKnown  bool
	Expression  bool   // the catalog key part is a functional expression, not a plain column.
	Direction   string // ASC or DESC for a catalog key part.
	MethodKnown bool   // the catalog identifies the index access method.
	Unordered   bool   // the catalog identifies a non-BTREE access method.
}

// PartOrder returns the recorded ordering evidence for the given key position.
func (index *VirtualIndex) PartOrder(part int) IndexPartOrder {
	if index == nil || part < 0 || part >= len(index.ColumnsL) {
		return IndexPartOrder{}
	}
	if !index.Exist {
		return IndexPartOrder{WidthKnown: true, FullWidth: true, Direction: "ASC"}
	}
	var meta *IndexColMeta
	if part < len(index.catalogParts) {
		meta = index.catalogParts[part]
	}
	return meta.order(index.Statistics, part, index.ColumnsL[part])
}

// PartOrder returns the catalog key properties recorded on this column metadata.
func (meta *IndexColMeta) PartOrder() IndexPartOrder {
	if meta == nil {
		return IndexPartOrder{}
	}
	return meta.order(nil, 0, meta.ColumnName)
}

// IndexType returns the recorded INFORMATION_SCHEMA.STATISTICS.INDEX_TYPE value.
func (meta *IndexColMeta) IndexType() string {
	if meta == nil {
		return ""
	}
	return meta.indexType
}

func (meta *IndexColMeta) order(stats *IndexStats, part int, name string) IndexPartOrder {
	order := IndexPartOrder{}
	if meta != nil && meta.IsExpression() {
		order.Expression = true
		order.WidthKnown = true
		order.FullWidth = false
		order.MethodKnown = meta.indexType != ""
		order.Unordered = order.MethodKnown && !strings.EqualFold(meta.indexType, "BTREE")
		return order
	}
	if meta != nil && strings.TrimSpace(name) != "" && (strings.EqualFold(meta.ColumnName, name) || strings.EqualFold(meta.ColumnNameL, name)) {
		order.WidthKnown = meta.fullWidth || meta.prefixOnly
		order.FullWidth = meta.fullWidth
		order.MethodKnown = meta.indexType != ""
		order.Unordered = order.MethodKnown && !strings.EqualFold(meta.indexType, "BTREE")
		switch meta.keyDirection {
		case "A":
			order.Direction = "ASC"
		case "D":
			order.Direction = "DESC"
		}
	}
	if !order.WidthKnown && statsPartFullWidth(stats, part, name) {
		order.WidthKnown = true
		order.FullWidth = true
	}
	return order
}
