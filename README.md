# SQL GunYu

`sql-gunyu` 是一个面向 SQL 审计与优化建议的分析框架。

当前仓库**已实现 MySQL 适配器**，支持：
- 基于 `EXPLAIN` 的执行计划分析
- 基于 AST 的 SQL 规则审计
- 输出问题列表、严重等级、优化建议（含可执行 SQL）

后续可按同一模式扩展其他数据库引擎（如 PostgreSQL / TiDB 等）。

## 能力概览

- `ExplainSQL`：返回标准 EXPLAIN 行信息（适合展示执行计划）
- `Audit`：返回完整诊断结果（问题、建议、代价对比等）
- `AnalyzeAST`：纯静态分析（无需数据库连接）
- 可配置规则阈值、禁用规则、覆盖严重级别与建议优先级
- 支持多语言文案（默认英文，可切换中文）

## 当前支持

- 数据库引擎：MySQL（当前唯一已实现引擎）
- Go `1.22+`
- MySQL `5.6+`（`Audit` 依赖 `EXPLAIN FORMAT=JSON`，建议 `5.7+ / 8.0+`）

## 安装

```bash
go get git.imgo.tv/ft/sql-gunyu
```

## 快速开始（MySQL）

```go
package main

import (
	"context"
	"fmt"
	"log"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql"
)

func main() {
	ctx := context.Background()
	dsn := "root:root@tcp(127.0.0.1:3306)/test?charset=utf8mb4&parseTime=True&loc=Local"

	agent, err := mysql.NewAgent(ctx, dsn,
		mysql.WithDefaultLanguage("en"),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer agent.Close()

	sql := `SELECT * FROM users WHERE city LIKE '%York%' LIMIT 1000`

	// 1) 执行计划分析
	exp, err := agent.ExplainSQL(ctx, sql, mysql.WithRequestLanguage("zh"))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("explain headers:", exp.ExplainRowHeaders)
	fmt.Println("explain rows:", len(exp.ExplainRows))

	// 2) 审计与优化建议
	result, err := agent.Audit(ctx, sql, mysql.WithRequestLanguage("zh"))
	if err != nil {
		log.Fatal(err)
	}
	for _, issue := range result.Issues {
		fmt.Printf("[%s] %s: %s\n", issue.Severity.String(), issue.Type, issue.Message)
		for _, sug := range issue.Suggestions {
			for _, action := range sug.Actions {
				fmt.Printf("  -> %s\n", action.SQL)
			}
		}
	}

	// 3) 纯 AST 静态分析（无需数据库连接）
	astResult, err := agent.AnalyzeAST(ctx, sql, mysql.WithRequestLanguage("zh"))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("ast issues:", len(astResult.Issues))
}
```

## API 描述

> 说明：以下 API 为当前的 MySQL 适配器接口（`pkg/mysql`）。

### 1. 创建 Agent

```go
func NewAgent(ctx context.Context, dsn string, opts ...Option) (*Agent, error)
```

- `dsn`：MySQL 连接串，推荐带数据库名（schema）
- `opts`：可选配置（见下文）

### 2. 执行计划分析

```go
func (a *Agent) ExplainSQL(ctx context.Context, sql string, opts ...RequestOption) (*SQLExplainResult, error)
```

返回：
- `SQL`：原始 SQL
- `ExplainRowHeaders`：表头（随语言本地化）
- `ExplainRows`：每行 EXPLAIN 结果（含 `rows`、`type`、`extra` 等诊断信息）

### 3. SQL 审计（核心）

```go
func (a *Agent) Audit(ctx context.Context, sql string, opts ...RequestOption) (*optimizer.OptimizeResult, error)
```

返回核心字段：
- `issues`：命中的问题列表（类型、严重级别、定位、说明）
- `current_cost`：当前执行代价快照
- `global_cost`：基于建议后的全局代价对比（如可计算）
- `tables_analyzed`：参与分析的表

### 4. 纯 AST 静态分析

```go
func (a *Agent) AnalyzeAST(ctx context.Context, sql string, opts ...RequestOption) (*optimizer.OptimizeResult, error)
```

说明：
- 不依赖数据库连接
- 复用当前 `Agent` 的 catalog 和默认语言
- 支持通过 `WithRequestLanguage(...)` 覆盖单次响应语言

### 5. 释放连接

```go
func (a *Agent) Close()
```

## Option 配置项

