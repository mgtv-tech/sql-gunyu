package mysql

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

func TestIndex(t *testing.T) {
	suite.Run(t, new(testIndexTestCase))
}

type testIndexTestCase struct {
	auditRuleBaseTest
}

func (r *testIndexTestCase) setColSelectivity(schema string, table string, col string, selectivity float32) {
	schemaDef := r.schemas[schema].Tables[table]
	schemaDef.Table.Columns[col].Selectivity = selectivity
	schemaDef.Table.Columns[col].SelectivityTime = time.Now()
}

func (r *testIndexTestCase) setIndexSelectivity(schema string, table string, col string, selectivity float32) {
	schemaDef := r.schemas[schema].Tables[table]
	index := schemaDef.Table.GetIndexCol(col)
	if index.Stats == nil {
		index.Stats = &tableIndexStats{}
	}
	index.Stats.Selectivity = selectivity
	index.Stats.UpdatedTime = time.Now()
}

func (r *testIndexTestCase) TestTableConditions() {

	schemaName := "test1"
	tableName := "users"
	mg := NewMysqlGroup(DefaultMysqlGroupConfig())
	ctx := mg.newSQLContext(&Context{
		Context: context.TODO(),
		Schema:  schemaName,
	})

	r.setColSelectivity(schemaName, tableName, "no_index_col_a", 0.5)
	r.setColSelectivity(schemaName, tableName, "no_index_col_b", 0.4)
	r.setColSelectivity(schemaName, tableName, "no_index_col_c", 0.3)
	r.setColSelectivity(schemaName, tableName, "no_index_col_d", 0.2)
	r.setIndexSelectivity(schemaName, tableName, "id", 0.9)
	r.setIndexSelectivity(schemaName, tableName, "age", 0.7)

	ctx.schemaCache = r.schemas
	ctx.sysVarCache["lower_case_table_names"] = "1"

	type testCase struct {
		sql       string
		indexSql  []string
		tableName string
	}

	testData := []testCase{
		{
			sql:      `select * from users where id > 1000 and (age = 12 or age > 100)`,
			indexSql: []string{},
		},
		{
			sql: `select * from users where (id > 1000 and (age = 12 or age > 100))  or no_index_col_b=2`,
			indexSql: []string{
				"CREATE INDEX idx_users_no_index_col_b ON users (no_index_col_b)",
			},
		},
		{
			sql: `select ee.id from (
					select * from users where (id > 1000 and (age = 12 or age > 100))  or no_index_col_b=2
					) ee where ee.no_index_col_a < 10000`,
			indexSql: []string{
				"CREATE INDEX idx_users_no_index_col_a ON users (no_index_col_a)",
				"CREATE INDEX idx_users_no_index_col_a,no_index_col_b ON users (no_index_col_a,no_index_col_b)",
			},
		},
		{
			sql: `select id from users u where id in
			(select id from employees e where e.id < 100 and e.id in
								(select id from users where no_index_col_b < 100))`,
			indexSql: []string{
				"CREATE INDEX idx_users_no_index_col_b ON users (no_index_col_b)",
			},
		},
		{
			sql: `select u.*, e.* from users u join employees e on u.id=e.id where
						(u.age < 100 or u.no_index_col_b > 100 ) and u.no_index_col_a > 1`,
			indexSql: []string{
				"CREATE INDEX idx_users_no_index_col_a ON users (no_index_col_a)",
				"CREATE INDEX idx_users_no_index_col_a,no_index_col_b ON users (no_index_col_a,no_index_col_b)",
			},
			tableName: "u",
		},
		{
			sql: `select u.*, e.* from users u join employees e using (id) where 
						(u.age < 100 or u.no_index_col_b > 100 ) and u.no_index_col_a > 1`,
			indexSql: []string{
				"CREATE INDEX idx_users_no_index_col_a ON users (no_index_col_a)",
				"CREATE INDEX idx_users_no_index_col_a,no_index_col_b ON users (no_index_col_a,no_index_col_b)",
			},
			tableName: "u",
		},
		{
			sql: `select * from users where no_index_col_b = 100 or (no_index_col_c=100 and no_index_col_a < 80);`,
			indexSql: []string{
				"CREATE INDEX idx_users_no_index_col_b ON users (no_index_col_b)",
				"CREATE INDEX idx_users_no_index_col_a ON users (no_index_col_a)",
				"CREATE INDEX idx_users_no_index_col_a,no_index_col_c ON users (no_index_col_a,no_index_col_c)",
			},
		},
		{
			sql: `select * from users where (id > 1 or no_index_col_c<100) and (no_index_col_b < 100 or no_index_col_a < 80);`,
			indexSql: []string{
				"CREATE INDEX idx_users_no_index_col_c ON users (no_index_col_c)",
			},
		},
		{
			sql: `select * from users where (id > 1 or no_index_col_c<100) and (no_index_col_b < 100);`,
			indexSql: []string{
				"CREATE INDEX idx_users_no_index_col_b ON users (no_index_col_b)",
				"CREATE INDEX idx_users_no_index_col_b,no_index_col_c ON users (no_index_col_b,no_index_col_c)",
			},
		},
	}

	for _, testcase := range testData {
		node, err := ctx.sqlParser.ParseOneStmt(testcase.sql, ctx.GetCharset(), ctx.GetCollation())
		r.Nil(err)
		ctx.astNode = node
		tbn := testcase.tableName
		if tbn == "" {
			tbn = tableName
		}
		suggest, err := mg.suggestIndexByTable(ctx, []string{tbn})
		r.Nil(err)

		newIndexSql := map[string]struct{}{}
		for _, sug := range suggest.Suggestion {
			for _, newIdx := range sug.New {
				for _, newSql := range newIdx.SQL {
					newIndexSql[newSql] = struct{}{}
				}
			}
		}

		r.Equal(len(testcase.indexSql), len(newIndexSql))
		for _, newSql := range testcase.indexSql {
			_, ok := newIndexSql[newSql]
			r.True(ok)
		}
	}

}

