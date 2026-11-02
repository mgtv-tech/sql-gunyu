# PostgreSQL 剩余工作路线图

## 目的

本文记录当前 `dev-pg` 合并完成后仍未交付或尚未完成验收的 PostgreSQL 工作，并给出可逐项实施的顺序。

本文是执行路线图，不替代以下事实来源：

- 已实现和规划中的规则：`docs/postgresql_sql_rules.md`；
- 当前能力、限制和发布证据：`docs/postgresql_release.md`；
- 架构和 Provider 约束：`docs/postgresql_support_plan.md`；
- 测试要求：`docs/testing.md`；
- 旧原型与当前实现的对应关系：`docs/postgresql_prototype_reconciliation.md`。

规则只有在代码、测试、文档和要求的真实数据库证据全部完成后，才能从“规划”改为“已实现”。不能仅因旧原型存在同名代码而标记完成。

## 当前基线

基线提交 `257c63fa0e97a14a05af6984b3f7168069697109` 提供独立 PostgreSQL 流水线和 58 项能力；后续评估补齐后的当前状态为：

- PostgreSQL 独立流水线、公共分析契约、Parser、Binder、Metadata、JSON EXPLAIN、静态规则、计划规则、B-tree 索引建议、内部 whole-query cost 和可选 HypoPG 已实现；
- 当前共有 193 项规则或推荐能力：141 条由默认 Registry 注册（100 AST、24 EXPLAIN、17 BOTH），`AnalyzeDDL`/`AnalyzeDDLBatch` 另有 critical 与 warning DDL/迁移/安全规则，`PG.INDEX_RECOMMENDATION` 由 Agent 在组合证据满足时附加；规划剩余 37 项均为 info；
- hash aggregate 已区分 Hashed/Mixed 的估算输入/输出载荷与实际 spill；expression/partial/trgm 的限定候选 action 已实现。本组按用户要求只运行四项定向单元测试，历史 CI/实库通过不覆盖这些变更；
- MySQL 迁移评估的三项 WHERE 索引缺口已补齐，迁移组核心检测为 55/55；新规则实库验收入口已提供但本次未执行，PG16/17 发布矩阵仍按 R0.2 验收；
- `make ci` 已通过；
- PostgreSQL 17.10 真实库验证已完成；
- PostgreSQL 16 真实库发布矩阵和经审查的双版本 replay fixture 尚未完成；
- 规划表剩余 37 项均为 info（命名/COMMENT/风格及部分 runtime info）；warning 规划项已实现核心检测，但多数仅有离线单元测试，不能当作 PG16/17 发布验收；
- 用户数据 sampling、参数化 SQL、通用非 B-tree/partial/expression index 成本与收益评估、FDW/custom path 仍未完整支持。

## 状态定义

- `[ ]`：未开始或没有满足完成定义；
- `[~]`：已有部分基础能力，但仍不能作为完整公开能力；
- `[x]`：代码、测试、文档和所需证据全部完成。

每次只选择一个工作包。完成后更新本文件状态，并在 `docs/postgresql_sql_rules.md` 或 `docs/postgresql_release.md` 更新对应事实，避免多个文档状态不一致。

## 实施顺序

### 统一入口与分阶段分析

MySQL 本阶段已按这些需求实现。PostgreSQL 构造函数仍会立即连库，这次不能算多引擎统一完成。

- [ ] 构造 Agent 只校验并保存配置，不连接、不探测服务器
- [ ] 空连接可做静态分析；非空非法 DSN 是配置错误，连通性和认证失败留到在线阶段
- [ ] `Analyze` 是唯一综合入口：先做静态准备，再由同一个 Agent 续接在线分析
- [ ] `AnalyzeStatic` 始终不访问数据库；`Explain` 只返回原生计划，不运行完整综合分析
- [ ] 在线连接、服务器属性和缓存延迟初始化，并处理并发、失败重试、取消和关闭
- [ ] 服务器语义未探测时不折叠标识符，也不完成依赖版本或大小写的检查；探测后再绑定
- [ ] 部分失败同时返回已完成证据和错误；解析失败不是零问题成功，连接失败保留静态结果
- [ ] 同一次综合分析返回执行阶段和本次已采集的 Explain

### R0：补齐发布和下游接入阻塞项

这是当前最高优先级。完成本阶段前，不应宣布 PostgreSQL 16/17 正式发布，也不应大规模扩展规则。

