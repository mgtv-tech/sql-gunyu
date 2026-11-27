# 03 - MySQL 实库集成、Shadow 与索引校准测试报告

> 返回总报告：[TEST_REPORT.md](../TEST_REPORT.md)

## 基本信息

| 字段 | 内容 |
| --- | --- |
| 当前状态 | `PASS` |
| 测试日期 | 2026-11-26 |
| Git Commit | `41838e6`（含实测工作区改动） |
| 实测 MySQL 版本清单 | `mysql:8.0.45`、`mysql:5.7.44`、`mysql:8.4.13` |
| 工具链 / 主机 | `go1.25.10 darwin/arm64`（`Darwin 25.5.0 arm64`） |
| 目标环境类型 | 本地 Docker 临时可丢弃容器（仅监听 `127.0.0.1`，测后已全部 `docker rm -f` 销毁） |


## 前置安全与授权确认

> **强制要求**：本报告涉及建表、灌数、建删索引等数据库写操作。执行前必须确认：
> - [x] 已获得用户明确授权；
> - [x] `SQL_GUNYU_MYSQL_TEST_DSN`、`SQL_GUNYU_MYSQL_SHADOW_DSN`、`SQL_GUNYU_MYSQL_QUALIFICATION_DSN` 均指向可丢弃的本地回环（`127.0.0.1`）Docker 容器测试 schema；
> - [x] 报告、日志中绝不记录真实 DSN、密码、主机名或生产样本行；容器测后销毁，脱敏证据保存在本机临时目录。

## 测试目标与验收标准

- 连通性审计 Smoke（`test-mysql-smoke`）与审计/成本集成矩阵（`test-mysql-matrix`）通过。
- Shadow MySQL 不可见索引后端验证（`test-shadow`）通过。
- 索引设计资格验证（`test-mysql-qualification`）通过：真实建索引前后原生 `EXPLAIN` 计划、成本方向、NULL-aware 结果集语义 Checksum、ABBA 实测与回放均通过，且测试对象清理成功。
- 实库 Planbench（`test-mysql-planbench-live`）与 Live Index Replay（`test-mysql-liveix`）通过。
- 多版本实测（`5.7.44` / `8.0.45` / `8.4.13`）按版本分别记录结果。

## 标准执行命令

```bash
# 1. MySQL 8.0.45（临时容器 127.0.0.1 随机端口，全新预建 test_gunyu / test_gunyu_shadow / sql_gunyu_phase3d_test）
export SQL_GUNYU_MYSQL_LIVE_VERSION='8.0.45'
export SQL_GUNYU_PHASE3D_MUTATE=1
make test-mysql-live

# 2. MySQL 5.7.44（127.0.0.1 随机端口）与 MySQL 8.4.13（127.0.0.1 随机端口）
make mysql-init
make test-mysql-smoke
make test-mysql-matrix
```

## 执行结果汇总

| MySQL 版本 | 子套件 | 状态 | 用例数 / 失败 / Skip | 耗时 | 关键指标 / 备注 |
| --- | --- | --- | --- | --- | --- |
| `8.0.45` | `make test-mysql-live`（总入口） | `PASS` | 7 个子阶段通过 | — | 按各子阶段最终结果汇总 |
| `8.0.45` | └ `mysql-init` | `PASS` | - | - | 初始化 `test_gunyu` 成功 |
| `8.0.45` | └ `test-mysql-smoke` | `PASS` | 1 / 0 / 0 | `1.22s` | 实库连接与审计通过 |
| `8.0.45` | └ `test-mysql-matrix` | `PASS` | 1252 / 0 / 0 | `260.83s` | tests/mysql 与 pkg/mysql/cost 均通过；耗时为包内耗时之和 |
| `8.0.45` | └ `test-shadow` | `PASS` | 1 / 0 / 0 | `0.34s` | 不可见索引验证通过 |
| `8.0.45` | └ `test-mysql-qualification`（实库与录制回放） | `PASS` | 实库通过，0 Skip；回放 14 / 0 / 0 | — | 实库资格验证通过 |
| `8.0.45` | └ `test-mysql-planbench-live` | `PASS` | 51 条 / 0 失败 / 0 Skip | — | 44 PASS / 7 CHECK / 0 FAIL |
| `8.0.45` | └ `test-mysql-liveix` | `PASS` | 1 / 0 / 0 | `480.42s` | 完成 18 个实库索引案例，其中 `P12-B` 观察到 1 项索引漏荐。临时 schema 残留为 0 |
| `8.4.13` | `mysql-init` / `smoke` / `matrix` | `PASS` | 1251 / 0 / 1 | `53.78s` | 矩阵统计；Smoke 单独通过。仅未配置 Shadow 的专用测试跳过。 |
| `5.7.44` | `mysql-init` / `smoke` / `tests/mysql` | `PASS` | 29 / 0 / 0 | `3.92s` | 矩阵统计；Smoke 单独通过。5.7 CTE 静态回退通过。 |
| `5.7.44` | `pkg/mysql/cost` | `PASS` | 1222 / 0 / 1 | `49.69s` | 矩阵统计；Smoke 单独通过。仅未配置 Shadow 的专用测试跳过。 |

## 清理与 Skip 明细

- **清理与零残留确认**：
  - `8.0.45`、`5.7.44`、`8.4.13` 测后 `SHOW DATABASES` 均无残留 `sgy_ixlab_*` schema；
  - 全部临时 Docker 容器已销毁，`docker ps` 确认零残留。
- **Skip 明细**：
  - `8.0.45`：0 Skip。
  - `5.7.44`、`8.4.13`：各 1 条白名单 Skip（`TestShadowMySQLBackendWithRealInvisibleIndex`，因未对 5.7/8.4 单独设置 `SQL_GUNYU_MYSQL_SHADOW_DSN`）。

## 结论

**PASS**。
