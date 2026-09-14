package optimizer

import (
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
	if statement == nil || bound == nil {
		return nil
	}
	relationByOID := make(map[uint32]*pgdb.Relation, len(relations))
	for _, relation := range relations {
		if relation != nil {
			relationByOID[relation.OID] = relation
		}
	}
	aliases := make(map[int]map[string]uint32)
	physicalOIDs := make(map[int]map[uint32]struct{})
	for _, binding := range bound.Relations {
		if binding.IsCTE || binding.OID == 0 {
			continue
		}
		blockID := binding.Reference.QueryBlockID
		if aliases[blockID] == nil {
			aliases[blockID] = make(map[string]uint32)
		}
		if physicalOIDs[blockID] == nil {
			physicalOIDs[blockID] = make(map[uint32]struct{})
		}
		physicalOIDs[blockID][binding.OID] = struct{}{}
		if binding.Reference.Alias.Value != "" {
			aliases[blockID][binding.Reference.Alias.Value] = binding.OID
		} else {
			aliases[blockID][binding.Reference.Name.Value] = binding.OID
		}
	}
	parents := make(map[int]int, len(statement.QueryBlocks))
	for _, block := range statement.QueryBlocks {
		parents[block.ID] = block.ParentID
	}
	if len(parents) == 0 {
		parents[0] = -1
	}
	inputs := make(map[uint32]*RecommendationInput)
	inputFor := func(oid uint32) *RecommendationInput {
		if oid == 0 {
			return nil
		}
		if existing := inputs[oid]; existing != nil {
			return existing
		}
		relation := relationByOID[oid]
		if relation == nil {
			return nil
		}
		input := recommendationInputForRelation(relation)
		inputs[oid] = &input
		return &input
	}
	resolveColumn := func(column parser.ColumnReference) uint32 {
		for block := column.QueryBlockID; block >= 0; {
			if column.Relation.Value != "" {
				if oid := aliases[block][column.Relation.Value]; oid != 0 {
					return oid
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
	for _, predicate := range statement.Predicates {
		left := inputFor(resolveColumn(predicate.Column))
		if predicate.ColumnComparison && predicate.Kind == parser.PredicateEquality {
			appendLookupEqualityColumn(left, predicate.Column.Column.Value)
			appendLookupEqualityColumn(inputFor(resolveColumn(predicate.RightColumn)), predicate.RightColumn.Column.Value)
			continue
		}
		appendPredicateColumn(left, predicate.Column.Column.Value, predicate.Kind)
		if predicate.ColumnComparison {
			appendPredicateColumn(inputFor(resolveColumn(predicate.RightColumn)), predicate.RightColumn.Column.Value, predicate.Kind)
		}
	}
	for _, order := range statement.OrderBy {
		input := inputFor(resolveColumn(order.Column))
		if input == nil {
			continue
		}
		input.OrderColumns = append(input.OrderColumns, IndexColumn{
			Name: order.Column.Column.Value, Direction: SortDirection(order.Direction), Nulls: NullOrdering(order.Nulls),
		})
	}
	for _, projection := range statement.ProjectionColumns {
		input := inputFor(resolveColumn(projection))
		if input != nil {
			input.ProjectionColumns = append(input.ProjectionColumns, projection.Column.Value)
		}
	}

	oids := make([]uint32, 0, len(inputs))
	for oid := range inputs {
		oids = append(oids, oid)
	}
	sort.Slice(oids, func(i, j int) bool { return oids[i] < oids[j] })
	result := make([]RelationCandidates, 0, len(oids))
	for _, oid := range oids {
		candidates := GenerateIndexCandidates(*inputs[oid])
		SortIndexCandidates(candidates)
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
