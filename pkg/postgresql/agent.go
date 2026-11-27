// Package postgresql provides an analysis.Agent implementation for PostgreSQL.
// Its parser, metadata, EXPLAIN, rules, cost model, and caches are independent
// from the existing MySQL pipeline.
package postgresql

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisreport"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	pgnative "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/cost/native_hypopg"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	pgoptimizer "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/profile"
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
	lifecycleMu       sync.Mutex
	active            sync.WaitGroup
	closeDone         chan struct{}
	initializing      chan struct{}
	retryAfter        time.Time
	initErr           error
	dsn               string
	openResources     func(context.Context, string) (*onlineResources, error)
	closePool         func()
	// metadataMu serializes cacheRelations with Close and protects metadataClosed.
	metadataMu     sync.Mutex
	metadataClosed bool
}

var _ analysis.Agent = (*AnalysisAgent)(nil)

// NewAnalysisAgent validates and freezes local configuration without connecting.
// Empty DSNs enable offline analysis. A nonempty DSN is checked syntactically;
// authentication, server discovery and metadata wait for the first online request.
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
	if err := validateDefaultSchema(resolved.defaultSchema); err != nil {
		return nil, err
	}
	if resolved.ruleSetErr != nil {
		return nil, resolved.ruleSetErr
	}
	config, err := resolved.agentConfig.Resolve()
	if err != nil {
		return nil, err
	}
	resolved.agentConfig = config.Clone()
	if resolved.registry != nil {
		if err := resolved.registry.Validate(); err != nil {
			return nil, fmt.Errorf("configure PostgreSQL rule registry: %w", err)
		}
		resolved.registry = resolved.registry.WithPolicies(config.RulePolicy, config.DiagnosticPolicy)
	}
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
	if dsn != "" {
		if _, err := pgx.ParseConfig(dsn); err != nil {
			return nil, errors.New("invalid PostgreSQL DSN")
		}
	}
	cache := pgdb.NewMetadataCache()
	if resolved.metadataCache != nil {
		cache.Close()
		cache = pgdb.NewMetadataCacheWithConfig(resolved.metadataCache)
	}
	return &AnalysisAgent{dsn: dsn, options: resolved, capabilities: offlineCapabilities, metadataCache: cache, catalog: catalog}, nil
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
	agent.lifecycleMu.Lock()
	defer agent.lifecycleMu.Unlock()
	return agent.server
}

// VersionProfile returns the selected 16/17 profile, or zero values offline.
func (agent *AnalysisAgent) VersionProfile() analysis.VersionProfile {
	if agent == nil {
		return analysis.VersionProfile{}
	}
	agent.lifecycleMu.Lock()
	defer agent.lifecycleMu.Unlock()
	return agent.profile.Public()
}

// Capabilities returns a copy in stable ID order.
func (agent *AnalysisAgent) Capabilities() []analysis.CapabilityStatus {
	if agent == nil {
		return nil
	}
	agent.lifecycleMu.Lock()
	defer agent.lifecycleMu.Unlock()
	return append([]analysis.CapabilityStatus(nil), agent.capabilities...)
}

// Explain safely plans one non-parameterized statement without ANALYZE and
// returns only the stable public summary.
func (agent *AnalysisAgent) Explain(ctx context.Context, sql string, options ...analysis.RequestOption) (*analysis.ExplainResult, error) {
	if err := agent.accept(ctx); err != nil {
		return nil, err
	}
	defer agent.active.Done()
	request := freezePostgreSQLRequest(options)
	if _, err := agent.staticDefaultSchema(request, false); err != nil {
		return nil, err
	}
	stages := newExecutionStages()
	for _, i := range []int{1, 4, 5} {
		stages.set(i, analysis.ExecutionStatusSkipped, "NOT_REQUESTED")
	}
	result := &analysis.ExplainResult{SQL: sql, Engine: analysis.EnginePostgreSQL, Status: analysis.AnalysisStatusPartial}
	currentStage := 0
	finish := func(err error) (*analysis.ExplainResult, error) {
		if err != nil {
			stages.failed(currentStage, err, "EXPLAIN_UNAVAILABLE")
		}
		result.EngineVersion, result.Profile, result.Capabilities = agent.ServerVersion().Raw, agent.VersionProfile(), agent.Capabilities()
		result.Execution = agent.finishExecution(nil, sql, "EXPLAIN", request, stages).Execution
		if result.NativeExplain != nil {
			result.Execution.Status, result.Execution.ReportStatus = analysis.ExecutionStatusCompleted, analysis.ReportStatusAvailable
		}
		result.Canonicalize()
		return result, err
	}
	if _, err := parser.Parse(sql); err != nil {
		return finish(mapParserError(err))
	}
	stages.set(0, analysis.ExecutionStatusCompleted, "")
	currentStage = 2
	if err := agent.ensureOnline(ctx); err != nil {
		return finish(connectedStageError(analysis.StageExplain, "PostgreSQL EXPLAIN requires an available connection", err))
	}
	stages.set(2, analysis.ExecutionStatusCompleted, "")
	currentStage = 3
	plan, err := agent.nativeExplain(ctx, sql)
	if err != nil {
		return finish(err)
	}
	stages.set(3, analysis.ExecutionStatusCompleted, "")
	result.NativeExplain = pgexplain.Summarize(plan)
	result.Status = analysis.AnalysisStatusComplete
	if len(result.NativeExplain.Limitations) > 0 {
		result.Status = analysis.AnalysisStatusPartial
		result.Unsupported = append(result.Unsupported, result.NativeExplain.Limitations...)
	}
	return finish(nil)
}

