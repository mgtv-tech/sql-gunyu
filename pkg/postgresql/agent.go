// Package postgresql provides an analysis.Agent implementation for PostgreSQL.
// Its parser, metadata, EXPLAIN, rules, cost model, and caches are independent
// from the existing MySQL pipeline.
package postgresql

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	pgcost "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost"
	pgnative "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/native_hypopg"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/locale"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/profile"
)

type connectedServices interface {
	metadata(context.Context)
	explain(context.Context)
}

type hypoPGWhatIfProvider interface {
	Evaluate(context.Context, pgnative.Request) (*analysis.WhatIfEvaluation, error)
}

// AnalysisAgent is the PostgreSQL implementation of analysis.Agent.
type AnalysisAgent struct {
	options           agentOptions
	server            analysis.ServerVersion
	profile           profile.Profile
	capabilities      []analysis.CapabilityStatus
	connected         connectedServices
	store             *pgdb.Store
	planningIdentity  pgdb.PlanningIdentity
	metadataCache     *pgdb.MetadataCache
	catalog           *locale.Catalog
	hypoPGProvider    hypoPGWhatIfProvider
	collectDDLCatalog func(context.Context, []pgdb.DDLRelationRequest, []string) (*pgdb.DDLCatalog, error)
	closeOnce         sync.Once
	// metadataMu serializes cacheRelations with Close and protects metadataClosed.
	metadataMu     sync.Mutex
	metadataClosed bool
}

var _ analysis.Agent = (*AnalysisAgent)(nil)

// NewAnalysisAgent constructs the PostgreSQL agent. An empty DSN creates an
// offline agent suitable for static analysis once parser support is available.
// Connected initialization is completed by the connection layer; until then,
// connected methods return a structured unsupported error rather than panic.
func NewAnalysisAgent(ctx context.Context, dsn string, options ...Option) (*AnalysisAgent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resolved := defaultAgentOptions()
	for _, option := range options {
		if option != nil {
			option(&resolved)
		}
	}
	config, err := resolved.agentConfig.Resolve()
	if err != nil {
		return nil, err
	}
	resolved.agentConfig = config.Clone()
	catalog := resolved.catalog
	if catalog == nil {
		var err error
		catalog, err = locale.NewCatalog()
		if err != nil {
			return nil, fmt.Errorf("load PostgreSQL locale catalog: %w", err)
		}
	}
	offlineCapabilities := profile.MergeCapabilities(
		resolved.buildCapability,
		profile.CapabilitySet{
			analysis.CapabilityParameterizedSQL: {
				ID:     analysis.CapabilityParameterizedSQL,
				Status: analysis.CapabilityUnavailable,
				Reason: "PostgreSQL parameter references are not supported in the first version",
			},
		},
		resolved.configurationCapabilities(),
	)
	if dsn == "" {
		return &AnalysisAgent{
			options: resolved, capabilities: offlineCapabilities, metadataCache: pgdb.NewMetadataCache(), catalog: catalog,
		}, nil
	}
	store, err := pgdb.Open(ctx, dsn, pgdb.ConnectionConfig{})
	if err != nil {
		return nil, err
	}
	planning, err := store.PlanningContext(ctx)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	agent, err := newAnalysisAgentForVersion(resolved, planning.ServerVersion, planning.ServerVersionNum)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	agent.store = store
	agent.collectDDLCatalog = func(ctx context.Context, requests []pgdb.DDLRelationRequest, targetTypes []string) (*pgdb.DDLCatalog, error) {
		return pgdb.CollectDDLCatalog(ctx, store.SQLDB(), requests, targetTypes)
	}
	agent.catalog = catalog
	agent.planningIdentity = planning.Identity(agent.profile.ID, "")
	if resolved.agentConfig.OptimizationConfig.HypoPGMode != HypoPGDisabled {
		agent.hypoPGProvider = pgnative.NewProvider(pgnative.NewSQLFactory(store.SQLDB()))
	}
	return agent, nil
}

func newAnalysisAgentForVersion(options agentOptions, rawVersion string, versionNum int) (*AnalysisAgent, error) {
	selected, err := profile.ForServerVersionNum(versionNum)
	if err != nil {
		return nil, &analysis.AnalysisError{
			Code:    analysis.ErrUnsupportedServerVersion,
			Engine:  analysis.EnginePostgreSQL,
			Stage:   analysis.StageProfile,
			Message: err.Error(),
			Cause:   err,
		}
	}
	capabilities := profile.MergeCapabilities(
		selected.Capabilities(),
		options.buildCapability,
		options.runtimeCapability,
		options.configurationCapabilities(),
	)
	return &AnalysisAgent{
		options: options,
		server: analysis.ServerVersion{
			Raw:   rawVersion,
			Num:   versionNum,
			Major: versionNum / 10000,
			Minor: versionNum % 10000,
		},
		profile:       selected,
		capabilities:  capabilities,
		metadataCache: pgdb.NewMetadataCache(),
	}, nil
}

