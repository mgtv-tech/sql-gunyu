# PostgreSQL 支持目标模式拆分

本文把 PostgreSQL 16/17 支持拆成适合目标模式逐段执行的开发目标。每个目标都应遵循同一个闭环：

1. 先运行 `git status --short`，保护已有改动。
2. 先补测试或 fixture，证明目标行为和失败边界。
3. 再实现功能，保持改动范围只覆盖当前目标。
4. 运行本目标要求的最窄测试，再运行必要的回归测试。
5. 如果测试失败，定位并修复后重跑，直到通过或遇到明确外部阻塞。
6. 最终报告列出改动、测试命令、未运行测试及原因、剩余风险。

真实 PostgreSQL、HypoPG、初始化和 benchmark 任务必须显式 opt-in。HypoPG 使用同一 PostgreSQL DSN 并在该连接上探测扩展，不存在独立 HypoPG DSN。没有 PostgreSQL 测试 DSN 或容器目标时，真实数据库测试必须 skip，禁止硬编码凭据。

## 最终测试门禁

PostgreSQL 支持完成时，最终验收必须至少覆盖以下三类测试：

1. PostgreSQL 静态规则测试：覆盖规则正例、负例和边界条件，断言稳定语义字段、位置、默认英文消息、中文翻译和请求级语言覆盖。静态规则只能报告可由 SQL 文本证明的事实，不能触发数据库连接、metadata 读取或 EXPLAIN。
2. PostgreSQL 索引推荐测试：覆盖 B-tree、INCLUDE、列顺序、方向、NULL ordering、已有索引前缀、冗余索引、partial/expression index 降级、安全 renderer 和 SQL quoting。可以参考 MySQL 现有实现的测试结构、覆盖思路和结果稳定性要求，但不得导入、包装或复用 MySQL parser/db/explain/optimizer/cost 实现。
3. PostgreSQL 成本估算真实索引校准测试：在显式 opt-in 的 PostgreSQL 测试 schema 中创建测试表、导入受控数据、执行 `ANALYZE`、创建项目推荐的真实索引，再用 PostgreSQL 原生 `EXPLAIN` 对照本项目的候选成本估算。对声明支持且可评估的 canonical cases，项目估算与 PostgreSQL 原生 estimated total cost 的相对差异不得超过 30%；无法达到该约束的场景必须明确降级为 `NOT_EVALUABLE_*` 或降低 confidence，并记录原因。

真实索引校准测试必须使用环境变量传入本地 Docker PostgreSQL DSN，例如 `SQL_GUNYU_POSTGRES_TEST_DSN`。测试可以在专用 disposable schema 中执行 DDL、DML、`ANALYZE` 和清理，但库的正常分析路径仍然只能解析 SQL、读取 metadata/statistics 和执行 EXPLAIN。不要把本地账号、密码或完整 DSN 写入代码、fixture、日志或文档。

## 全局约束

- 不修改、包装或重构现有 MySQL pipeline。
- 首版只要求 PostgreSQL `AnalysisAgent` 实现公共 `analysis.Agent`；MySQL 不接入该接口。
- PostgreSQL 包不得导入 `pkg/mysql/parser`、`pkg/mysql/db`、`pkg/mysql/explain`、`pkg/mysql/optimizer` 或 `pkg/mysql/cost`。
- MySQL 包不得为了 PostgreSQL 支持导入 PostgreSQL 实现。
- 公共 API 只放跨引擎稳定 DTO、错误码和 contract；parser、AST、plan、metadata、rule、cost 和 cache 必须引擎隔离。
- 成本空间严格隔离：MySQL internal、PostgreSQL internal、PostgreSQL native/HypoPG 不得混算。
- 推荐必须优先保证 SQL 语义正确；无法证明安全时只输出降级诊断，不输出可执行 SQL action。
- 可以阅读和参考 MySQL 实现的算法组织、测试形态和经验教训；参考不能演变成跨引擎代码依赖、公共 IR 或共享 rule/cost/cache 层。

## Goal 0：冻结 MySQL 基线

### 目标

确认当前 MySQL API、JSON/golden、测试和性能基线，为后续 PostgreSQL 开发提供回归门禁。

### 范围

- 盘点现有 MySQL 测试、golden、benchmark。
- 选择代表性 benchmark 或补充轻量 benchmark。
- 不修改 MySQL 业务逻辑，除非是测试基础设施修复。

