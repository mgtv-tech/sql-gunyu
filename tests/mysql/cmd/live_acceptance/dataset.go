package main

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var TargetDatabase = "sql_gunyu_test_release"

var allTables = []string{
	"order_item",
	"payment",
	"orders",
	"customer",
	"tenant",
	"product",
	"wide_note",
	"empty_audit",
	"null_email",
	"charset_a",
	"charset_b",
	"stale_orders",
	"seed_numbers",
}

func GetDatabaseObjects(db *sql.DB) ([]string, error) {
	rows, err := db.Query("SELECT table_name FROM information_schema.tables WHERE table_schema = ? ORDER BY table_name", TargetDatabase)
	if err != nil {
		return nil, fmt.Errorf("query information_schema: %w", err)
	}
	defer rows.Close()

	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		tables = append(tables, name)
	}
	return tables, rows.Err()
}

func CleanupDatasets(db *sql.DB) error {
	var failures []error
	for _, tbl := range allTables {
		if _, err := db.Exec(fmt.Sprintf("DROP TABLE IF EXISTS `%s`.`%s`", TargetDatabase, tbl)); err != nil {
			failures = append(failures, fmt.Errorf("drop fixture table %s: %w", tbl, err))
		}
	}
	remaining, err := GetDatabaseObjects(db)
	if err != nil {
		return errors.Join(append(failures, err)...)
	}
	if len(remaining) > 0 {
		failures = append(failures, fmt.Errorf("cleanup incomplete: %d remaining tables", len(remaining)))
	}
	return errors.Join(failures...)
}