// Engine returns PostgreSQL.
func (*AnalysisAgent) Engine() analysis.Engine {
	return analysis.EnginePostgreSQL
}

// ServerVersion returns the connected server summary, or zero values offline.
func (agent *AnalysisAgent) ServerVersion() analysis.ServerVersion {
	if agent == nil {
		return analysis.ServerVersion{}
	}
	return agent.server
}

// VersionProfile returns the selected 16/17 profile, or zero values offline.
func (agent *AnalysisAgent) VersionProfile() analysis.VersionProfile {
	if agent == nil || agent.profile.ID == "" {
		return analysis.VersionProfile{}
	}
	return agent.profile.Public()
}

// Capabilities returns a copy in stable ID order.
func (agent *AnalysisAgent) Capabilities() []analysis.CapabilityStatus {
	if agent == nil {
		return nil
	}
	return append([]analysis.CapabilityStatus(nil), agent.capabilities...)
}

// Explain safely plans one non-parameterized statement without ANALYZE and
// returns only the stable public summary.
func (agent *AnalysisAgent) Explain(ctx context.Context, sql string, options ...analysis.RequestOption) (*analysis.ExplainResult, error) {
	_ = analysis.ResolveRequestOptions(options...)
	plan, err := agent.NativeExplain(ctx, sql)
	if err != nil {
		return nil, err
	}
	result := &analysis.ExplainResult{
		SQL: sql, Engine: analysis.EnginePostgreSQL, EngineVersion: agent.server.Raw,
		Profile: agent.VersionProfile(), Capabilities: agent.Capabilities(),
		Status: analysis.AnalysisStatusComplete, NativeExplain: pgexplain.Summarize(plan),
	}
	if len(result.NativeExplain.Limitations) > 0 {
		result.Status = analysis.AnalysisStatusPartial
		result.Unsupported = append(result.Unsupported, result.NativeExplain.Limitations...)
	}
	result.Canonicalize()
	return result, nil
}

// NativeExplain returns the PostgreSQL-native decoded plan for callers that
// explicitly opt into the engine extension API.
func (agent *AnalysisAgent) NativeExplain(ctx context.Context, sqlText string) (*pgexplain.NativePlan, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := parser.Parse(sqlText); err != nil {
		return nil, mapParserError(err)
	}
	if agent == nil || agent.store == nil {
		return nil, &analysis.AnalysisError{
			Code: analysis.ErrExplain, Engine: analysis.EnginePostgreSQL, Stage: analysis.StageExplain,
			Message: "PostgreSQL EXPLAIN requires a connected AnalysisAgent",
		}
	}
	planning, err := agent.store.PlanningContext(ctx)
	if err != nil {
		return nil, &analysis.AnalysisError{
			Code: analysis.ErrExplain, Engine: analysis.EnginePostgreSQL, Stage: analysis.StageExplain,
			Message: "capture PostgreSQL planning context before EXPLAIN", Cause: err,
		}
	}
	currentIdentity := planning.Identity(agent.profile.ID, agent.planningIdentity.SnapshotDigest)
	if err := pgdb.ComparePlanningIdentities(agent.planningIdentity, currentIdentity); err != nil {
		return nil, &analysis.AnalysisError{
			Code: analysis.ErrPlanningContextMismatch, Engine: analysis.EnginePostgreSQL, Stage: analysis.StageExplain,
			Message: err.Error(), Cause: err,
		}
	}
	plan, err := pgexplain.Execute(ctx, agent.store.SQLDB(), sqlText, agent.server.Raw)
	if err != nil {
		if mapped := parserErrorOrNil(err); mapped != nil {
			return nil, mapped
		}
		return nil, &analysis.AnalysisError{
			Code: analysis.ErrExplain, Engine: analysis.EnginePostgreSQL, Stage: analysis.StageExplain,
			Message: "execute PostgreSQL JSON EXPLAIN", Cause: err,
		}
	}
	return plan, nil
}

