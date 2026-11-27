package postgresql

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// ErrInvalidSchemaName identifies a namespace that PostgreSQL cannot represent.
var ErrInvalidSchemaName = errors.New("invalid PostgreSQL schema name")

// WithDefaultSchema declares the assumed schema of unqualified physical names
// for AnalyzeStatic. It does not change a connected session's search_path or
// prove catalog existence. Connected Analyze ignores this static default.
func WithDefaultSchema(schema string) Option {
	return func(options *agentOptions) { options.defaultSchema = schema }
}

// WithRequestDefaultSchema overrides one static request's namespace assumption.
// Empty values preserve the last nonempty request value or Agent default.
// Connected requests reject this option rather than silently change semantics.
func WithRequestDefaultSchema(schema string) analysis.RequestOption {
	return func(options *analysis.RequestOptions) {
		if schema != "" {
			options.DefaultSchema = schema
		}
	}
}

func validateDefaultSchema(schema string) error {
	if schema != "" && (len(schema) > 63 || !utf8.ValidString(schema) || strings.ContainsRune(schema, 0)) {
		return fmt.Errorf("%w: expected a valid identifier of at most 63 UTF-8 bytes", ErrInvalidSchemaName)
	}
	return nil
}
func (agent *AnalysisAgent) staticDefaultSchema(request analysis.RequestOptions, staticOnly bool) (string, error) {
	if err := validateDefaultSchema(request.DefaultSchema); err != nil {
		return "", err
	}
	if !staticOnly {
		if request.DefaultSchema != "" {
			return "", errors.New("PostgreSQL request default schema requires AnalyzeStatic; connected analysis uses the session search_path")
		}
		return "", nil
	}
	value := request.DefaultSchema
	if value == "" {
		value = agent.options.defaultSchema
	}
	return value, validateDefaultSchema(value)
}
func staticRelationNames(statement *parser.Statement, defaultSchema string) []analysis.RelationRef {
	var names []analysis.RelationRef
	seen := map[analysis.RelationRef]bool{}
	ctes := parser.ResolveCTEReferences(statement)
	for i, relation := range statement.Relations {
		if ctes[i] >= 0 {
			continue
		}
		schema := relation.Schema.Value
		if schema == "" {
			schema = defaultSchema
		}
		name := analysis.RelationRef{Schema: schema, Relation: relation.Name.Value}
		if !seen[name] {
			names = append(names, name)
			seen[name] = true
		}
	}
	return names
}
