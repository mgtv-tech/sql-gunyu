const form = document.querySelector('#query-form');
const editor = document.querySelector('#sql');
const analyze = document.querySelector('#analyze');
const status = document.querySelector('#status');
const report = document.querySelector('#report');
const nav = document.querySelector('#report-nav');
const download = document.querySelector('#download');
const emptyReport = document.querySelector('#empty-report');
const languageSelect = document.querySelector('#language');
const presetSelect = document.querySelector('#preset-select');
const moreComplexButton = document.querySelector('#sql-more-complex');
const simplerButton = document.querySelector('#sql-simpler');
const complexityLevel = document.querySelector('#complexity-level');
const presetBadge = document.querySelector('#preset-badge');
const presetTitle = document.querySelector('#preset-title');
const presetNote = document.querySelector('#preset-note');

const metricLabels = {
  MODEL_COST: 'Modeled query cost',
  NATIVE_PLANNER_COST: 'Native planner cost',
  ESTIMATED_ROWS_EXAMINED: 'Estimated rows examined',
};
const stageLabels = {
  PARSE: 'SQL parsing',
  STATIC_RULES: 'Static rules',
  METADATA: 'Table metadata',
  NATIVE_EXPLAIN: 'MySQL EXPLAIN',
  DYNAMIC_RULES: 'Plan-based rules',
  COST: 'Cost evaluation',
};

function element(tag, text, className) {
  const node = document.createElement(tag);
  if (text != null) node.textContent = text;
  if (className) node.className = className;
  return node;
}

const number = value => Number.isFinite(value) ? formats[language].format(value) : '—';
const label = localizedLabel;
const names = items => items?.length ? items.join(', ') : '—';
const tag = (text, color = '') => element('span', text, ('tag ' + color).trim());
const stageName = id => stageLabels[id] ? t(stageLabels[id]) : label(id);

function target(node, id) {
  node.id = id;
  node.tabIndex = -1;
  node.classList.add('anchor-target');
}

function link(text, id, className = 'jump-link') {
  const node = element('a', text, className);
  node.href = '#' + id;
  node.addEventListener('click', event => {
    const destination = document.getElementById(id);
    if (!destination) return;
    event.preventDefault();
    destination.focus({preventScroll: true});
    destination.scrollIntoView({block: 'start'});
  });
  return node;
}

function section(id, title, count) {
  const card = element('section', null, 'report-card');
  card.dataset.section = id;
  target(card, 'report-' + id);
  const heading = element('div', null, 'section-heading');
  const headingText = element('h2', t(title));
  headingText.id = card.id + '-heading';
  card.setAttribute('aria-labelledby', headingText.id);
  heading.append(headingText);
  if (Number.isFinite(count)) heading.append(tag(number(count)));
  const body = element('div', null, 'section-body');
  card.append(heading, body);
  report.append(card);
  nav.append(link(t(title), card.id, ''));
  return body;
}

function disclosure(title) {
  const details = element('details', null, 'disclosure');
  const body = element('div', null, 'disclosure-body');
  details.append(element('summary', t(title)), body);
  return {details, body};
}

function table(title, headings, rows, className) {
  const scroller = element('div', null, 'table-scroll');
  scroller.tabIndex = 0;
  scroller.setAttribute('role', 'region');
  scroller.setAttribute('aria-label', t(title));
  const view = element('table', null, className);
  const heading = view.createTHead().insertRow();
  for (const title of headings) {
    const th = element('th', t(title));
    th.scope = 'col';
    heading.append(th);
  }
  const body = view.createTBody();
  for (const values of rows) {
    const row = body.insertRow();
    for (const value of values) {
      const cell = row.insertCell();
      if (value instanceof Node) cell.append(value);
      else cell.textContent = value === '' || value == null ? '—' : value;
    }
  }
  scroller.append(view);
  return scroller;
}

function list(items) {
  const node = element('ul', null, 'compact-list');
  for (const text of items.filter(Boolean)) node.append(element('li', text));
  return node;
}

