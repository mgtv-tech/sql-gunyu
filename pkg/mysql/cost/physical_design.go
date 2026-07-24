package cost

import (
	"sort"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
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
	Tables map[string]*TablePhysicalDesign
}

// TablePhysicalDesign contains the baseline and hypothetical indexes for one
// physical table. RemovedIndexes is reserved for DROP/MODIFY evaluation.
type TablePhysicalDesign struct {
	ExistingIndexes []*db.VirtualIndex
	AddedIndexes    []*db.VirtualIndex
	RemovedIndexes  map[string]bool
}

// NewPhysicalDesign builds the current physical design from table metadata.
func NewPhysicalDesign(tableInfos map[string]*db.TableInfo) *PhysicalDesign {
	design := &PhysicalDesign{Tables: make(map[string]*TablePhysicalDesign, len(tableInfos))}
	for name, info := range tableInfos {
		if info == nil {
			continue
		}
		tableL := strings.ToLower(name)
		if realName := info.GetTableNameL(); realName != "" {
			tableL = realName
		}
		design.Tables[tableL] = &TablePhysicalDesign{
			ExistingIndexes: append([]*db.VirtualIndex(nil), info.GetVirtualIndexes()...),
			RemovedIndexes:  make(map[string]bool),
		}
	}
	return design
}

// Clone returns a copy whose per-table slices and removal maps can be changed
// independently from the original design.
func (d *PhysicalDesign) Clone() *PhysicalDesign {
	clone := &PhysicalDesign{Tables: make(map[string]*TablePhysicalDesign)}
	if d == nil {
		return clone
	}
	for table, td := range d.Tables {
		if td == nil {
			continue
		}
		removed := make(map[string]bool, len(td.RemovedIndexes))
		for name, value := range td.RemovedIndexes {
			removed[name] = value
		}
		clone.Tables[table] = &TablePhysicalDesign{
			ExistingIndexes: append([]*db.VirtualIndex(nil), td.ExistingIndexes...),
			AddedIndexes:    append([]*db.VirtualIndex(nil), td.AddedIndexes...),
			RemovedIndexes:  removed,
		}
	}
	return clone
}

// AvailableIndexes returns the normalized set of indexes visible to the
// optimizer. Baseline indexes retain their name identity for index hints;
// hypothetical indexes that duplicate an available column definition are
// removed, and DROP actions are honored.
func (d *PhysicalDesign) AvailableIndexes(table string) []*db.VirtualIndex {
	if d == nil {
		return nil
	}
	td := d.Tables[strings.ToLower(table)]
	if td == nil {
		return nil
	}
	seen := make(map[string]bool)
	seenStructures := make(map[string]bool)
	result := make([]*db.VirtualIndex, 0, len(td.ExistingIndexes)+len(td.AddedIndexes))
	appendIndex := func(index *db.VirtualIndex, hypothetical bool) {
		if index == nil || td.RemovedIndexes[strings.ToLower(index.Name)] {
			return
		}
		key := indexFingerprint(index)
		if seen[key] {
			return
		}
		structure := indexStructureFingerprint(index)
		if hypothetical && seenStructures[structure] {
			return
		}
		seen[key] = true
		seenStructures[structure] = true
		result = append(result, index)
	}
	for _, index := range td.ExistingIndexes {
		appendIndex(index, false)
	}
	for _, index := range td.AddedIndexes {
		appendIndex(index, true)
	}
	return result
}

// Fingerprint is stable across map iteration order and is suitable for memo
// keys used during candidate search.
func (d *PhysicalDesign) Fingerprint() string {
	if d == nil {
		return ""
	}
	tables := make([]string, 0, len(d.Tables))
	for table := range d.Tables {
		tables = append(tables, table)
	}
	sort.Strings(tables)
	parts := make([]string, 0, len(tables))
	for _, table := range tables {
		indexes := d.AvailableIndexes(table)
		fingerprints := make([]string, 0, len(indexes))
		for _, index := range indexes {
			fingerprints = append(fingerprints, indexFingerprint(index))
		}
		sort.Strings(fingerprints)
		parts = append(parts, table+":"+strings.Join(fingerprints, ","))
	}
	return strings.Join(parts, ";")
}

func (d *PhysicalDesign) TableFingerprint(table string) string {
	if d == nil {
		return ""
	}
	table = strings.ToLower(table)
	indexes := d.AvailableIndexes(table)
	fingerprints := make([]string, 0, len(indexes))
	for _, index := range indexes {
		fingerprints = append(fingerprints, indexFingerprint(index))
	}
	sort.Strings(fingerprints)
	return table + ":" + strings.Join(fingerprints, ",")
}

func indexFingerprint(index *db.VirtualIndex) string {
	if index == nil {
		return ""
	}
	return strings.ToLower(index.TableL) + ":" + strings.ToLower(index.Name) +
		"(" + strings.Join(index.ColumnsL, ",") + ")"
}

func indexStructureFingerprint(index *db.VirtualIndex) string {
	if index == nil {
		return ""
	}
	return strings.ToLower(index.TableL) + "(" + strings.Join(index.ColumnsL, ",") + ")"
}
