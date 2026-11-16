package optimizer

import (
	"slices"
	"sort"

	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

// RelationCandidates groups deterministic candidates by resolved relation.
type RelationCandidates struct {
	Relation   *pgdb.Relation
	Candidates []IndexCandidate
}

// GenerateStatementIndexCandidates maps PostgreSQL AST column shapes and
// immutable catalog snapshots into persistent, literal-independent designs.
func GenerateStatementIndexCandidates(statement *parser.Statement, bound *parser.BoundStatement, relations []*pgdb.Relation) []RelationCandidates {
	return statementIndexCandidates(statement, bound, relations, false)
}

// GenerateStatementIndexAlternatives explores B-tree designs separately for
// each proven relation occurrence in SELECT, JOIN and scalar or predicate
// subqueries. Identical physical designs are merged before evaluation.
func GenerateStatementIndexAlternatives(statement *parser.Statement, bound *parser.BoundStatement, relations []*pgdb.Relation) []RelationCandidates {
	return statementIndexCandidates(statement, bound, relations, true)
}

type recommendationReference struct {
	block         int
	schema, alias string
}

type recommendationSource struct {
	oid        uint32
	occurrence parser.RelationRef
}

func statementIndexCandidates(statement *parser.Statement, bound *parser.BoundStatement, relations []*pgdb.Relation, explore bool) []RelationCandidates {
	if statement == nil || bound == nil {
		return nil
	}
	explore = explore && statement.Kind == parser.StatementSelect && !slices.ContainsFunc(statement.QueryBlocks, func(block parser.QueryBlock) bool {
		return block.Origin != parser.QueryBlockRoot && block.Origin != parser.QueryBlockSubLink
	})
	relationByOID := make(map[uint32]*pgdb.Relation, len(relations))
	for _, relation := range relations {
		if relation != nil {
			relationByOID[relation.OID] = relation
		}
	}
	references := make(map[recommendationReference]recommendationSource)
	directAliases := make(map[recommendationReference]uint32)
	physicalOIDs := make(map[int]map[uint32]struct{})
	useProvenance := statement.Kind == parser.StatementSelect && len(statement.QueryBlocks) > 0
	for _, binding := range bound.Relations {
		if binding.IsCTE || binding.OID == 0 {
			continue
		}
		blockID := binding.Reference.QueryBlockID
		if physicalOIDs[blockID] == nil {
			physicalOIDs[blockID] = make(map[uint32]struct{})
		}
		physicalOIDs[blockID][binding.OID] = struct{}{}
		ref := recommendationReference{block: blockID, alias: binding.Reference.Alias.Value}
		if ref.alias == "" {
			ref.alias = binding.Reference.Name.Value
			ref.schema = binding.Reference.Schema.Value
		}
		references[ref] = recommendationSource{oid: binding.OID, occurrence: binding.Reference}
		if !useProvenance {
			ref.schema = ""
			if _, duplicate := directAliases[ref]; duplicate {
				directAliases[ref] = 0
			} else {
				directAliases[ref] = binding.OID
			}
		}
	}
	parents := make(map[int]int, len(statement.QueryBlocks))
	for _, block := range statement.QueryBlocks {
		parents[block.ID] = block.ParentID
	}
	if len(parents) == 0 {
		parents[0] = -1
	}
	inputs := make(map[recommendationSource]*RecommendationInput)
	catalogInputs := make(map[uint32]RecommendationInput)
	inputFor := func(source recommendationSource) *RecommendationInput {
		if source.oid == 0 {
			return nil
		}
		if !explore {
			source.occurrence = parser.RelationRef{}
		}
		if existing := inputs[source]; existing != nil {
			return existing
		}
		input, exists := catalogInputs[source.oid]
		if !exists {
			relation := relationByOID[source.oid]
			if !relationSupportsIndexAdvice(relation) {
				return nil
			}
			input = recommendationInputForRelation(relation)
			catalogInputs[source.oid] = input
		}
		inputs[source] = &input
		return &input
	}
	resolveDirectColumn := func(column parser.ColumnReference) uint32 {
		for block := column.QueryBlockID; block >= 0; {
			if column.Relation.Value != "" {
				if source := references[recommendationReference{block, column.Schema.Value, column.Relation.Value}]; source.oid != 0 {
					return source.oid
				}
				if column.Schema.Value == "" {
					if match, exists := directAliases[recommendationReference{block: block, alias: column.Relation.Value}]; exists {
						return match
					}
				}
			} else if len(physicalOIDs[block]) == 1 {
				for oid := range physicalOIDs[block] {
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
	resolveColumn := func(column parser.ColumnReference) (recommendationSource, string) {
		if useProvenance {
			physical, proven := statement.DirectColumnProvenance(column)
			if !proven {
				return recommendationSource{}, ""
			}
			// The proof already resolves lexical correlation and every derived
			// alias. Do not fall back to a parent after a local barrier failed.
			ref := recommendationReference{physical.QueryBlockID, physical.Schema.Value, physical.Relation.Value}
			return references[ref], physical.Column.Value
		}
		return recommendationSource{oid: resolveDirectColumn(column)}, column.Column.Value
	}
	localInput := func(source recommendationSource, useBlock int) *RecommendationInput {
		// A correlated outer value supplies a parameter to the inner lookup.
		// The inner predicate does not set a search key for the outer access.
		if explore && source.occurrence.QueryBlockID != useBlock {
			return nil
		}
		return inputFor(source)
	}
	indexable := make(map[int]string)
	if explore {
		for _, condition := range statement.Conditions {
			if condition.Kind == parser.ConditionIndexPredicate && (condition.Clause == "WHERE" || condition.Clause == "JOIN_ON") {
				indexable[condition.Column.Location.StartOffset] = condition.Operator
			}
		}
	}
	predicates := append(append([]parser.Predicate(nil), statement.Predicates...), statement.DirectUsingComparisons()...)
	for i, predicate := range predicates {
		if explore && i < len(statement.Predicates) {
			operator, ok := indexable[predicate.Column.Location.StartOffset]
			if !ok {
				continue
			}
			if operator == "BETWEEN" {
				predicate.Kind = parser.PredicateRange
			}
		}
		leftSource, leftColumn := resolveColumn(predicate.Column)
		rightSource, rightColumn := resolveColumn(predicate.RightColumn)
		if explore && predicate.ColumnComparison &&
			(leftSource.oid == 0 || rightSource.oid == 0 || leftSource == rightSource) {
			continue
		}
		left := localInput(leftSource, predicate.Column.QueryBlockID)
		if predicate.ColumnComparison && predicate.Kind == parser.PredicateEquality {
			appendLookupEqualityColumn(left, leftColumn)
			appendLookupEqualityColumn(localInput(rightSource, predicate.RightColumn.QueryBlockID), rightColumn)
			continue
		}
		appendPredicateColumn(left, leftColumn, predicate.Kind)
		if predicate.ColumnComparison {
			appendPredicateColumn(localInput(rightSource, predicate.RightColumn.QueryBlockID), rightColumn, predicate.Kind)
		}
	}
	// Positive subquery membership is a lookup opportunity, with no literal
	// value/count evidence. Cost evaluation owns the RHS cardinality.
	for _, condition := range statement.Conditions {
		if condition.Kind == parser.ConditionSubqueryLookup {
			source, column := resolveColumn(condition.Column)
			appendLookupEqualityColumn(localInput(source, condition.QueryBlockID), column)
		}
	}
	for _, order := range statement.OrderBy {
		source, column := resolveColumn(order.Column)
		input := localInput(source, order.Column.QueryBlockID)
		if input == nil {
			continue
		}
		input.OrderColumns = append(input.OrderColumns, IndexColumn{
			Name: column, Direction: SortDirection(order.Direction), Nulls: NullOrdering(order.Nulls),
		})
	}
	for _, projection := range statement.ProjectionColumns {
		source, column := resolveColumn(projection)
		input := inputFor(source)
		if input != nil {
			input.ProjectionColumns = append(input.ProjectionColumns, column)
		}
	}

	candidatesByOID := make(map[uint32][]IndexCandidate)
	for source, input := range inputs {
		if explore {
			candidates := generateIndexAlternatives(*input)
			for i := range candidates {
				candidates[i].sources = []parser.RelationRef{source.occurrence}
			}
			candidatesByOID[source.oid] = append(candidatesByOID[source.oid], candidates...)
		} else {
			candidatesByOID[source.oid] = GenerateIndexCandidates(*input)
		}
	}
	oids := make([]uint32, 0, len(candidatesByOID))
	for oid := range candidatesByOID {
		oids = append(oids, oid)
	}
	sort.Slice(oids, func(i, j int) bool { return oids[i] < oids[j] })
	result := make([]RelationCandidates, 0, len(oids))
	for _, oid := range oids {
		candidates := candidatesByOID[oid]
		SortIndexCandidates(candidates)
		if explore {
			candidates = mergeIndexAlternatives(candidates)
		}
		if len(candidates) == 0 {
			continue
		}
		result = append(result, RelationCandidates{Relation: relationByOID[oid], Candidates: candidates})
	}
	return result
}

func appendLookupEqualityColumn(input *RecommendationInput, column string) {
	if input == nil || column == "" {
		return
	}
	input.LookupEqualityColumns = append(input.LookupEqualityColumns, column)
}

func recommendationInputForRelation(relation *pgdb.Relation) RecommendationInput {
	input := RecommendationInput{Table: TableModel{Schema: relation.Schema, Name: relation.Name}}
	statsByColumn := make(map[string]pgdb.ColumnStatistics, len(relation.Statistics))
	for _, statistic := range relation.Statistics {
		statsByColumn[statistic.Column] = statistic
	}
	for _, column := range relation.Columns {
		statistics := statsByColumn[column.Name]
		input.Table.Columns = append(input.Table.Columns, ColumnModel{
			Name: column.Name, Type: column.TypeName, NDistinct: statistics.NDistinct, AverageWidth: statistics.AverageWidth, Collation: column.CollationName,
		})
	}
	for _, existing := range relation.Indexes {
		index := IndexModel{
			Name: existing.Name, AccessMethod: AccessMethod(existing.AccessMethod), Valid: existing.Valid && existing.Ready && existing.Live,
			Include: append([]string(nil), existing.IncludeColumns...), Predicate: existing.Predicate, Expression: existing.Expression,
			OperatorClasses: append([]string(nil), existing.OperatorClasses...), Collations: append([]string(nil), existing.Collations...),
		}
		for i, name := range existing.KeyColumns {
			column := IndexColumn{Name: name}
			if i < len(existing.Directions) {
				column.Direction = SortDirection(existing.Directions[i])
			}
			if i < len(existing.NullOrdering) {
				column.Nulls = NullOrdering(existing.NullOrdering[i])
			}
			index.Keys = append(index.Keys, column)
		}
		input.Table.ExistingIndexes = append(input.Table.ExistingIndexes, index)
	}
	return input
}

func appendPredicateColumn(input *RecommendationInput, column string, kind parser.PredicateKind) {
	if input == nil || column == "" {
		return
	}
	switch kind {
	case parser.PredicateEquality:
		input.EqualityColumns = append(input.EqualityColumns, column)
	case parser.PredicateRange:
		input.RangeColumns = append(input.RangeColumns, column)
	}
}
