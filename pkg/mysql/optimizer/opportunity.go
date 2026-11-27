package optimizer

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// OpportunityKind selects an implemented candidate evaluation path.
type OpportunityKind string

// OpportunityIndexDesign explores a physical index design without a diagnosis.
const OpportunityIndexDesign OpportunityKind = "INDEX_DESIGN"

// IssueIndexDesignImprovement is a post-evaluation, model-qualified finding.
const IssueIndexDesignImprovement IssueType = "INDEX_DESIGN_IMPROVEMENT"

// OpportunityTarget identifies the bound occurrence that motivated exploration.
type OpportunityTarget struct {
	Relation     RelationRef
	TableAlias   string
	QueryBlockID int
	PlanPath     string
	Clause       string
	ExprSQL      string
}

// OptimizationOpportunity contains screened suggestions, not a discovery Issue.
// Bound parser objects are borrowed read-only. Custom rules must supply a
// resolvable target; unknown bindings are rejected during candidate collection.
type OptimizationOpportunity struct {
	ID          string
	Kind        OpportunityKind
	Rule        string
	Source      AnalysisSource
	Target      OpportunityTarget
	ReasonCode  string
	ReasonRef   *MessageRef
	Suggestions []*Suggestion
	binding     opportunityBinding
}

type opportunityBinding struct {
	relationKey relation.Key
	sourceTable *explain.VirtualTable
}

type indexExplorationResult struct {
	Issues        []*Issue
	Opportunities []*OptimizationOpportunity
}

func newIndexOpportunity(table *explain.VirtualTable) *OptimizationOpportunity {
	key := relationKeyOf(table)
	database := table.RelationIdentity().DisplayDatabase
	if database == "" {
		database = key.Database
	}
	target := OpportunityTarget{Relation: RelationRef{Database: database, Table: table.GetRealNameO()},
		TableAlias: relationAlias(table), QueryBlockID: queryBlockID(table), Clause: "PLAN"}
	o := &OptimizationOpportunity{Kind: OpportunityIndexDesign, Rule: "table_index", Source: SourceExplain,
		Target: target, ReasonCode: "INDEX_DESIGN_EXPLORATION", binding: opportunityBinding{key, table}}
	o.ID = opportunityID(o)
	return o
}

func opportunityID(o *OptimizationOpportunity) string {
	t := o.Target
	return analysis.SemanticID("opportunity", string(o.Kind), o.Rule, t.Relation.Database, t.Relation.Table,
		strings.ToLower(t.TableAlias), strconv.Itoa(t.QueryBlockID), t.PlanPath, t.Clause, t.ExprSQL)
}

