package optimizer

import (
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

// AnalyzeStaticPublic returns the stable public report from AST-only facts.
func (o *Optimizer) AnalyzeStaticPublic(sql string, lang string, opts ...AnalyzeOption) (*analysis.AnalyzeResult, error) {
	options := &analyzeOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(options)
		}
	}
	catalog := options.catalog
	if catalog == nil {
		catalog = sqli18n.NewCatalog()
	}
	facts, err := o.AnalyzeStaticFacts(sql, lang, options, catalog)
	if err != nil {
		return nil, err
	}
	return BuildPublicReport(facts, options.reportContext, options.reportOptions, catalog), nil
}