### 必须测试

- `go test ./pkg/mysql/... -count=1`
- `go test ./tests/mysql/... -count=1` 在无 DSN 时应 skip。
- 代表性 benchmark 记录时间和 allocation 基线。
- `go test ./... -count=1`

### 验收

- MySQL 测试通过或真实数据库测试明确 skip。
- 记录 benchmark 基线；后续超过 5% 回退必须说明原因。
- 没有为了 PostgreSQL 改动 MySQL pipeline。



### 目标模式提示词

```text
请执行 PostgreSQL 支持 Goal 0：冻结 MySQL 基线。按 docs/postgresql_execution_breakdown.md 的 Goal 0 做测试盘点、必要 benchmark 基线和回归门禁，不实现 PostgreSQL 功能，不修改 MySQL 业务逻辑。失败请自行定位修复并重跑。
```

## Goal 1：公共 analysis API 和 Contract

### 目标

新增 `pkg/analysis`，定义统一 Agent、DTO、错误码、Diagnostic、Capability、WhatIf 公共摘要和 JSON contract。

### 范围

- 新增公共接口和 DTO。
- 新增 contract tests。
- 不要求 MySQL 实现 `analysis.Agent`。
- 不提供万能 `analysis.NewAnalysisAgent`。

### 必须测试

- PostgreSQL mock/stub `AnalysisAgent` compile assertion。
- DTO JSON 字段名、omitempty、排序稳定性。
- 结构化错误码，包括 `UnsupportedParameterizedSQL`、`UnsupportedServerVersion`、`UnsupportedSQLShape`。
- `go test ./pkg/analysis/... -count=1`
- `go test ./... -count=1`

### 验收

- `pkg/analysis` 不导入 MySQL 或 PostgreSQL 实现包。
- contract fixture 稳定且可审查。
- 现有 MySQL API/JSON 不变。

### 目标模式提示词

```text
请执行 PostgreSQL 支持 Goal 1：新增公共 pkg/analysis API 和 contract tests。不要让 MySQL 接入新接口，不要修改旧 MySQL DTO/JSON。先写 contract tests，再实现，失败自行修复并重跑 go test ./pkg/analysis/... 和 go test ./...。
```

## Goal 2：PostgreSQL 包骨架、Profile 和 Capability

### 目标

建立独立 `pkg/postgresql` 包、`postgresql.NewAnalysisAgent` 构造器骨架、Version Profile 和 Capability 计算骨架。

### 范围

- 新增 `pkg/postgresql/agent.go`、`options.go`、`profile/`。
- `AnalysisAgent` 实现 `analysis.Agent` compile assertion。
- 支持 profile 解析：16 -> `postgresql/16/v1`，17 -> `postgresql/17/v1`，其他版本 connected fail-fast。
- 未实现的 Analyze/Explain 可以返回结构化 unsupported，但不能 panic 或返回空错误。

### 必须测试

- Profile 边界：`159999`、`160000`、`169999`、`170000`、`179999`、`180000`。
- Capability 来源合并和稳定排序。
- `AnalysisAgent` compile assertion。
- `go test ./pkg/postgresql/... -count=1`
- `go test ./... -count=1`

### 验收

- PostgreSQL 包不导入 MySQL 分析实现。
- `NewAnalysisAgent` API 存在，但未连接真实库时行为明确。
- 非 16/17 connected 分析返回结构化 unsupported。

### 目标模式提示词

```text
请执行 PostgreSQL 支持 Goal 2：建立 pkg/postgresql 骨架、NewAnalysisAgent、Profile 和 Capability。先写 profile/capability/compile assertion 测试，再实现。不得导入 MySQL 分析包。失败自行修复并重跑 pkg/postgresql 和全量测试。
```

## Goal 3：Parser、AST 和静态分析最小闭环

### 目标

使用 `pg_query_go/v6.1.0` 建立 PostgreSQL parser、内部 AST/semantic model 的最小闭环，并实现静态 AnalyzeStatic。

### 范围

- 单 statement 检查。
- ParamRef 检测，稳定返回 `UnsupportedParameterizedSQL`，且不执行 EXPLAIN。
- 覆盖 SELECT、CTE、子查询、集合操作、INSERT/UPDATE/DELETE/MERGE、RETURNING、ON CONFLICT 的 AST 骨架。
- 不支持节点必须降级或报错，禁止空节点继续推断。
- 初始静态规则只做能从 SQL 文本证明的诊断。

