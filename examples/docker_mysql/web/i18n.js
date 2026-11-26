const chinese = {
  'SQL GunYu · MySQL Analysis': 'SQL GunYu · MySQL 分析',
  'SQL Analysis': 'SQL 分析',
  'MySQL demo': 'MySQL 演示',
  'Language': '界面语言',
  'Query workspace': '查询工作区',
  'SQL query': 'SQL 查询',
  'SQL complexity': 'SQL 复杂度',
  'More complex SQL': '切换更复杂的 SQL',
  'Simpler SQL': '切换更简单的 SQL',
  'Level {level}': '难度 L{level}',
  'Custom': '自定义',
  'Custom SQL': '自定义 SQL',
  'Edited from L{level} · Click + or − to load another preset': '基于 L{level} 修改 · 点击 + 或 − 可切换到相邻示例',
  'Analyze SQL': '分析 SQL',
  'Read-only analysis': '只读分析',
  'Example queries': '示例查询',
  'Demo schema': '示例库结构',
  'Four e-commerce tables: orders and order_items start with primary keys only (enabling sampling, with no secondary indexes; order_items has nullable coupon_code and ~10% orders have no items), products has idx_category, and Tenant 1001 owns half of all orders (~10% paid).': '共 4 张电商表：orders 和 order_items 初始仅带主键（支持采样，无二级索引；order_items 的 coupon_code 可空，约 10% 订单无明细），products 带 idx_category 索引；租户 1001 占订单总数一半，约 10% 已支付。',
  'Sample rows': '样例数据',
  '{table} sample rows': '{table} 的样例数据',
  '{count} rows': '{count} 行',
  'SQL analysis report': 'SQL 分析报告',
  'Download JSON': '下载 JSON',
  'Report sections': '报告章节',
  'Run an analysis': '开始分析',
  'Analyze the prefilled query to inspect its MySQL execution plan, findings, and index recommendations.': '分析预填查询，查看 MySQL 执行计划、诊断结果和索引建议。',
  'Modeled query cost': '查询模型成本',
  'Native planner cost': '原生优化器成本',
  'Estimated rows examined': '估算扫描行数',
  'SQL parsing': 'SQL 解析',
  'Static rules': '静态规则',
  'Table metadata': '表元数据',
  'MySQL EXPLAIN': 'MySQL 执行计划',
  'Plan-based rules': '执行计划规则',
  'Cost evaluation': '成本评估',
  'Not recorded': '未记录',
  'Copy SQL': '复制 SQL',
  'Copied': '已复制',
  'SQL selected': '已选中 SQL',
  'Expression': '表达式',
  'Analysis failed': '分析失败',
  'Partial analysis': '部分分析完成',
  'Plan and rules complete': '执行计划与规则分析已完成',
  'Execution complete': '执行完成',
  'Overview': '报告概览',
  'Coverage: {status}': '覆盖范围：{status}',
  'Findings': '诊断结果',
  'Recommendations': '优化建议',
  'Native plan rows': '原生计划行数',
  'Incomplete stages: {stages}.': '未完成的阶段：{stages}。',
  'Analyzed SQL and table context': '已分析的 SQL 与表信息',
  'SQL submitted for analysis': '提交分析的 SQL',
  '{count} estimated table rows': '估算表行数 {count}',
  'No findings were reported.': '没有诊断结果。',
  'Line {line}': '第 {line} 行',
  'View recommendation: {title}': '查看建议：{title}',
  'Assessment notes': '评估说明',
  'MySQL execution plan': 'MySQL 执行计划',
  'MySQL returned no table access rows for this query.': 'MySQL 没有返回该查询的表访问记录。',
  'Native EXPLAIN is unavailable for this analysis.': '本次分析无法获得原生执行计划。',
  'Access type': '访问类型',
  'Rows examined': '扫描行数',
  'Extra': '额外信息',
  'Select type': '查询类型',
  'Native EXPLAIN': '原生 EXPLAIN',
  'MySQL query cost: {cost}': 'MySQL 查询成本：{cost}',
  'Native EXPLAIN rows': '原生执行计划记录',
  'Table': '表',
  'Access': '访问方式',
  'Index': '索引',
  'Est. rows / scan': '每次扫描的估算行数',
  'Filtered': '过滤后比例',
  '{table} · EXPLAIN details': '{table} · 执行计划详情',
  'Row {number}': '第 {number} 行',
  'Possible keys: {keys} · Key length: {length} · Reference: {ref}': '可能使用的索引：{keys} · 索引长度：{length} · 引用：{ref}',
  'Root operator: {operator}': '根算子：{operator}',
  'Estimated result rows: {count}': '估算结果行数：{count}',
  '{title} access paths': '{title}的访问路径',
  'Relation': '关系',
  'Est. scanned': '估算扫描行数',
  'No modeled access paths were recorded.': '未记录模型访问路径。',
  'No change': '无变化',
  '{percent}% lower': '下降 {percent}%',
  '{percent}% higher': '上升 {percent}%',
  'Estimated benefit': '估算收益',
  'The comparison could not be linked to this recommendation.': '无法将此次对比关联到该建议。',
  'Baseline and candidate estimates': '基线与候选方案估算',
  'Metric': '指标',
  'Baseline': '基线',
  'Candidate': '候选方案',
  'Change': '变化',
  'Compare modeled access paths': '对比模型访问路径',
  'Baseline model plan': '基线模型计划',
  'Candidate model plan': '候选模型计划',
  'Model estimates. Validate the actual MySQL plan and duration on a representative workload.': '以上为模型估算。请用有代表性的负载验证 MySQL 实际选择的计划和查询耗时。',
  'No recommendation was reported for this query.': '该查询没有优化建议。',
  'Recommendation': '建议',
  'Recommended': '推荐',
  'Advisory only': '仅供审阅',
  'Index design': '索引设计',
  'CREATE INDEX SQL was not generated because this proposal is advisory-only or subject to evidence publication restrictions.': '因该方案为仅供审阅状态或受限于证据发布规则，未自动生成 CREATE INDEX 语句。',
  'Benefit limitations': '收益评估限制',
  'Proposal limitations': '方案限制说明',
  'Inspect model plans (review only)': '查看模型访问路径（仅供审阅）',
  'Unvalidated internal model plans retained for review only; quantified benefit is not published.': '以下为仅供审阅的内部模型访问路径，未发布量化收益结论。',
  'Related finding: {title}': '相关诊断：{title}',
  'Suggested SQL': '建议 SQL',
  'SQL for review': '待评审 SQL',
  'Rationale, trade-offs, and validation': '依据、取舍与验证',
  'Analysis basis': '分析依据',
  'Trade-offs': '取舍',
  'Semantic safety': '语义安全性',
  'Model comparison': '模型比较',
  'Physical index': '物理索引',
  'Runtime': '运行时表现',
  'Validation status': '验证状态',
  'Check': '检查项',
  'Status': '状态',
  'Evidence': '证据',
  'Verification steps': '验证步骤',
  'Analysis record': '分析记录',
  'Recording: {status}': '记录状态：{status}',
  'Stage results': '各阶段结果',
  'Stage': '阶段',
  'Reason': '原因',
  'Candidate decisions ({count})': '候选方案决策（{count}）',
  'Candidate decisions': '候选方案决策',
  'Candidate design': '候选设计',
  'Decision': '决策',
  'Report limitations': '报告限制',
  'Analyzing SQL…': '正在分析 SQL…',
  'Analysis failed.': '分析失败。',
  'Failed to fetch': '无法连接到分析服务。',
  'Choose English or Chinese.': '请选择英文或中文。',
  'Send the query as JSON.': '请以 JSON 格式提交查询。',
  'The SQL is too long (limit: 8 KiB).': 'SQL 超出 8 KiB 的长度上限。',
  'Expected a JSON object with a SQL string.': '请求应为包含 SQL 字符串的 JSON 对象。',
  'Expected one JSON object.': '请求应包含一个 JSON 对象。',
  'An analysis is in progress. Try again in a moment.': '分析正在进行，请稍后重试。',
  'Analysis timed out. Try a simpler query.': '分析超时，请尝试简化查询。',
  'Analysis could not complete. Check the SQL and demo schema.': '分析未完成，请检查 SQL 和示例库结构。',
  'No analysis report is available.': '暂无分析报告。',
  'Executable SQL comments are disabled in the demo.': '演示环境禁用了可执行 SQL 注释。',
  'Enter one valid MySQL SELECT statement.': '请输入一条有效的 MySQL SELECT 语句。',
  'The demo accepts one SELECT statement.': '演示环境只接受一条 SELECT 语句。',
  'Use SELECT without INTO, locking clauses, or optimizer hints.': '请使用不含 INTO、锁定子句或优化器提示的 SELECT。',
  'Only the demo schema is available.': '只能分析示例库中的表。',
  'SQL variables are disabled in the demo.': '演示环境禁用了 SQL 变量。',
  'This SQL function is disabled in the demo.': '演示环境禁用了此 SQL 函数。',
};