- `mysql.WithDefaultLanguage(lang string)`：设置 Agent 默认语言
- `mysql.WithLanguage(lang string)`：兼容别名（不推荐，新代码请使用 `WithDefaultLanguage`）
- `mysql.WithTranslationFiles(files ...string)`：在内置 `common+mysql` 文案之后追加加载翻译文件（Agent 级隔离，可覆盖内置文案）
- `mysql.WithLocaleCatalog(cat *sqlgunyu.Catalog)`：注入外部构建的 catalog（完全接管 Agent 的文案来源）
- `mysql.WithSchema(schema string)`：显式指定 schema（DSN 无 DBName 时建议设置）
- `mysql.WithCharset(charset string)`：覆盖字符集
- `mysql.WithCollation(collation string)`：覆盖排序规则
- `mysql.WithOptimizeConfig(cfg *optimizer.OptimizeConfig)`：覆盖默认优化参数
- `mysql.WithTableInfoCacheConfig(cfg *db.TableInfoCacheConfig)`：配置进程级分层表统计缓存（Base/Sample 两层）
- `mysql.WithRequestLanguage(lang string)`：覆盖单次 `ExplainSQL` / `Audit` 的响应语言

## 自定义规则与阈值

```go
cfg := optimizer.DefaultOptimizeConfig()
cfg.MaxSQLLength = 4096
cfg.MaxWhereInItems = 50
cfg.DisabledRules = map[string]bool{
	"sql_style.select_star": true, // 示例：关闭某条规则
}

agent, err := mysql.NewAgent(ctx, dsn, mysql.WithOptimizeConfig(cfg))
```

说明：
- 规则总表见 [docs/sql_rules.md](docs/sql_rules.md)
- `DisabledRules` 支持按规则名禁用

## 多语言说明

`mysql.NewAgent(...)` 默认会创建 **Agent 级隔离 catalog**，并自动加载：
- `locales/common/*.toml`
- `locales/mysql/*.toml`

因此未显式传入 `WithLocaleCatalog(...)` 时，也支持中英文切换：

```go
agent, err := mysql.NewAgent(ctx, dsn, mysql.WithDefaultLanguage("en"))

resultZH, err := agent.Audit(ctx, sql, mysql.WithRequestLanguage("zh"))
resultEN, err := agent.Audit(ctx, sql, mysql.WithRequestLanguage("en"))
```

若你希望多个 Agent 共享同一个 catalog（例如限制加载语言、统一注入自定义文件），再显式构建并注入：

```go
catalog, err := sqlgunyu.NewCatalog(
	sqlgunyu.WithDialects(sqlgunyu.DialectMySQL),
	sqlgunyu.WithLanguages("en", "zh"),
)

agent, err := mysql.NewAgent(ctx, dsn,
	mysql.WithLocaleCatalog(catalog),
	mysql.WithDefaultLanguage("en"),
)
```

说明：
- `sqlgunyu.NewCatalog(...)` 会按 `common -> 方言 -> 自定义覆盖` 的顺序加载
- 可以让多个 `Agent` 共享同一个 catalog
- 多语言场景不需要为每种语言创建一个 `Agent`
- 真正输出哪种语言，在单次请求里通过 `WithRequestLanguage(...)` 决定
- 如果请求未指定语言，则回退到 `WithDefaultLanguage(...)`，最后回退英文
- 若语言未命中翻译，会回退到内置英文文案

兼容用法仍然保留：

```go
import "git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"

_ = locale.LoadTranslateFile("locales/common/zh.toml")
_ = locale.LoadTranslateFile("locales/mysql/zh.toml")
```

但这属于全局共享加载方式，不推荐在多 Agent / 多租户场景继续使用

## 常见问题

### 1. 必须连数据库吗？

- `ExplainSQL` / `Audit` 都需要数据库连接（会执行 EXPLAIN）
- 若只做纯 AST 静态分析，优先使用 `agent.AnalyzeAST(...)`
- `optimizer.NewOptimizer().AnalyzeAST(...)` 属于底层高级接口；若需要多语言 catalog，可传 `optimizer.WithAnalyzeCatalog(...)`

### 2. DSN 没带库名会怎样？

- 建议在 DSN 中指定 DBName，或通过 `WithSchema` 指定
- 否则未带 schema 的 SQL 可能无法正确获取表元信息

### 3. 为什么没有建议 SQL？

- 部分问题仅做风险提示，不一定生成可执行动作
- 可从 `issue.message/detail` 先定位问题，再结合业务落地优化