function codeBlock(title, sql) {
  const block = element('div', null, 'code-block');
  const heading = element('div', null, 'card-heading');
  const copy = element('button', t('Copy SQL'), 'secondary');
  copy.type = 'button';
  const text = element('pre', sql);
  copy.addEventListener('click', async () => {
    try {
      await navigator.clipboard.writeText(sql);
      copy.textContent = t('Copied');
    } catch {
      const range = document.createRange();
      range.selectNodeContents(text);
      const selection = window.getSelection();
      selection.removeAllRanges();
      selection.addRange(range);
      copy.textContent = t('SQL selected');
    }
  });
  heading.append(element('p', t(title)), copy);
  block.append(heading, text);
  return block;
}

function tableLabel(relations, target) {
  const identity = relations.get(target?.table_id);
  return [identity?.schema, identity?.name].filter(Boolean).join('.') || target?.alias || '';
}

function indexKeys(index) {
  return names(index?.keys?.map(key => {
    const column = key.column ?? t('Expression');
    const prefix = key.prefix_length == null ? '' : '(' + key.prefix_length + ')';
    return column + prefix + (key.direction === 'DESC' ? ' DESC' : '');
  }));
}

function executionState(result) {
  const state = result.execution?.status ?? result.summary?.status;
  const stopped = (result.execution?.stages ?? []).filter(stage =>
    ['PARTIAL', 'FAILED', 'SKIPPED'].includes(stage.status) && stage.reason_code !== 'NOT_REQUESTED'
  );
  const evaluations = result.assessment?.evaluations ?? [];
  const noCandidate = stopped.length === 1 && stopped[0].id === 'COST' &&
    stopped[0].reason_code === 'COST_NOT_EVALUABLE' && evaluations.length > 0 &&
    evaluations.every(item => item.decision?.reason_code === 'NOT_EVALUABLE_NO_CANDIDATE');
  if (state === 'FAILED') return {name: t('Analysis failed'), color: 'red', stopped};
  if (state === 'PARTIAL' && !noCandidate) return {name: t('Partial analysis'), color: 'amber', stopped};
  if (noCandidate) return {name: t('Plan and rules complete'), color: 'blue', stopped: []};
  if (state === 'COMPLETED' || state === 'COMPLETE') return {name: t('Execution complete'), color: 'green', stopped: []};
  return {name: label(state), color: '', stopped};
}

function renderOverview(result, state, query, issueCount, recommendationCount) {
  const body = section('overview', 'Overview');
  body.classList.add('report-overview');
  const context = result.context ?? {};
  const engine = context.engine === 'MYSQL' ? 'MySQL' : context.engine;
  const metadata = element('div', null, 'overview-context');
  metadata.append(tag(state.name, state.color));
  if (engine) metadata.append(tag([engine, context.engine_version].filter(Boolean).join(' '), 'blue'));
  if (context.database) metadata.append(tag(context.database));
  if (context.mode) metadata.append(tag(label(context.mode)));
  const coverage = result.assessment?.coverage?.status;
  if (coverage) metadata.append(tag(t('Coverage: {status}', {status: label(coverage)}), coverage === 'PARTIAL' ? 'amber' : ''));
  body.append(metadata);
  const tiles = [
    ['Findings', result.summary?.issue_count ?? issueCount, 'findings'],
    ['Recommendations', result.summary?.recommendation_count ?? recommendationCount, 'recommendations'],
    ['Native plan rows', result.explain?.rows?.length ?? (result.explain ? 0 : null), 'plan'],
  ];
  for (const [title, value, id] of tiles) {
    const tile = link('', 'report-' + id, 'metric-tile');
    tile.append(element('strong', number(value)), element('span', t(title)));
    body.append(tile);
  }
  if (state.stopped.length) {
    body.append(element('p', t('Incomplete stages: {stages}.', {stages: state.stopped.map(stage => stageName(stage.id)).join(language === 'zh' ? '、' : ', ')}), 'overview-note result-note warning'));
  }
  if (result.summary?.conclusion?.text) {
    body.append(element('p', result.summary.conclusion.text, 'overview-note'));
  }
  const source = disclosure('Analyzed SQL and table context');
  source.details.classList.add('overview-source');
  source.body.append(codeBlock('SQL submitted for analysis', context.sql || query));
  for (const table of result.tables ?? []) {
    const identity = [table.identity?.schema, table.identity?.name].filter(Boolean).join('.');
    const description = [identity];
    const rows = table.statistics?.estimated_rows?.value;
    if (Number.isFinite(rows)) description.push(t('{count} estimated table rows', {count: number(rows)}));
    source.body.append(element('p', description.filter(Boolean).join(' · ')));
    const indexes = table.structure?.indexes ?? [];
    if (indexes.length) {
      source.body.append(list(indexes.map(index => index.name + ' (' + indexKeys(index) + ')')));
    }
  }
  body.append(source.details);
}