// AnalyzeRuntimePlan consumes a caller-provided PostgreSQL JSON EXPLAIN plan.
// It never connects to PostgreSQL or executes the represented statement. Runtime
// diagnostics are emitted only when ANALYZE fields are present in the input.
func (agent *AnalysisAgent) AnalyzeRuntimePlan(ctx context.Context, raw []byte, serverVersion string, options ...analysis.RequestOption) (*analysis.AnalyzeResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if agent == nil {
		return nil, &analysis.AnalysisError{
			Code: analysis.ErrExplain, Engine: analysis.EnginePostgreSQL, Stage: analysis.StageExplain,
			Message: "caller-provided PostgreSQL plan analysis requires a non-nil AnalysisAgent",
		}
	}
	if serverVersion == "" {
		serverVersion = agent.server.Raw
	}
	plan, err := pgexplain.Decode(raw, serverVersion)
	if err != nil {
		return nil, &analysis.AnalysisError{
			Code: analysis.ErrExplain, Engine: analysis.EnginePostgreSQL, Stage: analysis.StageExplain,
			Message: "decode caller-provided PostgreSQL JSON EXPLAIN plan", Cause: err,
		}
	}
	language := agent.resolveLanguage(options...)
	result := &analysis.Result{
		Engine: analysis.EnginePostgreSQL, EngineVersion: serverVersion,
		Profile: runtimePlanProfile(agent, serverVersion), Capabilities: agent.Capabilities(),
		Status: analysis.AnalysisStatusComplete, Language: language,
		Issues: agent.optimizerRegistry().Analyze(&pgoptimizer.AnalyzeContext{
			Plan: plan, Language: language, Catalog: agent.catalog,
		}),
		NativeExplain: pgexplain.Summarize(plan),
	}
	if result.NativeExplain != nil && len(result.NativeExplain.Limitations) > 0 {
		result.Status = analysis.AnalysisStatusPartial
		result.Unsupported = append(result.Unsupported, result.NativeExplain.Limitations...)
	}
	return agent.buildReport(result, "PROVIDED_RUNTIME_PLAN", analysis.ResolveRequestOptions(options...)), nil
}

func runtimePlanProfile(agent *AnalysisAgent, serverVersion string) analysis.VersionProfile {
	if agent != nil && agent.profile.ID != "" && (serverVersion == "" || serverVersion == agent.server.Raw) {
		return agent.VersionProfile()
	}
	version := strings.TrimSpace(serverVersion)
	end := 0
	for end < len(version) && version[end] >= '0' && version[end] <= '9' {
		end++
	}
	if end == 0 {
		return analysis.VersionProfile{}
	}
	major, err := strconv.Atoi(version[:end])
	if err != nil {
		return analysis.VersionProfile{}
	}
	selected, err := profile.ForServerVersionNum(major * 10000)
	if err != nil {
		return analysis.VersionProfile{}
	}
	return selected.Public()
}

