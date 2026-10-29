package mysql

import (
	"context"
	"fmt"

	"git.imgo.tv/ft/sql-gunyu/internal/analysisreport"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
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
		capabilities = append(capabilities, analysis.CapabilityStatus{ID: id, Status: status})
	}
	return capabilities
}

// Explain returns only native plan evidence and never invokes analysis rules.
func (a *Agent) Explain(ctx context.Context, sql string, opts ...RequestOption) (*analysis.ExplainResult, error) {
	facts, err := a.explainFacts(ctx, sql, opts...)
	if err != nil {
		return nil, err
	}
	version := a.ServerVersion().Raw
	result := &analysis.ExplainResult{
		SQL: sql, Database: facts.Database, Engine: analysis.EngineMySQL,
		EngineVersion: version, Profile: a.VersionProfile(), Capabilities: a.Capabilities(),
		Status: analysis.AnalysisStatusPartial,
		NativeExplain: &analysis.NativeExplainSummary{
			Engine: analysis.EngineMySQL, EngineVersion: version,
			Relations: []analysis.NativeRelationAccess{},
			Limitations: []analysis.Diagnostic{{
				Code: analysis.DiagnosticNotEvaluablePlan, Stage: analysis.StageExplain,
				Feature: "traditional_explain",
				Message: "Traditional EXPLAIN does not record a whole-query native cost or verified physical bindings.",
			}},
		},
	}
	for _, row := range facts.ExplainRows {
		result.Rows = append(result.Rows, publicExplainRow(row))
	}
	result.Canonicalize()
	return result, nil
}

func (a *Agent) explainFacts(ctx context.Context, sql string, opts ...RequestOption) (*SQLExplainResult, error) {
	if err := checkExplainCapability(sql); err != nil {
		return nil, err
	}
	req, err := a.prepareRequest(opts...)
	if err != nil {
		return nil, err
	}
	stmt, parseErr := parseStatement(sql)
	if parseErr != nil && req.requestDefault == "" {
		return nil, ErrDatabaseRequired
	}
	if err := a.resolveSessionDatabase(&req, stmt); err != nil {
		return nil, err
	}
	if a == nil || a.db == nil {
		return nil, fmt.Errorf("MySQL Agent has no connection pool")
	}
	var result *SQLExplainResult
	err = a.db.WithContext(ctx).Connection(func(conn *gorm.DB) error {
		if err := useDatabase(conn, req.sessionDatabase); err != nil {
			return fmt.Errorf("switch database %q: %w: %w", req.sessionDatabase, ErrDatabaseSwitchFailed, err)
		}
		dbCtx, err := a.newDBContext(ctx, conn, req)
		if err != nil {
			return err
		}
		rows, err := a.optimizer.ExplainRows(dbCtx, sql)
		if err != nil {
			return err
		}
		result = &SQLExplainResult{
			SQL: sql, Database: req.requestDefault,
			ExplainRowHeaders: optimizer.ExplainRowHeaders(dbCtx),
			ExplainRows:       rows,
		}
		return nil
	})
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
			field.Results = append(field.Results, analysis.ExplainFieldResult{Message: rule.Msg, Severity: analysis.Severity(rule.Level)})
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
	for _, issue := range row.Issues {
		if issue != nil {
			result.Issues = append(result.Issues, analysis.ExplainFieldResult{Message: issue.Message, Severity: issue.Severity})
		}
	}
	return result
}

func (a *Agent) initializeServerVersion(ctx context.Context) {
	if a == nil || a.db == nil {
		return
	}
	if version := db.GetMySQLVersion(ctx, a.db); version != nil && version.Major > 0 {
		a.server = analysis.ServerVersion{
			Raw:   fmt.Sprintf("%d.%d.%d", version.Major, version.Minor, version.Patch),
			Num:   version.Major*10000 + version.Minor*100 + version.Patch,
			Major: version.Major, Minor: version.Minor,
		}
	}
}
