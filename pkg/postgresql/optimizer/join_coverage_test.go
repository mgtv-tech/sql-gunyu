package optimizer

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
)

func TestJoinCompletePrefixCoverage(t *testing.T) {
	for _, tc := range []struct {
		name    string
		indexes []pgdb.Index
		want    bool
	}{
		{"none", nil, true},
		{"one key", []pgdb.Index{catalogTestIndex("btree", "user_id")}, true},
		{"two singleton indexes", []pgdb.Index{catalogTestIndex("btree", "user_id"), catalogTestIndex("btree", "age")}, true},
		{"complete prefix", []pgdb.Index{catalogTestIndex("btree", "user_id", "age")}, false},
		{"reversed equalities", []pgdb.Index{catalogTestIndex("btree", "age", "user_id")}, false},
		{"extra suffix", []pgdb.Index{catalogTestIndex("btree", "age", "user_id", "id")}, false},
		{"interrupted prefix", []pgdb.Index{catalogTestIndex("btree", "user_id", "id", "age")}, true},
		{"unrelated leading key", []pgdb.Index{catalogTestIndex("btree", "id", "user_id", "age")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := migrationDynamicContext(t, `SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id AND u.age=o.age AND u.id=o.user_id`)
			ctx.Relations[0].Indexes = []pgdb.Index{catalogTestIndex("btree", "id", "age")}
			ctx.Relations[1].Indexes = tc.indexes
			before, _ := json.Marshal(ctx)
			issues := NewRegistry(joinIndexCoverageRule{}).Analyze(ctx)
			if len(issues) != boolCount(tc.want) {
				t.Fatalf("coverage=%#v wantMissing=%v", issues, tc.want)
			}
			if tc.want {
				issue := issues[0]
				if issue.Rule != "PG.JOIN_INDEX_COVERAGE" || issue.Table != "orders" || issue.Column != "age, user_id" || issue.Clause != "JOIN_ON" || len(issue.Targets) != 1 || issue.Targets[0].Alias != "o" || !reflect.DeepEqual(issue.Targets[0].Columns, []string{"age", "user_id"}) || issue.Location == nil || issue.DescriptionRef.ID != joinIndexCoverageMessage.ID {
					t.Fatalf("coverage identity=%#v", issue)
				}
			}
			after, _ := json.Marshal(ctx)
			if string(before) != string(after) {
				t.Fatal("coverage changed source evidence")
			}
		})
	}
}

func TestJoinCoverageDoesNotInventPhysicalRoles(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, algorithm := range []string{"Hash Join", "Merge Join", "Nested Loop", "Custom Join"} {
		for _, language := range []string{"", "en", "zh", "zh-CN", "unsupported"} {
			t.Run(algorithm+language, func(t *testing.T) {
				ctx := migrationDynamicContext(t, `SELECT u.id FROM users u JOIN orders o ON u.age=o.age`)
				for _, relation := range ctx.Relations {
					relation.Indexes = nil
				}
				ctx.Plan = migrationAuditJoinPlan()
				ctx.Plan.Root.NodeType = algorithm
				ctx.Language = language
				ctx.Catalog = catalog
				issues := NewRegistry(joinIndexCoverageRule{}).Analyze(ctx)
				if len(issues) != 2 {
					t.Fatalf("two independently uncovered sides=%#v", issues)
				}
				paths := map[string]string{}
				for _, issue := range issues {
					if issue.Column != "age" || issue.Clause != "JOIN_ON" || issue.DescriptionRef.ID != joinIndexCoverageMessage.ID || len(issue.Targets) != 1 {
						t.Fatalf("lost coverage semantics=%#v", issue)
					}
					paths[issue.Targets[0].Alias] = issue.Targets[0].PlanPath
					want := "join algorithm"
					if language == "zh-CN" || language == "zh" {
						want = "连接算法"
					}
					if !strings.Contains(issue.Description.Text, want) {
						t.Fatalf("missing qualified explanation: %s", issue.Description.Text)
					}
				}
				if !reflect.DeepEqual(paths, map[string]string{"u": "0.0", "o": "0.1"}) {
					t.Fatalf("path ownership=%v", paths)
				}
				ctx.Relations[0].Indexes = []pgdb.Index{catalogTestIndex("btree", "age")}
				if one := NewRegistry(joinIndexCoverageRule{}).Analyze(ctx); len(one) != 1 || one[0].Table != "orders" {
					t.Fatalf("covered side diagnosed=%#v", one)
				}
				policy := DefaultRulePolicy()
				policy.DisabledRules["PG.JOIN_INDEX_COVERAGE"] = true
				if disabled := newRegistry(policy, analysis.DefaultDiagnosticPolicy(), joinIndexCoverageRule{}).Analyze(ctx); len(disabled) != 0 {
					t.Fatalf("disabled producer revived: %#v", disabled)
				}
			})
		}
	}
}

