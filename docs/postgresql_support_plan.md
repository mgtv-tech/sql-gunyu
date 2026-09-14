# PostgreSQL 16/17 支持实施计划

## 概要

- 采用“只共享公共 API，数据库分析实现完全隔离”的架构。
- MySQL 保持现有 parser、AST、EXPLAIN、元数据、规则、缓存和成本流水线。
- PostgreSQL 新建完整独立流水线，不复用或改造 MySQL 分析实现。
- 以 PostgreSQL 17 为参考模型，首批正式验证 16/17。
- PostgreSQL 从第一天使用 Version Profile 和 Capability；成本按主版本适配，不按小版本复制。
- PostgreSQL 17 optimizer 源码作为语义、选择率和成本公式的参考，不作为运行时依赖，也不承诺逐行复刻。
- HypoPG 是显式启用后的首选原生索引 what-if 后端；内部成本负责 connected without HypoPG
  的整体降级和写入/存储代价。
- 原生与内部成本都不表示实际执行时间，且二者的成本空间严格隔离。
- 一次 WhatIfEvaluation 只使用一个 Provider；切换 Provider 时丢弃原结果并从新的 baseline 完整重算。
- 首版不支持 ParamRef/参数化 SQL。
- 普通 Analyze 使用同质化连接池并校验 planning-context identity；只有 HypoPG 生命周期必须
  独占同一物理 session。

## 共享边界

只共享 API：

- `analysis.Agent`；
- Request/RequestOption；
- Engine、ServerVersion 和公开 Capability；
- Issue、Suggestion、Action；
- AnalyzeResult、ExplainResult；
- WhatIf 对外状态和相对收益；
- AnalysisStatus、结构化 Diagnostic/AnalysisError 和公共错误码；
- JSON/OpenAPI；
- API contract test。

不共享：

- parser、AST、visitor、semantic model、binder；
- metadata/catalog model、statistics、sampler；
- NativePlan、EXPLAIN decoder；
- rule registry、rule context、规则实现；
- index model、candidate design、SQL renderer；
- cost model、access path、planner、what-if search；
- cache interface、key 和 value；
- 数据库 fixture 和真实数据库初始化。

`pkg/collections`、`pkg/i18n` 等纯工具可以继续使用，但不新增数据库分析共享层。

## 公共 API

```go
type Agent interface {
    Engine() Engine
    ServerVersion() ServerVersion
    VersionProfile() VersionProfile
    Capabilities() []CapabilityStatus

    Explain(context.Context, string, ...RequestOption) (*ExplainResult, error)
    Analyze(context.Context, string, ...RequestOption) (*AnalyzeResult, error)
    AnalyzeStatic(context.Context, string, ...RequestOption) (*AnalyzeResult, error)

    InvalidateTableInfoCache(schemaName, tableName string)
    InvalidateTableCacheAll(schemaName, tableName string)
    Close()
}
```

- 首版公共构造器为 `postgresql.NewAnalysisAgent`，返回实现 `analysis.Agent` 的 PostgreSQL
  `AnalysisAgent`。
- `pkg/analysis` 只定义接口、DTO、结构化诊断和错误，不直接导入具体引擎。
- 现有 `mysql.Agent`、`mysql.NewAgent`、RequestOption、DTO、JSON 和 pipeline 完全不修改，首版
  不要求 MySQL 实现公共接口。
- 未来 MySQL 迁移时再新增 `mysql.NewAnalysisAgent` 和 Adapter，作为独立项目评审。
- 公共结果只返回稳定摘要；完整 MySQL/PostgreSQL NativePlan 由具体 Agent 扩展 API 返回。
- API Adapter 只映射结果、Capability 和错误，不参与解析、规则或成本计算。

## PostgreSQL 独立引擎

建议目录：

```text
pkg/postgresql/
├── agent.go
├── options.go
├── profile/
├── parser/
├── db/
├── explain/
├── optimizer/
├── cost/
│   ├── native_hypopg/
│   └── internal/
└── locale/
```

PostgreSQL 包不得导入 MySQL parser、db、explain、optimizer 或 cost 包。

## 分阶段实施