#### R0.1 PostgreSQL Agent 连接配置

- [ ] 为 `postgresql.NewAnalysisAgent` 增加安全的公开 `search_path` 配置；
- [ ] 增加有界连接池配置，至少包括最大打开连接数和最大空闲连接数；
- [ ] 将配置传入 `pkg/postgresql/db.ConnectionConfig`，不能在 Agent 中继续固定使用空配置；
- [ ] 明确配置是否进入 Agent identity、planning-context identity 和缓存隔离；
- [ ] 拒绝空 schema、非法 identifier 和不安全的字符串拼接；
- [ ] 保持默认行为向后兼容，未经明确配置不改变调用方 session 语义。

完成定义：

- 公共 Option、Go doc、API 文档和 capability 说明一致；
- 覆盖 quoted identifier、多个 schema、连接复用、reset、上下文漂移、缓存不命中和非法配置；
- Agent 组件测试证明每条池连接具有一致的 role、search path 和 planner context；
- 运行 `go test -race ./pkg/postgresql/... -count=1`。

#### R0.2 PostgreSQL 16/17 发布矩阵

- [ ] 在明确授权的 disposable PostgreSQL 16.14 环境运行完整真实库矩阵；
- [ ] 在最终待发布提交上重跑 PostgreSQL 17.10；
- [ ] 校验实际 server major 与 matrix target 一致，版本错误必须 fail；
- [ ] 运行 canonical workload、真实索引校准、无 HypoPG 和 HypoPG 测试；
- [ ] 审核 cleanup，并独立检查无 schema、table、index 和 HypoPG 残留；
- [ ] 生成脱敏、稳定的 PG16/PG17 replay fixture；
- [ ] 人工审查首个语义差异，不机械更新 Golden；
- [ ] 在关闭 fixture update 开关后重新 replay；
- [ ] 只有两个 profile 都通过时，才允许发布 `CALIBRATED_30_PERCENT`。

完成定义：

- PG16 和 PG17 分别有固定 patch/image、执行记录、成本方向、索引使用和误差证据；
- fixture 不包含 DSN、密码、role、hostname、临时 OID、样本行和不稳定 schema；
- `docs/postgresql_release.md` 的支持声明与实际证据一致；
- 若只能完成 PG17，则明确发布为 PostgreSQL 17 preview，不宣称 PG16/17 正式支持。

#### R0.3 合并和版本发布

- [ ] 创建 `dev-pg -> master` 的 Pull Request；
- [ ] 建议使用 squash merge，保留归档分支而不把旧原型开发过程展开到 master；
- [ ] 远端 CI 通过全部离线测试、vet、fixture replay、diff check 和 race；
- [ ] 检查 CGO 构建说明以及 Linux C toolchain；
- [ ] 选择并发布正式版本，PostgreSQL 首次公开支持建议使用 minor 版本；
- [ ] 发布说明准确列出 SUPPORTED、DEGRADED 和 UNAVAILABLE 能力。

完成定义：

- tag 指向经过发布矩阵验证的提交；
- `master`、tag、README、API 文档和 release notes 的支持范围一致；
- 没有未解释的 skip、阈值放宽或测试产物被提交。

### R1：补齐新规则需要的输入契约

这些是后续规则的基础设施。没有相应证据输入时，不应先实现依赖它的规则。

#### R1.1 调用方提供的运行时计划

- [x] 设计只消费、不执行的 PostgreSQL `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON)` 输入 API；
- [x] 明确它与普通 `Analyze`/`Explain` 的不同安全边界；
- [~] 扩展 NativePlan，已类型化 actual rows、loops、Rows Removed、temp blocks、sort method 和 hash batches；workers、JIT 与 trigger 仍待补齐；
- [~] 明确缺字段、未知版本、未知扩展节点和畸形 JSON 的降级行为；节点运行时字段已覆盖，顶层 JIT/trigger 仍待补齐；
- [x] 禁止库代码为了获得这些字段而执行 `EXPLAIN ANALYZE`。

完成定义：

- 公共 DTO/JSON/error contract、fixture 和文档完成；
- PG16/PG17 fixture 覆盖 scan、join、sort、hash、parallel、partition、JIT 和 trigger；
- 证明传入 DML 的运行时计划不会导致库再次执行 DML；
- malformed、partial、unknown-node 和版本缺字段有稳定诊断。

