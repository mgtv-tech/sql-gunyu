package mysql

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

func TestDDLHandler(t *testing.T) {
	suite.Run(t, new(ruleHanderDDLTest))
}

type ruleHanderDDLTest struct {
	auditRuleBaseTest
}

func (r *ruleHanderDDLTest) TestCreateTempTable() {
	rule := getAuditRuleByID(SQLRuleDDLCreateTempTableID)

	testCases := []ruleTestCase{
		{sql: `CREATE TABLE table1 (id INT)`, expected: nil},
		{sql: `CREATE TEMPORARY TABLE temp_table (id INT)`, expected: []AuditRuleLevel{rule.Level}},
	}

	r.RunTestCases([]string{SQLRuleDDLCreateTempTableID}, testCases)
}
