package mysql

import (
	"context"
	"strings"
	"time"

	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/stretchr/testify/suite"
)

type auditRuleBaseTest struct {
	suite.Suite
	schemas map[string]*schemaDefInfo
	ctx     *sqlContext
}

func (r *auditRuleBaseTest) parseSQL(sql string) ast.StmtNode {
	node, err := parseOneSQL(sql)
	r.Require().NoError(err)
	r.Require().NotNil(node)
	return node
}

func (r *auditRuleBaseTest) newCtx(ids []string) *RuleHandlerCtx {
	ctx := &RuleHandlerCtx{
		ctx: &sqlContext{
			charset:     "utf8mb4",
			collation:   "utf8mb4_general_ci",
			Context:     context.Background(),
			schemaCache: r.schemas,
			sysVarCache: map[string]string{
				sysVarLowerCaseTableNames: "0",
			},
		},
		rules: map[string]*AuditRuleItem{},
	}

	for _, id := range ids {
		rule := getAuditRuleByID(id)
		rule.RequiredDB = false
		ctx.AddRule(rule)
	}

	ctx.setRule(getAuditRuleByID(ids[0]))

	return ctx
}

func (r *auditRuleBaseTest) checkNode(ctx *RuleHandlerCtx, node ast.StmtNode) (skip bool) {
	useStmt, ok := node.(*ast.UseStmt)
	if ok {
		ctx.ctx.Schema = useStmt.DBName
		return true
	}
	return false
}

func (r *auditRuleBaseTest) SetupTest() {
	sqls := []string{
		`
	CREATE TABLE test1.users (
		id INT AUTO_INCREMENT PRIMARY KEY,
		username VARCHAR(50) NOT NULL,
		password VARCHAR(255) NOT NULL,
		email VARCHAR(100) UNIQUE,
		phone_number VARCHAR(20),
		age TINYINT,
		no_index_col VARCHAR(50),
		no_index_col2 VARCHAR(50),
		no_index_col3 VARCHAR(50),
		no_index_col_a int DEFAULT NULL,
		no_index_col_b int DEFAULT NULL,
		no_index_col_c int DEFAULT NULL,
		no_index_col_d int DEFAULT NULL,
		no_index_col_e int DEFAULT NULL,
		firstname VARCHAR(50),
		created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
		INDEX idx_phone_number (phone_number),
		INDEX idx_age (age),
		INDEX idx_email (email),
		INDEX idx_firstname_age (firstname, age)
	);
	`,

		`
	CREATE TABLE test1.t1 (
		id INT AUTO_INCREMENT PRIMARY KEY,
		username VARCHAR(50) NOT NULL,
		password VARCHAR(255) NOT NULL,
		email VARCHAR(100) UNIQUE,
		phone_number VARCHAR(20),
		age TINYINT,
		firstname VARCHAR(50),
		id_null INT NULL,
		id_no_idx INT,
		column_length_test VARCHAR(2001),
		created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
		INDEX idx_phone_number (phone_number),
		INDEX idx_age (age),
		INDEX idx_email (email),
		INDEX idx_firstname_age (firstname, age)
	);
	`,

		`
	CREATE TABLE test1.t2 (
		id INT AUTO_INCREMENT PRIMARY KEY,
		message VARCHAR(255) NOT NULL,
		class VARCHAR(255) NOT NULL,
		created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		INDEX idx_class (class)
	);`,

		`CREATE TABLE test1.employees (
		id int(11) NOT NULL AUTO_INCREMENT,
		first_name varchar(50) NOT NULL,
		last_name varchar(50) NOT NULL,
		department varchar(50) DEFAULT NULL,
		no_index_col varchar(50) DEFAULT NULL,
		no_index_col2 varchar(50) DEFAULT NULL,
		PRIMARY KEY (id),
		KEY idx_full_name (first_name,last_name)
		) ENGINE=InnoDB AUTO_INCREMENT=101 DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci
	`,

		`
	CREATE TABLE test1.charset1 (
		id INT PRIMARY KEY AUTO_INCREMENT,
		name VARCHAR(50)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
	 `,
		`
	CREATE TABLE test1.charset2 (
		id INT PRIMARY KEY AUTO_INCREMENT,
		name VARCHAR(50)
	) ENGINE=InnoDB DEFAULT CHARSET=latin1;
	`,
		`
	CREATE TABLE test1.charset3 (
		id INT PRIMARY KEY AUTO_INCREMENT,
		name VARCHAR(50),
		name2 VARCHAR(50) CHARACTER SET latin1
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
	`,
	}

	r.schemas = map[string]*schemaDefInfo{}
	for _, sql := range sqls {
		node := r.parseSQL(sql)
		ti := astCreateTableStmtToTableInfo(r.ctx, "test1", node.(*ast.CreateTableStmt))
		r.Require().NotNil(ti)

		schema, ok := r.schemas[ti.Table.Schema.String()]
		if !ok {
			schema = &schemaDefInfo{
				Tables: make(map[string]*tableDefInfo),
			}
			r.schemas[ti.Table.Schema.String()] = schema
		}

		schema.Tables[ti.Table.Name.String()] = &tableDefInfo{
			Table:      ti,
			TableNameO: ti.Table.Name.String(),
			TableNameL: strings.ToLower(ti.Table.Name.String()),
			CachedTime: time.Now().Add(1 * time.Hour),
		}
	}

}

type ruleTestCase struct {
	sql       string
	expected  []AuditRuleLevel
	expParams []map[string]interface{}
}

func (r *auditRuleBaseTest) RunTestCases(ruleIDs []string, testCases []ruleTestCase) {
	schema := "test1"
	for _, checkCase := range testCases {
		ctx := r.newCtx(ruleIDs)
		ctx.node = r.parseSQL(checkCase.sql)
		if r.checkNode(ctx, ctx.node) {
			schema = ctx.ctx.Schema
			continue
		}
		ctx.ctx.Schema = schema
		ctx.GetCurrentRule().RunHandler(ctx)
		r.Require().Equal(len(checkCase.expected), len(ctx.res.Result), checkCase.sql)
		for i, result := range ctx.res.Result {
			r.Equal(checkCase.expected[i], result.Level)
			if len(checkCase.expParams) > 0 {
				for k, v := range checkCase.expParams[i] {
					r.Equal(v, result.Params[k])
				}
			}
		}

		ctx.res.Result = nil
	}
}
