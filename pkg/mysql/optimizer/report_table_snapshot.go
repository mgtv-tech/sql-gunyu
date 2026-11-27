package optimizer

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisreport"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

// capturePublicTable copies only metadata already collected for this request.
// Raw samples, histogram boundaries and business values never enter the report.
func capturePublicTable(schema, name string, info *db.TableInfo) analysis.TableSnapshot {
	t := analysisreport.UncollectedTable(analysis.EngineMySQL, schema, name)
	if info == nil {
		return t
	}
	if m := info.Meta; m != nil {
		t.Structure.Status = "PARTIAL"
		t.Structure.Scope = []string{}
		if m.Columns != nil {
			t.Structure.Scope = append(t.Structure.Scope, "COLUMNS")
		}
		if m.Indexes != nil || info.Indexes != nil {
			t.Structure.Scope = append(t.Structure.Scope, "INDEX_KEYS")
		}
		t.Structure.Properties = &analysis.TableProperties{StorageEngine: m.Engine}
		for _, c := range m.Columns {
			if c == nil {
				continue
			}
			typ := c.ColumnType
			if typ == "" {
				typ = c.DataType
			}
			t.Structure.Columns = append(t.Structure.Columns, analysis.ColumnDefinition{Name: c.Name, Position: int(c.OrdinalPosition), Type: typ, Nullable: publicBool(c.IsNullable), Charset: c.CharacterSetName, Collation: c.CollationName})
		}
		indexes := map[string]*db.TableIndexMeta{}
		if m.Indexes != nil {
			m.Indexes.Each(func(_ string, index *db.TableIndexMeta) {
				if index != nil {
					indexes[index.Name] = index
				}
			})
		}
		for _, index := range info.Indexes {
			if index != nil && index.Meta != nil {
				indexes[index.Meta.Name] = index.Meta
			}
		}
		names := make([]string, 0, len(indexes))
		for name := range indexes {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			index := indexes[name]
			def := analysis.IndexDefinition{ID: analysis.SemanticID("index", t.ID, name), Name: name, Method: "UNKNOWN", Keys: []analysis.IndexKeyPart{}, Include: []string{}, PredicateStatus: "NOT_APPLICABLE"}
			columns := append([]*db.IndexColMeta(nil), index.Columns...)
			sort.SliceStable(columns, func(i, j int) bool {
				if columns[i] == nil || columns[j] == nil {
					return columns[i] != nil
				}
				return columns[i].SeqInIndex < columns[j].SeqInIndex
			})
			for _, c := range columns {
				if c == nil {
					continue
				}
				def.Unique, def.Primary = publicBool(c.IsUnique), publicBool(c.IsPrimary)
				part := c.PartOrder()
				if def.Method == "UNKNOWN" && c.IndexType() != "" {
					def.Method = strings.ToUpper(c.IndexType())
				}
				key := analysis.IndexKeyPart{Column: c.ColumnName, Direction: "UNKNOWN"}
				if part.Direction != "" {
					key.Direction = part.Direction
				}
				if part.Expression {
					key.Column = ""
					key.ExpressionStatus = "PRESENT"
				} else if part.WidthKnown && !part.FullWidth {
					key.PrefixUnit = "UNKNOWN"
				}
				def.Keys = append(def.Keys, key)
			}
			t.Structure.Indexes = append(t.Structure.Indexes, def)
		}
		t.Statistics.Status = "PARTIAL"
		t.Statistics.Scope = []string{"INFORMATION_SCHEMA_TABLES"}
		t.Statistics.EstimatedRows = positiveMetric(float64(m.Rows), "MYSQL_INFORMATION_SCHEMA_TABLES")
		t.Statistics.DataBytes = positiveMetric(m.DataLength, "MYSQL_INFORMATION_SCHEMA_TABLES")
		t.Statistics.IndexBytes = positiveMetric(m.IndexLength, "MYSQL_INFORMATION_SCHEMA_TABLES")
	}
	if stats := info.Stats; stats != nil {
		t.Statistics.Status = "PARTIAL"
		t.Statistics.Scope = append(t.Statistics.Scope, "MODEL_INPUT_STATISTICS")
		t.Statistics.EstimatedRows = positiveMetric(float64(stats.TotalRows), "MYSQL_MODEL_INPUT")
		for _, c := range stats.Columns {
			if c == nil {
				continue
			}
			column := analysis.ColumnStatistics{Name: c.Name, EstimatedDistinctValues: positiveMetric(float64(c.DistinctCount), "MYSQL_MODEL_INPUT"), DistinctRatio: analysis.Metric[float64]{Status: "UNKNOWN"}, NullFraction: analysis.Metric[float64]{Status: "UNKNOWN"}, AverageWidthBytes: analysis.Metric[float64]{Status: "UNKNOWN"}, HistogramStatus: "NOT_COLLECTED"}
			if c.DistinctCount > 0 && stats.TotalRows > 0 && c.DistinctCount <= stats.TotalRows {
				column.DistinctRatio = positiveMetric(float64(c.DistinctCount)/float64(stats.TotalRows), "MYSQL_MODEL_INPUT")
			}
			if stats.Histograms[c.Name] != nil {
				column.HistogramStatus = "AVAILABLE"
			}
			t.Statistics.Columns = append(t.Statistics.Columns, column)
		}
		for _, index := range stats.Indexes {
			if index == nil {
				continue
			}
			for _, definition := range t.Structure.Indexes {
				if definition.Name != index.Name {
					continue
				}
				entry := analysis.IndexStatistics{IndexID: definition.ID, PrefixCardinalities: []analysis.Metric[float64]{}}
				for _, ndv := range index.PrefixCardinalities {
					entry.PrefixCardinalities = append(entry.PrefixCardinalities, positiveMetric(float64(ndv), "MYSQL_MODEL_INPUT"))
				}
				t.Statistics.Indexes = append(t.Statistics.Indexes, entry)
			}
		}
	}
	sort.SliceStable(t.Structure.Columns, func(i, j int) bool {
		if t.Structure.Columns[i].Position != t.Structure.Columns[j].Position {
			return t.Structure.Columns[i].Position < t.Structure.Columns[j].Position
		}
		return t.Structure.Columns[i].Name < t.Structure.Columns[j].Name
	})
	sort.Slice(t.Statistics.Columns, func(i, j int) bool { return t.Statistics.Columns[i].Name < t.Statistics.Columns[j].Name })
	sort.Slice(t.Statistics.Indexes, func(i, j int) bool { return t.Statistics.Indexes[i].IndexID < t.Statistics.Indexes[j].IndexID })
	structure, _ := json.Marshal(t.Structure)
	statistics, _ := json.Marshal(t.Statistics)
	t.Structure.SnapshotID = analysis.SemanticID("schema-snapshot", t.ID, string(structure))
	t.Statistics.SnapshotID = analysis.SemanticID("statistics-snapshot", t.ID, string(statistics))
	return t
}

