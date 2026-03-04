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
WITH TargetUsers AS (
    SELECT id, name, created_at
    FROM users
    WHERE city IN ('Shanghai', 'Hangzhou', 'Shenzhen')
      AND created_at < '2024-01-01'
),
SilentUsers AS (
    SELECT tu.id
    FROM TargetUsers tu
    WHERE NOT EXISTS (
        SELECT 1 FROM orders o 
        WHERE o.user_id = tu.id 
          AND o.created_at > '2024-01-01'
    )
)
SELECT 
    su.id, 
    u.name, 
    (SELECT log_text FROM logs l WHERE l.id = su.id AND l.created_at > '2024-01-01' ORDER BY created_at DESC LIMIT 1) as last_log
FROM SilentUsers su
JOIN users u ON su.id = u.id
WHERE u.id % 10 = 0; -- 采样逻辑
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
