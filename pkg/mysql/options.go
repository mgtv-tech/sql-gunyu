package mysql

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
)

// Option is a function that configures the Agent
type Option func(*agentOptions)

// agentOptions holds all configurable options for Agent
type agentOptions struct {
	charset        string
	collation      string
	schema         string
	language       string
	optimizeConfig *optimizer.OptimizeConfig
	tableCache     *db.TableInfoCacheConfig
}

// defaultOptions returns the default options
func defaultOptions() *agentOptions {
	return &agentOptions{
		language:       "en",
		optimizeConfig: optimizer.DefaultOptimizeConfig(),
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

// WithSchema sets the default schema
func WithSchema(schema string) Option {
	return func(o *agentOptions) {
		o.schema = schema
	}
}

// WithLanguage sets the language for messages
func WithLanguage(lang string) Option {
	return func(o *agentOptions) {
		o.language = lang
	}
}

// WithOptimizeConfig sets the optimizer configuration
func WithOptimizeConfig(cfg *optimizer.OptimizeConfig) Option {
	return func(o *agentOptions) {
		if cfg != nil {
			o.optimizeConfig = cfg
		}
	}
}

// WithTableInfoCacheConfig sets shared layered table statistics cache behavior.
func WithTableInfoCacheConfig(cfg *db.TableInfoCacheConfig) Option {
	return func(o *agentOptions) {
		o.tableCache = cfg
	}
}
