# 测试规范

## MySQL offline acceptance

Static, Dynamic, Analyze, fixture lint, cost contracts, and recorded replay have
independent Make targets. CASE selects literal scenario ID prefixes; zero
matches fail. The aggregate rejects CASE, attempts every stage even after a
failure, and returns nonzero if any stage fails.

Grouped scenarios, shared inputs, and current coverage manifests live under
`tests/mysql/testdata/`. `make test-matrix-lint` checks current case/run/assertion
ownership and registry drift; it does not depend on migration ledgers or process
reports. Live-only contracts are linted as assets, not counted as offline passes.
The retained live command is `tests/mysql/cmd/live_acceptance/`; offline targets
run its unit tests, never its database-writing entry point.

Sampled-statistics and positive-recommendation cases provide bounded synthetic
evidence, not native-plan or release qualification. Recorded replay compares
reviewed model expectations while preserving independent semantic and native
mismatch checks. No failure may be waived to declare test organization complete.
See [the MySQL test guide](../tests/mysql/README.md) for commands, coverage
boundaries, replay expectations, and opt-in live safety requirements.

本文定义 `sql-gunyu` 的测试目标、分层、最低要求和验收口径，是项目测试要求的唯一完整事实来源。

`CONTRIBUTING.md` 面向 contributor 概括贡献要求，`AGENTS.md` 将本文转化为自动化代理的执行约束。二者不应复制或形成另一套测试标准。

## 测试目标

测试体系需要证明的不只是“代码能够运行”，还包括：

- SQL 被正确解析、绑定并归属到正确 query block；
- 审计结论只使用其声明的证据；
- 建议不会静默改变 SQL 语义；
- EXPLAIN、metadata 和 statistics 在支持版本上被正确解释；
- 成本模型在自身定义的范围内稳定、有限、可诊断；
- whole-query baseline 和 candidate 在相同模型、范围和单位内比较；
- 公共结果、Issue、建议和错误契约稳定；
- 输出确定、并发安全，并具有可接受的性能；
- 真实数据库测试不会污染或误操作非测试环境；
- 支持版本和公开能力有持续验证证据。

本项目不以复现数据库优化器全部计划和精确成本为测试目标。模型差异应通过适用范围、置信度、不可评估状态和校准证据表达，而不是用个别 SQL 特例掩盖。

## 基本原则

### 语义正确优先

性能建议不得改变：

- 结果行和值；
- `NULL` 和三值逻辑；
- 重复行和去重行为；
- 聚合和窗口结果；
- 显式排序及其方向和 NULL ordering；
- DML 目标和影响范围；
- transaction、锁和并发行为。

### 证据范围一致

- 静态规则只使用 SQL 文本可证明的事实；
- 需要 schema、索引、数据量或选择率的结论必须使用 metadata/statistics；
- 需要实际访问路径的结论必须使用 EXPLAIN；
- local access-path cost 与 whole-query cost 不得混用；
- 不同 provider、model identity、scope 和 unit 的成本不得直接比较。

### 测试默认离线

普通 `go test ./...` 必须在没有网络、数据库和 DSN 时运行。纯真实库测试应使用方言对应的 integration build tag；因与离线 Golden 共用 helper 而暂时无法独立加 tag 的文件，必须在缺少 DSN 时明确 skip。真实数据库、shadow、HypoPG、真实索引、bulk load 和 fixture capture 均为显式 opt-in。

### 输出稳定可复现

测试和生产输出不得依赖：

- map 遍历顺序；
- 当前时间；
- 未固定 seed 的随机数；
- 数据库对象临时 OID；
- 不稳定 hostname、role 或 schema；
- 随机采样返回顺序。

## 测试分层

### 单元测试

验证纯函数、AST 转换、binder、规则、选择率、成本算子、renderer、缓存和错误边界。单元测试应快速、精确、默认离线。

### 组件测试

验证同一方言内部多个模块的组合，例如 parser + binder、EXPLAIN + metadata、optimizer + cost、Agent + locale。

### 离线回归

