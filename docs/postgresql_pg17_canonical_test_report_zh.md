# PostgreSQL 17 Canonical 真实索引复测报告

本报告由 PG17 全量真实索引矩阵生成。PostgreSQL 版本为 `17.10 (Debian 17.10-1.pgdg13+1)`，内部模型为 `SQL_GUNYU_POSTGRESQL_INTERNAL` / `pg-cost-v4`。成本均为规划成本单位，不是执行时间；测试只执行不带 `ANALYZE` 的 EXPLAIN，不执行 workload DML。

## 测试流程

1. 在独立的 `sql_gunyu_canonical_real_index` schema 中创建固定数据，关闭 fixture 表 autovacuum，并执行受控 ANALYZE，避免采集过程中 catalog 漂移。
2. 对每个 case 执行 `EXPLAIN (FORMAT JSON)`，取得优化前 PostgreSQL 完整计划和 total cost。
3. 收集同一时点的 catalog、统计信息和 planner settings，让内部模型重放该计划并估算优化前成本。
4. 对每个候选索引逐个执行真实 `CREATE INDEX`，校验 catalog 后再次执行 PostgreSQL EXPLAIN。
5. 索引仍存在时重新收集 index/table metadata 和 statistics，让内部模型重放优化后的 PostgreSQL 计划并估算优化后成本。
6. 比较两阶段的成本相对差异 `abs(internal-pg)/abs(pg)*100%`，并比较完整 operator/relation/index/order 树；随后删除索引并确认无残留。

> “计划一致”表示内部成本模型对该 PostgreSQL 计划的结构化重放与 PG operator tree 一致；内部模型当前不是独立的 PostgreSQL 查询优化器，因此该字段不代表它独立搜索出了相同计划。

## 结果摘要

| 指标 | 结果 |
|---|---:|
| Canonical cases | 112 / 112 |
| 优化前内部成本可估算 | 101 / 112 |
| 优化前计划一致 | 109 / 112 |
| 真实创建并删除候选索引 | 53 / 53 |
| 优化后物理统计重放可估算 | 51 / 53 |
| 优化后计划一致 | 51 / 53 |
| 优化后成本差异不超过 30% | 51 / 51 |

## 每个 case 的优化前后结果

`不适用（未声明候选索引）` 表示诊断型或边界 case 没有优化后阶段；`N/A (状态码)` 只表示内部模型因缺少统计或未建模算子而拒绝估算。多候选 case 每次只创建一个索引，因此每个候选各占一行。

