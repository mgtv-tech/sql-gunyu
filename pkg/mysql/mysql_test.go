package mysql

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
)

func TestIndexSuggetion(t *testing.T) {

	instance, err := NewMysqlInstance(context.Background(), MysqlInstanceConfig{
		Role: MysqlInstanceRoleMaster,
		Dsn:  "root:root@tcp(127.0.0.1:3306)/test",
	})
	if err != nil {
		slog.Error("init mysql instance failed", "error", err)
	}

	mg := NewMysqlGroup(DefaultMysqlGroupConfig()).AddInstance(instance)

	sql := `select * from users force index(idx_age) where (id > 1000 and (age = 12 or age > 100))  and firstname='xx'`

	ctx := &Context{
		Context: context.Background(),
		Schema:  "test",
		//Schema: "test",
	}
	res, err := mg.SuggestIndex(ctx, sql)
	fmt.Println(res, err)
}
