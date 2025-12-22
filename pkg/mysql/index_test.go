package mysql

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
)

func TestIndex(t *testing.T) {
	suite.Run(t, new(testIndexTestCase))
}

type testIndexTestCase struct {
	auditRuleBaseTest
	//ctx        *sqlContext
	mg         *MysqlGroup
	schemaName string
	tableName  string
}

func (r *testIndexTestCase) TestIndexPushdown() {
	ctx, mg, tableName := r.ctx, r.mg, r.tableName

	type oneCase struct {
		sql      string
		indexSQL []string
	}

	testData := []oneCase{
		{
			// sql: `select u2.id, u2.age from
			// (
			// 	select u1.id, u1.age from users u1
			// ) u2 where u2.age > 100`,

			sql: `select * from (select u.id, u.age, o.id from users u join employees o 
					on u.id=o.id where u.age > 100) table1 where table1.age < 102`,
			indexSQL: []string{},
		},
	}

	for _, testcase := range testData {
		node, err := ctx.sqlParser.ParseOneStmt(testcase.sql, ctx.GetCharset(), ctx.GetCollation())
		r.Nil(err)
		ctx.astNode = node

		suggest, err := mg.suggestIndexByTable(ctx, []string{tableName})
		r.Nil(err)

		newIndexSQL := map[string]struct{}{}
		for _, sug := range suggest.Suggestion {
			for _, newIdx := range sug.Optimize {
				for _, newSQL := range newIdx.SQL {
					newIndexSQL[newSQL] = struct{}{}
				}
			}
		}

		r.Equal(len(testcase.indexSQL), len(newIndexSQL))
		for _, newSQL := range testcase.indexSQL {
			_, ok := newIndexSQL[newSQL]
			if !ok {
				r.False(ok)
			}
			r.True(ok)
		}
	}
}

