-- Manual fixture initialization for real DB audit tests.
-- Default target schema: test_gunyu
-- Run manually before tests:
--   mysql -uroot -proot test_gunyu < tests/mysql/bootstrap/init.sql

USE test_gunyu;

SET sql_safe_updates = 0;
SET foreign_key_checks = 0;

DROP TABLE IF EXISTS orders;
DROP TABLE IF EXISTS logs;
DROP TABLE IF EXISTS users;
DROP TABLE IF EXISTS seed_numbers;

CREATE TABLE seed_numbers (
  n INT NOT NULL PRIMARY KEY
) ENGINE=InnoDB;

INSERT INTO seed_numbers (n)
SELECT
  ones.i + 10 * tens.i + 100 * hundreds.i + 1000 * thousands.i + 10000 * ten_thousands.i + 100000 * hundred_thousands.i AS n
FROM
  (SELECT 0 i UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9) ones
  CROSS JOIN (SELECT 0 i UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9) tens
  CROSS JOIN (SELECT 0 i UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9) hundreds
  CROSS JOIN (SELECT 0 i UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9) thousands
  CROSS JOIN (SELECT 0 i UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9) ten_thousands
  CROSS JOIN (SELECT 0 i UNION ALL SELECT 1) hundred_thousands;

CREATE TABLE users (
  id BIGINT NOT NULL PRIMARY KEY,
  name VARCHAR(64) NOT NULL,
  city VARCHAR(64) NOT NULL,
  age INT NOT NULL,
  status TINYINT NOT NULL,
  created_at DATETIME NOT NULL,
  bio VARCHAR(255) NOT NULL,
  INDEX idx_users_status (status),
  INDEX idx_users_created_at (created_at)
) ENGINE=InnoDB;

INSERT INTO users (id, name, city, age, status, created_at, bio)
SELECT
  n + 1 AS id,
  CONCAT('user_', LPAD(n + 1, 6, '0')) AS name,
  CONCAT('city_', LPAD(MOD(n, 1000), 4, '0')) AS city,
  18 + MOD(n, 50) AS age,
  MOD(n, 4) AS status,
  DATE_ADD('2024-01-01 00:00:00', INTERVAL MOD(n, 525600) MINUTE) AS created_at,
  CONCAT('bio_', MOD(n, 100)) AS bio
FROM seed_numbers
WHERE n < 50000;

CREATE TABLE orders (
  id BIGINT NOT NULL PRIMARY KEY,
  user_id BIGINT NOT NULL,
  status VARCHAR(16) NOT NULL,
  amount DECIMAL(12, 2) NOT NULL,
  created_at DATETIME NOT NULL,
  note VARCHAR(255) NOT NULL,
  INDEX idx_orders_user_id (user_id),
  INDEX idx_orders_status_created_at (status, created_at)
) ENGINE=InnoDB;

INSERT INTO orders (id, user_id, status, amount, created_at, note)
SELECT
  n + 1 AS id,
  MOD(n, 50000) + 1 AS user_id,
  CASE MOD(n, 5)
    WHEN 0 THEN 'NEW'
    WHEN 1 THEN 'PAID'
    WHEN 2 THEN 'SHIPPED'
    WHEN 3 THEN 'DONE'
    ELSE 'CANCEL'
  END AS status,
  MOD(n, 100000) / 10.0 AS amount,
  DATE_ADD('2024-01-01 00:00:00', INTERVAL MOD(n, 525600) MINUTE) AS created_at,
  CONCAT('order_note_', MOD(n, 500)) AS note
FROM seed_numbers
WHERE n < 200000;

CREATE TABLE logs (
  id BIGINT NOT NULL PRIMARY KEY,
  user_id BIGINT NOT NULL,
  level VARCHAR(16) NOT NULL,
  log_text VARCHAR(255) NOT NULL,
  created_at DATETIME NOT NULL,
  INDEX idx_logs_user_id (user_id)
) ENGINE=InnoDB;

INSERT INTO logs (id, user_id, level, log_text, created_at)
SELECT
  n + 1 AS id,
  MOD(n, 50000) + 1 AS user_id,
  CASE MOD(n, 4)
    WHEN 0 THEN 'INFO'
    WHEN 1 THEN 'WARN'
    WHEN 2 THEN 'ERROR'
    ELSE 'DEBUG'
  END AS level,
  CONCAT('log_text_', MOD(n, 1000), '_payload') AS log_text,
  DATE_ADD('2024-01-01 00:00:00', INTERVAL MOD(n, 525600) MINUTE) AS created_at
FROM seed_numbers
WHERE n < 200000;

ANALYZE TABLE users, orders, logs;

SELECT 'users' AS table_name, COUNT(*) AS row_count FROM users
UNION ALL
SELECT 'orders' AS table_name, COUNT(*) AS row_count FROM orders
UNION ALL
SELECT 'logs' AS table_name, COUNT(*) AS row_count FROM logs;

SET foreign_key_checks = 1;