function renderFindings(issues, recommendations, relations) {
  const body = section('findings', 'Findings', issues.length);
  if (!issues.length) body.append(element('p', t('No findings were reported.')));
  const severity = {CRITICAL: 'red', ERROR: 'red', WARNING: 'amber', WARN: 'amber', INFO: 'blue'};
  issues.forEach((issue, index) => {
    const card = element('article', null, 'report-item');
    target(card, 'finding-' + index);
    const heading = element('div', null, 'card-heading');
    heading.append(tag(label(issue.severity), severity[issue.severity]), element('h3', issue.title?.text || issue.code));
    card.append(heading);
    const locations = element('div', null, 'tag-list');
    if (issue.source) locations.append(tag(issue.source === 'AST' ? t('Static rules') : label(issue.source)));
    if (issue.location?.line != null) locations.append(tag(t('Line {line}', {line: number(issue.location.line)})));
    const tables = new Set((issue.targets ?? []).map(target => tableLabel(relations, target)).filter(Boolean));
    for (const name of tables) locations.append(tag(name));
    if (locations.children.length) card.append(locations);
    const description = issue.description?.text || issue.message;
    if (description && description !== issue.title?.text) card.append(element('p', description));
    const related = element('div', null, 'jump-list');
    recommendations.forEach((rec, position) => {
      if (rec.issue_ids?.includes(issue.id)) {
        related.append(link(t('View recommendation: {title}', {title: rec.title?.text || label(rec.kind)}), 'recommendation-' + position));
      }
    });
    if (related.children.length) card.append(related);
    if (issue.advice?.message?.text) {
      const advice = disclosure('Assessment notes');
      advice.body.append(element('p', issue.advice.message.text));
      card.append(advice.details);
    }
    body.append(card);
  });
}

function renderNativePlan(result) {
  const rows = result.explain?.rows ?? [];
  const body = section('plan', 'MySQL execution plan', rows.length);
  if (!rows.length) {
    const message = result.explain ? t('MySQL returned no table access rows for this query.') : t('Native EXPLAIN is unavailable for this analysis.');
    body.append(element('p', message));
    return;
  }

  const native = result.assessment?.native_plan?.summary ?? result.explain.native_explain;
  const stats = element('div', null, 'tag-list');
  stats.append(tag(t('Native EXPLAIN'), 'blue'));
  if (Number.isFinite(native?.total_cost)) stats.append(tag(t('MySQL query cost: {cost}', {cost: number(native.total_cost)})));
  body.append(stats);
  body.append(table('Native EXPLAIN rows', ['Table', 'Access', 'Index', 'Est. rows / scan', 'Filtered', 'Extra'],
    rows.map(row => [
      element('code', row.relation_label), element('code', row.native_method),
      element('code', row.index_used || '—'), number(row.rows_examined),
      Number.isFinite(row.filtered) ? number(row.filtered) + '%' : '—', row.extra,
    ]), 'plan-table'));

  const fieldNames = {native_method: 'Access type', rows_examined: 'Rows examined', extra: 'Extra', select_type: 'Select type'};
  rows.forEach((row, index) => {
    const details = disclosure(t('{table} · EXPLAIN details', {table: row.relation_label || t('Row {number}', {number: index + 1})}));
    const keySummary = t('Possible keys: {keys} · Key length: {length} · Reference: {ref}', {
      keys: names(row.possible_keys), length: row.key_length || '—', ref: names(row.ref),
    });
    details.body.append(element('p', keySummary));
    for (const [field, evidence] of Object.entries(row.field_analysis ?? {})) {
      if (!evidence.tool_tip) continue;
      const note = element('p');
      note.append(element('strong', (fieldNames[field] ? t(fieldNames[field]) : label(field)) + ' · '), evidence.tool_tip);
      details.body.append(note);
    }
    body.append(details.details);
  });
}