### 必须测试

- 正例：SELECT、CTE、DISTINCT ON、LATERAL、UPDATE FROM、DELETE USING、RETURNING。
- 反例：多 statement、ParamRef、未支持根 statement。
- 边界：quoted identifier、大小写折叠、位置 offset。
- 静态分析不触发数据库连接或 EXPLAIN 的测试。
- `go test ./pkg/postgresql/parser/... -count=1`
- `go test ./pkg/postgresql/... -count=1`

### 验收

- PostgreSQL AST 不转换为 MySQL AST。
- ParamRef 行为稳定且进入公共错误/unsupported 结果。
- 静态规则不报告需要 metadata 或 EXPLAIN 才能证明的事实。

### 目标模式提示词

```text
请执行 PostgreSQL 支持 Goal 3：实现 pg_query_go parser、PostgreSQL 内部 AST/semantic model 最小闭环和 AnalyzeStatic。先补 parser/ParamRef/多 statement/quoted identifier 测试，再实现。不得复用 MySQL AST。失败自行修复并重跑相关测试。
```

## Goal 4：连接、Planning Context、Metadata 和 Binder

### 目标

实现 PostgreSQL connected 分析的连接初始化、planning-context identity、relation OID 解析、metadata/statistics collector 和 binder。

### 范围

- 使用 `pgx/v5/stdlib` 和 `database/sql`。
- 读取 `server_version_num`、database OID、effective role、search_path、planner GUC。
- 连接池连接通过初始化/reset 保持 planning context 一致。
- 读取 pg_catalog、pg_stats、extended statistics、index/access method/operator class、partition 信息。
- 默认不读取用户数据；Samples 只做显式配置骨架或降级。

### 必须测试

- Offline collector SQL/row fixture 测试。
- planning-context identity 稳定排序和不一致检测。
- metadata cache key 包含 profile、database、role、search_path、snapshot、planner settings。
- binder 覆盖 schema、alias、CTE、LATERAL、correlated subquery、UPDATE FROM、DELETE USING。
- 真实数据库测试无 DSN skip；有 DSN 时只读 catalog。
- `go test ./pkg/postgresql/db/... ./pkg/postgresql/parser/... -count=1`
- `go test ./pkg/postgresql/... -count=1`

### 验收

- 所有数据库请求使用调用方 `context.Context`。
- 普通 Analyze 不依赖既有 session-local 临时表、prepared statement 或 SET ROLE 状态。
- 缓存 value 构造后不可变；what-if 后续使用副本。

### 目标模式提示词

```text
请执行 PostgreSQL 支持 Goal 4：实现连接、planning-context identity、metadata/statistics collector 和 binder。先写 offline fixture 与 identity/cache/binder 测试，再实现。真实数据库测试必须 DSN opt-in，无 DSN skip。失败自行修复并重跑。
```

## Goal 5：PostgreSQL JSON EXPLAIN Decoder 和公共摘要

### 目标

实现 PostgreSQL `EXPLAIN (FORMAT JSON, VERBOSE TRUE, SETTINGS TRUE, COSTS TRUE)` 安全执行、NativePlan decoder 和公共 `NativeExplainSummary` 映射。

### 范围

- 只执行 EXPLAIN，禁止 ANALYZE。
- parser 先证明单 statement 且无 ParamRef。
- PostgreSQL 自己定义 NativePlan。
- decoder 覆盖常见 scan、join、sort、aggregate、CTE、parallel、partition 节点。
- 公共 API 只返回摘要，不暴露完整 NativePlan。

### 必须测试

- PostgreSQL 16/17 JSON fixture。
- Root cost、rows、relation access、index used、node path 解码。
- 未知节点保留 Raw/NativeAttrs 并降级，不 panic。
- ParamRef 确认不会触发 EXPLAIN executor。
- `go test ./pkg/postgresql/explain/... -count=1`
- `go test ./pkg/postgresql/... -count=1`

### 验收

- NativePlan 不实现公共 Plan 接口，也不与 MySQL plan 相互转换。
- EXPLAIN SETTINGS 只用于诊断，不能单独构成完整 planner settings identity。
- API 摘要排序稳定。

