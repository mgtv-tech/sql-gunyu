package postgresql

import (
	"fmt"
	"sort"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/profile"
)

// HypoPGMode controls use of an already-installed HypoPG extension.
type HypoPGMode string

const (
	// HypoPGDisabled disables extension probing and use. This is the default.
	HypoPGDisabled HypoPGMode = "DISABLED"
	// HypoPGPreferred falls back to the internal provider if HypoPG is absent.
	HypoPGPreferred HypoPGMode = "PREFERRED"
	// HypoPGRequired treats an unavailable HypoPG provider as fatal.
	HypoPGRequired HypoPGMode = "REQUIRED"
)

// Option configures a PostgreSQL AnalysisAgent.
type Option func(*agentOptions)

type agentOptions struct {
	hypoPGMode         HypoPGMode
	samplesEnabled     bool
	language           string
	catalog            *sqli18n.Catalog
	buildCapability    profile.CapabilitySet
	runtimeCapability  profile.CapabilitySet
	forbiddenFunctions []string
}

// WithLanguage sets the agent-level response language. A request-level
// analysis.WithLanguage option takes precedence.
func WithLanguage(language string) Option {
	return func(options *agentOptions) {
		options.language = language
	}
}

// WithLocaleCatalog installs a caller-owned localization catalog.
func WithLocaleCatalog(catalog *sqli18n.Catalog) Option {
	return func(options *agentOptions) {
		options.catalog = catalog
	}
}

// WithForbiddenFunctions configures normalized PostgreSQL function names that
// should be reported by the static audit. Names may be schema-qualified or use
// quoted identifiers. Invalid names cause NewAnalysisAgent to return an error.
func WithForbiddenFunctions(names ...string) Option {
	return func(options *agentOptions) {
		options.forbiddenFunctions = append([]string(nil), names...)
	}
}

func normalizeForbiddenFunctions(names []string) ([]string, error) {
	seen := make(map[string]struct{}, len(names))
	result := make([]string, 0, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			return nil, fmt.Errorf("forbidden PostgreSQL function name is empty")
		}
		sql := "SELECT " + name + "()"
		statement, err := parser.Parse(sql)
		if err != nil || len(statement.FunctionCalls) != 1 {
			return nil, fmt.Errorf("invalid forbidden PostgreSQL function name %q", raw)
		}
		call := statement.FunctionCalls[0]
		if call.Location.StartOffset < 0 || call.Location.EndOffset > len(sql) ||
			strings.TrimSpace(sql[call.Location.StartOffset:call.Location.EndOffset]) != name {
			return nil, fmt.Errorf("invalid forbidden PostgreSQL function name %q", raw)
		}
		canonical := call.CanonicalName()
		if _, duplicate := seen[canonical]; duplicate {
			continue
		}
		seen[canonical] = struct{}{}
		result = append(result, canonical)
	}
	sort.Strings(result)
	return result, nil
}

func defaultAgentOptions() agentOptions {
	return agentOptions{
		hypoPGMode: HypoPGDisabled,
		buildCapability: profile.CapabilitySet{
			analysis.CapabilityParser: analysis.CapabilityStatus{
				ID: analysis.CapabilityParser, Status: analysis.CapabilitySupported,
			},
			analysis.CapabilityStaticRules: analysis.CapabilityStatus{
				ID: analysis.CapabilityStaticRules, Status: analysis.CapabilitySupported,
			},
		},
	}
}

// WithHypoPG selects optional HypoPG behavior. The library only probes an
// existing extension and never installs it.
func WithHypoPG(mode HypoPGMode) Option {
	return func(options *agentOptions) {
		options.hypoPGMode = mode
	}
}

// WithSamples explicitly enables PostgreSQL sampling capability. Sampling is
// disabled by default and is not performed by the package skeleton.
func WithSamples(enabled bool) Option {
	return func(options *agentOptions) {
		options.samplesEnabled = enabled
	}
}

func (options agentOptions) configurationCapabilities() profile.CapabilitySet {
	hypoPG := analysis.CapabilityStatus{
		ID:     analysis.CapabilityHypoPG,
		Status: analysis.CapabilityDegraded,
		Reason: "enabled but availability and function permissions are probed per evaluation",
	}
	if options.hypoPGMode == HypoPGDisabled {
		hypoPG.Status = analysis.CapabilityUnavailable
		hypoPG.Reason = "disabled by configuration"
	}
	samples := analysis.CapabilityStatus{
		ID:     analysis.CapabilitySamples,
		Status: analysis.CapabilityDegraded,
		Reason: "explicit sampling execution is not implemented; catalog statistics remain available",
	}
	if !options.samplesEnabled {
		samples.Status = analysis.CapabilityUnavailable
		samples.Reason = "disabled by configuration"
	}
	return profile.CapabilitySet{
		analysis.CapabilityHypoPG:  hypoPG,
		analysis.CapabilitySamples: samples,
	}
}
