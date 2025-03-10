package mysql

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

func TestDclHandler(t *testing.T) {
	suite.Run(t, new(ruleHanderDclTest))
}

type ruleHanderDclTest struct {
	auditRuleBaseTest
}

func (r *ruleHanderDclTest) TestSelectWildcard() {
	level := getAuditRuleById(SQLRuleSelectWildcardID).Level

	testCases := []ruleTestCase{
		{sql: `SELECT id, age FROM users WHERE id = 18`, expected: nil},
		{sql: `SELECT * FROM users JOIN t1 ON users.id = t1.id`, expected: []AuditRuleLevel{level}},
		{sql: `SELECT id, age, * FROM users WHERE id = 18`, expected: []AuditRuleLevel{level}},
	}

	r.RunTestCases([]string{SQLRuleSelectWildcardID}, testCases)
}