| Case | 测试内容 | 候选索引 | 优化前 PG cost | 优化前 internal cost | 优化前差异 | 优化前计划 | 优化后 PG cost | 优化后 internal cost | 优化后差异 | 优化后计划 |
|---|---|---|---:|---:|---:|---|---:|---:|---:|---|
| PG-A1-01 | Plain aggregate | `idx_pg_a1_01_tenant` | 3252.510000 | 3252.510000 | 0.00% | 一致 | 1709.160000 | 1905.439656 | 11.48% | 一致 |
| PG-A1-02 | Group aggregate with sort | `idx_pg_a1_02_tenant_account` | 3314.280000 | 3314.276143 | 0.00% | 一致 | 1774.930000 | 1971.205800 | 11.06% | 一致 |
| PG-A1-03 | Hash aggregate in work_mem | `idx_pg_a1_03_tenant` | 3255.020000 | 3255.020000 | 0.00% | 一致 | 1723.790000 | 1919.949656 | 11.38% | 一致 |
| PG-A1-04 | Hash aggregate spill risk | — | 3500.200000 | 3500.200000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-C1-01 | Inlined single-use CTE | `idx_pg_c1_01_tenant` | 3250.000000 | 3250.000000 | 0.00% | 一致 | 1718.770000 | 1914.929656 | 11.41% | 一致 |
| PG-C1-02 | Materialized shared CTE | `idx_pg_c1_02_tenant` | 3307.510000 | 3307.510000 | 0.00% | 不一致（见明细） | 1780.280000 | 1976.439656 | 11.02% | 不一致（见明细） |
| PG-C1-03 | Not materialized CTE | `idx_pg_c1_03_tenant` | 3250.000000 | 3250.000000 | 0.00% | 一致 | 1718.770000 | 1914.929656 | 11.41% | 一致 |
| PG-C2-01 | Recursive CTE with bounded growth | — | 3.350000 | N/A (NOT_EVALUABLE_OPERATOR) | N/A | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-DIST-01 | Distinct on with deterministic ordering | `idx_pg_dist_01_account_created_id` | 13855.820000 | 11804.820237 | 14.80% | 一致 | 11708.660000 | 11707.400708 | 0.01% | 一致 |
| PG-DML-01 | Bounded update lookup | `idx_pg_dml_01_tenant_id` | 3500.000000 | 3250.000000 | 7.14% | 一致 | 8.440000 | 8.435000 | 0.06% | 一致 |
| PG-DML-02 | Bounded delete lookup | `idx_pg_dml_02_tenant_id` | 3500.000000 | 3250.000000 | 7.14% | 一致 | 8.440000 | 8.435000 | 0.06% | 一致 |
| PG-DML-03 | Insert select write amplification | `idx_pg_dml_03_created` | 3250.000000 | 3250.000000 | 0.00% | 一致 | 3250.000000 | 3250.000000 | 0.00% | 一致 |
| PG-DML-04 | Candidate index adds write cost | `idx_pg_dml_04_tenant_status` | 0.010000 | 0.010000 | 0.00% | 一致 | 0.010000 | 0.010000 | 0.00% | 一致 |
| PG-DML-05 | Update from multiple source matches | — | 3413.500000 | 3291.000000 | 3.59% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-DML-06 | Delete using | `idx_pg_dml_06_account` | 3623.250000 | 3524.500000 | 2.73% | 一致 | 3623.250000 | 3524.500000 | 2.73% | 一致 |
| PG-DML-07 | Insert on conflict do update | — | 0.010000 | 0.010000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-J1-01 | Parameterized lookup nested loop | `idx_pg_j1_01_account` | 3603.250000 | 3478.500000 | 3.46% | 一致 | 3603.250000 | 3478.500000 | 3.46% | 一致 |
| PG-J1-02 | Join lookup plus composite inner filter | `idx_pg_j1_02_account_status` | 3776.250000 | 3676.500000 | 2.64% | 一致 | 3301.940000 | 3813.395653 | 15.49% | 一致 |
| PG-J2-01 | Three-table join reorder | `idx_pg_j2_01_tenant` | 3619.010000 | 3481.765000 | 3.79% | 一致 | 3491.900000 | 3363.025000 | 3.69% | 一致 |
| PG-J2-01 | Three-table join reorder | `idx_pg_j2_01_account` | 3619.010000 | 3481.765000 | 3.79% | 一致 | 374.190000 | 376.695000 | 0.67% | 一致 |
| PG-J3-01 | Hash join over two scans | `idx_pg_j3_01_account` | 4861.250000 | 4812.717794 | 1.00% | 一致 | 4861.250000 | 4812.717794 | 1.00% | 一致 |
| PG-J3-02 | Merge join with ordered inputs | `idx_pg_j3_02_account_id` | 13246.820000 | 13146.820237 | 0.75% | 一致 | 13246.820000 | 13146.820237 | 0.75% | 一致 |
| PG-J3-03 | Nested loop versus hash join crossover | `idx_pg_j3_03_account` | 3603.140000 | 3478.385000 | 3.46% | 一致 | 3603.140000 | 3478.385000 | 3.46% | 一致 |
| PG-J4-01 | Left join preserved rows | `idx_pg_j4_01_account_status` | 4667.000000 | 4592.000000 | 1.61% | 一致 | 4667.000000 | 4592.000000 | 1.61% | 一致 |
| PG-J4-02 | Right join preserved rows | `idx_pg_j4_02_id` | 4692.000000 | 4592.000000 | 2.13% | 一致 | 4692.000000 | 4592.000000 | 2.13% | 一致 |
| PG-J4-03 | Full join preserved rows | — | 4692.000000 | 4592.000000 | 2.13% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-J5-01 | Non-equi join | — | 15003217.000000 | 15003217.000000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-J6-01 | Memoize parameterized lookup | `idx_pg_j6_01_id` | 4692.000000 | 4592.000000 | 2.13% | 一致 | 4692.000000 | 4592.000000 | 2.13% | 一致 |
| PG-LOCK-01 | Select for update retains LockRows | `idx_pg_lock_01_tenant` | 3260.000000 | 3260.000000 | 0.00% | 一致 | 1728.770000 | 1924.929656 | 11.35% | 一致 |
| PG-O1-01 | Union all | `idx_pg_o1_01_tenant` | 6510.000000 | 6500.000000 | 0.15% | 一致 | 2922.940000 | 3114.929656 | 6.57% | 一致 |
| PG-O1-02 | Union distinct blocking deduplication | `idx_pg_o1_02_tenant` | 6535.000000 | 6530.000000 | 0.08% | 一致 | 3472.550000 | 3859.859313 | 11.15% | 一致 |
| PG-O1-03 | Intersect and except | — | 7917.500000 | 7512.500000 | 5.12% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-PAR-01 | Parallel sequential scan and gather | `idx_pg_par_01_tenant` | 3779.010000 | 3779.010000 | 0.00% | 一致 | 1383.200000 | 1327.510000 | 4.03% | 一致 |
| PG-PAR-02 | Gather merge | `idx_pg_par_02_created_id` | 24803.140000 | 21383.640474 | 13.79% | 一致 | 11188.340000 | 11188.283887 | 0.00% | 一致 |
| PG-PART-01 | Range partition pruning | `idx_pg_part_01_created` | 2152.120000 | 2138.000000 | 0.66% | 一致 | 357.260000 | N/A (NOT_EVALUABLE_OPERATOR) | N/A | 一致 |
| PG-PART-02 | Runtime parameterized partition pruning | — | 3516.270000 | 2891.512500 | 17.77% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-PART-03 | Append across selected partitions | `idx_pg_part_03_created` | 4623.580000 | 4457.946272 | 3.58% | 一致 | 2461.540000 | N/A (NOT_EVALUABLE_STATS) | N/A | 不一致（见明细） |
| PG-Q1-01 | Uncorrelated IN semi join | `idx_pg_q1_01_status_account` | 4004.500000 | 4217.000000 | 5.31% | 一致 | 4004.500000 | 4217.000000 | 5.31% | 一致 |
| PG-Q2-01 | Correlated EXISTS | `idx_pg_q2_01_account_status` | 4004.500000 | 4217.000000 | 5.31% | 一致 | 4004.500000 | 4217.000000 | 5.31% | 一致 |
| PG-Q2-02 | Correlated scalar aggregate | `idx_pg_q2_02_account_amount` | 32500542.000000 | 32500542.000000 | 0.00% | 一致 | 48464.340000 | 48177.910276 | 0.59% | 一致 |
| PG-Q3-01 | Nullable NOT IN | — | 3467.000000 | 3217.000000 | 7.21% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-Q3-02 | NOT EXISTS anti join | `idx_pg_q3_02_account` | 4492.000000 | 4717.010000 | 5.01% | 一致 | 4492.000000 | 4717.010000 | 5.01% | 一致 |
| PG-S1-01 | High-selectivity equality | `idx_pg_s1_01_tenant_id` | 2665.000000 | 2415.000000 | 9.38% | 一致 | 8.440000 | 8.435000 | 0.06% | 一致 |
| PG-S1-02 | Low-selectivity equality keeps the baseline | `idx_pg_s1_02_active` | 2165.000000 | 2415.000000 | 11.55% | 一致 | 2165.000000 | 2415.000000 | 11.55% | 一致 |
| PG-S1-03 | MCV hot value versus non-MCV value | `idx_pg_s1_03_status` | 2415.000000 | 2415.000000 | 0.00% | 一致 | 295.660000 | 307.799517 | 4.11% | 一致 |
| PG-S1-04 | NULL fraction selectivity | `idx_pg_s1_04_optional_code` | 2165.000000 | 2415.000000 | 11.55% | 一致 | 1382.790000 | 1407.500000 | 1.79% | 一致 |
| PG-S2-01 | Range inside a histogram | `idx_pg_s2_01_created_at` | 3500.000000 | 3250.000000 | 7.14% | 一致 | 2180.260000 | 2074.775000 | 4.84% | 一致 |
| PG-S2-02 | Range outside histogram bounds | `idx_pg_s2_02_amount` | 3500.000000 | 3250.000000 | 7.14% | 一致 | 12.620000 | 12.030500 | 4.67% | 一致 |
| PG-S3-01 | Equality plus range composite B-tree | `idx_pg_s3_01_tenant_created` | 3500.000000 | 3250.000000 | 7.14% | 一致 | 757.260000 | 793.486120 | 4.78% | 一致 |
| PG-S3-02 | Extended-statistics dependency | `idx_pg_s3_02_tenant_region` | 3500.000000 | 3250.000000 | 7.14% | 一致 | 333.740000 | 338.942961 | 1.56% | 一致 |
| PG-S4-01 | Index Scan with heap fetches | `idx_pg_s4_01_tenant` | 2415.000000 | 2415.000000 | 0.00% | 一致 | 1196.730000 | 1244.803672 | 4.02% | 一致 |
| PG-S4-02 | Index Only Scan after vacuum analyze | `idx_pg_s4_02_tenant_cover` | 2415.000000 | 2415.000000 | 0.00% | 一致 | 1232.850000 | 1280.803672 | 3.89% | 一致 |
| PG-S4-03 | Partial visibility map | `idx_pg_s4_03_tenant_cover` | 2415.000000 | 2415.000000 | 0.00% | 一致 | 1232.850000 | 1280.803672 | 3.89% | 一致 |
| PG-S5-01 | Filter with ordered limit | `idx_pg_s5_01_tenant_created` | 3276.660000 | 3276.659640 | 0.00% | 一致 | 65.160000 | 81.157980 | 24.55% | 一致 |
| PG-S5-02 | Incremental sort with presorted prefix | `idx_pg_s5_02_tenant_region` | 3302.330000 | 3302.328921 | 0.00% | 一致 | 1758.980000 | 1955.258578 | 11.16% | 一致 |
| PG-S6-01 | Large offset | `idx_pg_s6_01_created_id` | 11429.870000 | 11429.870237 | 0.00% | 一致 | 5528.430000 | 5528.273888 | 0.00% | 一致 |
| PG-S7-01 | Bitmap AND intersection | `idx_pg_s7_01_tenant` | 2665.000000 | 2415.000000 | 9.38% | 一致 | 1199.100000 | 1247.303672 | 4.02% | 一致 |
| PG-S7-01 | Bitmap AND intersection | `idx_pg_s7_01_status` | 2665.000000 | 2415.000000 | 9.38% | 一致 | 2464.170000 | 2476.225000 | 0.49% | 一致 |
| PG-S7-02 | Bitmap OR union | `idx_pg_s7_02_tenant` | 2665.000000 | 2415.000000 | 9.38% | 一致 | 2665.000000 | 2415.000000 | 9.38% | 一致 |
| PG-S7-02 | Bitmap OR union | `idx_pg_s7_02_status` | 2665.000000 | 2415.000000 | 9.38% | 一致 | 2665.000000 | 2415.000000 | 9.38% | 一致 |
| PG-S7-03 | Lossy bitmap risk under constrained work_mem | — | 3849.870000 | N/A (NOT_EVALUABLE_OPERATOR) | N/A | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-S8-01 | Non-sargable collation mismatch | — | 2665.000000 | 2415.000000 | 9.38% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-01 | JSONB containment and text extraction | — | 32.750000 | 31.500000 | 3.82% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-02 | SQL JSONPath predicate | — | 31.500000 | 31.500000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-03 | Scalar equals any array | — | 32.750000 | 31.500000 | 3.82% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-04 | Array overlap operator | — | 31.500000 | 31.500000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-05 | Array slice subscript | — | 34.000000 | 31.500000 | 7.35% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-06 | Date range containment | — | 2.250000 | 2.250000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-07 | ILIKE with escape | — | 217.000000 | 217.000000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-08 | Case-insensitive regular expression | — | 217.000000 | 217.000000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-09 | IS DISTINCT FROM null-safe comparison | — | 217.000000 | 217.000000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-10 | Row constructor comparison | — | 8145.120000 | 7895.122175 | 3.07% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-11 | Aggregate filter clause | — | 3751.000000 | 3501.000000 | 6.66% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-12 | Ordered aggregate with filter | — | 14107.070000 | 12055.820237 | 14.54% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-13 | Grouping sets and grouping function | — | 4503.760000 | 3503.010000 | 22.22% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-14 | Named window frame with exclusion | — | 15698.820000 | 13054.820237 | 16.84% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-15 | Fetch first with ties | — | 4860.560000 | 4860.425785 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-16 | Lateral unnest with ordinality | — | 8003.270000 | N/A (NOT_EVALUABLE_OPERATOR) | N/A | 不一致（见明细） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-17 | Table sample with repeatable seed | — | 708.000000 | N/A (NOT_EVALUABLE_OPERATOR) | N/A | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-18 | Recursive CTE search and cycle clauses | — | 34.160000 | N/A (NOT_EVALUABLE_OPERATOR) | N/A | 不一致（见明细） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-19 | Data-modifying CTE with returning | — | 3272.510000 | N/A (NOT_EVALUABLE_OPERATOR) | N/A | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-20 | Insert overriding system value and returning | — | 0.010000 | 0.010000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-21 | Merge with matched and not matched branches | — | 233.750000 | 221.500000 | 5.24% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-22 | No-key-update locking with skip locked | — | 10765.080000 | 10765.084952 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-23 | Only relation inheritance boundary | — | 3250.000000 | 3250.000000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-24 | Values relation in from clause | — | 0.040000 | N/A (NOT_EVALUABLE_OPERATOR) | N/A | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-25 | Generate series range function | — | 12.500000 | N/A (NOT_EVALUABLE_OPERATOR) | N/A | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-26 | Explicit collation and null ordering | — | 881.390000 | 881.385619 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-27 | At time zone expression | — | 31.500000 | 31.500000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-28 | Except set operation | — | 6867.500000 | 6762.500000 | 1.53% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-29 | Similar to pattern predicate | — | 217.000000 | 217.000000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-30 | Full-text search match | — | 271.500000 | N/A (NOT_EVALUABLE_OPERATOR) | N/A | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-31 | Network containment operator | — | 22.000000 | 19.500000 | 11.36% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-32 | Geometric distance operator | — | 19.500000 | 19.500000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-33 | XML parse and xpath expression | — | 2.500000 | 2.000000 | 20.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-34 | Ordered-set percentile aggregate | — | 12306.070000 | 12055.820237 | 2.03% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-35 | Rollup grouping hierarchy | — | 4503.010000 | 3503.010000 | 22.21% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-36 | Temporal overlaps predicate | — | 19.500000 | 19.500000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-37 | Between symmetric predicate | — | 4000.000000 | 3250.000000 | 18.75% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-38 | Boolean is unknown predicate | — | 192.000000 | 217.000000 | 13.02% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-39 | Rows from multiple set-returning functions | — | 0.030000 | N/A (NOT_EVALUABLE_OPERATOR) | N/A | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-40 | Table command shorthand | — | 3000.000000 | 3000.000000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-41 | Insert default values returning | — | 0.010000 | 0.010000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-42 | On conflict do nothing | — | 0.010000 | 0.010000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-43 | Delete using returning | — | 3623.250000 | 3524.500000 | 2.73% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-44 | Merge matched do nothing branch | — | 233.750000 | 221.500000 | 5.24% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-SYNTAX-45 | Limit all with offset | — | 11554.820000 | 11554.820237 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-W1-01 | Window aggregate reuses candidate ordering | `idx_pg_w1_01_tenant_created` | 15355.820000 | 13054.820237 | 14.98% | 一致 | 13246.010000 | 12995.699693 | 1.89% | 一致 |
| PG-W1-02 | Window aggregate requires sort | — | 13054.820000 | 13054.820237 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-W1-03 | Top-N over a window result | `idx_pg_w1_03_amount` | 14054.820000 | 14054.820237 | 0.00% | 一致 | 7556.140000 | 7556.137381 | 0.00% | 一致 |
| PG-X-01 | Foreign scan | — | 18.500000 | 18.500000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-X-02 | Custom scan extension access method | — | 18.500000 | 18.500000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-X-03 | Missing relation statistics | — | 33.120000 | N/A (NOT_EVALUABLE_STATS) | N/A | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-X-04 | Unsafe numerical input | — | 3250.000000 | 3250.000000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |
| PG-X-05 | Planning identity mismatch | — | 3250.000000 | 3250.000000 | 0.00% | 一致 | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） | 不适用（未声明候选索引） |

