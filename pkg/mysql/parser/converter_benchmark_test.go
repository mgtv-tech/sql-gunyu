package parser

import (
	"testing"

	"github.com/pingcap/tidb/pkg/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"
	_ "github.com/pingcap/tidb/pkg/parser/test_driver"
)

// Complex SQL statements for benchmarking
var benchmarkSQLs = []struct {
	name string
	sql  string
}{
	{
		name: "SimpleSelect",
		sql:  "SELECT id, name FROM users WHERE id = 1",
	},
	{
		name: "SelectWithJoin",
		sql: `SELECT u.id, u.name, o.order_id, o.amount
			FROM users u
			LEFT JOIN orders o ON u.id = o.user_id
			WHERE u.status = 'active' AND o.created_at > '2024-01-01'`,
	},
	{
		name: "ComplexSelect",
		sql: `SELECT
				u.id,
				u.name,
				u.email,
				COUNT(o.id) AS order_count,
				SUM(o.amount) AS total_amount,
				AVG(o.amount) AS avg_amount,
				MAX(o.created_at) AS last_order_date
			FROM users u
			LEFT JOIN orders o ON u.id = o.user_id
			LEFT JOIN order_items oi ON o.id = oi.order_id
			LEFT JOIN products p ON oi.product_id = p.id
			WHERE u.status = 'active'
				AND u.created_at BETWEEN '2023-01-01' AND '2024-12-31'
				AND (o.status IN ('completed', 'shipped') OR o.status IS NULL)
				AND p.category_id IN (SELECT id FROM categories WHERE parent_id = 1)
			GROUP BY u.id, u.name, u.email
			HAVING COUNT(o.id) > 5
			ORDER BY total_amount DESC, u.name ASC
			LIMIT 100 OFFSET 20`,
	},
	{
		name: "SelectWithCTE",
		sql: `WITH RECURSIVE category_tree AS (
				SELECT id, name, parent_id, 1 AS level
				FROM categories
				WHERE parent_id IS NULL
				UNION ALL
				SELECT c.id, c.name, c.parent_id, ct.level + 1
				FROM categories c
				INNER JOIN category_tree ct ON c.parent_id = ct.id
				WHERE ct.level < 5
			),
			order_stats AS (
				SELECT user_id, COUNT(*) AS cnt, SUM(amount) AS total
				FROM orders
				WHERE created_at > '2024-01-01'
				GROUP BY user_id
			)
			SELECT u.*, os.cnt, os.total, ct.name AS category_name
			FROM users u
			LEFT JOIN order_stats os ON u.id = os.user_id
			CROSS JOIN category_tree ct
			WHERE ct.level = 1
			ORDER BY os.total DESC`,
	},
	{
		name: "SelectWithWindowFunc",
		sql: `SELECT
				id,
				name,
				department,
				salary,
				ROW_NUMBER() OVER (PARTITION BY department ORDER BY salary DESC) AS rank_in_dept,
				DENSE_RANK() OVER (ORDER BY salary DESC) AS overall_rank,
				SUM(salary) OVER (PARTITION BY department) AS dept_total,
				AVG(salary) OVER (PARTITION BY department ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW) AS running_avg,
				LAG(salary, 1) OVER (PARTITION BY department ORDER BY hire_date) AS prev_salary,
				LEAD(salary, 1) OVER (PARTITION BY department ORDER BY hire_date) AS next_salary
			FROM employees
			WHERE status = 'active'`,
	},
	{
		name: "ComplexInsert",
		sql: `INSERT INTO order_archive (id, user_id, amount, status, created_at, updated_at)
			SELECT o.id, o.user_id, o.amount, o.status, o.created_at, NOW()
			FROM orders o
			INNER JOIN users u ON o.user_id = u.id
			WHERE o.created_at < '2023-01-01'
				AND o.status = 'completed'
				AND u.status = 'active'
			ON DUPLICATE KEY UPDATE
				amount = VALUES(amount),
				status = VALUES(status),
				updated_at = NOW()`,
	},
	{
		name: "ComplexUpdate",
		sql: `UPDATE orders o
			INNER JOIN users u ON o.user_id = u.id
			LEFT JOIN order_items oi ON o.id = oi.order_id
			SET o.status = 'archived',
				o.updated_at = NOW(),
				o.total_items = (SELECT COUNT(*) FROM order_items WHERE order_id = o.id),
				o.notes = CONCAT(COALESCE(o.notes, ''), ' [Archived at ', NOW(), ']')
			WHERE o.created_at < '2023-01-01'
				AND o.status IN ('completed', 'cancelled')
				AND u.tier = 'premium'
			ORDER BY o.created_at ASC
			LIMIT 1000`,
	},
	{
		name: "ComplexDelete",
		sql: `DELETE o, oi
			FROM orders o
			LEFT JOIN order_items oi ON o.id = oi.order_id
			INNER JOIN users u ON o.user_id = u.id
			WHERE o.created_at < '2020-01-01'
				AND o.status = 'cancelled'
				AND u.deleted_at IS NOT NULL
				AND NOT EXISTS (
					SELECT 1 FROM payments p
					WHERE p.order_id = o.id AND p.status = 'completed'
				)`,
	},
	{
		name: "UnionQuery",
		sql: `(SELECT id, name, 'user' AS type, created_at FROM users WHERE status = 'active')
			UNION ALL
			(SELECT id, title AS name, 'product' AS type, created_at FROM products WHERE status = 'published')
			UNION
			(SELECT id, name, 'category' AS type, created_at FROM categories WHERE parent_id IS NULL)
			ORDER BY created_at DESC
			LIMIT 50`,
	},
	{
		name: "CreateTable",
		sql: `CREATE TABLE IF NOT EXISTS order_details (
				id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
				order_id BIGINT UNSIGNED NOT NULL,
				product_id BIGINT UNSIGNED NOT NULL,
				quantity INT UNSIGNED NOT NULL DEFAULT 1,
				unit_price DECIMAL(10, 2) NOT NULL,
				discount DECIMAL(5, 2) DEFAULT 0.00,
				total_price DECIMAL(10, 2) AS (quantity * unit_price * (1 - discount / 100)) STORED,
				notes TEXT,
				created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
				updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
				PRIMARY KEY (id),
				INDEX idx_order_id (order_id),
				INDEX idx_product_id (product_id),
				INDEX idx_created_at (created_at),
				UNIQUE INDEX idx_order_product (order_id, product_id),
				CONSTRAINT fk_order FOREIGN KEY (order_id) REFERENCES orders(id) ON DELETE CASCADE ON UPDATE CASCADE,
				CONSTRAINT fk_product FOREIGN KEY (product_id) REFERENCES products(id) ON DELETE RESTRICT ON UPDATE CASCADE
			) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci
			PARTITION BY RANGE (YEAR(created_at)) (
				PARTITION p2022 VALUES LESS THAN (2023),
				PARTITION p2023 VALUES LESS THAN (2024),
				PARTITION p2024 VALUES LESS THAN (2025),
				PARTITION pmax VALUES LESS THAN MAXVALUE
			)`,
	},
}