// Analyze performs the PostgreSQL connected parser, identity, metadata,
// binding, native EXPLAIN, dynamic-rule, and index-recommendation pipeline.
func (agent *AnalysisAgent) Analyze(ctx context.Context, sqlText string, options ...analysis.RequestOption) (*analysis.AnalyzeResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	statement, err := parser.Parse(sqlText)
	if err != nil {
		return nil, mapParserError(err)
	}
	if agent == nil || agent.store == nil {
		return nil, &analysis.AnalysisError{
			Code: analysis.ErrExplain, Engine: analysis.EnginePostgreSQL, Stage: analysis.StageMetadata,
			Message: "PostgreSQL connected analysis requires a DSN",
		}
	}
	language := agent.resolveLanguage(options...)
	planningBefore, err := agent.store.PlanningContext(ctx)
	if err != nil {
		return nil, connectedStageError(analysis.StageMetadata, "capture PostgreSQL planning context", err)
	}
	beforeIdentity := planningBefore.Identity(agent.profile.ID, "")
	if err := pgdb.ComparePlanningIdentities(agent.planningIdentity, beforeIdentity); err != nil {
		return nil, connectedStageError(analysis.StageMetadata, err.Error(), err)
	}

	requests := relationRequests(statement)
	resolved, err := pgdb.ResolveRelationOIDs(ctx, agent.store.SQLDB(), requests)
	if err != nil {
		return nil, connectedStageError(analysis.StageBind, "resolve PostgreSQL relation OIDs", err)
	}
	oids := make([]uint32, 0, len(resolved))
	catalog := make([]parser.RelationMetadata, 0, len(resolved))
	for _, relation := range resolved {
		oids = append(oids, relation.OID)
		catalog = append(catalog, parser.RelationMetadata{
			OID: relation.OID, NamespaceOID: relation.NamespaceOID, Schema: relation.Schema, Name: relation.Name,
		})
	}
	relations, err := pgdb.NewCollector(agent.store.SQLDB()).Collect(ctx, oids, pgdb.MetadataStats)
	if err != nil {
		return nil, connectedStageError(analysis.StageMetadata, "collect PostgreSQL metadata/statistics", err)
	}
	searchPath := make([]string, 0, len(planningBefore.SearchPath))
	for _, namespace := range planningBefore.SearchPath {
		searchPath = append(searchPath, namespace.Name)
	}
	bound, err := parser.Bind(statement, catalog, searchPath)
	if err != nil {
		return nil, connectedStageError(analysis.StageBind, "bind PostgreSQL statement", err)
	}
	plan, err := agent.NativeExplain(ctx, sqlText)
	if err != nil {
		return nil, err
	}
	var specialIndexes *pgdb.SpecialIndexCapabilities
	if pgoptimizer.NeedsSpecialIndexCapabilities(statement) {
		specialIndexes, err = pgdb.CollectSpecialIndexCapabilities(ctx, agent.store.SQLDB(), oids)
		if err != nil {
			return nil, connectedStageError(analysis.StageMetadata, "collect PostgreSQL special index evidence", err)
		}
	}
	planningAfter, err := agent.store.PlanningContext(ctx)
	if err != nil {
		return nil, connectedStageError(analysis.StageMetadata, "recapture PostgreSQL planning context", err)
	}
	snapshot := pgdb.SnapshotDigest(relations)
	requestIdentity := planningBefore.Identity(agent.profile.ID, snapshot)
	if err := pgdb.ComparePlanningIdentities(requestIdentity, planningAfter.Identity(agent.profile.ID, snapshot)); err != nil {
		return nil, connectedStageError(analysis.StageMetadata, err.Error(), err)
	}

	registry := agent.optimizerRegistry()
	issues := registry.Analyze(&pgoptimizer.AnalyzeContext{
		Statement: statement, Bound: bound, Relations: relations, Plan: plan, Language: language, Catalog: agent.catalog, SpecialIndexes: specialIndexes,
		BuiltinOperatorsVisible: builtinOperatorsVisible(planningBefore),
	})
	warnings := statisticsDiagnostics(statement, bound, relations, agent.catalog, language)
	candidateGroups := pgoptimizer.GenerateStatementIndexCandidates(statement, bound, relations)
	issues = attachIndexRecommendations(issues, &warnings, plan, candidateGroups, agent.catalog, language)
	var whatIf *analysis.WhatIfEvaluation
	if len(candidateGroups) > 0 {
		whatIf, err = agent.evaluateWhatIf(ctx, sqlText, planningBefore, requestIdentity, plan, relations, candidateGroups)
		if err != nil {
			return nil, connectedStageError(analysis.StageCost, "configure PostgreSQL internal cost model", err)
		}
	}
	summary := pgexplain.Summarize(plan)
	result := &analysis.Result{
		SQL: sqlText, Engine: analysis.EnginePostgreSQL, EngineVersion: agent.server.Raw,
		Profile: agent.VersionProfile(), Capabilities: agent.Capabilities(), Status: analysis.AnalysisStatusComplete,
		Language: language,
		Issues:   issues, NativeExplain: summary, WhatIf: whatIf, Warnings: warnings,
	}
	for _, relation := range relations {
		result.TablesAnalyzed = append(result.TablesAnalyzed, analysis.RelationRef{Schema: relation.Schema, Relation: relation.Name})
	}
	agent.cacheRelations(requestIdentity, relations)
	if summary != nil && len(summary.Limitations) > 0 {
		result.Unsupported = append(result.Unsupported, summary.Limitations...)
	}
	if whatIf != nil && whatIf.Status != analysis.WhatIfComplete {
		result.Unsupported = append(result.Unsupported, whatIf.Unsupported...)
	}
	if len(result.Warnings) > 0 || len(result.Unsupported) > 0 {
		result.Status = analysis.AnalysisStatusPartial
	}
	return agent.buildReport(result, "CONNECTED", analysis.ResolveRequestOptions(options...)), nil
}

func (agent *AnalysisAgent) evaluateInternalWhatIf(planning pgdb.PlanningContext, identity pgdb.PlanningIdentity, plan *pgexplain.NativePlan, relations []*pgdb.Relation, candidates []pgoptimizer.RelationCandidates) (*analysis.WhatIfEvaluation, error) {
	settings, err := pgcost.SettingsFromPlanningContext(planning)
	if err != nil {
		return nil, err
	}
	return pgcost.EvaluateInternal(pgcost.InternalRequest{
		Profile: agent.profile.ID, ServerVersion: agent.server.Raw, Identity: identity,
		Settings: settings, Plan: plan, Relations: relations, Candidates: candidates,
	}), nil
}

