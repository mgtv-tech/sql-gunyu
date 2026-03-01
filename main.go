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
    u_actor.id AS actor_id,
    u_actor.name AS actor_name,
    o.id AS related_order_id,
    o.amount,
    l.id AS log_id,
    l.created_at,
    u_reviewer.id AS reviewer_id,
    u_reviewer.name AS reviewer_name
FROM users u_actor
INNER JOIN orders o
    ON o.user_id = u_actor.id
INNER JOIN logs l
    ON l.log_text REGEXP CONCAT('[[:<:]]order_id[[:>:]]\\s*[=:]\\s*', o.id, '\\b')
LEFT JOIN users u_reviewer
    ON l.log_text REGEXP CONCAT('[[:<:]]reviewer_name[[:>:]]\\s*[=:]\\s*', u_reviewer.name, '\\b')
WHERE l.created_at >= '2025-11-01'
  AND l.created_at < '2026-01-01'
  AND l.log_text LIKE '%error%'
  AND l.log_text LIKE '%payment%'
ORDER BY l.created_at DESC
LIMIT 100;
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
