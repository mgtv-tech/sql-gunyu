package mysql

import (
	"context"
	sqldriver "database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisreport"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/internal/reqtrace"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func isTransientBadConnErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var mysqlErr *gomysql.MySQLError
	if errors.As(err, &mysqlErr) {
		return false
	}
	return errors.Is(err, sqldriver.ErrBadConn) ||
		errors.Is(err, gomysql.ErrInvalidConn) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE)
}

// analysisArtifacts holds invocation-local evidence before public projection.
type analysisArtifacts struct {
	Report  *analysis.AnalyzeResult
	Explain *analysis.ExplainResult
	Stages  []analysis.ExecutionStage
}

// runPreparedAnalysis orchestrates the end-to-end MySQL analysis pipeline.
// It coordinates execution across 6 sequential stages (PARSE, STATIC_RULES, METADATA,
// NATIVE_EXPLAIN, DYNAMIC_RULES, COST) and supports graceful degradation from online
// diagnostics down to purely static AST analysis.
func (a *Agent) runPreparedAnalysis(ctx context.Context, sql string, staticOnly bool, req analysisRequest) (*analysisArtifacts, error) {
	trace := reqtrace.FromContext(ctx)
	if trace != nil {
		if staticOnly {
			trace.SetEntry("AnalyzeStatic")
		} else {
			trace.SetEntry("Analyze")
		}
		defer trace.RecordParentCtx(ctx)
	}
	bundle := &analysisArtifacts{}

	// 1. Initialize stage tracking for all 6 analysis phases, defaulting to SKIPPED.
	// Stages represent:
	//   - PARSE (0): SQL parsing, AST construction, and identifier binding
	//   - STATIC_RULES (1): Pure static AST-based rule auditing (no DB connection required)
	//   - METADATA (2): Schema, index, and statistics collection from the active database
	//   - NATIVE_EXPLAIN (3): Native EXPLAIN execution to obtain the physical plan
	//   - DYNAMIC_RULES (4): Dynamic rule auditing driven by runtime plan and metadata evidence
	//   - COST (5): Cost model estimation and what-if index candidate evaluation
	for _, id := range []string{"PARSE", "STATIC_RULES", "METADATA", "NATIVE_EXPLAIN", "DYNAMIC_RULES", "COST"} {
		bundle.Stages = append(bundle.Stages, analysis.ExecutionStage{ID: id, Status: analysis.ExecutionStatusSkipped, ReasonCode: "DEPENDENCY_UNAVAILABLE"})
	}
	var err error
	set := func(index int, status, reason string) {
		bundle.Stages[index].Status, bundle.Stages[index].ReasonCode = status, reason
	}
	var facts *optimizer.OptimizeResult
	observedAgent := a
	onlineObserved := false

	// 2. Define the unified completion closure. It ensures uncompleted stages receive
	// localized diagnostic messages and projects gathered facts into the public report,
	// even when subsequent online stages fail or are cancelled.
	finish := func(err error) (*analysisArtifacts, error) {
		for i := range bundle.Stages {
			stage := &bundle.Stages[i]
			if stage.Status != analysis.ExecutionStatusCompleted {
				ref := analysis.MessageRef{ID: "analysis.stage.incomplete", Default: "Analysis stage {{.Stage}}: {{.Reason}}.", Args: map[string]any{"Stage": stage.ID, "Reason": stage.ReasonCode}}
				stage.Message = &analysis.Message{Ref: ref, Text: analysisreport.Render(a.catalog, req.language, ref)}
			}
		}
		if facts != nil {
			// Project once, after online continuation or its failure. The receiver
			// owns localization and contributes observed online capabilities.
			mode := "CONNECTED"
			if staticOnly {
				mode = "STATIC"
			}
			projectFacts := facts
			if !req.canonicalizerKnown && !onlineObserved {
				copy := *facts
				copy.TablesAnalyzed = nil
				projectFacts = &copy
			}
			bundle.Report = optimizer.BuildPublicReport(projectFacts, analysis.AnalysisContext{
				EngineVersion: observedAgent.ServerVersion().Raw, Profile: observedAgent.VersionProfile(),
				Capabilities: observedAgent.Capabilities(), Mode: mode,
			}, req.options, a.catalog)
			coverage := &bundle.Report.Assessment.Coverage
			coverage.Stages = nil
			for _, stage := range bundle.Stages {
				coverage.Stages = append(coverage.Stages, analysis.CheckRecord{ID: analysis.SemanticID("check", stage.ID), Stage: stage.ID, Status: stage.Status, ReasonCode: stage.ReasonCode})
			}
			// Rule-level coverage is still qualified by the report projector. Stage
			// completion alone must not upgrade that declaration to full coverage.
			if validationErr := bundle.Report.ValidateReferences(); validationErr != nil {
				bundle.Report = nil
				return bundle, errInvalidAnalysisReport
			}
		}
		return bundle, err
	}

	// 3. Static phase: parse SQL and execute static rules without contacting the database.
	prepared, err := a.optimizer.PrepareAnalysis(ctx, sql, req.language, a.analyzeOptions(req)...)
	if err != nil {
		var shape *analysis.AnalysisError
		if errors.As(err, &shape) && shape.Code == analysis.ErrUnsupportedSQLShape {
			set(0, analysis.ExecutionStatusFailed, string(shape.Code))
			return finish(err)
		}
		reason := "PARSE_FAILED"
		if ctx.Err() != nil {
			reason = "CANCELLED"
		}
		set(0, analysis.ExecutionStatusFailed, reason)
		if errors.Is(err, relation.ErrInvalidIdentifier) {
			err = fmt.Errorf("static binding: %w: %w", ErrInvalidDatabaseName, err)
		}
		return finish(&analysis.AnalysisError{Code: analysis.ErrParseError, Engine: analysis.EngineMySQL, Stage: analysis.StageParse, Message: "SQL preparation failed", Cause: err})
	}
	set(0, analysis.ExecutionStatusCompleted, "")
	set(1, analysis.ExecutionStatusCompleted, "")
	if ctx.Err() != nil {
		set(1, analysis.ExecutionStatusPartial, "CANCELLED")
	}
	facts = prepared.StaticFacts()
	if err = ctx.Err(); err != nil {
		for i := 2; i < len(bundle.Stages); i++ {
			set(i, analysis.ExecutionStatusSkipped, "CANCELLED")
		}
		return finish(err)
	}

	// 4. Guard checks before online inspection:
	// (a) Caller requested static analysis only.
	if staticOnly {
		for i := 2; i < len(bundle.Stages); i++ {
			set(i, analysis.ExecutionStatusSkipped, "NOT_REQUESTED")
		}
		return finish(nil)
	}
	// (b) Statement type is not eligible for online plan analysis.
	if !prepared.OnlineApplicable() {
		for i := 2; i < len(bundle.Stages); i++ {
			set(i, analysis.ExecutionStatusNotApplicable, "STATEMENT_NOT_APPLICABLE")
		}
		return finish(nil)
	}
	// (c) Target database verification: schema must be determinable for online inspection.
	if err = preflightPreparedDatabase(&req, facts); err != nil {
		set(2, analysis.ExecutionStatusSkipped, "DATABASE_REQUIRED")
		return finish(err)
	}

	// 5. Online environment setup: ensure connectivity and establish session context.
	online := a
	err = a.ensureOnline(ctx)
	if ctx.Err() != nil {
		for i := 2; i < len(bundle.Stages); i++ {
			set(i, analysis.ExecutionStatusSkipped, "CANCELLED")
		}
		return finish(ctx.Err())
	}
	if err != nil || online == nil || online.db == nil {
		set(2, analysis.ExecutionStatusFailed, "CONNECTION_UNAVAILABLE")
		if errors.Is(err, ErrConnectionNotConfigured) {
			set(2, analysis.ExecutionStatusFailed, "CONNECTION_NOT_CONFIGURED")
		}
		return finish(&analysis.AnalysisError{Code: analysis.ErrProviderUnavailable, Engine: analysis.EngineMySQL, Stage: analysis.StageMetadata, Message: "Analysis connection unavailable", Cause: err})
	}
	req.canonicalizer = online.canonicalizerSnapshot()
	if err = prepared.BindCanonicalizer(req.canonicalizer); err != nil {
		set(2, analysis.ExecutionStatusFailed, "BINDING_CONTEXT_MISMATCH")
		return finish(err)
	}
	if err = resolvePreparedSessionDatabase(&req, facts); err != nil {
		set(2, analysis.ExecutionStatusFailed, "DATABASE_REQUIRED")
		return finish(err)
	}

	// 6. Online session I/O phase: hold a pinned connection ONLY for USE,
	// GetSchemaMeta, traditional EXPLAIN, EXPLAIN FORMAT=JSON, and session-scoped
	// @@optimizer_switch / @@SESSION.max_heap_table_size reads. Metadata/sampling
	// queries explicitly qualify database names and run on the unpinned pool
	// after this callback returns so singleflight followers hold zero connections.
	enteredConn := false
	sessionCollected := false
	var dbCtx *db.DBContext
	for attempt := 0; attempt < 2; attempt++ {
		var connAcquireStart time.Time
		if trace != nil {
			connAcquireStart = time.Now()
		}
		err = online.db.WithContext(ctx).Connection(func(conn *gorm.DB) error {
			enteredConn = true
			if trace != nil {
				trace.RecordPoolWait(time.Since(connAcquireStart))
				holdStart := time.Now()
				defer func() { trace.RecordConnHold(time.Since(holdStart)) }()
			}

			// Keep the pinned pool but clone each statement. A failed traditional
			// EXPLAIN or metadata query must not poison subsequent independent reads.
			conn = conn.Session(&gorm.Session{NewDB: true, Context: ctx})
			if err := useDatabase(conn, req.sessionDatabase); err != nil {
				return fmt.Errorf("switch database: %w: %w", ErrDatabaseSwitchFailed, err)
			}
			var newErr error
			dbCtx, newErr = online.newDBContext(ctx, conn, req)
			if newErr != nil {
				return newErr
			}
			dbCtx.SetLocaleCatalog(a.catalog)

			sessionCollected = true
			return prepared.CollectOnlineSessionEvidence(dbCtx)
		})
		if !enteredConn && err != nil && trace != nil {
			// Connection acquisition itself failed or timed out before entering callback.
			trace.RecordPoolWait(time.Since(connAcquireStart))
		}
		sessionErr := err
		if sessionErr == nil && sessionCollected {
			sessionErr = prepared.SessionExplainError()
		}
		if attempt == 0 && ctx.Err() == nil && isTransientBadConnErr(sessionErr) && (!sessionCollected || prepared.ResetSessionCollectionForRetry()) {
			enteredConn = false
			sessionCollected = false
			dbCtx = nil
			err = nil
			continue
		}
		break
	}

	// 7. Unpinned pool metadata phase + offline compute phase:
	// Run explicit-schema metadata/sampling through the unpinned pool (reusing
	// TableInfoLayeredCache singleflight with 0 connections held by followers),
	// freeze metadata DB access while retaining a read-only global cost config
	// single-shot loader, then run dynamic rules, post-processors, and whole-query
	// what-if cost search with zero pinned connections held.
	if sessionCollected {
		if err == nil && ctx.Err() == nil && dbCtx != nil {
			if a.onBeforeMetadata != nil {
				a.onBeforeMetadata(ctx)
			}
			poolDB := online.db.WithContext(ctx).Session(&gorm.Session{NewDB: true, Context: ctx})
			dbCtx.AttachPool(poolDB)
			if metaErr := prepared.CollectOnlineMetadata(); metaErr != nil {
				err = metaErr
			}
			dbCtx.FreezeMetadataForOffline(poolDB)
		}
		if a.onBeforeFinishOnline != nil {
			a.onBeforeFinishOnline(ctx)
		}
		var computeStart time.Time
		if trace != nil {
			computeStart = time.Now()
		}
		onlineFacts, analysisErr := prepared.FinishOnline()
		if trace != nil {
			trace.RecordCostCompute(time.Since(computeStart))
		}
		if onlineFacts != nil {
			facts, observedAgent = onlineFacts, online
			onlineObserved = prepared.OnlineFactsAvailable()
			metadata, native := prepared.OnlineEvidenceStatus()

			// Update METADATA (2) and NATIVE_EXPLAIN (3) stage statuses.
			for index, status := range map[int]string{2: metadata, 3: native} {
				reason := "EVIDENCE_UNAVAILABLE"
				if status == analysis.ExecutionStatusCompleted {
					reason = ""
				}
				if status == analysis.ExecutionStatusNotApplicable {
					reason = "NO_PHYSICAL_RELATIONS"
				}
				set(index, status, reason)
			}

			// Update DYNAMIC_RULES (4) status based on metadata and execution availability.
			if !onlineObserved {
				set(4, analysis.ExecutionStatusSkipped, "DEPENDENCY_UNAVAILABLE")
			} else if analysisErr != nil || metadata == analysis.ExecutionStatusPartial || metadata == analysis.ExecutionStatusFailed {
				set(4, analysis.ExecutionStatusPartial, "DEPENDENCY_UNAVAILABLE")
			} else {
				set(4, analysis.ExecutionStatusCompleted, "")
			}

			// Update COST (5) status based on what-if evaluation outcome.
			if facts.WhatIf != nil && (facts.WhatIf.Status == optimizer.StatusEvaluatedBaselineBest || facts.WhatIf.Status == optimizer.StatusEvaluatedImproved || facts.WhatIf.Status == optimizer.StatusEvaluatedLowImprovement || facts.WhatIf.Status == optimizer.StatusEvaluatedNoChange) {
				set(5, analysis.ExecutionStatusCompleted, "")
			} else if facts.WhatIf != nil && facts.WhatIf.Status == optimizer.StatusNotEvaluableNoCandidate {
				set(5, analysis.ExecutionStatusNotApplicable, "NO_CANDIDATES")
			} else {
				set(5, analysis.ExecutionStatusSkipped, "COST_NOT_EVALUABLE")
			}
		}

		// Extract public native EXPLAIN artifact when available.
		rows, explainErr := prepared.ExplainArtifact()
		if explainErr == nil && rows != nil {
			bundle.Explain = online.publicExplain(&sqlExplainFacts{sql: sql, database: req.requestDefault, explainRows: rows}, req.language)
		}
		if analysisErr != nil {
			err = analysisErr
		}
	}

	// 9. Handle cancellation and propagate online stage failures.
	if ctx.Err() != nil {
		for i := 2; i < len(bundle.Stages); i++ {
			if bundle.Stages[i].Status != analysis.ExecutionStatusCompleted {
				status := analysis.ExecutionStatusSkipped
				if bundle.Stages[i].Status == analysis.ExecutionStatusPartial {
					status = analysis.ExecutionStatusPartial
				}
				set(i, status, "CANCELLED")
			}
		}
		return finish(ctx.Err())
	}
	if err != nil {
		if bundle.Stages[2].Status == analysis.ExecutionStatusSkipped {
			set(2, analysis.ExecutionStatusFailed, "ONLINE_SETUP_FAILED")
		}
		code, stage := analysis.ErrProviderUnavailable, analysis.StageMetadata
		if bundle.Stages[2].Status == analysis.ExecutionStatusCompleted || bundle.Stages[2].Status == analysis.ExecutionStatusNotApplicable {
			code, stage = analysis.ErrExplain, analysis.StageExplain
		}
		return finish(&analysis.AnalysisError{Code: code, Engine: analysis.EngineMySQL, Stage: stage, Message: "Analysis online stages incomplete", Cause: err})
	}
	return finish(nil)
}