#### R1.2 Batch/migration 分析契约

- [ ] 设计多语句迁移批次输入，不能放宽普通单 SQL Agent 的 one-statement 契约；
- [ ] 保留语句顺序、显式事务、SAVEPOINT 和 statement location；
- [ ] 提供批次内 schema state 演进模型；
- [ ] 明确哪些结论只使用 batch 文本，哪些仍需要连接 catalog；
- [ ] 不执行迁移 SQL。

完成定义：

- 覆盖事务未关闭、嵌套事务、同表多次 ALTER、先 ADD 后 VALIDATE、enum value 使用顺序；
- parser 错误能定位到批次中的语句和字符位置；
- 单语句公共 API 行为保持兼容。

#### R1.3 Policy 和 workload evidence

- [ ] 定义 request-level policy 输入，覆盖 schema qualification、时区列、RLS、迁移超时和规则例外；
- [ ] 定义脱敏、聚合后的 workload evidence，不接受原始生产样本行；
- [ ] 定义 observation window、统计 reset 时间、调用频率和 predicate/operator family 摘要；
- [ ] 将 policy/workload identity 纳入缓存和结果诊断；
- [ ] 无 policy/workload 时相关规则必须不触发或明确降级。

完成定义：

- 公共 API、JSON、稳定排序、并发和缓存隔离测试完成；
- 同一输入确定性输出，反转 map/输入顺序不改变结果；
- 文档明确数据最小化和敏感信息边界。

### R2：完善现有能力的降级项

#### R2.1 用户数据 sampling

- [x] 删除没有生产读取路径的 `WithSamples`/`SamplesEnabled` 预留配置；
- [ ] 若未来新增 sampling，设计显式、受控、可重复的新能力与 API；
- [ ] 只在调用方显式启用且权限允许时读取用户数据；
- [ ] 使用固定 seed 或稳定策略，输出不得依赖无序样本；
- [ ] 设置严格的行数、页数、时间、并发和数据库请求预算；
- [ ] 采样数据只形成统计摘要，不进入日志、fixture 或公共结果；
- [ ] 覆盖权限不足、空表、分区表、宽列、超时和取消。

完成定义：

- 当前 `CapabilitySamples` 稳定报告 unavailable，不暗示可通过配置启用；
- 默认路径仍不读取用户行；
- benchmark、并发测试、race 和真实库安全审计通过；
- 新增 sampling 必须经过独立公共 API、语义、安全和兼容性评审。

#### R2.2 参数化 SQL

- [ ] 决定支持 generic plan、调用方提供参数类型/值，还是继续明确不支持；
- [ ] 区分 unknown 类型、generic/custom plan 和 plan cache mode；
- [ ] 参数值不得泄露到日志、诊断和 fixture；
- [ ] 未完整实现前继续稳定返回 `UnsupportedParameterizedSQL`。

完成定义：

- generic/custom 语义和 capability 有清晰契约；
- 正例、反例、NULL、数组、类型歧义和敏感参数测试齐全；
- PG16/PG17 原生计划差异有真实证据。

#### R2.3 非 B-tree、partial 和 expression index

已完成的限定候选路径（`PG.EXPRESSION_INDEX_CANDIDATE`、`PG.PARTIAL_INDEX_CANDIDATE`、
`PG.TRGM_LIKE_CANDIDATE`）：

- [x] 直接 lower(text) 的结构化 AST、稳定 fingerprint、builtin IMMUTABLE/可见性及确定性 collation 证明；
- [x] WHERE AND 对标量 IS NULL / IS NOT NULL 的直接蕴含、同绑定等值索引键和小子集统计筛选，不生成业务值谓词；
- [x] pg_trgm 扩展所属且可访问的 GIN/GiST opclass，schema-qualified DDL 与未知已有索引的保守抑制；
- [x] 缺证据返回解释而不生成 action，静态路径不生成特殊索引 DDL；
- [x] 四项定向单元测试覆盖正反例、边界、语言、确定性、转义和 catalog 错误；未执行全量、race、性能及真实库。

下列通用模型和发布验收仍未完成，不能把限定候选实现等同于整个 R2.3 完成：