### 目标模式提示词

```text
请执行 PostgreSQL 支持 Goal 5：实现安全 EXPLAIN、JSON decoder、NativePlan 和公共摘要映射。先补 16/17 fixture、未知节点、ParamRef 不执行 EXPLAIN 测试，再实现。失败自行修复并重跑。
```

## Goal 6：动态规则、i18n、Dedup 和索引建议

### 目标

实现 PostgreSQL 独立规则系统、动态诊断、i18n、dedup、IndexModel、CandidateDesign 和 PostgreSQL SQL renderer。

### 范围

- 独立 Rule、Registry、AnalyzeContext。
- 覆盖 Seq/Index/Index Only/Bitmap Scan、JOIN、Sort/Incremental Sort、Aggregate、CTE、Memoize、parallel、partition 和 DML 的首批诊断。
- B-tree、INCLUDE、方向、NULL ordering 为完整建议范围。
- GIN/GiST/SP-GiST/BRIN/Hash 首版识别但按 Capability 降级。
- partial/expression index 只有证明安全稳定时才建议。

### 必须测试

- 规则正例、负例、边界条件。
- Issue semantic fields：rule、source、category、type、severity、clause、table、column、location。
- 英文默认消息、中文翻译、请求级语言覆盖。
- index renderer quoting、INCLUDE、ASC/DESC、NULLS FIRST/LAST。
- 索引推荐覆盖已有索引前缀、冗余索引、等值/范围/排序列顺序、覆盖索引、写入/存储代价和不安全 partial/expression index 降级。
- dedup 和排序稳定。
- `go test ./pkg/postgresql/optimizer/... -count=1`
- `go test ./pkg/postgresql/... -count=1`

### 验收

- 不生成重复 Issue。
- 无法证明可执行时不输出 SQL action，只输出合格解释。
- 索引推荐可以参考 MySQL 现有实现的覆盖思路，但 PostgreSQL IndexModel、CandidateDesign、renderer 和规则实现必须独立。
- 更新 `docs/postgresql_sql_rules.md` 的 PostgreSQL 规则状态。

### 目标模式提示词

```text
请执行 PostgreSQL 支持 Goal 6：实现 PostgreSQL 动态规则、i18n、dedup、IndexModel/CandidateDesign 和 renderer。先写静态规则、索引推荐、翻译、renderer、dedup 测试，再实现。可以参考 MySQL 测试结构和覆盖思路，但不得复用 MySQL 分析实现。规则文档状态要同步更新。失败自行修复并重跑。
```

## Goal 7：PG17 成本参考映射和 Internal Cost 最小模型

### 目标

固定 PostgreSQL 17 源码参考点，建立内部公式映射，并实现 PostgreSQL internal cost 的最小可比闭环。

### 范围

- 参考 `/Users/ken/git/postgres` 的 `REL_17_10` / `25c49f3a4a742ba283f5cc43cc7f1d361552e917`。
- 记录 `costsize.c`、`clausesel.c`、`selfuncs.c`、`plancat.c` 和 statistics 相关函数映射。
- 实现 selectivity、access path、Seq/Index/Index Only/Bitmap、JOIN、sort、aggregate 的首批模型。
- 缺失统计、未知算子、FDW/custom access method 降低置信度或返回 `NOT_EVALUABLE_*`。

### 必须测试

- 公式映射文档/fixture 测试。
- cost guard：无 NaN、Inf、负成本、负基数、overflow。
- 统计优先级：extended stats、MCV、histogram、NDV、fallback。
- Access path 和 output rows golden。
- 真实索引校准 opt-in 测试：在 PostgreSQL disposable schema 中创建表和受控数据，先记录无索引 baseline EXPLAIN，再创建真实推荐索引并 `ANALYZE`，比较项目候选成本估算与 PostgreSQL 原生 EXPLAIN estimated total cost。
- 支持的 canonical cases 成本差异必须不超过 30%；超出 30% 的场景必须修复模型，或明确标记为不可评估/低置信度并说明原因。
- PG16 差异必须通过 fixture 或真实 EXPLAIN 证据进入 profile。
- `go test ./pkg/postgresql/cost/internal/... -count=1`
- `go test ./pkg/postgresql/... -count=1`

### 验收

