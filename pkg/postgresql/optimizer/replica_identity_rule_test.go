package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestReplicaIdentityMissingPositiveNegative(t *testing.T) {
	sql := `SELECT id FROM accounts`
	statement, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	publishedNothing := []*pgdb.Relation{{
		Schema: "public", Name: "accounts", ReplicaIdentity: "n",
		Publications: []pgdb.Publication{{Name: "acct_pub", Update: true, Delete: true}},
	}}
	issue := findIssueByRule(NewDefaultRegistry().Analyze(&AnalyzeContext{Statement: statement, Relations: publishedNothing, Language: "en"}), "PG.REPLICA_IDENTITY_MISSING")
	if issue == nil || issue.Severity != analysis.SeverityCritical || issue.Table != "accounts" || issue.Column != "" {
		t.Fatalf("issue=%#v", issue)
	}
	assertNoExecutableAction(t, issue)

	withPK := []*pgdb.Relation{{
		Schema: "public", Name: "accounts", ReplicaIdentity: "d",
		Indexes:      []pgdb.Index{{Name: "accounts_pkey", Primary: true, Valid: true}},
		Publications: []pgdb.Publication{{Name: "acct_pub", Update: true, Delete: true}},
	}}
	if findIssueByRule(NewDefaultRegistry().Analyze(&AnalyzeContext{Statement: statement, Relations: withPK}), "PG.REPLICA_IDENTITY_MISSING") != nil {
		t.Fatal("default replica identity with PK must not fire")
	}
	noPub := []*pgdb.Relation{{Schema: "public", Name: "accounts", ReplicaIdentity: "n"}}
	if findIssueByRule(NewDefaultRegistry().Analyze(&AnalyzeContext{Statement: statement, Relations: noPub}), "PG.REPLICA_IDENTITY_MISSING") != nil {
		t.Fatal("no publication must not fire")
	}
	if findIssueByRule(NewDefaultRegistry().Analyze(&AnalyzeContext{Statement: statement}), "PG.REPLICA_IDENTITY_MISSING") != nil {
		t.Fatal("missing catalog must not fire")
	}
}

func TestReplicaIdentityMissingLanguage(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	statement, err := parser.Parse(`SELECT id FROM accounts`)
	if err != nil {
		t.Fatal(err)
	}
	relations := []*pgdb.Relation{{
		Schema: "public", Name: "accounts", ReplicaIdentity: "d",
		Publications: []pgdb.Publication{{Name: "acct_pub", Update: true, Delete: false}},
	}}
	english := findIssueByRule(NewDefaultRegistry().Analyze(&AnalyzeContext{Statement: statement, Relations: relations, Language: "en", Catalog: catalog}), "PG.REPLICA_IDENTITY_MISSING")
	chinese := findIssueByRule(NewDefaultRegistry().Analyze(&AnalyzeContext{Statement: statement, Relations: relations, Language: "zh-CN", Catalog: catalog}), "PG.REPLICA_IDENTITY_MISSING")
	if english == nil || chinese == nil || english.Description.Text == chinese.Description.Text || !containsCJK(chinese.Description.Text) {
		t.Fatalf("en=%q zh=%q", english.Description.Text, chinese.Description.Text)
	}
}