func (agent *AnalysisAgent) evaluateWhatIf(ctx context.Context, sqlText string, planning pgdb.PlanningContext, identity pgdb.PlanningIdentity, plan *pgexplain.NativePlan, relations []*pgdb.Relation, candidateGroups []pgoptimizer.RelationCandidates) (*analysis.WhatIfEvaluation, error) {
	evaluateInternal := func() (*analysis.WhatIfEvaluation, error) {
		return agent.evaluateInternalWhatIf(planning, identity, plan, relations, candidateGroups)
	}
	if agent.options.agentConfig.OptimizationConfig.HypoPGMode == HypoPGDisabled {
		return evaluateInternal()
	}
	candidates := make([]pgoptimizer.IndexCandidate, 0)
	for _, group := range candidateGroups {
		candidates = append(candidates, group.Candidates...)
	}
	var nativeResult *analysis.WhatIfEvaluation
	var nativeErr error
	if agent.hypoPGProvider == nil {
		nativeErr = fmt.Errorf("HypoPG provider is not initialized")
	} else {
		nativeResult, nativeErr = agent.hypoPGProvider.Evaluate(ctx, pgnative.Request{
			SQL: sqlText, Profile: agent.profile.ID, ServerVersion: agent.server.Raw,
			Identity: identity, Candidates: candidates,
		})
	}
	if nativeErr == nil && nativeResult != nil &&
		nativeResult.Provider == analysis.CostProviderPostgreSQLNativeHypoPG &&
		nativeResult.ModelIdentity.Provider == analysis.CostProviderPostgreSQLNativeHypoPG &&
		nativeResult.ModelIdentity.Unit == "POSTGRESQL_NATIVE_COST" {
		return nativeResult, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if nativeErr == nil {
		nativeErr = fmt.Errorf("HypoPG returned an invalid provider identity")
	}
	if agent.options.agentConfig.OptimizationConfig.HypoPGMode == HypoPGRequired {
		return nil, &analysis.AnalysisError{
			Code: analysis.ErrProviderUnavailable, Engine: analysis.EnginePostgreSQL,
			Stage: analysis.StageProvider, Capability: analysis.CapabilityHypoPG,
			Message: "required HypoPG provider is unavailable or failed", Cause: nativeErr,
		}
	}
	internalResult, err := evaluateInternal()
	if err != nil {
		return nil, err
	}
	internalResult.Warnings = append(internalResult.Warnings, analysis.Diagnostic{
		Code: analysis.DiagnosticProviderFallback, Stage: analysis.StageProvider, Feature: "hypopg",
		Message: "HypoPG was unavailable or failed; all native intermediate results were discarded and the internal baseline and candidates were recomputed.",
	})
	if internalResult.Status == analysis.WhatIfComplete {
		internalResult.Status = analysis.WhatIfPartial
	}
	return internalResult, nil
}

// AnalyzeStatic parses one statement and runs PostgreSQL AST-only rules. It
// never accesses connected services, metadata, or EXPLAIN.
func (agent *AnalysisAgent) AnalyzeStatic(ctx context.Context, sql string, options ...analysis.RequestOption) (*analysis.AnalyzeResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	language := agent.resolveLanguage(options...)
	statement, err := parser.Parse(sql)
	if err != nil {
		return nil, mapParserError(err)
	}
	result := &analysis.Result{
		SQL:           sql,
		Engine:        analysis.EnginePostgreSQL,
		EngineVersion: agent.server.Raw,
		Profile:       agent.VersionProfile(),
		Capabilities:  agent.Capabilities(),
		Status:        analysis.AnalysisStatusComplete,
		Language:      language,
		Issues:        pgoptimizer.AnalyzeStaticWithCatalogAndPolicies(statement, language, agent.catalog, agent.rulePolicy(), agent.diagnosticPolicy()),
	}
	return agent.buildReport(result, "STATIC", analysis.ResolveRequestOptions(options...)), nil
}

// AnalyzeDDL parses and audits one supported destructive PostgreSQL DDL
// statement. A connected agent augments the AST finding with read-only catalog
// evidence; the statement is never executed or sent to EXPLAIN.
func (agent *AnalysisAgent) AnalyzeDDL(ctx context.Context, sqlText string, options ...analysis.RequestOption) (*analysis.AnalyzeResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	statement, err := parser.ParseDDL(sqlText)
	if err != nil {
		return nil, mapParserError(err)
	}
	language := agent.resolveLanguage(options...)
	var messageCatalog *sqli18n.Catalog
	if agent != nil {
		messageCatalog = agent.catalog
	}
	var ddlCatalog *pgdb.DDLCatalog
	var metadataDiagnostic *analysis.Diagnostic
	if agent != nil && statement.Kind != parser.DDLDropDatabase {
		collector := agent.collectDDLCatalog
		if collector == nil && agent.store != nil {
			collector = func(ctx context.Context, requests []pgdb.DDLRelationRequest, targetTypes []string) (*pgdb.DDLCatalog, error) {
				return pgdb.CollectDDLCatalog(ctx, agent.store.SQLDB(), requests, targetTypes)
			}
		}
		if collector != nil {
			requests := make([]pgdb.DDLRelationRequest, 0, len(statement.Relations))
			for ordinal, relation := range statement.Relations {
				requests = append(requests, pgdb.DDLRelationRequest{
					Ordinal: ordinal, Schema: relation.Schema.Value, Name: relation.Name.Value,
				})
			}
			targetTypes := make([]string, 0, len(statement.Commands))
			for _, command := range statement.Commands {
				if command.Kind == parser.DDLAlterColumnType && command.NewType != "" {
					targetTypes = append(targetTypes, command.NewType)
				}
			}
			ddlCatalog, err = collector(ctx, requests, targetTypes)
			if err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return nil, ctxErr
				}
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return nil, err
				}
			}
			if err != nil || ddlCatalog == nil {
				ddlCatalog = nil
				metadataDiagnostic = &analysis.Diagnostic{
					Code: analysis.DiagnosticMetadataUnavailable, Stage: analysis.StageMetadata, Feature: "ddl_catalog",
					Message: pgoptimizer.CriticalDDLMetadataFailureDescription(messageCatalog, language),
				}
			}
		}
	}
	result := &analysis.Result{
		SQL: sqlText, Engine: analysis.EnginePostgreSQL, Status: analysis.AnalysisStatusComplete, Language: language,
		Issues: pgoptimizer.AnalyzeCriticalDDLWithPolicies(statement, ddlCatalog, language, messageCatalog, agent.rulePolicy(), agent.diagnosticPolicy()),
	}
	if metadataDiagnostic != nil {
		result.Warnings = append(result.Warnings, *metadataDiagnostic)
		result.Status = analysis.AnalysisStatusPartial
	}
	for _, nodeType := range statement.UnsupportedNodes {
		result.Unsupported = append(result.Unsupported, analysis.Diagnostic{
			Code: analysis.DiagnosticUnknownASTNode, Stage: analysis.StageParse, Feature: nodeType,
			Message: pgoptimizer.CriticalDDLUnsupportedDescription(messageCatalog, language, nodeType),
		})
	}
	if len(result.Unsupported) > 0 {
		result.Status = analysis.AnalysisStatusPartial
	}
	if agent != nil {
		result.EngineVersion = agent.server.Raw
		result.Profile = agent.VersionProfile()
		result.Capabilities = agent.Capabilities()
	}
	for ordinal := range statement.Relations {
		if relation := ddlCatalog.Relation(ordinal); relation != nil {
			result.TablesAnalyzed = append(result.TablesAnalyzed, analysis.RelationRef{Schema: relation.Schema, Relation: relation.Name})
		}
	}
	return agent.buildReport(result, "DDL", analysis.ResolveRequestOptions(options...)), nil
}

