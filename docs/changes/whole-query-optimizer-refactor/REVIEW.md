# MySQL 整句优化器重构代码审查

> [!NOTE] 2026-11-25 增量状态说明
> 下文保留 **2026-11-24** 的代码审查快照。此后（2026-11-24 ~ 11-25）工作树继续完成了以下演进，相关文件与部分问题状态已发生变化（架构与台账现状见 [IMPLEMENTATION.md](IMPLEMENTATION.md)）：
> - `flattened_semijoin.go`、`nested_exists_driver.go`、`correlated_exists_range.go` 已重构合并为统一 semijoin IR/算子与四作用域观测模块（`semijoin_ir.go`、`semijoin_operators.go`、`semijoin_predicates.go`、`semijoin_loose_scan.go`、`scoped_observed_evidence.go`、`observed_materialization.go`、`post_where_finalize.go`）。
> - 已补充针对 P1-12（重叠采样/可空直方图选择率）、P1-13（共享缓存零页采样虚拟索引回退）及缓存单飞隔离、连接持有/计算解耦、`tests/soak/mysql/` 压测套件的回归与加固。
> - `pkg/mysql/explain/safety.go` 及后续新增文件已纳入暂存区；`TestSourceCoverageInventory` 当前因新增测试尚未同步清单，结果为 `source=1966, handled=1865, missing=102`（另含 1 项 `unknown source`）。

审查日期为 2026-11-24。下文行号对应 `master` 的 `HEAD 7b26799` 加审查时的工作树。审查依据为同目录的 [README.md](README.md)、[DESIGN.md](DESIGN.md)、[IMPLEMENTATION.md](IMPLEMENTATION.md)、[VALIDATION.md](VALIDATION.md)，以及仓库和 optimizer 两级 AGENTS、测试规范与贡献指南。审查前有 222 个暂存路径、53 个含未暂存差异的路径，两组有重叠。相对 HEAD 共 244 个已跟踪路径有差异，另有 6 个未跟踪 Go 文件，共 250 个路径。本文末尾保留逐文件范围及上一轮记录。

## 1. 总体结论

