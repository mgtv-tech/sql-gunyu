// Package rule defines database-neutral rule execution contracts.
package rule

import (
	"context"
	"sort"
	"strings"

	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	"git.imgo.tv/ft/sql-gunyu/pkg/internal/core/result"
)

// Capability identifies an input or runtime ability a rule needs.
type Capability string

const (
	CapabilityFacts    Capability = "facts"
	CapabilityPlan     Capability = "plan"
	CapabilityMetadata Capability = "metadata"
	CapabilityCost     Capability = "cost"
	CapabilityDB       Capability = "db"
)

// Descriptor describes a rule without executing it.
type Descriptor struct {
	ID        string       `json:"id"`
	Aliases   []string     `json:"aliases,omitempty"`
	Engine    string       `json:"engine,omitempty"`
	Category  string       `json:"category,omitempty"`
	Phase     string       `json:"phase,omitempty"`
	Tags      []string     `json:"tags,omitempty"`
	Requires  []Capability `json:"requires,omitempty"`
	DependsOn []string     `json:"depends_on,omitempty"`
	Conflicts []string     `json:"conflicts,omitempty"`
	DefaultOn bool         `json:"default_on"`
	Priority  int          `json:"priority,omitempty"`
}

// Context carries database-neutral rule inputs.
type Context struct {
	Context      context.Context
	Engine       string
	Input        string
	Language     string
	Catalog      *sqli18n.Catalog
	Capabilities map[Capability]bool
	Meta         map[string]any
}

// Rule analyzes a context and returns database-neutral findings.
type Rule interface {
	Name() string
	Analyze(ctx Context) *RuleResult
}

// DescribedRule is implemented by rules that can be discovered and selected
// through a registry.
type DescribedRule interface {
	Rule
	Descriptor() Descriptor
}

// RuleResult contains issues emitted by one rule.
type RuleResult struct {
	Rule   string          `json:"rule,omitempty"`
	Issues []*result.Issue `json:"issues,omitempty"`
}

// Selector controls which registered rules run for a single request.
type Selector struct {
	Include    []string `json:"include,omitempty"`
	Exclude    []string `json:"exclude,omitempty"`
	Engines    []string `json:"engines,omitempty"`
	Phases     []string `json:"phases,omitempty"`
	Categories []string `json:"categories,omitempty"`
	Tags       []string `json:"tags,omitempty"`
}

// Merge returns a selector where non-empty fields from other override or append
// to this selector. Include/Exclude are appended because callers commonly need
// request-level additions on top of configuration-level defaults.
func (s Selector) Merge(other Selector) Selector {
	merged := s
	merged.Include = append(append([]string(nil), s.Include...), other.Include...)
	merged.Exclude = append(append([]string(nil), s.Exclude...), other.Exclude...)
	if len(other.Engines) > 0 {
		merged.Engines = append([]string(nil), other.Engines...)
	}
	if len(other.Phases) > 0 {
		merged.Phases = append([]string(nil), other.Phases...)
	}
	if len(other.Categories) > 0 {
		merged.Categories = append([]string(nil), other.Categories...)
	}
	if len(other.Tags) > 0 {
		merged.Tags = append([]string(nil), other.Tags...)
	}
	return merged
}

// Registry stores discoverable rules. It is intentionally request-stateless;
// per-call selection belongs in Selector.
type Registry struct {
	rules []DescribedRule
}

// NewRegistry creates a registry from the provided rules.
func NewRegistry(rules ...DescribedRule) *Registry {
	registry := &Registry{}
	for _, rule := range rules {
		registry.Register(rule)
	}
	return registry
}

// Register adds a rule to the registry.
func (r *Registry) Register(rule DescribedRule) {
	if r == nil || rule == nil {
		return
	}
	r.rules = append(r.rules, rule)
}

// All returns descriptors for all registered rules.
func (r *Registry) All() []Descriptor {
	if r == nil {
		return nil
	}
	out := make([]Descriptor, 0, len(r.rules))
	for _, rule := range r.rules {
		out = append(out, normalizeDescriptor(rule))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Priority == out[j].Priority {
			return out[i].ID < out[j].ID
		}
		return out[i].Priority > out[j].Priority
	})
	return out
}

