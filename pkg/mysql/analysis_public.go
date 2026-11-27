package mysql

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisreport"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/internal/reqtrace"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"gorm.io/gorm"
)

var _ analysis.Agent = (*Agent)(nil)

// Engine identifies the implementation without querying the server.
func (*Agent) Engine() analysis.Engine { return analysis.EngineMySQL }

// ServerVersion returns the version observed at initialization, or unknown
// for an offline Agent.
func (a *Agent) ServerVersion() analysis.ServerVersion {
	if a == nil {
		return analysis.ServerVersion{}
	}
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()
	return a.server
}

// VersionProfile identifies the observed server generation and cost model.
func (a *Agent) VersionProfile() analysis.VersionProfile {
	version := a.ServerVersion()
	id := "mysql/offline"
	if version.Major > 0 {
		id = fmt.Sprintf("mysql/%d.%d", version.Major, version.Minor)
	}
	return analysis.VersionProfile{ID: id, Major: version.Major}
}

// Capabilities reports supported engine facilities without claiming that every
// SQL shape is modeled by what-if.
func (a *Agent) Capabilities() []analysis.CapabilityStatus {
	if a != nil {
		a.lifecycleMu.Lock()
		defer a.lifecycleMu.Unlock()
	}
	capabilities := make([]analysis.CapabilityStatus, 0, 8)
	for _, id := range []analysis.CapabilityID{
		analysis.CapabilityParser,
		analysis.CapabilityStaticRules,
		analysis.CapabilityMetadata,
		analysis.CapabilityStatistics,
		analysis.CapabilityDynamicRules,
		analysis.CapabilityJSONExplain,
		analysis.CapabilityIndexSuggestion,
		analysis.CapabilityInternalCost,
	} {
		status := analysis.CapabilityDegraded
		if id == analysis.CapabilityParser || id == analysis.CapabilityStaticRules {
			status = analysis.CapabilitySupported
		} else if a == nil || a.db == nil {
			status = analysis.CapabilityUnavailable
		}
		reason := ""
		if status == analysis.CapabilityUnavailable {
			reason = "NOT_PROBED"
		}
		capabilities = append(capabilities, analysis.CapabilityStatus{ID: id, Status: status, Reason: reason})
	}
	return capabilities
}

// Explain returns only native plan evidence and never invokes analysis rules.
func (a *Agent) Explain(ctx context.Context, sql string, opts ...RequestOption) (*analysis.ExplainResult, error) {
	trace := reqtrace.FromContext(ctx)
	if trace != nil {
		trace.SetEntry("Explain")
		defer trace.RecordParentCtx(ctx)
	}
	if err := a.accept(ctx); err != nil {
		return nil, err
	}
	defer a.active.Done()
	req, err := a.prepareRequest(opts...)
	if err != nil {
		return nil, err
	}
	stages := []analysis.ExecutionStage{}
	for _, id := range []string{"PARSE", "STATIC_RULES", "METADATA", "NATIVE_EXPLAIN", "DYNAMIC_RULES", "COST"} {
		stages = append(stages, analysis.ExecutionStage{ID: id, Status: analysis.ExecutionStatusSkipped, ReasonCode: "NOT_REQUESTED"})
	}
	for _, i := range []int{0, 2, 3} {
		stages[i].ReasonCode = "DEPENDENCY_UNAVAILABLE"
	}
	facts, err := a.explainFacts(ctx, sql, req, stages)
	execution := executionReport(stages, analysis.ReportStatusAvailable)
	execution.ReportStatus = analysis.ReportStatusNotAvailable
	if err != nil && stages[2].Status == analysis.ExecutionStatusSkipped && stages[3].Status != analysis.ExecutionStatusNotApplicable {
		stages[2].Status, stages[2].ReasonCode = analysis.ExecutionStatusFailed, "ONLINE_SETUP_FAILED"
	}
	if ctx.Err() != nil {
		err = ctx.Err()
		for i := range stages {
			if stages[i].Status == analysis.ExecutionStatusFailed {
				stages[i].ReasonCode = "CANCELLED"
			}
		}
	}
	for i := range stages {
		stage := &stages[i]
		if stage.Status != analysis.ExecutionStatusCompleted {
			ref := analysis.MessageRef{ID: "analysis.stage.incomplete", Default: "Analysis stage {{.Stage}}: {{.Reason}}.", Args: map[string]any{"Stage": stage.ID, "Reason": stage.ReasonCode}}
			stage.Message = &analysis.Message{Ref: ref, Text: analysisreport.Render(a.catalog, req.language, ref)}
		}
	}
	if err != nil {
		execution.Status = analysis.ExecutionStatusFailed
		return &analysis.ExplainResult{SQL: sql, Engine: analysis.EngineMySQL, Status: analysis.AnalysisStatusPartial, Execution: execution}, &analysis.AnalysisError{Code: analysis.ErrExplain, Engine: analysis.EngineMySQL, Stage: analysis.StageExplain, Message: "Native EXPLAIN unavailable", Cause: err}
	}
	result := a.publicExplain(facts, req.language)
	result.Execution = execution
	return result, nil
}

