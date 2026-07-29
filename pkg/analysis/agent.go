// Package analysis defines the stable, engine-neutral API contract for SQL
// analysis. Database parsers, plans, metadata, rules, caches, and cost models
// remain in their engine packages.
package analysis

import "context"

// Agent is the common lifecycle and analysis contract implemented by a
// database-specific engine.
type Agent interface {
	Engine() Engine
	ServerVersion() ServerVersion
	VersionProfile() VersionProfile
	Capabilities() []CapabilityStatus

	Explain(context.Context, string, ...RequestOption) (*ExplainResult, error)
	Analyze(context.Context, string, ...RequestOption) (*AnalyzeResult, error)
	AnalyzeStatic(context.Context, string, ...RequestOption) (*AnalyzeResult, error)

	InvalidateTableInfoCache(schemaName, tableName string)
	InvalidateTableCacheAll(schemaName, tableName string)
	Close()
}
