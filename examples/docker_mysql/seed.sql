CREATE DATABASE sql_gunyu_demo CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci;
USE sql_gunyu_demo;

CREATE TABLE customers (
  id INT NOT NULL PRIMARY KEY,
  name VARCHAR(32) NOT NULL,
  region VARCHAR(8) NOT NULL
) ENGINE=InnoDB;

CREATE TABLE products (
  id INT NOT NULL PRIMARY KEY,
  sku VARCHAR(24) NOT NULL,
  category VARCHAR(16) NOT NULL,
  price DECIMAL(9,2) NOT NULL,
  is_active TINYINT NOT NULL,
  KEY idx_category (category)
) ENGINE=InnoDB;

CREATE TABLE orders (
  id INT NOT NULL PRIMARY KEY,
  tenant_id INT NOT NULL,
  customer_id INT NOT NULL,
  status VARCHAR(12) NOT NULL,
  amount DECIMAL(9,2) NOT NULL,
  created_at DATETIME NOT NULL
) ENGINE=InnoDB;

CREATE TABLE order_items (
  id INT NOT NULL PRIMARY KEY,
  order_id INT NOT NULL,
  product_id INT NOT NULL,
  quantity INT NOT NULL,
  unit_price DECIMAL(9,2) NOT NULL,
  discount DECIMAL(5,2) NOT NULL,
  coupon_code VARCHAR(16) NULL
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

INSERT INTO products (id, sku, category, price, is_active)
WITH RECURSIVE offsets(b) AS (
  SELECT 0 UNION ALL SELECT b + 1 FROM offsets WHERE b < 1
), slots(s) AS (
  SELECT 1 UNION ALL SELECT s + 1 FROM slots WHERE s < 1000
), ids AS (
  SELECT b * 1000 + s AS n FROM offsets CROSS JOIN slots
)
SELECT n,
       CONCAT('SKU-', LPAD(n, 5, '0')),
       ELT(1 + MOD(n, 8), 'Electronics', 'Books', 'Home', 'Apparel', 'Sports', 'Beauty', 'Toys', 'Office'),
       15.00 + MOD(n * 43, 48000) / 100,
       IF(MOD(n, 7) = 0, 0, 1)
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

INSERT INTO order_items (id, order_id, product_id, quantity, unit_price, discount, coupon_code)
WITH RECURSIVE batches(b) AS (
  SELECT 0 UNION ALL SELECT b + 1 FROM batches WHERE b < 179
), slots(s) AS (
  SELECT 1 UNION ALL SELECT s + 1 FROM slots WHERE s < 1000
), ids AS (
  SELECT b * 1000 + s AS n FROM batches CROSS JOIN slots
)
SELECT n,
       (MOD(n - 1, 108000) DIV 9) * 10 + 1 + MOD(MOD(n - 1, 108000), 9),
       1 + MOD(n * 17, 2000),
       1 + MOD(n, 5),
       15.00 + MOD((1 + MOD(n * 17, 2000)) * 43, 48000) / 100,
       CASE WHEN MOD(n, 5) = 0 THEN 10.00
            WHEN MOD(n, 10) = 1 THEN 5.00
            ELSE 0.00 END,
       CASE WHEN MOD(n, 5) = 0 THEN CONCAT('SAVE', LPAD(1 + MOD(n, 20), 2, '0'))
            ELSE NULL END
FROM ids ORDER BY n;

ANALYZE TABLE customers, products, orders, order_items;
