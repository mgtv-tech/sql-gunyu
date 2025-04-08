package helper

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGetJoinTableCount(t *testing.T) {

	checkFunc := func(sql string, expect int) {
		node := testParseSQL(t, sql)
		count := GetJoinTableCount(node)
		assert.Equal(t, expect, count)
	}

	checkFunc("SELECT * FROM t1", 0)
	checkFunc("SELECT * FROM t1 JOIN t2 ON t1.id = t2.id", 2)
	checkFunc("SELECT * FROM t1 JOIN t2 ON t1.id = t2.id JOIN t3 ON t1.id = t3.id", 3)
	checkFunc("SELECT * FROM t1 JOIN t2 ON t1.id = t2.id JOIN t3 ON t1.id = t3.id JOIN t4 ON t1.id = t4.id", 4)

	checkFunc(`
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
		on tt.id=users.id`, 4)

	checkFunc(`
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
		on tt.id=users.id`, 2)
}