type sqlExplainFacts struct {
	sql         string
	database    string
	explainRows []optimizer.ExplainRow
}

func (a *Agent) publicExplain(facts *sqlExplainFacts, lang string) *analysis.ExplainResult {
	version := a.ServerVersion().Raw
	result := &analysis.ExplainResult{
		SQL: facts.sql, Database: facts.database, Engine: analysis.EngineMySQL,
		EngineVersion: version, Profile: a.VersionProfile(), Capabilities: a.Capabilities(),
		Status: analysis.AnalysisStatusPartial,
		NativeExplain: &analysis.NativeExplainSummary{
			Engine: analysis.EngineMySQL, EngineVersion: version,
			Relations: []analysis.NativeRelationAccess{},
			Limitations: []analysis.Diagnostic{{
				Code:    analysis.DiagnosticNotEvaluablePlan,
				Stage:   analysis.StageExplain,
				Feature: "traditional_explain",
				Message: analysisreport.Render(a.catalog, lang, analysis.MessageRef{
					ID:      "report.explain.traditional_no_whole_query_cost",
					Default: "Traditional EXPLAIN does not record a whole-query native cost or verified physical bindings.",
				}),
			}},
		},
	}
	for _, row := range facts.explainRows {
		result.Rows = append(result.Rows, publicExplainRow(row))
	}
	result.Canonicalize()
	return result
}

func (a *Agent) explainFacts(ctx context.Context, sql string, req analysisRequest, stages []analysis.ExecutionStage) (*sqlExplainFacts, error) {
	set := func(i int, status, reason string) { stages[i].Status, stages[i].ReasonCode = status, reason }
	if err := checkExplainCapability(sql); err != nil {
		for _, i := range []int{0, 2, 3} {
			set(i, analysis.ExecutionStatusNotApplicable, "STATEMENT_NOT_APPLICABLE")
		}
		return nil, err
	}
	stmt, parseErr := parseStatement(sql)
	set(0, analysis.ExecutionStatusCompleted, "")
	if parseErr != nil {
		set(0, analysis.ExecutionStatusPartial, "PARSER_FALLBACK")
	}
	if parseErr != nil && req.requestDefault == "" {
		set(2, analysis.ExecutionStatusFailed, "DATABASE_REQUIRED")
		return nil, ErrDatabaseRequired
	}
	if err := a.resolveSessionDatabase(&req, stmt); err != nil {
		if req.canonicalizerKnown || req.requestDefault != "" || !errors.Is(err, ErrDatabaseRequired) {
			set(2, analysis.ExecutionStatusFailed, "DATABASE_REQUIRED")
			return nil, err
		}
	}
	if err := a.ensureOnline(ctx); err != nil {
		set(2, analysis.ExecutionStatusFailed, "CONNECTION_UNAVAILABLE")
		return nil, err
	}
	req.canonicalizer = a.canonicalizerSnapshot()
	if err := a.resolveSessionDatabase(&req, stmt); err != nil {
		set(2, analysis.ExecutionStatusFailed, "DATABASE_REQUIRED")
		return nil, err
	}
	var result *sqlExplainFacts
	trace := reqtrace.FromContext(ctx)
	enteredConn := false
	var connAcquireStart time.Time
	if trace != nil {
		connAcquireStart = time.Now()
	}
	err := a.db.WithContext(ctx).Connection(func(conn *gorm.DB) error {
		enteredConn = true
		if trace != nil {
			trace.RecordPoolWait(time.Since(connAcquireStart))
			holdStart := time.Now()
			defer func() { trace.RecordConnHold(time.Since(holdStart)) }()
		}
		if err := useDatabase(conn, req.sessionDatabase); err != nil {
			set(2, analysis.ExecutionStatusFailed, "ONLINE_SETUP_FAILED")
			return fmt.Errorf("switch database %q: %w: %w", req.sessionDatabase, ErrDatabaseSwitchFailed, err)
		}
		dbCtx, err := a.newDBContext(ctx, conn, req)
		if err != nil {
			set(2, analysis.ExecutionStatusFailed, "ONLINE_SETUP_FAILED")
			return err
		}
		set(2, analysis.ExecutionStatusCompleted, "")
		rows, err := a.optimizer.ExplainRows(dbCtx, sql)
		if err != nil {
			set(3, analysis.ExecutionStatusFailed, "EXPLAIN_UNAVAILABLE")
			return err
		}
		set(3, analysis.ExecutionStatusCompleted, "")
		result = &sqlExplainFacts{
			sql:         sql,
			database:    req.requestDefault,
			explainRows: rows,
		}
		return nil
	})
	if !enteredConn && err != nil && trace != nil {
		trace.RecordPoolWait(time.Since(connAcquireStart))
	}
	return result, err
}