// Merge copies the collection rather than modifying a retained rule result.
// Physical keys and the complete action set participate in suggestion identity.
func mergeOpportunities(left, right []*OptimizationOpportunity) []*OptimizationOpportunity {
	byID := map[string]*OptimizationOpportunity{}
	seen := map[string]map[string]bool{}
	for _, list := range [][]*OptimizationOpportunity{left, right} {
		for _, o := range list {
			if o == nil || len(o.Suggestions) == 0 {
				continue
			}
			id := o.ID
			if id == "" {
				id = opportunityID(o)
			}
			copy := byID[id]
			if copy == nil {
				v := *o
				v.ID, v.Suggestions = id, nil
				copy = &v
				byID[id], seen[id] = copy, map[string]bool{}
			}
			for _, s := range o.Suggestions {
				if s == nil {
					continue
				}
				key := opportunitySuggestionKey(s)
				if seen[id][key] {
					continue
				}
				v := *s
				v.IssueID = ""
				copy.Suggestions = append(copy.Suggestions, &v)
				seen[id][key] = true
			}
		}
	}
	result := make([]*OptimizationOpportunity, 0, len(byID))
	for _, o := range byID {
		if len(o.Suggestions) == 0 {
			continue
		}
		sort.Slice(o.Suggestions, func(i, j int) bool {
			return opportunitySuggestionKey(o.Suggestions[i]) < opportunitySuggestionKey(o.Suggestions[j])
		})
		result = append(result, o)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

func opportunitySuggestionKey(s *Suggestion) string {
	encoded, _ := json.Marshal(struct {
		Index   *IndexSpec
		Columns []string
		Actions string
		Hints   []SuggestionHintChange
	}{s.Index, s.IndexColumns, s.ActionTypesKey(), s.HintChanges})
	return string(encoded)
}

func collectRuleOpportunities(results []*RuleResult) []*OptimizationOpportunity {
	var collected []*OptimizationOpportunity
	for _, result := range results {
		if result == nil {
			continue
		}
		for _, o := range result.Opportunities {
			if o == nil {
				continue
			}
			v := *o
			if v.Rule == "" {
				v.Rule = result.Rule
			}
			collected = append(collected, &v)
		}
	}
	return mergeOpportunities(nil, collected)
}

func opportunitySeverity(policy analysis.SeverityPolicy) analysis.Severity {
	if s, ok := policy.Overrides[string(IssueIndexDesignImprovement)]; ok {
		return s
	}
	if s, ok := policy.Overrides["table_index"]; ok {
		return s
	}
	return analysis.SeverityInfo
}

type evaluationOriginKind string

const (
	evaluationOriginIssue       evaluationOriginKind = "ISSUE"
	evaluationOriginOpportunity evaluationOriginKind = "OPPORTUNITY"
)

type evaluationOrigin struct {
	Kind            evaluationOriginKind
	ID              string
	Rule            string
	Target          OpportunityTarget
	binding         opportunityBinding
	opportunityKind OpportunityKind
	diagnosis       *Issue
}

type evaluationInput struct {
	Origin     evaluationOrigin
	Suggestion *Suggestion
}

func issueEvaluationOrigin(i *Issue) evaluationOrigin {
	return evaluationOrigin{Kind: evaluationOriginIssue, ID: i.ID, Rule: i.Rule,
		Target: OpportunityTarget{Relation: RelationRef{Database: i.Database, Table: i.Table}, TableAlias: i.TableAlias,
			QueryBlockID: i.QueryBlockID, PlanPath: i.PlanPath, Clause: i.Clause, ExprSQL: i.ExprSQL},
		binding: opportunityBinding{i.relationKey, i.sourceTable}, diagnosis: i}
}

func collectEvaluationInputs(issues []*Issue, opportunities []*OptimizationOpportunity) []evaluationInput {
	var inputs []evaluationInput
	for _, i := range issues {
		if i == nil {
			continue
		}
		origin := issueEvaluationOrigin(i)
		// A diagnosis without suggestions still supplies a candidate failure reason.
		if len(i.Suggestions) == 0 {
			inputs = append(inputs, evaluationInput{Origin: origin})
		}
		for _, s := range i.Suggestions {
			inputs = append(inputs, evaluationInput{origin, s})
		}
	}
	for _, o := range opportunities {
		if o == nil {
			continue
		}
		origin := evaluationOrigin{Kind: evaluationOriginOpportunity, ID: o.ID, Rule: o.Rule, Target: o.Target,
			binding: o.binding, opportunityKind: o.Kind}
		if origin.ID == "" {
			origin.ID = opportunityID(o)
		}
		for _, s := range o.Suggestions {
			if s != nil {
				inputs = append(inputs, evaluationInput{origin, s})
			}
		}
	}
	return inputs
}

func (o *evaluationOrigin) issueID() string {
	if o.Kind == evaluationOriginIssue {
		return o.ID
	}
	return ""
}

func (o *evaluationOrigin) reportID() string {
	if o.diagnosis != nil {
		return reportIssueID(o.diagnosis)
	}
	return o.ID
}

func (o *evaluationOrigin) isIndex() bool {
	return o.Kind == evaluationOriginOpportunity || (o.diagnosis != nil && o.diagnosis.Category == IssueCategoryIndex)
}

func (p *publicReportProjector) originTarget(o *evaluationOrigin) analysis.SQLTarget {
	if o.diagnosis != nil {
		return p.target(o.diagnosis)
	}
	t := o.Target
	block := ""
	if t.QueryBlockID != 0 {
		block = strconv.Itoa(t.QueryBlockID)
	}
	target := analysis.SQLTarget{Clause: t.Clause, QueryBlockID: block, Columns: []string{}, BindingStatus: "UNRESOLVED", Alias: t.TableAlias, PlanPath: t.PlanPath}
	if t.Relation.Database == "" || t.Relation.Table == "" {
		return target
	}
	p.addTableReference(t.Relation.Database, t.Relation.Table, t.TableAlias, block, t.PlanPath, "MAPPED")
	target.TableID = tableID(t.Relation.Database, t.Relation.Table)
	target.ReferenceID = referenceID(t.Relation.Database, t.Relation.Table, t.TableAlias, block, t.PlanPath)
	target.BindingStatus = "BOUND"
	return target
}

func opportunityUseKey(input evaluationInput) string {
	o := OptimizationOpportunity{Kind: input.Origin.opportunityKind, Rule: input.Origin.Rule, Target: input.Origin.Target}
	return opportunityID(&o) + ":" + input.Suggestion.ID + ":" + opportunitySuggestionKey(input.Suggestion)
}

func bindOpportunityOrigin(ctx *AnalyzeContext, origin *evaluationOrigin, suggestion *Suggestion) bool {
	target := origin.Target
	if target.Relation.Database == "" || target.Relation.Table == "" || target.TableAlias == "" || target.QueryBlockID <= 0 {
		return false
	}
	targetKey, resolved := ctx.relationKeyForName(target.Relation.Database, target.Relation.Table)
	if !resolved {
		return false
	}
	var bound *explain.VirtualTable
	for _, table := range ctx.physicalTables() {
		key := relationKeyOf(table)
		if key == targetKey &&
			relationAlias(table) == target.TableAlias && queryBlockID(table) == target.QueryBlockID {
			if bound != nil {
				return false
			}
			bound = table
		}
	}
	if bound == nil {
		return false
	}
	key, ok := ctx.relationKeyForName(suggestion.Database, suggestion.Table)
	if !ok || key != relationKeyOf(bound) {
		return false
	}
	origin.binding = opportunityBinding{key, bound}
	return true
}

// recordOpportunityUses binds a selected physical design to its originating
// occurrence while the complete binder tree is available. A plan without a
// query-block annotation is usable only when its relation/alias is unambiguous.
func recordOpportunityUses(ctx *AnalyzeContext, inputs []evaluationInput, state candidateOutcomeState) map[string]bool {
	uses := map[string]bool{}
	if ctx == nil || state.Search == nil || state.Search.BestPlan == nil {
		return uses
	}
	bySource := map[string]evaluationInput{}
	for _, input := range inputs {
		if input.Suggestion != nil && input.Origin.Kind == evaluationOriginOpportunity {
			bySource[input.Origin.ID+":"+input.Suggestion.ID] = input
		}
	}
	type accessIdentity struct {
		database, table, alias string
	}
	type occurrenceIdentity struct {
		accessIdentity
		queryBlockID int
	}
	accessKey := func(database, table, alias string) accessIdentity {
		return accessIdentity{database, table, strings.ToLower(alias)}
	}
	accesses := map[accessIdentity][]structuredPlanAccess{}
	for _, access := range collectStructuredPlanAccesses(state.Search.BestPlan.Root) {
		key := accessKey(access.Database, access.Table, access.Alias)
		accesses[key] = append(accesses[key], access)
	}
	// Keep global and block-specific counts separate from identifier contents.
	occurrences := map[accessIdentity]int{}
	blockOccurrences := map[occurrenceIdentity]int{}
	for _, table := range ctx.physicalTables() {
		relation := relationKeyOf(table)
		key := accessKey(relation.Database, relation.Table, relationAlias(table))
		occurrences[key]++
		blockOccurrences[occurrenceIdentity{key, queryBlockID(table)}]++
	}

	for _, candidate := range state.Recommended {
		if candidate == nil || candidate.Index == nil || !globalCandidateUsedByPlan(candidate, state.Search.BestPlan) {
			continue
		}
		for _, source := range candidate.Sources {
			input, ok := bySource[source.OpportunityID+":"+source.SuggestionID]
			if !ok {
				continue
			}
			target := input.Origin.Target
			key := accessKey(candidate.Database, candidate.Table, target.TableAlias)
			for _, access := range accesses[key] {
				if access.Database != candidate.Database || access.Table != candidate.Table || !strings.EqualFold(access.Alias, target.TableAlias) {
					continue
				}
				if access.QueryBlockID != 0 && access.QueryBlockID != target.QueryBlockID {
					continue
				}
				matches := occurrences[key]
				if access.QueryBlockID != 0 {
					matches = blockOccurrences[occurrenceIdentity{key, access.QueryBlockID}]
				}
				if matches != 1 {
					continue
				}
				if indexNameInAccess(access.Indexes, candidate.Index.Name) {
					uses[opportunityUseKey(input)] = true
				}
			}
		}
	}
	return uses
}

// The current physical backend models ordinary ascending, non-unique BTREE keys.
// Reject unsupported properties instead of silently costing a different design.
func supportedPhysicalIndexSuggestion(s *Suggestion) bool {
	if s.Index == nil {
		return true
	}
	index := s.Index
	if index.Unique || (index.Method != "" && !strings.EqualFold(index.Method, "BTREE")) {
		return false
	}
	if len(index.KeyParts) != len(s.IndexColumns) {
		return false
	}
	for i, key := range index.KeyParts {
		if key.Expression != "" || key.Descending || key.PrefixLength != 0 || !strings.EqualFold(key.Column, s.IndexColumns[i]) {
			return false
		}
	}
	return true
}
