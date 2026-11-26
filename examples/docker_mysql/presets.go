package main

type sqlPreset struct {
	ID      string
	Level   int
	TierEN  string
	TierZH  string
	TitleEN string
	TitleZH string
	NoteEN  string
	NoteZH  string
	SQL     string
}

type presetGroup struct {
	TierEN  string
	TierZH  string
	Presets []sqlPreset
}

const defaultPresetID = "recent-paid-orders"

const defaultSQL = `SELECT *
FROM orders
WHERE tenant_id = 1001
  AND status = 'PAID'
  AND DATE(created_at) >= '2026-04-01'
ORDER BY created_at DESC
LIMIT 20;`

const lookupSQL = `SELECT name, region
FROM customers
WHERE id = 2000;`

var sqlPresets = []sqlPreset{
	{
		ID:      "customer-pk-lookup",
		Level:   1,
		TierEN:  "1. Basic queries",
		TierZH:  "1. 基础查询",
		TitleEN: "Customer primary key lookup",
		TitleZH: "客户主键点查",
		NoteEN:  "Point lookup using the existing PRIMARY key; baseline query with no index recommendation.",
		NoteZH:  "直接命中 customers 主键索引的等值点查，作为无需新建索引的健康基线。",
		SQL:     lookupSQL,
	},
	{
		ID:      "product-category-filter",
		Level:   2,
		TierEN:  "1. Basic queries",
		TierZH:  "1. 基础查询",
		TitleEN: "Active products by category",
		TitleZH: "商品类目上架筛选",
		NoteEN:  "Uses existing idx_category on products while filtering is_active and sorting by price.",
		NoteZH:  "在已有单列索引 idx_category 上叠加状态过滤与价格排序，观察联合索引评估。",
		SQL: `SELECT id, sku, price
FROM products
WHERE category = 'Electronics'
  AND is_active = 1
ORDER BY price ASC
LIMIT 20;`,
	},
	{
		ID:      "orders-unfiltered-scan",
		Level:   3,
		TierEN:  "1. Basic queries",
		TierZH:  "1. 基础查询",
		TitleEN: "Unfiltered orders full scan",
		TitleZH: "订单无条件全表扫描",
		NoteEN:  "Flags SELECT * and a missing WHERE clause alongside a full scan on orders.",
		NoteZH:  "触发 SELECT *、缺少 WHERE 条件等基础静态规则，并对 orders 执行全表扫描。",
		SQL: `SELECT *
FROM orders
LIMIT 50;`,
	},
	{
		ID:      defaultPresetID,
		Level:   4,
		TierEN:  "2. Single-table filters & indexes",
		TierZH:  "2. 单表过滤与索引",
		TitleEN: "Recent paid orders (default)",
		TitleZH: "近期已支付订单（默认）",
		NoteEN:  "Flags SELECT * and DATE(created_at) in WHERE, and recommends a composite index on orders.",
		NoteZH:  "默认示例：同时检出 SELECT * 与 WHERE 列函数 DATE(created_at)，并推荐 orders 复合索引。",
		SQL:     defaultSQL,
	},
	{
		ID:      "orders-sargable-range",
		Level:   5,
		TierEN:  "2. Single-table filters & indexes",
		TierZH:  "2. 单表过滤与索引",
		TitleEN: "Sargable time range & sort",
		TitleZH: "可下推时间范围与排序",
		NoteEN:  "Replaces SELECT * and DATE(created_at) with a sargable range so one composite index serves filter and sort.",
		NoteZH:  "去掉 SELECT * 与列函数包装，展示等值 + 范围 + 排序由同一复合索引服务的收益。",
		SQL: `SELECT id, customer_id, amount, created_at
FROM orders
WHERE tenant_id = 1001
  AND status = 'PAID'
  AND created_at >= '2026-04-01 00:00:00'
ORDER BY created_at DESC
LIMIT 20;`,
	},
	{
		ID:      "products-non-sargable-predicates",
		Level:   6,
		TierEN:  "2. Single-table filters & indexes",
		TierZH:  "2. 单表过滤与索引",
		TitleEN: "Leading wildcard & non-sargable filter",
		TitleZH: "前导通配符与表达式过滤",
		NoteEN:  "Demonstrates static rules for leading-wildcard LIKE, negative != comparison, and arithmetic on a column.",
		NoteZH:  "集中展示左模糊 LIKE '%...'、反向 != 条件以及列运算导致的索引失效告警。",
		SQL: `SELECT id, sku, category, price
FROM products
WHERE sku LIKE '%0042'
  AND category != 'Office'
  AND price * 0.9 >= 100;`,
	},
	{
		ID:      "orders-deep-pagination",
		Level:   7,
		TierEN:  "2. Single-table filters & indexes",
		TierZH:  "2. 单表过滤与索引",
		TitleEN: "Multi-status IN with deep OFFSET",
		TitleZH: "多状态 IN 过滤与深分页",
		NoteEN:  "Combines IN, a range filter, and deep OFFSET pagination on orders to highlight scan and sort work.",
		NoteZH:  "组合 IN 条件、金额范围过滤与 OFFSET 5000 深分页，体现大偏移量的扫描与排序成本。",
		SQL: `SELECT id, customer_id, status, amount, created_at
FROM orders
WHERE tenant_id = 1001
  AND status IN ('PAID', 'PENDING')
  AND amount >= 100
ORDER BY created_at DESC
LIMIT 20 OFFSET 5000;`,
	},
	{
		ID:      "orders-group-by-status",
		Level:   8,
		TierEN:  "3. Aggregation & sorting",
		TierZH:  "3. 聚合与排序",
		TitleEN: "Tenant order summary by status",
		TitleZH: "租户订单按状态分组统计",
		NoteEN:  "Filtered single-table GROUP BY on orders with aggregate ordering.",
		NoteZH:  "在 orders 上按租户和时间范围过滤后分组聚合，评估过滤与分组索引收益。",
		SQL: `SELECT status,
       COUNT(*) AS order_count,
       SUM(amount) AS total_amount
FROM orders
WHERE tenant_id = 1001
  AND created_at >= '2026-01-01 00:00:00'
GROUP BY status
ORDER BY total_amount DESC;`,
	},
	{
		ID:      "order-items-product-revenue",
		Level:   9,
		TierEN:  "3. Aggregation & sorting",
		TierZH:  "3. 聚合与排序",
		TitleEN: "Discounted product revenue top-N",
		TitleZH: "折扣商品营收聚合 Top 20",
		NoteEN:  "Aggregates discounted order_items rows by product_id with top-N revenue sorting where no secondary index exists.",
		NoteZH:  "对 18 万行无二级索引的 order_items 过滤折扣明细后按商品聚合，并取营收 Top 20。",
		SQL: `SELECT product_id,
       SUM(quantity) AS units_sold,
       SUM(quantity * unit_price - discount) AS net_revenue
FROM order_items
WHERE discount = 10.00
GROUP BY product_id
ORDER BY net_revenue DESC
LIMIT 20;`,
	},
	{
		ID:      "orders-mixed-sort-expression",
		Level:   10,
		TierEN:  "3. Aggregation & sorting",
		TierZH:  "3. 聚合与排序",
		TitleEN: "Mixed-direction & expression ORDER BY",
		TitleZH: "混合方向与表达式排序",
		NoteEN:  "Triggers ORDER BY expression and mixed-direction diagnostics alongside filesort cost modeling.",
		NoteZH:  "触发 ORDER BY 混合升降序与函数表达式排序诊断，同时评估文件排序成本。",
		SQL: `SELECT id, status, amount, created_at
FROM orders
WHERE tenant_id = 1001
ORDER BY status ASC, amount DESC, YEAR(created_at) DESC
LIMIT 30;`,
	},
	{
		ID:      "join-orders-customers",
		Level:   11,
		TierEN:  "4. Multi-table JOINs",
		TierZH:  "4. 多表关联 JOIN",
		TitleEN: "2-table JOIN: orders & customers",
		TitleZH: "两表关联：订单与客户",
		NoteEN:  "Joins orders (no secondary indexes) with customers (PK id); evaluates join order and composite index candidates.",
		NoteZH:  "关联无二级索引的 orders 与主键表 customers，比较连接顺序与复合索引候选方案。",
		SQL: `SELECT o.id, c.name, c.region, o.amount, o.created_at
FROM orders o
INNER JOIN customers c ON o.customer_id = c.id
WHERE o.tenant_id = 1001
  AND o.status = 'PAID'
  AND c.region = 'East'
ORDER BY o.created_at DESC
LIMIT 20;`,
	},
	{
		ID:      "join-three-tables-electronics",
		Level:   12,
		TierEN:  "4. Multi-table JOINs",
		TierZH:  "4. 多表关联 JOIN",
		TitleEN: "3-table JOIN: orders, items & products",
		TitleZH: "三表关联：订单、明细与商品",
		NoteEN:  "Highlights missing join-key indexes on order_items, join buffer usage, and multi-table index designs.",
		NoteZH:  "暴露 order_items 连接列缺失索引与 Join Buffer/Hash Join，生成多表联合索引建议。",
		SQL: `SELECT o.id AS order_id,
       p.sku,
       oi.quantity,
       oi.unit_price,
       o.created_at
FROM orders o
INNER JOIN order_items oi ON oi.order_id = o.id
INNER JOIN products p ON p.id = oi.product_id
WHERE o.tenant_id = 1001
  AND o.status = 'PAID'
  AND p.category = 'Electronics'
ORDER BY o.created_at DESC
LIMIT 30;`,
	},
	{
		ID:      "join-four-tables-analytics",
		Level:   13,
		TierEN:  "4. Multi-table JOINs",
		TierZH:  "4. 多表关联 JOIN",
		TitleEN: "4-table JOIN with cross-table GROUP BY",
		TitleZH: "四表关联跨表分组报表",
		NoteEN:  "Joins all four tables with cross-table GROUP BY, aggregation, and whole-query multi-index cost comparison.",
		NoteZH:  "串联全部四张表进行跨表分组与营收汇总，展示跨表 GROUP BY 临时表与多表联合索引成本评估。",
		SQL: `SELECT c.region,
       p.category,
       COUNT(*) AS item_lines,
       SUM(oi.quantity * oi.unit_price - oi.discount) AS net_revenue
FROM customers c
INNER JOIN orders o ON o.customer_id = c.id
INNER JOIN order_items oi ON oi.order_id = o.id
INNER JOIN products p ON p.id = oi.product_id
WHERE o.tenant_id = 1001
  AND o.status = 'PAID'
  AND p.is_active = 1
GROUP BY c.region, p.category
ORDER BY net_revenue DESC;`,
	},
	{
		ID:      "correlated-exists-electronics",
		Level:   14,
		TierEN:  "5. Subqueries & anti-joins",
		TierZH:  "5. 子查询与反连接",
		TitleEN: "Correlated EXISTS semi-join",
		TitleZH: "关联 EXISTS 半连接",
		NoteEN:  "Checks whether paid orders contain high-value Electronics items; exercises semi-join lookup indexing.",
		NoteZH:  "通过关联 EXISTS 判断已支付订单是否包含高价电子产品明细，展示半连接子查询索引评估。",
		SQL: `SELECT o.id, o.customer_id, o.amount, o.created_at
FROM orders o
WHERE o.tenant_id = 1001
  AND o.status = 'PAID'
  AND EXISTS (
    SELECT 1
    FROM order_items oi
    INNER JOIN products p ON p.id = oi.product_id
    WHERE oi.order_id = o.id
      AND p.category = 'Electronics'
      AND oi.unit_price >= 200
  )
ORDER BY o.created_at DESC
LIMIT 25;`,
	},
	{
		ID:      "anti-join-orders-without-items",
		Level:   15,
		TierEN:  "5. Subqueries & anti-joins",
		TierZH:  "5. 子查询与反连接",
		TitleEN: "NOT EXISTS anti-join (orders without items)",
		TitleZH: "NOT EXISTS 反连接（无明细订单）",
		NoteEN:  "Finds pending orders with zero line items (~10% of orders) and evaluates anti-join probe indexes.",
		NoteZH:  "查找尚无订单明细的待支付订单（约占订单总数 10%），评估反连接探针与外层过滤索引。",
		SQL: `SELECT o.id, o.customer_id, o.status, o.amount, o.created_at
FROM orders o
WHERE o.tenant_id = 1001
  AND o.status = 'PENDING'
  AND NOT EXISTS (
    SELECT 1
    FROM order_items oi
    WHERE oi.order_id = o.id
  )
ORDER BY o.created_at DESC
LIMIT 30;`,
	},
	{
		ID:      "nullable-not-in-and-scalar-subquery",
		Level:   16,
		TierEN:  "5. Subqueries & anti-joins",
		TierZH:  "5. 子查询与反连接",
		TitleEN: "Nullable NOT IN & scalar subquery",
		TitleZH: "可空列 NOT IN 与标量子查询",
		NoteEN:  "Uses NOT IN on nullable coupon_code together with a correlated scalar subquery in SELECT.",
		NoteZH:  "在可空列 coupon_code 上使用 NOT IN 子查询并叠加 SELECT 关联标量子查询，演示语义与性能风险。",
		SQL: `SELECT oi.id,
       oi.order_id,
       oi.product_id,
       oi.coupon_code,
       (
         SELECT MAX(o.created_at)
         FROM orders o
         WHERE o.id = oi.order_id
       ) AS order_time
FROM order_items oi
WHERE oi.quantity >= 3
  AND oi.coupon_code NOT IN (
    SELECT oi2.coupon_code
    FROM order_items oi2
    WHERE oi2.discount = 10.00
  )
LIMIT 20;`,
	},
	{
		ID:      "cte-window-top-customers",
		Level:   17,
		TierEN:  "6. CTEs, window functions & UNION",
		TierZH:  "6. CTE、窗口函数与集合运算",
		TitleEN: "CTE + Window Function Top-N per region",
		TitleZH: "CTE + 窗口函数分地区 Top-N",
		NoteEN:  "Two-stage CTE with ROW_NUMBER() OVER (PARTITION BY region) ranking top 3 spenders per region.",
		NoteZH:  "两段式 CTE 结合 ROW_NUMBER() OVER (PARTITION BY region) 计算各地区消费额 Top 3 客户。",
		SQL: `WITH customer_spend AS (
  SELECT c.id AS customer_id,
         c.name,
         c.region,
         COUNT(*) AS order_count,
         SUM(o.amount) AS total_spend
  FROM customers c
  INNER JOIN orders o ON o.customer_id = c.id
  WHERE o.tenant_id = 1001
    AND o.status = 'PAID'
  GROUP BY c.id, c.name, c.region
),
ranked_customers AS (
  SELECT customer_id,
         name,
         region,
         order_count,
         total_spend,
         ROW_NUMBER() OVER (
           PARTITION BY region
           ORDER BY total_spend DESC
         ) AS region_rank
  FROM customer_spend
)
SELECT region, region_rank, name, order_count, total_spend
FROM ranked_customers
WHERE region_rank <= 3
ORDER BY region ASC, region_rank ASC;`,
	},
	{
		ID:      "multi-cte-union-funnel",
		Level:   18,
		TierEN:  "6. CTEs, window functions & UNION",
		TierZH:  "6. CTE、窗口函数与集合运算",
		TitleEN: "Multi-CTE + 4-table UNION analysis",
		TitleZH: "多 CTE + 四表 UNION 综合分析",
		NoteEN:  "Combines two CTEs spanning all four tables with UNION deduplication and final top-N sorting.",
		NoteZH:  "使用两个 CTE 分别聚合高额订单与用券电子产品订单，再经 UNION 去重合并与全局排序分页。",
		SQL: `WITH high_value_orders AS (
  SELECT o.id AS order_id,
         c.region,
         'HIGH_VALUE' AS segment,
         o.amount AS metric_value,
         o.created_at
  FROM orders o
  INNER JOIN customers c ON c.id = o.customer_id
  WHERE o.tenant_id = 1001
    AND o.status = 'PAID'
    AND o.amount >= 180
),
promo_electronics AS (
  SELECT o.id AS order_id,
         c.region,
         'PROMO_ELECTRONICS' AS segment,
         SUM(oi.quantity * oi.unit_price - oi.discount) AS metric_value,
         o.created_at
  FROM orders o
  INNER JOIN customers c ON c.id = o.customer_id
  INNER JOIN order_items oi ON oi.order_id = o.id
  INNER JOIN products p ON p.id = oi.product_id
  WHERE o.tenant_id = 1001
    AND o.status = 'PAID'
    AND p.category = 'Electronics'
    AND oi.coupon_code IS NOT NULL
  GROUP BY o.id, c.region, o.created_at
)
SELECT order_id, region, segment, metric_value, created_at
FROM high_value_orders
UNION
SELECT order_id, region, segment, metric_value, created_at
FROM promo_electronics
ORDER BY created_at DESC
LIMIT 30;`,
	},
}

func presetGroups() []presetGroup {
	var groups []presetGroup
	for _, preset := range sqlPresets {
		if len(groups) == 0 || groups[len(groups)-1].TierEN != preset.TierEN {
			groups = append(groups, presetGroup{
				TierEN: preset.TierEN,
				TierZH: preset.TierZH,
			})
		}
		last := &groups[len(groups)-1]
		last.Presets = append(last.Presets, preset)
	}
	return groups
}