// AnalyzeDDLBatch reviews an ordered migration script. Analyze, AnalyzeStatic,
// and AnalyzeDDL remain one-statement. The script is never executed or EXPLAINed.
func (agent *AnalysisAgent) AnalyzeDDLBatch(ctx context.Context, sqlText string, options ...analysis.RequestOption) (*analysis.AnalyzeResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	batch, err := parser.ParseDDLBatch(sqlText)
	if err != nil {
		return nil, mapParserError(err)
	}
	language := agent.resolveLanguage(options...)
	var messageCatalog *sqli18n.Catalog
	if agent != nil {
		messageCatalog = agent.catalog
	}
	var ddlCatalog *pgdb.DDLCatalog
	var metadataDiagnostic *analysis.Diagnostic
	requests := make([]pgdb.DDLRelationRequest, 0)
	ordinal := 0
	for _, statement := range batch.Statements {
		if statement == nil || statement.Kind == parser.DDLDropDatabase {
			continue
		}
		for _, relation := range statement.Relations {
			requests = append(requests, pgdb.DDLRelationRequest{Ordinal: ordinal, Schema: relation.Schema.Value, Name: relation.Name.Value})
			ordinal++
		}
	}
	if agent != nil && len(requests) > 0 {
		collector := agent.collectDDLCatalog
		if collector == nil && agent.store != nil {
			collector = func(ctx context.Context, requests []pgdb.DDLRelationRequest, targetTypes []string) (*pgdb.DDLCatalog, error) {
				return pgdb.CollectDDLCatalog(ctx, agent.store.SQLDB(), requests, targetTypes)
			}
		}
		if collector != nil {
			ddlCatalog, err = collector(ctx, requests, nil)
			if err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return nil, ctxErr
				}
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return nil, err
				}
			}
			if err != nil || ddlCatalog == nil {
				ddlCatalog = nil
				metadataDiagnostic = &analysis.Diagnostic{
					Code: analysis.DiagnosticMetadataUnavailable, Stage: analysis.StageMetadata, Feature: "ddl_catalog",
					Message: pgoptimizer.CriticalDDLMetadataFailureDescription(messageCatalog, language),
				}
			}
		}
	}
	result := &analysis.Result{
		SQL: sqlText, Engine: analysis.EnginePostgreSQL, Status: analysis.AnalysisStatusComplete, Language: language,
		Issues: pgoptimizer.AnalyzeCriticalDDLBatchWithPolicies(batch, ddlCatalog, language, messageCatalog, agent.rulePolicy(), agent.diagnosticPolicy()),
	}
	if metadataDiagnostic != nil {
		result.Warnings = append(result.Warnings, *metadataDiagnostic)
		result.Status = analysis.AnalysisStatusPartial
	}
	for _, statement := range batch.Statements {
		for _, nodeType := range statement.UnsupportedNodes {
			result.Unsupported = append(result.Unsupported, analysis.Diagnostic{
				Code: analysis.DiagnosticUnknownASTNode, Stage: analysis.StageParse, Feature: nodeType,
				Message: pgoptimizer.CriticalDDLUnsupportedDescription(messageCatalog, language, nodeType),
			})
		}
	}
	if len(result.Unsupported) > 0 {
		result.Status = analysis.AnalysisStatusPartial
	}
	if agent != nil {
		result.EngineVersion = agent.server.Raw
		result.Profile = agent.VersionProfile()
		result.Capabilities = agent.Capabilities()
	}
	return agent.buildReport(result, "DDL_BATCH", analysis.ResolveRequestOptions(options...)), nil
}