function sidePlan(title, plan, relations) {
  const side = element('div', null, 'plan-side');
  side.append(element('h4', t(title)));
  if (plan.summary?.root_operator) side.append(element('p', t('Root operator: {operator}', {operator: plan.summary.root_operator})));
  if (Number.isFinite(plan.summary?.output_rows)) side.append(element('p', t('Estimated result rows: {count}', {count: number(plan.summary.output_rows)})));
  if (plan.accesses?.length) {
    side.append(table(t('{title} access paths', {title: t(title)}), ['Relation', 'Access', 'Index', 'Est. scanned'],
      plan.accesses.map(access => [
        element('code', tableLabel(relations, access.target) || '—'), element('code', access.method),
        element('code', names(access.used_indexes)), number(access.rows_examined),
      ])));
  } else {
    side.append(element('p', t('No modeled access paths were recorded.')));
  }
  return side;
}

function sameActions(left, right) {
  if (!left?.length || left.length !== right?.length) return false;
  const ordered = [...right].sort();
  return [...left].sort().every((id, index) => id === ordered[index]);
}

function delta(metric) {
  const value = metric.reduction_percent;
  if (metric.status !== 'COMPARABLE' || !Number.isFinite(value)) return '—';
  if (value === 0) return t('No change');
  const magnitude = Math.abs(value);
  const percent = magnitude < 0.005 ? '<0.01' : value >= 99.995 && value < 100 ? '>99.99' : number(magnitude);
  return element('strong', t(value > 0 ? '{percent}% lower' : '{percent}% higher', {percent}),
    value > 0 ? 'delta down' : 'delta up');
}

function decisionTag(decision) {
  if (!decision?.outcome) return null;
  if (decision.outcome === 'RECOMMEND') return tag(t('Recommended'), 'green');
  if (decision.outcome === 'ADVISE') return tag(t('Advisory only'), 'amber');
  return tag(label(decision.outcome));
}

function uniqueNoticeTexts(notices, seen) {
  const texts = [];
  for (const item of notices ?? []) {
    const text = item?.message?.text?.trim();
    if (!text || seen.has(text)) continue;
    seen.add(text);
    texts.push(text);
  }
  return texts;
}

function reviewOnlyEvaluation(rec, evaluations) {
  const actionIds = (rec.actions ?? []).map(action => action.id).filter(Boolean);
  for (const id of rec.provenance?.evaluation_ids ?? []) {
    const evaluation = evaluations.get(id);
    if (!evaluation?.baseline?.plan || !evaluation?.candidate?.plan) continue;
    if (actionIds.length && evaluation.scenario?.action_ids?.length &&
      !sameActions(actionIds, evaluation.scenario.action_ids)) {
      continue;
    }
    return evaluation;
  }
  return null;
}

function renderBenefit(rec, evaluations, relations, seenMessages) {
  if (!rec.benefit) return null;
  const assessments = rec.benefit.assessments ?? [];
  const advisory = rec.decision?.outcome === 'ADVISE' && !assessments.length;
  const box = element('div', null, advisory ? 'comparison advisory' : 'comparison');
  box.append(element('h4', t('Estimated benefit')));
  const summaryText = rec.benefit.summary?.text?.trim();
  if (summaryText && !seenMessages.has(summaryText)) {
    seenMessages.add(summaryText);
    box.append(element('p', summaryText));
  }
  for (const assessment of assessments) {
    const evaluation = evaluations.get(assessment.evaluation_id);
    const related = rec.provenance?.evaluation_ids?.includes(assessment.evaluation_id);
    if (!related || assessment.attribution !== 'EXACT_ACTION_SET' ||
      !sameActions(assessment.action_ids, evaluation?.scenario?.action_ids) ||
      !assessment.action_ids.every(id => rec.actions?.some(action => action.id === id))) {
      box.append(element('p', t('The comparison could not be linked to this recommendation.')));
      continue;
    }
    const scope = [label(assessment.basis), label(assessment.scope?.kind)].join(' · ');
    box.append(element('p', scope));
    const metrics = assessment.metrics ?? [];
    if (metrics.length) {
      box.append(table('Baseline and candidate estimates', ['Metric', 'Baseline', 'Candidate', 'Change'],
        metrics.map(metric => [
          metricLabels[metric.metric] ? t(metricLabels[metric.metric]) : label(metric.metric), number(metric.baseline), number(metric.candidate), delta(metric),
        ])));
    }
    if (evaluation.baseline?.plan && evaluation.candidate?.plan) {
      const detail = disclosure('Compare modeled access paths');
      const sides = element('div', null, 'plan-sides');
      sides.append(sidePlan('Baseline model plan', evaluation.baseline.plan, relations),
        sidePlan('Candidate model plan', evaluation.candidate.plan, relations));
      detail.body.append(sides);
      box.append(detail.details);
    }
  }
  if (!assessments.length) {
    const reviewEval = reviewOnlyEvaluation(rec, evaluations);
    if (reviewEval) {
      const detail = disclosure('Inspect model plans (review only)');
      detail.body.append(element('p', t('Unvalidated internal model plans retained for review only; quantified benefit is not published.')));
      const sides = element('div', null, 'plan-sides');
      sides.append(sidePlan('Baseline model plan', reviewEval.baseline.plan, relations),
        sidePlan('Candidate model plan', reviewEval.candidate.plan, relations));
      detail.body.append(sides);
      box.append(detail.details);
    }
  }
  const benefitLimitations = uniqueNoticeTexts(rec.benefit.limitations, seenMessages);
  if (benefitLimitations.length) {
    box.append(element('h4', t('Benefit limitations')), list(benefitLimitations));
  }
  if (assessments.some(item => item.basis === 'INTERNAL_MODEL')) {
    box.append(element('p', t('Model estimates. Validate the actual MySQL plan and duration on a representative workload.')));
  }
  return box.children.length > 1 ? box : null;
}