- [ ] 完成 operator/operator class/access method 匹配模型；
- [ ] 扩展到任意函数签名、collation、operator 和 access method 的合法性证明；
- [ ] 通用 partial predicate implication、已有索引等价性及代表性 workload 证据；
- [ ] 超出 lower(text) 的结构化 expression 设计与匹配；
- [ ] GIN/GiST/SP-GiST/BRIN/Hash 分别定义适用范围、写入代价和不可评估原因；
- [ ] PG16/17 原生 catalog、实际创建索引及 EXPLAIN 使用/收益验证；
- [ ] 特殊候选的成本/what-if 支持；当前不送入普通列 B-tree 模型。

后续从下列已完成的限定路径逐步泛化：

1. expression index 合法性诊断；
2. partial index 已有索引识别和 implication；
3. `pg_trgm` GIN/GiST；
4. JSONB GIN operator class；
5. BRIN correlation/range workload；
6. 其他 access method。

完成定义：

- 每种 access method 有正例、反例、边界、已有索引抑制、可执行 DDL 和真实 EXPLAIN 证据；
- persistent index shape 不依赖当前 predicate literal；
- extension 不存在或权限不足时安全降级；
- 文档中的 capability 从 DEGRADED 调整时有相应测试证据。

#### R2.4 Cost/what-if 未覆盖范围

- [ ] typed histogram interpolation；
- [ ] 更完整的 extended statistics dependency/MCV 组合；
- [ ] FDW/custom scan 的明确 provider 或 `NOT_EVALUABLE` 分类；
- [ ] 更完整的 PostgreSQL join search、parameterized path 和 pathkey 模型；
- [ ] hash/sort spill 内存边界；
- [ ] temporary/session-local object 的安全上下文模型；
- [ ] runtime、locking 和 write-amplification 只能作为限定性估算，不表述为实测耗时。

完成定义：

- 每个新增模型记录 PG17 源码参考函数、项目简化和 fallback；
- baseline/candidate 的 provider、identity、scope 和 unit 一致；
- 无 NaN、Inf、负行数或负成本；
- canonical 方向、索引使用、输出行数和 30% 声明范围分别验证。

### R3：实现不依赖新公共输入的高价值规则

这一批可以在现有 AST、catalog 和普通 EXPLAIN 基础上逐条实现。建议每个 Pull Request 只包含一个语义紧密的规则组。

#### R3.1 Join 和访问路径

MySQL 迁移评估中的三个 WHERE 索引缺口已经完成：

- [x] `where_audit.index_invalid_op`：`PG.PREDICATE_EXPRESSION` 在精确绑定列存在普通 B-tree 搜索键时使用 catalog 增强证据；
- [x] `where_audit.check_has_index`：`PG.WHERE_COLUMN_WITHOUT_INDEX` 检查直接 WHERE 列缺少 catalog 搜索键；
- [x] `where_audit.combine_index_leftmost`：`PG.COMPOSITE_INDEX_LEADING_COLUMN` 检查已有普通多列 B-tree 的前导列约束。

这些窄规则不替代 `PG.FILTER_COLUMN_WITHOUT_USABLE_INDEX`。后者现已补齐独立核心诊断：要求大关系、归一化后高选择性的匹配原生扫描，且整个 Filter 可归属到同一绑定列；expression、partial、BRIN、GIN、GiST 和 opclass 等不确定覆盖保守抑制。具体边界见规则表。

- [x] `PG.JOIN_COLUMN_TYPE_MISMATCH`；
- [x] `PG.JOIN_COLUMN_WITHOUT_INDEX`；
- [x] `PG.PREDICATE_TYPE_MISMATCH`；
- [x] `PG.FILTER_COLUMN_WITHOUT_USABLE_INDEX`；
- [x] `PG.PARTITION_KEY_NOT_FILTERED`；
- [ ] `PG.PARTITION_FANOUT`；
- [x] `PG.ORDER_BY_WIDE_VALUE`。

验收重点：operator resolution、binary-coercible cast、collation、outer join、组合索引前缀、Hash/Merge Join 反例、小表反例、分区 plan-time/runtime pruning。

#### R3.2 查询语义和确定性

- [x] `PG.DISTINCT_ON_ORDER_MISMATCH`；
- [x] `PG.WINDOW_ORDER_REQUIRED`；
- [x] `PG.WINDOW_FRAME_SURPRISE`；
- [x] `PG.DATA_MODIFYING_CTE`；
- [x] `PG.RECURSIVE_CTE_WITHOUT_GUARD`；
- [ ] `PG.UNUSED_CTE`；
- [ ] `PG.SKIP_LOCKED_INCONSISTENT_VIEW`；
- [ ] `PG.NOWAIT_LOCK_FAILURE`；
- [x] `PG.DUPLICATE_OUTPUT_ALIAS`。