### 1. MySQL 不变基线和公共 API

- 固化现有 MySQL Go API、JSON/OpenAPI、golden 和性能基线，不修改 MySQL 逻辑。
- 定义公共 Agent、DTO、结构化 Diagnostic、AnalysisError 和 API contract test。
- 建立 `postgresql.NewAnalysisAgent`；不修改、包装或重构现有 MySQL pipeline。
- 首版 compile assertion 只检查 PostgreSQL `AnalysisAgent`；MySQL 测试仅作为不变回归门禁。
- MySQL 代表性 benchmark 不允许出现超过 5% 的时间或 allocation 回退，除非记录批准理由。

### 2. PostgreSQL Profile、Parser 和静态分析

- 使用 `pg_query_go/v6.1.0` 和 PostgreSQL 17 grammar。
- PostgreSQL 自己定义 AST converter、semantic model、binder 和静态规则。
- 首批覆盖 SELECT、CTE、子查询、集合操作、INSERT/UPDATE/DELETE/MERGE、RETURNING、ON CONFLICT 和常用 DDL。
- 正确处理 quoted identifier、search_path、LATERAL、DISTINCT ON、UPDATE FROM、DELETE USING、row locking 和位置。
- 只接受单 statement；不支持节点必须报错或显式降级，禁止空节点。
- 检测到 ParamRef（如 `$1`）时返回稳定的 `UnsupportedParameterizedSQL`；首版不实现
  generic/custom parameter plan。

### 3. PostgreSQL 连接、元数据和 EXPLAIN

- 使用 `pgx/v5/stdlib` 和 `database/sql`。
- 读取 `server_version_num`，解析 `postgresql/16/v1` 或 `postgresql/17/v1`。
- 非 16/17 connected 分析 fail-fast。
- 普通 Analyze 使用连接池；所有连接通过初始化/reset hook 保持相同 role、有效 search_path 和
  受支持 planner settings，并为请求生成 planning-context identity。
- 普通 Analyze 不支持依赖既有 session 的临时表、prepared statement、`SET ROLE` 等
  session-local 状态；上下文不一致时停止相关动态分析或重新执行。
- 先解析 relation OID，再批量读取 metadata/statistics 并完成 binder。
- 读取 pg_catalog、pg_stats、extended statistics、index/access method/operator class、partition 和 planner settings。
- 只执行 `EXPLAIN (FORMAT JSON, VERBOSE, SETTINGS, COSTS)`，禁止 `ANALYZE`。
- PostgreSQL 自己定义 NativePlan 和 decoder；公共 API 只接收摘要。
- Base/Stats 默认不读取用户数据；Samples 显式启用并使用可重复采样。

### 4. PostgreSQL 动态规则和索引建议

- 独立实现 PostgreSQL Rule、Registry、AnalyzeContext、dedup 和 i18n。
- PostgreSQL 规则和索引推荐可以参考 MySQL 现有实现的测试结构、覆盖思路和诊断稳定性要求，
  但不得导入、包装或复用 MySQL parser、db、explain、optimizer 或 cost 实现。
- 覆盖 Seq/Index/Index Only/Bitmap Scan、三种 JOIN、Sort/Incremental Sort、Aggregate、CTE、Memoize、parallel、partition 和 DML。
- 独立实现 PostgreSQL IndexModel、CandidateDesign 和 renderer。
- 首版以 B-tree、INCLUDE、方向和 NULL ordering 为主。
- expression/partial index 只有在能够证明安全和稳定时才建议。
- GIN/GiST/SP-GiST/BRIN/Hash 首版识别但按 Capability 降级。

### 5. PostgreSQL 成本和 What-if

- PostgreSQL 成本模块完全独立于 MySQL cost。
- 请求开始前选择一个 Cost Provider；启用且探测可用时选择 HypoPG，否则选择内部模型。
- 一次 WhatIfEvaluation 的 baseline 和所有可比较 candidates 必须使用同一个 Provider 和完整
  model identity。
