package mysql

import (
	"fmt"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
)

// Option is a function that configures the Agent
type Option func(*agentOptions)

// RequestOption configures request-scoped behavior for Analyze / Explain.
// It is shared with the engine-neutral analysis contract.
type RequestOption = analysis.RequestOption

// agentOptions holds all configurable options for Agent
type agentOptions struct {
	charset           string
	collation         string
	schema            string
	language          string
	translationFiles  []string
	localeCatalog     *sqli18n.Catalog
	agentConfig       AgentConfig
	agentConfigErr    error
	tableCache        *db.TableInfoCacheConfig
	disableTableCache bool
	optimizationCache *cost.OptimizationCacheConfig
	ruleSet           *optimizer.RuleSet
	ruleSetErr        error
}

// AgentConfig groups the immutable policies used by a MySQL Agent. NewAgent
// resolves defaults, validates every component, and freezes a defensive copy
// before opening a database connection.
type AgentConfig struct {
	DiagnosticPolicy   analysis.DiagnosticPolicy
	RulePolicy         optimizer.RulePolicy
	OptimizationConfig optimizer.OptimizationConfig
}

// Validate checks each immutable configuration group independently.
func (config AgentConfig) Validate() error {
	if err := config.DiagnosticPolicy.Validate(); err != nil {
		return fmt.Errorf("invalid MySQL diagnostic policy: %w", err)
	}
	if err := config.RulePolicy.Validate(); err != nil {
		return fmt.Errorf("invalid MySQL rule policy: %w", err)
	}
	if err := config.OptimizationConfig.Validate(); err != nil {
		return fmt.Errorf("invalid MySQL optimization configuration: %w", err)
	}
	return nil
}

// DefaultAgentConfig returns a fresh MySQL Agent configuration.
func DefaultAgentConfig() AgentConfig {
	return AgentConfig{
		DiagnosticPolicy:   analysis.DefaultDiagnosticPolicy(),
		RulePolicy:         optimizer.DefaultRulePolicy().Clone(),
		OptimizationConfig: optimizer.DefaultOptimizationConfig().Clone(),
	}
}

// Clone returns a defensive deep copy suitable for caller mutation.
func (config AgentConfig) Clone() AgentConfig {
	return AgentConfig{
		DiagnosticPolicy:   config.DiagnosticPolicy.Clone(),
		RulePolicy:         config.RulePolicy.Clone(),
		OptimizationConfig: config.OptimizationConfig.Clone(),
	}
}

// Resolve validates all policy groups and fills unspecified values from their
// respective defaults.
func (config AgentConfig) Resolve() (AgentConfig, error) {
	diagnosticPolicy, err := config.DiagnosticPolicy.Resolve()
	if err != nil {
		return AgentConfig{}, fmt.Errorf("invalid MySQL diagnostic policy: %w", err)
	}
	rulePolicy, err := config.RulePolicy.Resolve()
	if err != nil {
		return AgentConfig{}, fmt.Errorf("invalid MySQL rule policy: %w", err)
	}
	optimizationConfig, err := config.OptimizationConfig.Resolve()
	if err != nil {
		return AgentConfig{}, fmt.Errorf("invalid MySQL optimization configuration: %w", err)
	}
	return AgentConfig{
		DiagnosticPolicy:   diagnosticPolicy.Clone(),
		RulePolicy:         rulePolicy.Clone(),
		OptimizationConfig: optimizationConfig.Clone(),
	}, nil
}

// WithRuleSet sets the Agent default rule set. Pass optimizer.BuiltinRuleSet
// or a custom NewRuleSet result; nil restores running every registered rule.
func WithRuleSet(rs *optimizer.RuleSet) Option {
	return func(o *agentOptions) {
		o.ruleSet = rs
		o.ruleSetErr = nil
	}
}

// WithRequestRuleSet overrides the Agent default rule set for one request.
// Passing a non-nil empty RuleSet explicitly selects zero rules; passing nil
// clears any prior request-level selection so the Agent default applies.
func WithRequestRuleSet(rs *optimizer.RuleSet) analysis.RequestOption {
	return func(o *analysis.RequestOptions) {
		o.RuleNames = nil
		o.RuleSelectionError = nil
		if rs != nil {
			o.RuleNames = append([]string{}, rs.Rules...)
		}
	}
}

// WithRequestRuleFilter expands a filter against the current catalog for one request.
func WithRequestRuleFilter(f optimizer.RuleFilter) analysis.RequestOption {
	return func(o *analysis.RequestOptions) {
		rs, err := optimizer.NewRuleSetFromFilter("request", f)
		o.RuleSelectionError = err
		o.RuleNames = nil
		if rs != nil {
			o.RuleNames = append([]string{}, rs.Rules...)
		}
	}
}

// WithBuiltinRuleSet sets the Agent default rule set to a named builtin
// profile. Common names are "all", "static", and "dynamic"; see
// optimizer.BuiltinRuleSet for the full list. Unknown names fail in NewAgent.
func WithBuiltinRuleSet(name string) Option {
	return func(o *agentOptions) {
		rs, err := optimizer.BuiltinRuleSet(name)
		o.ruleSet = rs
		o.ruleSetErr = err
	}
}