验收重点：NULL、peer group、window frame、数据修改 CTE 即使未引用仍执行、递归终止只能给风险提示、锁语义不能自动改写。

#### R3.3 安全和破坏性 SQL

- [x] `PG.COPY_SERVER_FILE`；
- [x] `PG.COPY_PROGRAM`；
- [x] `PG.DROP_DATABASE`；
- [ ] `PG.ROBUST_DDL_GUARD`；
- [ ] `PG.PREFER_IDENTITY_OVER_SERIAL`；
- [x] `PG.TIME_WITH_TIME_ZONE`；
- [ ] `PG.CHAR_TYPE`；
- [ ] `PG.VARCHAR_LENGTH_POLICY`；
- [x] `PG.MONEY_TYPE`；
- [x] `PG.QUOTED_MIXED_CASE_IDENTIFIER`。

验收重点：不回显 COPY PROGRAM 的敏感命令、不执行 SQL、不把合法 PostgreSQL 设计描述成错误、不生成破坏性 action。

### R4：实现 catalog/statistics 规则

本阶段依赖准确的 relation、column、constraint、dependency、publication、function 和 privilege metadata。先扩展 metadata，再实现规则；不得在 optimizer 中用 SQL 字符串补齐证据。

#### R4.1 DML 和 schema 风险

- [ ] `PG.DML_AFFECTED_ROWS_EXCEEDS`；
- [x] `PG.INSERT_SELECT_ROWS_EXCEEDS`；
- [x] `PG.UPDATE_KEY_COLUMN`；
- [ ] `PG.TRUNCATE_STATEMENT`；
- [x] `PG.DDL_ON_LARGE_RELATION`；
- [ ] `PG.DROP_COLUMN`；
- [ ] `PG.DROP_TABLE`；
- [x] `PG.RENAME_COLUMN`；
- [x] `PG.RENAME_TABLE`；
- [ ] `PG.ALTER_COLUMN_TYPE`；
- [ ] `PG.DROP_CONSTRAINT`；
- [x] `PG.TABLE_WITHOUT_PRIMARY_KEY`；
- [x] `PG.PRIMARY_KEY_TOO_WIDE`；
- [ ] `PG.TABLE_COLUMN_COUNT_EXCEEDS`。

#### R4.2 索引、约束和统计治理

- [x] `PG.INDEX_COUNT_EXCEEDS`；
- [x] `PG.DUPLICATE_INDEX`；
- [ ] `PG.REDUNDANT_INDEX_PREFIX`；
- [x] `PG.INDEX_KEY_COUNT_EXCEEDS`；
- [ ] `PG.LOW_SELECTIVITY_INDEX`；
- [ ] `PG.UNUSED_INDEX`；
- [x] `PG.FOREIGN_KEY_WITHOUT_CHILD_INDEX`；
- [x] `PG.NULLABLE_UNIQUE_SEMANTICS`；
- [x] `PG.FOREIGN_KEY_ACTION_RISK`；
- [x] `PG.EXPRESSION_INDEX_VOLATILITY`；
- [x] `PG.INDEX_TUPLE_TOO_WIDE`；
- [x] `PG.PARTITION_KEY_MISSING_FROM_UNIQUE`；
- [x] `PG.DEFAULT_PARTITION_GROWTH`；
- [x] `PG.PARTITION_COUNT_EXCEEDS`。

#### R4.3 在线迁移和对象状态