## 执行计划不一致明细

- `PG-C1-02` 优化前：PG=`AGGREGATE{SEQ_SCAN[sql_gunyu_canonical_real_index.pg_orders], HASH_JOIN{CTE_SCAN, HASH{CTE_SCAN}}}`；internal=`AGGREGATE{SEQ_SCAN[sql_gunyu_canonical_real_index.pg_orders], HASH_JOIN{CTE_SCAN, CTE_SCAN{CTE_SCAN}}}`。
- `PG-C1-02` / `idx_pg_c1_02_tenant` 优化后：PG=`AGGREGATE{BITMAP_HEAP_SCAN[sql_gunyu_canonical_real_index.pg_orders]{BITMAP_INDEX_SCAN}, HASH_JOIN{CTE_SCAN, HASH{CTE_SCAN}}}`；internal=`AGGREGATE{BITMAP_HEAP_SCAN[sql_gunyu_canonical_real_index.pg_orders]{BITMAP_INDEX_SCAN}, HASH_JOIN{CTE_SCAN, CTE_SCAN{CTE_SCAN}}}`。
- `PG-PART-03` / `idx_pg_part_03_created` 优化后：PG=`MERGE_APPEND{INDEX_ONLY_SCAN[sql_gunyu_canonical_real_index.pg_partitioned_orders_2026 via pg_partitioned_orders_2026_created_at_id_idx], INDEX_ONLY_SCAN[sql_gunyu_canonical_real_index.pg_partitioned_orders_default via pg_partitioned_orders_default_created_at_id_idx]}`；internal=`INDEX_ONLY_SCAN{INDEX_ONLY_SCAN[sql_gunyu_canonical_real_index.pg_partitioned_orders_2026 via pg_partitioned_orders_2026_created_at_id_idx], INDEX_ONLY_SCAN[sql_gunyu_canonical_real_index.pg_partitioned_orders_default via pg_partitioned_orders_default_created_at_id_idx]}`。
- `PG-SYNTAX-16` 优化前：PG=`NESTED_LOOP{SEQ_SCAN[sql_gunyu_canonical_real_index.pg_orders], MEMOIZE{FUNCTION_SCAN}}`；internal=`NESTED_LOOP{SEQ_SCAN[sql_gunyu_canonical_real_index.pg_orders], FUNCTION_SCAN{FUNCTION_SCAN}}`。
- `PG-SYNTAX-18` 优化前：PG=`CTE_SCAN{RECURSIVE_UNION{SEQ_SCAN[sql_gunyu_canonical_real_index.pg_nodes], HASH_JOIN{SEQ_SCAN[sql_gunyu_canonical_real_index.pg_nodes], HASH{WORKTABLE_SCAN}}}}`；internal=`CTE_SCAN{RECURSIVE_UNION{SEQ_SCAN[sql_gunyu_canonical_real_index.pg_nodes], HASH_JOIN{SEQ_SCAN[sql_gunyu_canonical_real_index.pg_nodes], WORKTABLE_SCAN{WORKTABLE_SCAN}}}}`。

