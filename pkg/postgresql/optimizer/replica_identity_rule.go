package optimizer

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

type replicaIdentityMissingRule struct{}

func (replicaIdentityMissingRule) Name() string { return "PG.REPLICA_IDENTITY_MISSING" }
func (replicaIdentityMissingRule) SubRules() []string {
	return []string{"PG.REPLICA_IDENTITY_MISSING.REVIEW"}
}
func (replicaIdentityMissingRule) Requirements() Requirement { return RequiresAST }
func (replicaIdentityMissingRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || len(ctx.Relations) == 0 {
		return nil
	}
	var location parser.Location
	if ctx.Statement != nil {
		location = ctx.Statement.Location
	}
	issues := make([]*analysis.Issue, 0)
	for _, relation := range ctx.Relations {
		if relation == nil || !replicaIdentityRequired(relation) || replicaIdentitySufficient(relation) {
			continue
		}
		publication := firstUpdateDeletePublication(relation)
		issues = append(issues, &analysis.Issue{
			Rule: "PG.REPLICA_IDENTITY_MISSING", Source: analysis.IssueSourceCombined, Category: "SAFETY",
			Type: "REPLICA_IDENTITY_MISSING", Severity: analysis.SeverityCritical, Clause: "REPLICA IDENTITY",
			Schema: relation.Schema, Table: relation.Name,
			Location: analysisLocation(location),
			Description: localize(ctx.Catalog, ctx.Language, replicaIdentityMissingDescriptionMessage, map[string]any{
				"Table": quotePGIdentifier(relation.Name), "Publication": quotePGIdentifier(publication), "Identity": replicaIdentityLabel(relation.ReplicaIdentity),
			}),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.REPLICA_IDENTITY_MISSING.REVIEW", Type: analysis.SuggestionConfiguration,
				Summary: localize(ctx.Catalog, ctx.Language, criticalDDLReviewSummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, criticalDDLReviewReasonMessage, nil),
			}},
		})
	}
	return issues
}

func replicaIdentityRequired(relation *pgdb.Relation) bool {
	for _, publication := range relation.Publications {
		if publication.Update || publication.Delete {
			return true
		}
	}
	return false
}

func replicaIdentitySufficient(relation *pgdb.Relation) bool {
	switch relation.ReplicaIdentity {
	case "f", "i":
		return true
	case "n":
		return false
	default:
		for _, index := range relation.Indexes {
			if index.Primary && index.Valid {
				return true
			}
		}
		return false
	}
}

func firstUpdateDeletePublication(relation *pgdb.Relation) string {
	for _, publication := range relation.Publications {
		if publication.Update || publication.Delete {
			return publication.Name
		}
	}
	return ""
}

func replicaIdentityLabel(identity string) string {
	switch identity {
	case "n":
		return "NOTHING"
	case "f":
		return "FULL"
	case "i":
		return "USING INDEX"
	default:
		return "DEFAULT"
	}
}