- [x] `PG.ADD_VOLATILE_DEFAULT_REWRITE`；
- [x] `PG.ADD_GENERATED_STORED_REWRITE`；
- [x] `PG.SET_NOT_NULL_BLOCKING`；
- [x] `PG.CONSTRAINT_MISSING_NOT_VALID`；
- [x] `PG.UNIQUE_CONSTRAINT_BLOCKING_BUILD`；
- [x] `PG.CREATE_INDEX_NOT_CONCURRENTLY`；
- [x] `PG.DROP_INDEX_NOT_CONCURRENTLY`；
- [x] `PG.REINDEX_NOT_CONCURRENTLY`；
- [x] `PG.PARTITIONED_INDEX_CONCURRENTLY`；
- [x] `PG.INVALID_INDEX`；
- [x] `PG.DETACH_PARTITION_NOT_CONCURRENTLY`；
- [x] `PG.REFRESH_MATVIEW_BLOCKING`；
- [x] `PG.REFRESH_MATVIEW_CONCURRENTLY_INVALID`；
- [x] `PG.VACUUM_FULL_LOCK`；
- [x] `PG.CLUSTER_BLOCKING`；
- [x] `PG.SET_TABLESPACE_REWRITE`；
- [x] `PG.SET_LOGGED_UNLOGGED_REWRITE`；
- [x] `PG.TRUNCATE_CASCADE`；
- [x] `PG.DROP_CASCADE`；
- [x] `PG.DOMAIN_CONSTRAINT_BLOCKING`。

#### R4.4 复制、权限和函数

- [x] `PG.REPLICA_IDENTITY_MISSING`；
- [x] `PG.REPLICA_IDENTITY_FULL_COST`；
- [x] `PG.UNLOGGED_DURABILITY`；
- [x] `PG.SECURITY_DEFINER_UNSAFE_SEARCH_PATH`；
- [x] `PG.PUBLIC_EXECUTE_SECURITY_DEFINER`；
- [x] `PG.RLS_ENABLED_WITHOUT_POLICY`；
- [x] `PG.RLS_OWNER_BYPASS`；
- [x] `PG.GRANT_TO_PUBLIC`；
- [x] `PG.CREATE_EXTENSION_TRUST_BOUNDARY`。

完成定义：

- metadata 查询批量化、有界且使用调用方 context；
- 权限不足、部分可见、空表、分区和 catalog race 有明确降级；
- cache 返回副本并包含 database、role、profile、search path、settings 和 snapshot identity；
- 新规则覆盖正例、反例、边界、证据缺失、英文、中文和 request-level language；
- metadata/cache 变更运行 race，数据库请求数增加时提供 benchmark 或 profiling 证据。

### R5：实现 batch/policy/workload 规则

本阶段只能在 R1.2 和 R1.3 完成后开始。

#### R5.1 Batch/migration

- [ ] `PG.MULTIPLE_ALTER_SAME_TABLE`；
- [x] `PG.VALIDATE_CONSTRAINT_REQUIRED`；
- [x] `PG.CONCURRENT_INDEX_IN_TRANSACTION`；
- [x] `PG.ATTACH_PARTITION_WITHOUT_BOUND_CHECK`；
- [x] `PG.MIGRATION_TIMEOUT_MISSING`；
- [x] `PG.TRANSACTION_LEFT_OPEN`；
- [x] `PG.TRANSACTION_NESTING`；
- [x] `PG.ENUM_VALUE_USED_BEFORE_COMMIT`。

#### R5.2 Policy/workload

- [ ] `PG.TIMESTAMP_WITHOUT_TIME_ZONE`；
- [ ] `PG.JSON_INSTEAD_OF_JSONB`；
- [ ] `PG.ARRAY_RELATIONAL_MODEL_REVIEW`；
- [ ] `PG.BRIN_CANDIDATE`；
- [ ] `PG.SCHEMA_QUALIFICATION_REQUIRED`。

完成定义：

- 无 batch/policy/workload evidence 时不误报；
- workload observation window 和 reset 时间进入诊断；
- 所有自动 action 均有语义等价证明，否则只给限定性说明。

### R6：实现调用方运行时计划规则

本阶段只能在 R1.1 完成后开始。普通 Agent 仍然只能执行不带 `ANALYZE` 的 EXPLAIN。

