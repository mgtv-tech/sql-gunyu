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

	sql := "insert into users(id, name) values(1, 'test')"
	sql = "select * from users where abs(id) > 100"
	res, err := mg.Audit(&mysql.Context{
		Context: context.Background(),
		Schema:  "test",
	}, sql)
	if err != nil {
		panic(err)
	}
	for _, r := range res.Result {
		fmt.Printf("msg(%s), pos(%d), level(%s)\n", r.Msg, r.Pos, r.Rule.Level.String())
	}

	//
	info, err := mg.ExplainSQL(&mysql.Context{
		Context: context.Background(),
		Schema:  "test",
	}, sql)
	if err != nil {
		panic(err)
	}

	for _, row := range info.ExplainRows {
		fmt.Printf("id(%v), select_type(%v), table(%v), partitions(%v), type(%v), possible_keys(%v), key(%v), key_len(%v), ref(%v), rows(%v), filtered(%v), extra(%v)\n",
			row.ID, row.SelectType, row.TableName, row.Partitions, row.AccessType, row.PossibleKeys, row.Key, row.KeyLen, row.Ref, row.Rows, row.Filtered, row.Extra.RawValue)

		for _, result := range row.AccessType.Results {
			fmt.Printf("access(%v)\n", result)
		}
		for _, ret := range row.Extra.Results {
			fmt.Printf("extra(%v)\n", ret)
		}

	}

}
