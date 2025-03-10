package mysql

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

func TestJoinHandler(t *testing.T) {
	suite.Run(t, new(ruleHanderJoinTest))
}

type ruleHanderJoinTest struct {
	auditRuleBaseTest
}

func (r *ruleHanderJoinTest) TestJoinTableCount() {
	level := getAuditRuleById(SQLRuleJoinMaxTableID).Level

	getAuditRuleById(SQLRuleJoinMaxTableID).SetParam(sqlRuleJoinMaxTableCountParam, 2)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM users WHERE id = 18`, expected: nil},
		{sql: `SELECT * FROM users JOIN t1 ON users.id = t1.id`, expected: nil},
		{sql: `SELECT * FROM users JOIN t1 ON users.id = t1.id JOIN t2 ON users.id = t2.id`,
			expected: []AuditRuleLevel{level}, expParams: []map[string]interface{}{{"JoinTableCount": 3}}},

		{sql: `select * from (select t1.id, t2.age from (select * from t1) as t1 join 
			(select * from t2) as t2 on t1.id = t2.id) as tt 
			join users on tt.id=users.id`, expected: []AuditRuleLevel{level},
			expParams: []map[string]interface{}{{"JoinTableCount": 3}}},

		{sql: `
			select * from 
			(
				select t12.id as id, t2.age as age From 
				(
					select t1.id from
					(select id from t1) as t1 
						join 
					(select age from t2) as t2 
						on t1.id = t2.id
				) as t12 
				 JOIN
				 t2 on t12.id=t2.id
			) as tt 
			join users 
			on tt.id=users.id`,
			expected:  []AuditRuleLevel{level},
			expParams: []map[string]interface{}{{"JoinTableCount": 4}}},

		{sql: `
			select * from
			(
				select t12.id as id, t2.age as age From
				(
					select id from t1
						union
					select age from t2
				) as t12
				 JOIN
				 t2 on t12.id=t2.id
			) as tt
			join users
			on tt.id=users.id`,
			expected: nil},

		{sql: `UPDATE employees
			JOIN departments ON employees.department_id = departments.department_id
			SET employees.department_name = departments.department_name;`,
			expected: nil},

		{sql: `
			DELETE orders, customers
			FROM orders
			JOIN customers ON orders.customer_id = customers.customer_id
			WHERE customers.customer_name = '特定客户名称';`,
			expected: nil},

		{sql: `INSERT INTO customer_orders_summary (customer_id, customer_name, product_name)
			SELECT c.customer_id, c.customer_name, p.product_name
			FROM customers c
			JOIN orders o ON c.customer_id = o.customer_id
			JOIN products p ON o.product_id = p.product_id;`,
			expected: []AuditRuleLevel{level}, expParams: []map[string]interface{}{{"JoinTableCount": 3}}},
	}

	r.RunTestCases([]string{SQLRuleJoinMaxTableID}, testCases)

}

func (r *ruleHanderJoinTest) TestJoinWhereColNoAlias() {
	rule := getAuditRuleById(SQLRuleJoinWhereColNoAliasID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM users WHERE id = 18`, expected: nil},
		{sql: `SELECT u.id, t.age FROM users as u join t1 as t ON u.id=t.id`, expected: nil},

		{sql: `SELECT u.id, t.age FROM users as u join t1 as t ON id=id WHERE u.id = 18 AND u.id = 19`, expected: []AuditRuleLevel{rule.Level, rule.Level}},
	}
	r.RunTestCases([]string{SQLRuleJoinTableAliasID, SQLRuleJoinWhereColNoAliasID}, testCases)
}

func (r *ruleHanderJoinTest) TestJoinField() {
	fieldNoAliasRule := getAuditRuleById(SQLRuleJoinFieldNoAliasID)
	fieldHasWildcardRule := getAuditRuleById(SQLRuleJoinFieldHasWildcardID)

	testCases := []ruleTestCase{
		{sql: `SELECT u.id, t.age FROM users as u join t1 as t ON u.id=t.id WHERE u.id = 18 AND u.id = 19`, expected: nil},
		{sql: `SELECT id, t.age FROM users as u join t1 as t ON u.id=t.id WHERE u.id = 18 AND u.id = 19`, expected: []AuditRuleLevel{fieldNoAliasRule.Level}},
		{sql: `SELECT u.*, t.age FROM users as u join t1 as t ON u.id=t.id WHERE u.id = 18 AND u.id = 19`, expected: []AuditRuleLevel{fieldHasWildcardRule.Level}},
	}
	r.RunTestCases([]string{SQLRuleJoinTableAliasID, SQLRuleJoinFieldNoAliasID, SQLRuleJoinFieldHasWildcardID}, testCases)
}

