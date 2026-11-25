package db

import (
	"slices"
	"sort"
	"strings"
)

// CatalogIndexPart holds the observed INFORMATION_SCHEMA.STATISTICS values for
// one named key part (or the index-level entry keyed by "" for functional key
// parts). A nil FullWidth means SUB_PART coverage was not collected.
type CatalogIndexPart struct {
	FullWidth *bool  `json:"full_width,omitempty"`
	Collation string `json:"collation,omitempty"`
	IndexType string `json:"index_type,omitempty"`
}

func catalogColumnKey(nameL, name string) string {
	if key := strings.ToLower(strings.TrimSpace(nameL)); key != "" {
		return key
	}
	return strings.ToLower(strings.TrimSpace(name))
}

func normalizeCatalogParts(parts map[string]CatalogIndexPart) map[string]CatalogIndexPart {
	if len(parts) == 0 {
		return nil
	}
	keys := make([]string, 0, len(parts))
	for k := range parts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	normalized := make(map[string]CatalogIndexPart, len(parts))
	// Populate non-exact keys in deterministic sorted order first, then allow
	// exact canonical lowercase keys to take precedence if case-variants collide.
	for _, k := range keys {
		lower := strings.ToLower(strings.TrimSpace(k))
		if lower != k {
			normalized[lower] = parts[k]
		}
	}
	for _, k := range keys {
		lower := strings.ToLower(strings.TrimSpace(k))
		if lower == k {
			normalized[lower] = parts[k]
		}
	}
	return normalized
}

func expressionIndexTypeFromParts(normalized map[string]CatalogIndexPart) string {
	if part, ok := normalized[""]; ok && part.IndexType != "" {
		return part.IndexType
	}
	var inferred string
	for k, part := range normalized {
		if k == "" || part.IndexType == "" {
			continue
		}
		if inferred == "" {
			inferred = part.IndexType
		} else if !strings.EqualFold(inferred, part.IndexType) {
			return ""
		}
	}
	return inferred
}

// CatalogPartSnapshot copies the recorded physical properties by column for
// this index. Missing catalog values stay absent in older or partial records.
// Functional expression parts preserve their index-level IndexType under "".
func (idx *TableIndexInfo) CatalogPartSnapshot() map[string]CatalogIndexPart {
	if idx == nil || idx.Meta == nil {
		return nil
	}
	var parts map[string]CatalogIndexPart
	for _, col := range idx.Meta.Columns {
		if col == nil {
			continue
		}
		if col.IsExpression() {
			if col.indexType == "" {
				continue
			}
			if parts == nil {
				parts = make(map[string]CatalogIndexPart)
			}
			if _, exists := parts[""]; !exists {
				parts[""] = CatalogIndexPart{IndexType: col.indexType}
			}
			continue
		}
		key := catalogColumnKey(col.ColumnNameL, col.ColumnName)
		if key == "" {
			continue
		}
		part := CatalogIndexPart{Collation: col.keyDirection, IndexType: col.indexType}
		if col.fullWidth || col.prefixOnly {
			width := col.fullWidth
			part.FullWidth = &width
		}
		if part == (CatalogIndexPart{}) {
			continue
		}
		if parts == nil {
			parts = make(map[string]CatalogIndexPart)
		}
		parts[key] = part
	}
	return parts
}

// WithCatalogPartSnapshot restores observations against the named columns and
// functional expression parts of this index without modifying the source
// metadata shared by other snapshots. Omitted fields (nil FullWidth, empty
// Collation or IndexType) leave previously recorded values intact.
func (idx *TableIndexInfo) WithCatalogPartSnapshot(parts map[string]CatalogIndexPart) *TableIndexInfo {
	if idx == nil || idx.Meta == nil || len(parts) == 0 {
		return idx
	}
	normalized := normalizeCatalogParts(parts)
	exprIndexType := expressionIndexTypeFromParts(normalized)

	meta := *idx.Meta
	meta.Columns = slices.Clone(meta.Columns)
	for i, col := range meta.Columns {
		if col == nil {
			continue
		}
		if col.IsExpression() {
			if exprIndexType != "" {
				copy := *col
				copy.isExpression = true
				copy.indexType = exprIndexType
				meta.Columns[i] = &copy
			}
			continue
		}
		key := catalogColumnKey(col.ColumnNameL, col.ColumnName)
		if part, ok := normalized[key]; ok {
			copy := *col
			if part.FullWidth != nil {
				copy.fullWidth = *part.FullWidth
				copy.prefixOnly = !*part.FullWidth
			}
			if part.Collation != "" {
				copy.keyDirection = part.Collation
			}
			if part.IndexType != "" {
				copy.indexType = part.IndexType
			}
			meta.Columns[i] = &copy
		}
	}
	restored := *idx
	restored.Meta = &meta
	if idx.Stats != nil {
		stats := *idx.Stats
		stats.Columns = slices.Clone(stats.Columns)
		for i, col := range stats.Columns {
			if col == nil {
				continue
			}
			key := catalogColumnKey(col.NameL, col.Name)
			if key == "" {
				continue
			}
			if part, ok := normalized[key]; ok && part.FullWidth != nil {
				copy := *col
				copy.fullWidth = *part.FullWidth
				stats.Columns[i] = &copy
			}
		}
		restored.Stats = &stats
	}
	return &restored
}
