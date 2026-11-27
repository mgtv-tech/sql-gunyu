package postgresql

import (
	"context"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestWhereIndexAgentLanguageAndOfflineBoundary(t *testing.T) {
	ctx := context.Background()
	agent, err := NewAnalysisAgent(ctx, "", WithLanguage("zh"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	for _, tc := range []struct {
		sql, rule string
		keys      []string
	}{
		{`SELECT id FROM events WHERE id = 7`, "PG.WHERE_COLUMN_WITHOUT_INDEX", nil},
		{`SELECT id FROM events WHERE id = 7`, "PG.COMPOSITE_INDEX_LEADING_COLUMN", []string{"tenant", "id"}},
		{`SELECT id FROM events WHERE abs(id) = 7`, "PG.PREDICATE_EXPRESSION", []string{"id"}},
	} {
		statement, err := parser.Parse(tc.sql)
		if err != nil {
			t.Fatal(err)
		}
		bound, err := parser.Bind(statement, []parser.RelationMetadata{{OID: 10, Schema: "public", Name: "events"}}, []string{"public"})
		if err != nil {
			t.Fatal(err)
		}
		relation := &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Columns: []pgdb.Column{{Name: "id", AttributeNumber: 1, TypeOID: 23, TypeName: "int4"}, {Name: "tenant", AttributeNumber: 2, TypeOID: 23, TypeName: "int4"}}}
		if tc.keys != nil {
			relation.Indexes = []pgdb.Index{{AccessMethod: "btree", Valid: true, Ready: true, Live: true, KeyColumns: tc.keys}}
		}
		for _, language := range []string{"", "en", "zh-CN"} {
			opts := []analysis.RequestOption{analysis.WithLanguage(language)}
			// Exercise the same request-language/catalog wiring used by connected
			// Analyze, with offline catalog evidence. Real I/O is tested separately.
			issues := optimizer.NewDefaultRegistry().Analyze(&optimizer.AnalyzeContext{Statement: statement, Bound: bound, Relations: []*pgdb.Relation{relation}, Language: agent.resolveLanguage(opts...), Catalog: agent.catalog})
			count := 0
			for _, issue := range issues {
				if issue.Rule != tc.rule {
					continue
				}
				count++
				if issue.Source != analysis.IssueSourceCombined || (strings.Contains(issue.Description.Text, "索引")) != (language != "en") {
					t.Fatalf("request %q: %+v", language, issue)
				}
			}
			if count != 1 {
				t.Fatalf("rule count=%d", count)
			}
			result, err := agent.AnalyzeStatic(ctx, tc.sql, opts...)
			if err != nil {
				t.Fatal(err)
			}
			for _, issue := range result.Issues {
				if issue.Rule == "PG.WHERE_COLUMN_WITHOUT_INDEX" || issue.Rule == "PG.COMPOSITE_INDEX_LEADING_COLUMN" || (issue.Rule == "PG.PREDICATE_EXPRESSION" && issue.Source != analysis.IssueSourceAST) {
					t.Fatalf("offline borrowed catalog: %+v", issue)
				}
			}
		}
	}
}