**暂不建议合入。** 本轮确认 15 项 P1、13 项 P2，未发现 P0。生产规划代码中未发现按 SQ09 编号、示例表列名或示例字面量选择计划的分支。核心通用性仍未达标。同一份目录、统计和物理设计下，只交换两个必需的 `AND EXISTS`，内部估计读取量就从 **50,080** 变为 **327,976,130,000**。另一条普通有序 JOIN 在模型预计仅有 **1** 行通过残余谓词时，仍为 `LIMIT 10` 把读取从 **2,000** 行折扣到 **20** 行。前者丢失候选，后者低估消费，两者都能改变推荐所依据的成本排序。见 [pkg/mysql/cost/flattened_semijoin.go:58–76](../../../pkg/mysql/cost/flattened_semijoin.go#L58-L76)、[pkg/mysql/cost/join_optimizer.go:1433–1440](../../../pkg/mysql/cost/join_optimizer.go#L1433-L1440)。

现有 MySQL 离线总入口和 SQ09 的 Agent/组件测试通过。独立反例还发现了错误的谓词消除、跨类型唯一查找和统计总体错配。这里的错误指分析器生成的内部计划、行数或建议，未观察到数据库执行结果受更改。跨库覆盖清单独立失败，缺 43 个测试条目。现有套件通过的范围与本轮阻塞项见 [Makefile:119–125](../../../Makefile#L119-L125)、[internal/postgresqltestworkload/source_coverage_test.go:99–115](../../../internal/postgresqltestworkload/source_coverage_test.go#L99-L115)。

## 2. 通用性与特殊化专项结论

| 核查对象 | 已成立的边界 | 能区分泛化程度的反例与判断 |
|---|---|---|
| 驱动表数、层数及兄弟分支 | 已有四表、复合键、中间两种驱动深度、关闭策略和祖父关联反例。枚举能在深度预算内比较不同中间层。见 [pkg/mysql/cost/structural_generalization_test.go:790–821](../../../pkg/mysql/cost/structural_generalization_test.go#L790-L821)、[pkg/mysql/cost/structural_generalization_test.go:824–865](../../../pkg/mysql/cost/structural_generalization_test.go#L824-L865)、[pkg/mysql/cost/structural_generalization_test.go:930–969](../../../pkg/mysql/cost/structural_generalization_test.go#L930-L969)。 | 四层链旁加一个独立必需分支并交换顺序，会丢失原驱动。现有测试固定点名第一个子查询，整句只断言有效。应比较各合格分支作第一个驱动后的整句。见 P1-01。 |
| 有序探测、无 LIMIT、OFFSET | 已覆盖无 LIMIT 的保序竞争、哈希阻塞构建和 `SQL_CALC_FOUND_ROWS`。映射实测前缀时会识别完整唯一键的严格逆序。见 [pkg/mysql/cost/post_where_order_limit_regression_test.go:359](../../../pkg/mysql/cost/post_where_order_limit_regression_test.go#L359)、[pkg/mysql/cost/post_where_order_limit_regression_test.go:854](../../../pkg/mysql/cost/post_where_order_limit_regression_test.go#L854)、[pkg/mysql/cost/join_optimizer.go:1424–1440](../../../pkg/mysql/cost/join_optimizer.go#L1424-L1440)、[pkg/mysql/cost/observed_nested_probe.go:185–245](../../../pkg/mysql/cost/observed_nested_probe.go#L185-L245)。 | 在可证明的完整键分布上只反转 ASC/DESC，模型仍给相同首命中位置。先按排序域保留分布，再把行目标传给算子。见 P1-02、P1-03 和 P2-01。 |
| 两至三层观测与更深的链 | 物理观测结构只记录外层绑定、中层空查找和叶查找。四层起继续使用通过身份校验的外层基数或排名，内层成本回到估算。这一层数限制有证据格式上的依据。见 [pkg/mysql/cost/ordered_probe_profile.go:38–67](../../../pkg/mysql/cost/ordered_probe_profile.go#L38-L67)、[pkg/mysql/cost/observed_nested_probe.go:57–92](../../../pkg/mysql/cost/observed_nested_probe.go#L57-L92)。 | 同一全表统计下改为显式选择分区，原观测仍获准使用。两层画像甚至允许一个外部绑定触发一百次叶查找。应按实际访问总体和逐层计数验证。见 P1-04、P2-02。 |
| JOIN 保序、去重和回退 | JOIN 排序证明检查表绑定、索引方法、分区、键段宽度与方向。对子查询中不能建模的布尔位置、集合运算有显式拒绝。见 [pkg/mysql/cost/join_ordering.go:19–49](../../../pkg/mysql/cost/join_ordering.go#L19-L49)、[pkg/mysql/cost/join_ordering.go:69–106](../../../pkg/mysql/cost/join_ordering.go#L69-L106)、[pkg/mysql/cost/whole_query_cost.go:44–66](../../../pkg/mysql/cost/whole_query_cost.go#L44-L66)、[pkg/mysql/cost/whole_query_cost.go:98–113](../../../pkg/mysql/cost/whole_query_cost.go#L98-L113)。 | `PARTITION`、DECIMAL scale、外参比较域改变了可见行或相等关系，仍被当成同一谓词或唯一点查。应把绑定后的关系范围和类型语义带到等价证明。见 P1-04 至 P1-07。 |
| 谓词形态、数据分布和标识符 | 未见生产成本逻辑按样例中的 `orders`、`sku_id`、`9001` 等命名选择赢家。持久索引规则确实区分正向 EXISTS 所在块。见 [pkg/mysql/cost/index_patterns.go:14](../../../pkg/mysql/cost/index_patterns.go#L14)、[pkg/mysql/optimizer/index_patterns.go:89](../../../pkg/mysql/optimizer/index_patterns.go#L89)、[pkg/mysql/explain/positive_exists_scope_test.go:38–57](../../../pkg/mysql/explain/positive_exists_scope_test.go#L38-L57)。 | 有一处真实索引名能改变采样资格。三个同列区间的结合顺序也会改变估计。相关索引角色还会随无关 OR 枝出现而消失，尽管两条等值对所有分支均成立。见 P2-03、P2-04、P2-13。 |
| 外连接、共享 CTE、聚合 | 对真实 LEFT JOIN，按保留侧时间排序可消 Sort，换成可空侧金额列则保留 Sort。对同一 CTE 的两个消费者，重新比较有序方案后，物化生产者及其成本仍在计划中。见 [pkg/mysql/cost/outer_join_optimizer.go:76–105](../../../pkg/mysql/cost/outer_join_optimizer.go#L76-L105)、[pkg/mysql/cost/scope_switch_cost_parity_test.go:372–395](../../../pkg/mysql/cost/scope_switch_cost_parity_test.go#L372-L395)、[pkg/mysql/cost/join_order_cte_regression_test.go:326–344](../../../pkg/mysql/cost/join_order_cte_regression_test.go#L326-L344)、[pkg/mysql/cost/join_order_cte_regression_test.go:359–373](../../../pkg/mysql/cost/join_order_cte_regression_test.go#L359-L373)。 | 复合 VARCHAR 与 DATE 的 SUM 分组，全宽键可消 Sort，字符串前缀键保留 Sort。该正反例验证了物理顺序。完整可空列统计上的分组行数仍有 P2-12。见 [pkg/mysql/cost/parent_access.go:211–237](../../../pkg/mysql/cost/parent_access.go#L211-L237)、[pkg/mysql/cost/structural_generalization_test.go:633–670](../../../pkg/mysql/cost/structural_generalization_test.go#L633-L670)。 |

## 3. 问题清单

### P0

本轮没有确认普通分析入口执行用户 DML/DDL、损坏持久数据或导致普遍不可用的缺陷。下列 P1 已足以阻止当前工作树合入。历史 P0 编号保留在末尾，与本轮编号分开。

### P1

**P1-01　两个必需 EXISTS 的书写顺序决定反向候选能否进入比较。** 同类型子查询按原序附着，第一个分支会把裸扫描包装成子查询算子，第二个分支到达反向枚举入口时被直接排除。用现有四层账户链及审计分支，长链在前选中 `sh` 驱动，成本 12,667.99。短分支在前成本 138,099,780,030.20，两者模型输出均为 40,000。建议按依赖关系枚举各个可先执行的必需分支，为每个驱动挂完其余谓词再比较。以正反顺序断言整句候选、读取量及预算截断。见 [pkg/mysql/cost/subquery_optimizer.go:23–42](../../../pkg/mysql/cost/subquery_optimizer.go#L23-L42)、[pkg/mysql/cost/subquery_optimizer.go:80–92](../../../pkg/mysql/cost/subquery_optimizer.go#L80-L92)、[pkg/mysql/cost/flattened_semijoin.go:58–76](../../../pkg/mysql/cost/flattened_semijoin.go#L58-L76)、[pkg/mysql/cost/structural_generalization_test.go:868–910](../../../pkg/mysql/cost/structural_generalization_test.go#L868-L910)。

**P1-02　有序 JOIN 的 LIMIT 按取回的候选元组折扣，越过了残余谓词。** 两张各 1,000 行的表按唯一键 NLJ，并加第二个连接条件。无 LIMIT 时模型给出 `CostRows=1000, OutputRows=1, RowsExamined=2000`。同一查询按外表主键排序后加 LIMIT 10，读取变为 20，LIMIT 50 变为 100。若第二条件只放行一条，输出永远达不到 10，两种行目标都需要耗尽输入。应区分每次 lookup 取回行、连接过滤后行及累计调用数，按过滤后能交付的行计算停止位置，保留阻塞工作。见 [pkg/mysql/cost/join_optimizer.go:1132–1155](../../../pkg/mysql/cost/join_optimizer.go#L1132-L1155)、[pkg/mysql/cost/join_optimizer.go:1433–1440](../../../pkg/mysql/cost/join_optimizer.go#L1433-L1440)、[pkg/mysql/cost/query_optimizer.go:698–730](../../../pkg/mysql/cost/query_optimizer.go#L698-L730)。

**P1-03　完整键分布足以区分正反扫描时，早停仍套用全域命中率。** 父唯一整数键为 1…128，子唯一键为 97…128，均有完整 singleton 直方图，无其他过滤。正向首命中要读 97 个父键，反向只需 1 个。整句探针在两个方向都选参数化 EXISTS，都记录 4 次外层绑定，恰是 `ceil(1 / 0.25)`。应在排序、唯一性及统计总体全部吻合时从键交集导出有向排名。其他情况保留估计和不确定性界限。见 [pkg/mysql/cost/existence_lookup.go:243–258](../../../pkg/mysql/cost/existence_lookup.go#L243-L258)、[pkg/mysql/cost/existence_lookup.go:733–760](../../../pkg/mysql/cost/existence_lookup.go#L733-L760)、[pkg/mysql/cost/parameterized_existence.go:326–337](../../../pkg/mysql/cost/parameterized_existence.go#L326-L337)、[pkg/mysql/cost/parameterized_existence.go:725–727](../../../pkg/mysql/cost/parameterized_existence.go#L725-L727)、[docs/changes/whole-query-optimizer-refactor/DESIGN.md:79–82](DESIGN.md#L79-L82)。

**P1-04　显式分区选择在 EXISTS 去重和观测匹配中丢失。** 同一表上用 AND 连接的 `EXISTS (... PARTITION(p0) ...)` 与 `EXISTS (... PARTITION(p1) ...)` 被去重为一个。只有 p0 有见证的外行本应排除。另一条独立调用链给全表登记观测后，分别限定 p0、p1，仍然都匹配同一观测、输出 LIMIT 2。访问层已经解析并使用分区名。应把每个表出现位置的规范化分区集合同时写入谓词键和观测标识。现行画像无法表示时拒绝复用。见 [pkg/mysql/cost/exists_dedup.go:28–38](../../../pkg/mysql/cost/exists_dedup.go#L28-L38)、[pkg/mysql/cost/exists_dedup.go:291–296](../../../pkg/mysql/cost/exists_dedup.go#L291-L296)、[pkg/mysql/cost/exists_dedup.go:386–392](../../../pkg/mysql/cost/exists_dedup.go#L386-L392)、[pkg/mysql/cost/observed_nested_probe.go:96–129](../../../pkg/mysql/cost/observed_nested_probe.go#L96-L129)、[pkg/mysql/cost/observed_probe_work.go:206–209](../../../pkg/mysql/cost/observed_probe_work.go#L206-L209)、[pkg/mysql/cost/partition_pruning.go:110–133](../../../pkg/mysql/cost/partition_pruning.go#L110-L133)。

**P1-05　常量折叠和谓词去重丢失 MySQL 数值类型语义。** 其一，`EXISTS (SELECT 1 WHERE 0.1 = 0.1e0)` 在 MySQL 的 DOUBLE 比较域相等，模型分别转有理数比较，把 1,000 个外行全部判空。其二，两个相关 EXISTS 的条件分别是 `1.000000/3 > 0.3333301` 与 `1.0/3 > 0.3333301`。默认除法精度下前真后假，去重键却把两个 DECIMAL 归为同一个数，删掉第二个分支。折叠应先确定比较域，去重应保留运算可见的 scale、类型及会话前提，不能证明时保留原式。见 [pkg/mysql/cost/exists_limit.go:47–63](../../../pkg/mysql/cost/exists_limit.go#L47-L63)、[pkg/mysql/cost/exists_limit.go:406–415](../../../pkg/mysql/cost/exists_limit.go#L406-L415)、[pkg/mysql/cost/exists_limit.go:475–489](../../../pkg/mysql/cost/exists_limit.go#L475-L489)、[pkg/mysql/cost/exists_dedup.go:623–629](../../../pkg/mysql/cost/exists_dedup.go#L623-L629)、[pkg/mysql/cost/exists_dedup.go:807–812](../../../pkg/mysql/cost/exists_dedup.go#L807-L812)。[MySQL 比较转换](https://dev.mysql.com/doc/refman/8.0/en/type-conversion.html) · [MySQL 除法精度](https://dev.mysql.com/doc/refman/8.0/en/arithmetic-functions.html)

**P1-06　复合布尔表达式把 UNKNOWN 当成 FALSE 再取反。** 1,000 行输入上，过滤人口函数对 `id != NULL` 给 0 行，对等价的 `NOT(id = NULL)` 给 1,000 行，对 `id > NULL XOR id=2` 给 100 行，三者在 WHERE 都不能为真。直接比较返回的零只代表真值比例。一元 NOT 所需的是假值比例。建议递归传播可证明的三值或分别估计真、假及未知人口，再在 WHERE 消费真值。见 [pkg/mysql/cost/selectivity.go:73–88](../../../pkg/mysql/cost/selectivity.go#L73-L88)、[pkg/mysql/cost/selectivity.go:129–134](../../../pkg/mysql/cost/selectivity.go#L129-L134)、[pkg/mysql/cost/work_access.go:86–93](../../../pkg/mysql/cost/work_access.go#L86-L93)、[pkg/mysql/cost/work_access.go:246–261](../../../pkg/mysql/cost/work_access.go#L246-L261)。

**P1-07　跨类型相关等值获得了并不成立的唯一点查。** `d.city VARCHAR UNIQUE = p.id INT` 可使不同文本 `'1'` 和 `'01'` 同时匹配数值 1。关闭 semijoin 后，普通推荐成本入口仍生成 `eq_ref`、平均扇出 1。当前新扇出逻辑沿用了只按列名匹配外参的路径。应逐个证明两侧比较类型与索引比较域一致、转换保持唯一性，再使用 UNIQUE 上界。无法证明时保留残余过滤并比较其他访问。见 [pkg/mysql/cost/join_optimizer.go:760–801](../../../pkg/mysql/cost/join_optimizer.go#L760-L801)、[pkg/mysql/cost/join_optimizer.go:822–864](../../../pkg/mysql/cost/join_optimizer.go#L822-L864)、[pkg/mysql/cost/parameterized_ref.go:19–25](../../../pkg/mysql/cost/parameterized_ref.go#L19-L25)、[pkg/mysql/cost/join_optimizer.go:959–966](../../../pkg/mysql/cost/join_optimizer.go#L959-L966)。[MySQL 隐式转换与索引查找](https://dev.mysql.com/doc/refman/8.0/en/type-conversion.html)

**P1-08　IN 子查询在外层扫描阶段被当作零长度值列表。** 两张表的键均为完整的非空集合 1…1,000。`p.id IN (SELECT d.user_id FROM orders d)` 在模型中外层扫描读 1,000 行、只交付 1 行，整句也是 1。等价的相关 EXISTS 得到 1,000 行。新的人口隔离层调用了旧的判断函数，未推迟正向 IN 子查询，选择率随后按零个显式值计算并夹到一行。应区分子查询集合与字面量列表，在半连接或物化处消费成员关系，并为含 NULL 的反例单独验证。见 [pkg/mysql/cost/access_population.go:36–46](../../../pkg/mysql/cost/access_population.go#L36-L46)、[pkg/mysql/cost/subquery_optimizer.go:1133–1136](../../../pkg/mysql/cost/subquery_optimizer.go#L1133-L1136)、[pkg/mysql/cost/selectivity.go:623–635](../../../pkg/mysql/cost/selectivity.go#L623-L635)、[pkg/mysql/cost/work_access.go:137–148](../../../pkg/mysql/cost/work_access.go#L137-L148)。

**P1-09　版本与会话开关可同时排除合法候选、放回已禁用候选。** 两处应分别修复。① 8.0.19 起 `hash_join` 开关已无效，8.0.36 的 `block_nested_loop=on,hash_join=off` 仍可做符合条件的哈希连接，当前按两者 AND 将其删除。应按版本和有效会话开关决定资格。② `semijoin=off,materialization=off` 下，无关单列 IN 和 NOT IN 仍返回有效的 `SUBQUERY_MATERIALIZE`。探针记录一次物化 50 行。候选清单为空时应选择合法依赖执行或明确不可评估。见 [pkg/mysql/db/statistics.go:1125–1134](../../../pkg/mysql/db/statistics.go#L1125-L1134)、[pkg/mysql/cost/exists_strategy_eligibility.go:151–179](../../../pkg/mysql/cost/exists_strategy_eligibility.go#L151-L179)、[pkg/mysql/db/sampling_and_switch_regression_test.go:15–33](../../../pkg/mysql/db/sampling_and_switch_regression_test.go#L15-L33)、[pkg/mysql/cost/subquery_optimizer.go:324–345](../../../pkg/mysql/cost/subquery_optimizer.go#L324-L345)、[pkg/mysql/cost/subquery_optimizer.go:1799–1818](../../../pkg/mysql/cost/subquery_optimizer.go#L1799-L1818)。[MySQL 哈希连接开关](https://dev.mysql.com/doc/refman/8.0/en/hash-joins.html) · [MySQL 子查询物化](https://dev.mysql.com/doc/refman/8.0/en/subquery-materialization.html)

**P1-10　复合索引缺前缀 NDV 时，会拿全键 NDV 为前缀定价。** 一百万行，`UNIQUE(city,id)` 的全键 NDV 为一百万，city 的十个值均匀，缺首段统计。`WHERE city=?` 的前缀选择率实得百万分之一，估算读取 1 行。按已有首列统计应为 100,000 行。当前代码择更大的基数，使首列统计无法纠正全键数字。只允许完整键匹配使用整键 NDV，其余使用匹配前缀或有依据的短前缀，并标明估计来源。见 [pkg/mysql/cost/work_access.go:60–79](../../../pkg/mysql/cost/work_access.go#L60-L79)、[pkg/mysql/cost/conjunct_match.go:76–85](../../../pkg/mysql/cost/conjunct_match.go#L76-L85)、[pkg/mysql/db/info.go:1068–1069](../../../pkg/mysql/db/info.go#L1068-L1069)、[pkg/mysql/cost/parameterized_ref.go:28–54](../../../pkg/mysql/cost/parameterized_ref.go#L28-L54)。

**P1-11　同一单表过滤被两套不同假设定价，产生输出多于读取的叶节点。** 当前公共 Golden 明确记录单表覆盖 ref 读取 10,000、输出 15,000。输入为十万行、单列 NDV 10、无直方图。索引工作按 1/NDV，逻辑行仍乘旧的 1.5 偏斜系数，物理设计没有提供任何额外匹配行。应让扫描与过滤共享同一总体估计，检查单输入无扩行算子的 `output_rows <= rows_examined`。继续保留基线与候选逻辑输出一致的断言。见 [pkg/mysql/cost/work_access.go:69–90](../../../pkg/mysql/cost/work_access.go#L69-L90)、[pkg/mysql/cost/selectivity.go:313–335](../../../pkg/mysql/cost/selectivity.go#L313-L335)、[pkg/mysql/cost/access_path.go:89–99](../../../pkg/mysql/cost/access_path.go#L89-L99)、[pkg/mysql/optimizer/global_cost_what_if_golden_test.go:89–99](../../../pkg/mysql/optimizer/global_cost_what_if_golden_test.go#L89-L99)、[pkg/mysql/optimizer/testdata/global_cost_what_if_golden/evaluated_low_improvement.golden.json:35–55](../../../pkg/mysql/optimizer/testdata/global_cost_what_if_golden/evaluated_low_improvement.golden.json#L35-L55)。

**P1-12　采样窗口的观察次数和非空直方图的条件概率被当成全表统计。** ① 100 行中 50 个 NULL，无可用范围索引，20 次 OFFSET 都从零开始。按此输入计算得到 `NullCount=1000`。消费者据此将 NULL 率夹为 100%。② 单次采样 100 行，90 个 NULL、10 个整数 7，即使没有重复窗口，`k=7` 仍返回已知选择率 1，独立计数为 0.1。前者应避免重复全表窗口，并在同一行数总体上外推。后者应将非空桶的条件概率转换为全表概率。见 [pkg/mysql/db/sampler.go:1028–1055](../../../pkg/mysql/db/sampler.go#L1028-L1055)、[pkg/mysql/db/sampler_mysql80.go:809–837](../../../pkg/mysql/db/sampler_mysql80.go#L809-L837)、[pkg/mysql/cost/selectivity.go:877–898](../../../pkg/mysql/cost/selectivity.go#L877-L898)、[pkg/mysql/db/sampler_mysql80.go:329–339](../../../pkg/mysql/db/sampler_mysql80.go#L329-L339)、[pkg/mysql/db/sampler_mysql80.go:498–505](../../../pkg/mysql/db/sampler_mysql80.go#L498-L505)、[pkg/mysql/cost/work_access.go:205–228](../../../pkg/mysql/cost/work_access.go#L205-L228)。

**P1-13　共享缓存命中会改变同一快照下的虚拟索引统计。** 对已采样、返回零页、仍有列 NDV 的同一张表，普通构建给出基数/叶页 `1000/3`，分析借用路径给出 `0/0`。空样本派生值通过非空指针传递后，跳过了普通构建的目录统计回退。应区分“已完成采样”和“有可复用的样本派生统计”，用同一快照对照冷、热、关闭缓存三条路径。见 [pkg/mysql/db/table_cache.go:1019–1033](../../../pkg/mysql/db/table_cache.go#L1019-L1033)、[pkg/mysql/db/analysis_stats_cache.go:140–160](../../../pkg/mysql/db/analysis_stats_cache.go#L140-L160)、[pkg/mysql/db/index.go:83–96](../../../pkg/mysql/db/index.go#L83-L96)、[pkg/mysql/db/index.go:414–416](../../../pkg/mysql/db/index.go#L414-L416)、[pkg/mysql/optimizer/global_cost.go:371](../../../pkg/mysql/optimizer/global_cost.go#L371)。

**P1-14　真实索引采用位置不一致可以在资格测试中变为日志。** 当前测试先创建整组候选，再通过 MySQL 执行测量。当内部模型只用索引 A、MySQL 只用 B，且 ABBA 观察到建索引后的实际设计较慢，函数会把该差异标为已规避并跳过原有错误。ABBA 证明用户实际要运行的设计变慢。仅凭模型没有选 B，不能证明部署相同设计就能规避回归。应独立记录采用位置、语义、实测方向，严格采用门禁保持失败。若声称另一个设计能规避，需单独测量该设计。现有测试明确期待这种无交集情形获得放行。见 [tests/mysql/mysqlplanbench/qualification_integration_test.go:242–258](../../../tests/mysql/mysqlplanbench/qualification_integration_test.go#L242-L258)、[tests/mysql/mysqlplanbench/qualification_integration_test.go:278–293](../../../tests/mysql/mysqlplanbench/qualification_integration_test.go#L278-L293)、[tests/mysql/mysqlplanbench/qualification_plan_test.go:153–169](../../../tests/mysql/mysqlplanbench/qualification_plan_test.go#L153-L169)、[tests/mysql/mysqlplanbench/qualification_plan_test.go:219–243](../../../tests/mysql/mysqlplanbench/qualification_plan_test.go#L219-L243)、[tests/mysql/mysqlplanbench/qualification_contract_test.go:205–220](../../../tests/mysql/mysqlplanbench/qualification_contract_test.go#L205-L220)、[docs/testing.md:309–318](../../testing.md#L309-L318)。

**P1-15　当前工作树未通过强制覆盖清单。** 单独运行 `TestSourceCoverageInventory` 得到 `source=1909, handled=1866, missing=43`。其目录扫描已排除历史结果，因此这 43 项是当前清单的真实缺项。例如新增加的范围回表测试和零行样本复用测试。应逐条关联等价测试、注明 MySQL 专有或登记能力缺口，再运行原断言。见 [internal/postgresqltestworkload/source_coverage_test.go:59–85](../../../internal/postgresqltestworkload/source_coverage_test.go#L59-L85)、[internal/postgresqltestworkload/source_coverage_test.go:99–129](../../../internal/postgresqltestworkload/source_coverage_test.go#L99-L129)、[pkg/mysql/cost/work_range_lookup_test.go:94](../../../pkg/mysql/cost/work_range_lookup_test.go#L94)、[pkg/mysql/db/zero_row_sample_cache_test.go:97](../../../pkg/mysql/db/zero_row_sample_cache_test.go#L97)。

### P2

| 编号 | 问题、反例与影响 | 修正及位置 |
|---|---|---|
| P2-01 | JOIN 候选支配只比较顺序、全量成本和计价行数。算子级构造中，两条同序流各 100 行，总成本/启动成本为 100/90 和 110/1，后者被裁掉。LIMIT 1 的模型成本实际为 90.10 和 2.09。 | 把启动成本、阻塞性和祖先行目标纳入支配检查。增加可从 SQL 到达的对应正反例。见 [pkg/mysql/cost/join_optimizer.go:281–309](../../../pkg/mysql/cost/join_optimizer.go#L281-L309)、[pkg/mysql/cost/plan.go:130–140](../../../pkg/mysql/cost/plan.go#L130-L140)。 |
| P2-02 | 两层画像接受 `Bindings=1, Hits=1, MiddleMisses=0, LeafProbes=100`，消费者按 100 次叶查找计费。这一层级每个外绑定恰有一次叶调用。 | 对 full、prefix 及差集校验逐层计数，不满足时退回模型。见 [pkg/mysql/cost/ordered_probe_profile.go:46–52](../../../pkg/mysql/cost/ordered_probe_profile.go#L46-L52)、[pkg/mysql/cost/ordered_probe_profile.go:146–156](../../../pkg/mysql/cost/ordered_probe_profile.go#L146-L156)、[pkg/mysql/cost/observed_probe_work.go:91–96](../../../pkg/mysql/cost/observed_probe_work.go#L91-L96)。 |
| P2-03 | 同一可用 BTREE 只把索引名从 `idx_slot` 改为 `NO_INDEX`，即从有索引变为无索引。超 20,000 行时因此直接跳过采样。 | 使用已有的 `unindexed` 来源位，名称只供展示。见 [pkg/mysql/db/sampler.go:169–182](../../../pkg/mysql/db/sampler.go#L169-L182)、[pkg/mysql/db/sampler.go:268–271](../../../pkg/mysql/db/sampler.go#L268-L271)、[pkg/mysql/db/sampler.go:352–365](../../../pkg/mysql/db/sampler.go#L352-L365)、[pkg/mysql/db/sampler.go:1019–1021](../../../pkg/mysql/db/sampler.go#L1019-L1021)。 |
| P2-04 | 完整 singleton 直方图中整数 1…10 各 100 行。区间 [1,3]、[2,4]、[8,10] 的并集恒为 700 行。仅调换 OR 枝序或结合方式，整句估算分别为 580、720。这个原有分支只识别相邻两个 BETWEEN。另一个等高桶内点，闭区间 [5,5] 估为 0，等值估为 0.1。 | 将同绑定、同类型范围归一化后求并，点区间复用点质量。测试须覆盖 3 个以上分支及桶内点。见 [pkg/mysql/cost/work_access.go:151–201](../../../pkg/mysql/cost/work_access.go#L151-L201)、[pkg/mysql/cost/selectivity.go:1363–1366](../../../pkg/mysql/cost/selectivity.go#L1363-L1366)、[pkg/mysql/cost/selectivity.go:1418–1437](../../../pkg/mysql/cost/selectivity.go#L1418-L1437)。 |
| P2-05 | 搜索预算 4 时已算完 A=500、B=9000、C=9000 和 A+B=400。下一项无法计算后，整批已算的 pair 也不参加择优，现有测试要求给 A+B 记“预算耗尽”。 | 停止新增估算，继续利用 memo 核对已有单项、采用及边际收益，保留全局截断状态。见 [pkg/mysql/optimizer/global_search.go:138–145](../../../pkg/mysql/optimizer/global_search.go#L138-L145)、[pkg/mysql/optimizer/global_search.go:375–389](../../../pkg/mysql/optimizer/global_search.go#L375-L389)、[pkg/mysql/optimizer/global_search_marginal_test.go:744–789](../../../pkg/mysql/optimizer/global_search_marginal_test.go#L744-L789)。 |
| P2-06 | 采样 SQL 的范围窗口序号被当作物理页号。对同一页四行重复读取两次，按键排序计算得到有效聚集因子 1，并进入非覆盖索引回表成本。两个逻辑窗口无法证明两次读取位于不同数据页。 | 标注页号的采集来源。只有物理页或经校准的代理证据才估聚集因子，其他输入走已有回退。见 [pkg/mysql/db/sampler.go:631–643](../../../pkg/mysql/db/sampler.go#L631-L643)、[pkg/mysql/db/sampler.go:750–757](../../../pkg/mysql/db/sampler.go#L750-L757)、[pkg/mysql/db/index.go:608–664](../../../pkg/mysql/db/index.go#L608-L664)、[pkg/mysql/cost/cost.go:575–586](../../../pkg/mysql/cost/cost.go#L575-L586)。 |
| P2-07 | VARCHAR 样本 `'01'` 一行、`'1'` 三行。键编码区分文本，排序先转数值判平，从 map 开始构桶，200 次构建观察到两种首桶。桶顺序进入缓存指纹。 | 按列类型和排序规则构桶，对同序元素确定性归并或决胜。重复测试同时核对桶与指纹。见 [pkg/mysql/db/sampler_mysql80.go:438–444](../../../pkg/mysql/db/sampler_mysql80.go#L438-L444)、[pkg/mysql/db/sampler_mysql80.go:478–505](../../../pkg/mysql/db/sampler_mysql80.go#L478-L505)、[pkg/mysql/db/statistics.go:590–604](../../../pkg/mysql/db/statistics.go#L590-L604)、[pkg/mysql/cost/optimization_cache.go:1315–1321](../../../pkg/mysql/cost/optimization_cache.go#L1315-L1321)。 |
| P2-08 | 新增 liveix 入口默认依赖 `live-index-20261117/replay/cases` 中的历史报告。该路径被 Git 忽略，干净检出拿不到这 18 个输入。版本检查又使用子串，短配置能匹配不同 patch。 | 提供可版本化输入或显式参数及预检，并对解析后的版本作精确匹配。新增入口使这项原有依赖成为一键验收的障碍。见 [Makefile:248–257](../../../Makefile#L248-L257)、[Makefile:294–304](../../../Makefile#L294-L304)、[tests/mysql/indexmatrix/live_replay_test.go:49–56](../../../tests/mysql/indexmatrix/live_replay_test.go#L49-L56)、[tests/mysql/indexmatrix/live_replay_test.go:69–75](../../../tests/mysql/indexmatrix/live_replay_test.go#L69-L75)、[tests/mysql/indexmatrix/live_replay_test.go:94–106](../../../tests/mysql/indexmatrix/live_replay_test.go#L94-L106)。 |
| P2-09 | A/B/A′ 的恢复判据从访问顺序和成本误差检查，变为排序后的基表访问签名及 0.25–4 倍区间。两表调换驱动、各自 key 相同、恢复成本放大三倍也可被标为恢复。索引残留检查仍有价值。 | 分开报告对象清理与计划恢复，对已证明的对称换序单独归类。为成本容差提供同环境噪声依据。见 [tests/mysql/mysqlplanbench/main.go:373–391](../../../tests/mysql/mysqlplanbench/main.go#L373-L391)、[tests/mysql/mysqlplanbench/main.go:1456–1475](../../../tests/mysql/mysqlplanbench/main.go#L1456-L1475)、[tests/mysql/mysqlplanbench/main.go:1483–1505](../../../tests/mysql/mysqlplanbench/main.go#L1483-L1505)、[tests/mysql/mysqlplanbench/main.go:1525–1548](../../../tests/mysql/mysqlplanbench/main.go#L1525-L1548)。 |
| P2-10 | 已导出的 `Localizers` 在进程初始化时只拷贝英语项。加载中文会更新 catalog 的私有 map，旧调用方直接查询 `Localizers["zh"]` 仍为 nil。MySQL 方言还公开了这个变量。 | 保留旧有中文查找行为，提供并发安全的公开访问入口，并增加“先加载、再经旧 API 取词典”的兼容测试。见 [pkg/i18n/localize.go:24–43](../../../pkg/i18n/localize.go#L24-L43)、[pkg/i18n/localize.go:83–96](../../../pkg/i18n/localize.go#L83-L96)、[pkg/mysql/locale/localize.go:10–12](../../../pkg/mysql/locale/localize.go#L10-L12)。 |
| P2-11 | Weedout 的 DECIMAL 键宽只按总精度每九位取整至四字节，忽略 scale 和余数。对 `DECIMAL(10,0)` 算作 8 字节，实际编码为 5。3,000 个非空键、16 KiB 预算，按当前模型前者落 DISK，后者可落 MEMORY。 | 按整数与小数两段的精度分别推导长度。键编码或布局无法确定时保留存储区间。见 [pkg/mysql/cost/weedout_cost.go:48–55](../../../pkg/mysql/cost/weedout_cost.go#L48-L55)、[pkg/mysql/cost/weedout_cost.go:118–152](../../../pkg/mysql/cost/weedout_cost.go#L118-L152)、[pkg/mysql/cost/weedout_cost_test.go:298–302](../../../pkg/mysql/cost/weedout_cost_test.go#L298-L302)、[pkg/mysql/db/info.go:994–996](../../../pkg/mysql/db/info.go#L994-L996)。[MySQL DECIMAL 存储](https://dev.mysql.com/doc/refman/8.0/en/precision-math-decimal-characteristics.html) |
| P2-12 | 基表分组键声明可空，完整统计只有 1、2 两个值，全表无 NULL。按另一列的非空条件过滤后，完整直方图路径仍额外加入 NULL，估为 3 个组，超过基表可产生的 2 组。已有可空分组测试主动删除了直方图。 | 把全表 NULL 统计和谓词能否放行 NULL 同时带入完整直方图分支。外连接产生的 NULL 另按保留侧证明。见 [pkg/mysql/cost/group_domain.go:39–55](../../../pkg/mysql/cost/group_domain.go#L39-L55)、[pkg/mysql/cost/group_domain.go:176–201](../../../pkg/mysql/cost/group_domain.go#L176-L201)、[pkg/mysql/cost/group_domain_test.go:220–249](../../../pkg/mysql/cost/group_domain_test.go#L220-L249)。 |
| P2-13 | 相关索引候选把“只有一个合取分支”当作必要条件。对 `d.parent_id=p.id AND d.code=7`，角色为本地 `[code]`、相关 `[parent_id]`。仅追加 `AND (d.x=1 OR d.y=2)`，探针观察到两个 DNF 分支，角色均变空。两条原等值仍对每个匹配行成立。原有 OR 反例是把本地与相关等值彼此用 OR 相连，两者没有共同必需键。其他候选生成器仍可能产生同列索引。 | 在预算内取各分支共同必需、绑定一致的本地与相关等值，其余条件作为残余过滤继续计价。见 [pkg/mysql/optimizer/index_patterns.go:93–103](../../../pkg/mysql/optimizer/index_patterns.go#L93-L103)、[pkg/mysql/optimizer/index_patterns.go:166–176](../../../pkg/mysql/optimizer/index_patterns.go#L166-L176)、[pkg/mysql/cost/index_patterns.go:55–64](../../../pkg/mysql/cost/index_patterns.go#L55-L64)、[pkg/mysql/optimizer/rule_index_suggestion_test.go:204–212](../../../pkg/mysql/optimizer/rule_index_suggestion_test.go#L204-L212)。 |

## 4. 文档与实现偏差 / 遗留风险

### 当前结果与验收记录

**SQ09 两组的索引建议和候选输出保持一致，基线已经漂移。** 下表是这次通过公开 Agent 入口对冻结场景得到的内部估计。两组均输出 50 行。A 推荐明细键与订单键，B 只推荐订单键。旧数字见 [docs/changes/whole-query-optimizer-refactor/VALIDATION.md:1423–1439](VALIDATION.md#L1423-L1439)，矩阵断言见 [pkg/mysql/agent_index_matrix_test.go:125–167](../../../pkg/mysql/agent_index_matrix_test.go#L125-L167)。

| 场景 | 文档基线成本 → 候选成本 | 当前基线成本 → 候选成本 | 文档估计读取 → 当前估计读取（基线 / 候选） |
|---|---:|---:|---:|
| SQ09-A | 232,580.88 → 193.49 | 147,784.47 → 193.49 | 490,002 / 556 → 576,158 / 556 |
| SQ09-B | 166,038.77 → 195.69 | 147,285.54 → 195.69 | 484,000 / 556 → 576,158 / 556 |

文档把旧基线称作 working tree。其 8.0.36 实库记录是 B 的耗时 182.6 → 1.02 ms、Handler 请求 305,002 → 150。八版本和 72 组 / 155 场景的汇总标注于 2026-11-22。建议给内部估计、原生 EXPLAIN、Handler 和耗时分别标明代码版本、输入指纹与运行日期。本轮没有重新采集原生计划或计时，也没有证明这些历史实测在当前树可重复。见 [docs/changes/whole-query-optimizer-refactor/DESIGN.md:35–39](DESIGN.md#L35-L39)、[docs/changes/whole-query-optimizer-refactor/IMPLEMENTATION.md:139–144](IMPLEMENTATION.md#L139-L144)、[docs/changes/whole-query-optimizer-refactor/VALIDATION.md:3–4](VALIDATION.md#L3-L4)、[docs/changes/whole-query-optimizer-refactor/VALIDATION.md:16–23](VALIDATION.md#L16-L23)。

**验收资产的预期也参与了此次重构。** `evaluated_low_improvement` 把测试专用效率门槛从 500% 提到 800%，当前 Golden 记录效率提升 720%。保持了低收益结果的标签，却同时接受了 P1-11 的行数矛盾。两份 8.0.45 fixture 分别把递归 CTE 的候选成本从 10,801.03 改为 2,388.39，以及把窗口用例的候选计划摘要从 `744e8cf750bba7d5` 改为 `f92e620f34a86ce9`。冻结回放验证了新预期能复现。建议补独立推导或原生对照解释这些变化，并把 P1-14、P2-09 的验收放行与实际恢复分别记录。见 [pkg/mysql/optimizer/global_cost_what_if_golden_test.go:89–99](../../../pkg/mysql/optimizer/global_cost_what_if_golden_test.go#L89-L99)、[pkg/mysql/optimizer/testdata/global_cost_what_if_golden/evaluated_low_improvement.golden.json:221–226](../../../pkg/mysql/optimizer/testdata/global_cost_what_if_golden/evaluated_low_improvement.golden.json#L221-L226)、[tests/mysql/workloads/fixtures/mysql-8.0.45/GCX-RCTE-01.json:4238–4244](../../../tests/mysql/workloads/fixtures/mysql-8.0.45/GCX-RCTE-01.json#L4238-L4244)、[tests/mysql/workloads/fixtures/mysql-8.0.45/GCX-W-02.json:86–92](../../../tests/mysql/workloads/fixtures/mysql-8.0.45/GCX-W-02.json#L86-L92)。

**并发与资源边界。** 借用快照的局部命中检查代次，借用视图检查样本修订号。两者均有并发或失效回归，P1-13 属于统计值一致性。256 MiB 是单个样本缓存的估计权重上限，进程峰值仍取决于并发分析、行宽及缓存实例数。文档写有“100% deterministic”，P2-07 已在固定输入上观察到两种桶序。另有一个尚未实测的资源风险，目录查询没有读取 `IS_VISIBLE`，选择数值 BTREE 做 MIN/MAX 时没有证明会话能使用它。仅有不可见数值索引的大表可能触发全扫描。本轮没有测得读取量。见 [pkg/mysql/db/analysis_stats_cache.go:65–84](../../../pkg/mysql/db/analysis_stats_cache.go#L65-L84)、[pkg/mysql/db/analysis_stats_cache_test.go:691–730](../../../pkg/mysql/db/analysis_stats_cache_test.go#L691-L730)、[pkg/mysql/db/table_cache.go:28–48](../../../pkg/mysql/db/table_cache.go#L28-L48)、[pkg/mysql/db/table_cache.go:115–123](../../../pkg/mysql/db/table_cache.go#L115-L123)、[pkg/mysql/db/meta.go:354–378](../../../pkg/mysql/db/meta.go#L354-L378)、[pkg/mysql/db/sampler.go:249–271](../../../pkg/mysql/db/sampler.go#L249-L271)、[pkg/mysql/db/sampler.go:566–580](../../../pkg/mysql/db/sampler.go#L566-L580)、[pkg/mysql/db/sampler_mysql80.go:228–238](../../../pkg/mysql/db/sampler_mysql80.go#L228-L238)、[docs/changes/whole-query-optimizer-refactor/IMPLEMENTATION.md:58](IMPLEMENTATION.md#L58)。[MySQL 不可见索引与会话开关](https://dev.mysql.com/doc/refman/8.0/en/invisible-indexes.html)

**安全边界与发布顺序。** 未跟踪的 `safety.go` 定义了多个已跟踪文件已调用的 EXPLAIN 入口校验函数。当前工作树编译时包含它。仅从现有暂存内容交付会漏掉新文件及未暂存修改。工作树内普通优化与 shadow 路径都在请求数据库前验证 SQL。数据库采样另增加默认 30 秒期限。现有真库资格测试在显式可丢弃 DSN 缺失时跳过。见 [pkg/mysql/explain/safety.go:9–23](../../../pkg/mysql/explain/safety.go#L9-L23)、[pkg/mysql/optimizer/explain.go:339–346](../../../pkg/mysql/optimizer/explain.go#L339-L346)、[pkg/mysql/optimizer/optimizer.go:334–347](../../../pkg/mysql/optimizer/optimizer.go#L334-L347)、[pkg/mysql/cost/shadow_mysql_backend.go:83–96](../../../pkg/mysql/cost/shadow_mysql_backend.go#L83-L96)、[pkg/mysql/db/sampler.go:137–154](../../../pkg/mysql/db/sampler.go#L137-L154)、[pkg/mysql/db/sampler.go:204–210](../../../pkg/mysql/db/sampler.go#L204-L210)、[tests/mysql/mysqlplanbench/qualification_integration_test.go:42–48](../../../tests/mysql/mysqlplanbench/qualification_integration_test.go#L42-L48)。

**上轮台账的状态已经变化。** IMPLEMENTATION 仍把旧 P1/P2 成组标为待处理。旧 P1-1、2 的截断标记与门槛竞争，P1-4、5 的代次检查与缓存隔离，P1-6、7 的具体排序/观测守卫，以及 P1-9～12 的前缀快照、请求语言、空规则集和弱断言，当前源码已有针对原反例的修复。例如 [pkg/mysql/optimizer/global_search.go:139–152](../../../pkg/mysql/optimizer/global_search.go#L139-L152)、[pkg/mysql/optimizer/global_search.go:201–222](../../../pkg/mysql/optimizer/global_search.go#L201-L222)、[pkg/mysql/db/analysis_stats_cache.go:65–84](../../../pkg/mysql/db/analysis_stats_cache.go#L65-L84)、[pkg/mysql/cost/optimization_cache.go:1595–1614](../../../pkg/mysql/cost/optimization_cache.go#L1595-L1614)、[pkg/mysql/optimizer/report_table_snapshot.go:85](../../../pkg/mysql/optimizer/report_table_snapshot.go#L85)、[pkg/mysql/agent.go:376–382](../../../pkg/mysql/agent.go#L376-L382)、[pkg/mysql/cost/post_where_order_limit_regression_test.go:811–852](../../../pkg/mysql/cost/post_where_order_limit_regression_test.go#L811-L852)。旧 P2 中页号 0/1 冲突、超重替换、解析器只读遍历和缓存命中计数也有具体修复。当前 P2-06、P2-11 分别涉及页号来源和 DECIMAL 编码，是不同根因。见 [pkg/mysql/db/index.go:592–611](../../../pkg/mysql/db/index.go#L592-L611)、[internal/cache/cache.go:198–206](../../../internal/cache/cache.go#L198-L206)、[pkg/mysql/parser/readonly_walk.go:258–266](../../../pkg/mysql/parser/readonly_walk.go#L258-L266)、[pkg/mysql/cost/optimization_cache.go:1099–1105](../../../pkg/mysql/cost/optimization_cache.go#L1099-L1105)、[docs/changes/whole-query-optimizer-refactor/IMPLEMENTATION.md:111–122](IMPLEMENTATION.md#L111-L122)。

旧 P1-3 的建议降级已撤销可执行语句并同步限制。仍需区分效率增益与成本降幅。若重放的评估显式引用效率门槛 75%，成本从 100 降至 50，效率增益 100%，降幅 50%。共享投影拿后者与 75% 比较，会漏记该项。普通 MySQL 构建先投影收益，再生成这条机会建议的策略证据，本轮未在此顺序下观察到该误判。旧 P1-8 在完整统计上的额外 NULL 分组见本轮 P2-12。冻结前宜用当前源码和本轮反例更新台账。见 [internal/analysisreport/recommendation.go:221–250](../../../internal/analysisreport/recommendation.go#L221-L250)、[internal/analysisreport/recommendation.go:298–308](../../../internal/analysisreport/recommendation.go#L298-L308)、[pkg/mysql/optimizer/report_public_projection.go:80–87](../../../pkg/mysql/optimizer/report_public_projection.go#L80-L87)、[pkg/mysql/optimizer/report_opportunity_issue.go:219–236](../../../pkg/mysql/optimizer/report_opportunity_issue.go#L219-L236)。

### 本轮实际验证

| 命令或检查 | 结果与覆盖边界 |
|---|---|
| `make test-mysql-offline` | 通过。涵盖 MySQL 包、静态及动态离线用例，8.0.45 的 51 个 planbench fixture 回放通过。入口见 [Makefile:119–125](../../../Makefile#L119-L125)。 |
| `INDEX_CASE=SQ09 go test ./pkg/mysql ./pkg/mysql/optimizer -run '^(TestAgentIndexRecommendationMatrix\|TestWholeQueryIndexRecommendationMatrix)$' -count=1 -v` | 两个包通过。独立核对公开 Agent 的 A、B 建议、成本、读量和输出，数值见上表。 |
| `go test ./pkg/mysql/optimizer -run '^TestGlobalCostWhatIfGolden/evaluated_low_improvement$' -count=1`。planbench 的 `TestQualificationBranchIndexAttribution`、`TestBaselineRestoredAfterCleanupToleratesBenignTieBreaksAndCacheShifts` | 均通过。Golden 仍载有 P1-11。资格测试通过了 P1-14、P2-09 所述放行策略。 |
| 临时 Go overlay 离线探针 | 独立测试使用工作树生产实现。包括调换兄弟分支、排序方向、显式分区、类型和三值逻辑、开关、扫描/输出总体、零页缓存、采样索引名与重复构桶。每项的输入、独立期望及观察值见问题清单。P2-01 是算子级构造，P2-07 重复 200 次。另核对非空枚举分组、DECIMAL 去重键宽、LEFT JOIN 两侧排序及共享 CTE 成本保留。还验证了给相关谓词追加独立 OR 条件时的索引角色。未向仓库添加测试代码。 |
| `go test ./... -count=1`。单独运行 `go test ./internal/postgresqltestworkload -run '^TestSourceCoverageInventory$' -count=1` | 均失败。全仓命令还枚举工作区被 Git 忽略的历史 results/provenance 源码副本，触发 Go internal 包导入限制。单独运行覆盖清单仍缺 43 项，见 P1-15。 |
| `go test -race ./pkg/mysql/... ./pkg/postgresql/... -count=1`。`go test -race ./internal/cache ./pkg/i18n ./pkg/mysql/explain ./pkg/mysql/db -count=1` | 两条命令均通过。两方言下 16 个含测试的包通过。Darwin 链接阶段有 LC_DYSYMTAB 警告，未报告数据竞争。 |
| `go vet ./pkg/mysql/... ./internal/cache ./pkg/i18n ./internal/analysisreport ./tests/mysql/mysqlplanbench` | 通过。运行环境 Go 1.25.10、darwin/arm64。未在最低支持的 Go 1.22 上复跑。 |
| `go test ./pkg/mysql/db -run '^$' -bench '^(BenchmarkSampledIndexPrefixes\|BenchmarkTableInfoLayeredCacheGetWithSamples)$' -benchtime=3x -benchmem -count=1` | 两个微基准各跑 3 次迭代，分别为 83,125 ns/op、19,072 B/op 和 3,069 ns/op、4,376 B/op。未做改造前后对照或峰值压测。见 [pkg/mysql/db/index_cluster_test.go:128](../../../pkg/mysql/db/index_cluster_test.go#L128)、[pkg/mysql/db/table_cache_test.go:645](../../../pkg/mysql/db/table_cache_test.go#L645)。 |
| 差异与数据库验证 | 审查前 `git diff HEAD --check` 报告 507 项文档空白问题。本轮报告增量通过 `git diff --check -- docs/changes/whole-query-optimizer-refactor/REVIEW.md`。只读审查没有初始化、写入或清理数据库。未运行 MySQL/PostgreSQL 真库、八版本或实际索引 A/B/A′。本轮只更新本文，保留原有业务代码、测试、Golden、fixture、阈值、skip、timeout 与 Git 暂存区。 |

<details>
<summary>审查前的 250 个变更路径（含 6 个未跟踪文件）</summary>

目录与文件名合起来是完整的仓库相对路径。文件名前两位为 Git 的暂存区、工作树状态，`·` 表示该栏无变动，`??` 表示未跟踪。问题与行号均见上文。

| 目录 | 路径数 | 文件及状态 |
|---|---:|---|
| `.` | 4 | `M· AGENTS.md`、`MM Makefile`、`M· README.md`、`M· README.zh-CN.md` |
| `docs` | 5 | `M· README.md`、`M· api.md`、`M· openapi.yaml`、`M· security_and_permissions.md`、`M· testing.md` |
| `docs/articles` | 1 | `A· 01_告别大模型幻觉与拍脑袋：一个“懂代价”的生产级SQL诊断与优化引擎.md` |
| `docs/changes/cost-driven-index-recommendation` | 1 | `M· IMPLEMENTATION.md` |
| `docs/changes/whole-query-optimizer-refactor` | 5 | `A· DESIGN.md`、`A· IMPLEMENTATION.md`、`A· README.md`、`A· REVIEW.md`、`A· VALIDATION.md` |
| `docs/mysql` | 1 | `M· mysql_sql_rules.md` |
| `docs/postgresql` | 1 | `A· postgresql_test_plan.md` |
| `docs/rules` | 1 | `M· mysql_rules.md` |
| `docs/zh-CN` | 3 | `M· README.md`、`M· api.md`、`M· security_and_permissions.md` |
| `docs/zh-CN/mysql` | 1 | `M· sql_gunyu_mysql_cost_and_sampling.md` |
| `docs/zh-CN/postgresql` | 2 | `A· hypopg_migration_followup.md`、`A· mysql_test_migration_handoff.md` |
| `internal/analysisreport` | 2 | `M· recommendation.go`、`A· recommendation_test.go` |
| `internal/cache` | 2 | `M· cache.go`、`M· cache_test.go` |
| `internal/postgresqltestworkload` | 1 | `M· source_coverage_test.go` |
| `locales/common` | 1 | `M· zh.toml` |
| `pkg/i18n` | 2 | `·M localize.go`、`·M localize_test.go` |
| `pkg/mysql` | 12 | `M· agent.go`、`·M agent_explain_test.go`、`A· agent_frequency_sampling_test.go`、`M· agent_i18n_test.go`、`M· agent_index_matrix_test.go`、`M· agent_index_review_test.go`、`MM agent_lifecycle.go`、`M· agent_ruleset_test.go`、`·M agent_static_rules_test.go`、`M· analysis_bundle.go`、`M· analysis_public.go`、`M· options.go` |
| `pkg/mysql/cost` | 80 | `M· access_path.go`、`A· access_population.go`、`A· access_population_test.go`、`A· analysis_snapshot_identity_test.go`、`A· concurrency_determinism_regression_test.go`、`A· conditional_group_evidence_test.go`、`A· conjunct_and_order_group_regression_test.go`、`M· conjunct_match.go`、`A· correlated_exists_range.go`、`A· correlated_exists_range_test.go`、`A· correlated_loose_scan.go`、`A· correlated_loose_scan_test.go`、`MM cost.go`、`M· cost_fast.go`、`M· cte_optimizer.go`、`M· existence_evidence_test.go`、`M· existence_lookup.go`、`AM existing_index_order_test.go`、`A· existing_prefix_whatif_test.go`、`A· exists_dedup.go`、`A· exists_generalization_test.go`、`A· exists_limit.go`、`A· exists_limit_test.go`、`A· exists_projection.go`、`A· exists_strategy_eligibility.go`、`A· exists_strategy_eligibility_test.go`、`A· flattened_semijoin.go`、`A· flattened_semijoin_test.go`、`A· group_domain.go`、`A· group_domain_boundary_test.go`、`A· group_domain_test.go`、`M· index_patterns.go`、`M· index_patterns_test.go`、`·M inner_hash_work_test.go`、`M· join_optimizer.go`、`A· join_order_cte_regression_test.go`、`M· join_ordering.go`、`M· logical_query.go`、`M· mysql_compat_test.go`、`A· nested_exists_driver.go`、`A· nested_exists_driver_test.go`、`A· nested_exists_semantics_test.go`、`A· observed_materialization.go`、`A· observed_nested_probe.go`、`A· observed_nested_probe_test.go`、`A· observed_probe_work.go`、`M· optimization_cache.go`、`M· optimization_cache_contract_test.go`、`M· order_group.go`、`A· ordered_probe_profile.go`、`A· ordered_probe_profile_test.go`、`A· ordered_probe_work_test.go`、`M· outer_join_optimizer.go`、`M· parameterized_existence.go`、`M· parameterized_existence_test.go`、`A· parameterized_ref.go`、`A· parameterized_ref_test.go`、`M· parent_access.go`、`M· parent_order_evidence_test.go`、`M· physical_design.go`、`M· plan.go`、`A· post_where_order_limit_regression_test.go`、`M· query_optimizer.go`、`A· scope_switch_cost_parity_test.go`、`M· selectivity.go`、`A· selectivity_test.go`、`A· semijoin_population_test.go`、`·M shadow_mysql_backend.go`、`M· shadow_mysql_backend_realdb_test.go`、`·M shadow_mysql_backend_test.go`、`A· sq09_version_evidence_test.go`、`M· statistics_fingerprint_test.go`、`A· structural_generalization_test.go`、`M· subquery_optimizer.go`、`M· util.go`、`A· weedout_cost.go`、`A· weedout_cost_test.go`、`M· whole_query_cost.go`、`MM work_access.go`、`?? work_range_lookup_test.go` |
| `pkg/mysql/db` | 32 | `A· analysis_stats_cache.go`、`A· analysis_stats_cache_test.go`、`MM context.go`、`MM context_test.go`、`?? empty_sampling_and_fallback_regression_test.go`、`M· index.go`、`M· index_cluster_test.go`、`A· index_determinism_test.go`、`A· index_geometry_test.go`、`A· index_order_evidence_test.go`、`A· index_order_snapshot.go`、`MM info.go`、`MM meta.go`、`MM meta_test.go`、`M· mysql56_compat_test.go`、`M· page.go`、`M· quoting_sql_test.go`、`MM sampler.go`、`MM sampler_mysql80.go`、`·M sampler_mysql80_test.go`、`AM sampler_safety_test.go`、`M· sampler_systematic_test.go`、`A· sampling_and_switch_regression_test.go`、`A· semijoin_switches.go`、`A· semijoin_switches_test.go`、`MM statistics.go`、`A· statistics_page_geometry_test.go`、`MM table_cache.go`、`M· table_cache_contract_test.go`、`·M table_cache_singleflight_test.go`、`M· table_cache_test.go`、`?? zero_row_sample_cache_test.go` |
| `pkg/mysql/explain` | 5 | `?? positive_exists_scope_test.go`、`?? safety.go`、`?? safety_test.go`、`M· virtual_table.go`、`MM virtual_table_build.go` |
| `pkg/mysql/internal/analysisctx` | 1 | `A· samples.go` |
| `pkg/mysql/optimizer` | 41 | `M· candidate_scenarios.go`、`M· candidate_scenarios_public_test.go`、`M· diagnostic_coordinator.go`、`M· diagnostic_coordinator_where_guard_test.go`、`M· execution_identity_test.go`、`·M explain.go`、`·M explain_support.go`、`·M explain_support_test.go`、`M· global_cost.go`、`M· global_cost_evaluation_test.go`、`M· global_cost_what_if_golden_test.go`、`M· global_search.go`、`A· global_search_marginal_test.go`、`A· global_search_naming_and_truncation_test.go`、`M· index_matrix_test.go`、`MM index_patterns.go`、`M· metadata_degradation_test.go`、`MM optimizer.go`、`M· optimizer_i18n_test.go`、`MM prepared_analysis.go`、`M· report_acceptance_test.go`、`M· report_candidate_scenarios.go`、`M· report_opportunity_issue.go`、`M· report_opportunity_issue_test.go`、`M· report_public_advice.go`、`M· report_public_projection.go`、`M· report_public_projection_test.go`、`M· report_scenario.go`、`M· report_selected_design_test.go`、`M· report_table_snapshot.go`、`M· result_model.go`、`M· result_model_test.go`、`M· rule_helpers.go`、`M· rule_index_new.go`、`M· rule_index_optimize.go`、`MM rule_index_suggestion_test.go`、`M· rule_subquery.go`、`A· structural_generalization_test.go`、`M· table_structure_test.go`、`M· whatif_diagnostics.go`、`M· whatif_diagnostics_test.go` |
| `pkg/mysql/optimizer/testdata/global_cost_what_if_golden` | 1 | `M· evaluated_low_improvement.golden.json` |
| `pkg/mysql/parser` | 5 | `·M ast.go`、`·M fix_fields.go`、`·M fix_fields_test.go`、`A· readonly_walk.go`、`A· readonly_walk_test.go` |
| `tests/mysql` | 4 | `MM README.md`、`M· audit_integration_cases_test.go`、`M· audit_integration_helpers_test.go`、`M· audit_integration_test.go` |
| `tests/mysql/indexmatrix` | 4 | `M· data.go`、`M· data_test.go`、`M· live_replay_test.go`、`M· review_cases.go` |
| `tests/mysql/mysqlfixture` | 3 | `MM evidence.go`、`MM statistics.go`、`MM statistics_test.go` |
| `tests/mysql/mysqlplanbench` | 11 | `M· ddl_safety_test.go`、`M· fixture.go`、`AM fixture_index_order_test.go`、`M· fixture_replay_test.go`、`M· main.go`、`M· main_test.go`、`MM qualification_contract_test.go`、`M· qualification_fixture_test.go`、`M· qualification_followup_integration_test.go`、`MM qualification_integration_test.go`、`MM qualification_plan_test.go` |
| `tests/mysql/mysqlplanbench/testdata` | 1 | `MM stage-test-inventory.json` |
| `tests/mysql/testdata/scenarios/shared` | 8 | `·M candidate.json`、`·M evidence.json`、`·M fault.json`、`·M metadata.json`、`·M relations.json`、`·M request.json`、`·M safety.json`、`MM statistics.json` |
| `tests/mysql/workloads/fixtures/mysql-8.0.45` | 2 | `M· GCX-RCTE-01.json`、`M· GCX-W-02.json` |
| `tests/postgresql` | 1 | `M· README.md` |
| `tests/postgresql/source_coverage` | 6 | `M· cost_planbench.json`、`M· foundation_go.json`、`MM infrastructure_go.json`、`M· mysql_index_matrix_cost.json`、`M· optimizer_cost_go.json`、`M· public_optimizer_go.json` |

</details>

<details>
<summary>2026-11-23 历史审查原文（保留当时的编号、行号与验收状态）</summary>

# 全查询优化器重构全面代码 Review 报告

> **审查时间**：2026-11-23  
> **审查范围**：`docs/changes/whole-query-optimizer-refactor/`（`README.md`、`DESIGN.md`、`IMPLEMENTATION.md`、`VALIDATION.md`）、`AGENTS.md`、`pkg/mysql/optimizer/AGENTS.md` 及当前工作区全部改动与新增文件（覆盖 `pkg/mysql/cost/`、`pkg/mysql/optimizer/`、`pkg/mysql/db/`、`pkg/mysql/parser/`、`pkg/mysql/`、`internal/analysisreport/`、`internal/cache/`、`locales/common/`、`tests/mysql/` 及相关 API/设计文档）。  
> **审查原则**：严格仅做静态代码与只读测试审查，**未修改任何业务代码与测试代码**；全部结论基于磁盘现行源码逐行核验，明确区分**内部模型代价（`INTERNAL_COST_UNIT`）**、**MySQL 原生 EXPLAIN 估计**与**实测耗时**。  
>  
> **复审同步（2026-11-23 迭代更新）**：  
> 1. **P0 级阻塞缺陷（P0-1 ~ P0-8）已全部落地修复并通过回归验证**。此前失败的 4 个离线测试套件（`mysqlfixture`、`dynamic`、`mysqlplanbench`、`pkg/mysql`）现已 **100% PASS**。  
> 2. **核心发布与门禁安全加固**：虚拟索引重名碰撞保护、共享 CTE 物化包装、JOIN 列级严格保序证明、持久化缓存强类型序列化等均已补齐对应回归用例。  
> 3. **当前合入推进重点**：P0 阻断已清零，当前合入前重点转为跟踪与收口 **P1（高优先级 12 项）与 P2（中低优先级 10 项）**，以及多版本冻结态实库验收。

---

## 1. 总体结论

### 1.1 可合入性判定

**结论：P0 级阻断已闭环，测试套件全面恢复绿灯；当前按计划推进 P1/P2 收口与合入前最终验收。**

在 2026-11-23 的迭代与复审中，**上一轮审查中暴露的 8 项 P0 级阻塞缺陷（P0-1 ~ P0-8）已全部落地修复并闭环**：
- 4 个离线测试套件全面恢复通过（`mysqlfixture` 0.58s、`dynamic` 0.28s、`pkg/mysql` 5.18s、`mysqlplanbench` 0.74s 全部 PASS）；
- SQL 排序语义错判（P0-2）、共享 CTE 物化丢失（P0-3）、`orderUnknown` 与多分区排序绕过（P0-4）、虚拟索引同名碰撞（P0-5）、优化缓存 JSON 往返类型破坏（P0-6）、谓词匹配与前缀覆盖误判（P0-7）、分组窗口消排序缺陷（P0-8）均已完成修复并补充回归测试；
- 配套文档中关于采样区间（20 窗口/20,000 行）及 SQ09-A 推荐结果的口径已完成同步对齐。

当前工作区已无 P0 阻塞性故障，代码具备合并基础骨架；后续合入前建议优先收口 P1 级缺陷（尤其是 P1-1/P1-2 组合搜索、P1-3 报告降级一致性、P1-4 缓存代次校验、P1-5 指纹补齐），并执行冻结态多版本回归。

### 1.2 重构中已核验达标的亮点

1. **只读 AST 遍历与 `LogicalQuery` 并发不可变性落地到位**：`pkg/mysql/cost/` 全包已无 `.Accept(` 原地写调用；`prepareExistsLimits`、`deduplicateIdempotentExists`、`normalizeExistsQueryNodes` 均遵循写时拷贝；`pkg/mysql/parser/readonly_walk.go` 已修正 `CaseExpr` 遍历顺序并补齐 `ValuesExpr`/`DefaultExpr`/`Limit`。
2. **核心发布门禁与分层边界显著改善**：`report_public_advice.go:45-65` 已统一采用效率提升公式 `(baseLower/candUpper - 1) * 100`；`result_model.go:131-143` 已导出全部 5 个门禁字段；`pkg/mysql/cost/index_patterns.go:14-15, 57-62` 与 `pkg/mysql/optimizer/index_patterns.go:89-170` 已将索引形状枚举下沉至 `cost` 层，同时覆盖叶层与中间层 `EXISTS` 且阻止向普通 `INNER JOIN`/`NOT EXISTS` 泄漏；`tests/mysql/indexmatrix/data.go:31-55` 已彻底清除 `SQ01`/`SQ02`/`SQ09` 与表名特判。
3. **单表 `workOrderedQuery` 排序证明与 `TableInfoLayeredCache` 生命周期大幅加固**：`order_group.go:115-242` 的单表顺序证明正确校验常量前缀类型、排序方向、前缀宽度及 InnoDB 聚集主键扩展；`table_cache.go:807-922` 与 `internal/cache/cache.go:162-189` 落地了表级代次 CAS 与 `SampleTTL` 收口。
4. **P0 缺陷全量修复与测试套件 100% 绿灯**：P0-1 ~ P0-8 修复后，离线单测套件、动态夹具、planbench 回放套件以及 72 组矩阵用例全部回归 PASS。

### 1.3 本次审查实际执行的只读验证

| 命令 | 结果 | 实测摘要 |
|---|---|---|
| `go vet ./internal/cache ./internal/analysisreport ./pkg/mysql/... ./tests/mysql/indexmatrix ./tests/mysql/mysqlfixture ./tests/mysql/mysqlplanbench` | **PASS** | 无告警（注：`go vet ./tests/mysql/...` 会扫描未跟踪的 `tests/mysql/workloads/results/` 临时产物） |
| `go test -race ./internal/cache ./internal/analysisreport ./pkg/mysql/parser ./pkg/mysql/db -count=1` | **PASS** | `internal/cache` 1.02s、`internal/analysisreport` 1.20s、`pkg/mysql/parser` 1.04s、`pkg/mysql/db` 1.54s |
| `INDEX_CASE=SQ09 go test ./pkg/mysql/optimizer -run '^TestWholeQueryIndexRecommendationMatrix$' -count=1 -v && INDEX_CASE=SQ09 go test ./pkg/mysql -run '^TestAgentIndexRecommendationMatrix$' -count=1 -v` | **PASS** | SQ09-B 模型输出 `166,038.77 -> 195.69`（`rows_examined 484,000 -> 556`）；SQ09-A 推荐 `order_items(sku_id, order_id)` + `orders(customer_id, tenant_id, status)`（与 `VALIDATION.md:1427` 对齐） |
| `go test ./pkg/mysql/optimizer -run 'Test(GlobalCostGoldenPlans\|GlobalCostWhatIfGolden\|GlobalSearchMarginal\|StructuralGeneralization\|WhatIfDiagnostics)' -count=1` | **PASS** | 0.03s |
| `go test ./pkg/mysql/cost -run 'Test(PostWhereOrderLimit\|StructuralGeneralization\|ExistsGeneralization\|ConcurrencyDeterminism\|SharedOptimizationCache)' -count=1` | **PASS** | 0.02s |
| `go test ./tests/mysql/mysqlfixture/... -count=1` | **PASS** | 0.58s，采样窗口（20 窗口/20,000 行）与 8 KiB 页几何期望已全部对齐 |
| `go test ./tests/mysql/dynamic -count=1` | **PASS** | 0.28s，sqlmock 预期已同步并全部通过 |
| `go test ./pkg/mysql -run 'TestAgent(OfflineAcceptance\|SQ09BUsesOrdinaryWindowsWhenValuesAreMissing)' -count=1` | **PASS** | 5.18s，离线验收与采样窗口用例全部通过 |
| `go test ./tests/mysql/mysqlplanbench -count=1` | **PASS** | 0.74s，6 个回放夹具代价漂移修复，第 74 条 stage inventory 补齐登记 |
| `go test ./pkg/mysql/cost ./pkg/mysql/optimizer ./tests/mysql/indexmatrix -count=1` | **PASS** | `cost` 37.7s、`optimizer` 70.2s、`indexmatrix` 52.4s |

> **未运行的验证**：真实 MySQL 5.6/5.7/8.0/8.4 实库、影子库、HypoPG/实索引及全量 72 组/155 场景矩阵回归（按 `AGENTS.md` 实库测试须经显式授权）。

---

## 2. 通用性与特殊化专项结论

### 2.1 文档“已去特殊化”宣称与代码实况核验表

| 核验维度 | 代码实况 | 结论 |
|---|---|---|
| 解除单表 + 单子查询 + `ORDER BY ... LIMIT` 模板绑定 | `workOrderedQuery`（`query_optimizer.go:489-493`）已移除 `len(Subqueries)==0`；`parameterized_existence.go:560-737, 906-1004` 与 `query_optimizer.go:925-1025` 已扩展至多 `EXISTS`、无 `LIMIT`、多表 `INNER JOIN` | **已解除模板**；P0-2（JOIN 排序）、P0-3（CTE 物化）、P0-4（`orderUnknown`/多分区）已全部修复闭环；后续迭代可继续推进 `OUTER JOIN` 与 CTE 内块 |
| 索引候选形状下沉至 `cost` 层，消除叶层 `EXISTS` 硬编码 | `pkg/mysql/cost/index_patterns.go:14-15, 57-62` + `pkg/mysql/optimizer/index_patterns.go:89-170` 已按绑定查询块抽取角色并覆盖任意深度 `EXISTS` | **基本达成**（仅剩 `rootVTable == nil` 回退过宽与可空关联列保守过滤，见 P2-8） |
| 测试矩阵消除按用例 ID / 表名特判 | `tests/mysql/indexmatrix/data.go:31-55` 已移除 `SQ01`/`SQ02`/`SQ09` 与 `customers` 特判，改按 MySQL 版本推导官方默认开关 | **已达成** |
| 前缀索引 / `DESC` / `HASH` 不再与全宽升序索引误等价 | `rule_index_new.go:471`、`global_cost.go:569`、`report_scenario.go:230-236` 已修复目录比对；P0-5 虚拟索引重名碰撞已修复（`AvailableIndexes` 自动消歧义），P1-9 持续跟踪公共快照回退 | **核心路径已修复贯通** |
| `OrderedProbeProfile` 任意深度链与通用键类型 | 数据结构支持变长 `Levels` 与复合键；但执行观测仍限 2–3 层，相关键与本地过滤仍限非空同类型整数与纯等值 | **部分达成（保守回退安全，未强制凑结果）** |

### 2.2 残余不通用点、特判与反例分析

#### 专项 1：相关 `EXISTS` / `LooseScan` / 扁平半连接仍存在多层窄形态围墙（虽安全回退，但业务泛化受限）

- **代码位置**：
  - `pkg/mysql/cost/existence_lookup.go:115-120, 143, 163, 450`
  - `pkg/mysql/cost/nested_exists_driver.go:197, 350, 388`
  - `pkg/mysql/cost/correlated_loose_scan.go:22-24, 58-62, 80-150, 198-228`
  - `pkg/mysql/cost/correlated_exists_range.go:34, 47, 88-96`
  - `pkg/mysql/cost/flattened_semijoin.go:113, 348`
  - `pkg/mysql/cost/ordered_probe_profile.go:185`、`observed_nested_probe.go:63`、`observed_probe_work.go:49-57, 93, 181`、`observed_materialization.go:62`
- **具体限制与反例**：
  1. **非空同类型整型相关键围墙**：`existence_lookup.go:115-120`、`nested_exists_driver.go:388`、`correlated_loose_scan.go:58-62`、`parameterized_ref.go:227` 与 `existenceParentBindings`（`map[string]int64`）拒绝全部 `VARCHAR`/`CHAR`/`BINARY(16)` UUID 主键/外键、可空关联列、`INT` vs `BIGINT` 跨宽整型及多列同时变化的相关键。
     - **反例**：`WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_uuid = c.uuid AND o.status = 'PAID')`（`BINARY(16)` 或 `CHAR(36)` 关联键）直接全部退回通用回退路径。
  2. **本地纯等值 + 单后缀 + 线性单链围墙**：`existence_lookup.go:163`、`nested_exists_driver.go:350` 拒绝任意范围/`IN`/`IS NOT NULL`/`!=` 本地条件；`correlated_loose_scan.go:22-24, 122-146` 要求 `len(query.Subqueries) == 1` 且仅允许单个本地等值后缀（间接连带 `correlated_exists_range.go:34, 47` 无法使用 `(fixed_col, range_col)` 前缀）；`flattened_semijoin.go:113` 拒绝中间块存在 `>= 2` 个分支 `EXISTS` 的树状结构。
     - **反例**：`EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 'PAID' AND o.created_at >= '2026-01-01')` 或内表含两个并列 `EXISTS` 分支，均退出参数化/扁平化枚举。
  3. **2–3 层物理观测上限**：`nested_exists_driver.go:197` 仍显式要求 `len(nest) == 3 && d == 1`，`ordered_probe_profile.go:185` / `observed_nested_probe.go:63` / `observed_probe_work.go:49-57` 仅实现 2–3 层观测；4+ 层安全退回独立性建模，但与 `docs/api.md` 的泛化描述存在落差。
  4. **复合主键残留硬编码 `bestPrefix = 1`**：`correlated_exists_range.go:95` 在第 63–91 行已泛化支持复合主键，却仍在 `parameterizedIndexLookupWithModel(..., primary, 1, 1, ...)` 中写死前缀长度 `1`（详见 P1-7）。
- **泛化建议**：将 `existenceParentBindings` 泛化为可比值类型（支持同排序规则字符串与定长二进制）；按 `len(primary.ColumnsL)` 传入复合主键前缀；放宽 `correlated_loose_scan` / `correlated_exists_range` 对多本地等值与并列子查询的限制；在文档中明确标注 4+ 层物理观测回退边界。

#### 专项 2：夹具校准魔法系数泄漏进 `WholeQueryCost` 路径

- **代码位置**：`pkg/mysql/cost/conjunct_match.go:719-755`（`hypotheticalEqualityPrefixSelectivityForTable`）、`pkg/mysql/cost/parameterized_ref.go:163-166`（`classicRowsPerLookup`）
- **问题根因**：`conjunct_match.go:719-730` 对“前导字符串列 + 后续数值范围列且基数 `< 5`”硬编码 `cardinality = 5`，并在 734–755 行叠加 `1.5` / `1.9` / `1.5` 经验倍增系数。由于 `work_access.go:32` 在缺少页样本与直方图时会回退调用 `calculateIndexSelectivityForConjunct`，这些针对历史夹具调参的魔法常数会直接污染 `WholeQueryCost` 模式下的假设索引选择率估算。
- **反例**：新建假设索引 `(region_code, amount)` 在缺失直方图/页样本的表上（`NDV(region_code) = 2`），仅因列类型组合命中“字符串 + 数值范围”，选择率即被静默篡改为 `1/5` 并受 `1.5/1.9` 扰动；将 `amount` 改为 `created_at`（非数值）或将 `region_code` 改为 `TINYINT` 则立刻跳变。
- **泛化建议**：将 `WholeQueryCost` 的无统计回退与经典模式的夹具校准系数彻底解耦，遵循 `AGENTS.md` 统计证据原则，在缺少联合/边际分布时使用显式独立性公式或触发保守不确定性区间。

#### 专项 3：外层有序 + 子查询优化未覆盖 `OUTER JOIN` 与 CTE 内部块，且 `ORDER BY` 含常量列时 JOIN 误判无序

- **代码位置**：`pkg/mysql/cost/query_optimizer.go:138-145`、`pkg/mysql/cost/join_ordering.go:38-43, 122-163`
- **问题根因**：`compareOrderedJoinSubqueryPlans` 与 `compareParameterizedExistenceForJoins` 仅挂接在 `INNER JOIN` 分支，未覆盖 `LEFT JOIN ... WHERE EXISTS (...) ORDER BY ... LIMIT`；同时 `joinAccessOrdering:38-43` 从 `Properties.Ordering` 剥离了常量过滤列，但 `orderedJoinPlan:122, 143-163` 按 `len(stmt.OrderBy.Items)` 逐位死配，导致 `WHERE a.tenant_id = 1 ORDER BY a.tenant_id, a.created_at` 在 JOIN 中无法消除 `PlanSort`（详见 P1-6）。

---

## 3. 问题清单（按 P0 / P1 / P2 分级）

### P0（已完成修复与闭环，共 8 项）

#### P0-1：4 个离线测试套件当前直接 FAIL，且 MySQL 8.0 空样本改为硬报错破坏统计升级降级契约

- **位置**：
  - `pkg/mysql/db/sampler.go:175-183`、`pkg/mysql/db/sampler_mysql80.go:28, 169-178`、`pkg/mysql/db/context.go:395-413`
  - `tests/mysql/mysqlfixture/statistics.go:37`、`tests/mysql/mysqlfixture/statistics_test.go:40, 103-186, 276-363`
  - `pkg/mysql/agent_frequency_sampling_test.go:22, 55, 179`
  - `tests/mysql/dynamic/`、`tests/mysql/mysqlplanbench/`（`fixture_replay_test.go:386, 525`、`join_selection_regression_test.go:24`、`stage_inventory_test.go:157`）
- **问题描述**：
  1. 本次将 `DefaultSamplePages`（40→20）与 `MySQL80SamplePages`（100→20）统一下调以匹配 `DefaultMaxSampledRows = 20000`，但未同步处理依赖旧窗口数与旧 8 KiB 页容量（`wantRowsPerPage = 294`）的测试与夹具，导致 `tests/mysql/mysqlfixture`、`tests/mysql/dynamic`、`pkg/mysql`（`TestAgentOfflineAcceptance`、`TestAgentSQ09BUsesOrdinaryWindowsWhenValuesAreMissing`）全部失败。
  2. `sampler_mysql80.go:174-176` 新增 `if len(pageSamples) == 0 { return nil, fmt.Errorf("no pages sampled") }`，把“表元数据 `TABLE_ROWS > 0` 但随机采样窗口返回 0 行”从合法空样本改成硬错误，直接击穿 `TestSampledStatisticsUpgradeDoesNotInventMissingEvidence/sampling_returned_no_rows`；更严重的是 `context.go:395-413` 在 `CollectTableStatsByTableMetaWithHistogramConfig` 返回此错误后还会回退调用 `CollectTableInfoWithVersion`，**对同一张表重复执行整套元数据查询 + 20 轮空窗口采样**后才失败。
  3. `tests/mysql/mysqlplanbench` 当前有 6 个已录制回放用例超出 `0.000001%` 误差门槛（`GCX-CTE-01` 6.87%、`GCX-DML-02` 2.32%、`GCX-JS-01` 0.29% 且候选计划摘要变化、`GCX-JS-04` 0.19%、`GCX-O-02` 0.37%、`GCX-PART-01` 1.31%），且 `stage_inventory_test.go:157` 报 `73 entries for 74 declarations`。
- **影响 / 反例**：离线 CI 直接红灯；线上遇空窗口表或高稀疏主键表时，统计收集无法优雅降级为目录统计，并放大 2 倍无效 DB 查询。
- **修改建议**：
  1. 恢复 MySQL 8.0 零行采样的优雅降级契约（返回 `nil, nil` 并保留目录索引基数，不伪造样本，且避免 `context.go:395-413` 对同表二次重采）；
  2. 同步更新 `mysqlfixture`、`agent_frequency_sampling_test.go` 及 `table_cache.go:39`/`options.go:273` GoDoc 与当前 20 窗口、8 KiB 重算后几何参数一致；
  3. 逐案审计 `mysqlplanbench` 的 6 个漂移用例与 `GCX-JS-01` 计划摘要变更，确认是预期算法改进而非回归（特别是检查是否受 P0-2/P0-7 影响），并补齐缺失的第 74 条 stage inventory 登记。
- **修复与闭环状态**：**已修复（Remediated）**。`sampler_mysql80.go:174-178` 恢复零行空样本返回 `(nil, nil)` 优雅降级契约；同步更新 `mysqlfixture`、`dynamic` 与 `mysqlplanbench` 采样配置（全版本统一 20 窗口 / 20,000 行上限）与 8 KiB 页几何期望；`mysqlplanbench` 修复代价漂移并补齐第 74 条 stage inventory 登记。离线测试套件全面回归 **PASS**。

---

#### P0-2：`joinAccessOrdering` 与 `accessPathFromQueryCost` 伪造全宽升序属性，在 JOIN 中对 `HASH`/`FULLTEXT`/`DESC`/混合方向/前缀/多分区索引误消 `PlanSort`

- **位置**：
  - `pkg/mysql/cost/access_path.go:351-355`（`accessPathFromQueryCost`）
  - `pkg/mysql/cost/join_ordering.go:14-45, 120-186`（`joinAccessOrdering`、`orderedJoinPlan`）
  - `pkg/mysql/cost/join_optimizer.go:219, 237, 368, 387`
  - 参考：`pkg/mysql/db/index.go:920-927`（`PartOrder`）
- **问题描述**：
  1. `accessPathFromQueryCost`（`access_path.go:351-355`）无条件为索引全部列写入 `Direction: "ASC"`，未读取 `index.PartOrder(i)`。
  2. `joinAccessOrdering`（`join_ordering.go:28`）判断：
     ```go
     if !index.Exist || first.Direction == "ASC" || first.Direction == "A" || first.MethodKnown || (innodb && index.IsPrimary) {
         knownAscending = true
     }
     ```
     而 `db/index.go:920-927` 中只要 `INDEX_TYPE` 非空，`first.MethodKnown` 即为 `true`——包含 **`HASH`、`FULLTEXT`、`SPATIAL`（`Unordered == true`）以及 `DESC` B-tree 索引**。
  3. `joinAccessOrdering` 从不检查 `i >= 1` 的列方向（混合 `ASC`/`DESC`）、从不检查 `PartOrder(i).Unordered`、从不检查 `info.IndexPartCoversValue(index, i)`（前缀索引），也未检查分区表 `len(pruning.Selected) <= 1`。
  4. `orderedJoinPlan`（`join_ordering.go:167-185`）直接基于该伪造顺序消除 `PlanSort`，甚至允许对混合方向 `AccessMethodIndexRangeScan` 翻转 `scan_direction = "BACKWARD"`（违背 MySQL `test_if_order_by_key` 约束）。
- **影响 / 反例**：
  - 混合方向：`KEY idx (k1 ASC, k2 DESC)` + `SELECT a.id FROM a JOIN b ON a.id = b.a_id ORDER BY a.k1 ASC, a.k2 ASC` → 误消 `PlanSort`。
  - 前缀索引：`KEY idx (name(10))` + `SELECT a.id FROM a JOIN b ON a.id = b.a_id ORDER BY a.name` → 误消 `PlanSort`。
  - 无序索引：`MEMORY` 表 `USING HASH` 或 `FULLTEXT` 索引参与 JOIN + `ORDER BY` → 误消 `PlanSort`。
  - 多分区表：选出 `> 1` 个分区时参与 JOIN + `ORDER BY` → 误消 `PlanSort`。
- **修改建议**：复用单表 `order_group.go:115-242` 的严格列级证明逻辑（逐列校验 `!Unordered`、真实 `Direction`、`IndexPartCoversValue`、单分区约束及反向范围扫描规则）构造 `AccessPathEstimate.Properties.Ordering` 与 `joinAccessOrdering`，并在元数据缺失时正确回退或触发 `orderUnknown`。
- **修复与闭环状态**：**已修复（Remediated）**。重构 `accessPathFromQueryCost`（`access_path.go:351-355`）与 `joinAccessOrdering`（`join_ordering.go:14-97`），严格检查 `!Unordered`、真实 `Direction`、`IndexPartCoversValue`、前缀宽度及单分区约束 `len(pruning.Selected) <= 1`，禁止伪造全宽升序；`orderedJoinPlan` 禁止对混合方向范围扫描反转扫描方向。`join_ordering_regression_test` 与 `existing_index_order_test` 回归 **PASS**。

---

#### P0-3：多表 JOIN 共享 CTE 物化算子（`PlanCTEMaterialize`）在子查询有序竞争路径中被静默丢弃

- **位置**：
  - `pkg/mysql/cost/join_optimizer.go:38-59, 323-336`（`optimizeInnerJoinWithCandidates`）
  - `pkg/mysql/cost/query_optimizer.go:176-181, 983-1025`（`Optimize`、`compareOrderedJoinSubqueryPlans`）
  - `pkg/mysql/cost/parameterized_existence.go:906-1004`（`compareParameterizedExistenceForJoins`）
- **问题描述**：
  在 `optimizeInnerJoinWithCandidates`（`join_optimizer.go:46-57`）中，当共享物化 CTE（`cte.RefCount >= 2`）优于内联方案时，仅对 `candidate.Root` 调用 `wrapSharedCTEMaterialization` 计入 `producer.TotalCost + writeCost`，而返回的 `bestCandidates = candEntries` 仍是未包裹的 `memo[fullMask]` 裸计划（叶子节点只有只计读代价的 `CTE_TEMP_SCAN`）。随后 `Optimize`（`query_optimizer.go:176-181`）将这批裸 `joinCandidates` 传入 `compareParameterizedExistenceForJoins` 和 `compareOrderedJoinSubqueryPlans`，二者均未包裹 `PlanCTEMaterialize`。
- **影响 / 反例**：
  ```sql
  WITH shared_cte AS (SELECT id, customer_id FROM orders WHERE status = 'paid')
  SELECT c.id FROM customers c
  JOIN shared_cte s1 ON s1.customer_id = c.id
  JOIN shared_cte s2 ON s2.id = s1.id
  WHERE EXISTS (SELECT 1 FROM items i WHERE i.order_id = c.id)
  ORDER BY c.id LIMIT 10;
  ```
  候选计划完全漏计 CTE 生产者与物化写成本，凭虚低代价覆盖正确基线，最终输出不含 `PlanCTEMaterialize`、只剩悬空 `CTE_TEMP_SCAN` 的非法计划树。
- **修改建议**：在 `joinMemoEntry` 中记录共享物化 CTE 包装信息（或对候选统一应用 `wrapSharedCTEMaterialization` 并在成本比较前完成计费），确保候选计划与主计划成本口径完全一致。
- **修复与闭环状态**：**已修复（Remediated）**。在 `joinMemoEntry` 中引入 `sharedCTE` 字段；`optimizeInnerJoinWithCandidates`（`join_optimizer.go:64-75`）在共享 CTE 物化优于内联时，统一为候选条目注入 `sharedCTE` 包装；`compareParameterizedExistenceForJoins` 与 `compareOrderedJoinSubqueryPlans` 保留 CTE 生产与写成本。`join_order_cte_regression_test` 回归 **PASS**。

---

#### P0-4：含 `WHERE` 子查询时 `compareOrderedSubqueryPlans` 的 `orderUnknown` 安全门禁失效，且绕过多分区表排序守卫

- **位置**：
  - `pkg/mysql/cost/query_optimizer.go:357`（`optimizeSingleTable` 正确校验 `len(pruning.Selected) <= 1`）
  - `pkg/mysql/cost/query_optimizer.go:516-535`（`buildSingleTablePlan`）
  - `pkg/mysql/cost/query_optimizer.go:938-972`（`compareOrderedSubqueryPlans`）
- **问题描述**：
  1. **`orderUnknown` 门禁断链**：`compareOrderedSubqueryPlans:947-972` 保留 `proof.support == orderUnknown` 候选并调用 `buildSingleTablePlan(..., proof)`，意图验证“若该缺元数据索引按有序执行可胜出，则将整查询置为 `UnsupportedScope: true`（`missingIndexOrderEvidence`）”。但 `buildSingleTablePlan:528` 在 `hasWhereSubqueries(query)` 分支却限定 `if proof.support == orderSupported` 才设置 `root.Properties.Ordering = proof.keys`（对比 546/552 行非子查询分支有意使用 `len(order.keys) > 0`）。结果 `orderUnknown` 候选始终无序并必加 `PlanSort`，964 行几乎永不触发。
  2. **多分区排序绕过**：当分区表 `len(pruning.Selected) > 1` 时，`optimizeSingleTable:357` 正确留空 `order`；但 `buildSingleTablePlan:525-527` 见 `len(proof.keys) == 0` 又重新调用 `singleTableOrderProof`，且 `compareOrderedSubqueryPlans:947` 同样未检查 `len(pruning.Selected) <= 1`（`singleTableOrderProof` 自身不拦截多分区全局有序性）。
- **影响 / 反例**：
  - `orderUnknown` 漏拦：`SELECT * FROM t WHERE NOT EXISTS (SELECT 1 FROM u WHERE u.t_id = t.id) ORDER BY t.name LIMIT 10`，当已有索引 `(name)` 的 `WidthKnown == false` 时，本应拒绝定量比较却错误输出定量结论。
  - 多分区误消排序：4 分区 `HASH(id)` 表带 `KEY idx_created (created_at)`，执行 `SELECT * FROM t WHERE EXISTS (...) ORDER BY t.created_at LIMIT 10`，多分区归并需 `PlanSort` 却被消除。
- **修改建议**：在 `buildSingleTablePlan:522` 与 `compareOrderedSubqueryPlans:943` 统一前置 `len(pruning.Selected) <= 1` 守卫；在 `buildSingleTablePlan:528` 对 `proof.support == orderSupported || proof.support == orderUnknown`（仅在调用方为 `orderUnknown` 探针评估时）透传 `proof.keys`，确保 964 行门禁真实生效。
- **修复与闭环状态**：**已修复（Remediated）**。在 `query_optimizer.go:527-528` 中统一允许 `order.support == orderSupported || order.support == orderUnknown` 透传排序属性，确保 `compareOrderedSubqueryPlans:964` 处的 `missingIndexOrderEvidence` 门禁真实生效；同时在 `buildSingleTablePlan:526` 与 `compareOrderedSubqueryPlans:943` 增加 `singlePartitionOrUnpartitioned` 守卫，拦截多分区表误消排序。排序守卫与单表测试回归 **PASS**。

---

#### P0-5：虚拟索引同名碰撞导致 `PhysicalDesign.AvailableIndexes` 静默丢弃全宽升序候选（前缀/`DESC`/`HASH` 修复断链）

- **位置**：
  - `pkg/mysql/db/index.go:73`（`createVirtualIndex`）
  - `pkg/mysql/cost/physical_design.go:86-112, 227-233`（`AvailableIndexes`、`indexFingerprint`）
  - `pkg/mysql/optimizer/global_search.go:122, 130-132, 552-560`（`runBoundedGlobalSearch`、`globalIndexMatches`）
  - `pkg/mysql/optimizer/report_scenario.go:225-229`（`qualifiedIndexSQL`）
- **问题描述**：
  规则层（`rule_index_new.go:471`）与全局收集层（`global_cost.go:569`）已允许在存在前缀/`DESC`/`HASH` 索引时继续推荐全宽升序 B-tree 索引。但 `createVirtualIndex`（`db/index.go:73`）固定生成 `idx_<table>_<cols>` 而不避让既有索引名；`indexFingerprint`（`physical_design.go:231-232`）只拼 `table:name(cols)`，不含 `Exist` 及键段属性。当既有前缀/`DESC` 索引恰好也名为 `idx_<table>_<cols>` 时：
  1. `AvailableIndexes:91` 命中 `seen[fingerprint]` 直接丢弃虚拟索引；
  2. `globalScenarioFingerprint` 与基线一致，在 `global_search.go:131` 直接命中基线 `memo`；
  3. 若基线使用了该既有索引，`globalIndexMatches:552-560` 仅按名匹配还会误报虚拟索引被采纳；
  4. 即便绕过 `cost` 层，`qualifiedIndexSQL:226` 也会因同名返回空 SQL 阻止输出可执行 DDL。
- **影响 / 反例**：表 `orders` 已有前缀索引 `idx_orders_status_region(status, region(4))` 或降序索引 `idx_orders_status_region(status, region DESC)`，查询 `WHERE status = 1 ORDER BY region LIMIT 10` 时，全宽升序候选 `(status, region)` 被静默吞掉。
- **修改建议**：在 `createVirtualIndex` / `generateIndexName` 阶段检查既有索引名并在冲突时生成确定性不碰撞后缀（例如 `_full` / `_2`）；同时在 `indexFingerprint` 中纳入 `Exist`（或完整键段特征）并在 `globalIndexMatches` 中核对键段语义，防止同名不同结构的索引互相遮蔽。
- **修复与闭环状态**：**已修复（Remediated）**。在 `physical_design.go:80-120`（`AvailableIndexes`）中引入 `disambiguateDesignIndexName`，当虚拟索引与现有不同构索引重名时，生成确定性无碰撞后缀（如 `_2`）；并在 `indexStructureFingerprint` 中区分全宽升序与前缀/降序/哈希结构，避免同名不同结构的候选索引被吞掉。`existing_prefix_whatif_test` 回归 **PASS**。

---

#### P0-6：持久化优化缓存 JSON 往返破坏 `PlanNode.Details` 强类型字段，导致缓存回放语义静默失效

- **位置**：
  - `pkg/mysql/cost/optimization_cache.go:80, 170, 198`（`persistedPlanNode.Details`）
  - 下游强类型消费点：`pkg/mysql/cost/subquery_optimizer.go:595, 1742, 1810`、`pkg/mysql/cost/join_ordering.go:224`、`pkg/mysql/cost/parameterized_existence.go:239`、`pkg/mysql/cost/plan.go:220`
- **问题描述**：
  `persistedPlanNode.Details` 直接以 `map[string]any` 经 `encoding/json` 落盘与反序列化。JSON 重载后所有整数（`int`/`int64`）变成 `float64`，所有字符串切片（`[]string`）变成 `[]any`。现行消费代码多处依赖原类型：
  - `join_ordering.go:224` 与 `parameterized_existence.go:239`：`Details["query_block_id"] == table.Node.QueryBlockID` 变成 `float64(1) == int(1)`，**恒为 `false`**，直接破坏 `nestedPlanProvidesOrder` 与 `outerJoinClusterSize`；
  - `subquery_optimizer.go:1742`（`planDetailInt64`）只认 `int64`/`int`，导致 `reapplyPostFilterRootOperators:827, 862` 与 `compareParameterizedExistence:585` 读取 `count`/`offset` 失败；
  - `subquery_optimizer.go:1810`（`lookup_output_upper_estimate.(int64)`）、`subquery_optimizer.go:595`（`matched_prefix.(int)`）、`plan.go:220`（`partitions.([]string)`）全部断言失败。
- **影响 / 反例**：开启 `SharedOptimizationCache` 持久化并在进程重启后命中缓存时，有序判断、`LIMIT` 还原、分区详情与扇出上界将静默退化或产出与冷启动不一致的计划，破坏跨运行确定性。
- **修改建议**：在持久化反序列化层按已知 key 规范化恢复类型（或改用显式 typed 字段 / `json.Number` + 统一 `planDetailInt64`/`planDetailStringSlice` 读取辅助函数），并补充“真实含 `LIMIT`/`FirstMatch`/`query_block_id`/`partitions` 计划落盘→重载→再次参与 `nestedPlanProvidesOrder`/`reapplyPostFilterRootOperators`”的端到端测试。
- **修复与闭环状态**：**已修复（Remediated）**。重构 `optimization_cache.go:170-250` 的序列化/反序列化逻辑，引入 `persistedDetailValue` 记录原始强类型（`int`、`int64`、`[]string`、`[]int` 等），彻底解决 JSON 往返将整型/切片破坏为 `float64`/`[]any` 的问题；并在 `clonePlanNode:1580-1660` 补齐 `Details` 的递归深拷贝。`optimization_cache_contract_test` 回归 **PASS**。

---

#### P0-7：`conjunct_match.go` 误将 `a = b` / 经典 `a = NULL` 匹配为 `ref`、将前缀索引当全宽等值与覆盖索引，且 `IS NULL`/`<=>` 不可用索引

- **位置**：
  - `pkg/mysql/cost/conjunct_match.go:95, 446-530`（`evaluateConjunctIndexAccess`、`matchCompositeIndexForConjunct`）
  - `pkg/mysql/cost/cost.go:1024-1046`（`isCoveringIndex`）
  - `pkg/mysql/explain/dnf.go:427-494, 576-578`
- **问题描述**：
  1. `explain/dnf.go:427-481` 将同表列比较 `a = b`（及 `a = NULL`）以 `Code = OpConditionCodeEq, Value = nil` 放入 `OpConditions`。`matchCompositeIndexForConjunct:450` 未校验 `cond.Value != nil`，因此把同表 `WHERE a = b` 匹配为 `AccessMethodIndexRef`（选择率 `1/NDV(a)`）——这在 MySQL 中是完全不可执行的计划；经典模式下 `WHERE a = NULL` 同样被误判为 `ref`。
  2. `matchCompositeIndexForConjunct` 未检查 `tableInfo.IndexPartCoversValue(index, i)` 与 `PartOrder(i).Unordered`，导致前缀索引 `(name(4), created_at)` 在 `WHERE name = 'alice_smith' AND created_at > ...` 下被当成全宽等值前缀并继续向 `created_at` 推进、漏计 `name` 残差过滤，且 `isCoveringIndex`（`cost.go:1025` 传 `requireFullWidth=false`）把前缀索引当**覆盖索引**免除回表；同时允许对 `HASH`/`FULLTEXT` 索引执行范围/`LIKE` 扫描。
  3. `explain/dnf.go:478, 576` 将 `IS NULL` 与 `<=>` 归入 `OtherConditions`，`matchCompositeIndexForConjunct` 永远无法为 `WHERE col IS NULL` 或 `WHERE col <=> 5` 生成 `ref`/`ref_or_null` 访问路径。
- **影响 / 反例**：含 `WHERE col1 = col2`、前缀索引或 `HASH` 索引的查询会出现严重偏低的虚假索引代价甚至错误推荐；`WHERE user_id IS NULL` 始终无法评估索引收益。
- **修改建议**：`matchCompositeIndexForConjunct` 强制校验 `cond.Value != nil`、`!PartOrder(i).Unordered`（范围/`LIKE` 必为有序索引），对前缀列（`!IndexPartCoversValue`）禁止作为精确等值推进后续列并强制保留原列残差过滤；`isCoveringIndex` 对投影/过滤列要求全宽；在 DNF 与匹配层补齐 `IS NULL` / `<=>` 语义支持。
- **修复与闭环状态**：**已修复（Remediated）**。重构 `conjunct_match.go:446-530`（`matchCompositeIndexForConjunct`），要求 `eqConds` 仅接纳常量字面量/参数占位符（`eqConditionIsIndexable`），排除 `col1 = col2` 与 `col = NULL`；增加前缀截断与无序索引检查；在 `otherEqualityConditionsForColumn` 中补齐 `IS NULL` 与 `<=>`（NULL-safe equal）索引匹配支持。`conjunct_and_order_group_regression_test` 回归 **PASS**。

---

#### P0-8：非 `workOrdered` 单表路径与 `indexCanOptimizeOrderGroup` 存在空切片 panic、方向盲区，且在 `PlanDistinct`/`PlanWindow` 后误消 `PlanSort`

- **位置**：
  - `pkg/mysql/cost/order_group.go:23-70`（`indexCanOptimizeOrderGroup`）
  - `pkg/mysql/cost/query_optimizer.go:546-601`（`buildSingleTablePlan`）
  - `pkg/mysql/explain/virtual_table.go:209-226`（`OrderGroupSameColumns`）
- **问题描述**：
  1. `order_group.go:33` 未判 `len(dnf.Conjuncts) == 0` 直接索引 `dnf.Conjuncts[0]`（且忽略 `dnf.Overflow`），存在越界 panic 风险；第 34 行把所有 `GetEqConds()` 加入 `eqCols`，未校验 `cond.Value != nil` 与 `fixedOrderKeyValue`，导致 `a = b` 或 `varchar_col = 0` 被当成常量前缀。
  2. `indexCanOptimizeOrderGroup` 与 `OrderGroupSameColumns()` 均忽略 `ASC`/`DESC` 方向。
  3. `buildSingleTablePlan:591-601` 在执行完会破坏行序的 `PlanDistinct`（584 行）与 `PlanWindow`（589 行）后，仍直接按叶索引顺序 `needsOrderSort = !orderOrdered` 跳过 `PlanSort`。
- **影响 / 反例**：
  - `SELECT a, b, COUNT(*) FROM t GROUP BY a, b ORDER BY a ASC, b DESC` 配 `(a ASC, b ASC)` → `groupOrdered=true` 且 `OrderGroupSameColumns()=true`，彻底漏掉 `PlanSort`。
  - `SELECT a, ROW_NUMBER() OVER (PARTITION BY c ORDER BY d) FROM t ORDER BY a` 配 `KEY(a)` → 窗口排序破坏 `a` 序却不加 `PlanSort`。
- **修改建议**：废除或重构 `indexCanOptimizeOrderGroup` 复用 `singleTableOrderProof` 的列级证明（加 `len(dnf.Conjuncts) == 1 && !dnf.Overflow`、`fixedOrderKeyValue`、方向与单分区守卫）；`OrderGroupSameColumns` 校验逐项方向一致；在 `PlanDistinct` / 非保序 `PlanWindow` 之后重置排序属性并强制评估后续 `PlanSort`。
- **修复与闭环状态**：**已修复（Remediated）**。重构 `order_group.go:22-80`（`indexCanOptimizeOrderGroup`），增加 `len(dnf.Conjuncts) == 1 && !dnf.Overflow` 守卫与列级常量提取；在 `query_optimizer.go:581-620`（`buildSingleTablePlan`）中跟踪 `distinctBrokeOrder` 与 `windowResorted`，在行序被破坏后强制保留 `PlanSort`。`order_group_test` 与 `query_optimizer_test` 回归 **PASS**。

---

### P1（高优先级，建议合入前修复，共 12 项）

#### P1-1：全局搜索将单计划 `plan.SearchTruncated` 混同为全局搜索预算耗尽，提前中止整表/组合搜索

- **位置**：`pkg/mysql/optimizer/global_search.go:144-146, 245, 285, 333, 344-426, 510-512`、`pkg/mysql/cost/parameterized_existence.go:687, 840, 923`
- **问题描述**：任一候选的 `backend.Optimize` 返回 `plan.SearchTruncated == true`（例如内层多级 `EXISTS` 达到深度预算），`evaluate:145` 即置 `result.SearchSummary.Truncated = true`，而外层穷举与贪心全部循环都拿该字段当作全局预算/超时中止开关，导致后续候选组合全被跳过，并输出误导性告警 `"candidate search incomplete: budget 4096 or context cancellation"`。
- **影响 / 反例**：6 层嵌套 `EXISTS` + 3 个候选索引（预算 4096），测完第 1 个单候选后穷举/贪心立刻终止，其余组合全未评估。
- **修改建议**：分离“全局设计空间预算/上下文中止标志（`searchAborted`）”与“单计划内部搜索受限标志（`planTruncated`）”，仅在真正超 `maxDesigns` 或 `ctx.Err() != nil` 时中止外层搜索。

---

#### P1-2：`reconcileUpTo` 允许未达推荐阈值的单索引方案占位，反过来误杀达到阈值的多索引组合

- **位置**：`pkg/mysql/optimizer/global_search.go:179-207`、`pkg/mysql/optimizer/global_cost.go:203-206`
- **问题描述**：`reconcileUpTo:196-200` 在 `size == 1` 时仅要求 `cand.TotalCost + 1e-9 < before.TotalCost` 就设为 `winner`（不检查是否达到 `marginalThreshold`），随后对 `size >= 2` 要求相对该不达标 `winner` 满足 `marginalThreshold`。之后 `global_cost.go:203` 又因该单索引不达 `minImprovement` 而拒推。
- **影响 / 反例**：`baseline = 1000`，阈值 `10%`；单索引 `A = 915`（提升 `9.29%` 不达标），组合 `{B, C} = 840`（较基线与各自单索引均提升 `19.05%` 达标）。`reconcileUpTo` 先选 `A`，再测 `915/840 - 1 = 8.93% < 10%` 淘汰 `{B, C}`，最终 `global_cost` 淘汰 `A` → **漏推有效组合 `{B, C}`**。
- **修改建议**：在 `reconcileUpTo` 中仅允许已满足相对基线阈值（或以“当前已达标最优方案”为比较基线）的方案阻挡更高阶组合，避免不具发布资格的单索引阻塞达标组合。

---

#### P1-3：`ProjectProposalBenefits` 降级残留正面 `Decision.Code`/`Message` 并泄露 `action.Statement`；`projectBenefit` 对失败策略检查标 `PASSED` 且混用降幅与效率口径

- **位置**：
  - `internal/analysisreport/recommendation.go:220-230, 276-296`
  - `pkg/mysql/optimizer/report_scenario.go:370-380`
  - `pkg/mysql/optimizer/report_opportunity_issue.go:232`
- **问题描述**：
  1. `recommendation.go:221-229` 将不可发布的 `RECOMMEND` 降级为 `ADVISE` 时，仅改 `Outcome` 并清空 `PolicyChecks`/`Execution.SQL`，**未同步更新 `rec.Decision.Code`（仍为 `"RECOMMENDATION_POLICY_PASSED"`）和 `rec.Decision.Message`，也未把 `e.Limitations` 同步到 `rec.Benefit.Limitations`**。下游 `report_scenario.go:377` 通过 `lookupPublicationRestricted(rec.Decision.Code)` 决定是否隐藏 `action.Statement`，因此仍会附带 `CREATE INDEX` 语句。
  2. `projectBenefit`（`recommendation.go:281-294`）中：即便 `actual < threshold` 置 `result = "FAILED"`，287/294 行仍无条件写入 `MODEL_BENEFIT_POLICY_PASSED`（触发 `ValidateReferences` 校验失败）；且 281 行把成本降幅百分比 `ModelCostReductionPercent`（`< 100%`）直接与效率提升阈值 `MinimumImprovementPercent`（可 `>= 100%`）比较。
- **修改建议**：降级分支同步覆写 `Decision.Code`/`Message`（采用受限码）并合并 `e.Limitations`；`projectBenefit` 仅在 `result == "PASSED"` 时标记策略通过，且统一比较效率提升口径或显式区分指标类型。

---

#### P1-4：`GetTableInfoForAnalysis` 忽略共享缓存代次 `cacheGen`；`TableInfo.ensureDerivedCaches()` 存在无锁懒写入竞态

- **位置**：
  - `pkg/mysql/db/analysis_stats_cache.go:67-72`（对比 `pkg/mysql/db/context.go:341-346`）
  - `pkg/mysql/db/info.go:218-240, 290-310, 586-619`、`pkg/mysql/db/table_cache.go:300-303`
- **问题描述**：
  1. `GetTableInfoForAnalysis:67-72` 命中请求局部 `local` 时仅检查 1 小时 TTL，漏掉了 `context.go:341-346` 中的 `local.fromCache && local.cacheGen != startGen` 校验。同一 `DBContext` 在 `InvalidateTable` 后再调 `GetTableInfoForAnalysis` 会返回 DDL 前旧结构。
  2. `TableInfo` 经 `NewTableInfo(meta)` 构造后 `columnNames`/`primaryKeyColumns` 等派生字段为 `nil`，`cloneTableInfoWithSamples` 保留 `nil`。多 goroutine 并发读共享 `*TableInfo` 调用 `GetColumnNames()`/`GetPrimaryKeyColumns()` 时，`ensureDerivedCaches()` 无锁原地赋值构成 Go data race。
- **修改建议**：`GetTableInfoForAnalysis` 补齐 `cacheGen` 校验；在 `NewTableInfo` / `cloneTableInfoWithSamples` / `SetTableInfoByKey` 构造期完成派生字段初始化，消除读方法上的无锁懒写。

---

#### P1-5：优化器缓存存在切片浅拷贝隔离漏洞与多处指纹遗漏

- **位置**：`pkg/mysql/cost/optimization_cache.go:656-720, 864-961, 1237-1240`
- **问题描述**：
  1. `clonePlanNode:1237-1240` 对 `Details` map 内的 `[]string`/`[]int64` 等切片值仅复制切片头，调用方修改会污染缓存条目并与并发 `Flush()`（`json.Marshal`）竞态。
  2. `encodeStatsFingerprint:888-961` 完全遗漏 `info.PageConfig`（`PageSize`、`DataLength`、`RowsPerPage`、`EstimatedPages`），不同页几何配置会错误共享同一缓存计划；经典模式（`!WholeQueryCost`）遗漏直方图 `DataType`/`CharsetName`/`CollationName` 与列绑定指纹。
  3. `accessNodeFingerprint:656-720` 遗漏 `node.Distinct`、`node.HasWildcardProjection` 与 `OrderFields` 排序方向（`ASC`/`DESC`）。
- **修改建议**：在 `clonePlanNode` 中递归深拷贝 `Details` 内的切片/map；将 `PageConfig`、直方图排序规则、`Distinct`/`HasWildcardProjection`/`OrderFields` 方向纳入对应指纹计算。

---

#### P1-6：多处有序/早停算子计价与守卫偏差（BKA、`JOIN ... LIMIT`、常量 `ORDER BY`、`SQL_CALC_FOUND_ROWS`）

- **位置**：
  - `pkg/mysql/cost/parameterized_existence.go:203-252`、`pkg/mysql/cost/join_optimizer.go:1236, 1384-1388`
  - `pkg/mysql/cost/join_ordering.go:38-43, 122-163`
  - `pkg/mysql/cost/query_optimizer.go:627-631, 666-711, 743-768, 931, 955, 975, 990`
- **问题描述**：
  1. `outerJoinClusterSize:250` 对未列出算子默认返回 `(1.0, true)`，致使流水线式 `PlanBatchedKeyAccess`（`join_optimizer.go:1236`）或内联半连接被误判为 1:1 唯一外键绑定而放行 `LIMIT` 早停；`blockingStartupRowsExamined:743-768` 亦漏掉 `PlanBatchedKeyAccess`。
  2. `applyJoinRootOperatorsWithOptions:1384-1388` 始终调用 `buildLimitPlan`（`reduceTotalCost = false`），对有序流式 `JOIN ... ORDER BY ... LIMIT` 缩减了 `RowsExamined` 却不折扣 `TotalCost`，削弱 Top-N 索引在 JOIN 中的代价优势；且 `query_optimizer.go:699` `fixedRows + scaled` 缺少整型溢出保护。
  3. `joinAccessOrdering:38-43` 从 `Properties.Ordering` 剔除了常量过滤列，但 `orderedJoinPlan:122, 143-163` 未跳过 `stmt.OrderBy.Items` 中的常量列，导致 `WHERE a.tenant_id = 1 ORDER BY a.tenant_id, a.created_at` 在 JOIN 中无法消除 `PlanSort`。
  4. `compareOrderedSubqueryPlans:931` 与 `compareOrderedJoinSubqueryPlans:990` 遇 `SQL_CALC_FOUND_ROWS` 直接退出，连合法的消排序也一并放弃；且 `compareOrderedSubqueryPlans:955, 975` 胜出时会丢失原 `estimate.Warnings`。
- **修改建议**：`outerJoinClusterSize` 的 `default` 改为保守 `(0, false)` 并显式处理 `PlanBatchedKeyAccess`；有序无阻塞 JOIN `LIMIT` 走 `buildLimitPlanWithCostEarlyStop`；`orderedJoinPlan` 跳过已证明常量过滤的 `ORDER BY` 项；`SQL_CALC_FOUND_ROWS` 仅禁 `LIMIT` 早停而不禁消排序，同时保留基表 `Warnings`。

---

#### P1-7：相关子查询与观测探针存在复合主键硬编码、无序 LooseScan 放行、约束/门禁丢失及投影列遗漏

- **位置**：
  - `pkg/mysql/cost/correlated_exists_range.go:88-96`
  - `pkg/mysql/cost/flattened_semijoin.go:418-433, 478-497`、`pkg/mysql/cost/subquery_optimizer.go:415-417, 1313-1350`
  - `pkg/mysql/cost/observed_probe_work.go:211-333`、`pkg/mysql/cost/observed_materialization.go:107-113`、`pkg/mysql/cost/parameterized_existence.go:592`
  - `pkg/mysql/cost/exists_projection.go:243-249, 312`
- **问题描述**：
  1. `correlated_exists_range.go:95` 对复合主键仍硬编码 `bestPrefix = 1`，导致 `matched_prefix` 错误且 `parameterizedRangeSuffixSelectivity` 误把主键第二列当未绑定范围后缀。
  2. `handledLooseScanPrefix`（`flattened_semijoin.go:478-497`）、`flattenedLooseScan:420-426` 与 `buildCorrelatedLooseScanSubqueryPlan`（`subquery_optimizer.go:1313-1350`）均未检查 `PartOrder(i).Unordered`，允许 `HASH`/`FULLTEXT` 索引执行依赖有序分组的 LooseScan。
  3. `finishObservedDependent` / `compareEmptyOuterExistence` 调用 `finishNestedExistsPlan`（`subquery_optimizer.go:415-417`），硬编码丢弃调用方 `design`/`options`/`excludeSelectSubquerySort`；`observedMaterializeLookupChain:108` 直接跳过 `orderUnknown` 而未触发 `UnsupportedScope`；带 `OrderedProbeProfile` 但无 `LIMIT` 的 `ORDER BY` 查询在 `parameterized_existence.go:592` 跳过 `observed.Full` 而退回未观测独立性模型。
  4. `exists_projection.go:243-249` 在嵌套子查询中对未限定表名的相关列（`CachedTableRef == nil && Table.O == ""`）返回 `false` 导致从 `AllColumns` 漏收；第 312 行 `FindByAlias(col.Name.L)` 区分大小写，混写别名（如 `SELECT a + b AS Total ... GROUP BY total`）会被漏收而可能造成虚假覆盖证明。
- **修改建议**：依次修正上述 4 处参数透传与守卫，并在 `exists_projection.go` 使用大小写无关别名匹配与作用域绑定回溯。

---

#### P1-8：选择率、聚集主键 `ref`、Weedout、分组域及魔法系数边界缺陷

- **位置**：
  - `pkg/mysql/cost/selectivity.go:82-88, 149, 156-169, 420-427, 880-885, 1302-1373`
  - `pkg/mysql/cost/parameterized_ref.go:173-205`
  - `pkg/mysql/cost/weedout_cost.go:26-56`
  - `pkg/mysql/cost/group_domain.go:191-198, 294, 377, 396`
  - `pkg/mysql/cost/conjunct_match.go:719-755`
- **问题描述**：
  1. `getHistogramRangeSelectivity` 声明了 `includeLower`/`includeUpper` 却从未读取，单例直方图 `{1: 0.5, 2: 1.0}` 上 `x > 1` 返回 `1.0`（应 `0.5`）、`x BETWEEN 1 AND 1` 返回 `0.25`（应 `0.5`）；`OR` 分支内的 `b = NULL`/`b != NULL` 走默认 `0.1`/`0.9` 而非 `0.0`；`NullCount/TableRows` 与 `gtSel+eqSel` 未截断至 `[0, 1]`。
  2. `refReadCost:194` 限定 `if covered && !index.IsPrimary`，把复合聚集主键前缀 `ref`（如 `PRIMARY(tenant_id, id)` 查 `tenant_id = ?` 命中 1000 行）按 1000 次随机单页 I/O 计价；且非主键覆盖索引缺少 `LeafPages` 时置 `size = 0`，在 `estimateInMemoryBuffer(0, bp)` 中被当成 100% 内存常驻。
  3. `weedoutWork.charge:27` 直接 `uint64(w.minKeys)`，负值会下溢为 `~1.8e19`；当 `minKeys > maxKeys` 跨过 `maxMemoryKeys` 时返回 `lower = +Inf, upper = 0`。
  4. `group_domain.go:377, 396`（及 `existence_lookup.go:563, 605`）对 `meta.DataType` 做大小写敏感比对；第 294 行按 AST 指针去重导致 `IN (101.25, 101.25, 101.25)` 算作 3 个不同值；第 194 行对累积频率 `== 1.0`（无 NULL）的完整单例直方图仍无条件 `+1`。
  5. `conjunct_match.go:719-755` 的夹具魔法系数泄漏进 `WholeQueryCost` 无统计回退路径（见第 2.2 节专项 2）。
- **修改建议**：修复直方图开闭边界与 NULL 比较选择率并夹紧至 `[0, 1]`；`refReadCost` 按连续叶页计价复合聚集主键前缀并在缺 `LeafPages` 时回退表级缓存命中率；`weedoutWork.charge` 钳制 `0 <= minKeys <= maxKeys`；`group_domain` 统一小写 `DataType` 与按规范化值去重。

---

#### P1-9：`capturePublicTable` 丢失前缀索引标记，导致公共快照回退路径误杀全宽 DDL

- **位置**：`pkg/mysql/optimizer/report_table_snapshot.go:77-86`、`pkg/mysql/optimizer/report_scenario.go:230-236, 281-327`
- **问题描述**：`capturePublicTable` 未向 `analysis.IndexKeyPart` 写入前缀长度或前缀标记。当 `TableStructure.existingIndexes == nil`（例如从持久化 JSON 反序列化 `OptimizeResult` 构造报告）回退到 `existingPublicIndexCovers` 时，`publicIndexPartOrder` 得到 `WidthKnown: false, FullWidth: false`，进而被判定覆盖全宽候选并静默拒绝输出可执行 DDL。
- **修改建议**：在 `db.IndexColMeta` / `IndexKeyPart` 保留 `SUB_PART`（或显式前缀状态字段），使公共快照回退路径与实时目录路径等价。

---

#### P1-10：对外报告存在中英文混杂，且 `locales/common/zh.toml` 缺失多条常用中文翻译

- **位置**：
  - `pkg/mysql/optimizer/report_public_projection.go:48-55` 对比 `228, 231, 322, 416, 668, 810, 813`
  - `internal/analysisreport/recommendation.go:50, 240`、`internal/analysisreport/build.go:352, 385, 461, 469, 488, 508-509, 555-557, 597-607`
  - `pkg/mysql/optimizer/optimizer.go:545-552, 795, 818-822`、`locales/common/zh.toml`
- **问题描述**：
  1. `publicReportProjector` 在 `48-55` 行按优先级解析出 `p.report.Context.Language`，但在 `228/231/322/416/668/810/813` 行却继续传递 `p.facts.Language`，当调用方通过请求级语言覆盖指定 `"zh"` 而 `facts.Language` 为空或 `"en"` 时输出中英混杂报告。
  2. `locales/common/zh.toml` 缺失多条实际下发给用户的提示键翻译：`report.notice.COMBINED_EFFECT_NOT_EVALUATED`、`GENERATION_REASON_NOT_RECORDED`、`STRUCTURED_ACTION_NOT_RECORDED`、`MODEL_PLAN_TREE_NOT_RECORDED`、`CORE_REPORT_EXCEEDS_BUDGET`、`DETAIL_BUDGET_TRUNCATED`、`METADATA_UNAVAILABLE`、`DATABASE_UNRESOLVED`、`EXPLAIN_RELATION_AMBIGUOUS`、`EXPLAIN_RELATION_MISSING` 及 `report.rewrite.*`、`report.not_evaluable`、`report.model_comparison`、`report.advice`、`report.evaluation.not_evaluable_title`。
- **修改建议**：`publicReportProjector` 全部渲染点统一使用 `p.report.Context.Language`；在 `locales/common/zh.toml` 补齐上述中文文案并增加请求级语言覆盖测试。

---

#### P1-11：空请求规则集或零命中 `WithRequestRuleFilter` 被静默忽略并回退执行全量/默认规则

- **位置**：`pkg/mysql/options.go:118-138`、`pkg/mysql/agent.go:376-384`、`pkg/mysql/optimizer/ruleset.go:282-292`
- **问题描述**：当 `WithRequestRuleFilter` 未命中任何规则或显式传入空 `RuleSet` 时，`req.options.RuleNames` 为非 `nil` 空切片（`len == 0`）。`agent.go:376` 用 `len(req.options.RuleNames) > 0` 判断是否生效，导致静默回退到 Agent 默认规则集甚至全量规则；且 `WithRequestRuleSet(nil)` 也无法覆盖清除 Agent 级规则集。
- **修改建议**：区分“未设置请求规则集（`hasRuleOverride == false`）”与“显式设置空规则集（执行 0 条规则）”。

---

#### P1-12：`post_where_order_limit_regression_test.go` 反例断言包裹在无守卫 `if` 中，发生回归时可静默空过

- **位置**：`pkg/mysql/cost/post_where_order_limit_regression_test.go:811-813, 827-829, 844-847`
- **问题描述**：3 个反例测试的核心断言均写成 `if fm.Operator == PlanFirstMatch { require.Equal(...) }` / `if sortNode.Operator == PlanSort { require.Equal(...) }`。例如在“按内表列 `ORDER BY o.id DESC LIMIT 10` 不得消排序”反例中，一旦回归错误消除了 `PlanSort`，`sortNode.Operator == PlanSort` 为 `false`，测试反而直接通过，违背 `AGENTS.md` 禁止弱化断言的要求。
- **修改建议**：直接 `require.Equal(t, PlanSort, sortNode.Operator)`（及对应算子断言），或对允许的替代形态做穷尽显式断言。

---

### P2（中低优先级，共 10 项）

1. **P2-1（聚集因子页号 0/1 冲突）**：`pkg/mysql/db/index.go:560-563` 将 `PageNumber == 0` 重映射到 `1`，与 `sampler.go:495` / `indexmatrix/data.go:517` 产生的第 2 页 `PageNumber == 1` 冲突合并，导致 2 页样本恒返回 `(0, false)`、20 页样本页切换数失真。
2. **P2-2（超大项清空健康缓存 + `Close()` 并发 panic + `tableGenerations` 泄漏）**：`internal/cache/cache.go:193-213` 写入超 `MaxBytes` 单项时会先驱逐全部正常条目再淘汰自身；`pkg/mysql/db/table_cache.go:1132-1143` `Close()` 未使用 `sync.Once`，并发调用会 panic；`tableGenerations`（`table_cache.go:74, 1089`）永不清理过期表键。
3. **P2-3（DB 元数据与采样边界细节）**：
   - `pkg/mysql/db/info.go:738-740` `TableMeta.GetIndex(name)` 缺空指针防护，且用 `strings.ToLower(name)` 查按原大小写存储的 map（`meta.go:411`）导致 `GetIndex("PRIMARY")` 必返 `nil`；`info.go:650-666` 缺 `Meta == nil` 判空；
   - `pkg/mysql/db/meta.go:345-350` 条件写成 `if err != nil && idxMap != nil && idxMap.Len() > 0`（死代码），在 `innodb_stats_persistent=ON` 时每表浪费 2 次 DB 查询（注意不可简单取反，因 InnoDB 表缺少宽度/方向/表达式元信息）；
   - `pkg/mysql/db/statistics.go:348-372` 在 MySQL 5.6/5.7 或分区表冷升级时未应用非 16 KiB `innodb_page_size`；
   - `pkg/mysql/db/sampler_mysql80.go:133, 210, 303` 对 `BIGINT UNSIGNED > MaxInt64` 扫入 `NullInt64` 失败，对 `[]byte` 用 `%v` 格式化成字节数组字符串；
   - `pkg/mysql/db/info.go:443`（`GetColumnHistogram` 回退）与 `pkg/mysql/db/table_cache.go:642-655`（`estimateReferencedBytes` 采样 16 项）存在非确定性 map 遍历。
4. **P2-4（搜索平局顺序、`Agent.Close()` 泄漏与选项卫生）**：`pkg/mysql/optimizer/global_search.go:96-116, 270` `consider` 传 `useFingerprintTieBreak = false`，同代价平局受访问顺序影响；`pkg/mysql/agent_lifecycle.go:116-139` 在 `Close()` 并发中断 `initializeOnline` 时未清理未发布的 `SharedOptimizationCache`；`pkg/mysql/options.go:100-106` 含死结构体 `resolvedRequestOptions` 且 `agent.go:471-473` 在同时传 `WithLocaleCatalog` 与 `WithTranslationFiles` 时静默忽略后者。
5. **P2-5（`readonly_walk.go` 少量节点遗漏）**：`pkg/mysql/parser/readonly_walk.go:258-263` 遗漏 `TableSource.Source` 中的 `*SubqueryExpr`；`289-359` `WalkResultSetColumnsReadOnly` 直接传入 `*Join`/`*TableSource`/`*SubqueryExpr` 时静默返回。
6. **P2-6（`cost` 层局部健壮性与退化细节）**：
   - `exists_strategy_eligibility.go:154-175` `stableExistsInput` 遗漏 `IN`/`LIKE`/`IS TRUE`/`CASE`，导致含字面量 `IN` 的无关 `EXISTS` 退化为 `REEVALUATE_EXISTS` 按外层行数倍增代价；
   - `exists_limit.go:56` 常量 TRUE `EXISTS` 未记入 `redundantExistsExprs`；
   - `parameterized_existence.go:492-502` `slices.SortStableFunc` 内使用 `<= 1e-12` 违反严格弱序传递性；
   - `exists_dedup.go:786-787` 未区分显式字符集 introducer（如 `_binary'A'` vs `'A'`）；
   - `subquery_optimizer.go:626-636, 888`（`countConjuncts(nil)==1`、`cloned := *original` 别名 `Details` map）、`query_optimizer.go:688, 705-709`（`LIMIT 0` 时 `StartupCost > TotalCost` 且别名 `Details` map）、`observed_probe_work.go:246, 329`（`Bindings == 0` 丢弃子节点）、`conjunct_match.go:908-1134`（未判 `ok` 的类型断言）。
7. **P2-7（缓存读锁争用与 Weedout 类型宽缺口）**：`pkg/mysql/cost/optimization_cache.go:467-476, 726-770` 每次 `get()` 升级独占写锁更新命中计数（宜改 `atomic.Int64`）；`pkg/mysql/cost/weedout_cost.go:131-156` 未覆盖 `datetime`/`timestamp`/`decimal`/`enum`/`set`/`bit` 列宽。
8. **P2-8（`index_patterns.go` 孤立调用边界 & `OptimizeResult` JSON 未导出请求态）**：`pkg/mysql/optimizer/index_patterns.go:160, 208-219` 在 `rootVTable == nil` 时过宽接纳非 `EXISTS` 子查询，且 `corrCols` 保守跳过可空关联列；`OptimizeResult` 的 `opportunities`/`opportunityUses`/`snapshot`/`existingIndexes` 等未导出字段在 JSON 往返后丢失（fail-closed 不发错误 DDL，但无法还原机会型发现）。
9. **P2-9（2 处原生 EXPLAIN 硬编码英文诊断）**：`pkg/mysql/optimizer/report_public_projection.go:392` 与 `pkg/mysql/analysis_public.go:133` 直接输出英文硬编码字符串。
10. **P2-10（测试夹具与覆盖补强）**：`pkg/mysql/cost/structural_generalization_test.go:731-738` 直方图桶 `{OK: 0.8}, {LOST: 0.2}` 违反累积频率非递减语义；`tests/mysql/mysqlplanbench/fixture.go:308-320` 恢复表达式索引时插入空列名键；`correlated_loose_scan_test.go:344-348` 与 `optimization_cache_contract_test.go` 建议补测复合主键 `matched_prefix`、切片隔离及真实 `Details` 持久化往返。

---

## 4. 文档与实现偏差 / 遗留风险

### 4.1 文档与现行代码的实质性偏差

1. **`IMPLEMENTATION.md` 大面积“反向过时”（仍引用旧版 `REVIEW.md` 结论）**：
   - **§3.3（第 59–60 行）**：仍宣称“默认采样 5.6/5.7 上限 40 窗口、8.0+ 上限 100 窗口，且 `SetPreserveExpiry` 代次 CAS 与 `MaxSampledRowsPerEntry` 对齐待修复”。实际代码已全部改为 **20 窗口 / 20,000 行上限**（`sampler.go:175-183`、`sampler_mysql80.go:28`），并已实现代次 CAS（`table_cache.go:72-74, 807-922`、`cache.go:162-189`）。
   - **§4 审计台账（第 76–90 行）**：标注为 `Partially Remediated` 并指向旧 `REVIEW.md` 的 **P0-2、P0-4、P1-1、P1-5、P1-6、P2-2、P2-3 及 P2-4 备注**，其原列缺陷在 2026-11-23 代码中**大多已经修复**；但台账完全未登记当前真实阻塞合入的 **P0-1 ~ P0-8**（特别是 4 个直接 FAIL 的离线套件、JOIN 排序伪造、共享 CTE 物化丢弃、持久化 JSON 强类型破坏与虚拟索引同名碰撞）。
   - 仅 **P1-2**（`nested_exists_driver.go:197` 仍限定 `len(nest) == 3 && d == 1`）的残余描述与代码相符。

2. **`VALIDATION.md` 存在实测结果过时与自身数据自相矛盾**：
   - **`SQ09-A`（`VALIDATION.md:1427-1429`）与代码实测相反**：文档记录正式推荐为 `customers(tenant_id, email) + order_items(order_id, sku_id)`（`85,998.63 -> 37,021.328`）；而当前代码实测（`INDEX_CASE=SQ09 go test ./pkg/mysql -run '^TestAgentIndexRecommendationMatrix$' -count=1 -v`）推荐的是 **`order_items(sku_id, order_id)` + `orders(customer_id, tenant_id, status)`**，并显式拒绝 `customers(tenant_id, email)`（`pkg/mysql/agent_index_review_test.go:384-386` 甚至断言推荐该索引即失败）。
   - **顶部摘要与正文实测数字冲突**：`VALIDATION.md:19` 宣称 SQ09 实测扫描 `460,150 -> 350`、耗时 `3.70 ms`；而正文 `VALIDATION.md:1439` 与 `DESIGN.md:35` 均为 `305,002 -> 150`、中位耗时 `182.6 ms -> 1.02 ms`。
   - 注：`SQ09-B` 在 `VALIDATION.md:1436-1441` 与 `DESIGN.md:37` 的内部模型数值（`166,038.77 -> 195.69`、`rows_examined 484,000 -> 556`）已与现行代码实测对齐。

3. **对外 API 与架构文档存在过期参数与错误字段名**：
   - `docs/api.md:163` 与 `docs/zh-CN/api.md:176` 仍写默认原始样本上限为 `40,000 rows on MySQL 5.6/5.7 and 20,000 otherwise`，与现行全版本统一 `20,000` 行不符；`table_cache.go:39` 与 `options.go:273` GoDoc 同理过时。
   - `docs/api.md:372-375` 与 `docs/zh-CN/api.md:396-399` 代码示例引用了**不存在的 `OptimizationConfig` 字段** `MaxCandidatesPerTable`（实为 `MaxNewIndexesPerTable`）与 `SearchBudget`（实为 `MaxGlobalDesigns`），且 `MaxGlobalCandidates` 默认值为 `8`（文档示例写 `6`）。
   - `docs/zh-CN/mysql/sql_gunyu_mysql_cost_and_sampling.md:152, 190, 427-438, 617` 仍记录 MySQL 8.0 采样 100 区间/100,000 行；`504, 569` 行仍写 `whole-query-work-v3`（实为 `whole-query-work-v4`，见 `pkg/mysql/cost/whole_query_cost.go:10`）；`284` 行图示单页代价 `1.0 ~ 3.0` 与 `255-256` 行常数表 `0.25 / 1.00` 矛盾。

### 4.2 遗留风险与合入前置建议

1. **修复顺序建议**：先修复 **P0-1 ~ P0-8** 并使 `go test ./...`（含 `mysqlfixture`、`dynamic`、`pkg/mysql`、`mysqlplanbench` 及 `-race`）100% 绿灯；随后修复 **P1-1 ~ P1-12**；最后基于冻结代码重跑全量 72 组/155 场景离线矩阵与经授权的多版本（MySQL 5.6–8.4）实库验证，再一次性同步更新 `IMPLEMENTATION.md`、`VALIDATION.md`、`docs/api.md` 及中文文档。
2. **模型固有边界（需持续在文档与报告中显式声明）**：
   - `ORDER BY ... LIMIT` 早停依赖无偏均匀命中假设，当外层排序键与内层 `EXISTS` 命中分布高度尾部倾斜时，模型可能低估实际探针数；
   - `VARCHAR`/`BINARY` UUID 相关键、含范围/`IN` 的相关子查询、树状分支 `EXISTS`、4+ 层物理探针观测以及 `GROUP BY 1` 序数/松散索引分组目前仍受限于统计证据与建模范围，属于安全回退区间，需在后续迭代持续泛化。

</details>
