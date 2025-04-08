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
	rule := getAuditRuleByID(SQLRuleGroupbyNoUseID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM t1`, expected: nil},
		{sql: `SELECT * FROM t1 GROUP BY t1.id, t1.age`, expected: []AuditRuleLevel{rule.Level}},
	}
	r.RunTestCases([]string{SQLRuleGroupbyCheckID, SQLRuleGroupbyNoUseID}, testCases)
}

func (r *ruleHanderGroupbyTest) TestGroupbyDiffTableCount() {
	rule := getAuditRuleByID(SQLRuleGroupbyDiffTableID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM t1 GROUP BY t1.id, t1.age`, expected: nil},
		{sql: `SELECT * FROM t1 as t1 join t2 as t2 GROUP BY t1.id, t2.id`, expected: []AuditRuleLevel{rule.Level}},
	}
	r.RunTestCases([]string{SQLRuleGroupbyCheckID, SQLRuleGroupbyDiffTableID}, testCases)
}

func (r *ruleHanderGroupbyTest) TestGroupbyTooManyItem() {
	rule := getAuditRuleByID(SQLRuleGroupbyTooManyItemID)
	rule.SetParam(SQLRuleGroupbyTooManyItemParamMaxColumn, 2)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM t1 GROUP BY t1.id, t1.age`, expected: nil},
		{sql: `SELECT * FROM t1 GROUP BY t1.id, t1.age, t1.name`, expected: []AuditRuleLevel{rule.Level}},
	}
	r.RunTestCases([]string{SQLRuleGroupbyCheckID, SQLRuleGroupbyTooManyItemID}, testCases)
}

func (r *ruleHanderGroupbyTest) TestGroupbyOpOnItem() {
	rule := getAuditRuleByID(SQLRuleGroupbyOpOnItemID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM t1 GROUP BY t1.id, t1.age`, expected: nil},
		{sql: `SELECT * FROM t1 GROUP BY t1.id + 1, t1.age`, expected: []AuditRuleLevel{rule.Level}},
	}
	r.RunTestCases([]string{SQLRuleGroupbyCheckID, SQLRuleGroupbyOpOnItemID}, testCases)
}

func (r *ruleHandlerOrderbyTest) TestOrderbyNotColumn() {
	rule := getAuditRuleByID(SQLRuleOrderbyNotColumnID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM t1 ORDER BY t1.id`, expected: nil},
		{sql: `SELECT * FROM t1 ORDER BY (select 1)`, expected: []AuditRuleLevel{rule.Level}},
	}
	r.RunTestCases([]string{SQLRuleOrderbyCheckID, SQLRuleOrderbyNotColumnID}, testCases)
}

func (r *ruleHandlerOrderbyTest) TestOrderbyTooManyItem() {
	rule := getAuditRuleByID(SQLRuleOrderbyTooManyItemID)
	rule.SetParam(SQLRuleOrderbyTooManyItemParamMaxColumn, 2)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM t1 ORDER BY t1.id, t1.age`, expected: nil},
		{sql: `SELECT * FROM t1 ORDER BY t1.id, t1.age, t1.name`, expected: []AuditRuleLevel{rule.Level}},
	}
	r.RunTestCases([]string{SQLRuleOrderbyCheckID, SQLRuleOrderbyTooManyItemID}, testCases)
}

func (r *ruleHandlerOrderbyTest) TestOrderbyOpOnItem() {
	rule := getAuditRuleByID(SQLRuleOrderbyOpOnItemID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM t1 ORDER BY t1.id`, expected: nil},
		{sql: `SELECT * FROM t1 ORDER BY t1.id + 1`, expected: []AuditRuleLevel{rule.Level}},
	}
	r.RunTestCases([]string{SQLRuleOrderbyCheckID, SQLRuleOrderbyOpOnItemID}, testCases)
}

func (r *ruleHandlerOrderbyTest) TestOrderbyCheckColumnLength() {
	rule := getAuditRuleByID(SQLRuleOrderbyCheckColumnLengthID)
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