function renderRecommendations(recommendations, issues, evaluations, relations) {
  const body = section('recommendations', 'Recommendations', recommendations.length);
  if (!recommendations.length) body.append(element('p', t('No recommendation was reported for this query.')));
  recommendations.forEach((rec, index) => {
    const card = element('article', null, 'report-item');
    target(card, 'recommendation-' + index);
    const heading = element('div', null, 'card-heading');
    heading.append(tag(label(rec.kind), 'blue'));
    const outcome = decisionTag(rec.decision);
    if (outcome) heading.append(outcome);
    heading.append(element('h3', rec.title?.text || t('Recommendation')));
    card.append(heading);
    const related = element('div', null, 'jump-list');
    issues.forEach((issue, position) => {
      if (rec.issue_ids?.includes(issue.id)) related.append(link(t('Related finding: {title}', {title: issue.title?.text || issue.code}), 'finding-' + position));
    });
    if (related.children.length) card.append(related);

    const seenMessages = new Set();
    const decisionText = rec.decision?.message?.text?.trim();
    if (rec.decision?.outcome === 'ADVISE' && decisionText) {
      seenMessages.add(decisionText);
      card.append(element('p', decisionText, 'result-note warning'));
    }
    const summaryText = rec.summary?.text?.trim();
    if (summaryText && !seenMessages.has(summaryText) && summaryText !== rec.benefit?.summary?.text?.trim()) {
      seenMessages.add(summaryText);
      card.append(element('p', summaryText));
    }

    let missingIndexSQL = false;
    for (const action of rec.actions ?? []) {
      const design = action.definition?.index;
      const relation = tableLabel(relations, action.target);
      if (design) {
        const line = element('div', null, 'action-design');
        const labelParts = [relation];
        if (design.name) labelParts.push(design.name);
        line.append(
          element('span', t('Index design'), 'quiet'),
          element('code', [labelParts.filter(Boolean).join(' · '), '(' + indexKeys(design) + ')'].filter(Boolean).join(' ')),
        );
        card.append(line);
      }
      const sql = action.execution?.sql || action.statement?.text;
      if (sql) {
        card.append(codeBlock(action.execution?.sql ? 'Suggested SQL' : 'SQL for review', sql));
      } else if (design) {
        missingIndexSQL = true;
      }
      if (action.definition?.operational?.text) card.append(element('p', action.definition.operational.text));
    }
    if (missingIndexSQL) {
      card.append(element('p', t('CREATE INDEX SQL was not generated because this proposal is advisory-only or subject to evidence publication restrictions.'), 'result-note'));
    }

    const benefit = renderBenefit(rec, evaluations, relations, seenMessages);
    if (benefit) card.append(benefit);

    const proposalLimitations = uniqueNoticeTexts(rec.limitations, seenMessages);
    if (proposalLimitations.length) {
      const note = element('div', null, 'result-note warning');
      note.append(element('h4', t('Proposal limitations')), list(proposalLimitations));
      card.append(note);
    }

    const details = disclosure('Rationale, trade-offs, and validation');
    const claims = [...(rec.rationale?.observations ?? []), ...(rec.rationale?.mechanisms ?? [])];
    if (claims.length) details.body.append(element('h4', t('Analysis basis')), list(claims.map(claim => claim.message?.text)));
    if (rec.tradeoffs?.items?.length) {
      details.body.append(element('h4', t('Trade-offs')), list(rec.tradeoffs.items.map(item => item.message?.text)));
    }
    if (rec.validation) {
      const checks = [
        [t('Semantic safety'), rec.validation.semantic_safety], [t('Model comparison'), rec.validation.model_comparison],
        [t('Physical index'), rec.validation.physical_index], [t('Runtime'), rec.validation.runtime],
      ].filter(([, item]) => item);
      details.body.append(table('Validation status', ['Check', 'Status', 'Evidence'],
        checks.map(([title, item]) => [title, label(item.status), item.message?.text])));
    }
    if (rec.verification?.length) {
      details.body.append(element('h4', t('Verification steps')), list(rec.verification.map(step => step.message?.text)));
    }
    if (details.body.children.length) card.append(details.details);
    body.append(card);
  });
}

