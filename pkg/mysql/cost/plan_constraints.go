package cost

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// IndexUseScope identifies the optimizer phase affected by an index hint.
// MySQL maintains independent index sets for row access/JOIN, ORDER BY, and
// GROUP BY. An index hint without an explicit FOR clause applies to all three.
type IndexUseScope string

const (
	IndexScopeJoin    IndexUseScope = "JOIN"
	IndexScopeOrderBy IndexUseScope = "ORDER_BY"
	IndexScopeGroupBy IndexUseScope = "GROUP_BY"
)

// IndexHintConstraint is a stable, query-local representation of one parsed
// table index hint. RelationKey identifies a table reference rather than a
// physical table, so aliases in self-joins may carry different constraints.
type IndexHintConstraint struct {
	ID          string
	RelationKey string
	HintType    parser.IndexHintType
	HintScope   parser.IndexHintScope
	IndexNames  []string
}

// PlanConstraints contains query-level optimizer constraints. It is separate
// from PhysicalDesign because IGNORE/FORCE changes plan legality, not the
// indexes physically present on a table.
type PlanConstraints struct {
	IndexHints []IndexHintConstraint
}

// ResolvedIndexConstraint is the effective index set for one relation/scope
// under one physical design.
type ResolvedIndexConstraint struct {
	Indexes     []*db.VirtualIndex
	Force       bool
	Constrained bool
	Warnings    []string
	RelationKey string
	Scope       IndexUseScope
}

// BuildPlanConstraints collects all parsed table index hints from the virtual
// query tree. The returned object is immutable by convention; scenario search
// uses WithoutHints to derive independent variants.
func BuildPlanConstraints(root *explain.VirtualTable) *PlanConstraints {
	constraints := &PlanConstraints{}
	if root == nil {
		return constraints
	}
	seen := make(map[string]bool)
	root.Walk(func(table *explain.VirtualTable) bool {
		if table == nil || len(table.IndexHints) == 0 {
			return true
		}
		for ordinal, hint := range table.IndexHints {
			if hint == nil {
				continue
			}
			constraint := NewIndexHintConstraint(table, ordinal, hint)
			if seen[constraint.ID] {
				continue
			}
			seen[constraint.ID] = true
			constraints.IndexHints = append(constraints.IndexHints, constraint)
		}
		return true
	})
	return constraints
}

// NewIndexHintConstraint builds the same stable representation used by
// BuildPlanConstraints for a single table-local hint.
func NewIndexHintConstraint(table *explain.VirtualTable, ordinal int,
	hint *parser.IndexHint) IndexHintConstraint {
	if hint == nil {
		return IndexHintConstraint{}
	}
	relationKey := VirtualRelationKey(table)
	names := make([]string, 0, len(hint.IndexNames))
	for _, name := range hint.IndexNames {
		if normalized := name.L; normalized != "" {
			names = append(names, normalized)
		}
	}
	return IndexHintConstraint{
		ID:          indexHintConstraintID(relationKey, ordinal, hint.HintType, hint.HintScope, names),
		RelationKey: relationKey, HintType: hint.HintType, HintScope: hint.HintScope, IndexNames: names,
	}
}

// VirtualRelationKey returns a stable identity for a physical table reference
// within one parsed statement. Source position separates self-join aliases and
// repeated table references in nested query blocks.
func VirtualRelationKey(table *explain.VirtualTable) string {
	if table == nil {
		return ""
	}
	position := -1
	if table.TableName != nil {
		position = table.TableName.OriginTextPosition()
	}
	key := physicalRelationKey(table)
	if key.Table == "" {
		key = explain.RelationKey{Database: table.GetSchemaL(), Table: table.GetRealNameL()}
	}
	return strings.Join([]string{
		strconv.Itoa(position),
		key.Encode(),
		table.GetNameL(),
	}, ":")
}

func indexHintConstraintID(relationKey string, ordinal int, hintType parser.IndexHintType,
	hintScope parser.IndexHintScope, names []string) string {
	text := fmt.Sprintf("%s|%d|%d|%d|%s", relationKey, ordinal, hintType, hintScope, strings.Join(names, ","))
	sum := sha256.Sum256([]byte(text))
	return "hint_" + hex.EncodeToString(sum[:8])
}

func (p *PlanConstraints) Clone() *PlanConstraints {
	clone := &PlanConstraints{}
	if p == nil {
		return clone
	}
	clone.IndexHints = make([]IndexHintConstraint, len(p.IndexHints))
	for i, hint := range p.IndexHints {
		clone.IndexHints[i] = hint
		clone.IndexHints[i].IndexNames = append([]string(nil), hint.IndexNames...)
	}
	return clone
}

