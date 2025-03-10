package mysql

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

func TestSqlWhereNoSubqueryHandler(t *testing.T) {
	suite.Run(t, new(sqlWhereSubQueryHandlerTest))
}

func TestSqlNotInNullHandler(t *testing.T) {

}

type sqlWhereSubQueryHandlerTest struct {
	auditRuleBaseTest
}

func (r *sqlWhereSubQueryHandlerTest) TestSqlWhereNoSubqueryHandler() {

	r.Run("subquery", func() {
		rule := getAuditRuleById(SQLRuleWhereNoSubQueryID)
		testCases := []ruleTestCase{
			{sql: `SELECT * FROM users WHERE id = 18`, expected: nil},
			{sql: `SELECT * FROM users WHERE id in (SELECT id FROM users WHERE age > 18)`, expected: []AuditRuleLevel{rule.Level}},
			{sql: `SELECT * FROM users WHERE id in (SELECT * FROM users WHERE age > 18)`, expected: []AuditRuleLevel{rule.Level}},
		}

		r.RunTestCases([]string{SQLRuleWhereNoSubQueryID}, testCases)
	})

	r.Run("scalar subquery", func() {

		rule := getAuditRuleById(SQLRuleWhereNoScalarSubqueryID)

		testCases := []ruleTestCase{
			{sql: `SELECT * FROM users WHERE id = 18`, expected: nil},
			{sql: `SELECT * FROM users WHERE id in (SELECT id FROM users WHERE age > 18)`, expected: []AuditRuleLevel{rule.Level}},
			{sql: `SELECT * FROM users WHERE id in (SELECT id, id2 FROM users WHERE age > 18)`, expected: nil},
		}

		r.RunTestCases([]string{SQLRuleWhereNoScalarSubqueryID}, testCases)
	})
}

func (r *sqlWhereSubQueryHandlerTest) TestNotInNullHandler() {
	rule := getAuditRuleById(SQLRuleSubqueryNotInNullID)

	testCases := []ruleTestCase{
		{sql: "use test1", expected: nil},
		{sql: `SELECT * FROM users WHERE id = 18`, expected: nil},
		{sql: `SELECT * FROM users WHERE id NOT IN (select id_null from t1)`,
			expected: []AuditRuleLevel{rule.Level}},

		{sql: `SELECT * FROM users WHERE id NOT IN (select id_null from t1) union 
			SELECT * FROM t1 WHERE id NOT in(select id_null from t1)`,
			expected: []AuditRuleLevel{rule.Level, rule.Level}},
		// // @TODO
		{sql: `SELECT * FROM users WHERE id NOT IN (select id from (select id_null as id from t1))`,
			expected: nil},
	}

	r.RunTestCases([]string{SQLRuleSubqueryNotInNullID}, testCases)
}
