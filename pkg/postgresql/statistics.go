package postgresql

import (
	"sort"
	"strings"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

var (
	statisticsMissingMessage = &goi18n.Message{
		ID:    "PGStatisticsMissing",
		Other: "Planner statistics are missing for {{.Relation}}; native planner estimates may rely on default assumptions. Ask a DBA to run ANALYZE on the relation.",
	}
	statisticsTargetDisabledMessage = &goi18n.Message{
		ID:    "PGStatisticsTargetDisabled",
		Other: "Planner statistics collection is disabled for {{.Column}}. Ask a DBA to restore a nonzero statistics target if the column participates in filters, grouping, or ordering.",
	}
	statisticsStaleMessage = &goi18n.Message{
		ID:    "PGStatisticsStale",
		Other: "{{.Relation}} has {{.Modifications}} estimated row changes since ANALYZE, reaching its configured threshold {{.Threshold}}. Estimates were degraded; ask a DBA to run ANALYZE or tune auto-analyze.",
	}
	partitionStatisticsStaleMessage = &goi18n.Message{
		ID:    "PGPartitionStatisticsStale",
		Other: "Parent statistics for {{.Relation}} may not include newer child or partition changes. Ask a DBA to run ANALYZE on the parent relation.",
	}
	extendedStatisticsMissingMessage = &goi18n.Message{
		ID:    "PGExtendedStatisticsMissing",
		Other: "No populated persistent extended statistics object covers predicate columns {{.Columns}} on {{.Relation}}, so cross-column correlation is unknown. A DBA should consider CREATE STATISTICS only after confirming recurring cardinality misestimation; an existing but unpopulated object needs ANALYZE, and the object should normally remain installed.",
	}
)

// statisticsDiagnostics converts catalog-only health signals into qualified,
// non-fatal advice. It never executes ANALYZE, CREATE STATISTICS, or user-data
// sampling queries.
func statisticsDiagnostics(statement *parser.Statement, bound *parser.BoundStatement, relations []*pgdb.Relation, catalog *sqli18n.Catalog, language string) []analysis.Diagnostic {
	ordered := append([]*pgdb.Relation(nil), relations...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i] == nil {
			return false
		}
		if ordered[j] == nil {
			return true
		}
		return ordered[i].OID < ordered[j].OID
	})
	result := make([]analysis.Diagnostic, 0)

	// Disabled targets are actionable independently of overall relation health.
	for _, relation := range ordered {
		if relation == nil {
			continue
		}
		for _, column := range relation.Columns {
			if column.StatisticsTarget != 0 && !(column.StatisticsTarget < 0 && relation.StatisticsMaintenance.DefaultStatisticsTarget == 0) {
				continue
			}
			qualified := qualifiedRelation(relation) + "." + column.Name
			result = append(result, analysis.Diagnostic{
				Code: analysis.DiagnosticStatisticsTargetDisabled, Stage: analysis.StageMetadata,
				Feature: qualified,
				Message: localizeStatistics(catalog, language, statisticsTargetDisabledMessage, map[string]any{"Column": qualified}),
			})
		}
	}

	for _, relation := range ordered {
		if relation == nil || !relationStatisticsMissing(relation) {
			continue
		}
		qualified := qualifiedRelation(relation)
		result = append(result, analysis.Diagnostic{
			Code: analysis.DiagnosticStatisticsMissing, Stage: analysis.StageMetadata, Feature: qualified,
			Message: localizeStatistics(catalog, language, statisticsMissingMessage, map[string]any{"Relation": qualified}),
		})
	}

	for _, relation := range ordered {
		if relation == nil || !relation.StatisticsMaintenance.ChildStatisticsChanged {
			continue
		}
		qualified := qualifiedRelation(relation)
		result = append(result, analysis.Diagnostic{
			Code: analysis.DiagnosticPartitionStatisticsStale, Stage: analysis.StageMetadata, Feature: qualified,
			Message: localizeStatistics(catalog, language, partitionStatisticsStaleMessage, map[string]any{"Relation": qualified}),
		})
	}

	for _, relation := range ordered {
		if relation == nil {
			continue
		}
		maintenance := relation.StatisticsMaintenance
		if maintenance.AnalyzeThreshold < 0 || maintenance.ModificationsSinceAnalyze <= 0 || float64(maintenance.ModificationsSinceAnalyze) < maintenance.AnalyzeThreshold {
			continue
		}
		qualified := qualifiedRelation(relation)
		result = append(result, analysis.Diagnostic{
			Code: analysis.DiagnosticStatisticsStale, Stage: analysis.StageMetadata, Feature: qualified,
			Message: localizeStatistics(catalog, language, statisticsStaleMessage, map[string]any{
				"Relation": qualified, "Modifications": maintenance.ModificationsSinceAnalyze, "Threshold": maintenance.AnalyzeThreshold,
			}),
		})
	}

	predicateColumns := predicateColumnsByRelation(statement, bound)
	for _, relation := range ordered {
		if relation == nil || relationStatisticsMissing(relation) {
			continue
		}
		columns := sortedSet(predicateColumns[relation.OID])
		if len(columns) < 2 || hasApplicableExtendedStatistics(relation.ExtendedStatistics, columns) {
			continue
		}
		qualified := qualifiedRelation(relation)
		columnList := strings.Join(columns, ",")
		result = append(result, analysis.Diagnostic{
			Code: analysis.DiagnosticExtendedStatisticsMissing, Stage: analysis.StageMetadata,
			Feature: qualified + ":" + columnList,
			Message: localizeStatistics(catalog, language, extendedStatisticsMissingMessage, map[string]any{
				"Relation": qualified, "Columns": strings.Join(columns, ", "),
			}),
		})
	}
	return result
}

