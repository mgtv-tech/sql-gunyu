package mysql

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

func TestSQLWhereHandler(t *testing.T) {
	suite.Run(t, new(ruleHandlerWhereTest))
}

type ruleHandlerWhereTest struct {
	auditRuleBaseTest
}

func (r *ruleHandlerWhereTest) TestSQLWhereLikeFuzzyMatchHandler() {
	rule := getAuditRuleByID(SQLRuleWhereLikeFuzzyMatchID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM users WHERE username LIKE '%admin'`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE username LIKE '_admin'`, expected: []AuditRuleLevel{rule.Level}},
		// @TODO 这种是合理的，
		{sql: `SELECT * FROM users WHERE username LIKE '%admin' and email = 'admin@example.com'`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE username LIKE 'admin%'`, expected: nil},
		{sql: `SELECT * FROM users WHERE username LIKE 'admin%'`, expected: nil},
		{sql: `SELECT sub.id, sub.username FROM (SELECT id, username FROM users WHERE age > 18 AND username LIKE '%test') AS sub;`, expected: []AuditRuleLevel{rule.Level}},

		// SELECT (subquery) FROM users; subquery 中包含 like 条件
		{sql: `SELECT (SELECT id, username FROM users WHERE username LIKE '%test') FROM users;`, expected: []AuditRuleLevel{rule.Level}},
	}

	r.RunTestCases([]string{SQLRuleWhereLikeID, SQLRuleWhereLikeFuzzyMatchID}, testCases)
}

func (r *ruleHandlerWhereTest) TestSQLWhereLikeNoWildcardHandler() {
	rule := getAuditRuleByID(SQLRuleWhereLikeNoWildcardID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM users WHERE username LIKE '%admin'`, expected: nil},
		{sql: `SELECT * FROM users WHERE username LIKE '_admin'`, expected: nil},
		{sql: `SELECT * FROM users WHERE username LIKE 'admin'`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE username LIKE 'admin' AND id 
		in (select id from users WHERE username LIKE 'admin')`, expected: []AuditRuleLevel{rule.Level, rule.Level}},
	}

	r.RunTestCases([]string{SQLRuleWhereLikeID, SQLRuleWhereLikeNoWildcardID}, testCases)
}

func (r *ruleHandlerWhereTest) TestSQLNoWhereHandler() {
	rule := getAuditRuleByID(SQLRuleNoWhereID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM users WHERE age > 10`, expected: nil},
		{sql: `SELECT * FROM users`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE id in (select id from users) `, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE id in (select id from users WHERE age > 10) and age > 10`, expected: nil},
		{sql: `SELECT * FROM (select id from users) `, expected: []AuditRuleLevel{rule.Level}},
	}

	r.RunTestCases([]string{SQLRuleNoWhereID}, testCases)
}

