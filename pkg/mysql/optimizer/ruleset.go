package optimizer

import (
	"fmt"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

type StatementClass string

const (
	StatementClassDQL StatementClass = "DQL"
	StatementClassDML StatementClass = "DML"
	StatementClassDDL StatementClass = "DDL"
)

type RuleDescriptor struct {
	Name             string            `json:"name"`
	Parent           string            `json:"parent"`
	Category         IssueCategory     `json:"category"`
	Tags             []string          `json:"tags"`
	StatementClasses []StatementClass  `json:"statement_classes"`
	DefaultSeverity  analysis.Severity `json:"default_severity"`
	Source           AnalysisSource    `json:"source"`
	Requires         AnalyzerRequires  `json:"requires"`
	IssueTypes       []IssueType       `json:"issue_types"`
}
type RuleFilter struct {
	Names            []string
	ExcludeNames     []string
	Categories       []IssueCategory
	Tags             []string
	StatementClasses []StatementClass
	Severities       []analysis.Severity
	MinSeverity      *analysis.Severity
	Sources          []AnalysisSource
	Requires         AnalyzerRequires
}
type RuleSet struct {
	Name        string   `json:"name,omitempty"`
	Description string   `json:"description,omitempty"`
	Rules       []string `json:"rules"`
}

func DefaultRuleCatalog() []RuleDescriptor {
	var out []RuleDescriptor
	for _, r := range DefaultRegistry().executableRules() {
		registered := registerChecks(r)
		for _, sub := range r.SubRules() {
			p := r.Name()
			req := registered.requirements[p+"."+sub]
			src := SourceExplain
			// Preserve legacy source groups; dependencies determine execution.
			if r.Requires() == RequiresAST {
				src = SourceAST
			}
			cat := IssueCategorySQLStyle
			switch p {
			case "table_index":
				cat = IssueCategoryIndex
			case "join", "join_static":
				cat = IssueCategoryJoin
			case "sort_group", "groupby_orderby":
				cat = IssueCategorySortGrp
			case "subquery", "cte":
				cat = IssueCategorySubquery
			case "dml":
				cat = IssueCategoryDML
			case "where_audit":
				cat = IssueCategoryIndex
			}
			tags := []string{strings.TrimSuffix(p, "_static")}
			if p == "table_index" || p == "where_audit" {
				tags = []string{"index"}
			}
			if p == "join" || p == "join_static" {
				tags = []string{"join"}
			}
			if p == "sql_style" {
				tags = []string{"style"}
			}
			if p == "dml" {
				tags = []string{"dml", "safety"}
			}
			if p == "groupby_orderby" || p == "sort_group" {
				tags = []string{"sort"}
			}
			if p == "cte" || p == "subquery" {
				tags = []string{"subquery"}
			}
			if src == SourceExplain {
				tags = append(tags, "plan")
			}
			// Tags are declared at sub-rule granularity. Keep the controlled
			// vocabulary here so filtering remains deterministic and typo-safe.
			switch p + "." + sub {
			case "where_audit.no_where":
				tags = []string{"safety"}
			case "where_audit.like_fuzzy_match", "where_audit.op_on_column", "where_audit.index_invalid_not", "where_audit.index_invalid_op", "where_audit.check_has_index", "where_audit.check_index_val_type", "where_audit.combine_index_leftmost":
				tags = []string{"index"}
			case "where_audit.like_no_wildcard":
				tags = []string{"style"}
			case "where_audit.compare_null":
				tags = []string{"safety"}
			case "where_audit.or_diff_table":
				tags = []string{"index", "join"}
			case "join_static.on_not_index":
				tags = []string{"join", "index"}
			case "join_static.on_col_type", "join_static.on_col_charset":
				tags = []string{"join", "index"}
			case "join.no_index", "join.full_scan":
				tags = []string{"join", "index", "plan"}
			case "sql_style.forbid_func":
				tags = []string{"style", "safety"}
			case "dml.update_delete_no_where":
				tags = []string{"dml", "safety"}
			case "dml.lock_update":
				tags = []string{"dml", "safety"}
			}
			classes := []StatementClass{StatementClassDQL}
			if p == "dml" {
				classes = []StatementClass{StatementClassDML}
			}
			if p == "where_audit" || p == "join_static" || p == "table_index" || p == "join" {
				classes = []StatementClass{StatementClassDQL, StatementClassDML}
			}
			out = append(out, RuleDescriptor{Name: p + "." + sub, Parent: p, Category: cat, Tags: tags, StatementClasses: classes, DefaultSeverity: analysis.SeverityWarning, Source: src, Requires: req})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func FilterRules(c []RuleDescriptor, f RuleFilter) ([]RuleDescriptor, error) {
	if f.MinSeverity != nil && len(f.Severities) > 0 {
		return nil, fmt.Errorf("severities and min severity are mutually exclusive")
	}
	by := map[string]RuleDescriptor{}
	parents := map[string]bool{}
	for _, d := range c {
		by[d.Name] = d
		parents[d.Parent] = true
	}
	expand := func(ns []string) (map[string]bool, error) {
		m := map[string]bool{}
		for _, n := range ns {
			if d, ok := by[n]; ok {
				m[d.Name] = true
				continue
			}
			if parents[n] {
				for _, d := range c {
					if d.Parent == n {
						m[d.Name] = true
					}
				}
				continue
			}
			return nil, fmt.Errorf("unknown rule %q", n)
		}
		return m, nil
	}
	names, err := expand(f.Names)
	if err != nil {
		return nil, err
	}
	ex, err := expand(f.ExcludeNames)
	if err != nil {
		return nil, err
	}
	var out []RuleDescriptor
	for _, d := range c {
		if len(names) > 0 && !names[d.Name] {
			continue
		}
		if ex[d.Name] {
			continue
		}
		if len(f.Categories) > 0 && !hasCat(f.Categories, d.Category) {
			continue
		}
		if len(f.Tags) > 0 && !intersect(f.Tags, d.Tags) {
			continue
		}
		if len(f.StatementClasses) > 0 && !intersectAny(f.StatementClasses, d.StatementClasses) {
			continue
		}
		if len(f.Sources) > 0 && !hasSource(f.Sources, d.Source) {
			continue
		}
		if f.Requires != 0 && d.Requires != f.Requires {
			continue
		}
		if f.MinSeverity != nil && d.DefaultSeverity < *f.MinSeverity {
			continue
		}
		if len(f.Severities) > 0 && !hasSeverity(f.Severities, d.DefaultSeverity) {
			continue
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func hasCat(a []IssueCategory, v IssueCategory) bool {
	for _, x := range a {
		if x == v {
			return true
		}
	}
	return false
}

func hasSource(a []AnalysisSource, v AnalysisSource) bool {
	for _, x := range a {
		if x == v {
			return true
		}
	}
	return false
}

func hasSeverity(a []analysis.Severity, v analysis.Severity) bool {
	for _, x := range a {
		if x == v {
			return true
		}
	}
	return false
}

func intersect(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

func intersectAny(a, b []StatementClass) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

func NewRuleSet(name string, rules ...string) (*RuleSet, error) {
	c := DefaultRuleCatalog()
	valid := map[string]bool{}
	parents := map[string]bool{}
	for _, d := range c {
		valid[d.Name] = true
		parents[d.Parent] = true
	}
	seen := map[string]bool{}
	for _, n := range rules {
		if !valid[n] && !parents[n] {
			return nil, fmt.Errorf("unknown rule %q", n)
		}
		if !seen[n] {
			seen[n] = true
		}
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return &RuleSet{Name: name, Rules: out}, nil
}

func NewRuleSetFromFilter(name string, f RuleFilter) (*RuleSet, error) {
	ds, e := FilterRules(DefaultRuleCatalog(), f)
	if e != nil {
		return nil, e
	}
	ns := make([]string, len(ds))
	for i, d := range ds {
		ns[i] = d.Name
	}
	return &RuleSet{Name: name, Rules: ns}, nil
}

// BuiltinRuleSet returns a named subset of DefaultRuleCatalog.
// Registry stays complete; these names only choose what Analyze runs:
//   - "all": every implemented sub-rule
//   - "static": SourceAST rules, suitable for AnalyzeStatic
//   - "dynamic": SourceExplain rules; "plan" is a tag-based alias with the same members
func BuiltinRuleSet(name string) (*RuleSet, error) {
	switch name {
	case "all":
		return NewRuleSetFromFilter(name, RuleFilter{})
	case "static":
		return NewRuleSetFromFilter(name, RuleFilter{Sources: []AnalysisSource{SourceAST}})
	case "dynamic":
		return NewRuleSetFromFilter(name, RuleFilter{Sources: []AnalysisSource{SourceExplain}})
	case "plan":
		return NewRuleSetFromFilter(name, RuleFilter{Tags: []string{"plan"}})
	case "index", "join", "style", "dql", "warning-plus":
		var f RuleFilter
		switch name {
		case "index":
			f.Tags = []string{"index"}
		case "join":
			f.Tags = []string{"join"}
		case "style":
			f.Tags = []string{"style"}
		case "dql":
			f.StatementClasses = []StatementClass{StatementClassDQL}
		case "warning-plus":
			s := analysis.SeverityWarning
			f.MinSeverity = &s
		}
		return NewRuleSetFromFilter(name, f)
	case "dml-safety":
		return NewRuleSetFromFilter(name, RuleFilter{StatementClasses: []StatementClass{StatementClassDML}, Tags: []string{"safety"}})
	}
	return nil, fmt.Errorf("unknown builtin rule set %q", name)
}