func relationStatisticsMissing(relation *pgdb.Relation) bool {
	if relation == nil {
		return false
	}
	if relation.Tuples < 0 {
		return true
	}
	if relation.Tuples == 0 {
		return false
	}
	available := make(map[string]struct{}, len(relation.Statistics))
	for _, statistic := range relation.Statistics {
		available[statistic.Column] = struct{}{}
	}
	for _, column := range relation.Columns {
		if column.StatisticsTarget == 0 || (column.StatisticsTarget < 0 && relation.StatisticsMaintenance.DefaultStatisticsTarget == 0) {
			continue
		}
		if _, ok := available[column.Name]; !ok {
			return true
		}
	}
	return false
}

func predicateColumnsByRelation(statement *parser.Statement, bound *parser.BoundStatement) map[uint32]map[string]struct{} {
	result := make(map[uint32]map[string]struct{})
	if statement == nil || bound == nil {
		return result
	}
	aliases := make(map[int]map[string]uint32)
	physical := make(map[int]map[uint32]struct{})
	for _, binding := range bound.Relations {
		if binding.IsCTE || binding.OID == 0 {
			continue
		}
		block := binding.Reference.QueryBlockID
		if aliases[block] == nil {
			aliases[block] = make(map[string]uint32)
		}
		if physical[block] == nil {
			physical[block] = make(map[uint32]struct{})
		}
		physical[block][binding.OID] = struct{}{}
		name := binding.Reference.Name.Value
		if binding.Reference.Alias.Value != "" {
			name = binding.Reference.Alias.Value
		}
		aliases[block][name] = binding.OID
	}
	parents := make(map[int]int, len(statement.QueryBlocks))
	for _, block := range statement.QueryBlocks {
		parents[block.ID] = block.ParentID
	}
	if len(parents) == 0 {
		parents[0] = -1
	}
	resolve := func(column parser.ColumnReference) uint32 {
		for block := column.QueryBlockID; block >= 0; {
			if column.Relation.Value != "" {
				if oid := aliases[block][column.Relation.Value]; oid != 0 {
					return oid
				}
			} else if len(physical[block]) == 1 {
				for oid := range physical[block] {
					return oid
				}
			}
			parent, ok := parents[block]
			if !ok || parent < 0 {
				break
			}
			block = parent
		}
		return 0
	}
	for _, predicate := range statement.Predicates {
		// Extended column statistics do not establish join semantics. Only
		// direct column-to-value predicates contribute to this advisory.
		if predicate.ColumnComparison || predicate.Column.Column.Value == "" {
			continue
		}
		oid := resolve(predicate.Column)
		if oid == 0 {
			continue
		}
		if result[oid] == nil {
			result[oid] = make(map[string]struct{})
		}
		result[oid][predicate.Column.Column.Value] = struct{}{}
	}
	return result
}

func hasApplicableExtendedStatistics(statistics []pgdb.ExtendedStatistics, predicateColumns []string) bool {
	predicates := make(map[string]struct{}, len(predicateColumns))
	for _, column := range predicateColumns {
		predicates[column] = struct{}{}
	}
	for _, statistic := range statistics {
		// Multivariate n-distinct statistics improve GROUP BY cardinality but
		// do not correct conjunction selectivity. Predicate correlation needs
		// populated dependency or multivariate-MCV data.
		if statistic.Dependencies == "" && len(statistic.MostCommonFrequencies) == 0 {
			continue
		}
		covered := 0
		for _, column := range statistic.Columns {
			if _, ok := predicates[column]; ok {
				covered++
			}
		}
		if covered >= 2 {
			return true
		}
	}
	return false
}

func sortedSet(values map[string]struct{}) []string {
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func qualifiedRelation(relation *pgdb.Relation) string {
	if relation == nil || relation.Schema == "" {
		if relation == nil {
			return ""
		}
		return relation.Name
	}
	return relation.Schema + "." + relation.Name
}

func localizeStatistics(catalog *sqli18n.Catalog, language string, message *goi18n.Message, data map[string]any) string {
	return sqli18n.LocalizeWithCatalog(catalog, language, message, data)
}