func (r *testIndexTestCase) TestIndexSuggestionMissing() {
	ctx, mg, tableName := r.ctx, r.mg, r.tableName

	type oneCase struct {
		sql      string
		indexSQL []string
	}

	testData := []oneCase{
		{
			sql: `select ee.id from
			(
				select * from users
			) ee where ee.no_index_col_a < 10000`,
			indexSQL: []string{
				"CREATE INDEX idx_users_no_index_col_a ON users (no_index_col_a)",
			},
		},
		{
			sql: `select * from users order by no_index_col_a`,
			indexSQL: []string{
				"CREATE INDEX idx_users_no_index_col_a ON users (no_index_col_a)",
			},
		},
		{ // no_index_col_a has highest selectivity, but placed last since it's a sort key
			sql: `select * from users where
							 no_index_col_b=2 group by no_index_col_d order by no_index_col_a`,
			indexSQL: []string{
				"CREATE INDEX idx_users_no_index_col_b ON users (no_index_col_b)",
				"CREATE INDEX idx_users_no_index_col_b_no_index_col_d_no_index_col_a ON users (no_index_col_b,no_index_col_d,no_index_col_a)",
			},
		},
		{
			sql: `select ee.id from
					(
						select * from users where
							(id > 1000 and (age = 12 or age > 100))  or no_index_col_b=2
					) ee where ee.no_index_col_a < 10000`,
			indexSQL: []string{
				"CREATE INDEX idx_users_no_index_col_b ON users (no_index_col_b)",
				"CREATE INDEX idx_users_no_index_col_b_no_index_col_a ON users (no_index_col_b,no_index_col_a)",
			},
		},
		{
			sql: `select * from users where (id > 1 or no_index_col_c<100) and (no_index_col_b < 100 or no_index_col_a < 80);`,
			indexSQL: []string{
				"CREATE INDEX idx_users_no_index_col_c ON users (no_index_col_c)",
			},
		},
		{
			sql: `select * from users where (id > 1 or no_index_col_c<100) and (no_index_col_b < 100);`,
			indexSQL: []string{
				"CREATE INDEX idx_users_no_index_col_b ON users (no_index_col_b)",
				"CREATE INDEX idx_users_no_index_col_b_no_index_col_c ON users (no_index_col_b,no_index_col_c)",
			},
		},
		{
			sql:      `select * from users where id > 1000 and (age = 12 or age > 100)`,
			indexSQL: []string{},
		},
		{
			sql: `select * from users where (id > 1000 and (age = 12 or age > 100))  or no_index_col_b=2`,
			indexSQL: []string{
				"CREATE INDEX idx_users_no_index_col_b ON users (no_index_col_b)",
			},
		},

		{
			sql: `select id from users u where id in
			(select id from employees e where e.id < 100 and e.id in
								(select id from users where no_index_col_b < 100))`,
			indexSQL: []string{
				"CREATE INDEX idx_users_no_index_col_b ON users (no_index_col_b)",
			},
		},
		{
			sql: `select u.*, e.* from users u join employees e on u.id=e.id where
						(u.age < 100 or u.no_index_col_b > 100 ) and u.no_index_col_a > 1`,
			indexSQL: []string{
				"CREATE INDEX idx_users_no_index_col_a ON users (no_index_col_a)",
				"CREATE INDEX idx_users_no_index_col_a_no_index_col_b ON users (no_index_col_a,no_index_col_b)",
			},
		},
		{
			sql: `select u.*, e.* from users u join employees e using (id) where
						(u.age < 100 or u.no_index_col_b > 100 ) and u.no_index_col_a > 1`,
			indexSQL: []string{
				"CREATE INDEX idx_users_no_index_col_a ON users (no_index_col_a)",
				"CREATE INDEX idx_users_no_index_col_a_no_index_col_b ON users (no_index_col_a,no_index_col_b)",
			},
		},
		{
			sql: `select * from users where no_index_col_b = 100 or (no_index_col_c=100 and no_index_col_a < 80);`,
			indexSQL: []string{
				"CREATE INDEX idx_users_no_index_col_b ON users (no_index_col_b)",
				"CREATE INDEX idx_users_no_index_col_a ON users (no_index_col_a)",
				"CREATE INDEX idx_users_no_index_col_a_no_index_col_c ON users (no_index_col_a,no_index_col_c)",
			},
		},
	}

	for _, testcase := range testData {
		node, err := ctx.sqlParser.ParseOneStmt(testcase.sql, ctx.GetCharset(), ctx.GetCollation())
		r.Nil(err)
		ctx.astNode = node

		suggest, err := mg.suggestIndexByTable(ctx, []string{tableName})
		r.Nil(err)

		newIndexSQL := map[string]struct{}{}
		suggestSQL := []string{}
		for _, sug := range suggest.Suggestion {
			for _, newIdx := range sug.Optimize {
				for _, newSQL := range newIdx.SQL {
					newIndexSQL[newSQL] = struct{}{}
					suggestSQL = append(suggestSQL, newSQL)
				}
			}
		}

		r.Equal(len(testcase.indexSQL), len(newIndexSQL), testcase.sql)
		for _, newSQL := range testcase.indexSQL {
			_, ok := newIndexSQL[newSQL]
			if !ok {
				r.False(ok, testcase.sql)
			}
			r.True(ok, "%s, %s", testcase.sql, strings.Join(suggestSQL, ", "))
		}
	}
}