func (r *ruleHanderJoinTest) TestJoinNoJoinCondition() {
	rule := getAuditRuleById(SQLRuleJoinNoJoinConditionID)

	testCases := []ruleTestCase{
		{sql: `SELECT u.id, t.age FROM users as u join t1 as t ON u.id=t.id WHERE u.id = 18 AND u.id = 19`, expected: nil},
		{sql: `SELECT u.id, t.age FROM users as u join t1 as t WHERE u.id = 18 AND u.id = 19`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT u.id, t.age FROM users as u join t1 as t`, expected: []AuditRuleLevel{rule.Level}},
	}

	r.RunTestCases([]string{SQLRuleJoinTableAliasID, SQLRuleJoinNoJoinConditionID}, testCases)
}

func (r *ruleHanderJoinTest) TestJoinOnNotIndexOpCol() {
	rule := getAuditRuleById(SQLRuleJoinOnNotIndexID)
	opColRule := getAuditRuleById(SQLRuleJoinOnNotIndexOpColID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM users as u join t1 as t ON u.id = t.id`, expected: nil},
		{sql: `SELECT * FROM users as u join t1 as t ON u.id = t.id_no_idx`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users as u join t1 as t ON ABS(u.id) = t.id AND u.id = 18`, expected: []AuditRuleLevel{opColRule.Level}},
		{sql: `SELECT * FROM users as u join t1 as t1 join t2 as t2 ON u.id = t.id AND u.id = ABS(t2.id)`, expected: []AuditRuleLevel{opColRule.Level}},

		{sql: `
		select * from
		(
			select t1.id_no_idx, t2.id from t1
				join
			t2 on t1.id_no_idx=t2.id
		) as tt
		join users
		on tt.id_no_idx=users.id`,
			expected: []AuditRuleLevel{rule.Level}},

		// @TODO should report error
		{sql: `
		select * from
		(
			select t12.id_no_idx as id, t2.age as age From
			(
				select id_no_idx from t1
					union
				select age from t2
			) as t12
			 JOIN
			 t2 on t12.id_no_idx=t2.id
		) as tt
		join users
		on tt.id_no_idx=users.id`,
			expected: nil},
	}

	r.RunTestCases([]string{SQLRuleJoinCheckOnID, SQLRuleJoinOnNotIndexID, SQLRuleJoinOnNotIndexOpColID}, testCases)
}

func (r *ruleHanderJoinTest) TestJoinOnColType() {
	rule := getAuditRuleById(SQLRuleJoinOnColTypeID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM users as u join t1 as t`, expected: nil},
		{sql: `SELECT * FROM users as u join t1 as t ON u.id = t.id`, expected: nil},
		{sql: `SELECT * FROM users as u join t1 as t ON u.id = t.age`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM users as u join t1 as t ON u.id = t.id and u.age=t.firstname`, expected: []AuditRuleLevel{rule.Level}},

		{sql: `
		select * from
		(
			select t12.firstname as id, t2.age as age From
			(
				select firstname from t1
					union
				select age from t2
			) as t12
			 JOIN
			 t2 on t12.firstname=t2.id
		) as tt
		join users
		on tt.firstname=users.id`,
			expected: nil},
	}

	r.RunTestCases([]string{SQLRuleJoinCheckOnID, SQLRuleJoinOnColTypeID}, testCases)
}

func (r *ruleHanderJoinTest) TestCharset() {
	rule := getAuditRuleById(SQLRuleJoinOnColCharsetID)

	testCases := []ruleTestCase{
		{sql: `SELECT * FROM charset1 as t1 JOIN charset3 as t3 ON t1.name = t3.name`, expected: nil},
		{sql: `SELECT * FROM charset1 as t1 JOIN charset3 as t3 ON t1.name = t3.name2`, expected: []AuditRuleLevel{rule.Level}},
		{sql: `SELECT * FROM charset1 as t1 JOIN charset2 as t2 ON t1.name = t2.name`, expected: []AuditRuleLevel{rule.Level}},
	}
	r.RunTestCases([]string{SQLRuleJoinCheckOnID, SQLRuleJoinOnColCharsetID}, testCases)
}
