# 贡献指南

感谢你参与 `sql-gunyu`。本项目欢迎缺陷修复、测试、文档、规则、数据库适配、成本模型和工程质量方面的贡献。

SQL 审计与优化建议可能影响生产数据库的查询结果、写入范围和锁行为，因此所有贡献都必须优先保证 SQL 语义正确，并提供与风险相匹配的测试证据。

完整测试标准见 `docs/testing.md`。本文说明贡献流程和合并要求。

## 开始之前

建议先阅读：

- `README.md` 或 `README.zh-CN.md`；
- `docs/testing.md`；
- 仓库根目录及目标目录中的 `AGENTS.md`；
- MySQL 或 PostgreSQL 对应的规则、设计和测试文档。

开发环境至少需要：

- Go 1.22 或兼容工具链；
- Git；
- PostgreSQL parser 所需的 CGO 环境；
- 仅在运行 opt-in 集成测试时准备 disposable MySQL/PostgreSQL 实例。

普通单元测试和离线回归必须能够在没有数据库、网络和 DSN 的环境中运行。

## 选择正确的修改层

提交修改前先确定问题属于哪一层：

- parser/binder：语法、AST、字段位置、alias、query block 和名称解析；
- EXPLAIN：原生计划解析、节点、字段和条件映射；
- metadata/db：schema、索引、统计、采样、权限和缓存；
- optimizer/rules：诊断、建议、Issue 字段、去重和排序；
- cost/what-if：选择率、访问路径、物理算子、候选设计和 whole-query 比较；
- analysis/API：跨数据库公共结果、序列化和错误契约；
- locale/docs：消息、翻译、规则状态和公开行为。

请在根因所属层修复问题。不要在高层增加 SQL 字符串判断来绕过 parser、metadata 或 cost model 缺陷。

## 基本贡献流程

1. 检查工作区和目标代码的现有行为。
2. 为缺陷增加能够在旧实现上失败的回归测试，或为新能力先定义验收用例。
3. 完成最小范围的实现。
4. 运行目标 package 测试。
5. 提交前运行 `make ci-fast`；准备 PR 时运行 `make ci`。
6. 根据影响补充真实数据库 smoke/matrix 或 benchmark。
7. 更新相关文档和本地化资源。
8. 在 PR 中说明验证结果、未执行测试和剩余风险。

避免在同一个 PR 中混入无关重构、批量格式化、依赖升级或 Golden 重写。较大的设计变化应先通过 issue、讨论或独立设计文档达成共识。

## 验证入口

- 开发过程中：先运行受影响 package 的 `go test`，获得最快反馈。
- 一般提交前：运行 `make ci-fast`，覆盖 vet、全部离线测试、外部 fixture replay 和 diff check。
- 准备 PR：运行 `make ci`，在 `ci-fast` 基础上增加 race 测试。
- 修改数据库连接、catalog/metadata、原生 EXPLAIN、provider、初始化或清理逻辑：在安全的 disposable 数据库上追加对应 smoke 测试。
- 修改版本兼容、计划校准、真实索引或批量加载行为：按影响追加 matrix 或 benchmark；这些命令不属于默认 CI。

## 测试责任

所有行为变更都应增加或调整测试。测试范围应与修改风险相匹配，具体要求以 `docs/testing.md` 为准。

通常至少需要：

- 缺陷修复：回归用例、相邻反例和相关边界；
- 新规则：正例、反例、边界、稳定 Issue 字段和语言测试；
- parser/binder：结构、位置、作用域和不支持语法的明确行为；
- EXPLAIN：支持版本、缺失字段、未知节点和降级；
- metadata/cache：权限、缺统计、缓存失效、复制隔离和并发；
- 索引建议：可执行性、现有索引、列序、覆盖、类型和不安全降级；
- cost/what-if：baseline/candidate、输出行数、访问路径、索引使用和成本方向；
- 公共 API：编译、JSON、稳定排序、omitempty 和错误契约；
- 热路径：benchmark 或其他性能证据。

测试应断言稳定语义字段，而不是只比较易变化的完整描述文本。

## SQL 语义和推荐安全

规则、改写和索引建议必须考虑：