- [x] `PG.ROWS_REMOVED_BY_FILTER`；
- [x] `PG.INEFFICIENT_INDEX_FILTER`；
- [x] `PG.JOIN_FILTER_DISCARDS_MANY`；
- [x] `PG.SORT_DISK_SPILL`；
- [x] `PG.HASH_BATCH_SPILL`；
- [x] `PG.LOSSY_BITMAP_RECHECK`；
- [x] `PG.CARDINALITY_MISESTIMATE`；
- [ ] `PG.INDEX_ONLY_HEAP_FETCHES`；
- [x] `PG.NESTED_LOOP_REPEATED_SCAN`；
- [x] `PG.SUBPLAN_HIGH_LOOPS`；
- [x] `PG.CTE_SCAN_HIGH_LOOPS`；
- [x] `PG.PARTITION_PRUNING_INEFFECTIVE`；
- [ ] `PG.PARALLEL_WORKER_SHORTFALL`；
- [x] `PG.GATHER_SINGLE_NODE_BOTTLENECK`；
- [x] `PG.HIGH_TEMP_IO`；
- [x] `PG.HIGH_SHARED_BUFFER_READS`；
- [ ] `PG.MEMOIZE_LOW_HIT_RATE`；
- [x] `PG.TRIGGER_EXECUTION_OVERHEAD`；
- [ ] `PG.JIT_OVERHEAD_DOMINATES`。

`PG.STALE_OR_MISSING_STATS` 已由结构化 metadata diagnostics 覆盖，不应重复实现同义 Issue；只有发现现有诊断缺少计划关联证据时才扩展。

完成定义：

- loops、parallel worker 和 repeated node 的计数正确归一化；
- zero rows、never executed、Limit、outer join 和并行节点有专门边界测试；
- buffers 被描述为访问计数，不冒充唯一页面或磁盘时间；
- 不根据一次运行就断言全局配置错误；
- 运行时计划 fixture 已脱敏且不包含实际行值。

### R7：补全其余规划规则

`docs/postgresql_sql_rules.md` 中除已实现表及 R3-R6 明确列出的规则外，其余规划项仍保留在 backlog。本批补齐下列 R7.1 中的 12 项查询、连接与聚合核心诊断；限制和定向测试口径以主规则表为准。

#### R7.1 查询、连接、聚合与改写候选

- [x] `PG.SELECT_WITHOUT_FILTER`；
- [x] `PG.OR_TO_SCALAR_ARRAY_CANDIDATE`；
- [x] `PG.OUTER_JOIN_FILTER_REJECTS_NULLS`；
- [x] `PG.MIXED_JOIN_SYNTAX`；
- [x] `PG.NATURAL_JOIN_SCHEMA_COUPLING`；
- [x] `PG.UNUSED_OUTER_JOIN`；
- [x] `PG.LIMIT_ORDER_NOT_UNIQUE`；
- [x] `PG.REDUNDANT_GROUP_BY_EQUALITY`；
- [x] `PG.HAVING_ROW_FILTER_CANDIDATE`；
- [x] `PG.COUNT_NULLABLE_COLUMN`；
- [x] `PG.NULLABLE_SUM_RESULT`；
- [x] `PG.REDUNDANT_DISTINCT`；
- [x] `PG.DATE_LITERAL_IMPLICIT_CAST`；
- [ ] `PG.ORDER_SENSITIVE_AGG_WITHOUT_ORDER`；
- [x] `PG.WINDOW_PARTITION_TOO_LARGE`；
- [x] `PG.LATERAL_HIGH_FREQUENCY`；
- [x] `PG.REUSED_MATERIALIZED_CTE`；
- [x] `PG.NOT_MATERIALIZED_RECOMPUTATION`；
- [x] `PG.VOLATILE_FUNCTION_FILTER`；
- [x] `PG.CTID_REFERENCE`；
- [ ] `PG.SYSTEM_COLUMN_REFERENCE`。

#### R7.2 Schema、命名和治理

- [ ] `PG.TOO_MANY_LARGE_COLUMNS`；
- [ ] `PG.ALL_COLUMNS_NULLABLE`；
- [ ] `PG.MULTIVALUE_SCALAR_COLUMN`；
- [ ] `PG.REQUIRED_COLUMN_MISSING`；
- [ ] `PG.TABLE_COMMENT_MISSING`；
- [ ] `PG.COLUMN_COMMENT_MISSING`；
- [ ] `PG.TABLE_NAMING_CONVENTION`；
- [ ] `PG.COLUMN_NAMING_CONVENTION`；
- [ ] `PG.INDEX_NAMING_CONVENTION`；
- [ ] `PG.CONSTRAINT_NAMING_CONVENTION`；
- [ ] `PG.KEYWORD_IDENTIFIER`；
- [ ] `PG.IDENTIFIER_SPECIAL_CHARACTERS`；
- [ ] `PG.EXPLICIT_ALIAS_STYLE`；
- [ ] `PG.UNUSED_RELATION_ALIAS`；
- [x] `PG.IDENTIFIER_TOO_LONG`；
- [x] `PG.IDENTITY_RANGE_TOO_SMALL`。