- HypoPG 路径在同一物理连接、相同 planner settings 和统计信息下分别获取原生 baseline/candidate EXPLAIN，不与内部成本混算。
- HypoPG 不支持的候选在 native evaluation 中标记 skipped，不转交 Internal Provider 参与
  同一次排名；需要降级时丢弃全部 native 中间结果并从 internal baseline 完整重算。
- 读取 PostgreSQL planner cost constants、work_mem、effective_cache_size、parallel settings 和 enable_*。
- 16/17 共享 PostgreSQL 引擎内部公式，通过主版本 Profile 表达差异。
- 内部模型建模 Seq/Index/Index Only/Bitmap、JOIN、sort、aggregate、CTE、set operation、window、parallel、partition 和 DML。
- 统计优先级为 extended stats、MCV、histogram、NDV、保守 fallback。
- 缺失统计、未知算子、FDW/custom access method 必须降低置信度或返回 `NOT_EVALUABLE_*`。
- 成本估算必须包含真实索引校准测试：在显式 opt-in 的 PostgreSQL 测试 schema 中创建受控数据、
  执行 `ANALYZE`、创建真实候选索引，并用 PostgreSQL 原生 `EXPLAIN` 对照项目候选成本估算。
  对声明支持且可评估的 canonical cases，相对差异不得超过 30%；无法满足时必须修复模型或
  明确降级为 `NOT_EVALUABLE_*`/低置信度并记录原因。
- model identity 和缓存身份至少包括 Engine、Provider、Profile/ServerVersion、模型/扩展版本、
  database OID、effective role OID、有效 search_path OID 摘要、RLS 上下文摘要、显式读取的
  planner GUC 摘要、catalog/statistics snapshot 摘要和 Unit。
- `EXPLAIN SETTINGS` 仅用于诊断，不能单独作为完整 planner settings identity。
- Internal Provider 的首版语义是 connected without HypoPG，不承诺无连接生产分析。

#### PostgreSQL 17 源码参考基线

- 本地参考仓库：`/Users/ken/git/postgres`。
- 当前固定参考点：tag `REL_17_10`，commit `25c49f3a4a742ba283f5cc43cc7f1d361552e917`。
- 重点参考 `costsize.c`、`clausesel.c`、`selfuncs.c`、`plancat.c` 和 `src/backend/statistics/`。
- 每个内部公式记录所参考的 PG17 函数、项目简化、缺失依赖和 fallback；禁止为匹配单条 EXPLAIN 机械抄写特例。
- 源码只用于设计、实现和测试对照；Go 运行时不链接 PostgreSQL optimizer，也不直接复用其内部 `Path`/`RelOptInfo` 类型。
- PG16 差异必须通过 PG16 原生 EXPLAIN、fixture 和对应版本资料验证，不能假设 PG17 行为完全相同。

### 6. HypoPG 原生 What-if

- 默认关闭并要求显式配置；一旦启用且运行时探测成功，它是索引候选的首选 Cost Provider。
- 只检测已有扩展，不执行 `CREATE EXTENSION`。
- 使用 PostgreSQL 独占物理连接，先获取无虚拟索引的 baseline，再创建 session-local hypothetical index 并获取 candidate。
- 只执行普通 `EXPLAIN (FORMAT JSON, COSTS TRUE, SETTINGS TRUE)`，禁止 `EXPLAIN ANALYZE`。
- 必须 defer reset 并在异常时销毁连接。
- HypoPGPreferred 探测失败时选择 Internal Provider；执行过程中失败时丢弃整次 native 中间
  结果并从 internal baseline 完整重算。HypoPGRequired 失败则返回 provider error。
- reset 使用独立短超时 context；reset 失败时必须通过驱动级 bad-connection 机制或关闭底层连接销毁 session。
- 同一 session 不等于同一统计快照；baseline/candidate 使用同一事务快照，或前后校验
  catalog/statistics fingerprint，变化时丢弃本次 evaluation。
- 原生 baseline/candidate 可在同一原生成本 identity 内比较，但不能与内部 what-if 成本比较。

### 7. 文档和发布

- 更新 README、API/OpenAPI、`docs/postgresql_sql_rules.md`、CGO 构建、权限和安全说明。
- 规则文档分别记录 MySQL/PostgreSQL 状态，不要求共享实现。
- 发布说明列出 PostgreSQL Capability 的 SUPPORTED/DEGRADED/UNAVAILABLE。
- 支持 PostgreSQL 18/19 时只新增 PostgreSQL Profile、计划节点和成本差异。