// Pre-parsed AST nodes for benchmarking
var parsedStmts = make(map[string]ast.StmtNode)

func init() {
	p := parser.New()
	for _, tc := range benchmarkSQLs {
		stmts, _, err := p.Parse(tc.sql, "", "")
		if err != nil {
			panic("failed to parse SQL " + tc.name + ": " + err.Error())
		}
		if len(stmts) > 0 {
			parsedStmts[tc.name] = stmts[0]
		}
	}
}

// BenchmarkConvertSingleSQL benchmarks individual SQL conversions
func BenchmarkConvertSingleSQL(b *testing.B) {
	for _, tc := range benchmarkSQLs {
		stmt := parsedStmts[tc.name]
		b.Run(tc.name, func(b *testing.B) {
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_ = ConvertTiDBStmtToCustom(stmt)
			}
		})
	}
}

// BenchmarkConvertAllSQL benchmarks converting all SQLs in sequence
func BenchmarkConvertAllSQL(b *testing.B) {
	stmts := make([]ast.StmtNode, 0, len(benchmarkSQLs))
	for _, tc := range benchmarkSQLs {
		stmts = append(stmts, parsedStmts[tc.name])
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, stmt := range stmts {
			_ = ConvertTiDBStmtToCustom(stmt)
		}
	}
}

// BenchmarkConvertComplexSelect specifically benchmarks the most complex SELECT
func BenchmarkConvertComplexSelect(b *testing.B) {
	stmt := parsedStmts["ComplexSelect"]
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ConvertTiDBStmtToCustom(stmt)
	}
}

// BenchmarkConvertSelectWithCTE benchmarks CTE conversion
func BenchmarkConvertSelectWithCTE(b *testing.B) {
	stmt := parsedStmts["SelectWithCTE"]
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ConvertTiDBStmtToCustom(stmt)
	}
}

// BenchmarkConvertSelectWithWindowFunc benchmarks window function conversion
func BenchmarkConvertSelectWithWindowFunc(b *testing.B) {
	stmt := parsedStmts["SelectWithWindowFunc"]
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ConvertTiDBStmtToCustom(stmt)
	}
}

// BenchmarkConvertCreateTable benchmarks DDL conversion
func BenchmarkConvertCreateTable(b *testing.B) {
	stmt := parsedStmts["CreateTable"]
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ConvertTiDBStmtToCustom(stmt)
	}
}

// BenchmarkConvertExpressions benchmarks expression conversion specifically
func BenchmarkConvertExpressions(b *testing.B) {
	// Use the ComplexSelect which has many expressions
	stmt := parsedStmts["ComplexSelect"].(*ast.SelectStmt)

	b.Run("WhereClause", func(b *testing.B) {
		if stmt.Where == nil {
			b.Skip("No WHERE clause")
		}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = ConvertTiDBExprToCustom(stmt.Where)
		}
	})

	b.Run("SelectFields", func(b *testing.B) {
		if stmt.Fields == nil {
			b.Skip("No fields")
		}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			for _, f := range stmt.Fields.Fields {
				if f.Expr != nil {
					_ = ConvertTiDBExprToCustom(f.Expr)
				}
			}
		}
	})
}

// BenchmarkParallelConvert benchmarks parallel conversion
func BenchmarkParallelConvert(b *testing.B) {
	stmt := parsedStmts["ComplexSelect"]

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_ = ConvertTiDBStmtToCustom(stmt)
		}
	})
}