// WithoutHints derives a scenario with the named source hints removed. The
// remaining hints are resolved from scratch so USE/FORCE/IGNORE union and
// subtraction semantics remain correct.
func (p *PlanConstraints) WithoutHints(ids ...string) *PlanConstraints {
	remove := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id != "" {
			remove[id] = true
		}
	}
	result := &PlanConstraints{}
	if p == nil {
		return result
	}
	for _, hint := range p.IndexHints {
		if remove[hint.ID] {
			continue
		}
		copyHint := hint
		copyHint.IndexNames = append([]string(nil), hint.IndexNames...)
		result.IndexHints = append(result.IndexHints, copyHint)
	}
	return result
}

func (p *PlanConstraints) HasHint(id string) bool {
	if p == nil || id == "" {
		return false
	}
	for _, hint := range p.IndexHints {
		if hint.ID == id {
			return true
		}
	}
	return false
}

func (p *PlanConstraints) Fingerprint() string {
	if p == nil || len(p.IndexHints) == 0 {
		return ""
	}
	parts := make([]string, 0, len(p.IndexHints))
	for _, hint := range p.IndexHints {
		parts = append(parts, fmt.Sprintf("%s:%s:%d:%d:%s", hint.ID, hint.RelationKey,
			hint.HintType, hint.HintScope, strings.Join(hint.IndexNames, ",")))
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, ";")))
	return hex.EncodeToString(sum[:])
}

// ResolveIndexes applies MySQL's per-scope hint rules to the indexes physically
// available in a scenario. USE/FORCE lists are unioned first and IGNORE is then
// subtracted. Index names support PRIMARY and unambiguous prefixes.
func (p *PlanConstraints) ResolveIndexes(table *explain.VirtualTable, scope IndexUseScope,
	indexes []*db.VirtualIndex) (ResolvedIndexConstraint, error) {
	result := ResolvedIndexConstraint{
		Indexes: append([]*db.VirtualIndex(nil), indexes...), RelationKey: VirtualRelationKey(table), Scope: scope,
	}
	if p == nil || table == nil || len(p.IndexHints) == 0 {
		return result, nil
	}

	var useNames, forceNames, ignoreNames []string
	hasUse, hasForce := false, false
	for _, hint := range p.IndexHints {
		if hint.RelationKey != result.RelationKey || !indexHintAppliesToScope(hint, scope) {
			continue
		}
		result.Constrained = true
		hintType := hint.HintType
		if hintType == parser.IndexHintOrderIndex {
			hintType = parser.IndexHintForce
		}
		if hintType == parser.IndexHintNoOrderIndex {
			hintType = parser.IndexHintIgnore
		}
		switch hintType {
		case parser.IndexHintUse:
			hasUse = true
			useNames = append(useNames, hint.IndexNames...)
		case parser.IndexHintForce:
			hasForce = true
			forceNames = append(forceNames, hint.IndexNames...)
			result.Force = true
		case parser.IndexHintIgnore:
			ignoreNames = append(ignoreNames, hint.IndexNames...)
		}
	}
	if !result.Constrained {
		return result, nil
	}
	if hasUse && hasForce {
		return result, fmt.Errorf("relation %s mixes USE INDEX and FORCE INDEX for %s", result.RelationKey, scope)
	}

	allowed := make(map[string]bool)
	hasPositiveList := hasUse || hasForce
	positiveNames := useNames
	if hasForce {
		positiveNames = forceNames
	}
	if hasPositiveList {
		resolved, warnings, err := resolveHintIndexNames(positiveNames, indexes)
		if err != nil {
			return result, err
		}
		result.Warnings = append(result.Warnings, warnings...)
		for _, index := range resolved {
			allowed[strings.ToLower(index.Name)] = true
		}
	}
	ignored := make(map[string]bool)
	if len(ignoreNames) > 0 {
		resolved, warnings, err := resolveHintIndexNames(ignoreNames, indexes)
		if err != nil {
			return result, err
		}
		result.Warnings = append(result.Warnings, warnings...)
		for _, index := range resolved {
			ignored[strings.ToLower(index.Name)] = true
		}
	}

	filtered := make([]*db.VirtualIndex, 0, len(indexes))
	for _, index := range indexes {
		if index == nil {
			continue
		}
		name := strings.ToLower(index.Name)
		if hasPositiveList && !allowed[name] {
			continue
		}
		if ignored[name] {
			continue
		}
		filtered = append(filtered, index)
	}
	result.Indexes = filtered
	return result, nil
}