// NativeExplain returns the PostgreSQL-native decoded plan for callers that
// explicitly opt into the engine extension API.
func (agent *AnalysisAgent) NativeExplain(ctx context.Context, sqlText string) (*pgexplain.NativePlan, error) {
	if err := agent.accept(ctx); err != nil {
		return nil, err
	}
	defer agent.active.Done()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := parser.Parse(sqlText); err != nil {
		return nil, mapParserError(err)
	}
	if err := agent.ensureOnline(ctx); err != nil {
		return nil, connectedStageError(analysis.StageExplain, "PostgreSQL EXPLAIN requires an available connection", err)
	}
	return agent.nativeExplain(ctx, sqlText)
}

func (agent *AnalysisAgent) nativeExplain(ctx context.Context, sqlText string) (*pgexplain.NativePlan, error) {
	planning, err := agent.store.PlanningContext(ctx)
	if err != nil {
		return nil, connectedStageError(analysis.StageExplain, "capture PostgreSQL planning context before EXPLAIN", err)
	}
	currentIdentity := planning.Identity(agent.profile.ID, agent.planningIdentity.SnapshotDigest)
	if err := pgdb.ComparePlanningIdentities(agent.planningIdentity, currentIdentity); err != nil {
		return nil, &analysis.AnalysisError{
			Code: analysis.ErrPlanningContextMismatch, Engine: analysis.EnginePostgreSQL, Stage: analysis.StageExplain,
			Message: err.Error(), Cause: err,
		}
	}
	plan, err := pgexplain.Execute(ctx, agent.store.SQLDB(), sqlText, agent.ServerVersion().Raw)
	if err != nil {
		if mapped := parserErrorOrNil(err); mapped != nil {
			return nil, mapped
		}
		return nil, connectedStageError(analysis.StageExplain, "execute PostgreSQL JSON EXPLAIN", err)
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
		return nil, &analysis.AnalysisError{Code: analysis.ErrExplain, Engine: analysis.EnginePostgreSQL, Stage: analysis.StageExplain, Message: "caller-provided PostgreSQL plan analysis requires a non-nil AnalysisAgent"}
	}
	if err := agent.accept(ctx); err != nil {
		return nil, err
	}
	defer agent.active.Done()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	request := freezePostgreSQLRequest(options)
	if _, err := agent.staticDefaultSchema(request, false); err != nil {
		return nil, err
	}
	registry, err := agent.requestRegistry(request)
	if err != nil {
		return nil, err
	}
	if agent == nil {
		return nil, &analysis.AnalysisError{
			Code: analysis.ErrExplain, Engine: analysis.EnginePostgreSQL, Stage: analysis.StageExplain,
			Message: "caller-provided PostgreSQL plan analysis requires a non-nil AnalysisAgent",
		}
	}
	if serverVersion == "" {
		serverVersion = agent.ServerVersion().Raw
	}
	plan, err := pgexplain.Decode(raw, serverVersion)
	if err != nil {
		return nil, &analysis.AnalysisError{
			Code: analysis.ErrExplain, Engine: analysis.EnginePostgreSQL, Stage: analysis.StageExplain,
			Message: "decode caller-provided PostgreSQL JSON EXPLAIN plan", Cause: err,
		}
	}
	language := agent.requestLanguage(request)
	result := &analysis.Result{
		Engine: analysis.EnginePostgreSQL, EngineVersion: serverVersion,
		Profile: runtimePlanProfile(agent, serverVersion), Capabilities: agent.Capabilities(),
		Status: analysis.AnalysisStatusComplete, Language: language,
		Issues: registry.Analyze(&pgoptimizer.AnalyzeContext{
			Plan: plan, Language: language, Catalog: agent.catalog,
		}),
		NativeExplain: pgexplain.Summarize(plan),
	}
	result.Recording = &analysis.Recording{NativeAccesses: recordNativeAccesses(plan, nil, nil)}
	if result.NativeExplain != nil && len(result.NativeExplain.Limitations) > 0 {
		result.Status = analysis.AnalysisStatusPartial
		result.Unsupported = append(result.Unsupported, result.NativeExplain.Limitations...)
	}
	return agent.buildReport(result, "PROVIDED_RUNTIME_PLAN", request), nil
}

