CREATE DATABASE sql_gunyu_demo CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci;
USE sql_gunyu_demo;

CREATE TABLE customers (
  id INT NOT NULL PRIMARY KEY,
  name VARCHAR(32) NOT NULL,
  region VARCHAR(8) NOT NULL
) ENGINE=InnoDB;

CREATE TABLE orders (
  id INT NOT NULL,
  tenant_id INT NOT NULL,
  customer_id INT NOT NULL,
  status VARCHAR(12) NOT NULL,
  amount DECIMAL(9,2) NOT NULL,
  created_at DATETIME NOT NULL
) ENGINE=InnoDB;

INSERT INTO customers (id, name, region)
WITH RECURSIVE offsets(b) AS (
  SELECT 0 UNION ALL SELECT b + 1 FROM offsets WHERE b < 4
), slots(s) AS (
  SELECT 1 UNION ALL SELECT s + 1 FROM slots WHERE s < 1000
), ids AS (
  SELECT b * 1000 + s AS n FROM offsets CROSS JOIN slots
)
SELECT n, CONCAT('Customer ', LPAD(n, 4, '0')), ELT(1 + MOD(n, 3), 'East', 'West', 'North')
FROM ids ORDER BY n;

INSERT INTO orders (id, tenant_id, customer_id, status, amount, created_at)
WITH RECURSIVE batches(b) AS (
  SELECT 0 UNION ALL SELECT b + 1 FROM batches WHERE b < 119
), slots(s) AS (
  SELECT 1 UNION ALL SELECT s + 1 FROM slots WHERE s < 1000
), ids AS (
  SELECT b * 1000 + s AS n FROM batches CROSS JOIN slots
)
SELECT n,
       IF(n <= 60000, 1001, 1002 + MOD(n, 12)),
       1 + MOD(n, 5000),
       CASE WHEN MOD(n + n DIV 100, 20) < 2 THEN 'PAID'
            WHEN MOD(n + n DIV 100, 20) < 5 THEN 'CANCELLED'
            ELSE 'PENDING' END,
       5 + MOD(n * 37, 20000) / 100,
       TIMESTAMPADD(MINUTE, n * 15, '2025-01-01 00:00:00')
FROM ids ORDER BY n;

ANALYZE TABLE customers, orders;