function renderRecord(result) {
  const assessment = result.assessment ?? {};
  const body = section('record', 'Analysis record');
  const metadata = element('div', null, 'tag-list');
  if (assessment.coverage?.status) metadata.append(tag(t('Coverage: {status}', {status: label(assessment.coverage.status)})));
  if (result.context?.recording?.status) metadata.append(tag(t('Recording: {status}', {status: label(result.context.recording.status)})));
  if (result.schema_version) metadata.append(tag(result.schema_version));
  if (metadata.children.length) body.append(metadata);

  if (result.execution?.stages?.length) {
    const stages = disclosure('Stage results');
    stages.body.append(table('Stage results', ['Stage', 'Status', 'Reason'],
      result.execution.stages.map(stage => [stageName(stage.id), label(stage.status),
        stage.message?.text || (stage.reason_code ? label(stage.reason_code) : null)])));
    body.append(stages.details);
  }

  if (assessment.candidates?.length) {
    const candidates = disclosure(t('Candidate decisions ({count})', {count: number(assessment.candidates.length)}));
    candidates.body.append(table('Candidate decisions', ['Candidate design', 'Decision', 'Reason'],
      assessment.candidates.map(candidate => [
        candidate.actions?.map(action => action.index ? indexKeys(action.index) : label(action.kind)).join(' + ') || label(candidate.kind),
        label(candidate.disposition), candidate.final_decision?.message?.text,
      ])));
    body.append(candidates.details);
  }
  if (assessment.limitations?.length) {
    const limitations = disclosure('Report limitations');
    limitations.body.append(list(assessment.limitations.map(item => item.message?.text)));
    body.append(limitations.details);
  }
}

let latestResult;
let latestQuery;

function render(result, query) {
  const issues = (result.issues ?? []).filter(Boolean);
  const recommendations = result.recommendations ?? [];
  const relations = new Map((result.tables ?? []).map(table => [table.id, table.identity]));
  const evaluations = new Map((result.assessment?.evaluations ?? []).map(item => [item.id, item]));
  const state = executionState(result);
  status.classList.toggle('error', state.color === 'red');
  status.textContent = state.name;
  renderOverview(result, state, query, issues.length, recommendations.length);
  renderNativePlan(result);
  renderFindings(issues, recommendations, relations);
  renderRecommendations(recommendations, issues, evaluations, relations);
  renderRecord(result);
  latestResult = result;
  nav.hidden = false;
  download.hidden = false;
}

download.addEventListener('click', () => {
  if (!latestResult) return;
  const url = URL.createObjectURL(new Blob([JSON.stringify(latestResult, null, 2)], {type: 'application/json'}));
  const save = element('a');
  save.href = url;
  save.download = 'sql-gunyu-analysis.json';
  save.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
});

const presets = [...presetSelect.options].map(option => ({
  id: option.value,
  level: Number(option.dataset.level),
  titleEn: option.dataset.titleEn,
  titleZh: option.dataset.titleZh,
  noteEn: option.dataset.noteEn,
  noteZh: option.dataset.noteZh,
  sql: option.dataset.sql,
  option,
}));