- 内部成本不声称等于 PostgreSQL 原生成本或执行时间。
- 不能为了匹配单条 EXPLAIN 添加特例。
- 每个公式记录参考函数、简化项、缺失依赖和 fallback。
- 30% 差异阈值是测试校准门禁，不改变公共 API 中“内部成本不是实际执行时间”的说明。

### 目标模式提示词

```text
请执行 PostgreSQL 支持 Goal 7：固定 PG17 源码参考点，建立公式映射，并实现 internal cost 最小模型。先写公式映射、guard、统计优先级、access path golden 和真实索引校准测试，再实现。真实索引校准必须 opt-in 使用 SQL_GUNYU_POSTGRES_TEST_DSN，创建/清理 disposable schema，支持 case 与 PostgreSQL EXPLAIN estimated total cost 差异不得超过 30%。不得为单条 EXPLAIN 写特例。失败自行修复并重跑。
```

## Goal 8：Internal What-if 和全查询比较

### 目标

实现 PostgreSQL internal provider 的 connected without HypoPG what-if，保证 baseline/candidate 在同一 provider 和完整 model identity 内比较。

### 范围

- 候选设计来自 PostgreSQL optimizer。
- baseline 和 candidates 使用同一 provider、profile、identity、unit。
- GlobalCost/WhatIf 输出公共摘要。
- 候选集合、EXPLAIN 次数和搜索复杂度有限制。

### 必须测试

- whole-query global what-if golden。
- provider/model identity 不一致不可比较。
- 当前 predicate value 不影响默认持久 index design。
- candidate ranking 稳定，不依赖 map iteration。
- 真实索引验证：对 selected candidate 创建真实 PostgreSQL 索引并 `ANALYZE`，用原生 EXPLAIN 验证项目 candidate 成本估算方向一致，支持场景相对差异不超过 30%。
- 不可评估场景返回 `NOT_EVALUABLE_*` 和原因。
- `go test ./pkg/postgresql/cost/... ./pkg/postgresql/optimizer/... -count=1`
- `go test ./pkg/postgresql/... -count=1`

### 验收

- 不混用 access-path 局部成本和 whole-query 成本。
- 输出说明成本来源和限制，不表示实际执行时间。
- 无 NaN、Inf、负成本或负基数。

### 目标模式提示词

```text
请执行 PostgreSQL 支持 Goal 8：实现 internal provider 的 whole-query what-if。先写 global what-if golden、identity、predicate-value 独立性、真实索引验证和不可评估场景测试，再实现。真实索引验证使用 opt-in PostgreSQL DSN，支持场景相对差异不得超过 30%。不得混算不同 provider 或局部/全局成本。失败自行修复并重跑。
```

## Goal 9：HypoPG Native What-if Provider

### 目标

实现显式启用的 HypoPG native what-if provider，并保证失败降级、同 session 生命周期和成本来源标记正确。

### 范围

- 默认关闭；只检测已有 extension，不执行 `CREATE EXTENSION`。
- 使用独占物理连接。
- baseline/candidate 在同一连接、角色、search_path、planner settings 和统计上下文中执行。
- 执行失败时按配置返回 provider error 或丢弃 native 中间结果，从 internal baseline 完整重算。
- reset 使用短超时 context；reset 失败必须销毁底层 session。

### 必须测试

- HypoPGPreferred 探测失败降级到 internal。
- HypoPGRequired 探测失败返回 provider error。
- 同连接可见性、连接间隔离。
- baseline/candidate、单索引/组合索引。
- reset 成功、reset 失败销毁连接。
- 成本来源标记为 PostgreSQL native/HypoPG，且不与 internal 混算。
- 无 DSN 或无 HypoPG 时测试 skip。

### 验收

- 一次 WhatIfEvaluation 只使用一个 provider。
- HypoPG 不支持的候选在 native evaluation 中 skipped，不转交 internal 参与同一次排名。
- 需要整体降级时丢弃全部 native 中间结果。

### 目标模式提示词

```text
请执行 PostgreSQL 支持 Goal 9：实现 HypoPG native what-if provider。它必须默认关闭、显式启用、同物理连接执行，并在失败时按配置整体降级或返回 provider error。先写 opt-in 集成测试和 session/reset/provider 标记测试，再实现。无 DSN/HypoPG 时 skip。
```

