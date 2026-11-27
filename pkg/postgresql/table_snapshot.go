package postgresql

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisreport"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// buildPostgreSQLTableSnapshots projects collected catalog facts only. No raw
// histogram/MCV values, expressions or process-scoped OIDs enter the report.
func buildPostgreSQLTableSnapshots(bound *parser.BoundStatement, relations []*pgdb.Relation) []analysis.TableSnapshot {
	var result []analysis.TableSnapshot
	type tableIdentity struct{ schema, name string }
	seen := make(map[tableIdentity]bool)
	for _, relation := range relations {
		if relation == nil {
			continue
		}
		identity := tableIdentity{relation.Schema, relation.Name}
		if seen[identity] {
			continue
		}
		seen[identity] = true
		table := analysisreport.UncollectedTable(analysis.EnginePostgreSQL, relation.Schema, relation.Name)
		table.Structure.Status = "PARTIAL"
		table.Structure.Scope = []string{"COLUMNS", "INDEXES"}
		for _, column := range relation.Columns {
			if column.AttributeNumber <= 0 {
				continue
			}
			table.Structure.Columns = append(table.Structure.Columns, analysis.ColumnDefinition{
				Name: column.Name, Position: int(column.AttributeNumber), Type: column.TypeName,
				Nullable: snapshotBool(column.Nullable), Collation: column.CollationName,
				Generated: snapshotBool(column.Generated != ""), Identity: snapshotBool(column.Identity != ""),
			})
		}
		for _, index := range relation.Indexes {
			item := analysis.IndexDefinition{
				ID: analysis.SemanticID("index", table.ID, index.Name), Name: index.Name, Method: index.AccessMethod,
				Unique: snapshotBool(index.Unique), Primary: snapshotBool(index.Primary), Valid: snapshotBool(index.Valid),
				Keys: []analysis.IndexKeyPart{}, Include: append([]string{}, index.IncludeColumns...), PredicateStatus: "NONE",
				PostgreSQL: &analysis.PostgreSQLIndexProperties{Ready: snapshotBool(index.Ready), Live: snapshotBool(index.Live), UniqueImmediate: snapshotBool(index.UniqueImmediate), NullsNotDistinct: snapshotBool(index.NullsNotDistinct)},
			}
			if index.Predicate != "" {
				item.PredicateStatus = "PRESENT"
			}
			for i, name := range index.KeyColumns {
				key := analysis.IndexKeyPart{Column: name, Direction: "UNKNOWN"}
				if name == "" {
					key.ExpressionStatus = "PRESENT"
				}
				if i < len(index.Directions) {
					key.Direction = index.Directions[i]
				}
				if i < len(index.NullOrdering) {
					key.NullOrdering = index.NullOrdering[i]
				}
				if i < len(index.OperatorClasses) {
					key.OperatorClass = index.OperatorClasses[i]
				}
				if i < len(index.Collations) {
					key.Collation = index.Collations[i]
				}
				item.Keys = append(item.Keys, key)
			}
			table.Structure.Indexes = append(table.Structure.Indexes, item)
		}
		table.Statistics.Status = "PARTIAL"
		table.Statistics.Scope = []string{"ROW_ESTIMATE", "COLUMN_STATISTICS"}
		table.Statistics.EstimatedRows = snapshotMetric(relation.Tuples, "PG_CLASS")
		// relpages is not a byte count; block_size was not collected here.
		table.Statistics.DataBytes.Status = analysis.MetricUnavailable
		table.Statistics.IndexBytes.Status = analysis.MetricUnavailable
		for _, statistics := range relation.Statistics {
			// Inherited and local statistics are different populations. This DTO
			// has no population selector, so only the relation-local row is used.
			if statistics.Inherited {
				continue
			}
			ndv := statistics.NDistinct
			if ndv < 0 {
				if ndv < -1 || relation.Tuples < 0 {
					ndv = math.NaN()
				} else {
					ndv *= -relation.Tuples
				}
			}
			column := analysis.ColumnStatistics{Name: statistics.Column, EstimatedDistinctValues: snapshotMetric(ndv, "PG_STATS"), DistinctRatio: analysis.Metric[float64]{Status: analysis.MetricUnavailable}, NullFraction: snapshotMetric(statistics.NullFraction, "PG_STATS"), AverageWidthBytes: snapshotMetric(float64(statistics.AverageWidth), "PG_STATS"), HistogramStatus: "UNAVAILABLE"}
			if statistics.NullFraction > 1 {
				column.NullFraction = analysis.Metric[float64]{Status: analysis.MetricUnavailable}
			}
			if table.Statistics.EstimatedRows.Value != nil && relation.Tuples > 0 && ndv <= relation.Tuples {
				column.DistinctRatio = snapshotMetric(ndv/relation.Tuples, "PG_STATS")
			}
			if statistics.HasHistogram {
				column.HistogramStatus = "AVAILABLE"
			}
			table.Statistics.Columns = append(table.Statistics.Columns, column)
		}
		if bound != nil {
			for _, binding := range bound.Relations {
				if binding.IsCTE || binding.OID != relation.OID {
					continue
				}
				ref := binding.Reference
				if ref.Name.Value != relation.Name || (ref.Schema.Value != "" && ref.Schema.Value != relation.Schema) {
					continue
				}
				role := "READ"
				if ref.WriteTarget {
					role = "WRITE"
				}
				target := postgreSQLReferenceTarget(table.ID, ref)
				table.References = append(table.References, analysis.TableReference{
					ID: target.ReferenceID, QueryBlockID: target.QueryBlockID, Alias: target.Alias, Role: role, Location: target.Location,
				})
			}
		}
		sort.Slice(table.Structure.Columns, func(i, j int) bool { return table.Structure.Columns[i].Position < table.Structure.Columns[j].Position })
		sort.Slice(table.Structure.Indexes, func(i, j int) bool { return table.Structure.Indexes[i].ID < table.Structure.Indexes[j].ID })
		sort.Slice(table.Statistics.Columns, func(i, j int) bool { return table.Statistics.Columns[i].Name < table.Statistics.Columns[j].Name })
		structure, _ := json.Marshal(table.Structure)
		table.Structure.SnapshotID = analysis.SemanticID("schema-snapshot", table.ID, string(structure))
		statistics, _ := json.Marshal(table.Statistics)
		table.Statistics.SnapshotID = analysis.SemanticID("statistics-snapshot", table.ID, string(statistics))
		result = append(result, table)
	}
	return result
}

func postgreSQLReferenceTarget(tableID string, ref parser.RelationRef) analysis.SQLTarget {
	block := "qb:" + strconv.Itoa(ref.QueryBlockID)
	return analysis.SQLTarget{
		TableID: tableID, BindingStatus: "BOUND", Alias: ref.Alias.Value, QueryBlockID: block,
		ReferenceID: analysis.SemanticID("reference", tableID, block, ref.Alias.Value, strconv.Itoa(ref.Location.StartOffset)),
		Location:    &analysis.Location{StartOffset: ref.Location.StartOffset, EndOffset: ref.Location.EndOffset, Line: ref.Location.Line, Column: ref.Location.Column},
	}
}

func snapshotBool(value bool) *bool { return &value }

func snapshotMetric(value float64, source string) analysis.Metric[float64] {
	if value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
		return analysis.Metric[float64]{Status: analysis.MetricUnavailable}
	}
	return analysis.Metric[float64]{Status: "AVAILABLE", Value: &value, Source: source, Accuracy: "ESTIMATE"}
}
