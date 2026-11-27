package optimizer

import (
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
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
// each proven SELECT relation occurrence, including paths through inline CTEs.
// Identical physical designs are merged before evaluation.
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
	path       string
}

type predicateDesignSource struct {
	column string
	source analysis.PredicateSource
}

type recommendationEvidence struct {
	predicates []predicateDesignSource
	RecommendationInput
	producer    *recommendationEvidence
	hasConsumer bool
	orderBlock  int
}

func (e *recommendationEvidence) designInput() RecommendationInput {
	input := e.RecommendationInput
	if e.producer == nil {
		return input
	}
	// A consumer inherits predicates from its producer. Explicit projection
	// and ordering evidence comes from the closest scope that supplies it.
	input.LookupEqualityColumns = nil
	input.EqualityColumns = nil
	input.RangeColumns = nil
	for parent := e; parent != nil; parent = parent.producer {
		input.LookupEqualityColumns = append(input.LookupEqualityColumns, parent.LookupEqualityColumns...)
		input.EqualityColumns = append(input.EqualityColumns, parent.EqualityColumns...)
		input.RangeColumns = append(input.RangeColumns, parent.RangeColumns...)
		if len(input.ProjectionColumns) == 0 {
			input.ProjectionColumns = parent.ProjectionColumns
		}
		if len(input.OrderColumns) == 0 {
			input.OrderColumns = parent.OrderColumns
		}
	}
	return input
}

