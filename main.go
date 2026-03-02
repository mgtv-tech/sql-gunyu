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
    u.id, u.name, u.city,
    COUNT(*) AS log_count_last_30d,
    SUM(CASE WHEN l.log_text LIKE '%error%' OR l.log_text LIKE '%failed%' THEN 1 ELSE 0 END) AS error_count,
    ROUND(AVG(o.amount), 2) AS avg_order_amount,
    ROW_NUMBER() OVER (
        PARTITION BY u.city 
        ORDER BY COUNT(*) DESC, SUM(CASE WHEN l.log_text LIKE '%error%' THEN 1 ELSE 0 END) DESC
    ) AS risk_rank_in_city
FROM users u
LEFT JOIN logs l 
    ON l.log_text REGEXP CONCAT('\\buser_id\\b.*\\b', u.id, '\\b')
    AND l.created_at >= DATE_SUB('2026-03-01', INTERVAL 30 DAY)
LEFT JOIN orders o 
    ON o.user_id = u.id 
    AND o.created_at >= DATE_SUB('2026-03-01', INTERVAL 90 DAY)
WHERE u.age >= 25
  AND EXISTS (
      SELECT 1 FROM logs l2 
      WHERE l2.log_text LIKE 'login%' 
        AND l2.created_at >= DATE_SUB('2026-03-01', INTERVAL 7 DAY)
        AND l2.log_text REGEXP CONCAT('\\b', u.id, '\\b')
  )
GROUP BY u.id, u.name, u.city
HAVING log_count_last_30d >= 5 
   AND error_count >= 2
ORDER BY risk_rank_in_city, error_count DESC
LIMIT 200;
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