const chineseLabels = {
  COMPLETE: '完整', COMPLETED: '完成', PARTIAL: '部分完成', FAILED: '失败',
  SKIPPED: '已跳过', NOT_APPLICABLE: '不适用', UNAVAILABLE: '不可用',
  CONNECTED: '连接分析', STATIC: '静态分析', DYNAMIC: '动态分析',
  CRITICAL: '严重', ERROR: '错误', WARNING: '警告', WARN: '警告', INFO: '提示',
  AST: 'SQL 语法树', STATIC_RULES: '静态规则', EXPLAIN: '执行计划', COMBINED: '综合证据',
  INDEX: '索引', REWRITE: '改写', OPERATIONAL: '操作建议', COMPOSITE: '组合',
  INTERNAL_MODEL: '内部模型', NATIVE_PLANNER: '原生优化器', WHOLE_QUERY: '整条查询',
  LOCAL_OCCURRENCE: '局部访问', PASSED: '通过', NOT_VALIDATED: '未验证',
  NOT_ASSESSED: '未评估', NOT_EVALUABLE: '无法评估',
  RECOMMENDED: '已推荐', RECOMMEND: '推荐', ADVISE: '仅供审阅', ADVISORY_ONLY: '仅供审阅',
  REJECTED: '未采纳', SUPERSEDED: '已被替代', QUANTIFIED: '已量化', QUALITATIVE: '定性',
  MERGED: '已合并', EVALUATED: '已评估', GENERATED: '已生成',
};