func (r *testIndexTestCase) Test2DMatrix() {

	type CaseData struct {
		Matrix [][]int
		Cols   []*sqlAbstractIndexColumn
		Expect [][]string
	}

	testCases := []CaseData{
		{
			Matrix: [][]int{
				{1, 1, 1, 1},
				{1, 1, 1, 0},
				{1, 1, 0, 0},
				{1, 1, 0, 1},
				{0, 0, 1, 0},
				{0, 0, 1, 1},
				{0, 0, 1, 1},
			},
			Cols: []*sqlAbstractIndexColumn{
				{Col: "a", selectivity: 0.5}, {Col: "b", selectivity: 0.6},
				{Col: "c", selectivity: 0.5}, {Col: "d", selectivity: 0.5}},
			Expect: [][]string{
				{"c"}, {"b", "a"},
			},
		},
		{
			Matrix: [][]int{
				{1, 1, 1, 1},
				{1, 1, 1, 0},
				{1, 1, 0, 0},
				{1, 1, 0, 1},
				{0, 0, 1, 1},
				{0, 0, 1, 0},
				{0, 0, 0, 1},
			},
			Cols: []*sqlAbstractIndexColumn{
				{Col: "a", selectivity: 0.5}, {Col: "b", selectivity: 0.6},
				{Col: "c", selectivity: 0.5}, {Col: "d", selectivity: 0.5}},
			Expect: [][]string{
				{"b", "a"}, {"c"}, {"d"},
			},
		},
	}

	for _, testCase := range testCases {
		matrix := testCase.Matrix
		for i := 0; ; i++ {
			if len(matrix) == 0 {
				break
			}
			m2, cols := cnfSuggestIndexGreedy(matrix, testCase.Cols)
			matrix = m2
			actCols := []string{}
			for _, col := range cols {
				actCols = append(actCols, col.Col)
			}
			r.Equal(testCase.Expect[i], actCols)
		}
	}
}