// RenderResult re-renders a persisted public report without running analysis.
func (a *Agent) RenderResult(result *analysis.AnalyzeResult, lang string) *analysis.AnalyzeResult {
	if result != nil {
		result.RenderMessages(lang, func(ref analysis.MessageRef, lang string) string {
			return analysisreport.Render(a.catalog, lang, ref)
		})
	}
	return result
}

// RenderMessage renders one persisted public message reference.
func (a *Agent) RenderMessage(ref *analysis.MessageRef, lang string) string {
	if ref == nil {
		return ""
	}
	return analysisreport.Render(a.catalog, lang, *ref)
}

func publicExplainField(tip string, rules []*optimizer.ExplainRuleResult) analysis.ExplainFieldAnalysis {
	field := analysis.ExplainFieldAnalysis{ToolTip: tip}
	for _, rule := range rules {
		if rule != nil {
			field.Results = append(field.Results, analysis.ExplainFieldResult{Message: rule.Msg, MessageRef: (*analysis.MessageRef)(rule.MessageRef), Severity: analysis.Severity(rule.Level)})
		}
	}
	return field
}

func publicExplainRow(row optimizer.ExplainRow) analysis.NativeExplainRow {
	result := analysis.NativeExplainRow{
		ID: row.ID, SelectType: row.SelectType.RawValue, RelationLabel: row.TableName,
		BindingStatus: "UNRESOLVED", NativeMethod: row.AccessType.RawValue,
		PossibleKeys: append([]string{}, row.PossibleKeys...), IndexUsed: row.Key,
		KeyLength: row.KeyLen, RowsExamined: row.Rows.RawValue, Filtered: row.Filtered,
		Partitions: row.Partitions, Ref: append([]string(nil), row.Ref...),
		Extra: row.Extra.RawValue, Scalability: row.Scalability,
		FieldAnalysis: map[string]analysis.ExplainFieldAnalysis{
			"select_type":   publicExplainField(row.SelectType.ToolTip, row.SelectType.Results),
			"native_method": publicExplainField(row.AccessType.ToolTip, row.AccessType.Results),
			"rows_examined": publicExplainField(row.Rows.ToolTip, row.Rows.Results),
			"extra":         publicExplainField(row.Extra.ToolTip, row.Extra.Results),
		},
	}
	for name, value := range map[string]optimizer.ExplainString{"select_type": row.SelectType, "native_method": row.AccessType, "extra": row.Extra} {
		field := result.FieldAnalysis[name]
		for _, ref := range value.ToolTipRefs {
			field.ToolTipRefs = append(field.ToolTipRefs, analysis.MessageRef(ref))
		}
		field.ToolTipSeparator = (*analysis.MessageRef)(value.ToolTipSeparator)
		result.FieldAnalysis[name] = field
	}
	for _, issue := range row.Issues {
		if issue != nil {
			result.Issues = append(result.Issues, analysis.ExplainFieldResult{Message: issue.Message, MessageRef: (*analysis.MessageRef)(issue.MessageRef), Severity: issue.Severity})
		}
	}
	return result
}

func (a *Agent) initializeServerVersion(ctx context.Context) {
	if a == nil || a.db == nil {
		return
	}
	if version := db.GetMySQLVersion(ctx, a.db); version != nil && version.Major > 0 {
		a.lifecycleMu.Lock()
		a.server = analysis.ServerVersion{
			Raw:   fmt.Sprintf("%d.%d.%d", version.Major, version.Minor, version.Patch),
			Num:   version.Major*10000 + version.Minor*100 + version.Patch,
			Major: version.Major, Minor: version.Minor,
		}
		a.lifecycleMu.Unlock()
	}
}