使用 canonical workload、脱敏 fixture 和 Golden 验证完整计划树、公共结果、determinism 和已审查行为。

### 真实数据库集成

连接明确授权的 disposable database，验证 server version、catalog、原生 EXPLAIN、真实索引、provider、cleanup 和残留对象。

### 差分与校准

将内部模型与数据库原生 EXPLAIN、真实索引前后计划或受控执行结果比较。测试必须区分：

- 结构一致；
- 成本方向一致；
- 索引使用一致；
- 数值误差在声明范围内；
- 明确不可评估；
- 真实结果语义一致。

### 非功能测试

包括 race、并发、性能、规模、fuzz、故障注入、安全和兼容性。

## 按修改层选择测试

| 修改层 | 最低测试内容 |
|---|---|
| 公共 API/结果模型 | 编译契约、JSON、omitempty、错误类型、稳定排序、向后兼容 |
| Parser/AST | 正确语法、错误语法、边界、位置、原文、alias、query block、不支持节点 |
| Binder/Resolver | schema、大小写、quoted identifier、歧义、shadowing、CTE、LATERAL、相关子查询 |
| 审计规则 | 正例、反例、边界、配置、证据要求、稳定 Issue 字段、去重、语言 |
| EXPLAIN | 支持版本、缺失字段、未知节点、嵌套计划、DML、畸形响应、降级 |
| Metadata/Statistics | level、权限、缺统计、空表、分区、扩展统计、采样、缓存 |
| 索引建议 | 列序、前缀、覆盖、冗余、类型、长度、collation/operator class、可执行 DDL、不安全降级 |
| Cost/what-if | baseline、candidate、算子、选择率、行数、索引使用、方向、单位、identity、数值 guard |
| Agent | offline static、connected analyze、request option、语言、capability、error mapping、cache invalidation |
| 并发/缓存 | race、共享对象隔离、失效、TTL/容量、相同请求稳定性 |
| 性能热路径 | benchmark、分配、复杂度、数据库请求数量、规模边界 |

测试范围不能只由文件位置决定。修改公共行为时还应覆盖上层 Agent 和 API；修改底层模型时还应覆盖使用该模型的候选计划。

## 回归测试

缺陷修复应增加能够在旧实现上失败、在新实现上通过的回归测试。

回归测试通常应包含：

- 直接复现缺陷的正例；
- 不应触发相同行为的反例；
- 与缺陷相关的边界；
- 必要的错误或降级原因；
- 对公共行为有影响时的 Agent/API 断言。

测试应定位根因，而不是只固定最终描述字符串。无法合理增加测试时，PR 必须说明原因并提供替代验证证据。

## Parser 和 Binder

Parser 测试应验证：

- statement 类型和方言特有语法；
- AST 结构、字段位置和原始文本；
- schema、表、alias 和 query block ID；
- predicate、projection、ordering、grouping 和 limit 证据；
- DML target 与 source；
- 不支持节点的明确错误或 capability degradation；
- 多语句和参数化 SQL 的公开行为。

Binder/Resolver 测试应覆盖：

- quoted/unquoted identifier 和数据库大小写规则；
- 默认 schema/search path；
- 同名表、alias shadowing 和歧义列；
- CTE、derived table、LATERAL 和相关父作用域；
- wildcard 展开和 projection alias 可见范围；
- DML source/target ownership。

## 规则和诊断

每条新增或行为变化的规则应考虑：

- 正例；
- 反例；
- 最小边界和阈值边界；
- 配置关闭或自定义阈值；
- `RequiresAST`、`RequiresExplain` 或 `RequiresBoth` 是否准确；
- `Rule`、`Source`、`Category`、`Type`、`Severity`、`Clause`、schema/table/column 和 location；
- 建议 reason；
- 可执行 action 的存在或安全降级后的缺失；
- 多规则之间的去重和稳定排序；
- 默认英文、中文和 request-level language override。

规则测试优先断言稳定字段，不要求每个测试完整匹配描述文本。翻译测试应确认实际选择了目标语言，而不只检查字符串非空。

## 索引和 SQL 建议