func (r *ruleHandlerWhereTest) TestOpIndex() {
	//rule := getAuditRuleByID(SQLRuleWhereIndexInvalidID)
	indexOpRule := getAuditRuleByID(SQLRuleWhereIndexInvalidOpID)
	opNotRule := getAuditRuleByID(SQLRuleWhereIndexInvalidOpNotID)

	testCases := []ruleTestCase{
		{sql: "use test1", expected: nil},
		{sql: `SELECT * FROM users WHERE id in (SELECT id FROM users WHERE UPPER(email) = 'XXX')`, expected: []AuditRuleLevel{indexOpRule.Level}},

		{sql: `SELECT * FROM users WHERE email = 'XXX'`, expected: nil},
		{sql: `SELECT * FROM users WHERE UPPER(email) = 'XXX'`, expected: []AuditRuleLevel{indexOpRule.Level}},
		{sql: `SELECT * FROM users as u WHERE UPPER(u.email) = 'XXX'`, expected: []AuditRuleLevel{indexOpRule.Level}},

		{sql: `SELECT * FROM users WHERE UPPER(no_index_col) = 'XXX'`, expected: nil},
		{sql: `SELECT * FROM users WHERE email <> 'XXX'`, expected: []AuditRuleLevel{indexOpRule.Level}},
		{sql: `SELECT * FROM users WHERE age -1 = 3`, expected: []AuditRuleLevel{indexOpRule.Level}},
		{sql: `SELECT * FROM users WHERE (-age) < -3`, expected: []AuditRuleLevel{indexOpRule.Level}},
		{sql: `SELECT * FROM users WHERE age < -3`, expected: nil},
		{sql: `SELECT * FROM t1 join t2 on t1.id = t2.id WHERE t1.email <> 'XXX'`, expected: []AuditRuleLevel{indexOpRule.Level}},
		{sql: `SELECT sub.id, sub.username FROM (SELECT id, username FROM users WHERE age <> 18) AS sub;`, expected: []AuditRuleLevel{indexOpRule.Level}},
		{sql: `SELECT (SELECT id, username FROM users WHERE age <> 18) FROM users;`, expected: []AuditRuleLevel{indexOpRule.Level}},

		// update
		{sql: `UPDATE users SET email = 'YYY' WHERE email = 'XXX';`, expected: nil},
		{sql: `UPDATE users SET email = 'YYY' WHERE UPPER(email) = 'XXX'`, expected: []AuditRuleLevel{indexOpRule.Level}},

		// delete
		{sql: `DELETE FROM users WHERE email = 'XXX'`, expected: nil},
		{sql: `DELETE FROM users WHERE UPPER(email) = 'XXX'`, expected: []AuditRuleLevel{indexOpRule.Level}},

		// union
		{sql: `SELECT * FROM users WHERE age < 3 UNION SELECT * FROM users WHERE age > 3;`, expected: nil},
		{sql: `SELECT * FROM users WHERE UPPER(email) = 'XXX' UNION SELECT * FROM users 
			WHERE UPPER(email) = 'XXX';`, expected: []AuditRuleLevel{indexOpRule.Level, indexOpRule.Level}},

		// // @TODO should be true
		{sql: `SELECT * FROM (SELECT * FROM users) as u WHERE UPPER(u.email) = 'XXX';`,
			expected: nil},
		{sql: `SELECT * FROM
			(select u.id as uid, u.email  as uemail, e.first_name
				from users as u join employees as e on u.id=e.id) as uu
			 		WHERE UPPER(uu.uemail) = 'XXX';`, expected: nil},

		// testing not operator
		{sql: `SELECT * FROM users WHERE id not in (select id from users where age > 10)`, expected: []AuditRuleLevel{opNotRule.Level}},
		{sql: `SELECT * FROM users WHERE id not in (1,2,3)`, expected: []AuditRuleLevel{opNotRule.Level}},
		{sql: `SELECT * FROM users WHERE username not like 'admin%'`, expected: []AuditRuleLevel{opNotRule.Level}},
		{sql: `SELECT * FROM users WHERE username not REGEXP 'admin*'`, expected: []AuditRuleLevel{opNotRule.Level}},
	}

	r.RunTestCases([]string{SQLRuleWhereIndexInvalidID, SQLRuleWhereIndexInvalidOpID, SQLRuleWhereIndexInvalidOpNotID}, testCases)
}

// 测试 sqlWhereCheckColumnHandler

func (r *ruleHandlerWhereTest) TestOpWhereColumn() {
	rule := getAuditRuleByID(SQLRuleWhereOpColumnID)

	testCases := []ruleTestCase{
		{sql: "use test1", expected: nil},
		{sql: `SELECT * FROM users WHERE no_index_col = 'XXX'`, expected: nil},
		{sql: `SELECT * FROM users WHERE UPPER(email) = 'XXX'`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE UPPER(no_index_col) = 'XXX'`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE no_index_col <> 'XXX'`, expected: []AuditRuleLevel{rule.Level}},

		{sql: `SELECT * FROM t1 join t2 on t1.id = t2.id WHERE t1.no_index_col <> 'XXX'`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT sub.id, sub.username FROM (SELECT id, username FROM users WHERE no_index_col <> 'xxx') AS sub;`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT (SELECT id, username FROM users WHERE no_index_col <> 'xxx') FROM users;`, expected: []AuditRuleLevel{rule.Level}},

		// update
		{sql: `UPDATE users SET email = 'YYY' WHERE no_index_col = 'XXX';`, expected: nil},
		{sql: `UPDATE users SET email = 'YYY' WHERE UPPER(no_index_col) = 'XXX'`, expected: []AuditRuleLevel{rule.Level}},

		// delete
		{sql: `DELETE FROM users WHERE no_index_col = 'XXX'`, expected: nil},
		{sql: `DELETE FROM users WHERE UPPER(no_index_col) = 'XXX'`, expected: []AuditRuleLevel{rule.Level}},

		// union
		{sql: `SELECT * FROM users WHERE age < 3 UNION SELECT * FROM users WHERE age > 3;`, expected: nil},
		{sql: `SELECT * FROM users WHERE UPPER(no_index_col) = 'XXX' UNION SELECT * FROM users WHERE UPPER(no_index_col) = 'XXX';`, expected: []AuditRuleLevel{rule.Level, rule.Level}},
	}

	r.RunTestCases([]string{SQLRuleWhereOpColumnID}, testCases)
}

