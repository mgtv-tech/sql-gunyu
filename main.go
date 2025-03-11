package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/ikenchina/sql-GunYu/mysql"
)

func main() {

	instance, err := mysql.NewMysqlInstance(context.Background(), mysql.MysqlInstanceConfig{
		Role: mysql.MysqlInstanceRoleMaster,
		Dsn:  "root:root@tcp(127.0.0.1:3306)/test",
	})
	if err != nil {
		slog.Error("init mysql instance failed", "error", err)
	}

	mg := mysql.NewMysqlGroup(mysql.DefaultMysqlGroupConfig()).AddInstance(instance)

	sql := `select * from users where (id > 1000 and (age = 12 or age > 100))  or no_index_col_b=2`

	ctx := &mysql.Context{
		Context: context.Background(),
		Schema:  "test",
	}

	fmt.Println("====== SQL explain =========")
	explain, err := mg.ExplainSQL(ctx, sql)
	if err != nil {
		panic(err)
	}
	fmt.Printf("%+v\n", explain)

	fmt.Println("====== SQL audit =========")
	audit, err := mg.Audit(ctx, sql)
	if err != nil {
		panic(err)
	}
	fmt.Printf("%+v\n", audit)

	suggest, err := mg.SuggestIndex(ctx, sql)
	if err != nil {
		panic(err)
	}
	fmt.Println("====== index suggestion =========")
	for _, sug := range suggest.Suggestion {
		for _, new := range sug.New {
			fmt.Printf("%+v\n", new)
		}
	}

}
