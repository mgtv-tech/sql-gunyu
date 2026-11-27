# SQL GunYu MySQL 演示环境 (Docker Demo)


在仓库根目录构建镜像：

```bash
docker build -f examples/docker_mysql/Dockerfile -t sql-gunyu-demo:local .
```

修改源码后，请重新构建镜像并重建容器。重启已存在的容器会保留原有镜像，不会重新编译当前工作区，也不会自动使用同名新标签镜像。

镜像构建完成后，运行以下命令启动容器：

```bash
docker run --rm -p 127.0.0.1:8080:8080 sql-gunyu-demo:local
```

等待容器启动就绪提示后，在浏览器中打开 [localhost:8080](http://localhost:8080)。
点击 **Analyze SQL**（分析 SQL）即可查看预填的“近期已支付订单查询”的分析结果。
该查询从 `orders` 表中查询全部列。初始状态下，该表仅有主键（`id`，支持 B-Tree 采样），无任何二级索引。
推荐的复合索引覆盖了租户和状态过滤谓词，其余输出列通过回表获取。在 **Findings**（诊断结论）区域，可以看到静态规则对 WHERE 条件中 `created_at` 字段使用 `DATE()` 函数包裹进行了拦截预警。

首次打开页面默认为英文，可通过右上角语言切换器在英文与简体中文之间切换，刷新页面后仍会保持已选语言。
分析报告展示了分阶段执行状态、MySQL 原生 EXPLAIN、关联建议的问题诊断以及优化前后的模型代价对比。展开优化建议可查看模拟的访问路径与验证细节。您可以复制推荐的 SQL，或将分析记录下载为 JSON 文件。

点击 SQL 编辑器旁边的 **`+`** 和 **`−`** 按钮，可以遍历 18 个内置示例查询（按由简入繁排序：从主键查找，到 4 表 JOIN、相关子查询 `EXISTS`/`NOT EXISTS`、可为空的 `NOT IN`、CTE、窗口函数及 `UNION`）；也可以通过 **Example queries**（示例查询）下拉菜单直接跳转到指定查询。
展开 **Demo schema**（演示库结构）中的任意表，可查看表结构定义、索引和样例数据。

该一体化 Docker 镜像启动了一个内置 4 张电商业务表的 MySQL 8.4.10 实例：
5,000 条 `customers`、2,000 条 `products`（带 `idx_category` 索引）、120,000 条 `orders`（仅主键）以及 180,000 条 `order_items`（仅主键，带可为空的 `coupon_code`，其中约 10% 的订单无明细项）。
租户 1001 拥有 60,000 条订单。每次启动时，数据和统计信息均在全新的临时目录中初始化。Web 请求通过专用 Unix Socket 使用只读账户执行。Demo 每次接受单条 SELECT 语句并输出审查建议。执行计划源于 MySQL 原生 EXPLAIN，候选收益均为 sql-gunyu 模型估算值。

按 Ctrl+C 可停止演示环境。若在同一台机器上使用浏览器访问，请保持主机端口绑定在 127.0.0.1。

若需验证构建好的镜像，可使用 Docker、curl 和 jq 运行可丢弃的冒烟测试脚本：

```bash
./examples/docker_mysql/smoke.sh sql-gunyu-demo:local
```

该脚本会校验预置页面与 4 张演示表、orders 的原生全表扫描、中英文静态诊断与复合索引推荐、客户主键查找，以及跨 `orders`、`order_items` 和 `products` 的 3 表 JOIN。测试使用空闲环回端口并设置 512 MiB 内存上限，输出测得的启动耗时与内存开销，并在完成后自动清理临时容器。