// Before probing, differently spelled schemas may be the same schema on a
// case-insensitive server. Reject only syntactically missing defaults here.
func preflightPreparedDatabase(req *analysisRequest, facts *optimizer.OptimizeResult) error {
	if req.canonicalizerKnown || req.requestDefault != "" {
		return resolvePreparedSessionDatabase(req, facts)
	}
	if facts == nil || len(facts.TablesAnalyzed) == 0 {
		return ErrDatabaseRequired
	}
	for _, table := range facts.TablesAnalyzed {
		if table.Database == "" {
			return ErrDatabaseRequired
		}
	}
	return nil
}

// Static binding already proved these physical names. Reuse it rather than
// rebuilding the virtual table merely to choose the pinned session database.
func resolvePreparedSessionDatabase(req *analysisRequest, facts *optimizer.OptimizeResult) error {
	if req.requestDefault != "" {
		req.sessionDatabase = req.requestDefault
		return nil
	}
	if facts == nil || len(facts.TablesAnalyzed) == 0 {
		return ErrDatabaseRequired
	}
	var canonical string
	for _, table := range facts.TablesAnalyzed {
		if table.Database == "" {
			return ErrDatabaseRequired
		}
		key := req.canonicalizer.Identifier(table.Database)
		if canonical != "" && canonical != key {
			return ErrDatabaseRequired
		}
		canonical = key
		if req.sessionDatabase == "" {
			req.sessionDatabase = table.Database
		}
	}
	return nil
}