func (r *testIndexTestCase) TestIndexSuggestionHint() {
	ctx, mg, schemaName, tableName := r.ctx, r.mg, r.schemaName, r.tableName
	_ = schemaName
	type oneCase struct {
		sql      string
		Optimize []*IndexSuggestionOptimizeIndex
	}

	testData := []oneCase{}

	testData = append(testData, oneCase{
		sql: `select * from users ignore index(PRIMARY) group by age order by id`,
	})

	// // CNF with no common columns

	testData = append(testData, oneCase{
		sql: `select * from users force index(idx_age) where age = 12 or no_index_col_b>2`,
		Optimize: [](*IndexSuggestionOptimizeIndex){
			{
				Problem: "Column(no_index_col_b) lacks index",
				SQL: []string{
					"CREATE INDEX idx_users_no_index_col_b ON users (no_index_col_b)",
				},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionNewSingle, map[string]interface{}{
						causalMessageKey: "",
						"Column":         "no_index_col_b",
						"Selectivity":    selectivityPrintText(r.getColSelectivity(schemaName, tableName, "no_index_col_b")),
						"Warning":        "",
					}),
				},
			},
			{
				SQL: []string{},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionHintForceIndexNoCommonCNF,
						map[string]interface{}{
							"Index": "idx_age",
						}),
				},
			},
		},
	})
	testData = append(testData, oneCase{
		sql: `select * from users force index(idx_age) where age = 12 or id>2`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				SQL: []string{},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionHintForceIndexNoCommonCNF,
						map[string]interface{}{
							"Index": "idx_age",
						}),
				},
			},
		},
	},
	)

	testData = append(testData, oneCase{
		sql: `select * from users ignore index(idx_age) where age = 12 or no_index_col_b>2`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				Problem: "Column(no_index_col_b) lacks index",
				SQL:     []string{"CREATE INDEX idx_users_no_index_col_b ON users (no_index_col_b)"},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionNewSingle, map[string]interface{}{
						"Column":      "no_index_col_b",
						"Selectivity": selectivityPrintText(r.getColSelectivity(schemaName, tableName, "no_index_col_b")),
						"Warning":     "",
					}),
				},
			},
			{
				SQL: []string{},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionHintIgnoreIndexNoCommonCNF,
						map[string]interface{}{
							"Index":     "idx_age",
							"Condition": "(age)",
						}),
				},
			},
		},
	},
	)

	testData = append(testData, oneCase{
		sql: `select * from users ignore index(idx_age) where age = 12 or id>2`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				SQL: []string{},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionHintIgnoreIndexNoCommonCNF,
						map[string]interface{}{
							"Index":     "idx_age",
							"Condition": "(age)",
						}),
				},
			},
		},
	})

	testData = append(testData, oneCase{
		sql: `select * from users ignore index(idx_age) where id = 12`,
	})

	joinMessages := func(msgs ...string) string {
		messages := []string{}
		messages = append(messages, msgs...)
		return strings.Join(messages, locale.Localize(ctx.GetLanguage(), IndexSuggestionMessageJoin, nil))
	}

	// *********  Only order/group columns **********
	//
	// Has index
	testData = append(testData, oneCase{
		sql: `select * from users force index(PRIMARY) order by age`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				SQL: []string{},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionHintForceNoEqualNoCoverOrderGroupCols,
						map[string]interface{}{
							"Index":  "PRIMARY",
							"Column": "age",
						}),
				},
			},
		},
	})

	testData = append(testData, oneCase{
		sql: `select * from users ignore index(idx_age) order by age`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				SQL: []string{},
				Text: []string{
					locale.Localize(ctx.GetLanguage(),
						IndexSuggestionHintIgnoreNoEqualNoCoverOrderGroupCols,
						map[string]interface{}{
							"Index":  "idx_age",
							"Column": "age",
						}),
				},
			},
		},
	})

	// No index
	testData = append(testData, oneCase{
		sql: `select * from users force index(PRIMARY) order by no_index_col_b`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				SQL: []string{},
				Text: []string{
					locale.Localize(ctx.GetLanguage(),
						IndexSuggestionHintForceNoEqualNoCoverOrderGroupCols,
						map[string]interface{}{
							"Index":  "PRIMARY",
							"Column": "no_index_col_b",
						}),
				},
			},
			{
				Problem: "Column(no_index_col_b) lacks index",
				SQL:     []string{"CREATE INDEX idx_users_no_index_col_b ON users (no_index_col_b)"},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionNewSingle,
						map[string]interface{}{
							"Column":      "no_index_col_b",
							"Selectivity": selectivityPrintText(r.getColSelectivity(schemaName, tableName, "no_index_col_b")),
							"Warning":     "",
						}),
				},
			},
		},
	})
	testData = append(testData, oneCase{
		sql: `select * from users force index(PRIMARY) order by age`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				SQL: []string{},
				Text: []string{
					locale.Localize(ctx.GetLanguage(),
						IndexSuggestionHintForceNoEqualNoCoverOrderGroupCols,
						map[string]interface{}{
							"Index":  "PRIMARY",
							"Column": "age",
						}),
				},
			},
		},
	})
	testData = append(testData, oneCase{
		sql: `select * from users ignore index(PRIMARY) order by no_index_col_b`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				Problem: "Column(no_index_col_b) lacks index",
				SQL:     []string{"CREATE INDEX idx_users_no_index_col_b ON users (no_index_col_b)"},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionNewSingle,
						map[string]interface{}{
							"Column":      "no_index_col_b",
							"Selectivity": selectivityPrintText(r.getColSelectivity(schemaName, tableName, "no_index_col_b")),
							"Warning":     "",
						}),
				},
			},
		},
	})

	//  ******* CNF with common columns  ***********

	// Has common columns, but force index doesn't cover them
	testData = append(testData, oneCase{
		sql: `select * from users force index(idx_age) where (age = 12  and no_index_col_b>2) or (no_index_col_b>2 and id > 1)`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				SQL: []string{"CREATE INDEX idx_users_no_index_col_b ON users (no_index_col_b)"},
				Text: []string{
					joinMessages(
						locale.Localize(ctx.GetLanguage(), IndexSuggestionHintForceIndexNoCoverColumn,
							map[string]interface{}{
								"Column": "no_index_col_b",
							}),
						locale.Localize(ctx.GetLanguage(), IndexSuggestionNewIndexIsBetter,
							map[string]interface{}{
								"NewIndexSelectivity": selectivityPrintText(r.getColSelectivity(schemaName, tableName, "no_index_col_b")),
								"NewIndexColumn":      "no_index_col_b",
							})),
				},
			},
		},
	})

	// Has common columns, force index covers them, but not optimal
	testData = append(testData, oneCase{
		sql: `select * from users force index(idx_age) where (age = 12  and id>2) or (age>2 and id > 1)`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				SQL: []string{},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionHintOtherIndexIsBetterThanForceIndex,
						map[string]interface{}{
							"ForceIndex":            "idx_age",
							"ForceIndexSelectivity": selectivityPrintText(r.getIndexSelectivity(schemaName, tableName, "age")),
							"ForceIndexColumn":      "age",
							"OtherIndex":            "PRIMARY",
							"OtherIndexSelectivity": selectivityPrintText(r.getIndexSelectivity(schemaName, tableName, "id")),
							"OtherIndexColumn":      "id",
						}),
				},
			},
		},
	})

	// Has common columns, force index covers them, but not optimal
	testData = append(testData, oneCase{
		sql: `select * from users force index(idx_age) where (age = 12  and no_index_col_e>2) or (age>2 and no_index_col_e > 1)`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				SQL: []string{"CREATE INDEX idx_users_age_no_index_col_e ON users (age,no_index_col_e)"},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionHintNewIndexIsBetterThanForceIndex,
						map[string]interface{}{
							"ForceIndex":            "idx_age",
							"ForceIndexSelectivity": selectivityPrintText(r.getIndexSelectivity(schemaName, tableName, "age")),
							"ForceIndexColumn":      "age",
							"NewIndexSelectivity":   selectivityPrintText(r.getCombinedSelectivity(schemaName, tableName, []string{"age", "no_index_col_e"})),
							"NewIndexColumn":        "age,no_index_col_e",
						}),
				},
			},
		},
	})

	testData = append(testData, oneCase{
		sql: `select * from users force index(idx_age) where (age = 12  and no_index_col_e>2) or (age>2 and no_index_col_e > 1) order by no_index_col_a`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				SQL: []string{"CREATE INDEX idx_users_age_no_index_col_e_no_index_col_a ON users (age,no_index_col_e,no_index_col_a)"},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionHintNewIndexIsBetterThanForceIndex,
						map[string]interface{}{
							"ForceIndex":            "idx_age",
							"ForceIndexSelectivity": selectivityPrintText(r.getIndexSelectivity(schemaName, tableName, "age")),
							"ForceIndexColumn":      "age",
							"NewIndexSelectivity":   selectivityPrintText(r.getCombinedSelectivity(schemaName, tableName, []string{"age", "no_index_col_e", "no_index_col_a"})),
							"NewIndexColumn":        "age,no_index_col_e,no_index_col_a",
						}),
				},
			},
		},
	})

	// Has common columns, force index covers them and is optimal
	testData = append(testData, oneCase{
		sql: `select * from users force index(PRIMARY) where (age = 12  and id>2) or (age>2 and id > 1)`,
	})

	// Has common columns, ignore index covers them and is optimal
	testData = append(testData, oneCase{
		sql: `select * from users ignore index(PRIMARY) where (age = 12  and id>2) or (age>2 and id > 1)`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				SQL: []string{},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionHintIgnoreIsBestRemoveIt,
						map[string]interface{}{
							"Index":       "PRIMARY",
							"Selectivity": selectivityPrintText(r.getIndexSelectivity(schemaName, tableName, "id")),
							"Column":      "id",
						}),
				},
			},
		},
	})
	// Has common columns, ignore index covers them, but not optimal
	testData = append(testData, oneCase{
		sql: `select * from users ignore index(idx_age) where (age = 12  and id>2) or (age>2 and id > 1)`,
	})

	// Has common columns, ignore index covers them, but not optimal, new index
	testData = append(testData, oneCase{
		sql: `select * from users ignore index(idx_age) where (age = 12  and no_index_col_e>2) or (age>2 and no_index_col_e > 1) order by no_index_col_a`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				SQL: []string{"CREATE INDEX idx_users_age_no_index_col_e_no_index_col_a ON users (age,no_index_col_e,no_index_col_a)"},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionNewIndexIsBetter,
						map[string]interface{}{
							"NewIndexSelectivity": selectivityPrintText(r.getCombinedSelectivity(schemaName, tableName, []string{"age", "no_index_col_e"})),
							"NewIndexColumn":      "age,no_index_col_e,no_index_col_a",
						}),
				},
			},
		},
	})

	testData = append(testData, oneCase{
		sql: `select * from users force index(idx_age) where age = 12  and no_index_col_b>2`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				SQL: []string{"CREATE INDEX idx_users_age_no_index_col_b ON users (age,no_index_col_b)"},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionHintNewIndexIsBetterThanForceIndex, map[string]interface{}{
						"ForceIndex":            "idx_age",
						"ForceIndexColumn":      "age",
						"ForceIndexSelectivity": selectivityPrintText(r.getIndexSelectivity(schemaName, tableName, "age")),
						"NewIndexSelectivity": selectivityPrintText(r.getCombinedSelectivity(schemaName, tableName, []string{
							"age", "no_index_col_b",
						})),
						"NewIndexColumn": "age,no_index_col_b",
					}),
				},
			},
		},
	})
	testData = append(testData, oneCase{
		sql: `select * from users force index(idx_age) where age = 12 and id>2`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				SQL: []string{},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionHintOtherIndexIsBetterThanForceIndex, map[string]interface{}{
						"ForceIndex":            "idx_age",
						"OtherIndex":            "PRIMARY",
						"ForceIndexSelectivity": selectivityPrintText(r.getIndexSelectivity(schemaName, tableName, "age")),
						"OtherIndexSelectivity": selectivityPrintText(r.getIndexSelectivity(schemaName, tableName, "id")),
						"OtherIndexColumn":      "id",
						"ForceIndexColumn":      "age",
					}),
				},
			},
		},
	})

	for _, testcase := range testData {
		node, err := ctx.sqlParser.ParseOneStmt(testcase.sql, ctx.GetCharset(), ctx.GetCollation())
		r.Nil(err)
		ctx.astNode = node

		suggests, err := mg.suggestIndexByTable(ctx, []string{tableName})
		r.Nil(err)
		r.NotNil(suggests)
		r.Len(suggests.Suggestion, 1, testcase.sql)
		suggest := suggests.Suggestion[0]
		r.Equal(testcase.Optimize, suggest.Optimize, testcase.sql)
	}
}