func runtimePlanProfile(agent *AnalysisAgent, serverVersion string) analysis.VersionProfile {
	if agent != nil && agent.VersionProfile().ID != "" && (serverVersion == "" || serverVersion == agent.ServerVersion().Raw) {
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
	if err := agent.accept(ctx); err != nil {
		return nil, err
	}
	defer agent.active.Done()
	return agent.analyzeStages(ctx, sqlText, false, options)
}

func (agent *AnalysisAgent) analyzeStages(ctx context.Context, sqlText string, staticOnly bool, options []analysis.RequestOption) (*analysis.AnalyzeResult, error) {
	request := freezePostgreSQLRequest(options)
	defaultSchema, err := agent.staticDefaultSchema(request, staticOnly)
	if err != nil {
		return nil, err
	}
	registry, err := agent.requestRegistry(request)
	if err != nil {
		return nil, err
	}
	language, mode := agent.requestLanguage(request), "CONNECTED"
	if staticOnly {
		mode = "STATIC"
	}
	stages := newExecutionStages()
	currentStage := 0
	var facts *analysis.Result
	finish := func(err error) (*analysis.AnalyzeResult, error) {
		if err != nil && ctx.Err() != nil {
			err = errors.Join(err, ctx.Err())
		}
		if err != nil {
			stages.failed(currentStage, err, []string{"PARSE_FAILED", "STATIC_RULES_FAILED", "METADATA_UNAVAILABLE", "EXPLAIN_FAILED", "DYNAMIC_RULES_FAILED", "COST_FAILED"}[currentStage])
			var cleanupErr *pgnative.CleanupError
			if currentStage == 5 && errors.As(err, &cleanupErr) {
				stages.set(5, analysis.ExecutionStatusFailed, string(analysis.DiagnosticHypoPGCleanupFailed))
			}
			if currentStage == 1 && facts != nil && len(facts.Issues) > 0 {
				stages.set(1, analysis.ExecutionStatusPartial, stages[1].ReasonCode)
			}
		}
		return agent.finishExecution(facts, sqlText, mode, request, stages), err
	}
	statement, ddl, err := parser.ParseAnalysis(sqlText)
	if err != nil {
		return finish(mapParserError(err))
	}
	stages.set(0, analysis.ExecutionStatusCompleted, "")
	currentStage = 1
	facts = &analysis.Result{SQL: sqlText, Engine: analysis.EnginePostgreSQL, DefaultSchema: defaultSchema, Language: language, Status: analysis.AnalysisStatusComplete}
	if ddl != nil {
		facts.Issues = pgoptimizer.AnalyzeCriticalDDLWithPolicies(ddl, nil, language, agent.catalog, agent.rulePolicy(), agent.diagnosticPolicy())
		stages.set(1, analysis.ExecutionStatusCompleted, "")
		for i := 2; i < len(stages); i++ {
			stages.set(i, analysis.ExecutionStatusNotApplicable, "STATEMENT_NOT_APPLICABLE")
		}
		return finish(ctx.Err())
	}
	if staticOnly {
		facts.TablesAnalyzed = staticRelationNames(statement, defaultSchema)
	}
	prepared, err := registry.PrepareAnalysis(ctx, &pgoptimizer.AnalyzeContext{DefaultSchema: defaultSchema, Statement: statement, Language: language, Catalog: agent.catalog})
	if prepared != nil {
		facts.Issues = prepared.StaticFacts()
	}
	if err != nil {
		return finish(err)
	}
	stages.set(1, analysis.ExecutionStatusCompleted, "")
	if staticOnly {
		for i := 2; i < len(stages); i++ {
			stages.set(i, analysis.ExecutionStatusSkipped, "NOT_REQUESTED")
		}
		return finish(nil)
	}
	currentStage = 2
	if err := agent.ensureOnline(ctx); err != nil {
		return finish(connectedStageError(analysis.StageMetadata, "PostgreSQL connected analysis requires an available connection", err))
	}
	planningBefore, err := agent.store.PlanningContext(ctx)
	if err != nil {
		return finish(connectedStageError(analysis.StageMetadata, "capture PostgreSQL planning context", err))
	}
	beforeIdentity := planningBefore.Identity(agent.profile.ID, "")
	if err := pgdb.ComparePlanningIdentities(agent.planningIdentity, beforeIdentity); err != nil {
		return finish(connectedStageError(analysis.StageMetadata, err.Error(), err))
	}

	requests := relationRequests(statement)
	resolved, err := pgdb.ResolveRelationOIDs(ctx, agent.store.SQLDB(), requests)
	if err != nil {
		return finish(connectedStageError(analysis.StageBind, "resolve PostgreSQL relation OIDs", err))
	}
	catalog, oids := buildRelationCatalog(resolved)
	collector := pgdb.NewCollector(agent.store.SQLDB())
	var relations []*pgdb.Relation
	if agent.options.metadataCache != nil {
		relations, err = agent.metadataCache.LoadMany(ctx, beforeIdentity, pgdb.MetadataStats, oids, func(ctx context.Context, missing []uint32) ([]*pgdb.Relation, error) {
			return collector.Collect(ctx, missing, pgdb.MetadataStats)
		})
	} else {
		relations, err = collector.Collect(ctx, oids, pgdb.MetadataStats)
	}
	metadataErr := err
	if metadataErr != nil {
		var partial *pgdb.CollectionError
		if !errors.As(metadataErr, &partial) {
			return finish(connectedStageError(analysis.StageMetadata, "collect PostgreSQL metadata/statistics", metadataErr))
		}
		relations = partial.BaseRelations()
	}
	searchPath := make([]string, 0, len(planningBefore.SearchPath))
	// Column binding consumes the already collected catalog. It never issues
	// additional requests or infers columns from projection spellings.
	for i := range catalog {
		for _, relation := range relations {
			if relation.OID != catalog[i].OID {
				continue
			}
			catalog[i].Columns = make([]parser.ColumnMetadata, 0, len(relation.Columns))
			for _, column := range relation.Columns {
				if column.AttributeNumber > 0 {
					catalog[i].Columns = append(catalog[i].Columns, parser.ColumnMetadata{Name: column.Name, Number: column.AttributeNumber})
				}
			}
		}
	}
	for _, namespace := range planningBefore.SearchPath {
		searchPath = append(searchPath, namespace.Name)
	}
	bound, err := parser.Bind(statement, catalog, searchPath)
	if err != nil {
		return finish(connectedStageError(analysis.StageBind, "bind PostgreSQL statement", err))
	}
	for _, relation := range relations {
		facts.TablesAnalyzed = append(facts.TablesAnalyzed, analysis.RelationRef{Schema: relation.Schema, Relation: relation.Name})
	}
	facts.Recording = &analysis.Recording{Tables: buildPostgreSQLTableSnapshots(bound, relations)}
	if metadataErr != nil {
		for i := range facts.Recording.Tables {
			table := &facts.Recording.Tables[i]
			table.Statistics.Scope = []string{"ROW_ESTIMATE"}
			table.Statistics.Columns = nil
			table.Statistics.Freshness = "UNKNOWN"
		}
		facts.Unsupported = append(facts.Unsupported, analysis.Diagnostic{Code: analysis.DiagnosticMetadataUnavailable, Stage: analysis.StageMetadata, Feature: "statistics_catalog", Message: "Catalog collection did not complete; only completed relation, column and index facts are retained."})
		return finish(connectedStageError(analysis.StageMetadata, "collect PostgreSQL metadata/statistics", metadataErr))
	}
	facts.Warnings = statisticsDiagnostics(statement, bound, relations, agent.catalog, language)
	stages.set(2, analysis.ExecutionStatusCompleted, "")
	currentStage = 3
	plan, err := agent.nativeExplain(ctx, sqlText)
	if err != nil {
		return finish(err)
	}
	facts.NativeExplain = pgexplain.Summarize(plan)
	facts.Recording.NativeAccesses = recordNativeAccesses(plan, bound, relations)
	retainBoundNativeSummary(facts.NativeExplain, facts.Recording.NativeAccesses)
	stages.set(3, analysis.ExecutionStatusCompleted, "")
	currentStage = 2
	var specialIndexes *pgdb.SpecialIndexCapabilities
	if pgoptimizer.NeedsSpecialIndexCapabilities(statement) {
		specialIndexes, err = pgdb.CollectSpecialIndexCapabilities(ctx, agent.store.SQLDB(), oids)
		if err != nil {
			return finish(connectedStageError(analysis.StageMetadata, "collect PostgreSQL special index evidence", err))
		}
	}
	planningAfter, err := agent.store.PlanningContext(ctx)
	if err != nil {
		return finish(connectedStageError(analysis.StageMetadata, "recapture PostgreSQL planning context", err))
	}
	snapshot := pgdb.SnapshotDigest(relations)
	requestIdentity := planningBefore.Identity(agent.profile.ID, snapshot)
	if err := pgdb.ComparePlanningIdentities(requestIdentity, planningAfter.Identity(agent.profile.ID, snapshot)); err != nil {
		return finish(connectedStageError(analysis.StageMetadata, err.Error(), err))
	}

	currentStage = 4
	evidence := &pgoptimizer.AnalyzeContext{
		Statement: statement, Bound: bound, Relations: relations, Plan: plan, Language: language, Catalog: agent.catalog, SpecialIndexes: specialIndexes,
		BuiltinOperatorsVisible: builtinOperatorsVisible(planningBefore),
	}
	issues, continuationErr := prepared.Continue(evidence)
	facts.Issues = issues
	if continuationErr != nil {
		return finish(continuationErr)
	}
	issues, warnings, candidateGroups := agent.analyzeConnectedEvidenceFromIssues(request, evidence, issues, facts.Recording.NativeAccesses, facts.Warnings)
	facts.Issues, facts.Warnings = issues, warnings
	stages.set(4, analysis.ExecutionStatusCompleted, "")
	facts.Recording.IndexCandidates = recordPostgreSQLIndexCandidates(candidateGroups)
	currentStage = 5
	whatIf, err := agent.evaluateWhatIf(ctx, sqlText, requestIdentity, candidateGroups)
	if err != nil && whatIf == nil {
		return finish(err)
	}
	bindHypoPGAccesses(whatIf, bound, relations)
	facts.WhatIf = whatIf
	switch {
	case len(candidateGroups) == 0:
		stages.set(5, analysis.ExecutionStatusNotApplicable, "NO_CANDIDATES")
	case whatIf == nil:
		stages.set(5, analysis.ExecutionStatusNotApplicable, "HYPOPG_DISABLED")
	case whatIf.Status != analysis.WhatIfComplete || err != nil:
		reason := string(whatIf.Status)
		for _, warning := range whatIf.Warnings {
			if warning.Code == analysis.DiagnosticHypoPGScenarioFailed {
				reason = string(warning.Code)
				break
			}
			if warning.Code == analysis.DiagnosticSearchIncomplete {
				reason = string(warning.Code)
			}
		}
		if ctx.Err() != nil {
			reason = executionFailureReason(ctx.Err(), "CANCELLED")
		}
		for _, diagnostic := range whatIf.Unsupported {
			if diagnostic.Code == analysis.DiagnosticHypoPGUnavailable {
				reason = string(diagnostic.Code)
				break
			}
		}
		stages.set(5, analysis.ExecutionStatusPartial, reason)
	default:
		stages.set(5, analysis.ExecutionStatusCompleted, "")
	}
	if err != nil {
		// The provider verified cleanup and returned trustworthy partial facts.
		return agent.finishExecution(facts, sqlText, mode, request, stages), err
	}
	summary := facts.NativeExplain
	if agent.options.metadataCache == nil {
		agent.cacheRelations(requestIdentity, relations)
	}
	if summary != nil && len(summary.Limitations) > 0 {
		facts.Unsupported = append(facts.Unsupported, summary.Limitations...)
	}
	if len(facts.Warnings) > 0 || len(facts.Unsupported) > 0 {
		facts.Status = analysis.AnalysisStatusPartial
	}
	return finish(nil)
}

func (agent *AnalysisAgent) evaluateWhatIf(ctx context.Context, sqlText string, identity pgdb.PlanningIdentity, candidateGroups []pgoptimizer.RelationCandidates) (*analysis.WhatIfEvaluation, error) {
	mode := agent.options.agentConfig.OptimizationConfig.HypoPGMode
	if len(candidateGroups) == 0 || mode == HypoPGDisabled {
		return nil, ctx.Err()
	}
	candidates := make([]pgoptimizer.IndexCandidate, 0)
	relations := make([]*pgdb.Relation, 0, len(candidateGroups))
	for _, group := range candidateGroups {
		candidates = append(candidates, group.Candidates...)
		relations = append(relations, group.Relation)
	}
	var nativeResult *analysis.WhatIfEvaluation
	var nativeErr error
	if agent.hypoPGProvider == nil {
		nativeErr = fmt.Errorf("HypoPG provider is not initialized")
	} else {
		nativeResult, nativeErr = agent.hypoPGProvider.Evaluate(ctx, pgnative.Request{
			SQL: sqlText, Profile: agent.profile.ID, ServerVersion: agent.ServerVersion().Raw,
			Identity: identity, Candidates: candidates, Relations: relations,
		})
	}
	providerError := func(cause error) error {
		return &analysis.AnalysisError{
			Code: analysis.ErrProviderUnavailable, Engine: analysis.EnginePostgreSQL,
			Stage: analysis.StageProvider, Capability: analysis.CapabilityHypoPG,
			Message: "required HypoPG provider is unavailable or failed", Cause: cause,
		}
	}
	var cleanupErr *pgnative.CleanupError
	if errors.As(nativeErr, &cleanupErr) {
		return nil, &analysis.AnalysisError{
			Code: analysis.ErrProviderUnavailable, Engine: analysis.EnginePostgreSQL,
			Stage: analysis.StageProvider, Capability: analysis.CapabilityHypoPG,
			Message: "HypoPG session cleanup failed", Cause: errors.Join(nativeErr, ctx.Err()),
		}
	}
	if nativeResult != nil && nativeResult.Scope == analysis.CostScopeWholeQuery &&
		nativeResult.Provider == analysis.CostProviderPostgreSQLNativeHypoPG &&
		nativeResult.ModelIdentity.Provider == analysis.CostProviderPostgreSQLNativeHypoPG &&
		nativeResult.ModelIdentity.Unit == "POSTGRESQL_NATIVE_COST" &&
		(nativeErr == nil || nativeResult.Status == analysis.WhatIfPartial ||
			ctx.Err() != nil && errors.Is(nativeErr, ctx.Err())) {
		if err := ctx.Err(); err != nil {
			return nativeResult, errors.Join(err, nativeErr)
		}
		if nativeErr != nil && mode == HypoPGRequired {
			return nativeResult, providerError(nativeErr)
		}
		return nativeResult, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, nativeErr)
	}
	if errors.Is(nativeErr, context.Canceled) || errors.Is(nativeErr, context.DeadlineExceeded) {
		return nil, nativeErr
	}
	if nativeErr == nil {
		nativeErr = fmt.Errorf("HypoPG returned an invalid provider identity")
	}
	if mode == HypoPGRequired {
		return nil, providerError(nativeErr)
	}
	return &analysis.WhatIfEvaluation{
		Status: analysis.WhatIfNotEvaluable, Scope: analysis.CostScopeWholeQuery,
		Provider: analysis.CostProviderPostgreSQLNativeHypoPG,
		Unsupported: []analysis.Diagnostic{{
			Code: analysis.DiagnosticHypoPGUnavailable, Stage: analysis.StageProvider, Feature: "hypopg",
			Message: "HypoPG was unavailable or failed. Index candidates could not be evaluated.",
		}},
	}, nil
}

