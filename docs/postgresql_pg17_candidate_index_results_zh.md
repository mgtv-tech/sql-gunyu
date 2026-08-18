# PostgreSQL 17 候选索引逐 Case 测试结果

本表列出 canonical workload 中全部 50 个候选索引 case、53 个候选索引。数据来自
`pg-cost-v2` 只读归档回放：当前 PG17 baseline 必须与真实索引物理矩阵归档的
baseline `Total Cost` 精确相等，candidate 原生成本和索引使用情况取自逐个真实创建、
EXPLAIN、删除索引的归档结果。

成本列均为“internal 模型 / PostgreSQL 原生”。方向列均为“模型 / 原生”，`less` 表示
候选成本下降，`equal` 表示保留 baseline。误差为 candidate 的
`abs(model-native)/native`。`PASS（采用）`表示原生使用候选且两侧都预测降本；
`PASS（保留基线）`表示两侧都判断候选无收益。`SCOPE N/A` 只用于候选索引属于
`ModifyTable` target 的 DML：internal 包含索引写维护，原生 EXPLAIN 不包含，不能做
同范围方向校准。

| Case | 场景 | 表 / 候选索引 | Baseline 成本 | Candidate 成本 | 方向 | PG 使用 | 误差 | 结果 |
|---|---|---|---:|---:|---|:---:|---:|---|
| PG-S1-01 | High-selectivity equality | `pg_items` / `idx_pg_s1_01_tenant_id` | 8.57 / 8.45 | 4.57 / 4.45 | less / less | 是 | 2.75% | PASS（采用） |
| PG-S1-02 | Low-selectivity equality keeps the baseline | `pg_items` / `idx_pg_s1_02_active` | 78690.00 / 73690.00 | 78690.00 / 73690.00 | equal / equal | 否 | 6.79% | PASS（保留基线） |
| PG-S1-03 | MCV hot value versus non-MCV value | `pg_items` / `idx_pg_s1_03_status` | 65194.97 / 65318.67 | 6443.53 / 6304.27 | less / less | 是 | 2.21% | PASS（采用） |
| PG-S1-04 | NULL fraction selectivity | `pg_items` / `idx_pg_s1_04_optional_code` | 78690.00 / 73690.00 | 59942.49 / 57976.63 | less / less | 是 | 3.39% | PASS（采用） |
| PG-S2-01 | Range inside a histogram | `pg_orders` / `idx_pg_s2_01_created_at` | 142608.17 / 154054.10 | 116352.32 / 144718.32 | less / less | 是 | 19.60% | PASS（采用） |
| PG-S2-02 | Range outside histogram bounds | `pg_orders` / `idx_pg_s2_02_amount` | 138156.87 / 143371.00 | 12.02 / 12.90 | less / less | 是 | 6.86% | PASS（采用） |
| PG-S3-01 | Equality plus range composite B-tree | `pg_orders` / `idx_pg_s3_01_tenant_created` | 138155.27 / 143367.20 | 5.64 / 5.80 | less / less | 是 | 2.72% | PASS（采用） |
| PG-S3-02 | Extended-statistics dependency | `pg_orders` / `idx_pg_s3_02_tenant_region` | 138153.67 / 143363.50 | 103.38 / 104.93 | less / less | 是 | 1.48% | PASS（采用） |
| PG-S4-01 | Index Scan with heap fetches | `pg_items` / `idx_pg_s4_01_tenant` | 65110.87 / 65116.67 | 393.08 / 393.51 | less / less | 是 | 0.11% | PASS（采用） |
| PG-S4-02 | Index Only Scan after vacuum analyze | `pg_items` / `idx_pg_s4_02_tenant_cover` | 65110.87 / 65116.67 | 10.30 / 10.18 | less / less | 是 | 1.20% | PASS（采用） |
| PG-S4-03 | Partial visibility map | `pg_items` / `idx_pg_s4_03_tenant_cover` | 65110.87 / 65116.67 | 10.30 / 10.18 | less / less | 是 | 1.20% | PASS（采用） |
| PG-S5-01 | Filter with ordered limit | `pg_orders` / `idx_pg_s5_01_tenant_created` | 138156.46 / 138157.79 | 1.68 / 1.43 | less / less | 是 | 17.25% | PASS（采用） |
| PG-S5-02 | Incremental sort with presorted prefix | `pg_orders` / `idx_pg_s5_02_tenant_region` | 138166.81 / 138180.44 | 821.74 / 980.65 | less / less | 是 | 16.20% | PASS（采用） |
| PG-S6-01 | Large offset | `pg_orders` / `idx_pg_s6_01_created_id` | 308530.93 / 311803.50 | 1635.81 / 1521.24 | less / less | 是 | 7.53% | PASS（采用） |
| PG-S7-01 | Bitmap AND intersection | `pg_items` / `idx_pg_s7_01_tenant` | 65108.77 / 67195.00 | 393.08 / 393.74 | less / less | 是 | 0.17% | PASS（采用） |
| PG-S7-01 | Bitmap AND intersection | `pg_items` / `idx_pg_s7_01_status` | 65108.77 / 67195.00 | 65108.77 / 67195.00 | equal / equal | 否 | 3.10% | PASS（保留基线） |
| PG-S7-02 | Bitmap OR union | `pg_items` / `idx_pg_s7_02_tenant` | 65199.17 / 67411.90 | 65199.17 / 67411.90 | equal / equal | 否 | 3.28% | PASS（保留基线） |
| PG-S7-02 | Bitmap OR union | `pg_items` / `idx_pg_s7_02_status` | 65199.17 / 67411.90 | 65199.17 / 67411.90 | equal / equal | 否 | 3.28% | PASS（保留基线） |
| PG-J1-01 | Parameterized lookup nested loop | `pg_orders` / `idx_pg_j1_01_account` | 179274.40 / 179548.29 | 42315.26 / 42324.30 | less / less | 是 | 0.02% | PASS（采用） |
| PG-J1-02 | Join lookup plus composite inner filter | `pg_orders` / `idx_pg_j1_02_account_status` | 183436.43 / 183655.43 | 42312.11 / 42318.35 | less / less | 是 | 0.01% | PASS（采用） |
| PG-J2-01 | Three-table join reorder | `pg_accounts` / `idx_pg_j2_01_tenant` | 179730.84 / 182453.11 | 139028.24 / 141630.45 | less / less | 是 | 1.84% | PASS（采用） |
| PG-J2-01 | Three-table join reorder | `pg_orders` / `idx_pg_j2_01_account` | 179730.84 / 182453.11 | 43272.26 / 42727.20 | less / less | 是 | 1.28% | PASS（采用） |
| PG-J3-01 | Hash join over two scans | `pg_orders` / `idx_pg_j3_01_account` | 215720.78 / 215854.65 | 196370.33 / 173568.08 | less / less | 是 | 13.14% | PASS（采用） |
| PG-J3-02 | Merge join with ordered inputs | `pg_orders` / `idx_pg_j3_02_account_id` | 685439.57 / 990720.70 | 287669.06 / 271443.98 | less / less | 是 | 5.98% | PASS（采用） |
| PG-J3-03 | Nested loop versus hash join crossover | `pg_orders` / `idx_pg_j3_03_account` | 138172.62 / 138446.87 | 1745.79 / 1731.76 | less / less | 是 | 0.81% | PASS（采用） |
| PG-J4-01 | Left join preserved rows | `pg_orders` / `idx_pg_j4_01_account_status` | 304276.09 / 314466.16 | 272206.57 / 283442.62 | less / less | 是 | 3.96% | PASS（采用） |
| PG-J4-02 | Right join preserved rows | `pg_accounts` / `idx_pg_j4_02_id` | 304304.00 / 314385.02 | 304304.00 / 314385.02 | equal / equal | 否 | 3.21% | PASS（保留基线） |
| PG-J6-01 | Memoize parameterized lookup | `pg_accounts` / `idx_pg_j6_01_id` | 304304.00 / 314385.02 | 304304.00 / 314385.02 | equal / equal | 否 | 3.21% | PASS（保留基线） |
| PG-Q1-01 | Uncorrelated IN semi join | `pg_orders` / `idx_pg_q1_01_status_account` | 308592.09 / 352711.74 | 259174.57 / 219048.99 | less / less | 是 | 18.32% | PASS（采用） |
| PG-Q2-01 | Correlated EXISTS | `pg_orders` / `idx_pg_q2_01_account_status` | 308592.09 / 352711.74 | 259174.57 / 237061.73 | less / less | 是 | 9.33% | PASS（采用） |
| PG-Q2-02 | Correlated scalar aggregate | `pg_orders` / `idx_pg_q2_02_account_amount` | 347222085693.00 / 347222085693.00 | 3230693.00 / 3637359.67 | less / less | 是 | 11.18% | PASS（采用） |
| PG-Q3-02 | NOT EXISTS anti join | `pg_orders` / `idx_pg_q3_02_account` | 208413.47 / 230962.40 | 189063.02 / 188675.83 | less / less | 是 | 0.21% | PASS（采用） |
| PG-C1-01 | Inlined single-use CTE | `pg_orders` / `idx_pg_c1_01_tenant` | 138163.07 / 138177.57 | 8.92 / 8.79 | less / less | 是 | 1.42% | PASS（采用） |
| PG-C1-02 | Materialized shared CTE | `pg_orders` / `idx_pg_c1_02_tenant` | 138185.78 / 138200.28 | 35.63 / 35.50 | less / less | 是 | 0.37% | PASS（采用） |
| PG-C1-03 | Not materialized CTE | `pg_orders` / `idx_pg_c1_03_tenant` | 138163.07 / 138177.57 | 8.92 / 8.79 | less / less | 是 | 1.42% | PASS（采用） |
| PG-O1-01 | Union all | `pg_orders` / `idx_pg_o1_01_tenant` | 275326.13 / 275356.17 | 17.83 / 20.07 | less / less | 是 | 11.16% | PASS（采用） |
| PG-O1-02 | Union distinct blocking deduplication | `pg_orders` / `idx_pg_o1_02_tenant` | 275350.93 / 275380.97 | 24.06 / 26.29 | less / less | 是 | 8.50% | PASS（采用） |
| PG-A1-01 | Plain aggregate | `pg_orders` / `idx_pg_a1_01_tenant` | 138153.05 / 138153.15 | 9.57 / 9.42 | less / less | 是 | 1.57% | PASS（采用） |
| PG-A1-02 | Group aggregate with sort | `pg_orders` / `idx_pg_a1_02_tenant_account` | 138171.90 / 138185.53 | 12.67 / 12.53 | less / less | 是 | 1.14% | PASS（采用） |
| PG-A1-03 | Hash aggregate in work_mem | `pg_orders` / `idx_pg_a1_03_tenant` | 138157.19 / 138157.48 | 10.20 / 10.05 | less / less | 是 | 1.52% | PASS（采用） |
| PG-W1-01 | Window aggregate reuses candidate ordering | `pg_orders` / `idx_pg_w1_01_tenant_created` | 1061305.92 / 1022527.42 | 260164.56 / 261616.43 | less / less | 是 | 0.55% | PASS（采用） |
| PG-W1-03 | Top-N over a window result | `pg_orders` / `idx_pg_w1_03_amount` | 1004485.92 / 1025853.42 | 283036.56 / 277000.43 | less / less | 是 | 2.18% | PASS（采用） |
| PG-DIST-01 | Distinct on with deterministic ordering | `pg_orders` / `idx_pg_dist_01_account_created_id` | 998805.92 / 947527.42 | 197664.56 / 186464.43 | less / less | 是 | 6.01% | PASS（采用） |
| PG-PAR-01 | Parallel sequential scan and gather | `pg_large_events` / `idx_pg_par_01_tenant` | 152247.44 / 152247.54 | 10.57 / 10.42 | less / less | 是 | 1.42% | PASS（采用） |
| PG-PAR-02 | Gather merge | `pg_large_events` / `idx_pg_par_02_created_id` | 1075575.43 / 1075571.93 | 196152.56 / 182420.43 | less / less | 是 | 7.53% | PASS（采用） |
| PG-PART-01 | Range partition pruning | `pg_partitioned_orders` / `idx_pg_part_01_created` | 58690.00 / 63187.40 | 2435.00 / 3022.76 | less / less | 是 | 19.44% | PASS（采用） |
| PG-PART-03 | Append across selected partitions | `pg_partitioned_orders` / `idx_pg_part_03_created` | 125271.44 / 178386.96 | 31047.43 / 43230.95 | less / less | 是 | 28.18% | PASS（采用） |
| PG-DML-01 | Bounded update lookup | `pg_orders` / `idx_pg_dml_01_tenant_id` | 8.58 / 8.45 | 8.09 / 8.45 | less / equal | 是 | 4.29% | SCOPE N/A |
| PG-DML-02 | Bounded delete lookup | `pg_orders` / `idx_pg_dml_02_tenant_id` | 8.58 / 8.45 | 8.09 / 8.45 | less / equal | 是 | 4.29% | SCOPE N/A |
| PG-DML-03 | Insert select write amplification | `pg_orders` / `idx_pg_dml_03_created` | 173611.00 / 173611.00 | 158853.81 / 170761.81 | less / less | 是 | 6.97% | PASS（采用 source 索引） |
| PG-DML-04 | Candidate index adds write cost | `pg_orders` / `idx_pg_dml_04_tenant_status` | 0.01 / 0.01 | 0.07 / 0.01 | greater / equal | 否 | 625.00% | SCOPE N/A |
| PG-DML-06 | Delete using | `pg_orders` / `idx_pg_dml_06_account` | 233305.60 / 226179.52 | 248936.85 / 226179.52 | greater / equal | 否 | 10.06% | SCOPE N/A |
| PG-LOCK-01 | Select for update retains LockRows | `pg_orders` / `idx_pg_lock_01_tenant` | 173613.49 / 173613.49 | 972.17 / 972.60 | less / less | 是 | 0.04% | PASS（采用） |

## 汇总

| 分类 | 数量 |
|---|---:|
| 候选索引 case | 50 |
| 候选索引 | 53 |
| internal 可评估 | 53 / 53 |
| 与原生 EXPLAIN 成本范围可比 | 49 / 53 |
| 严格校准 PASS | 49 / 49 |
| 原生采用且模型正确预测降本 | 43 |
| 原生不采用且模型正确保留 baseline | 6 |
| target-index DML `SCOPE N/A` | 4 |
| 原始 candidate 误差不超过 30% | 52 / 53 |

严格 PASS 证明模型在相同成本范围内正确预测方向且 candidate 数值误差不超过 30%；
它不表示实际运行时间一定按相同比例下降。最终建索引前仍需在目标 PostgreSQL 版本、
真实数据分布和业务并发下执行 native EXPLAIN、shadow 验证或受控压测。