索引候选测试应覆盖：

- equality、range、join、order、group 和 covering 列序；
- 现有索引及左前缀；
- 多个单列索引与复合索引；
- unique、partial、expression、included column 和索引方法；
- 数据类型、长度、字符集、collation 和 operator class；
- 低选择率、缺统计和未知基数；
- 冗余索引、写放大和存储成本；
- quoted identifier 和生成 SQL 可解析；
- persistent design 不依赖当前 predicate literal；
- 无足够证据时不生成 action。

SQL 改写测试必须证明结果语义等价。不能证明时只能提供解释性建议。

## EXPLAIN、Metadata 和 Statistics

EXPLAIN 测试应使用支持版本的真实或审查过的 fixture，并覆盖：

- 常见 scan、join、sort、aggregate、subquery、CTE、window、set 和 DML 节点；
- 嵌套和并行计划；
- 分区和 runtime pruning；
- 未知节点与扩展节点；
- server version 特有字段缺失；
- 空、畸形、部分响应；
- 不带 `ANALYZE` 的安全执行前缀。

Metadata/Statistics 测试应覆盖：

- Base、Stats、Samples 等不同采集级别；
- 无权限、统计不可见和部分 catalog 可见；
- 空表、零页、未知基数和陈旧统计；
- histogram、MCV、NDV、相关性和扩展统计；
- 分区 parent/child 和 index family；
- cache key 中的数据库、role、profile、settings 和 snapshot identity；
- 返回副本、失效范围和并发读取。

轻量或静态路径不得因为测试便利而无条件触发昂贵统计或采样。

## Cost 和 What-if

MySQL 验证自身的成本模型。PostgreSQL 通过 HypoPG 对同一 SQL 使用同一专用会话的原生 EXPLAIN 做比较。两侧各自保留规划器估计行数。真实结果语义由独立的 SQL 测试验证。

PostgreSQL 自建成本模型、模型回放和校准在 `dev/pg_cost_model` 实验分支维护。

成本测试至少验证：

- baseline 与 candidate 使用相同 provider、model identity、scope 和 unit；
- 访问路径、物理算子和完整计划树；
- output rows、cost rows、rows examined 和保留行边界；
- 实际使用的索引，而不只是候选列表；
- whole-query 总成本方向；
- candidate 未使用、无收益或不可评估的明确状态；
- 缺统计、零行、未知 cardinality、overflow、NaN、Inf 和负值 guard；
- cache identity、候选 fingerprint 和输入顺序确定性；
- DML 读取成本与写维护成本的范围说明。

不得通过为单条 SQL、单个 EXPLAIN 值或 Golden case 增加特例来获得数值匹配。

## SQL 语义验证

所有建议和模型变化应根据适用场景检查：

- `NULL`、`IS NULL`、null-safe comparison；
- `NOT IN` 中 nullable 输出；
- INNER/LEFT/RIGHT/FULL JOIN 保留行；
- predicate pushdown 的安全边界；
- scalar、correlated 和 uncorrelated subquery；
- `DISTINCT`、集合去重和重复行；
- aggregation、HAVING 和 window frame；
- outermost ordering、NULL ordering、LIMIT 和 OFFSET；
- UPDATE/DELETE/MERGE target 和多源匹配；
- row locking、NOWAIT、SKIP LOCKED 和 transaction 语义。

内部模型测试应至少验证逻辑 output rows 不因候选物理设计而改变。真实执行测试应使用 NULL-aware checksum；存在显式 outer ORDER BY 时 checksum 必须顺序敏感，否则应规范化行顺序。

DML 语义测试只能在明确授权的隔离 harness 中执行，并应验证影响行、最终状态、回滚和锁边界。

## 方言与版本矩阵

每个公开支持的数据库版本必须有明确证据。版本测试至少应覆盖：

- 最低支持版本；
- 主要兼容边界；
- 当前稳定版本；
- 版本特有语法、EXPLAIN 字段、catalog 和成本参数；
- 实际连接版本与 CI matrix target 一致。