let currentPresetIndex = Math.max(0, presets.findIndex(item => item.id === presetSelect.dataset.defaultPreset));
let isCustomSQL = false;

function presetText(preset) {
  return language === 'zh'
    ? {title: preset.titleZh, note: preset.noteZh}
    : {title: preset.titleEn, note: preset.noteEn};
}

function localizePresets() {
  for (const group of presetSelect.querySelectorAll('optgroup')) {
    group.label = language === 'zh' ? group.dataset.labelZh : group.dataset.labelEn;
  }
  for (const preset of presets) {
    const {title} = presetText(preset);
    preset.option.textContent = 'L' + preset.level + ' · ' + title;
  }
  syncPresetUI();
}

function syncPresetUI() {
  if (!presets.length) return;
  const preset = presets[currentPresetIndex];
  const {title, note} = presetText(preset);
  complexityLevel.textContent = preset.level + '/' + presets.length;
  simplerButton.disabled = currentPresetIndex <= 0;
  moreComplexButton.disabled = currentPresetIndex >= presets.length - 1;
  presetSelect.value = preset.id;
  if (isCustomSQL) {
    presetBadge.className = 'tag amber';
    presetBadge.textContent = t('Custom');
    presetTitle.textContent = t('Custom SQL');
    presetNote.textContent = t('Edited from L{level} · Click + or − to load another preset', {level: preset.level});
  } else {
    presetBadge.className = 'tag blue';
    presetBadge.textContent = t('Level {level}', {level: preset.level});
    presetTitle.textContent = title;
    presetNote.textContent = note;
  }
}

function selectPreset(index, focusEditor = true) {
  if (index < 0 || index >= presets.length) return;
  currentPresetIndex = index;
  isCustomSQL = false;
  editor.value = presets[currentPresetIndex].sql;
  editor.scrollTop = 0;
  syncPresetUI();
  if (focusEditor) editor.focus();
}

moreComplexButton.addEventListener('click', () => {
  selectPreset(currentPresetIndex + 1);
});

simplerButton.addEventListener('click', () => {
  selectPreset(currentPresetIndex - 1);
});

presetSelect.addEventListener('change', () => {
  const index = presets.findIndex(item => item.id === presetSelect.value);
  if (index >= 0) selectPreset(index);
});

editor.addEventListener('input', () => {
  const value = editor.value.trim();
  const matched = presets.findIndex(item => item.sql.trim() === value);
  if (matched >= 0) {
    currentPresetIndex = matched;
    isCustomSQL = false;
  } else {
    isCustomSQL = true;
  }
  syncPresetUI();
});

report.append(emptyReport.content.cloneNode(true));
const languagePreferenceKey = 'sql-gunyu-language';
try {
  if (localStorage.getItem(languagePreferenceKey) === 'zh') language = 'zh';
} catch {
  // Fall back to English when browser storage is unavailable.
}
languageSelect.value = language;
localizePage();
localizePresets();

languageSelect.addEventListener('change', () => {
  language = languageSelect.value;
  try {
    localStorage.setItem(languagePreferenceKey, language);
  } catch {
    // Keep the selected language for this page.
  }
  localizePage();
  localizePresets();
  if (latestQuery !== undefined) runAnalysis(latestQuery);
});

form.addEventListener('submit', event => {
  event.preventDefault();
  runAnalysis(editor.value);
});

async function runAnalysis(query) {
  if (analyze.disabled) return;
  latestQuery = query;
  latestResult = undefined;
  analyze.disabled = true;
  languageSelect.disabled = true;
  download.hidden = true;
  nav.hidden = true;
  nav.replaceChildren();
  report.replaceChildren();
  report.setAttribute('aria-busy', 'true');
  status.classList.remove('error');
  status.textContent = t('Analyzing SQL…');
  try {
    const response = await fetch('/analyze?lang=' + encodeURIComponent(language), {
      method: 'POST',
      headers: {'Content-Type': 'application/json'},
      body: JSON.stringify({sql: query}),
    });
    const result = await response.json();
    if (!response.ok) throw new Error(result.error || 'Analysis failed.');
    render(result, query);
  } catch (error) {
    report.replaceChildren();
    status.classList.add('error');
    status.textContent = t(error.message || 'Analysis failed.');
  } finally {
    analyze.disabled = false;
    languageSelect.disabled = false;
    report.setAttribute('aria-busy', 'false');
  }
}
