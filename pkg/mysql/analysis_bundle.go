package mysql

import (
	"context"
	"errors"
	"fmt"

	"git.imgo.tv/ft/sql-gunyu/internal/analysisreport"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
	"gorm.io/gorm"
)

// analysisArtifacts holds invocation-local evidence before public projection.
type analysisArtifacts struct {
	Report  *analysis.AnalyzeResult
	Explain *analysis.ExplainResult
	Stages  []analysis.ExecutionStage
}

func (a *Agent) runPreparedAnalysis(ctx context.Context, sql string, staticOnly bool, req analysisRequest) (*analysisArtifacts, error) {
	bundle := &analysisArtifacts{}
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
	prepared, err := a.optimizer.PrepareAnalysis(ctx, sql, req.language, a.analyzeOptions(req)...)
	if err != nil {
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
	if staticOnly {
		for i := 2; i < len(bundle.Stages); i++ {
			set(i, analysis.ExecutionStatusSkipped, "NOT_REQUESTED")
		}
		return finish(nil)
	}
	if !prepared.OnlineApplicable() {
		for i := 2; i < len(bundle.Stages); i++ {
			set(i, analysis.ExecutionStatusNotApplicable, "STATEMENT_NOT_APPLICABLE")
		}
		return finish(nil)
	}
	if err = preflightPreparedDatabase(&req, facts); err != nil {
		set(2, analysis.ExecutionStatusSkipped, "DATABASE_REQUIRED")
		return finish(err)
	}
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
	err = online.db.WithContext(ctx).Connection(func(conn *gorm.DB) error {
		// Keep the pinned pool but clone each statement. A failed traditional
		// EXPLAIN or metadata query must not poison subsequent independent reads.
		conn = conn.Session(&gorm.Session{NewDB: true, Context: ctx})
		if err := useDatabase(conn, req.sessionDatabase); err != nil {
			return fmt.Errorf("switch database: %w: %w", ErrDatabaseSwitchFailed, err)
		}
		dbCtx, err := online.newDBContext(ctx, conn, req)
		if err != nil {
			return err
		}
		dbCtx.SetLocaleCatalog(a.catalog)
		onlineFacts, analysisErr := prepared.Continue(dbCtx)
		if onlineFacts != nil {
			facts, observedAgent = onlineFacts, online
			onlineObserved = prepared.OnlineFactsAvailable()
			metadata, native := prepared.OnlineEvidenceStatus()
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
			if !onlineObserved {
				set(4, analysis.ExecutionStatusSkipped, "DEPENDENCY_UNAVAILABLE")
			} else if analysisErr != nil || metadata == analysis.ExecutionStatusPartial || metadata == analysis.ExecutionStatusFailed {
				set(4, analysis.ExecutionStatusPartial, "DEPENDENCY_UNAVAILABLE")
			} else {
				set(4, analysis.ExecutionStatusCompleted, "")
			}
			if facts.WhatIf != nil && (facts.WhatIf.Status == optimizer.StatusEvaluatedBaselineBest || facts.WhatIf.Status == optimizer.StatusEvaluatedImproved || facts.WhatIf.Status == optimizer.StatusEvaluatedLowImprovement || facts.WhatIf.Status == optimizer.StatusEvaluatedNoChange) {
				set(5, analysis.ExecutionStatusCompleted, "")
			} else {
				set(5, analysis.ExecutionStatusSkipped, "COST_NOT_EVALUABLE")
			}
		}
		rows, explainErr := prepared.ExplainArtifact()
		if explainErr == nil && rows != nil {
			bundle.Explain = online.publicExplain(&SQLExplainResult{SQL: sql, Database: req.requestDefault, ExplainRows: rows})
		}
		return analysisErr
	})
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