func (r *testIndexTestCase) TestIndexSuggestionOptimize() {
	ctx, mg, schemaName, tableName := r.ctx, r.mg, r.schemaName, r.tableName

	type oneCase struct {
		sql      string
		Optimize []*IndexSuggestionOptimizeIndex
	}

	testData := []oneCase{}

	// Existing index is better, skip
	testData = append(testData, oneCase{
		sql: `select * from users where age = 12 order by age`,
	})

	// Does CNF have common columns?
	// ├── Yes
	// │   └── Does existing index cover common columns?
	// │        └── Yes: Create new index on common columns, compare with existing index
	// │        └── No: Create new index on common columns
	// └── No
	//     └── Skip? Could consider index merge cases, but too complex, skip for now @TODO

	// joinMessages := func(msgs ...string) string {
	// 	messages := []string{}
	// 	messages = append(messages, msgs...)
	// 	return strings.Join(messages, locale.Localize(ctx.GetLanguage(), IndexSuggestionMessageJoin, nil))
	// }

	testData = append(testData, oneCase{
		sql: `select id from users u where id in
			(select id from employees e where e.id < 100 and e.id in
								(select id from users where age < 100 and no_index_col_a < 80 group by age order by id))`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				Problem: locale.Localize(ctx.GetLanguage(), IndexSuggestionBestExistIndex,
					map[string]interface{}{
						"Index":       "idx_age",
						"Selectivity": selectivityPrintText(r.getIndexSelectivity(schemaName, tableName, "age")),
						"Column":      "age",
					}),
				SQL: []string{"CREATE INDEX idx_users_age_no_index_col_a_id ON users (age,no_index_col_a,id)"},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionNewIndexIsBetter,
						map[string]interface{}{
							"NewIndexSelectivity": selectivityPrintText(r.getCombinedSelectivity(schemaName, tableName, []string{"age", "no_index_col_a", "id"})),
							"NewIndexColumn":      "age,no_index_col_a,id",
						}),
				},
			},
		},
	})

	// // New index is better
	testData = append(testData, oneCase{
		sql: `select * from users where age = 12 and no_index_col_b>2 order by age`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				Problem: locale.Localize(ctx.GetLanguage(), IndexSuggestionBestExistIndex,
					map[string]interface{}{
						"Index":       "idx_age",
						"Selectivity": selectivityPrintText(r.getIndexSelectivity(schemaName, tableName, "age")),
						"Column":      "age",
					}),
				SQL: []string{"CREATE INDEX idx_users_age_no_index_col_b ON users (age,no_index_col_b)"},
				Text: []string{locale.Localize(ctx.GetLanguage(), IndexSuggestionNewIndexIsBetter,
					map[string]interface{}{
						"NewIndexSelectivity": selectivityPrintText(r.getCombinedSelectivity(schemaName, tableName, []string{"age", "no_index_col_b"})),
						"NewIndexColumn":      "age,no_index_col_b",
					}),
				},
			},
		},
	})

	// // New index is better
	testData = append(testData, oneCase{
		sql: `select * from users where age = 12 and no_index_col_e>2 order by age`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				Problem: locale.Localize(ctx.GetLanguage(), IndexSuggestionBestExistIndex,
					map[string]interface{}{
						"Index":       "idx_age",
						"Selectivity": selectivityPrintText(r.getIndexSelectivity(schemaName, tableName, "age")),
						"Column":      "age",
					}),
				SQL: []string{"CREATE INDEX idx_users_age_no_index_col_e ON users (age,no_index_col_e)"},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionNewIndexIsBetter,
						map[string]interface{}{
							"NewIndexSelectivity": selectivityPrintText(r.getCombinedSelectivity(schemaName, tableName,
								[]string{"age", "no_index_col_e"})),
							"NewIndexColumn": "age,no_index_col_e",
						}),
				},
			},
		},
	})

	testData = append(testData, oneCase{
		sql: `select * from users where age = 12 and email='xxx' order by age`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				Problem: locale.Localize(ctx.GetLanguage(), IndexSuggestionBestExistIndex,
					map[string]interface{}{
						"Index":       "idx_email",
						"Selectivity": selectivityPrintText(r.getIndexSelectivity(schemaName, tableName, "email")),
						"Column":      "email",
					}),
				SQL: []string{"CREATE INDEX idx_users_email_age ON users (email,age)"},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionNewIndexIsBetter,
						map[string]interface{}{
							"NewIndexSelectivity": selectivityPrintText(r.getCombinedSelectivity(schemaName, tableName, []string{"email", "age"})),
							"NewIndexColumn":      "email,age",
						}),
				},
			},
		},
	})

	// // New index is better
	testData = append(testData, oneCase{
		sql: `select u.* from (select * from users) u where u.age = 12 and u.no_index_col_b>2 order by u.age`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				Problem: locale.Localize(ctx.GetLanguage(), IndexSuggestionBestExistIndex,
					map[string]interface{}{
						"Index":       "idx_age",
						"Selectivity": selectivityPrintText(r.getIndexSelectivity(schemaName, tableName, "age")),
						"Column":      "age",
					}),
				SQL: []string{"CREATE INDEX idx_users_age_no_index_col_b ON users (age,no_index_col_b)"},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionNewIndexIsBetter,
						map[string]interface{}{
							"NewIndexSelectivity": selectivityPrintText(r.getCombinedSelectivity(schemaName, tableName, []string{"age", "no_index_col_b"})),
							"NewIndexColumn":      "age,no_index_col_b",
						}),
				},
			},
		},
	})

	testData = append(testData, oneCase{
		sql: `select u.* from (select * from users where age > 9) u where u.email = 'xxx' and u.no_index_col_b>2 order by u.age`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				Problem: locale.Localize(ctx.GetLanguage(), IndexSuggestionBestExistIndex,
					map[string]interface{}{
						"Index":       "idx_email",
						"Selectivity": selectivityPrintText(r.getIndexSelectivity(schemaName, tableName, "email")),
						"Column":      "email",
					}),
				SQL: []string{"CREATE INDEX idx_users_email_age_no_index_col_b ON users (email,age,no_index_col_b)"},
				Text: []string{locale.Localize(ctx.GetLanguage(), IndexSuggestionNewIndexIsBetter,
					map[string]interface{}{
						"NewIndexSelectivity": selectivityPrintText(r.getCombinedSelectivity(schemaName, tableName, []string{"email", "age", "no_index_col_b"})),
						"NewIndexColumn":      "email,age,no_index_col_b",
					}),
				},
			},
		},
	})

	testData = append(testData, oneCase{
		sql: `select ee.id from
	(
		select * from users where
			(no_index_col_b > 1000 and (age = 12 or age > 100))  or id>2
	) ee where ee.no_index_col_a < 10000`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				SQL: []string{"CREATE INDEX idx_users_no_index_col_a ON users (no_index_col_a)"},
				Text: []string{
					locale.Localize(ctx.GetLanguage(), IndexSuggestionNewSingle,
						map[string]interface{}{
							"Selectivity":    selectivityPrintText(r.getColSelectivity(schemaName, tableName, "no_index_col_a")),
							"Column":         "no_index_col_a",
							causalMessageKey: "",
						}),
				},
			},
		},
	})

	testData = append(testData, oneCase{
		sql: `select * from users where (id > 1 or age<100) and (age < 100 AND no_index_col_a < 80) order by age;`,
		Optimize: []*IndexSuggestionOptimizeIndex{
			{
				Problem: locale.Localize(ctx.GetLanguage(), IndexSuggestionBestExistIndex,
					map[string]interface{}{
						"Index":       "idx_age",
						"Selectivity": selectivityPrintText(r.getIndexSelectivity(schemaName, tableName, "age")),
						"Column":      "age",
					}),
				SQL: []string{"CREATE INDEX idx_users_age_no_index_col_a ON users (age,no_index_col_a)"},
				Text: []string{locale.Localize(ctx.GetLanguage(), IndexSuggestionNewIndexIsBetter,
					map[string]interface{}{
						"NewIndexSelectivity": selectivityPrintText(r.getCombinedSelectivity(schemaName, tableName, []string{"age", "no_index_col_a"})),
						"NewIndexColumn":      "age,no_index_col_a",
					}),
				},
			},
		},
	})

	for _, testcase := range testData {
		node, err := ctx.sqlParser.ParseOneStmt(testcase.sql, ctx.GetCharset(), ctx.GetCollation())
		r.Nil(err)
		ctx.astNode = node

		suggests, err := mg.suggestIndexByTable(ctx, []string{tableName})
		r.Nil(err)
		r.NotNil(suggests)
		r.Len(suggests.Suggestion, 1)
		suggest := suggests.Suggestion[0]
		r.Equal(testcase.Optimize, suggest.Optimize, testcase.sql)
	}
}