func InitDatasets(db *sql.DB) error {
	start := time.Now()
	// Check if tables already exist and have data (user requested retention during testing)
	existing, err := GetDatabaseObjects(db)
	if err == nil && len(existing) >= 10 {
		var count int64
		err = db.QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM `%s`.`orders`", TargetDatabase)).Scan(&count)
		if err == nil && count >= 100000 {
			fmt.Printf("Datasets already initialized (%d tables, %d orders rows), retaining existing tables.\n", len(existing), count)
			return nil
		}
	}
	// Rebuild clean datasets if missing or incomplete
	for _, tbl := range allTables {
		_, _ = db.Exec(fmt.Sprintf("DROP TABLE IF EXISTS `%s`.`%s`", TargetDatabase, tbl))
	}

	statements := []string{
		fmt.Sprintf("USE `%s`", TargetDatabase),
		`CREATE TABLE seed_numbers (
			n INT NOT NULL PRIMARY KEY
		) ENGINE=InnoDB`,
		`INSERT INTO seed_numbers (n)
		SELECT
			ones.i + 10 * tens.i + 100 * hundreds.i + 1000 * thousands.i + 10000 * ten_thousands.i AS n
		FROM
			(SELECT 0 i UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9) ones
			CROSS JOIN (SELECT 0 i UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9) tens
			CROSS JOIN (SELECT 0 i UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9) hundreds
			CROSS JOIN (SELECT 0 i UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9) thousands
			CROSS JOIN (SELECT 0 i UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9) ten_thousands`,
		`CREATE TABLE tenant (
			id BIGINT NOT NULL PRIMARY KEY,
			name VARCHAR(64) NOT NULL,
			region VARCHAR(32) NOT NULL
		) ENGINE=InnoDB`,
		`INSERT INTO tenant (id, name, region)
		SELECT n + 1, CONCAT('tenant_', n + 1), IF(MOD(n, 2) = 0, 'ap-east-1', 'us-west-1')
		FROM seed_numbers WHERE n < 50`,
		`CREATE TABLE customer (
			id BIGINT NOT NULL PRIMARY KEY,
			tenant_id BIGINT NOT NULL,
			email VARCHAR(128),
			status VARCHAR(32) NOT NULL,
			created_at DATETIME NOT NULL,
			note VARCHAR(255),
			INDEX idx_customer_tenant (tenant_id)
		) ENGINE=InnoDB`,
		`INSERT INTO customer (id, tenant_id, email, status, created_at, note)
		SELECT
			n + 1,
			MOD(n, 50) + 1,
			CONCAT('user_', n + 1, '@example.com'),
			CASE
				WHEN n < 99000 THEN 'active'
				WHEN n < 99800 THEN 'paid'
				WHEN n < 99950 THEN 'pending'
				ELSE 'vip'
			END,
			DATE_ADD('2024-01-01 00:00:00', INTERVAL MOD(n, 525600) MINUTE),
			CONCAT('note_', n + 1)
		FROM seed_numbers`,
		`CREATE TABLE orders (
			id BIGINT NOT NULL PRIMARY KEY,
			tenant_id BIGINT NOT NULL,
			customer_id BIGINT NOT NULL,
			status VARCHAR(32) NOT NULL,
			amount DECIMAL(10,2) NOT NULL,
			created_at DATETIME NOT NULL,
			INDEX idx_orders_status (status)
		) ENGINE=InnoDB`,
		`INSERT INTO orders (id, tenant_id, customer_id, status, amount, created_at)
		SELECT
			n + 1,
			MOD(n, 50) + 1,
			MOD(n, 100000) + 1,
			CASE
				WHEN MOD(n, 100) < 95 THEN 'completed'
				WHEN MOD(n, 100) < 99 THEN 'paid'
				ELSE 'pending'
			END,
			ROUND(10.0 + MOD(n, 490) + (MOD(n, 100) * 0.01), 2),
			DATE_ADD('2024-01-01 00:00:00', INTERVAL MOD(n, 525600) MINUTE)
		FROM seed_numbers`,
		`CREATE TABLE order_item (
			id BIGINT NOT NULL PRIMARY KEY,
			order_id BIGINT NOT NULL,
			sku VARCHAR(64) NOT NULL,
			qty INT NOT NULL,
			price DECIMAL(10,2) NOT NULL,
			INDEX idx_item_order (order_id)
		) ENGINE=InnoDB`,
		`INSERT INTO order_item (id, order_id, sku, qty, price)
		SELECT
			n + 1,
			n + 1,
			CONCAT('sku-', MOD(n, 1000) + 1),
			MOD(n, 5) + 1,
			ROUND(5.0 + MOD(n, 100) * 0.5, 2)
		FROM seed_numbers`,
		`CREATE TABLE payment (
			id BIGINT NOT NULL PRIMARY KEY,
			order_id BIGINT NOT NULL,
			method VARCHAR(32) NOT NULL,
			paid_at DATETIME NOT NULL,
			INDEX idx_payment_order (order_id)
		) ENGINE=InnoDB`,
		`INSERT INTO payment (id, order_id, method, paid_at)
		SELECT
			n + 1,
			n + 1,
			CASE MOD(n, 4)
				WHEN 0 THEN 'credit_card'
				WHEN 1 THEN 'alipay'
				WHEN 2 THEN 'wechat'
				ELSE 'paypal'
			END,
			DATE_ADD('2024-01-01 00:10:00', INTERVAL MOD(n, 525600) MINUTE)
		FROM seed_numbers WHERE n < 50000`,
		`CREATE TABLE product (
			id BIGINT NOT NULL PRIMARY KEY,
			sku VARCHAR(64) NOT NULL,
			category VARCHAR(64) NOT NULL,
			attrs JSON,
			INDEX idx_product_sku (sku)
		) ENGINE=InnoDB`,
		`INSERT INTO product (id, sku, category, attrs)
		SELECT
			n + 1,
			CONCAT('sku-', n + 1),
			CONCAT('category-', MOD(n, 20) + 1),
			JSON_OBJECT('weight', MOD(n, 500) + 10, 'color', 'blue')
		FROM seed_numbers WHERE n < 1000`,
		`CREATE TABLE wide_note (
			id BIGINT NOT NULL PRIMARY KEY,
			body VARCHAR(1000)
		) ENGINE=InnoDB`,
		`INSERT INTO wide_note (id, body)
		SELECT
			n + 1,
			REPEAT(CONCAT('long_body_text_sample_string_', n + 1, '_'), 20)
		FROM seed_numbers WHERE n < 50`,
		`CREATE TABLE empty_audit (
			id BIGINT NOT NULL PRIMARY KEY,
			action VARCHAR(64)
		) ENGINE=InnoDB`,
		`CREATE TABLE null_email (
			id BIGINT NOT NULL PRIMARY KEY,
			email VARCHAR(128)
		) ENGINE=InnoDB`,
		`INSERT INTO null_email (id, email)
		SELECT n + 1, NULL FROM seed_numbers WHERE n < 50`,
		`CREATE TABLE charset_a (
			id BIGINT NOT NULL PRIMARY KEY,
			name VARCHAR(64) NOT NULL
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`,
		`INSERT INTO charset_a (id, name)
		SELECT n + 1, CONCAT('name_a_', n + 1) FROM seed_numbers WHERE n < 50`,
		`CREATE TABLE charset_b (
			id BIGINT NOT NULL PRIMARY KEY,
			name VARCHAR(64) NOT NULL
		) ENGINE=InnoDB DEFAULT CHARSET=latin1`,
		`INSERT INTO charset_b (id, name)
		SELECT n + 1, CONCAT('name_b_', n + 1) FROM seed_numbers WHERE n < 50`,
		`CREATE TABLE stale_orders (
			id BIGINT NOT NULL PRIMARY KEY,
			tenant_id BIGINT NOT NULL,
			customer_id BIGINT NOT NULL,
			status VARCHAR(32) NOT NULL,
			amount DECIMAL(10,2) NOT NULL,
			created_at DATETIME NOT NULL
		) ENGINE=InnoDB`,
		`INSERT INTO stale_orders (id, tenant_id, customer_id, status, amount, created_at)
		SELECT
			n + 1,
			MOD(n, 50) + 1,
			MOD(n, 1000) + 1,
			'paid',
			50.00,
			DATE_ADD('2024-01-01 00:00:00', INTERVAL n MINUTE)
		FROM seed_numbers WHERE n < 1000`,
		`DROP TABLE seed_numbers`,
		`ANALYZE TABLE tenant, customer, orders, order_item, payment, product, wide_note, null_email, charset_a, charset_b`,
	}

	for _, stmt := range statements {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" {
			continue
		}
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("exec statement failed: %q: %w", stmt, err)
		}
	}
	fmt.Printf("Datasets initialized in %v\n", time.Since(start))
	return nil
}