## 测试与验收

- 公共 API contract：公共 DTO/JSON/结构化诊断/错误码，以及 PostgreSQL `AnalysisAgent` 的接口；
  MySQL 首版不参与公共接口 contract。
- PostgreSQL 无数据库依赖单元测试：parser、semantic model、binder、EXPLAIN fixture、metadata、
  cache、rules、index renderer、cost 和 what-if golden。这里的“无数据库依赖”是测试属性，
  不代表 Internal Provider 支持无连接生产分析。
- 最终 PostgreSQL 静态规则测试必须覆盖正例、负例、边界条件、稳定语义字段、位置、默认英文消息、
  中文翻译和请求级语言覆盖；静态规则不得触发连接、metadata 或 EXPLAIN。
- 最终 PostgreSQL 索引推荐测试必须覆盖 B-tree、INCLUDE、列顺序、方向、NULL ordering、
  已有索引前缀、冗余索引、partial/expression index 降级、renderer quoting 和 SQL 可执行性。
- 最终 PostgreSQL 成本估算测试必须在真实 PostgreSQL 中创建推荐索引并对照原生 `EXPLAIN`
  estimated total cost；支持 canonical cases 的相对差异不得超过 30%。
- PostgreSQL 16/17 真实容器矩阵；固定 digest 生成 fixture，浮动 major tag 检测小版本。
- HypoPG 独立测试任务，覆盖同连接隔离、baseline/candidate、组合索引、reset、失败降级和成本来源标记；普通测试不依赖扩展。
- 连接池测试覆盖 AfterConnect/ResetSession、planning-context identity 一致/不一致、禁止的
  session-local 对象和不同上下文缓存不命中。
- 使用固定 PG17 源码参考点建立公式映射和差异用例；升级参考 tag 时只允许由明确行为差异更新 golden。
- 覆盖 NULL、外连接、DISTINCT ON、LATERAL、聚合、窗口、CTE、DML、row locking、partial/expression/INCLUDE index、partition、collation 和 operator class。
- 输出必须确定，无 NaN、Inf、负成本或负基数。
- MySQL 全量测试和 golden 必须保持通过。
- 参数化 SQL 正/负测试必须确认 ParamRef 稳定返回 `UnsupportedParameterizedSQL`，且不执行 EXPLAIN。

```bash
gofmt -w <changed-go-files>
go test ./pkg/postgresql/... -count=1
go test ./...
go vet ./...
go test -race ./pkg/mysql/... ./pkg/postgresql/... -count=1
git diff --check
```

真实数据库测试必须显式配置专用 DSN；没有 DSN 时 skip，禁止硬编码凭据。本地 Docker
PostgreSQL 可通过 `SQL_GUNYU_POSTGRES_TEST_DSN` 启用测试，账号、密码和完整 DSN 不得写入
代码、fixture、日志或文档。

## 默认决策

- 只共享 API，不共享数据库分析实现。
- 首版使用 `postgresql.NewAnalysisAgent` 和统一 Agent 接口；MySQL 保持完全不变，后续通过新的
  `mysql.NewAnalysisAgent`/Adapter 独立迁移。
- PostgreSQL 16/17 正式支持，17 为参考模型。
- 接受 CGO 和 `pg_query_go/v6.1.0`。
- PostgreSQL 17 源码固定快照作为内部模型参考，不成为运行时依赖。
- HypoPG 默认关闭、可选启用；启用且可用时优先于内部 Cost Provider。
- 一次 WhatIfEvaluation 只使用一个 Provider，切换时从新 baseline 完整重算。
- 普通 Analyze 使用同质化连接池和 planning-context identity；HypoPG 独占同一 session。
- 首版不支持参数化 SQL。
- Internal Provider 表示 connected without HypoPG。
- 默认读取 pg_catalog/pg_stats，用户数据采样显式启用。
- B-tree 为首批完整建议范围，其他 access method 按 Capability 降级。