## 内部成本不可估算明细

- `PG-C2-01` 优化前：`NOT_EVALUABLE_OPERATOR`；aggregate requires one modeled child。
- `PG-PART-01` / `idx_pg_part_01_created` 优化后：`NOT_EVALUABLE_OPERATOR`；Append native cost includes pruned or otherwise unrepresented child work。
- `PG-PART-03` / `idx_pg_part_03_created` 优化后：`NOT_EVALUABLE_STATS`；valid relation/index statistics, B-tree inputs, and selectivity are required。
- `PG-S7-03` 优化前：`NOT_EVALUABLE_OPERATOR`；PostgreSQL planner inputs indicate estimated lossy bitmap heap pages under work_mem; lossy recheck cost is not modeled。
- `PG-SYNTAX-16` 优化前：`NOT_EVALUABLE_OPERATOR`；inner path is not evaluable: PostgreSQL plan operator is not modeled: Function Scan。
- `PG-SYNTAX-17` 优化前：`NOT_EVALUABLE_OPERATOR`；PostgreSQL plan operator is not modeled: Sample Scan。
- `PG-SYNTAX-18` 优化前：`NOT_EVALUABLE_OPERATOR`；PostgreSQL plan operator is not modeled: CTE Scan。
- `PG-SYNTAX-19` 优化前：`NOT_EVALUABLE_OPERATOR`；aggregate requires one modeled child。
- `PG-SYNTAX-24` 优化前：`NOT_EVALUABLE_OPERATOR`；sort input is not evaluable: PostgreSQL plan operator is not modeled: Values Scan。
- `PG-SYNTAX-25` 优化前：`NOT_EVALUABLE_OPERATOR`；PostgreSQL plan operator is not modeled: Function Scan。
- `PG-SYNTAX-30` 优化前：`NOT_EVALUABLE_OPERATOR`；scan expression cost exceeds the structured operator-cost inputs available from PostgreSQL EXPLAIN。
- `PG-SYNTAX-39` 优化前：`NOT_EVALUABLE_OPERATOR`；PostgreSQL plan operator is not modeled: Function Scan。
- `PG-X-03` 优化前：`NOT_EVALUABLE_STATS`；valid relation statistics, planner constants, selectivity, and operator counts are required。