func TestJoinCoverageScopesAndDeduplication(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		counts    map[string]int
	}{
		{"same pair duplicate", `SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id AND u.id=o.user_id`, map[string]int{"u": 1, "o": 1}},
		{"same columns across joins", `SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id AND u.age=o.age JOIN orders p ON u.id=p.user_id AND u.age=p.age`, map[string]int{"u": 1, "o": 1, "p": 1}},
		{"same side nested joins", `SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id JOIN orders p ON u.id=p.user_id AND u.age=p.age`, map[string]int{"u": 1, "o": 1, "p": 1}},
		{"self join distinct aliases", `SELECT u.id FROM users u JOIN users v ON u.age=v.age`, map[string]int{"u": 1, "v": 1}},
		{"USING two columns", `SELECT u.id FROM users u JOIN orders o USING(id,age)`, map[string]int{"u": 1, "o": 1}},
		{"derived direct outputs", `SELECT u.id FROM users u JOIN (SELECT user_id,age FROM orders) o ON u.id=o.user_id AND u.age=o.age`, map[string]int{"u": 1, "orders": 1}},
		{"NOT cannot be equality proof", `SELECT u.id FROM users u JOIN orders o ON NOT(u.id=o.user_id)`, map[string]int{}},
		{"null safe comparison not ordinary equality", `SELECT u.id FROM users u JOIN orders o ON u.id IS NOT DISTINCT FROM o.user_id`, map[string]int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := migrationDynamicContext(t, tc.sql)
			for _, relation := range ctx.Relations {
				relation.Indexes = nil
			}
			got := map[string]int{}
			issues := NewRegistry(joinIndexCoverageRule{}).Analyze(ctx)
			for _, issue := range issues {
				if len(issue.Targets) != 1 {
					t.Fatalf("missing occurrence=%#v", issue)
				}
				got[issue.Targets[0].Alias]++
			}
			if !reflect.DeepEqual(got, tc.counts) {
				t.Fatalf("coverage aliases=%v want%v; %#v", got, tc.counts, issues)
			}
		})
	}
}

func TestJoinCoverageKeepsMaximalIndependentSets(t *testing.T) {
	ctx := migrationDynamicContext(t, `SELECT u.id FROM users u
 JOIN orders a ON u.id=a.user_id
 JOIN orders b ON u.id=b.user_id AND u.age=b.age
 JOIN orders c ON u.id=c.user_id AND u.age=c.age AND u.status=c.status
 JOIN orders d ON u.id=d.user_id AND u.city=d.city`)
	for _, relation := range ctx.Relations {
		relation.Indexes = nil
	}
	var got []string
	for _, issue := range NewRegistry(joinIndexCoverageRule{}).Analyze(ctx) {
		if issue.Targets[0].Alias == "u" {
			got = append(got, issue.Column)
		}
	}
	if !reflect.DeepEqual(got, []string{"age, id, status", "city, id"}) {
		t.Fatalf("covered subsets or independent sets lost: %v", got)
	}
	// Two overlapping partial indexes still do not supply one complete prefix.
	ctx = migrationDynamicContext(t, `SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id AND u.age=o.age AND u.status=o.status`)
	ctx.Relations[0].Indexes = []pgdb.Index{catalogTestIndex("btree", "id", "age", "status")}
	ctx.Relations[1].Indexes = []pgdb.Index{catalogTestIndex("btree", "user_id", "age"), catalogTestIndex("btree", "age", "status")}
	gotIssues := NewRegistry(joinIndexCoverageRule{}).Analyze(ctx)
	if len(gotIssues) != 1 || gotIssues[0].Column != "age, status, user_id" {
		t.Fatalf("overlap invented complete coverage=%#v", gotIssues)
	}
	ctx = migrationDynamicContext(t, `SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id`)
	ctx.Relations[0].Indexes = []pgdb.Index{catalogTestIndex("btree", "id", "age")}
	ctx.Relations[1].Indexes = []pgdb.Index{catalogTestIndex("btree", "user_id", "age")}
	if got := NewRegistry(joinIndexCoverageRule{}).Analyze(ctx); len(got) != 0 {
		t.Fatalf("single leading equality missed=%#v", got)
	}
}