func (agent *AnalysisAgent) resolveLanguage(options ...analysis.RequestOption) string {
	request := analysis.ResolveRequestOptions(options...)
	if request.Language != "" {
		return request.Language
	}
	if agent != nil && agent.options.language != "" {
		return agent.options.language
	}
	return "en"
}

func (agent *AnalysisAgent) rulePolicy() pgoptimizer.RulePolicy {
	if agent == nil {
		return pgoptimizer.DefaultRulePolicy()
	}
	return agent.options.agentConfig.RulePolicy
}

func (agent *AnalysisAgent) diagnosticPolicy() analysis.DiagnosticPolicy {
	if agent == nil {
		return analysis.DefaultDiagnosticPolicy()
	}
	return agent.options.agentConfig.DiagnosticPolicy
}

func (agent *AnalysisAgent) optimizerRegistry() *pgoptimizer.Registry {
	if agent == nil {
		return pgoptimizer.NewDefaultRegistry()
	}
	config := agent.options.agentConfig
	return pgoptimizer.NewDefaultRegistryWithPolicies(config.RulePolicy, config.DiagnosticPolicy)
}

// RenderResult re-renders every message-backed field of a previously produced
// result in the requested language without re-running parsing, metadata
// collection, or EXPLAIN. It renders from the persisted MessageRef values and
// therefore works on a result restored from storage. The input result is not
// mutated; an isolated copy with re-rendered text is returned.
func (agent *AnalysisAgent) RenderResult(result *analysis.AnalyzeResult, lang string) *analysis.AnalyzeResult {
	var catalog *sqli18n.Catalog
	if agent != nil {
		catalog = agent.catalog
	}
	return pgoptimizer.RenderResult(result, catalog, lang)
}

// RenderMessage re-renders one persisted message reference in the requested
// language, falling back to the persisted default text when the template is
// unknown or has no translation for that language.
func (agent *AnalysisAgent) RenderMessage(ref *analysis.MessageRef, lang string) string {
	var catalog *sqli18n.Catalog
	if agent != nil {
		catalog = agent.catalog
	}
	return pgoptimizer.RenderMessage(catalog, lang, ref)
}

func relationRequests(statement *parser.Statement) []pgdb.RelationRequest {
	if statement == nil {
		return nil
	}
	cteReferences := parser.ResolveCTEReferences(statement)
	requests := make([]pgdb.RelationRequest, 0, len(statement.Relations))
	for index, relation := range statement.Relations {
		if cteReferences[index] >= 0 {
			continue
		}
		requests = append(requests, pgdb.RelationRequest{
			Position: relation.Location.StartOffset, Schema: relation.Schema.Value, Name: relation.Name.Value,
		})
	}
	return requests
}