func statementIndexCandidates(statement *parser.Statement, bound *parser.BoundStatement, relations []*pgdb.Relation, explore bool) []RelationCandidates {
	if statement == nil || bound == nil {
		return nil
	}
	explore = explore && statement.Kind == parser.StatementSelect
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
	inputs := make(map[recommendationSource]*recommendationEvidence)
	catalogInputs := make(map[uint32]RecommendationInput)
	var inputFor func(recommendationSource) *recommendationEvidence
	inputFor = func(source recommendationSource) *recommendationEvidence {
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
		evidence := &recommendationEvidence{RecommendationInput: input}
		inputs[source] = evidence
		if source.path != "" {
			source.path = source.path[:strings.LastIndexByte(source.path, '/')]
			evidence.producer = inputFor(source)
			evidence.producer.hasConsumer = true
		}
		return evidence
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
	resolveColumn := func(column parser.ColumnReference) (recommendationSource, string, bool) {
		if useProvenance {
			var origin parser.ColumnOrigin
			var proven bool
			if explore {
				origin, proven = statement.DirectColumnOrigin(column)
			} else {
				origin.Physical, proven = statement.DirectColumnProvenance(column)
			}
			if !proven {
				return recommendationSource{}, "", false
			}
			physical := origin.Physical
			source := references[recommendationReference{physical.QueryBlockID, physical.Schema.Value, physical.Relation.Value}]
			var path []byte
			for _, ref := range origin.CTEPath {
				path = append(path, '/')
				path = strconv.AppendInt(path, int64(ref.QueryBlockID), 10)
				path = append(path, '@')
				path = strconv.AppendInt(path, int64(ref.Location.StartOffset), 10)
			}
			source.path = string(path)
			return source, physical.Column.Value, origin.Correlated
		}
		return recommendationSource{oid: resolveDirectColumn(column)}, column.Column.Value, false
	}
	localInput := func(source recommendationSource, correlated bool) *RecommendationInput {
		// A correlated outer value supplies a parameter to the inner lookup.
		// The inner predicate does not set a search key for the outer access.
		if !correlated {
			if evidence := inputFor(source); evidence != nil {
				return &evidence.RecommendationInput
			}
		}
		return nil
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
		leftSource, leftColumn, leftCorrelated := resolveColumn(predicate.Column)
		rightSource, rightColumn, rightCorrelated := resolveColumn(predicate.RightColumn)
		if explore && predicate.ColumnComparison &&
			(leftSource.oid == 0 || rightSource.oid == 0 || leftSource == rightSource) {
			continue
		}
		left := localInput(leftSource, leftCorrelated)
		if predicate.ColumnComparison && predicate.Kind == parser.PredicateEquality {
			appendLookupEqualityColumn(left, leftColumn)
			appendLookupEqualityColumn(localInput(rightSource, rightCorrelated), rightColumn)
			continue
		}
		appendPredicateColumn(left, leftColumn, predicate.Kind)
		if predicate.ColumnComparison {
			appendPredicateColumn(localInput(rightSource, rightCorrelated), rightColumn, predicate.Kind)
		}
	}
	// Positive subquery membership is a lookup opportunity, with no literal
	// value/count evidence. Cost evaluation owns the RHS cardinality.
	for _, condition := range statement.Conditions {
		if condition.Kind == parser.ConditionSubqueryLookup {
			source, column, correlated := resolveColumn(condition.Column)
			appendLookupEqualityColumn(localInput(source, correlated), column)
		}
	}
	for _, order := range statement.OrderBy {
		source, column, correlated := resolveColumn(order.Column)
		if correlated {
			continue
		}
		input := inputFor(source)
		if input == nil {
			continue
		}
		if explore && input.orderBlock != order.Column.QueryBlockID {
			// Only one ORDER BY applies to the access pattern. When a
			// projection is flattened, prefer the outermost clause.
			if len(input.OrderColumns) != 0 && input.orderBlock < order.Column.QueryBlockID {
				continue
			}
			input.OrderColumns = nil
			input.orderBlock = order.Column.QueryBlockID
		}
		input.OrderColumns = append(input.OrderColumns, IndexColumn{
			Name: column, Direction: SortDirection(order.Direction), Nulls: NullOrdering(order.Nulls),
		})
	}
	for _, projection := range statement.ProjectionColumns {
		source, column, _ := resolveColumn(projection)
		input := inputFor(source)
		if input != nil {
			input.ProjectionColumns = append(input.ProjectionColumns, column)
		}
	}

	// Record original Boolean branch membership once. Only direct search-key
	// conditions already admitted by the generator can become design sources.
	if explore {
		for ci, clause := range statement.PredicateClauses() {
			if !clause.Complete {
				continue
			}
			for bi, branch := range clause.Branches {
				for _, atom := range branch {
					for _, ref := range atom.Columns {
						if _, ok := indexable[ref.Location.StartOffset]; !ok {
							continue
						}
						source, column, correlated := resolveColumn(ref)
						if correlated {
							continue
						}
						evidence := inputs[source]
						if evidence == nil {
							continue
						}
						evidence.predicates = append(evidence.predicates, predicateDesignSource{column, analysis.PredicateSource{
							QueryBlockID: "qb:" + strconv.Itoa(ref.QueryBlockID), Clause: clause.Clause, ClauseOrdinal: ci, BranchOrdinal: bi, Location: *analysisLocation(ref.Location),
						}})
					}
				}
			}
		}
	}
	candidatesByOID := make(map[uint32][]IndexCandidate)
	for source, evidence := range inputs {
		if explore {
			if evidence.hasConsumer {
				continue
			}
			candidates := generateIndexAlternatives(evidence.designInput())
			for i := range candidates {
				var predicates []analysis.PredicateSource
				for parent := evidence; parent != nil; parent = parent.producer {
					for _, predicate := range parent.predicates {
						if slices.ContainsFunc(candidates[i].Design.Keys, func(key IndexColumn) bool { return key.Name == predicate.column }) && !slices.Contains(predicates, predicate.source) {
							predicates = append(predicates, predicate.source)
						}
					}
				}
				candidates[i].sources = []IndexCandidateSource{{Reference: source.occurrence, OccurrencePath: source.path, PredicateSources: predicates}}
			}
			candidatesByOID[source.oid] = append(candidatesByOID[source.oid], candidates...)
		} else {
			candidatesByOID[source.oid] = GenerateIndexCandidates(evidence.RecommendationInput)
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