## Goal 10：真实数据库矩阵、文档和发布验收

### 目标

完成 PostgreSQL 16/17 真实数据库矩阵、fixture 生成流程、race、benchmark、README/API/OpenAPI/sql_rules 文档和最终发布验收。

### 范围

- PostgreSQL 16/17 官方容器，固定 digest 生成 committed fixture。
- 浮动 major tag 可作为定时检查，不阻塞默认 offline 测试。
- README、API/OpenAPI、CGO、权限、安全说明、Capability 发布说明。
- MySQL 全量回归和性能回归。

### 必须测试

- `gofmt -w <changed-go-files>`
- `go test ./pkg/postgresql/... -count=1`
- `go test ./... -count=1`
- `go vet ./...`
- `go test -race ./pkg/mysql/... ./pkg/postgresql/... -count=1`
- `git diff --check`
- PostgreSQL 16/17 DSN 或容器矩阵 opt-in。
- HypoPG opt-in job。
- 最终 PostgreSQL 静态规则套件通过。
- 最终 PostgreSQL 索引推荐套件通过。
- 最终 PostgreSQL 成本估算真实索引校准套件通过，支持 canonical cases 与 PostgreSQL 原生 EXPLAIN estimated total cost 相对差异不超过 30%。
- MySQL benchmark 与 Goal 0 基线比较。

### 验收

- 默认测试离线可跑。
- 真实库测试无 DSN skip，有 DSN 通过且清理可靠。
- MySQL 测试和 golden 保持通过。
- 本地 Docker PostgreSQL 可通过 `SQL_GUNYU_POSTGRES_TEST_DSN` 启用 opt-in 真实库测试；凭据不得写入仓库。
- 文档说明 PostgreSQL Capability 的 SUPPORTED/DEGRADED/UNAVAILABLE。
- 最终报告列出真实数据库测试、HypoPG 测试、未覆盖模型限制和性能结果。

### 目标模式提示词

```text
请执行 PostgreSQL 支持 Goal 10：完成 PostgreSQL 16/17 真实数据库矩阵、fixture、race、benchmark、文档和发布验收。最终必须通过 pg 静态规则、pg 索引推荐和 pg 成本估算真实索引校准测试；成本校准支持场景与 PostgreSQL 原生 EXPLAIN estimated total cost 相对差异不得超过 30%。默认离线测试必须通过，真实 PostgreSQL/HypoPG 任务必须 opt-in。失败自行修复并重跑，最终报告完整列出测试、skip 原因、性能对比和剩余风险。
```

## 推荐执行顺序

严格按 Goal 0 到 Goal 10 顺序执行。不要并行实现 parser、metadata、cost 和 HypoPG；这些阶段的输入输出契约需要逐段稳定。

每个目标完成后建议记录：

- 本目标完成的 commit 或变更摘要；
- 新增/修改测试；
- 运行命令和结果；
- 未运行测试及原因；
- 下一个目标可以依赖的稳定接口；
- 发现但暂不处理的限制。

## 最终总体验收命令

```bash
gofmt -w <changed-go-files>
go test ./pkg/postgresql/... -count=1
go test ./...
go vet ./...
go test -race ./pkg/mysql/... ./pkg/postgresql/... -count=1
git diff --check
```

真实 PostgreSQL 和 HypoPG 验收应通过独立 opt-in 目标执行，并在最终报告中写明 DSN/容器、版本、fixture 来源和清理结果。

## 本地 PostgreSQL 测试约定

本地 Docker PostgreSQL 可通过 `SQL_GUNYU_POSTGRES_TEST_DSN` 启用真实库测试。开发者可以在自己的 shell 中设置 DSN，但不得把本地账号、密码、完整 DSN、生产库名或采样数据提交到仓库。

真实库测试必须：

- 使用专用 disposable schema；
- 在 `t.Cleanup` 或等价清理逻辑中删除测试表、真实索引和临时对象；
- 只在测试 harness 中执行 DDL、DML 和 `ANALYZE`；
- 库的普通分析路径仍然禁止执行用户 SQL、推荐 SQL、`EXPLAIN ANALYZE` 或 schema 变更；
- 对成本校准 case 记录 PostgreSQL 版本、planner settings fingerprint、表统计状态、baseline/candidate EXPLAIN 摘要和相对误差。