当前 PostgreSQL profile 为 16 和 17，应分别运行，不得让 PG17-only 测试进入 PG16 job。MySQL 应根据公开支持范围建立对应的最低版本和当前版本矩阵。

固定 patch/image 用于可复现校准，floating major 用于发现新 patch 行为。floating 结果不得自动重写 fixture。

## Golden 和 Fixture

Golden 适用于锁定稳定输出和计划结构，但不能代替正确性 oracle。

每次 Golden/fixture 更新必须：

- 由预期实现、契约或数据库版本变化触发；
- 使用固定版本和记录清晰的生成流程；
- 先查看首个语义差异，再决定是否更新；
- 更新后在关闭 update flag 的情况下重新运行；
- 保留不可评估和 mismatch 信息，不把失败伪装为成功；
- 使用稳定 identity，移除临时 OID、schema、hostname、role 和时间；
- 不包含 DSN、密码、样本行和生产标识。

从真实数据库录制的计划、成本和校准期望必须绑定方言、精确 server
version、profile 和 model revision。fixture 目录版本与内容版本不一致时必须
失败，不得回退到其他 patch/major 的期望。纯内部模型期望可以使用明确的半开
版本范围，但同一输入必须恰好命中一条期望；无命中或范围重叠均应失败。

真实数据库成本误差、方向、索引使用和语义 checksum 应由独立断言控制，不能仅以“与旧 Golden 相同”为通过条件。

本地生成结果应写入明确的 results 或临时目录，不得提交到仓库。

## 真实数据库安全

真实库测试必须：

- 仅在显式 DSN 存在时运行；
- 验证数据库类型、server major 和目标 profile；
- 使用明确的 disposable database/schema；
- 默认拒绝未经单独授权的远程 DDL；
- 对自建对象使用受控命名；
- 在执行 mutation 前完成目标验证；
- 使用有界 context；
- 通过 `t.Cleanup` 或等价机制恢复；
- cleanup 失败时报告失败；
- 测试结束后检查残留 schema、table 和 index；
- 不打印 DSN、密码和敏感 catalog 信息。

库代码的分析路径不得执行用户 SQL。测试 harness 可以在授权范围内创建测试对象或执行推荐 DDL，但必须与库代码隔离。

## 确定性和并发

确定性测试应验证：

- 相同输入重复运行得到字节一致或语义一致结果；
- 反转 relation、candidate、statistics 和注册顺序不改变输出；
- fingerprint 对语义变化敏感，对无关顺序稳定；
- 排序和去重不依赖 map；
- fixture 和 report 序列化稳定。

共享 cache、catalog、provider、statistics 和 plan object 的修改需要：

- 并发请求测试；
- copy/alias 测试；
- cache invalidation 测试；
- `go test -race`。

## 性能和规模

可能影响热路径的变更应评估：

- parser 和 binder 吞吐；
- whole-query candidate 搜索；
- join 枚举和组合复杂度；
- AST 和计划树重复遍历；
- metadata round trip 和批处理；
- cache 命中率和 lock contention；
- 分配量和对象复制；
- 大表、宽表、大量候选和深层 SQL。

性能对比应尽量使用相同 host、Go 版本、数据库版本、数据集和参数。结果应记录时间、分配和测试范围，不得把数据库 cost 当成 latency。

仓库通过 `make benchmark` 统一运行 MySQL parser、共享 metadata cache、
PostgreSQL parser 的离线 benchmark。定时 CI 运行该入口，
用于保留可复现的时间与分配证据；跨运行比较仍需固定 runner 后再设置独立阈值，
不得直接把共享 runner 的抖动当成回归。

## Fuzz、属性和故障注入

适合增加 fuzz 或属性测试的入口包括：

- SQL parser 和 AST converter；
- EXPLAIN JSON decoder；
- identifier/index DDL renderer；
- fixture/manifest loader；
- selectivity 和数值 guard；
- plan normalization 和 fingerprint。

重要属性包括不 panic、不越界、不产生 NaN/Inf、输出稳定、添加候选不改变逻辑语义、未知输入明确降级。