func attachIndexRecommendations(issues []*analysis.Issue, warnings *[]analysis.Diagnostic, plan *pgexplain.NativePlan, groups []pgoptimizer.RelationCandidates, catalog *sqli18n.Catalog, language string) []*analysis.Issue {
	sequential := make(map[string]struct{})
	var visit func(*pgexplain.PlanNode)
	visit = func(node *pgexplain.PlanNode) {
		if node == nil {
			return
		}
		if node.NodeType == "Seq Scan" || node.NodeType == "Parallel Seq Scan" {
			sequential[node.Schema+"\x00"+node.Relation] = struct{}{}
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	if plan != nil {
		visit(plan.Root)
	}
	for _, group := range groups {
		if group.Relation == nil {
			continue
		}
		if _, scanned := sequential[group.Relation.Schema+"\x00"+group.Relation.Name]; !scanned {
			continue
		}
		var target *analysis.Issue
		for _, issue := range issues {
			if issue.Rule == "PG.SEQUENTIAL_SCAN" && issue.Schema == group.Relation.Schema && issue.Table == group.Relation.Name {
				target = issue
				break
			}
		}
		if target == nil {
			target = pgoptimizer.DescribeIndexRecommendationIssue(&analysis.Issue{
				Rule: "PG.INDEX_RECOMMENDATION", Source: analysis.IssueSourceCombined, Category: "PERFORMANCE",
				Type: "INDEX_RECOMMENDATION", Severity: analysis.SeverityInfo, Clause: "WHERE",
				Schema: group.Relation.Schema, Table: group.Relation.Name,
			}, catalog, language)
			issues = append(issues, target)
		}
		for _, candidate := range group.Candidates {
			if candidate.Suggestion != nil {
				candidate.SuggestionLanguage(catalog, language)
				target.Suggestions = append(target.Suggestions, candidate.Suggestion)
			}
			if !candidate.Safe {
				*warnings = append(*warnings, candidate.Diagnostic)
			}
		}
	}
	return issues
}

func connectedStageError(stage analysis.AnalysisStage, message string, cause error) error {
	code := analysis.ErrExplain
	capability := analysis.CapabilityID("")
	var permissionErr *pgdb.StatisticsPermissionError
	if errors.As(cause, &permissionErr) {
		code = analysis.ErrInsufficientPrivileges
		capability = analysis.CapabilityStatistics
		message = permissionErr.Error()
		return &analysis.AnalysisError{
			Code: code, Engine: analysis.EnginePostgreSQL, Stage: stage, Capability: capability, Message: message, Cause: cause,
		}
	}
	if stage == analysis.StageBind || stage == analysis.StageMetadata {
		code = analysis.ErrPlanningContextMismatch
	}
	return &analysis.AnalysisError{
		Code: code, Engine: analysis.EnginePostgreSQL, Stage: stage, Capability: capability, Message: message, Cause: cause,
	}
}

func (agent *AnalysisAgent) cacheRelations(identity pgdb.PlanningIdentity, relations []*pgdb.Relation) {
	agent.metadataMu.Lock()
	defer agent.metadataMu.Unlock()
	if agent.metadataClosed {
		return
	}
	for _, relation := range relations {
		key := pgdb.MetadataCacheKey{Identity: identity, Level: pgdb.MetadataStats, RelationOID: relation.OID}
		agent.metadataCache.Put(key, relation)
	}
}

// InvalidateTableInfoCache removes every cached level for a named relation.
func (agent *AnalysisAgent) InvalidateTableInfoCache(schemaName, tableName string) {
	if agent == nil || agent.metadataCache == nil {
		return
	}
	agent.metadataCache.InvalidateName(schemaName, tableName)
}

// InvalidateTableCacheAll removes every cached level for a named relation.
func (agent *AnalysisAgent) InvalidateTableCacheAll(schemaName, tableName string) {
	agent.InvalidateTableInfoCache(schemaName, tableName)
}

// Close releases PostgreSQL-owned resources and drops cached metadata. In-flight
// analyses cannot repopulate the cache after Close. It is safe to call repeatedly.
func (agent *AnalysisAgent) Close() {
	if agent == nil {
		return
	}
	agent.closeOnce.Do(func() {
		agent.metadataMu.Lock()
		agent.metadataClosed = true
		if agent.metadataCache != nil {
			agent.metadataCache.Clear()
		}
		agent.metadataMu.Unlock()
		if agent.store != nil {
			_ = agent.store.Close()
		}
	})
}

func (agent *AnalysisAgent) unimplemented(ctx context.Context, stage analysis.AnalysisStage, message string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	profileID := agent.VersionProfile().ID
	if profileID != "" {
		message = fmt.Sprintf("%s for %s", message, profileID)
	}
	return &analysis.AnalysisError{
		Code:    analysis.ErrUnsupportedSQLShape,
		Engine:  analysis.EnginePostgreSQL,
		Stage:   stage,
		Message: message,
	}
}

func mapParserError(err error) error {
	code := analysis.ErrParseError
	var parameterized *parser.ParameterizedSQLError
	var unsupported *parser.UnsupportedStatementError
	switch {
	case errors.As(err, &parameterized):
		code = analysis.ErrUnsupportedParameterizedSQL
	case errors.As(err, &unsupported):
		code = analysis.ErrUnsupportedSQLShape
	}
	return &analysis.AnalysisError{
		Code:    code,
		Engine:  analysis.EnginePostgreSQL,
		Stage:   analysis.StageParse,
		Message: err.Error(),
		Cause:   err,
	}
}

func parserErrorOrNil(err error) error {
	var syntax *parser.SyntaxError
	var multiple *parser.MultipleStatementsError
	var parameterized *parser.ParameterizedSQLError
	var unsupported *parser.UnsupportedStatementError
	if errors.As(err, &syntax) || errors.As(err, &multiple) || errors.As(err, &parameterized) || errors.As(err, &unsupported) {
		return mapParserError(err)
	}
	return nil
}