- `NULL` 和三值逻辑；
- 隐式类型转换、字符集、collation 和 operator class；
- JOIN 保留行和谓词下推边界；
- 子查询相关性以及 `IN`、`NOT IN`、`EXISTS`；
- `DISTINCT`、聚合、窗口函数和集合运算；
- 排序、分页和无显式排序时的不确定性；
- DML 目标、WHERE 范围、多源匹配和锁行为；
- identifier quoting、索引列、类型和长度限制。

如果无法证明建议安全，不应生成可执行 SQL，应返回解释、限制或不可评估状态。

## Golden 和 fixture

Golden 与 fixture 是回归证据，不是实现正确性的替代品。

修改它们时必须：

- 先确认差异来自预期算法、契约或数据库版本变化；
- 使用项目提供的固定、可复现流程生成；
- 检查完整语义差异，而不只是让测试通过；
- 在 PR 中说明生成命令、来源版本和关键变化；
- 避免与无关功能修改混在一起；
- 确保不包含 DSN、密码、hostname、role、生产标识或样本数据。

禁止机械批量更新 Golden、降低阈值或删除失败用例。

## 真实数据库测试

真实数据库测试默认 opt-in，并且只能连接 disposable database/schema。

运行前必须确认：

- 使用正确的 MySQL/PostgreSQL 环境变量；
- server major 与测试目标一致；
- 测试是否会创建或删除表、schema、索引或扩展对象；
- cleanup 和残留对象检查是否完整；
- DSN 和数据库信息不会写入输出。

库的正常分析路径不得执行用户 DML、DDL 或推荐 SQL。需要验证真实索引或结果语义时，只能由隔离的测试 harness 在明确授权的测试数据库中执行。

未运行真实数据库测试是允许的，但 PR 必须说明原因以及由哪个 CI、nightly 或 maintainer 流程补充验证。

## 并发和性能

涉及共享缓存、catalog、统计、采样或全局优化时，应运行 race 测试并验证对象没有被原地修改。

涉及热路径时，应评估：

- 算法复杂度；
- AST 遍历和解析次数；
- 数据库 round trip；
- metadata、statistics 和 sampling 请求；
- cache 命中和失效；
- 内存分配和大对象复制；
- 并发锁竞争。

可能产生显著性能变化时，请提供同一环境下的 benchmark、性能测试或 profiling 对比。

## 文档和本地化

以下变化需要同步更新文档：

- 公共 API、配置、支持版本或公开行为；
- 规则实现状态、severity 或建议内容；
- 成本语义、比较范围、provider、单位或阈值；
- canonical workload、fixture、benchmark 或集成测试流程。

新增或修改诊断消息时，应保留默认英文消息并更新中文翻译，同时验证默认语言和 request-level override。

## AI 辅助贡献

项目允许使用 AI 编程工具，但 AI 生成代码与人工代码遵循相同质量标准。

提交者必须：

- 理解并能够解释提交的实现和测试；
- 验证 AI 没有绕过正确代码层；
- 检查 SQL 语义、数据库安全、并发和性能风险；
- 独立确认测试确实执行，而不是被 build tag、环境或 skip 绕过；
- 对最终代码、测试、文档和数据库操作承担责任。

不得以“AI 建议”“AI 已测试”或生成的报告代替可复现的测试证据。

## 提交 Pull Request

PR 描述至少应包含：

- 问题和目标；
- 修改所属层及主要行为；
- SQL 语义、兼容性、并发和性能风险；
- 新增或修改的测试；
- 实际执行的命令及结果；
- 未运行的真实数据库、版本、性能或 race 测试及原因；
- Golden、fixture、阈值、skip、timeout 是否变化；
- 文档和本地化是否更新；
- 已知限制和后续工作。

Reviewer 可能要求拆分无关修改、补充反例或真实数据库证据、恢复被弱化的断言，或将重大设计变化移到独立讨论。

## 合并条件

一般情况下，PR 需要满足：

- 修改范围清晰且位于正确代码层；
- SQL 语义和数据库安全风险已说明；
- 必要测试已增加并通过；
- 必需 CI 检查通过；
- Golden、fixture 和阈值变化经过人工审查；
- 公共文档、规则状态和翻译已同步；
- 没有提交本地结果、coverage、日志、数据库导出或凭据。

通过 CI 不代表修改必然正确；维护者会结合实现、测试有效性和数据库证据进行审查。