// Match returns rules selected for this request.
func (r *Registry) Match(selector Selector, ctx Context) []DescribedRule {
	if r == nil {
		return nil
	}
	selector = normalizeSelector(selector, ctx)
	var selected []DescribedRule
	for _, rule := range r.rules {
		desc := normalizeDescriptor(rule)
		if !descriptorMatchesSelector(desc, selector, ctx) {
			continue
		}
		selected = append(selected, rule)
	}
	sort.SliceStable(selected, func(i, j int) bool {
		left := normalizeDescriptor(selected[i])
		right := normalizeDescriptor(selected[j])
		if left.Priority == right.Priority {
			return left.ID < right.ID
		}
		return left.Priority > right.Priority
	})
	return selected
}

// Executor runs selected rules and returns their results.
type Executor struct{}

// NewExecutor creates a rule executor.
func NewExecutor() *Executor {
	return &Executor{}
}

// Run executes rules in order until the context is canceled.
func (e *Executor) Run(ctx Context, rules []DescribedRule) []*RuleResult {
	var results []*RuleResult
	for _, rule := range rules {
		if rule == nil {
			continue
		}
		if ctx.Context != nil && ctx.Context.Err() != nil {
			return results
		}
		result := rule.Analyze(ctx)
		if result == nil {
			continue
		}
		if result.Rule == "" {
			result.Rule = normalizeDescriptor(rule).ID
		}
		results = append(results, result)
	}
	return results
}

// RunRegistry selects and executes rules from a registry.
func (e *Executor) RunRegistry(ctx Context, registry *Registry, selector Selector) []*RuleResult {
	if registry == nil {
		return nil
	}
	return e.Run(ctx, registry.Match(selector, ctx))
}

func normalizeDescriptor(rule DescribedRule) Descriptor {
	desc := rule.Descriptor()
	if desc.ID == "" {
		desc.ID = rule.Name()
	}
	if desc.Engine == "" {
		desc.Engine = "*"
	}
	if desc.Priority == 0 {
		desc.Priority = 100
	}
	return desc
}

func normalizeSelector(selector Selector, ctx Context) Selector {
	if len(selector.Engines) == 0 && ctx.Engine != "" {
		selector.Engines = []string{ctx.Engine, "*"}
	}
	return selector
}

func descriptorMatchesSelector(desc Descriptor, selector Selector, ctx Context) bool {
	if !matchesAnyValue(desc.Engine, selector.Engines) {
		return false
	}
	if len(selector.Phases) > 0 && !matchesAnyValue(desc.Phase, selector.Phases) {
		return false
	}
	if len(selector.Categories) > 0 && !matchesAnyValue(desc.Category, selector.Categories) {
		return false
	}
	if len(selector.Tags) > 0 && !matchesAnyList(desc.Tags, selector.Tags) {
		return false
	}
	if len(selector.Include) > 0 && !matchesDescriptorTokens(desc, selector.Include) {
		return false
	}
	if len(selector.Include) == 0 && !desc.DefaultOn {
		return false
	}
	if matchesDescriptorTokens(desc, selector.Exclude) {
		return false
	}
	for _, capability := range desc.Requires {
		if !ctx.Capabilities[capability] {
			return false
		}
	}
	return true
}

func matchesAnyValue(value string, want []string) bool {
	if len(want) == 0 {
		return true
	}
	for _, candidate := range want {
		if tokenMatches(value, candidate) {
			return true
		}
	}
	return false
}

func matchesAnyList(values []string, want []string) bool {
	if len(want) == 0 {
		return true
	}
	for _, value := range values {
		if matchesAnyValue(value, want) {
			return true
		}
	}
	return false
}

func matchesDescriptorTokens(desc Descriptor, tokens []string) bool {
	for _, token := range tokens {
		token = normalizeToken(token)
		if token == "" {
			continue
		}
		if tokenMatches(desc.ID, token) ||
			tokenMatches(desc.Engine, token) ||
			tokenMatches(desc.Phase, token) ||
			tokenMatches(desc.Category, token) ||
			matchesTokenList(desc.Aliases, token) ||
			matchesTokenList(desc.Tags, token) {
			return true
		}
	}
	return false
}

func matchesTokenList(values []string, token string) bool {
	for _, value := range values {
		if tokenMatches(value, token) {
			return true
		}
	}
	return false
}

func tokenMatches(value, token string) bool {
	value = normalizeToken(value)
	token = normalizeToken(token)
	if value == "" || token == "" {
		return false
	}
	if token == "*" || value == token {
		return true
	}
	if strings.HasSuffix(token, ".*") {
		prefix := strings.TrimSuffix(token, "*")
		return strings.HasPrefix(value, prefix)
	}
	return false
}

func normalizeToken(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}
