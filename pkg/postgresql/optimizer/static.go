package optimizer

import (
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// AnalyzeStatic runs the PostgreSQL AST-only rules with English fallback.
func AnalyzeStatic(statement *parser.Statement, language string) []*analysis.Issue {
	return AnalyzeStaticWithCatalog(statement, language, nil)
}

// AnalyzeStaticWithCatalog runs only rules whose evidence is SQL text/AST.
func AnalyzeStaticWithCatalog(statement *parser.Statement, language string, catalog *sqli18n.Catalog) []*analysis.Issue {
	return AnalyzeStaticWithCatalogAndPolicies(statement, language, catalog, DefaultRulePolicy(), analysis.DefaultDiagnosticPolicy())
}

// AnalyzeStaticWithCatalogAndPolicies runs AST rules with immutable rule and
// diagnostic policy snapshots.
func AnalyzeStaticWithCatalogAndPolicies(statement *parser.Statement, language string, catalog *sqli18n.Catalog, rulePolicy RulePolicy, diagnosticPolicy analysis.DiagnosticPolicy) []*analysis.Issue {
	return NewDefaultRegistryWithPolicies(rulePolicy, diagnosticPolicy).Analyze(&AnalyzeContext{Statement: statement, Language: language, Catalog: catalog})
}