func indexHintAppliesToScope(hint IndexHintConstraint, scope IndexUseScope) bool {
	if hint.HintType == parser.IndexHintOrderIndex || hint.HintType == parser.IndexHintNoOrderIndex {
		return scope == IndexScopeOrderBy
	}
	switch hint.HintScope {
	case parser.IndexHintForJoin:
		return scope == IndexScopeJoin
	case parser.IndexHintForOrderBy:
		return scope == IndexScopeOrderBy
	case parser.IndexHintForGroupBy:
		return scope == IndexScopeGroupBy
	default:
		// IndexHintForScan is the parser representation of an omitted FOR
		// clause and therefore applies to every optimizer phase.
		return true
	}
}

func resolveHintIndexNames(names []string, indexes []*db.VirtualIndex) ([]*db.VirtualIndex, []string, error) {
	result := make([]*db.VirtualIndex, 0, len(names))
	seen := make(map[string]bool)
	var warnings []string
	for _, rawName := range names {
		name := strings.ToLower(strings.TrimSpace(rawName))
		if name == "" {
			continue
		}
		var exact []*db.VirtualIndex
		for _, index := range indexes {
			if index != nil && strings.EqualFold(index.Name, name) {
				exact = append(exact, index)
			}
		}
		matches := exact
		if len(matches) == 0 {
			for _, index := range indexes {
				if index != nil && strings.HasPrefix(strings.ToLower(index.Name), name) {
					matches = append(matches, index)
				}
			}
		}
		if len(matches) == 0 {
			return nil, warnings, fmt.Errorf("hint index %s does not exist in the current physical design", rawName)
		}
		if len(matches) > 1 {
			return nil, warnings, fmt.Errorf("hint index prefix %s is ambiguous in the current physical design", rawName)
		}
		key := strings.ToLower(matches[0].Name)
		if seen[key] {
			continue
		}
		seen[key] = true
		result = append(result, matches[0])
	}
	return result, warnings, nil
}

func resolveScenarioIndexes(design *PhysicalDesign, table *explain.VirtualTable, scope IndexUseScope,
	constraints *PlanConstraints) (ResolvedIndexConstraint, error) {
	var indexes []*db.VirtualIndex
	if design != nil && table != nil {
		indexes = design.AvailableIndexes(physicalRelationKey(table))
	}
	if constraints == nil {
		return ResolvedIndexConstraint{
			Indexes: append([]*db.VirtualIndex(nil), indexes...), RelationKey: VirtualRelationKey(table), Scope: scope,
		}, nil
	}
	return constraints.ResolveIndexes(table, scope, indexes)
}

func resolveLogicalTableIndexes(design *PhysicalDesign, table *LogicalTable, scope IndexUseScope,
	constraints *PlanConstraints) (ResolvedIndexConstraint, error) {
	if table == nil {
		return ResolvedIndexConstraint{Scope: scope}, nil
	}
	if table.Node != nil {
		return resolveScenarioIndexes(design, table.Node, scope, constraints)
	}
	var indexes []*db.VirtualIndex
	if design != nil {
		indexes = design.AvailableIndexes(logicalRelationKey(table))
	}
	return ResolvedIndexConstraint{Indexes: indexes, Scope: scope}, nil
}

func indexAllowedForScope(design *PhysicalDesign, table *explain.VirtualTable, scope IndexUseScope,
	constraints *PlanConstraints, indexName string) bool {
	resolved, err := resolveScenarioIndexes(design, table, scope, constraints)
	if err != nil {
		return false
	}
	for _, index := range resolved.Indexes {
		if index != nil && strings.EqualFold(index.Name, indexName) {
			return true
		}
	}
	return false
}

func validatePlanConstraints(root *explain.VirtualTable, design *PhysicalDesign, constraints *PlanConstraints) error {
	if root == nil || constraints == nil || len(constraints.IndexHints) == 0 {
		return nil
	}
	var validationErr error
	root.Walk(func(table *explain.VirtualTable) bool {
		if table == nil || len(table.IndexHints) == 0 {
			return true
		}
		for _, scope := range []IndexUseScope{IndexScopeJoin, IndexScopeOrderBy, IndexScopeGroupBy} {
			if _, err := resolveScenarioIndexes(design, table, scope, constraints); err != nil {
				validationErr = err
				return false
			}
		}
		return true
	})
	return validationErr
}