// Legacy metadata collapses absent SQL values into zero. Do not claim that an
// ambiguous zero is an observed empty table or a measured zero-byte index.
func positiveMetric[T ~int64 | ~float64](value T, source string) analysis.Metric[T] {
	if value <= 0 {
		return analysis.Metric[T]{Status: "UNKNOWN"}
	}
	return analysis.Metric[T]{Status: "AVAILABLE", Value: &value, Source: source, Accuracy: "ESTIMATED"}
}

// captureExistingCatalogIndexes snapshots immutable catalog index descriptors
// so request-local DDL qualification applies the same physical key-part rules
// as candidate generation and whole-query search without aliasing TableInfo.
func captureExistingCatalogIndexes(info *db.TableInfo) []*db.VirtualIndex {
	if info == nil || info.Meta == nil || (info.Meta.Indexes == nil && info.Indexes == nil) {
		return nil
	}
	indexes := map[string]*db.TableIndexMeta{}
	statsByName := map[string]*db.IndexStats{}
	if info.Meta.Indexes != nil {
		info.Meta.Indexes.Each(func(_ string, index *db.TableIndexMeta) {
			if index != nil {
				indexes[index.Name] = index
			}
		})
	}
	if info.Stats != nil {
		for _, stats := range info.Stats.Indexes {
			if stats != nil {
				statsByName[stats.Name] = stats
			}
		}
	}
	for _, index := range info.Indexes {
		if index != nil && index.Meta != nil {
			indexes[index.Meta.Name] = index.Meta
			if index.Stats != nil {
				statsByName[index.Meta.Name] = index.Stats
			}
		}
	}
	names := make([]string, 0, len(indexes))
	for name := range indexes {
		names = append(names, name)
	}
	sort.Strings(names)
	cloned := make([]*db.TableIndexInfo, 0, len(names))
	for _, name := range names {
		src := indexes[name]
		cols := make([]*db.IndexColMeta, 0, len(src.Columns))
		for _, c := range src.Columns {
			if c == nil {
				continue
			}
			copied := *c
			cols = append(cols, &copied)
		}
		sort.SliceStable(cols, func(i, j int) bool {
			return cols[i].SeqInIndex < cols[j].SeqInIndex
		})
		var statsCopy *db.IndexStats
		if srcStats := statsByName[name]; srcStats != nil {
			copiedStats := *srcStats
			if len(srcStats.Columns) > 0 {
				copiedStats.Columns = make([]*db.IndexColumn, len(srcStats.Columns))
				for i, col := range srcStats.Columns {
					if col != nil {
						c := *col
						copiedStats.Columns[i] = &c
					}
				}
			}
			statsCopy = &copiedStats
		}
		cloned = append(cloned, &db.TableIndexInfo{
			Meta: &db.TableIndexMeta{
				Table:   src.Table,
				Name:    src.Name,
				Columns: cols,
			},
			Stats: statsCopy,
		})
	}
	return db.TableIndexesInfo2VirtualIndexes(cloned)
}
