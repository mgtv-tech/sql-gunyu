package optimizer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"sort"
	"strings"
	"unicode"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// NeedsSpecialIndexCapabilities avoids additional catalog I/O on ordinary SQL.
func NeedsSpecialIndexCapabilities(s *parser.Statement) bool {
	if s == nil {
		return false
	}
	for _, c := range s.Conditions {
		if c.Kind == parser.ConditionTrgmPattern && usefulTrigramPattern(c.Pattern) {
			return true
		}
		if c.Kind == parser.ConditionIndexExpression && c.FunctionName == "lower" && (c.FunctionSchema == "" || c.FunctionSchema == "pg_catalog") {
			return true
		}
	}
	return false
}

type specialIndexRule struct{ kind parser.ConditionKind }

func (r specialIndexRule) Name() string {
	switch r.kind {
	case parser.ConditionIndexExpression:
		return "PG.EXPRESSION_INDEX_CANDIDATE"
	case parser.ConditionPartialNull:
		return "PG.PARTIAL_INDEX_CANDIDATE"
	default:
		return "PG.TRGM_LIKE_CANDIDATE"
	}
}
func (specialIndexRule) SubRules() []string        { return nil }
func (specialIndexRule) Requirements() Requirement { return RequiresBoth }

// This renderer's input contains identifiers and a closed operation set only.
// No predicate literal, caller-provided expression SQL or sampled value enters
// either its fingerprint or DDL. These designs are intentionally not passed to
// the ordinary-column B-tree what-if model.
type specialIndexDesign struct {
	Schema, Table, Kind, Column, NullOperator string
	Keys                                      []string
	Opclass                                   pgdb.TrigramOpclass
}

func (d specialIndexDesign) render() (string, string) {
	canonical, _ := json.Marshal(d)
	digest := sha256.Sum256(canonical)
	name := "idx_sg_" + hex.EncodeToString(digest[:12])
	prefix := "CREATE INDEX " + quotePGIdentifier(name) + " ON " + quotePGIdentifier(d.Schema) + "." + quotePGIdentifier(d.Table)
	switch d.Kind {
	case "expression":
		return name, prefix + " USING btree (pg_catalog.lower(" + quotePGIdentifier(d.Column) + ") pg_catalog.text_ops)"
	case "partial":
		if d.NullOperator != "IS NULL" && d.NullOperator != "IS NOT NULL" {
			return "", ""
		}
		if len(d.Keys) == 0 || len(d.Keys) > maxPostgreSQLIndexColumns {
			return "", ""
		}
		keys := make([]string, len(d.Keys))
		for i, k := range d.Keys {
			keys[i] = quotePGIdentifier(k)
		}
		return name, prefix + " USING btree (" + strings.Join(keys, ", ") + ") WHERE " + quotePGIdentifier(d.Column) + " " + d.NullOperator
	case "trgm":
		if (d.Opclass.Method != "gin" || d.Opclass.Name != "gin_trgm_ops") && (d.Opclass.Method != "gist" || d.Opclass.Name != "gist_trgm_ops") {
			return "", ""
		}
		if d.Opclass.Schema == "" {
			return "", ""
		}
		return name, prefix + " USING " + d.Opclass.Method + " (" + quotePGIdentifier(d.Column) + " " + quotePGIdentifier(d.Opclass.Schema) + "." + quotePGIdentifier(d.Opclass.Name) + ")"
	}
	return "", ""
}

