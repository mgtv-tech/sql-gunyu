package optimizer

import (
	"sort"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
)

var crossSchemaJoinMessage = &goi18n.Message{ID: "PGCrossSchemaJoinDescription", Other: "This query block references multiple schemas: {{.Schemas}}. Unqualified names use the caller-declared static default when supplied; catalog existence and access cost have not been inferred."}

type crossSchemaJoinRule struct{}

func (crossSchemaJoinRule) Name() string              { return "PG.CROSS_SCHEMA_JOIN" }
func (crossSchemaJoinRule) SubRules() []string        { return nil }
func (crossSchemaJoinRule) Requirements() Requirement { return RequiresAST }
func (rule crossSchemaJoinRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil {
		return nil
	}
	ctes := parser.ResolveCTEReferences(ctx.Statement)
	byBlock := map[int]map[string]bool{}
	locations := map[int]parser.Location{}
	for i, ref := range ctx.Statement.Relations {
		if ctes[i] >= 0 {
			continue
		}
		schema := ref.Schema.Value
		if schema == "" {
			schema = ctx.DefaultSchema
		}
		if schema == "" {
			continue
		}
		if byBlock[ref.QueryBlockID] == nil {
			byBlock[ref.QueryBlockID] = map[string]bool{}
			locations[ref.QueryBlockID] = ref.Location
		}
		byBlock[ref.QueryBlockID][schema] = true
	}
	ids := []int{}
	for id, schemas := range byBlock {
		if len(schemas) > 1 {
			ids = append(ids, id)
		}
	}
	sort.Ints(ids)
	var issues []*analysis.Issue
	for _, id := range ids {
		schemas := []string{}
		for schema := range byBlock[id] {
			schemas = append(schemas, schema)
		}
		sort.Strings(schemas)
		issues = append(issues, describe(&analysis.Issue{Rule: rule.Name(), Type: "CROSS_SCHEMA_JOIN", Category: "SQL_REVIEW", Source: analysis.IssueSourceAST, Severity: analysis.SeverityNotice, Clause: "FROM", Location: analysisLocation(locations[id]), Targets: []analysis.SQLTarget{{QueryBlockID: "qb" + strconv.Itoa(id), Clause: "FROM", BindingStatus: "UNRESOLVED"}}}, ctx.Catalog, ctx.Language, crossSchemaJoinMessage, map[string]any{"Schemas": strings.Join(schemas, ", ")}))
	}
	return issues
}
