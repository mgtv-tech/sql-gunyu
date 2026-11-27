package postgresql

import (
	"fmt"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgoptimizer "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/profile"
)

// HypoPGMode controls use of an already-installed HypoPG extension.
type HypoPGMode string

const (
	// HypoPGDisabled skips what-if evaluation. This is the default.
	HypoPGDisabled HypoPGMode = "DISABLED"
	// HypoPGPreferred keeps advisory findings when evaluation is unavailable and
	// keeps trusted comparisons after a scenario failure. Cleanup failures are fatal.
	HypoPGPreferred HypoPGMode = "PREFERRED"
	// HypoPGRequired returns a provider error on unavailability or scenario failure,
	// alongside the report and any comparisons that passed cleanup.
	HypoPGRequired HypoPGMode = "REQUIRED"
)

// Option configures a PostgreSQL AnalysisAgent.
type Option func(*agentOptions)

type agentOptions struct {
	defaultSchema     string
	registry          *pgoptimizer.Registry
	metadataCache     *pgdb.MetadataCacheConfig
	ruleSet           *pgoptimizer.RuleSet
	ruleSetErr        error
	agentConfig       AgentConfig
	language          string
	catalog           *sqli18n.Catalog
	buildCapability   profile.CapabilitySet
	runtimeCapability profile.CapabilitySet
}

// OptimizationConfig controls optional PostgreSQL optimization providers.
type OptimizationConfig struct {
	HypoPGMode HypoPGMode
}

// DefaultOptimizationConfig returns PostgreSQL optimization defaults.
func DefaultOptimizationConfig() OptimizationConfig {
	return OptimizationConfig{HypoPGMode: HypoPGDisabled}
}

// Clone returns an independent optimization configuration.
func (config OptimizationConfig) Clone() OptimizationConfig { return config }

// Resolve validates and fills PostgreSQL optimization defaults.
func (config OptimizationConfig) Resolve() (OptimizationConfig, error) {
	if config.HypoPGMode == "" {
		config.HypoPGMode = HypoPGDisabled
	}
	switch config.HypoPGMode {
	case HypoPGDisabled, HypoPGPreferred, HypoPGRequired:
		return config, nil
	default:
		return OptimizationConfig{}, fmt.Errorf("invalid HypoPG mode %q", config.HypoPGMode)
	}
}

// AgentConfig groups the immutable PostgreSQL diagnostic, rule, and
// optimization policies.
type AgentConfig struct {
	DiagnosticPolicy   analysis.DiagnosticPolicy
	RulePolicy         pgoptimizer.RulePolicy
	OptimizationConfig OptimizationConfig
}

// DefaultAgentConfig returns a fresh PostgreSQL Agent configuration.
func DefaultAgentConfig() AgentConfig {
	return AgentConfig{
		DiagnosticPolicy:   analysis.DefaultDiagnosticPolicy(),
		RulePolicy:         pgoptimizer.DefaultRulePolicy(),
		OptimizationConfig: DefaultOptimizationConfig(),
	}
}

// Clone returns a defensive deep copy.
func (config AgentConfig) Clone() AgentConfig {
	return AgentConfig{
		DiagnosticPolicy:   config.DiagnosticPolicy.Clone(),
		RulePolicy:         config.RulePolicy.Clone(),
		OptimizationConfig: config.OptimizationConfig.Clone(),
	}
}

// Resolve validates every policy group, normalizes forbidden function names,
// and returns a frozen-ready defensive copy.
func (config AgentConfig) Resolve() (AgentConfig, error) {
	diagnosticPolicy, err := config.DiagnosticPolicy.Resolve()
	if err != nil {
		return AgentConfig{}, fmt.Errorf("invalid PostgreSQL diagnostic policy: %w", err)
	}
	rulePolicy, err := config.RulePolicy.Resolve()
	if err != nil {
		return AgentConfig{}, fmt.Errorf("invalid PostgreSQL rule policy: %w", err)
	}
	rulePolicy.ForbiddenFunctions, err = normalizeForbiddenFunctions(rulePolicy.ForbiddenFunctions)
	if err != nil {
		return AgentConfig{}, err
	}
	optimizationConfig, err := config.OptimizationConfig.Resolve()
	if err != nil {
		return AgentConfig{}, fmt.Errorf("invalid PostgreSQL optimization configuration: %w", err)
	}
	return AgentConfig{
		DiagnosticPolicy:   diagnosticPolicy.Clone(),
		RulePolicy:         rulePolicy.Clone(),
		OptimizationConfig: optimizationConfig.Clone(),
	}, nil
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

// WithAgentConfig sets all PostgreSQL diagnostic, rule, and optimization
// policies. The caller may safely mutate config after this call.
func WithAgentConfig(config AgentConfig) Option {
	return func(options *agentOptions) {
		options.agentConfig = config.Clone()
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
		agentConfig: DefaultAgentConfig(),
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

func (options agentOptions) configurationCapabilities() profile.CapabilitySet {
	hypoPG := analysis.CapabilityStatus{
		ID:     analysis.CapabilityHypoPG,
		Status: analysis.CapabilityDegraded,
		Reason: "enabled but availability and function permissions are probed per evaluation",
	}
	if options.agentConfig.OptimizationConfig.HypoPGMode == HypoPGDisabled {
		hypoPG.Status = analysis.CapabilityUnavailable
		hypoPG.Reason = "disabled by configuration"
	}
	samples := analysis.CapabilityStatus{
		ID:     analysis.CapabilitySamples,
		Status: analysis.CapabilityUnavailable,
		Reason: "explicit sampling execution is not implemented; catalog statistics remain available",
	}
	return profile.CapabilitySet{
		analysis.CapabilityHypoPG:  hypoPG,
		analysis.CapabilitySamples: samples,
	}
}
