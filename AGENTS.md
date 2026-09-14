# AGENTS.md

本文适用于整个 `sql-gunyu` 仓库，用于约束自动化编码代理和 AI 编程工具的工作方式。

本文不是完整测试规范。开始工作前必须阅读当前目录及父目录中适用的
`AGENTS.md`。其他文档按任务范围读取：

- 涉及贡献流程、Pull Request 或合并要求时，阅读 `CONTRIBUTING.md`；
- 修改代码、测试或公开行为时，先判断修改所属层，再阅读
  `docs/testing.md` 中与该层对应的章节；
- 涉及跨层能力、公共分析契约、测试基础设施、CI、Golden、fixture、真实数据库、
  成本模型、共享缓存、并发或性能时，完整阅读 `docs/testing.md`；
- 纯文档勘误、注释调整或不改变行为的局部重构，无需完整阅读上述文档。

可按以下范围定位 `docs/testing.md`：

| 修改范围 | 重点章节 |
|---|---|
| 公共 API 或结果模型 | 按修改层选择测试、回归测试 |
| Parser 或 Binder | Parser 和 Binder、SQL 语义验证 |
| 规则或诊断 | 规则和诊断、SQL 语义验证 |
| 索引或 SQL 建议 | 索引和 SQL 建议、SQL 语义验证 |
| EXPLAIN、Metadata 或 Statistics | EXPLAIN、Metadata 和 Statistics |
| Cost 或 What-if | Cost 和 What-if、确定性和并发、性能和规模 |
| Golden 或 Fixture | Golden 和 Fixture |
| CI 或真实数据库 | 真实数据库安全、CI 分层、Skip、失败和阈值 |

如果局部 `AGENTS.md` 与本文冲突，以适用范围更具体的文件为准；用户在当前任务中的明确要求优先级更高。

## 项目范围

`sql-gunyu` 是用 Go 编写的 SQL 审计与优化建议框架，当前支持 MySQL 和 PostgreSQL，主要能力包括：

- SQL 解析、AST 转换、名称绑定和静态规则审计；
- MySQL 和 PostgreSQL 原生 EXPLAIN 解析；
- schema、索引、统计信息和受控采样数据收集；
- 访问路径、JOIN、子查询、排序、聚合、CTE、窗口函数和 DML 的成本估算；
- 索引建议、SQL 改写建议和 whole-query what-if 比较；
- 稳定诊断结果、公共分析契约和多语言消息。

优化建议必须优先保证 SQL 语义正确。任何性能改进都不得以改变结果集、`NULL` 语义、重复行、排序、聚合结果、锁行为或 DML 影响范围为代价。

内部成本和候选计划用于在一致模型内比较相对收益，不是数据库原生候选计划，也不是实际执行时间。不得把模型成本下降表述为数据库一定选用该计划或实际耗时按同比例下降。

## 仓库结构

- `pkg/analysis/`：跨数据库公共分析契约；
- `pkg/mysql/`：MySQL Agent、Parser、EXPLAIN、元数据、规则和成本模型；
- `pkg/postgresql/`：PostgreSQL Agent、Parser、Binder、EXPLAIN、元数据、规则、成本模型和 HypoPG provider；
- `pkg/i18n/`、`locales/`：公共和方言本地化资源；
- `tests/mysql/`：MySQL 真实库测试、canonical workload、fixture 和 planbench；
- `tests/postgresql/`：PostgreSQL 真实库测试、canonical workload、fixture 和 bulk loader；
- `internal/postgresqltestenv/`、`internal/postgresqltestworkload/`：PostgreSQL 测试环境安全检查和共享 workload 契约；
- `docs/mysql_sql_rules.md`、`docs/postgresql_sql_rules.md`：方言规则状态；
- `docs/testing.md`：完整测试规范。

主要分析流程为：

```text
Agent -> Parser/Binder -> EXPLAIN -> Metadata/Statistics
      -> Optimizer rules -> Cost/what-if -> Issues/Suggestions
```

修改前必须先判断问题属于哪一层。不得在 optimizer 中增加 SQL 字符串特例来掩盖 parser、binder、metadata、EXPLAIN 或 cost model 的根因。

## 工作流程

1. 执行 `git status --short`，识别并保留用户已有修改。
2. 阅读适用的 `AGENTS.md`，并按上述规则读取任务所需的贡献和测试文档。
3. 定位问题所属层，检查现有公共 API、规则名、JSON 字段、阈值和兼容范围。
4. 对缺陷先增加能够复现问题的回归测试；新能力至少考虑正例、反例和边界。
5. 实现最小、可验证的修改，不顺手重构或格式化无关文件。
6. 从最窄的测试开始，逐步扩大验证范围。
7. 检查语义、性能、并发、确定性、兼容性和数据库安全影响。
8. 最终报告修改、验证、未执行测试及剩余风险。

未经任务明确要求，不得修改公共 API、JSON 契约、规则名、Issue 类型、默认阈值或支持版本。

## 分层边界

- SQL 语法、AST、字段位置和 query block 问题应在 parser/binder 修复；
- 原生计划字段、节点和条件映射问题应在 EXPLAIN 层修复；
- schema、索引、统计、采样、权限和缓存问题应在 db/metadata 层修复；
- 选择率、访问路径、物理算子和候选计划问题应在 cost 层修复；
- optimizer 负责使用已有证据生成诊断、建议、去重和稳定输出；
- 公共字段和跨数据库序列化问题应在 `pkg/analysis/` 或对应公共结果模型处理。

静态 AST 规则只能报告由 SQL 文本证明的事实。依赖索引、数据量、选择率、统计信息或执行计划的结论必须使用 metadata 或 EXPLAIN 证据。

## SQL 语义要求

