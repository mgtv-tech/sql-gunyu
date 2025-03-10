package mysql

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

func TestGroupbyHandler(t *testing.T) {
	suite.Run(t, new(ruleHanderGroupbyTest))
}

func TestOrderbyHandler(t *testing.T) {
	suite.Run(t, new(ruleHandlerOrderbyTest))
}

type ruleHanderGroupbyTest struct {
	auditRuleBaseTest
}

type ruleHandlerOrderbyTest struct {
	auditRuleBaseTest
}

func (r *ruleHanderGroupbyTest) TestGroupbyNoUse() {
	rule := getAuditRuleById(SQLRuleGroupbyNoUseID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM t1`, expected: nil},
		{sql: `SELECT * FROM t1 GROUP BY t1.id, t1.age`, expected: []AuditRuleLevel{rule.Level}},
	}
	r.RunTestCases([]string{SQLRuleGroupbyCheckID, SQLRuleGroupbyNoUseID}, testCases)
}

func (r *ruleHanderGroupbyTest) TestGroupbyDiffTableCount() {
	rule := getAuditRuleById(SQLRuleGroupbyDiffTableID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM t1 GROUP BY t1.id, t1.age`, expected: nil},
		{sql: `SELECT * FROM t1 as t1 join t2 as t2 GROUP BY t1.id, t2.id`, expected: []AuditRuleLevel{rule.Level}},
	}
	r.RunTestCases([]string{SQLRuleGroupbyCheckID, SQLRuleGroupbyDiffTableID}, testCases)
}

func (r *ruleHanderGroupbyTest) TestGroupbyTooManyItem() {
	rule := getAuditRuleById(SQLRuleGroupbyTooManyItemID)
	rule.SetParam(SQLRuleGroupbyTooManyItemParamMaxColumn, 2)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM t1 GROUP BY t1.id, t1.age`, expected: nil},
		{sql: `SELECT * FROM t1 GROUP BY t1.id, t1.age, t1.name`, expected: []AuditRuleLevel{rule.Level}},
	}
	r.RunTestCases([]string{SQLRuleGroupbyCheckID, SQLRuleGroupbyTooManyItemID}, testCases)
}

func (r *ruleHanderGroupbyTest) TestGroupbyOpOnItem() {
	rule := getAuditRuleById(SQLRuleGroupbyOpOnItemID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM t1 GROUP BY t1.id, t1.age`, expected: nil},
		{sql: `SELECT * FROM t1 GROUP BY t1.id + 1, t1.age`, expected: []AuditRuleLevel{rule.Level}},
	}
	r.RunTestCases([]string{SQLRuleGroupbyCheckID, SQLRuleGroupbyOpOnItemID}, testCases)
}

func (r *ruleHandlerOrderbyTest) TestOrderbyNotColumn() {
	rule := getAuditRuleById(SQLRuleOrderbyNotColumnID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM t1 ORDER BY t1.id`, expected: nil},
		{sql: `SELECT * FROM t1 ORDER BY (select 1)`, expected: []AuditRuleLevel{rule.Level}},
	}
	r.RunTestCases([]string{SQLRuleOrderbyCheckID, SQLRuleOrderbyNotColumnID}, testCases)
}

func (r *ruleHandlerOrderbyTest) TestOrderbyTooManyItem() {
	rule := getAuditRuleById(SQLRuleOrderbyTooManyItemID)
	rule.SetParam(SQLRuleOrderbyTooManyItemParamMaxColumn, 2)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM t1 ORDER BY t1.id, t1.age`, expected: nil},
		{sql: `SELECT * FROM t1 ORDER BY t1.id, t1.age, t1.name`, expected: []AuditRuleLevel{rule.Level}},
	}
	r.RunTestCases([]string{SQLRuleOrderbyCheckID, SQLRuleOrderbyTooManyItemID}, testCases)
}

func (r *ruleHandlerOrderbyTest) TestOrderbyOpOnItem() {
	rule := getAuditRuleById(SQLRuleOrderbyOpOnItemID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM t1 ORDER BY t1.id`, expected: nil},
		{sql: `SELECT * FROM t1 ORDER BY t1.id + 1`, expected: []AuditRuleLevel{rule.Level}},
	}
	r.RunTestCases([]string{SQLRuleOrderbyCheckID, SQLRuleOrderbyOpOnItemID}, testCases)
}

func (r *ruleHandlerOrderbyTest) TestOrderbyCheckColumnLength() {
	rule := getAuditRuleById(SQLRuleOrderbyCheckColumnLengthID)
	rule.SetParam(SQLRuleOrderbyCheckColumnLengthParamMaxColumn, 2000)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM t1 ORDER BY t1.phone_number`, expected: nil},
		{sql: `SELECT * FROM t1 ORDER BY t1.column_length_test`, expected: []AuditRuleLevel{rule.Level}},
	}

	r.RunTestCases([]string{SQLRuleOrderbyCheckID, SQLRuleOrderbyCheckColumnLengthID}, testCases)

	rule.SetParam(SQLRuleOrderbyCheckColumnLengthParamMaxColumn, 2001)

	testCases = []ruleTestCase{
		{sql: `SELECT * FROM t1 ORDER BY t1.phone_number`, expected: nil},
		{sql: `SELECT * FROM t1 ORDER BY t1.column_length_test`, expected: nil},
	}

	r.RunTestCases([]string{SQLRuleOrderbyCheckID, SQLRuleOrderbyCheckColumnLengthID}, testCases)
}