func (r *testIndexTestCase) Test2DMatrix() {

	type CaseData struct {
		Matrix [][]int
		Cols   []*sqlAbstractTableColExpr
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
			Cols: []*sqlAbstractTableColExpr{
				{Col: "a", stat: &columnInfoStats{selectivity: 0.5}}, {Col: "b", stat: &columnInfoStats{selectivity: 0.6}},
				{Col: "c", stat: &columnInfoStats{selectivity: 0.5}}, {Col: "d", stat: &columnInfoStats{selectivity: 0.5}}},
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
			Cols: []*sqlAbstractTableColExpr{
				{Col: "a", stat: &columnInfoStats{selectivity: 0.5}}, {Col: "b", stat: &columnInfoStats{selectivity: 0.6}},
				{Col: "c", stat: &columnInfoStats{selectivity: 0.5}}, {Col: "d", stat: &columnInfoStats{selectivity: 0.5}}},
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

func (r *testIndexTestCase) SetupTest() {
	schemaName := "test1"
	tableName := "users"
	mg := NewMysqlGroup(DefaultMysqlGroupConfig())
	r.ctx = mg.newSQLContext(&Context{
		Context: context.TODO(),
		Schema:  schemaName,
	})
	r.auditRuleBaseTest.SetupTest()

	r.schemas[schemaName].Tables[tableName].Table.Stats.TableRows = 10000
	r.schemas[schemaName].Tables[tableName].Table.Stats.UpdatedTime = time.Now()
	r.setColCardinality(schemaName, tableName, "no_index_col_a", 5000, 10000)
	r.setColCardinality(schemaName, tableName, "no_index_col_b", 4000, 10000)
	r.setColCardinality(schemaName, tableName, "no_index_col_c", 3000, 10000)
	r.setColCardinality(schemaName, tableName, "no_index_col_d", 2000, 10000)
	r.setColCardinality(schemaName, tableName, "no_index_col_e", 9000, 10000)
	r.setIndexCardinality(schemaName, tableName, "id", 10000, 10000)
	r.setIndexCardinality(schemaName, tableName, "age", 7000, 10000)
	r.setIndexCardinality(schemaName, tableName, "email", 9000, 10000)
	r.setIndexCardinality(schemaName, tableName, "phone_number", 10000, 10000)
	r.setIndexCardinality(schemaName, tableName, "firstname", 8000, 10000)
	r.setComIndexCardinality(schemaName, tableName, "idx_firstname_age",
		[]string{"firstname", "age"}, []int64{8000, 7000}, 10000, 0.9)

	r.ctx.schemaCache = r.schemas
	r.ctx.sysVarCache["lower_case_table_names"] = "1"
	r.ctx.sysVarCache["innodb_stats_persistent"] = "ON"
	r.ctx.estimateSelectivity = true

	r.mg = mg
	r.schemaName = schemaName
	r.tableName = tableName
}

func (r *testIndexTestCase) getColSelectivity(schema string, table string, col string) float32 {
	schemaDef := r.schemas[schema].Tables[table]
	return schemaDef.Table.Columns[col].GetStats().GetSelectivity()
}

func (r *testIndexTestCase) setColCardinality(schema string, table string, col string, cardinality int64, rows int64) {
	schemaDef := r.schemas[schema].Tables[table]
	stats := schemaDef.Table.Columns[col].GetStats()
	stats.SetSelectivity(float32(cardinality) / float32(rows))
	stats.cardinality = cardinality
	stats.rows = rows
}

func (r *testIndexTestCase) getCombinedSelectivity(schema string, table string, cols []string) float32 {
	cards := []int64{}
	rows := []int64{}
	schemaDef := r.schemas[schema].Tables[table]

	for _, col := range cols {
		stats := schemaDef.Table.Columns[col].GetStats()
		cards = append(cards, stats.cardinality)
		rows = append(rows, stats.rows)

	}

	return estimateCombinedSelectivityByCols(cards, rows, schemaDef.GetTableStats().TableRows)
}

func (r *testIndexTestCase) setColSelectivity(schema string, table string, col string, selectivity float32) {
	schemaDef := r.schemas[schema].Tables[table]
	schemaDef.Table.Columns[col].GetStats().SetSelectivity(selectivity)
}

func (r *testIndexTestCase) setIndexCardinality(schema string, table string, col string, cardinality int64, rows int64) {
	schemaDef := r.schemas[schema].Tables[table]
	indexes := schemaDef.Table.GetIndexCol(col)
	for _, index := range indexes {
		if !index.CompositeIndex() {
			if index.Stats.Expired() {
				index.Stats = tableIndexStats{}
			}
			index.Stats.Selectivity = float32(cardinality) / float32(rows)
			index.Stats.Cardinality = cardinality
			index.Stats.TableRows = rows
			index.Stats.UpdatedTime = time.Now()
		}
	}

	r.setColCardinality(schema, table, col, cardinality, rows)
}

func (r *testIndexTestCase) setComIndexCardinality(schema string, table string, index string, cols []string, cardinality []int64, rows int64, selectivity float32) {
	schemaDef := r.schemas[schema].Tables[table]
	idx := schemaDef.Table.GetIndexByName(index)
	if idx == nil {
		return
	}
	idx.Stats.Selectivity = selectivity
	idx.Stats.Cols = cols
	idx.Stats.Cardinalities = cardinality
	idx.Stats.TableRows = rows
	idx.Stats.UpdatedTime = time.Now()
}

func (r *testIndexTestCase) setIndexSelectivity(schema string, table string, col string, selectivity float32) {
	schemaDef := r.schemas[schema].Tables[table]
	indexes := schemaDef.Table.GetIndexCol(col)
	for _, index := range indexes {
		if !index.CompositeIndex() {
			if index.Stats.Expired() {
				index.Stats = tableIndexStats{}
			}
			index.Stats.Selectivity = selectivity
			index.Stats.UpdatedTime = time.Now()
		}
	}
}

func (r *testIndexTestCase) getIndexSelectivity(schema string, table string, col string) float32 {
	schemaDef := r.schemas[schema].Tables[table]
	indexes := schemaDef.Table.GetIndexCol(col)
	for _, index := range indexes {
		if !index.CompositeIndex() {
			if !index.Stats.Expired() {
				return index.GetStats().Selectivity
			}
		}
	}
	return 0
}