故障注入应覆盖 context cancellation、deadline、数据库断连、权限不足、部分响应、cleanup 失败、provider reset/rollback 失败和 cache stale identity。

## CI 分层

### Pull Request

PR 默认应执行：

- format/diff 检查；
- `go vet`；
- 全部离线测试；
- Golden 和 fixture replay；
- race；

真实库 smoke 不属于普通 PR 的默认依赖。只有修改连接、catalog、原生
EXPLAIN、provider 或 cleanup 契约，且 CI 已配置安全 disposable database
时，才按受影响方言显式增加对应 smoke。

### Nightly

Nightly 适合执行：

- 全数据库版本矩阵；
- shadow 和 HypoPG；
- 真实索引完整矩阵；
- 较长 fuzz；
- benchmark 和规模回归；
- 依赖漏洞与静态安全扫描。

### Release

发布前应确认：

- 所有支持版本通过；
- canonical workload 完整；
- 真实计划、成本方向和声明的校准范围通过；
- 语义 checksum 通过；
- 没有非白名单 skip；
- cleanup 和残留审计通过；
- 文档中的支持范围与测试证据一致。

## Skip、失败和阈值

- 离线测试不得因缺少环境而 skip；
- 真实库测试只允许因对应 DSN 或显式可选扩展缺失而 skip；
- CI 已提供目标数据库时，版本或 capability 不匹配应失败而不是 skip；
- cleanup 失败、残留对象、语义不一致和错误 provider identity 必须失败；
- `CHECK`、warning 和报告字段不能替代 release gate；
- 放宽误差、覆盖率、性能、timeout 或其他阈值必须单独说明和审查。

建议 CI 使用 `go test -json` 审计 skip，避免测试表面通过但核心集成路径未执行。

## 测试组织

- 单元测试放在实现 package 附近；
- 跨模块真实库测试放在 `tests/mysql/` 或 `tests/postgresql/`；
- canonical workload 使用稳定 case ID；
- fixture 和 Golden 按方言、数据库版本和用途分目录；
- 测试名应表达行为和边界，而不只表达函数名；
- table-driven test 的每个 case 应具有稳定名称；
- 临时输出使用 `t.TempDir()` 或明确 results 目录；
- fixture generator 不得覆盖已有证据，除非显式 update 流程允许。

## 常用验证

默认离线验证：

```bash
gofmt -w <changed-go-files>
go test ./path/to/changed/package -count=1
go test ./... -count=1
go vet ./...
git diff --check
```

共享状态或全局优化：

```bash
go test -race ./pkg/mysql/... ./pkg/postgresql/... -count=1
```

日常和提交前的快速离线检查：

```bash
make ci-fast
```

需要定位所属层或仅验证单个数据库时，使用 `make test-mysql-static`、
`test-mysql-dynamic`、`test-mysql-cost`、`test-mysql-whatif` 及对应的
`test-postgresql-*` 入口；`make test-mysql-offline` 和
`make test-postgresql-offline` 分别聚合单方言离线模块。

该命令运行 vet、全部离线测试、外部 fixture replay 和 diff check。

准备 PR 时的完整离线检查：

```bash
make ci
```

该命令包含 `make ci-fast`，并额外运行 race 测试。

PR CI 将 `ci-fast` 与 `test-race` 放在两个独立 job 中并行执行；不得在
`ci-fast` job 中再次调用包含 race 的 `make ci`，以免重复执行 race。

真实数据库命令、环境变量和安全要求以 `tests/mysql/README.md`、`tests/postgresql/README.md` 和 Makefile 为准。运行任何会修改数据库的命令前必须取得明确授权。

## 验证报告

贡献者和自动化代理的最终报告应列出：

- 修改范围和所属层；
- 新增或更新的测试；
- 实际执行的命令及结果；
- 未执行的真实数据库、版本、race、fuzz 或性能测试及原因；
- 是否修改 Golden、fixture、阈值、skip 或 timeout；
- 测试环境中重要的数据库和工具链版本；
- 当前不可评估范围、模型限制和剩余风险。