func (r *ruleHandlerWhereTest) TestSQLWhereOrDiffTableHandler() {
	rule := getAuditRuleByID(SQLRuleWhereOrDiffTableID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM users WHERE age < 3 UNION SELECT * FROM users WHERE age > 3;`, expected: nil},
		{sql: `SELECT * FROM users JOIN t1 on users.id = t1.id;`, expected: nil},
		{sql: `SELECT * FROM users JOIN t1 on users.id = t1.id WHERE users.age < 4 AND t1.age > 4;`, expected: nil},
		{sql: `SELECT * FROM users JOIN t1 on users.id = t1.id WHERE users.age < 4 OR t1.age > 4;`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users JOIN t1 on users.id = t1.id WHERE users.age < 4 OR (users.id > 10 AND t1.age > 4);`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users JOIN t1 on users.id = t1.id WHERE users.age < 4 OR (users.id > 10 AND (users.age > 10 OR t1.age > 10));`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users JOIN t1 on users.id = t1.id WHERE users.id IN (select id from t1 WHERE t1.id > 100 OR t1.age < 100);`, expected: nil},
	}

	r.RunTestCases([]string{SQLRuleWhereOrDiffTableID}, testCases)
}

func (r *ruleHandlerWhereTest) TestSQLWhereCompareNullHandler() {
	rule := getAuditRuleByID(SQLRuleWhereCompareNullID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM users WHERE age = NULL;`,
			expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE age = NULL AND id = 1;`,
			expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE id = 1 OR age = NULL;`,
			expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE id = 1 OR (NULL = age AND id = 2);`,
			expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE id in (select id from users where age = NULL);`,
			expected: []AuditRuleLevel{rule.Level}},
	}

	r.RunTestCases([]string{SQLRuleWhereCompareNullID}, testCases)
}

func (r *ruleHandlerWhereTest) TestSQLWhereIndexColumn() {
	rule := getAuditRuleByID(SQLRuleWhereCheckHasIndexColumnID)

	testCases := []ruleTestCase{
		{sql: "use test1", expected: nil},
		{sql: `SELECT * FROM users WHERE no_index_col = 'xy' AND email = 'XXX'`, expected: nil},
		{sql: `SELECT * FROM users WHERE no_index_col = 'xy' AND (email = 'XXX' OR age > 0)`, expected: nil},
		{sql: `SELECT * FROM users WHERE (no_index_col3 = 'xy' AND age > 0) AND email = 'XXX'`, expected: nil},
		{sql: `SELECT u.id, u.email, e.first_name from users as u join employees as e on u.id = e.id WHERE u.no_index_col2 = 'xy' AND e.first_name = 'xxx'`, expected: nil},

		{sql: `SELECT * FROM users WHERE no_index_col2 = 'xy'`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE no_index_col2 = 'xy' OR email = 'XXX'`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE (no_index_col3 = 'xy' OR age > 0) OR email = 'XXX'`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE ((no_index_col3 = 'xy' AND (age < 100 OR no_index_col2 = 'xy')) OR age > 0) OR email = 'XXX'`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT u.id, u.email, e.first_name from users as u join employees as e on u.id = e.id WHERE u.no_index_col2 = 'xy' AND (e.first_name = 'xxx' OR e.age > 100)`, expected: []AuditRuleLevel{rule.Level}},
	}

	r.RunTestCases([]string{SQLRuleWhereCheckHasIndexColumnID}, testCases)
}

func (r *ruleHandlerWhereTest) TestSQLWhereCombineIndex() {
	rule := getAuditRuleByID(SQLRuleWhereCombineIndexID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM users WHERE firstname = 'xxx' AND (age = 10 OR age=12)`, expected: nil},
		{sql: `SELECT * FROM users WHERE firstname = 'xxx'`, expected: nil},
		{sql: `SELECT * FROM users WHERE firstname = 'xxx' AND age = 10`, expected: nil},
		{sql: `SELECT * FROM users WHERE (age = 10 AND firstname = 'xxx') OR (age = 10 AND firstname = 'yyy')`, expected: nil},

		{sql: `SELECT * FROM users WHERE firstname != 'xxx'`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE firstname not like 'xxx'`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE firstname like '%xxx'`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE age != 10 AND firstname != 'xxx'`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE age != 10 AND firstname in ('xxx')`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE age = 10`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE age = 10 AND firstname != 'xxx'`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE (age = 10 AND firstname != 'xxx') AND email = 'xxx'`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE (age = 10 AND firstname != 'xxx') OR (age = 10 AND firstname = 'yyy')`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users WHERE id in (SELECT id FROM users WHERE age = 10 AND firstname != 'xxx')`, expected: []AuditRuleLevel{rule.Level}},
	}
	r.RunTestCases([]string{SQLRuleWhereCombineIndexID, SQLRuleWhereCombineIndexLeftMostID, SQLRuleWhereCombineIndexLeftMostNotEqID}, testCases)
}
