package optimizer

import (
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"strings"
	"testing"
)

func TestCompositeLeadingProofPerORBranch(t *testing.T) {
	for _, tc := range []struct {
		predicate string
		want      int
	}{
		{`id=1 AND label='a'`, 0},
		{`(id=1 AND label='a') OR (label='b' AND payload='{}'::jsonb)`, 1},
		{`(id=1 AND label='a') OR (id=2 AND label='b')`, 0},
		{`id=1 OR label='a'`, 1},
	} {
		t.Run(tc.predicate, func(t *testing.T) {
			query := "SELECT id FROM events WHERE " + tc.predicate
			ctx := whereIndexContext(t, query, catalogTestIndex("btree", "id", "label"))
			issues := NewRegistry(compositeIndexLeadingColumnRule{}).Analyze(ctx)
			if len(issues) != tc.want {
				t.Fatalf("branches incorrectly share prefix: got=%#v want=%d", issues, tc.want)
			}
			if tc.want != 0 {
				issue := issues[0]
				if issue.Column != "label" || issue.Clause != "WHERE" || issue.Location == nil || issue.DescriptionRef.Args["Leading"] != `"id"` || issue.Location.StartOffset != strings.LastIndex(query, "label") {
					t.Fatalf("branch ownership=%#v", issue)
				}
			}
		})
	}
}

func TestCompositeLeadingSourceBooleanMatrix(t *testing.T) {
	for _, tc := range []struct {
		predicate string
		want      int
		blocked   bool
	}{
		{`label='x' OR label='y'`, 1, false},
		{`(label='x' AND age=1) OR (label='y' AND age=2)`, 1, false},
		{`name='a' OR label='x'`, 1, false},
		{`label='x' AND (name='a' OR age=1)`, 1, false},
		{`name='a' OR name='b'`, 0, false},
		{`(name='a' AND label='x') OR (name='b' AND label='y')`, 0, false},
		{`name='a' AND (label='x' OR age=1)`, 0, false},
		{`name LIKE '%a%' OR name LIKE '%b%'`, 1, true},
	} {
		t.Run(tc.predicate, func(t *testing.T) {
			ctx := whereIndexContext(t, "SELECT id FROM events WHERE "+tc.predicate, catalogTestIndex("btree", "name", "label"))
			ctx.Relations[0].Columns = append(ctx.Relations[0].Columns, pgdb.Column{AttributeNumber: 4, Name: "name", TypeOID: 25, TypeName: "text"}, pgdb.Column{AttributeNumber: 5, Name: "age", TypeOID: 23, TypeName: "int4"})
			issues := NewRegistry(compositeIndexLeadingColumnRule{}).Analyze(ctx)
			if len(issues) != tc.want {
				t.Fatalf("per-branch leading contract=%#v want%d", issues, tc.want)
			}
			if tc.want == 0 {
				return
			}
			wantID := compositeIndexLeadingColumnMessage.ID
			if tc.blocked {
				wantID = "PGCompositeIndexLeadingPatternDescription"
			}
			if issues[0].Rule != "PG.COMPOSITE_INDEX_LEADING_COLUMN" || issues[0].DescriptionRef == nil || issues[0].DescriptionRef.ID != wantID || issues[0].Location == nil || issues[0].Schema != "public" || issues[0].Table != "events" || issues[0].Clause != "WHERE" {
				t.Fatalf("leading semantic fields=%#v", issues[0])
			}
		})
	}
}