增加或修改规则、改写、索引建议和成本模型时，至少检查：

- statement 类型和目标数据库版本；
- schema、表、alias 和 query block 归属；
- `NULL`、三值逻辑、隐式类型转换、字符集和 collation；
- INNER/LEFT/RIGHT/FULL JOIN 的保留行语义和谓词下推边界；
- 子查询相关性、标量约束以及 `IN`、`NOT IN`、`EXISTS` 的差异；
- `DISTINCT`、`GROUP BY`、`HAVING`、窗口函数和集合运算；
- `ORDER BY`、`LIMIT`、OFFSET 和无显式排序时的不确定性；
- UPDATE/DELETE/MERGE 的目标关系、WHERE 范围、多源匹配和锁行为；
- 建议 SQL 是否可执行，identifier quoting 和索引列是否合法。

无法证明语义安全时，不得生成可执行改写或 DDL；应返回限定性解释、降低置信度或明确不可评估原因。

持久化索引设计不得由当前 SQL 的具体谓词值决定。当前值只能用于估算该 SQL 实例的预期收益，不能改变默认索引形状。

## 测试要求

具体要求以 `docs/testing.md` 为准。最低要求包括：

- 缺陷修复必须有能覆盖根因的回归测试；
- 新规则必须覆盖正例、反例、边界、稳定语义字段和适用语言；
- parser 变更必须验证 AST 结构、位置、alias 和 query block；
- EXPLAIN 变更必须验证支持版本、缺失字段和未知节点降级；
- metadata/cache 变更必须验证权限、失效、copy/共享和并发；
- cost/what-if 变更必须同时验证 baseline 与 candidate、输出行数、访问路径、索引使用和成本方向；
- 共享缓存、catalog、采样或全局优化变更必须运行 race；
- 热路径或可能显著增加数据库请求的变更必须提供 benchmark、性能测试或 profiling 证据。

普通单元测试必须默认离线运行，不得依赖网络、真实数据库或本机环境变量。

## 禁止弱化测试

不得为了让 CI 通过而：

- 机械更新 Golden 或 fixture；
- 删除正例、反例、边界或语义断言；
- 把失败改为日志、`CHECK`、warning 或无条件 skip；
- 放宽成本误差、覆盖率、性能、timeout 或其他阈值；
- 只断言结果非空而不验证稳定语义字段；
- mock 掉本应由真实数据库验证的核心行为；
- 使用当前时间、无固定 seed 的随机数或 map 遍历顺序生成结果。

确需修改 Golden、阈值、skip 或 timeout 时，必须证明原因来自预期算法、数据库版本或测试环境变化，并在交付报告中单独说明。

## 数据库安全

- 库的正常分析路径只能解析 SQL、读取 metadata/statistics 和执行不带 `ANALYZE` 的 EXPLAIN；
- 不得执行调用方提供的 DML、DDL 或推荐 SQL；
- 不得把真实 DSN、密码、生产库名、hostname、role 或样本行写入代码、日志、文档和 fixture；
- 未经用户明确授权，不得运行会创建、删除或修改数据库对象的初始化、benchmark、fixture 生成和 cleanup 命令；
- 真实库测试必须使用明确的 disposable database/schema；
- 测试创建的表、schema、索引和扩展状态必须通过 `t.Cleanup` 或等价机制恢复；
- cleanup 失败必须使测试失败，并在可能时执行独立残留对象审计；
- 缺少对应 DSN 时集成测试应明确 skip，不得回退到硬编码凭据。

## Go、并发与性能

- 保持 Go 1.22 兼容；
- 修改 Go 文件后运行 `gofmt`；
- exported identifier 必须有准确的 Go doc；
- 使用 `%w` 保留错误原因并增加操作、表、规则或计划阶段上下文；
- 长数据库操作必须使用调用方提供的 `context.Context`；
- 共享缓存、统计、索引 slice 和计划对象视为可能被并发读取，不得原地修改；
- what-if 分析应先复制再修改共享数据；
- 避免重复 AST 遍历、重复解析、重复 metadata 请求、无条件采样和大对象复制；
- 输出不得依赖当前时间、随机采样顺序或 map 遍历顺序。

## 文档与本地化

- 公共 API、配置、支持版本或行为变化时更新 README 和 API 文档；
- 规则状态、severity 或行为变化时更新对应方言规则文档；
- 成本语义、比较范围、阈值或 benchmark 变化时更新相关设计和测试文档；
- 默认英文消息放在 Go `i18n.Message` 中，中文翻译放在对应 locale 文件；
- 规则消息变化应测试默认英文、中文和 request-level language override。

## 验证命令

按修改范围从窄到宽执行：

```bash
gofmt -w <changed-go-files>
go test ./path/to/changed/package -count=1
go test ./... -count=1
go vet ./...
git diff --check
```

影响共享状态、缓存、catalog、采样或全局优化时还应执行：

```bash
go test -race ./pkg/mysql/... ./pkg/postgresql/... -count=1
```

`make ci-fast` 是日常和提交前的快速离线入口；`make ci` 是 PR 前的完整离线入口，并在 `ci-fast` 基础上增加 race 测试。真实 MySQL、PostgreSQL、shadow、HypoPG、真实索引和 bulk 测试均为 opt-in，只能在获得授权并确认目标安全后运行。

## 交付要求

最终报告必须包含：

- 修改的文件和行为；
- 新增或调整的测试；
- 实际执行的验证命令及结果；
- 未执行的真实数据库、性能或版本测试及原因；
- Golden、fixture、阈值、skip 或 timeout 是否变化；
- 当前仍存在的模型限制、兼容性风险和后续工作。

不得提交 `tests/*/workloads/results/`、coverage 输出、日志、临时数据库导出、真实配置或凭据。