// AnalyzeStatic parses one statement and runs PostgreSQL AST-only rules. It
// never accesses connected services, metadata, or EXPLAIN.
func (agent *AnalysisAgent) AnalyzeStatic(ctx context.Context, sql string, options ...analysis.RequestOption) (*analysis.AnalyzeResult, error) {
	if err := agent.accept(ctx); err != nil {
		return nil, err
	}
	defer agent.active.Done()
	return agent.analyzeStages(ctx, sql, true, options)
}

// AnalyzeDDL parses and audits one supported destructive PostgreSQL DDL
// statement. A connected agent augments the AST finding with read-only catalog
// evidence; the statement is never executed or sent to EXPLAIN.
func (agent *AnalysisAgent) AnalyzeDDL(ctx context.Context, sqlText string, options ...analysis.RequestOption) (*analysis.AnalyzeResult, error) {
	if err := agent.accept(ctx); err != nil {
		return nil, err
	}
	defer agent.active.Done()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	request := freezePostgreSQLRequest(options)
	if _, err := agent.staticDefaultSchema(request, false); err != nil {
		return nil, err
	}
	statement, err := parser.ParseDDL(sqlText)
	if err != nil {
		return nil, mapParserError(err)
	}
	if agent.dsn != "" {
		if err := agent.ensureOnline(ctx); err != nil {
			return nil, connectedStageError(analysis.StageMetadata, "initialize PostgreSQL DDL catalog", err)
		}
	}
	language := agent.requestLanguage(request)
	var messageCatalog *sqli18n.Catalog
	if agent != nil {
		messageCatalog = agent.catalog
	}
	var ddlCatalog *pgdb.DDLCatalog
	var metadataDiagnostic *analysis.Diagnostic
	if agent != nil && statement.Kind != parser.DDLDropDatabase {
		agent.lifecycleMu.Lock()
		collector := agent.collectDDLCatalog
		store := agent.store
		agent.lifecycleMu.Unlock()
		if collector == nil && store != nil {
			collector = func(ctx context.Context, requests []pgdb.DDLRelationRequest, targetTypes []string) (*pgdb.DDLCatalog, error) {
				return pgdb.CollectDDLCatalog(ctx, store.SQLDB(), requests, targetTypes)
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
		result.EngineVersion = agent.ServerVersion().Raw
		result.Profile = agent.VersionProfile()
		result.Capabilities = agent.Capabilities()
	}
	for ordinal := range statement.Relations {
		if relation := ddlCatalog.Relation(ordinal); relation != nil {
			result.TablesAnalyzed = append(result.TablesAnalyzed, analysis.RelationRef{Schema: relation.Schema, Relation: relation.Name})
		}
	}
	return agent.buildReport(result, "DDL", request), nil
}

// AnalyzeDDLBatch reviews an ordered migration script. Analyze, AnalyzeStatic,
// and AnalyzeDDL remain one-statement. The script is never executed or EXPLAINed.
func (agent *AnalysisAgent) AnalyzeDDLBatch(ctx context.Context, sqlText string, options ...analysis.RequestOption) (*analysis.AnalyzeResult, error) {
	if err := agent.accept(ctx); err != nil {
		return nil, err
	}
	defer agent.active.Done()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	request := freezePostgreSQLRequest(options)
	if _, err := agent.staticDefaultSchema(request, false); err != nil {
		return nil, err
	}
	batch, err := parser.ParseDDLBatch(sqlText)
	if err != nil {
		return nil, mapParserError(err)
	}
	if agent.dsn != "" {
		if err := agent.ensureOnline(ctx); err != nil {
			return nil, connectedStageError(analysis.StageMetadata, "initialize PostgreSQL DDL catalog", err)
		}
	}
	language := agent.requestLanguage(request)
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
		agent.lifecycleMu.Lock()
		collector := agent.collectDDLCatalog
		store := agent.store
		agent.lifecycleMu.Unlock()
		if collector == nil && store != nil {
			collector = func(ctx context.Context, requests []pgdb.DDLRelationRequest, targetTypes []string) (*pgdb.DDLCatalog, error) {
				return pgdb.CollectDDLCatalog(ctx, store.SQLDB(), requests, targetTypes)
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
		result.EngineVersion = agent.ServerVersion().Raw
		result.Profile = agent.VersionProfile()
		result.Capabilities = agent.Capabilities()
	}
	return agent.buildReport(result, "DDL_BATCH", request), nil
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
	if agent != nil && agent.options.registry != nil {
		return agent.options.registry
	}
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

func buildRelationCatalog(resolved []pgdb.ResolvedRelation) ([]parser.RelationMetadata, []uint32) {
	catalog := make([]parser.RelationMetadata, 0, len(resolved))
	oids := make([]uint32, 0, len(resolved))
	type catalogKey struct {
		oid, namespace uint32
		schema, name   string
	}
	seen := make(map[catalogKey]struct{}, len(resolved))
	seenOIDs := make(map[uint32]struct{}, len(resolved))
	for _, relation := range resolved {
		identity := parser.RelationMetadata{
			OID: relation.OID, NamespaceOID: relation.NamespaceOID, Schema: relation.Schema, Name: relation.Name,
		}
		// The resolver returns one entry per SQL occurrence; Bind expects one
		// entry per catalog identity. Only exact duplicates are interchangeable:
		// conflicting OIDs/namespaces must remain visible to Bind's ambiguity check.
		key := catalogKey{identity.OID, identity.NamespaceOID, identity.Schema, identity.Name}
		if _, exists := seen[key]; !exists {
			seen[key] = struct{}{}
			catalog = append(catalog, identity)
		}
		if _, exists := seenOIDs[relation.OID]; !exists {
			seenOIDs[relation.OID] = struct{}{}
			oids = append(oids, relation.OID)
		}
	}
	return catalog, oids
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

func attachIndexRecommendations(issues []*analysis.Issue, warnings *[]analysis.Diagnostic, plan *pgexplain.NativePlan, groups []pgoptimizer.RelationCandidates, accesses []analysis.NativeAccess, catalog *sqli18n.Catalog, language string) []*analysis.Issue {
	scanByReference := make(map[string]string)
	for _, access := range accesses {
		if access.Target.ReferenceID != "" && (access.NativeMethod == "Seq Scan" || access.NativeMethod == "Parallel Seq Scan") {
			scanByReference[access.Target.ReferenceID] = access.PlanPath
		}
	}
	issuesByPath := make(map[string]*analysis.Issue)
	for _, issue := range issues {
		if issue.Rule == "PG.SEQUENTIAL_SCAN" {
			for _, target := range issue.Targets {
				if target.PlanPath != "" {
					issuesByPath[target.PlanPath] = issue
				}
			}
		}
	}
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
		var firstTableScan, aggregate *analysis.Issue
		for _, issue := range issues {
			if issue.Rule == "PG.SEQUENTIAL_SCAN" && issue.Schema == group.Relation.Schema && issue.Table == group.Relation.Name {
				firstTableScan = issue
				break
			}
		}
		tableID := analysisreport.UncollectedTable(analysis.EnginePostgreSQL, group.Relation.Schema, group.Relation.Name).ID
		for _, candidate := range group.Candidates {
			target := firstTableScan
			if sources := candidate.SourceReferences(); len(sources) > 0 {
				target = nil
				scanned := false
				for _, source := range sources {
					path := scanByReference[postgreSQLReferenceTarget(tableID, source).ReferenceID]
					if path == "" {
						continue
					}
					scanned = true
					if target = issuesByPath[path]; target != nil {
						break
					}
				}
				if !scanned {
					continue
				}
			}
			if target == nil {
				if aggregate == nil {
					aggregate = pgoptimizer.DescribeIndexRecommendationIssue(&analysis.Issue{
						Rule: "PG.INDEX_RECOMMENDATION", Source: analysis.IssueSourceCombined, Category: "PERFORMANCE",
						Type: "INDEX_RECOMMENDATION", Severity: analysis.SeverityInfo, Clause: "WHERE",
						Schema: group.Relation.Schema, Table: group.Relation.Name,
					}, catalog, language)
					issues = append(issues, aggregate)
				}
				target = aggregate
			}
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
	if postgresSQLState(cause) == "42501" {
		code = analysis.ErrInsufficientPrivileges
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

// Close rejects new requests, waits for admitted work, then releases resources.
// Concurrent and repeated callers wait for the same cleanup to finish.
func (agent *AnalysisAgent) Close() {
	if agent == nil {
		return
	}
	agent.lifecycleMu.Lock()
	if done := agent.closeDone; done != nil {
		agent.lifecycleMu.Unlock()
		<-done
		return
	}
	done := make(chan struct{})
	agent.closeDone = done
	agent.lifecycleMu.Unlock()
	agent.active.Wait()
	agent.metadataMu.Lock()
	agent.metadataClosed = true
	if agent.metadataCache != nil {
		agent.metadataCache.Close()
	}
	agent.metadataMu.Unlock()
	if agent.closePool != nil {
		agent.closePool()
	} else if agent.store != nil {
		_ = agent.store.Close()
	}
	close(done)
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
