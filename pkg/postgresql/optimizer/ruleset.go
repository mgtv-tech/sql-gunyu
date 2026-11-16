package optimizer

import (
	"fmt"
	"sort"
)

// RuleDescriptor describes a selectable PostgreSQL rule or advice subrule.
// Requires states its actual minimum evidence, independently of its tags.
type RuleDescriptor struct {
	Name     string      `json:"name"`
	Parent   string      `json:"parent,omitempty"`
	Tags     []string    `json:"tags"`
	Requires Requirement `json:"requires"`
}

// RuleSet is an immutable-by-convention named selection of rule identifiers.
type RuleSet struct {
	Name  string   `json:"name"`
	Rules []string `json:"rules"`
}

// DefaultRuleCatalog returns independent descriptors in stable name order.
// Index recommendation is an Agent stage and is included explicitly.
func DefaultRuleCatalog() []RuleDescriptor {
	result := NewDefaultRegistry().Catalog()
	result = append(result, RuleDescriptor{Name: "PG.INDEX_RECOMMENDATION", Tags: []string{"dynamic", "index", "plan"}, Requires: RequiresBoth})
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

// Catalog returns independent selectable parent/check descriptors and their
// actual dependencies. Ordinary advice subrules retain their parent dependency.
func (registry *Registry) Catalog() []RuleDescriptor {
	if registry == nil || registry.validationError != nil {
		return nil
	}
	var result []RuleDescriptor
	parents := map[string]bool{}
	for _, rule := range registry.rules {
		tags := ruleCatalogTags(rule.Name(), rule.Requirements())
		parent := ruleParentName(rule)
		if check, ok := rule.(registeredRuleCheck); ok && !parents[parent] {
			result = append(result, RuleDescriptor{Name: parent, Tags: ruleCatalogTags(parent, check.parentRequires), Requires: check.parentRequires})
			parents[parent] = true
		}
		result = append(result, RuleDescriptor{Name: rule.Name(), Parent: parent, Tags: tags, Requires: rule.Requirements()})
		for _, name := range rule.SubRules() {
			result = append(result, RuleDescriptor{Name: name, Parent: rule.Name(), Tags: append([]string(nil), tags...), Requires: rule.Requirements()})
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

func ruleCatalogTags(name string, requirement Requirement) []string {
	var tags []string
	if requirement == RequiresAST {
		tags = []string{"static"}
	} else {
		tags = []string{"dynamic", "plan"}
	}
	switch name {
	case "PG.NULL_COMPARISON", "PG.SELECT_WITHOUT_WHERE", "PG.SELECT_WITHOUT_FILTER", "PG.NOT_IN_SUBQUERY_NULL_SEMANTICS", "PG.NOT_IN_LIST_CONTAINS_NULL":
		tags = append(tags, "safety")
	case "PG.DML_WITHOUT_WHERE", "PG.DML_AFFECTED_ROWS_EXCEEDS", "PG.ROW_LOCKING":
		tags = append(tags, "dml", "safety")
	case "PG.FORBIDDEN_FUNCTION":
		tags = append(tags, "safety", "style")
	case "PG.JOIN_COLUMN_WITHOUT_INDEX", "PG.JOIN_INDEX_COVERAGE", "PG.JOIN_COLUMN_TYPE_MISMATCH", "PG.COLLATION_MISMATCH", "PG.OR_DIFFERENT_RELATIONS":
		tags = append(tags, "index", "join")
	case "PG.CROSS_SCHEMA_JOIN":
		tags = append(tags, "join")
	case "PG.LEADING_WILDCARD_LIKE", "PG.PREDICATE_EXPRESSION", "PG.NEGATIVE_PREDICATE", "PG.PREDICATE_TYPE_MISMATCH", "PG.WHERE_COLUMN_WITHOUT_INDEX", "PG.COMPOSITE_INDEX_LEADING_COLUMN", "PG.INVALID_INDEX":
		tags = append(tags, "index")
	case "PG.LIKE_WITHOUT_WILDCARD", "PG.SELECT_STAR":
		tags = append(tags, "style")
	}
	sort.Strings(tags)
	return tags
}

// BuiltinRuleSet returns all, static, dynamic or plan (an alias of dynamic).
// Static selects syntax-only checks; dynamic includes catalog-dependent rules.
func BuiltinRuleSet(name string) (*RuleSet, error) {
	if name != "all" && name != "static" && name != "dynamic" && name != "plan" {
		return nil, fmt.Errorf("unknown builtin rule set %q", name)
	}
	set := &RuleSet{Name: name, Rules: []string{}}
	for _, descriptor := range DefaultRuleCatalog() {
		if descriptor.Parent != "" {
			continue
		}
		static := descriptor.Requires == RequiresAST
		if name == "all" || name == "static" && static || (name == "dynamic" || name == "plan") && !static {
			set.Rules = append(set.Rules, descriptor.Name)
		}
	}
	return set, nil
}
