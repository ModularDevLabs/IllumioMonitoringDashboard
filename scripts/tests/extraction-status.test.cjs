const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { test } = require('node:test');
const vm = require('node:vm');

function renderer() {
  const html = readFileSync(path.join(__dirname, '../../internal/extractor/frontend/index.html'), 'utf8');
  const start = html.indexOf('function renderExtractionStatus(data) {');
  const end = html.indexOf('async function refreshExtractionStatus()', start);
  assert.ok(start >= 0 && end > start);
  const elements = new Map();
  const logs = [];
  let resetCount = 0;
  const element = (id) => {
    if (!elements.has(id)) {
      const classes = new Set(['hidden']);
      elements.set(id, { innerText: '', style: {}, disabled: false, classList: {
        add: (name) => classes.add(name), remove: (name) => classes.delete(name), contains: (name) => classes.has(name),
      } });
    }
    return elements.get(id);
  };
  const context = vm.createContext({ document: { getElementById: element }, log: (line) => logs.push(line), resetButtons: () => resetCount++ });
  vm.runInContext(html.slice(start, end), context);
  return { render: context.renderExtractionStatus, element, logs, resets: () => resetCount };
}

test('cancel request keeps polling until the salvage file is finished', () => {
  const ui = renderer();
  assert.equal(ui.render({ done: false, cancelled: true, completedChunks: 1, requestedChunks: 24 }), false);
  assert.equal(ui.resets(), 0);
  assert.equal(ui.element('cancelBtn').disabled, true);
  assert.match(ui.element('statusLabel').innerText, /saving completed data/);
  assert.equal(ui.logs.some((line) => line.includes('NO OUTPUT SAVED')), false);
  assert.equal(ui.render({ done: true, cancelled: true, partial: true, fileName: 'saved_PARTIAL.csv', completedChunks: 1, requestedChunks: 24, failedChunks: 23 }), true);
  assert.equal(ui.element('partialOutputWarning').classList.contains('hidden'), false);
  assert.equal(ui.element('summaryLinkWrap').classList.contains('hidden'), false);
  assert.match(ui.element('partialOutputPath').innerText, /saved_PARTIAL.csv/);
});

test('partial results are not labelled complete or double-prefixed in the log', () => {
  const ui = renderer();
  ui.render({ done: true, partial: true, fileName: 'partial.csv', completedChunks: 23, requestedChunks: 24, failedChunks: 1, error: 'INCOMPLETE EXTRACTION: missing window' });
  assert.match(ui.element('statusLabel').innerText, /Partial extraction saved/);
  assert.match(ui.element('partialOutputMessage').innerText, /1 original chunk did not complete in full/);
  assert.equal(ui.logs.some((line) => line.includes('INCOMPLETE EXTRACTION: INCOMPLETE')), false);
  assert.equal(ui.logs.some((line) => line.startsWith('COMPLETED:')), false);
});

test('complete result and no-output failure have distinct outcomes', () => {
  const success = renderer();
  success.render({ done: true, fileName: 'full.csv', completedChunks: 24, requestedChunks: 24 });
  assert.match(success.element('statusLabel').innerText, /completed successfully/);
  assert.equal(success.element('partialOutputWarning').classList.contains('hidden'), true);
  const failure = renderer();
  failure.render({ done: true, error: 'No query window completed', requestedChunks: 24 });
  assert.match(failure.element('statusLabel').innerText, /failed without output/);
  assert.equal(failure.element('summaryLinkWrap').classList.contains('hidden'), true);
});

test('original progress, query coverage and ETA stay distinct during splits or cancellation', () => {
  const ui = renderer();
  const run = { requestedChunks: 12, completedChunks: 1, failedChunks: 2, activeChunks: 1, runStartedAt: new Date(Date.now() - 1800000).toISOString(),
    windowProgress: { completeWindows: 4, cappedWindows: 2, missingWindows: 3, partialChunks: 1 } };
  ui.render(run);
  assert.match(ui.element('statusLabel').innerText, /Processed 3\/12 original/);
  assert.match(ui.element('statusLabel').innerText, /elapsed 30m; about 1h 30m remaining at current pace/);
  assert.equal(ui.element('progressBar').style.width, '25%');
  assert.match(ui.element('windowCoverageLabel').innerText, /1 complete · 1 partial · 1 missing/);
  assert.match(ui.element('windowCoverageLabel').innerText, /4 complete · 2 capped \(partial rows\) · 3 missing/);
  assert.match(ui.element('windowCoverageLabel').innerText, /held in memory/);
  ui.render({ ...run, failedChunks: 11, done: true, cancelled: true, fileName: 'retained_PARTIAL.csv',
    windowProgress: { ...run.windowProgress, unqueriedChunks: 9 } });
  assert.equal(ui.element('progressBar').style.width, '25%');
  assert.match(ui.element('percentLabel').innerText, /25% processed · Partial coverage/);
  assert.match(ui.element('windowCoverageLabel').innerText, /1 missing · 9 not started/);
  assert.doesNotMatch(ui.element('windowCoverageLabel').innerText, /held in memory/);
});

test('status reconnects on return without overlapping reads or stopping on a failed poll', async () => {
  const html = readFileSync(path.join(__dirname, '../../internal/extractor/frontend/index.html'), 'utf8');
  assert.match(html, /window.addEventListener\('focus', refreshStatusOnReturn\)/);
  assert.match(html, /document.addEventListener\('visibilitychange', refreshStatusOnReturn\)/);
  const start = html.indexOf('async function refreshExtractionStatus()');
  const end = html.indexOf('function resetButtons()', start);
  const ui = renderer();
  const timers = new Map();
  const jobs = [];
  let count = 0;
  let id = 0;
  const context = vm.createContext({
    document: { getElementById: ui.element, hidden: false }, AbortController,
    setTimeout: (fn, delay) => { timers.set(++id, { fn, delay }); return id; },
    clearTimeout: (key) => timers.delete(key),
    fetch: () => { count++; return new Promise((resolve, reject) => jobs.push({ resolve, reject })); },
    renderExtractionStatus: ui.render,
    statusPolling: false, statusGeneration: 0, statusInFlight: false, lastStatusAt: null, statusTimer: null,
  });
  vm.runInContext(html.slice(start, end), context);
  const restored = context.restoreLatestExtractionStatus();
  await context.refreshStatusOnReturn();
  assert.equal(count, 1);
  jobs.shift().resolve({ ok: true, json: async () => ({ requestedChunks: 2, completedChunks: 1 }) });
  await restored;
  assert.equal([...timers.values()].filter(t => t.delay === 1000).length, 1);
  const afterFocus = context.refreshStatusOnReturn();
  assert.equal(count, 2);
  jobs.shift().reject(new Error('offline'));
  await afterFocus;
  assert.equal(ui.element('statusConnectionNotice').classList.contains('hidden'), false);
  assert.match(ui.element('statusConnectionNotice').innerText, /Last update:/);
  assert.equal([...timers.values()].filter(t => t.delay === 5000).length, 1);
  const retry = context.refreshStatusOnReturn();
  jobs.shift().resolve({ ok: true, json: async () => ({ requestedChunks: 2, completedChunks: 2, fileName: 'done.csv', done: true }) });
  await retry;
  assert.equal(ui.element('statusConnectionNotice').classList.contains('hidden'), true);
  assert.equal(timers.size, 0);
  await context.refreshStatusOnReturn();
  assert.equal(count, 3);
});