执行任何一项前，必须先在 `docs/postgresql_sql_rules.md` 确认其完整证据层、语义约束和状态。规则 ID、默认级别、证据层和实现状态只在该文件维护；本文只负责实施分组和阶段状态。

### R8：下游 DB-GunYu2 集成

该阶段在 sql-gunyu 发布正式 tag 后进行，实际代码属于 DB-GunYu2 仓库。

- [ ] 将 DB-GunYu2 的 sql-gunyu 依赖从 `v0.2.0` 升级到正式 PostgreSQL tag；
- [ ] 更新设计基线，不再引用旧提交 `cf059b3`；
- [ ] 使用干净分支或独立 worktree，避免与当前大量未提交修改混合；
- [ ] 解决 API、Docker 和 CI 的 CGO 构建；
- [ ] 增加 engine-neutral 的窄分析接口和独立 MySQL/PostgreSQL adapter；
- [ ] 实现 PostgreSQL DSN codec、凭据脱敏和 server version provider；
- [ ] 接入 PostgreSQL Agent pool/cache/search path/timeout 配置；
- [ ] 映射 capability、结构化错误、Issue、Suggestion 和 What-if；
- [ ] 增加 PostgreSQL metadata browser、Swagger、i18n 和 API 测试。

完成定义：

- DB-GunYu2 使用正式 tag，不使用本地 `replace`；
- MySQL 现有行为无回归；
- PostgreSQL 连接和分析流程具有连接预算、超时、缓存隔离和敏感信息测试；
- 容器及 CI 在 CGO 启用的构建环境通过。

## 每个规则工作包的统一完成定义

每条新规则或规则组至少完成：

1. 明确所属层，先补根因测试，不在 optimizer 中加入 SQL 字符串特例；
2. 正例、反例、最小边界、阈值边界和配置关闭测试；
3. 验证 `Rule`、`Source`、`Category`、`Type`、`Severity`、`Clause`、对象归属和 location；
4. 验证 evidence requirement、证据缺失和权限不足时的行为；
5. 验证默认英文、中文和 request-level language override；
6. 验证去重、稳定排序和相同输入确定性；
7. 可执行 SQL 必须由结构化 renderer 生成并可被 PostgreSQL parser 接受；
8. 无法证明 SQL 语义安全时不生成 action；
9. 更新 `docs/postgresql_sql_rules.md` 的状态与限制；
10. 从窄测试开始，再运行 `make ci`；共享状态、缓存、catalog 或全局优化变化必须运行 race。

真实数据库、性能、Golden、fixture、阈值、skip 或 timeout 有变化时，必须在交付报告中单独列出原因和证据。

## 建议的近期迭代

为了尽快形成可发布、可被 DB-GunYu2 消费的版本，建议按以下顺序开始：

1. R0.1：公开 search path 和连接池配置；
2. R0.2：完成 PostgreSQL 16/17 发布矩阵；
3. R0.3：合入 master 并发布正式 tag；
4. R8：完成 DB-GunYu2 最小 PostgreSQL 接入；
5. R3.1：`PG.FILTER_COLUMN_WITHOUT_USABLE_INDEX` 和 `PG.PARTITION_KEY_NOT_FILTERED` 已实现核心诊断；继续实现 `PG.PARTITION_FANOUT`；
6. R1.1：补齐运行时计划的 workers、JIT、trigger 和相关降级契约；
7. R6：实现剩余 filter、parallel、buffer、Memoize、trigger 和 JIT 规则；
8. 根据实际产品需求选择 R2、R4、R5 和 R7，而不是机械追求规则数量。

## 明确不做的事情

- 不继续在 `/Users/ken/go/src/git.imgo.tv/ft/sql-gunyu` 开发；
- 不复制 `pkg/postgres` 旧原型到当前 `pkg/postgresql`；
- 不为了规则数量一次性实现全部 153 条规划规则；
- 不在普通分析路径执行 `EXPLAIN ANALYZE`、DML、DDL、推荐 SQL、`ANALYZE`、采样或扩展安装；
- 不把内部成本下降描述为数据库一定采用该计划或实际耗时同比下降；
- 不通过机械更新 Golden、放宽阈值或增加无条件 skip 使测试通过。