## 无候选索引明细

- `PG-S7-03`：Diagnostic operator boundary: the controlled tenant_id index reproduces a lossy-bitmap risk and is not an optimization recommendation.
- `PG-S8-01`：A plain status B-tree cannot serve lower(status COLLATE "C"); automatic expression-index DDL requires proven expression, volatility, operator-class, and collation compatibility.

## Golden 回归合约

Golden 测试完全离线运行。`tests/postgresql/workloads/fixtures/postgresql-17.10/canonical_pg17_physical_replay.input.json` 保存规范化的优化前后 PG plan、planner settings、脱敏 metadata/statistics 和候选索引 metadata delta；离线测试从这些输入重新运行内部模型的 112 个 baseline 和 53 个优化后估算，再与同目录的 `canonical_pg17_physical_replay.golden.json` 中的 cost、误差、状态和计划结果精确比较。离线测试不连接 PG，也不读取 DSN。真实 PG17 矩阵仅负责采集和核验 fixture 新鲜度；只有显式设置 `SQL_GUNYU_UPDATE_POSTGRES_GOLDEN=1` 才会同时更新输入和期望结果。

## 限制与解释

- 优化后 internal cost 使用真实索引存在时重新采集的 catalog/统计信息，并重放 PG 优化后计划；它用于校验已知计划形状下的成本公式。
- 当前 fixture 已重新采集物理索引 `pg_class.relpages/reltuples`；`pg-cost-v4` 不再对这些候选索引使用列宽估算降级。
- `PG-S7-03` 使用受控诊断索引、`work_mem=64kB` 和 `enable_seqscan=off` 稳定覆盖 Bitmap Heap Scan；该索引不是优化建议，正式矩阵仍不执行 `EXPLAIN ANALYZE`。
- 推荐阶段的 pre-DDL what-if 仍保存在机器可读 JSON 的 `pre_ddl_what_if_model` 字段，但不替代本报告要求的优化后 physical replay。
- 没有执行 `EXPLAIN ANALYZE`，因此不能把 cost 差异表述为真实耗时差异。
- 无候选索引的 case 没有“优化后”阶段；多候选设计仍按单索引隔离测试。
