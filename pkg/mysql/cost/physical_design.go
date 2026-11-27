package cost

import (
	"fmt"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// DesignActionType describes a physical-design change evaluated by the
// what-if optimizer.
type DesignActionType string

const (
	DesignAddIndex    DesignActionType = "ADD_INDEX"
	DesignDropIndex   DesignActionType = "DROP_INDEX"
	DesignModifyIndex DesignActionType = "MODIFY_INDEX"
)

// PhysicalDesign is the set of indexes visible to a what-if optimization.
type PhysicalDesign struct {
	Tables map[relation.Key]*TablePhysicalDesign
}

// TablePhysicalDesign contains the baseline and hypothetical indexes for one
// physical table. RemovedIndexes is reserved for DROP/MODIFY evaluation.
type TablePhysicalDesign struct {
	ExistingIndexes []*db.VirtualIndex
	AddedIndexes    []*db.VirtualIndex
	RemovedIndexes  map[string]bool
}

// NewPhysicalDesign builds the current physical design from table metadata.
func NewPhysicalDesign(tableInfos map[relation.Key]*db.TableInfo) *PhysicalDesign {
	design := &PhysicalDesign{Tables: make(map[relation.Key]*TablePhysicalDesign, len(tableInfos))}
	for key, info := range tableInfos {
		if info == nil {
			continue
		}
		design.Tables[key] = &TablePhysicalDesign{
			ExistingIndexes: append([]*db.VirtualIndex(nil), info.GetVirtualIndexes()...),
			RemovedIndexes:  make(map[string]bool),
		}
	}
	return design
}

// Clone returns a copy whose per-table slices and removal maps can be changed
// independently from the original design.
func (d *PhysicalDesign) Clone() *PhysicalDesign {
	clone := &PhysicalDesign{Tables: make(map[relation.Key]*TablePhysicalDesign)}
	if d == nil {
		return clone
	}
	for key, td := range d.Tables {
		if td == nil {
			continue
		}
		removed := make(map[string]bool, len(td.RemovedIndexes))
		for name, value := range td.RemovedIndexes {
			removed[name] = value
		}
		clone.Tables[key] = &TablePhysicalDesign{
			ExistingIndexes: append([]*db.VirtualIndex(nil), td.ExistingIndexes...),
			AddedIndexes:    append([]*db.VirtualIndex(nil), td.AddedIndexes...),
			RemovedIndexes:  removed,
		}
	}
	return clone
}

// AvailableIndexes returns the normalized set of indexes visible to the
// optimizer. Baseline indexes retain their name identity for index hints;
// hypothetical indexes that duplicate an available full-width ascending B-tree
// column definition are removed, non-duplicate hypothetical indexes that collide
// on name with an existing non-equivalent index receive a deterministic private
// disambiguated name, and DROP actions are honored.
func (d *PhysicalDesign) AvailableIndexes(key relation.Key) []*db.VirtualIndex {
	resolvedKey, td := d.tableDesign(key)
	if td == nil {
		return nil
	}
	seenExisting := make(map[string]bool)
	seenNames := make(map[string]bool)
	seenStructures := make(map[string]bool)
	result := make([]*db.VirtualIndex, 0, len(td.ExistingIndexes)+len(td.AddedIndexes))
	for _, index := range td.ExistingIndexes {
		if index == nil || td.RemovedIndexes[strings.ToLower(index.Name)] {
			continue
		}
		fingerprint := indexFingerprint(resolvedKey, index)
		if seenExisting[fingerprint] {
			continue
		}
		seenExisting[fingerprint] = true
		seenNames[strings.ToLower(index.Name)] = true
		if len(td.AddedIndexes) > 0 && matchesHypotheticalKeyDefinition(index) {
			seenStructures[indexStructureFingerprint(resolvedKey, index)] = true
		}
		result = append(result, index)
	}
	for _, index := range td.AddedIndexes {
		if index == nil || td.RemovedIndexes[strings.ToLower(index.Name)] {
			continue
		}
		structure := indexStructureFingerprint(resolvedKey, index)
		if seenStructures[structure] {
			continue
		}
		seenStructures[structure] = true
		candidate := index
		if seenNames[strings.ToLower(candidate.Name)] {
			cloned := *candidate
			cloned.Name = disambiguateDesignIndexName(candidate.Name, seenNames)
			candidate = &cloned
		}
		seenNames[strings.ToLower(candidate.Name)] = true
		result = append(result, candidate)
	}
	return result
}

func disambiguateDesignIndexName(baseName string, usedNames map[string]bool) string {
	for suffix := 2; ; suffix++ {
		candidate := fmt.Sprintf("%s_%d", baseName, suffix)
		if !usedNames[strings.ToLower(candidate)] {
			return candidate
		}
	}
}

func (d *PhysicalDesign) tableDesign(key relation.Key) (relation.Key, *TablePhysicalDesign) {
	if d == nil {
		return relation.Key{}, nil
	}
	if td := d.Tables[key]; td != nil {
		return key, td
	}
	if key.Database != "" || key.Table == "" {
		return relation.Key{}, nil
	}
	var matchedKey relation.Key
	var match *TablePhysicalDesign
	matches := 0
	for candidate, td := range d.Tables {
		if td == nil || !strings.EqualFold(candidate.Table, key.Table) {
			continue
		}
		matches++
		matchedKey, match = candidate, td
		if matches > 1 {
			return relation.Key{}, nil
		}
	}
	return matchedKey, match
}

// Fingerprint is the reported physical-design identity, stable across map
// iteration order. Internal cache keys also distinguish physical cost inputs.
func (d *PhysicalDesign) Fingerprint() string {
	return d.fingerprint(false)
}

func (d *PhysicalDesign) fingerprint(forPlanCache bool) string {
	if d == nil {
		return ""
	}
	keys := make([]relation.Key, 0, len(d.Tables))
	for key := range d.Tables {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Encode() < keys[j].Encode() })
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, tableIndexesFingerprint(key, d.AvailableIndexes(key), forPlanCache))
	}
	return strings.Join(parts, ";")
}

