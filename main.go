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
WITH UserTopOrders AS (
    SELECT 
        user_id, 
        amount,
        RANK() OVER (PARTITION BY user_id ORDER BY amount DESC) as rnk
    FROM orders
    WHERE status = 'COMPLETED'
)
SELECT 
    u.name, 
    u.city, 
    uto.amount, 
    l.log_text
FROM users u
JOIN UserTopOrders uto ON u.id = uto.user_id
LEFT JOIN logs l ON u.id = l.id  -- 假设这里存在某种逻辑关联
WHERE uto.rnk = 1 
  AND u.age > 18
  AND l.created_at > '2024-01-01';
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
