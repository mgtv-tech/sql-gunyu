package postgresql

import (
	"fmt"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
)

func freezePostgreSQLRequest(options []analysis.RequestOption) analysis.RequestOptions {
	request := analysis.ResolveRequestOptions(options...)
	if request.RuleNames != nil {
		request.RuleNames = append([]string{}, request.RuleNames...)
	}
	return request
}

func (agent *AnalysisAgent) requestRegistry(request analysis.RequestOptions) (*optimizer.Registry, error) {
	if request.RuleSelectionError != nil {
		return nil, fmt.Errorf("PostgreSQL request rule selection: %w", request.RuleSelectionError)
	}
	names := agent.effectiveRuleNames(request)
	if names != nil {
		// Persistent index design is an Agent stage rather than a registry rule.
		// Keep nil/empty semantics and let the registry validate all other names.
		names = make([]string, 0, len(agent.effectiveRuleNames(request)))
		indexSelected := false
		for _, name := range agent.effectiveRuleNames(request) {
			if name == "PG.INDEX_RECOMMENDATION" {
				if indexSelected {
					return nil, fmt.Errorf("duplicate PostgreSQL rule %q", name)
				}
				indexSelected = true
				continue
			}
			names = append(names, name)
		}
	}
	return agent.optimizerRegistry().WithRuleSelection(names)
}

func (agent *AnalysisAgent) requestLanguage(request analysis.RequestOptions) string {
	if request.Language != "" {
		return request.Language
	}
	if agent != nil && agent.options.language != "" {
		return agent.options.language
	}
	return "en"
}

func (agent *AnalysisAgent) analyzeConnectedEvidence(request analysis.RequestOptions, registry *optimizer.Registry, evidence *optimizer.AnalyzeContext) ([]*analysis.Issue, []analysis.Diagnostic, []optimizer.RelationCandidates) {
	accesses := recordNativeAccesses(evidence.Plan, evidence.Bound, evidence.Relations)
	return agent.analyzeConnectedEvidenceFromIssues(request, evidence, registry.Analyze(evidence), accesses, statisticsDiagnostics(evidence.Statement, evidence.Bound, evidence.Relations, evidence.Catalog, evidence.Language))
}

func (agent *AnalysisAgent) analyzeConnectedEvidenceFromIssues(request analysis.RequestOptions, evidence *optimizer.AnalyzeContext, issues []*analysis.Issue, accesses []analysis.NativeAccess, warnings []analysis.Diagnostic) ([]*analysis.Issue, []analysis.Diagnostic, []optimizer.RelationCandidates) {
	if !agent.requestIndexRecommendationsEnabled(request) {
		// Native EXPLAIN, metadata and selected diagnostic facts remain intact.
		// No candidates means no subsequent what-if evaluation or index record.
		return issues, warnings, nil
	}
	generate := optimizer.GenerateStatementIndexCandidates
	mode := agent.options.agentConfig.OptimizationConfig.HypoPGMode
	if mode == HypoPGPreferred || mode == HypoPGRequired {
		generate = optimizer.GenerateStatementIndexAlternatives
	}
	candidates := generate(evidence.Statement, evidence.Bound, evidence.Relations)
	issues = attachIndexRecommendations(issues, &warnings, evidence.Plan, candidates, accesses, evidence.Catalog, evidence.Language)
	return issues, warnings, candidates
}

func (agent *AnalysisAgent) requestIndexRecommendationsEnabled(request analysis.RequestOptions) bool {
	disabled := agent.rulePolicy().DisabledRules
	if disabled["PG"] || disabled["PG.INDEX_RECOMMENDATION"] {
		return false
	}
	if agent.effectiveRuleNames(request) == nil {
		return true
	}
	for _, name := range agent.effectiveRuleNames(request) {
		if name == "PG.INDEX_RECOMMENDATION" {
			return true
		}
	}
	return false
}
