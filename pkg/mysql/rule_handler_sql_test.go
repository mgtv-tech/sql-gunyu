package mysql

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

func TestSQLHandler(t *testing.T) {
	suite.Run(t, new(ruleHanderSQLTest))
}

type ruleHanderSQLTest struct {
	auditRuleBaseTest
}

func (r *ruleHanderSQLTest) TestLimit() {
	level := getAuditRuleByID(SQLLimitExceedMaxLimitID).Level
	getAuditRuleByID(SQLLimitExceedMaxLimitID).SetParam(SQLLimitExceedMaxLimitParamMaxLimit, 10000)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM users WHERE id = 18`, expected: nil},
		{sql: `SELECT * FROM users WHERE id = 18 LIMIT 10000`, expected: nil},
		{sql: `SELECT * FROM users WHERE id = 18 LIMIT 10001`, expected: []AuditRuleLevel{level}},
		{sql: `UPDATE users SET name = 'test' WHERE id = 18 LIMIT 1000000`, expected: []AuditRuleLevel{level}},
		{sql: `DELETE FROM users LIMIT 10001`, expected: []AuditRuleLevel{level}},
		{sql: `SELECT * FROM users WHERE id IN (SELECT id FROM users WHERE age > 10 LIMIT 1000000) LIMIT 1000000`, expected: []AuditRuleLevel{level, level}},
	}

	r.RunTestCases([]string{SQLCheckLimitID, SQLLimitExceedMaxLimitID}, testCases)
}

func (r *ruleHanderSQLTest) TestOffset() {

	noUseOffsetRule := getAuditRuleByID(SQLLimitNoUseOffsetID)
	maxOffsetValue := getAuditRuleByID(SQLLimitOffsetExceedMaxOffsetID)
	maxOffsetValue.SetParam(SQLLimitOffsetExceedMaxOffsetParamMaxOffsetWarn, 1000)
	maxOffsetValue.SetParam(SQLLimitOffsetExceedMaxOffsetParamMaxOffsetError, 10000)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM users WHERE id = 18 LIMIT 10000`, expected: nil},
		{sql: `SELECT * FROM users WHERE id = 18 LIMIT 10001 OFFSET 1000`, expected: []AuditRuleLevel{noUseOffsetRule.Level}},
		{sql: `SELECT * FROM users WHERE id = 18 LIMIT 1000000 OFFSET 1001`, expected: []AuditRuleLevel{noUseOffsetRule.Level, AuditRuleLevelWarn}},
		{sql: `SELECT * FROM users LIMIT 10001 OFFSET 10001`, expected: []AuditRuleLevel{noUseOffsetRule.Level, AuditRuleLevelError}},
		{sql: `SELECT * FROM users WHERE id IN (SELECT id FROM users WHERE age > 10 LIMIT 100 OFFSET 10001) LIMIT 100`, expected: []AuditRuleLevel{noUseOffsetRule.Level, AuditRuleLevelError}},
	}

	r.RunTestCases([]string{SQLLimitOffsetID, SQLLimitNoUseOffsetID, SQLLimitOffsetExceedMaxOffsetID}, testCases)
}

func (r *ruleHanderSQLTest) TestForbidFunc() {
	rule := getAuditRuleByID(SQLRuleForbidFuncID)
	rule.SetParam("sysdate", nil)
	rule.SetParam("now", nil)
	rule.SetParam("date()", nil)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM users WHERE id = 18`, expected: nil},
		{sql: `SELECT * FROM users WHERE id = 18 AND date() = '2025-01-01'`, expected: nil},
		{sql: `SELECT * FROM users WHERE id = 18 AND now() = '2025-01-01'`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE id = 18 AND sysdate() = '2025-01-01'`, expected: []AuditRuleLevel{rule.Level}},
	}

	r.RunTestCases([]string{SQLRuleForbidFuncID}, testCases)
}

func (r *ruleHanderSQLTest) TestValueExprStringSpace() {
	rule := getAuditRuleByID(SQLRuleValueExprStringSpaceID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM users WHERE username = 'test'`, expected: nil},
		{sql: `SELECT * FROM users WHERE username = ' test'`, expected: []AuditRuleLevel{rule.Level}, expParams: []map[string]interface{}{{"Value": " test"}}},
		{sql: `SELECT * FROM users WHERE username = 'test '`, expected: []AuditRuleLevel{rule.Level}, expParams: []map[string]interface{}{{"Value": "test "}}},
	}

	r.RunTestCases([]string{SQLRuleValueExprID, SQLRuleValueExprStringSpaceID}, testCases)
}
