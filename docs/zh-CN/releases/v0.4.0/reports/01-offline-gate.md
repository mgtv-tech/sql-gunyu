# 01 - 离线基础门禁与公共契约测试报告

> 返回总报告：[TEST_REPORT.md](../TEST_REPORT.md)

## 基本信息

| 字段 | 内容 |
| --- | --- |
| 当前状态 | `PASS` |
| 执行时间 | 2026-11-26 17:12–17:23 PST |
| Git Commit | `41838e6`（含实测工作区改动） |
| Go 版本 / OS / Arch | `go version go1.25.10 darwin/arm64` / Darwin arm64 |

## 测试目标与验收标准

- `go vet ./...`、`git diff --check`、`check-no-archive-go` 全部通过。
- 全量离线单元测试 `go test ./... -count=1` 在无网络、无 DSN、无本地环境变量条件下全部通过，且 **0 非预期 Skip**。
- 跨方言公共契约（`pkg/analysis`、`pkg/i18n`、`internal/testdbversion`）通过：v2 报告 JSON 字段、5 级 severity、中英文与请求级语言覆盖正确。
- MySQL 资产与规则注册校验（`test-matrix-lint`、`test-mysql-fixture-lint`）及 PG 源码覆盖账本校验通过。
- MySQL 适配器在 `CGO_ENABLED=0` 下可正常编译并通过离线单测。

## 标准执行命令

```bash
# 1. 快速离线总门禁（包含 vet、test-unit、test-common-contract、test-matrix-lint、test-fixtures、diff-check）
make ci-fast

# 2. 单独核验公共契约、资产 lint 与源码覆盖账本
make test-common-contract
make test-matrix-lint
make test-mysql-fixture-lint
go test ./internal/postgresqltestworkload -run '^TestSourceCoverage' -count=1 -v

# 3. 核验 MySQL 纯 Go（零 CGO）构建与测试
CGO_ENABLED=0 go test ./pkg/analysis/... ./pkg/i18n/... ./pkg/mysql/... -count=1

# 4. Skip 审计（确认离线无隐藏 skip）
go test -json ./... -count=1 | grep '"Action":"skip"' || true
```

## 执行结果汇总

| 检查项 | 命令 | 状态 | 用例数 / 失败 / Skip | 耗时 | 备注 |
| --- | --- | --- | --- | --- | --- |
| 静态检查与 Diff 校验 | `make vet diff-check check-no-archive-go` | `PASS` | 退出码 0 | 3.11s | 无代码规范、格式或未归档文件问题 |
| 公共契约与 i18n | `make test-common-contract` | `PASS` | 98 通过 / 0 失败 / 0 Skip | 0.86s | v2 结构、5 级 Severity、中英文与请求级语言覆盖正常 |
| 规则注册与资产 Lint | `make test-matrix-lint` | `PASS` | 2 通过 / 0 失败 / 0 Skip | 4.10s | 规则注册与资产归属一致 |
| MySQL Fixture Lint | `make test-mysql-fixture-lint` | `PASS` | 144 通过 / 0 失败 / 0 Skip | 10.11s | 加载器与断言合法性校验通过 |
| 固定版本 Fixture 回放 | `make test-fixtures` | `PASS` | MySQL 51 条；PG 114 项通过 / 0 / 0 | 7.11s | MySQL 8.0.45（51 条）+ PG17 回放全部通过 |
| PG 源码覆盖账本校验 | `go test ./internal/postgresqltestworkload -run '^TestSourceCoverage' -count=1 -v` | `PASS` | 21 通过 / 0 失败 / 0 Skip | 5.11s | `missing=0, unknown=0` |
| 纯 Go (`CGO_ENABLED=0`) | `CGO_ENABLED=0 go test ./pkg/analysis/... ./pkg/i18n/... ./pkg/mysql/... -count=1` | `PASS` | 4223 通过 / 0 失败 / 0 Skip | 195.11s | 零 CGO 编译与运行正常 |
| 全量离线门禁 (`ci-fast`) | `make ci-fast` | `PASS` | 10510 通过 / 0 失败 / 0 Skip | 441.50s | 退出码 0 |

## 详细证据

- **Skip 审计结果**：测试用例 Skip 数量为 **0**（符合 0-skip 门禁标准；通过 `make -k ci-fast` 运行，Go 包装器为测试附加 `-json` 以统计用例；无测试文件的包不计入跳过）。
- **源码覆盖账本统计**：
```text
source=1997 matched=1997 handled=1997 missing=0 unknown=0;
canonical/mysql_only=2, canonical/ported=49,
go_test/capability_gap=324, go_test/existing_pg=56, go_test/mysql_only=212,
go_test/out_of_scope=415, go_test/ported=456,
scenario/capability_gap=9, scenario/mysql_only=24, scenario/ported=450
```
- **失败 / 告警记录**：无。

## 结论与回填摘要

- **本项结论**：`PASS`
- **已同步至主报告的要点**：`make ci-fast` 及全部离线基础门禁、公共契约、资产 Lint、Fixture 回放与纯 Go（`CGO_ENABLED=0`）验证均通过，离线测试用例 0 Skip。
