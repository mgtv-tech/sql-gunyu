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
    l.id, l.created_at, l.log_text,
    u.name, u.city,
    o.id AS related_order_id,
    o.amount
FROM logs l
INNER JOIN users u 
    ON l.log_text REGEXP CONCAT('[[:<:]]user_id[[:>:]]\\s*[=:]\\s*', u.id, '\\b')
LEFT JOIN orders o 
    ON o.user_id = u.id 
    AND o.created_at BETWEEN DATE_SUB(l.created_at, INTERVAL 5 MINUTE) 
                         AND DATE_ADD(l.created_at, INTERVAL 5 MINUTE)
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
	fmt.Printf("Explain rows: %+v\n", explain.ExplainRows)

	audit, err := agent.Audit(ctx, sql)
	if err != nil {
		log.Fatalf("audit sql failed: %v", err)
	}
	fmt.Printf("Audit result: %+v\n", audit)
	fmt.Printf("Audit result: %+v\n", explain)
}
