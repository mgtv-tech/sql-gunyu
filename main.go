package main

import (
	"context"
	"fmt"
	"log"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql"
)

func main() {
	dsn := "root:root@tcp(127.0.0.1:3306)/test2?charset=utf8mb4&parseTime=True&loc=Local"

	ctx := context.Background()
	agent, err := mysql.NewAgent(ctx, dsn,
		mysql.WithLanguage("zh"),
	)
	if err != nil {
		log.Fatalf("init mysql agent failed: %v", err)
	}
	defer agent.Close()

	sql := `
SELECT 
    usr.name AS user_name, 
    usr.city, 
    ord.amount AS order_amt, 
    lg.log_text,
    lg.created_at AS log_time
FROM users AS usr
INNER JOIN orders AS ord ON usr.id = ord.user_id
LEFT JOIN logs AS lg ON usr.id = lg.id -- 假设业务逻辑中 logs.id 与 users.id 存在关联
WHERE usr.city IN ('New York', 'London', 'Paris')
  AND ord.status = 'SHIPPED'
  AND ord.amount > 200.00
  AND lg.created_at >= '2024-01-01 00:00:00'
  AND lg.log_text LIKE '%login_success%'
ORDER BY ord.amount DESC, lg.created_at ASC
LIMIT 50;
`

	explain, err := agent.ExplainSQL(ctx, sql)
	if err != nil {
		log.Fatalf("explain sql failed: %v", err)
	}
	//fmt.Printf("Explain headers: %v\n", explain.ExplainRowHeaders)
	fmt.Printf("Explain rows: %+v\n", explain.SQL)

	audit, err := agent.Audit(ctx, sql)
	if err != nil {
		log.Fatalf("audit sql failed: %v", err)
	}

	// 打印audit中的创建索引SQL
	createdSQL := map[string]struct{}{}
	for _, issue := range audit.Issues {
		if issue.Suggestions != nil {
			for _, suggestion := range issue.Suggestions {
				for _, action := range suggestion.Actions {
					if _, ok := createdSQL[action.SQL]; ok {
						continue
					}
					fmt.Printf("issue %v. %s, action %s\n", issue.ID, issue.Type, action.SQL)
					createdSQL[action.SQL] = struct{}{}
				}
			}
		}
	}
}