func (r specialIndexRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if !catalogContextAvailable(ctx) || ctx.Plan == nil {
		return nil
	}
	var issues []*analysis.Issue
	seen := map[string]bool{}
	issuePositions := map[string]int{}
	for _, fact := range ctx.Statement.Conditions {
		if fact.Kind != r.kind {
			continue
		}
		column, ok := resolveCatalogColumn(ctx, fact.Column)
		if !ok || !relationSupportsIndexAdvice(column.relation) || column.relation.Kind != "r" || len(column.relation.Partitions) > 0 {
			continue
		}
		scanned := false
		walkPlan(ctx.Plan.Root, func(n *explain.PlanNode) {
			if (n.NodeType == "Seq Scan" || n.NodeType == "Parallel Seq Scan") && catalogPlanMatches(ctx, n, column) && column.relation.Tuples >= 1000 {
				scanned = true
			}
		})
		if !scanned {
			continue
		}
		design := specialIndexDesign{Schema: column.relation.Schema, Table: column.relation.Name, Column: column.column.Name}
		var designs []specialIndexDesign
		message := specialExpressionMessage
		switch r.kind {
		case parser.ConditionIndexExpression:
			if fact.FunctionName != "lower" || (fact.FunctionSchema != "" && fact.FunctionSchema != "pg_catalog") || column.column.TypeOID != 25 {
				continue
			}
			if hasSpecialIndexUncertainty(column, "expression", nil) {
				continue
			}
			design.Kind = "expression"
			proof := ctx.SpecialIndexes
			if proof != nil && proof.LowerImmutable && (fact.FunctionSchema == "pg_catalog" || proof.LowerVisible) && specialTextCollation(ctx, column) && specialKeyWidth(column) && expressionPeerCompatible(ctx, fact, column) {
				designs = append(designs, design)
			}
		case parser.ConditionPartialNull:
			if fact.Clause != "WHERE" || !column.column.Nullable || !specialScalarType(column.column.TypeOID) {
				continue
			}
			message = specialPartialMessage
			design.Kind, design.NullOperator = "partial", fact.Operator
			design.Keys = partialIndexKeys(ctx, column)
			if len(design.Keys) == 0 || hasSpecialIndexUncertainty(column, "partial", design.Keys) {
				continue
			}
			for _, stats := range column.relation.Statistics {
				if stats.Column != column.column.Name || stats.Inherited || math.IsNaN(stats.NullFraction) || math.IsInf(stats.NullFraction, 0) || stats.NullFraction < 0 || stats.NullFraction > 1 {
					continue
				}
				fraction := stats.NullFraction
				if fact.Operator == "IS NOT NULL" {
					fraction = 1 - fraction
				}
				maintenance := column.relation.StatisticsMaintenance
				stale := maintenance.ModificationsSinceAnalyze > 0 && maintenance.AnalyzeThreshold >= 0 && float64(maintenance.ModificationsSinceAnalyze) >= maintenance.AnalyzeThreshold
				if fraction > 0 && fraction <= 0.3 && !stale {
					designs = append(designs, design)
				}
				break
			}
		case parser.ConditionTrgmPattern:
			if column.column.TypeOID != 25 || !usefulTrigramPattern(fact.Pattern) || hasSpecialIndexUncertainty(column, "trgm", nil) {
				continue
			}
			message = specialTrgmMessage
			design.Kind = "trgm"
			if specialTextCollation(ctx, column) {
				for _, opclass := range ctx.SpecialIndexes.TrigramOpclasses {
					d := design
					d.Opclass = opclass
					designs = append(designs, d)
				}
			}
		}
		issue := catalogIssue(ctx, r.Name(), fact.Clause, "PERFORMANCE", column, fact.Location, message, nil)
		issue.Severity = analysis.SeverityInfo
		sort.Slice(designs, func(i, j int) bool {
			return designs[i].Opclass.Method+"/"+designs[i].Opclass.Schema < designs[j].Opclass.Method+"/"+designs[j].Opclass.Schema
		})
		for _, d := range designs {
			name, ddl := d.render()
			if ddl == "" || seen[name] {
				continue
			}
			seen[name] = true
			suggestion := localizedSuggestion("PG.INDEX."+name, analysis.SuggestionIndex, ctx.Catalog, ctx.Language,
				nil, nil, specialIndexValidationMessage, nil)
			// The summary reuses the issue description text, so it shares the same template ref.
			suggestion.Summary, suggestion.SummaryRef = issue.Description.Text, issue.DescriptionRef
			suggestion.Action = localizedAction(analysis.ActionSQL, ddl, ctx.Catalog, ctx.Language, specialIndexValidationMessage, nil)
			issue.Suggestions = append(issue.Suggestions, suggestion)
		}
		// JSON tuple identity avoids collisions from slashes in quoted names.
		keyBytes, _ := json.Marshal([]string{r.Name(), design.Schema, design.Table, design.Column, design.NullOperator})
		key := string(keyBytes)
		if position, exists := issuePositions[key]; exists {
			if len(issue.Suggestions) > 0 && issues[position].Suggestions[0].Action == nil {
				issues[position] = issue
			}
			continue
		}
		if len(issue.Suggestions) == 0 {
			suggestion := localizedSuggestion(r.Name()+".REVIEW", analysis.SuggestionIndex, ctx.Catalog, ctx.Language,
				nil, nil, specialIndexMissingProofMessage, nil)
			suggestion.Summary, suggestion.SummaryRef = issue.Description.Text, issue.DescriptionRef
			issue.Suggestions = []*analysis.Suggestion{suggestion}
		}
		issuePositions[key] = len(issues)
		issues = append(issues, issue)
	}
	return issues
}