let language = 'en';
const formats = {
  en: new Intl.NumberFormat('en', {maximumFractionDigits: 2}),
  zh: new Intl.NumberFormat('zh-CN', {maximumFractionDigits: 2}),
};

function t(message, values = {}) {
  const text = (language === 'zh' && Object.hasOwn(chinese, message)) ? chinese[message] : message;
  return text.replace(/\{(\w+)\}/g, (key, name) => values[name] ?? key);
}

function localizedLabel(value) {
  if (!value) return t('Not recorded');
  if (language === 'zh' && Object.hasOwn(chineseLabels, value)) return chineseLabels[value];
  return value.replaceAll('_', ' ').toLowerCase().replace(/^./, first => first.toUpperCase());
}

function localizePage() {
  document.documentElement.lang = language === 'zh' ? 'zh-CN' : 'en';
  document.title = t('SQL GunYu · MySQL Analysis');
  for (const element of document.querySelectorAll('[data-i18n]')) {
    element.dataset.i18n ||= element.textContent;
    element.textContent = t(element.dataset.i18n);
  }
  for (const element of document.querySelectorAll('[data-i18n-label]')) {
    element.dataset.i18nLabel ||= element.getAttribute('aria-label');
    element.setAttribute('aria-label', t(element.dataset.i18nLabel));
  }
  for (const element of document.querySelectorAll('[data-i18n-title]')) {
    element.dataset.i18nTitle ||= element.getAttribute('title');
    element.setAttribute('title', t(element.dataset.i18nTitle));
  }
  for (const element of document.querySelectorAll('[data-row-count]')) {
    const count = formats[language].format(Number(element.dataset.rowCount));
    element.textContent = t('{count} rows', {count});
  }
  for (const element of document.querySelectorAll('[data-sample-table]')) {
    element.setAttribute('aria-label', t('{table} sample rows', {table: element.dataset.sampleTable}));
  }
}