// WithRequestBuiltinRuleSet selects a named builtin rule set for one Analyze
// or AnalyzeStatic call. Unknown names fail before analysis starts.
func WithRequestBuiltinRuleSet(name string) analysis.RequestOption {
	return func(o *analysis.RequestOptions) {
		rs, err := optimizer.BuiltinRuleSet(name)
		o.RuleSelectionError = err
		o.RuleNames = nil
		if rs != nil {
			o.RuleNames = append([]string{}, rs.Rules...)
		}
	}
}

// defaultOptions returns the default options
func defaultOptions() *agentOptions {
	return &agentOptions{
		language:          "en",
		agentConfig:       DefaultAgentConfig(),
		optimizationCache: cost.DefaultOptimizationCacheConfig(),
	}
}

// WithCharset sets the charset
func WithCharset(charset string) Option {
	return func(o *agentOptions) {
		o.charset = charset
	}
}

// WithCollation sets the collation
func WithCollation(collation string) Option {
	return func(o *agentOptions) {
		o.collation = collation
	}
}

// WithDefaultDatabase sets the Agent default database. An empty value leaves
// DSN fallback enabled during construction.
func WithDefaultDatabase(database string) Option {
	return func(o *agentOptions) {
		o.schema = database
	}
}

// WithSchema is a backward-compatible alias for WithDefaultDatabase.
func WithSchema(schema string) Option {
	return WithDefaultDatabase(schema)
}

// WithDefaultLanguage sets the default language for messages.
func WithDefaultLanguage(lang string) Option {
	return func(o *agentOptions) {
		o.language = lang
	}
}

// WithLanguage is kept as a backward-compatible alias.
//
// Deprecated: use WithDefaultLanguage instead.
func WithLanguage(lang string) Option {
	return WithDefaultLanguage(lang)
}

// WithTranslationFiles loads translation files into an agent-scoped catalog.
// Files are loaded after built-in common/mysql locale files and can override them.
// WithTranslationFiles loads additional TOML translation files into the
// agent-scoped catalog. Ignored when WithLocaleCatalog supplies an explicit
// caller-owned catalog.
func WithTranslationFiles(files ...string) Option {
	return func(o *agentOptions) {
		o.translationFiles = append(o.translationFiles, files...)
	}
}

// WithLocaleCatalog sets a prebuilt caller-owned locale catalog for the agent.
// When non-nil, it takes precedence over WithTranslationFiles so the caller's
// catalog is never mutated by the agent.
func WithLocaleCatalog(catalog *sqli18n.Catalog) Option {
	return func(o *agentOptions) {
		o.localeCatalog = catalog
	}
}

// WithRequestDatabase overrides the default database for unqualified physical
// relations in one request. Empty values do not clear the Agent default.
func WithRequestDatabase(database string) analysis.RequestOption {
	return func(o *analysis.RequestOptions) {
		if database != "" {
			o.Database = database
		}
	}
}

// WithRequestLanguage sets the response language for a single request.
func WithRequestLanguage(lang string) analysis.RequestOption {
	return func(o *analysis.RequestOptions) {
		o.Language = lang
	}
}

// WithAgentConfig sets all MySQL diagnostic, rule, and optimization policies.
// A nil pointer selects defaults. The input is copied so later caller
// mutations do not change an already-created Agent.
func WithAgentConfig(config *optimizer.AgentConfig) Option {
	return func(o *agentOptions) {
		if config == nil {
			o.agentConfig = DefaultAgentConfig()
		} else {
			o.agentConfig = AgentConfig{
				DiagnosticPolicy:   config.DiagnosticPolicy.Clone(),
				RulePolicy:         config.RulePolicy.Clone(),
				OptimizationConfig: config.OptimizationConfig.Clone(),
			}
		}
		o.agentConfigErr = nil
	}
}

// WithResolvedAgentConfig sets a MySQL Agent configuration using the Agent
// package's value shape. It is useful when a caller already resolved defaults.
func WithResolvedAgentConfig(config AgentConfig) Option {
	return func(o *agentOptions) {
		o.agentConfig = config.Clone()
		o.agentConfigErr = nil
	}
}

// WithTableInfoCacheConfig overrides the Agent's default table cache configuration.
// Passing nil disables the table cache.
func WithTableInfoCacheConfig(cfg *db.TableInfoCacheConfig) Option {
	return func(o *agentOptions) {
		o.tableCache = cfg
		o.disableTableCache = cfg == nil
	}
}

// WithOptimizationCacheConfig enables a shared whole-query what-if plan cache.
// PersistencePath is optional. When set, a new Agent loads that file if it
// exists. Close drops the in-memory entries and deletes the file.
func WithOptimizationCacheConfig(cfg *cost.OptimizationCacheConfig) Option {
	return func(o *agentOptions) {
		o.optimizationCache = cfg
	}
}