// TableFingerprint returns the stable design identity for one physical relation.
func (d *PhysicalDesign) TableFingerprint(key relation.Key) string {
	return d.tableFingerprint(key, false)
}

func (d *PhysicalDesign) tableFingerprint(key relation.Key, forPlanCache bool) string {
	resolvedKey, td := d.tableDesign(key)
	if td == nil {
		return key.Encode() + ":"
	}
	return tableIndexesFingerprint(resolvedKey, d.AvailableIndexes(resolvedKey), forPlanCache)
}

func tableIndexesFingerprint(key relation.Key, indexes []*db.VirtualIndex, forPlanCache bool) string {
	fingerprints := make([]string, 0, len(indexes))
	for _, index := range indexes {
		fingerprint := indexFingerprint(key, index)
		if forPlanCache {
			fingerprint += indexCostFingerprint(index)
		}
		fingerprints = append(fingerprints, fingerprint)
	}
	sort.Strings(fingerprints)
	return key.Encode() + ":" + strings.Join(fingerprints, ",")
}

// Two designs may expose the same named keys with different probe fanout,
// traversal or page-read costs. These inputs belong to the visible index,
// including hypothetical indexes absent from the table statistics snapshot.
func indexCostFingerprint(index *db.VirtualIndex) string {
	flags := fmt.Sprintf(":%t:%t:%t", index.Exist, index.IsPrimary, index.IsUnique)
	stats := index.Statistics
	if index.Exist {
		// Leave legacy keys unchanged when the snapshot has no additional
		// physical order evidence. Prefix-only differs from missing SUB_PART.
		for i := range index.ColumnsL {
			order := index.PartOrder(i)
			if order.Direction != "" || order.MethodKnown || order.WidthKnown && (stats == nil || order.FullWidth != index.HasFullWidthPart(i) || !order.FullWidth) {
				flags += fmt.Sprintf(":order%d=%t,%t,%s,%t,%t", i, order.WidthKnown, order.FullWidth, order.Direction, order.MethodKnown, order.Unordered)
			}
		}
	}
	if stats == nil {
		return flags
	}
	if index.Exist {
		// A prefix-index comparison can examine extra rows. Only a
		// verified full key part admits an observed exact lookup.
		var widths strings.Builder
		widths.Grow(len(index.ColumnsL))
		for i := range index.ColumnsL {
			if index.HasFullWidthPart(i) {
				widths.WriteByte('1')
			} else {
				widths.WriteByte('0')
			}
		}
		flags += ":width=" + widths.String()
	}
	return flags + fmt.Sprintf(":%d:%v:%d:%d:%d:%d:%t:%g", stats.Cardinality,
		stats.PrefixCardinalities, stats.IndexPages, stats.LeafPages, stats.TreeHeight,
		stats.KeyLength, stats.ClusterFactorValid, stats.ClusterFactor)
}

func indexFingerprint(key relation.Key, index *db.VirtualIndex) string {
	if index == nil {
		return ""
	}
	base := key.Encode() + ":" + strings.ToLower(index.Name) +
		"(" + strings.Join(index.ColumnsL, ",") + ")"
	if !index.Exist {
		return base
	}
	// Distinguish catalog indexes with non-full-width, descending, unordered,
	// or expression key parts from full-width ascending B-tree definitions while
	// keeping legacy/default ascending catalog fingerprints unchanged.
	var qualifiers strings.Builder
	for i := range index.ColumnsL {
		part := index.PartOrder(i)
		if part.WidthKnown && !part.FullWidth {
			fmt.Fprintf(&qualifiers, ":p%d=prefix", i)
		}
		if part.Direction == "DESC" {
			fmt.Fprintf(&qualifiers, ":p%d=desc", i)
		}
		if part.Unordered {
			fmt.Fprintf(&qualifiers, ":p%d=unordered", i)
		}
		if part.Expression {
			fmt.Fprintf(&qualifiers, ":p%d=expr", i)
		}
	}
	if qualifiers.Len() == 0 {
		return base
	}
	return base + qualifiers.String()
}

func indexStructureFingerprint(key relation.Key, index *db.VirtualIndex) string {
	if index == nil {
		return ""
	}
	return key.Encode() + "(" + strings.Join(index.ColumnsL, ",") + ")"
}

// Proposed model indexes are ascending full-column B-trees. Only suppress a
// hypothetical duplicate when the existing catalog index is proven to be a
// full-width ascending B-tree on the same columns; unknown or differing
// catalog properties must let the hypothetical key compete.
func matchesHypotheticalKeyDefinition(index *db.VirtualIndex) bool {
	if index.Exist {
		for i := range index.ColumnsL {
			part := index.PartOrder(i)
			if !part.WidthKnown || !part.FullWidth || part.Direction != "ASC" || !part.MethodKnown || part.Unordered {
				return false
			}
		}
	}
	return true
}