func expressionPeerCompatible(ctx *AnalyzeContext, fact parser.Condition, column catalogColumn) bool {
	if fact.ExpressionPeer.Column.Value == "" {
		return true
	}
	peer, ok := resolveCatalogColumn(ctx, fact.ExpressionPeer)
	if !ok || peer.column.TypeOID != 25 || peer.column.CollationOID != column.column.CollationOID {
		return false
	}
	return fact.PeerFunctionSchema == "pg_catalog" || (fact.PeerFunctionSchema == "" && ctx.SpecialIndexes.LowerVisible)
}

func specialTextCollation(ctx *AnalyzeContext, c catalogColumn) bool {
	if ctx.SpecialIndexes == nil || c.column.CollationOID == 0 {
		return false
	}
	for _, oid := range ctx.SpecialIndexes.DeterministicCollations {
		if oid == c.column.CollationOID {
			return true
		}
	}
	return false
}

func specialScalarType(oid uint32) bool {
	switch oid {
	case 16, 20, 21, 23, 25, 700, 701, 1043, 1082, 1114, 1184, 1700, 2950:
		return true
	}
	return false
}

func specialKeyWidth(c catalogColumn) bool {
	for _, s := range c.relation.Statistics {
		if s.Column == c.column.Name && !s.Inherited {
			return s.AverageWidth > 0 && s.AverageWidth <= maxDefaultIndexTupleWidth
		}
	}
	return false
}

func partialIndexKeys(ctx *AnalyzeContext, c catalogColumn) []string {
	keys := map[string]bool{}
	for _, f := range ctx.Statement.Conditions {
		if f.Kind != parser.ConditionConjunctKey || f.Clause != "WHERE" || f.Operator != "=" {
			continue
		}
		k, ok := resolveCatalogColumn(ctx, f.Column)
		if !ok || k.binding != c.binding || k.column.Name == c.column.Name {
			continue
		}
		// Fixed-width built-in keys avoid collatable/custom operator and tuple-width
		// uncertainty. NULL predicate columns can still be text or other scalars.
		switch k.column.TypeOID {
		case 16, 20, 21, 23, 1082, 1114, 1184, 2950:
			keys[k.column.Name] = true
		}
	}
	result := make([]string, 0, len(keys))
	for k := range keys {
		result = append(result, k)
	}
	sort.Strings(result)
	if len(result) > maxPostgreSQLIndexColumns {
		return nil
	}
	return result
}

func hasSpecialIndexUncertainty(c catalogColumn, kind string, keys []string) bool {
	for _, idx := range c.relation.Indexes {
		if !idx.Valid || !idx.Ready || !idx.Live {
			continue
		}
		switch kind {
		case "expression":
			if idx.Expression != "" {
				return true
			}
		case "partial":
			if idx.Predicate != "" || idx.Expression != "" {
				return true
			}
			if idx.AccessMethod == "btree" && len(keys) > 0 && len(idx.KeyColumns) > 0 && idx.KeyColumns[0] == keys[0] {
				return true
			}
		case "trgm":
			if (idx.AccessMethod == "gin" || idx.AccessMethod == "gist") && (idx.Expression != "" || (len(idx.KeyColumns) > 0 && idx.KeyColumns[0] == c.column.Name)) {
				return true
			}
		}
	}
	return false
}

func usefulTrigramPattern(pattern string) bool {
	if !strings.HasPrefix(pattern, "%") && !strings.HasPrefix(pattern, "_") {
		return false
	}
	// ESCAPE clauses are excluded in the parser. Backslashes are conservative
	// here because wildcard interpretation otherwise depends on escape syntax.
	if strings.ContainsRune(pattern, 92) {
		return false
	}
	run := 0
	for _, r := range pattern {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			run++
			if run >= 3 {
				return true
			}
		} else {
			run = 0
		}
	}
	return false
}
