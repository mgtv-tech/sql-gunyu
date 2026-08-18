package postgres

import (
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	corerule "git.imgo.tv/ft/sql-gunyu/pkg/internal/core/rule"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgres/optimizer"
)

// Option configures the Agent.
type Option func(*agentOptions)

// RequestOption configures request-scoped behavior for Audit / ExplainSQL.
type RequestOption func(*requestOptions)

type agentOptions struct {
	schema           string
	language         string
	translationFiles []string
	localeCatalog    *sqli18n.Catalog
	optimizeConfig   *optimizer.OptimizeConfig
}

type requestOptions struct {
	language     string
	ruleSelector corerule.Selector
}

func defaultOptions() *agentOptions {
	return &agentOptions{
		language:       "en",
		optimizeConfig: optimizer.DefaultOptimizeConfig(),
	}
}

// WithSchema sets the default PostgreSQL schema.
func WithSchema(schema string) Option {
	return func(o *agentOptions) {
		o.schema = schema
	}
}

// WithDefaultLanguage sets the default language for messages.
func WithDefaultLanguage(lang string) Option {
	return func(o *agentOptions) {
		o.language = lang
	}
}

// WithLanguage is kept as a compatibility alias with the MySQL adapter style.
//
// Deprecated: use WithDefaultLanguage instead.
func WithLanguage(lang string) Option {
	return WithDefaultLanguage(lang)
}

// WithTranslationFiles loads translation files into an agent-scoped catalog.
func WithTranslationFiles(files ...string) Option {
	return func(o *agentOptions) {
		o.translationFiles = append(o.translationFiles, files...)
	}
}

// WithLocaleCatalog sets a prebuilt locale catalog for the agent.
func WithLocaleCatalog(catalog *sqli18n.Catalog) Option {
	return func(o *agentOptions) {
		o.localeCatalog = catalog
	}
}

// WithOptimizeConfig sets the optimizer configuration.
func WithOptimizeConfig(cfg *optimizer.OptimizeConfig) Option {
	return func(o *agentOptions) {
		if cfg != nil {
			o.optimizeConfig = cfg
		}
	}
}

// WithRequestLanguage sets the response language for a single request.
func WithRequestLanguage(lang string) RequestOption {
	return func(o *requestOptions) {
		o.language = lang
	}
}

// WithRuleSelector selects rules for a single AnalyzeAST/Audit request.
func WithRuleSelector(selector corerule.Selector) RequestOption {
	return func(o *requestOptions) {
		o.ruleSelector = o.ruleSelector.Merge(selector)
	}
}
