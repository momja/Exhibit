// The run tracker's own portable handlers and renderers, exercised outside a
// browser.
//
// The artifact is one file, so the test reads it as an author would: it pulls
// the manifest and the app script out of the sample document and runs them
// against the real runtime (`internal/portableactions/assets/runtime.js`) in a
// vm with no DOM. That is also the headless worker's path (spec §3.1): load the
// runtime with a stub document, let the artifact call define(), then use
// definition() and validateInput() rather than reimplementing the action
// contract.
//
// The fixture list is shared with internal/portableactions (testdata), so the
// browser path, this test, and a future worker parity test all read one file.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';

const here = fileURLToPath(new URL('.', import.meta.url));
const artifact = readFileSync(new URL('artifact.html', import.meta.url), 'utf8');
const runtimeSource = readFileSync(new URL('../../../internal/portableactions/assets/runtime.js', import.meta.url), 'utf8');
const fixtures = JSON.parse(readFileSync(new URL('../../../internal/portableactions/testdata/run-tracker-actions.json', import.meta.url), 'utf8'));

function manifestSource() {
  const match = artifact.match(/<script type="application\/json" id="exhibit-portable-manifest">([\s\S]*?)<\/script>/);
  assert.ok(match, 'artifact.html must declare a portable manifest');
  return match[1];
}

function appSource() {
  const scripts = [...artifact.matchAll(/<script>([\s\S]*?)<\/script>/g)];
  assert.ok(scripts.length >= 1, 'artifact.html must ship an app script');
  return scripts[scripts.length - 1][1];
}

// loadArtifact runs the runtime and the artifact's script in one fresh vm. A
// fresh realm per call keeps a handler test from leaking state into the next.
function loadArtifact() {
  const sandbox = {
    console,
    setTimeout,
    clearTimeout,
    URL,
    URLSearchParams,
    Response,
    FormData,
    Blob,
    document: {
      readyState: 'loading',
      baseURI: 'https://render.example/a/demo',
      addEventListener() {},
      getElementById() { return null; },
      querySelector() { return null; },
      createElement() { return { style: {}, setAttribute() {}, appendChild() {} }; }
    }
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(runtimeSource, sandbox, { filename: 'runtime.js' });
  vm.runInContext(appSource(), sandbox, { filename: 'artifact-app.js' });
  return sandbox;
}

const plain = value => JSON.parse(JSON.stringify(value));

function runCase(env, testCase) {
  const manifest = JSON.parse(manifestSource());
  const action = manifest.actions[testCase.action];
  assert.ok(action, `manifest declares ${testCase.action}`);
  const definition = env.ExhibitPortable.definition();
  const handler = definition.actions[action.handler || testCase.action];
  assert.equal(typeof handler, 'function', `${testCase.action} has a handler`);

  const ctx = {
    operationId: testCase.ctx.operationId,
    today: testCase.ctx.today || fixtures.ctx.today,
    date: testCase.args.date || testCase.ctx.today || fixtures.ctx.today,
    actionVersion: action.version
  };

  const checked = env.ExhibitPortable.validateInput(action.input, plain(testCase.args));
  if (testCase.want.schemaError) {
    assert.equal(checked.ok, false, `${testCase.name}: arguments must be refused`);
    assert.equal(checked.field, testCase.want.field, `${testCase.name}: refused field`);
    return;
  }
  assert.ok(checked.ok, `${testCase.name}: arguments must be accepted (${checked.message})`);

  let outcome;
  try {
    outcome = handler(plain(testCase.state), checked.args, ctx);
  } catch (error) {
    if (testCase.want.error) {
      assert.equal(error.name, 'PortableActionError', `${testCase.name}: user-facing error`);
      assert.equal(error.message, testCase.want.error, `${testCase.name}: message`);
      assert.equal(error.field, testCase.want.field, `${testCase.name}: field`);
      return;
    }
    throw error;
  }
  assert.ok(!testCase.want.error, `${testCase.name}: expected a refusal, got success`);
  assert.deepEqual(plain(outcome.state), testCase.want.state, `${testCase.name}: state`);

  // The expected result is a subset: a case pins the fields an agent relies on
  // and leaves incidental ones (a whole run row) to the state assertion.
  for (const [key, value] of Object.entries(testCase.want.result)) {
    if (value && typeof value === 'object' && !Array.isArray(value)) {
      assert.deepEqual(plain(outcome.result[key]), plain(value), `${testCase.name}: result.${key}`);
    } else {
      assert.deepEqual(plain(outcome.result[key]), value, `${testCase.name}: result.${key}`);
    }
  }
}

for (const testCase of fixtures.cases) {
  test(`fixture: ${testCase.name}`, () => {
    runCase(loadArtifact(), testCase);
  });
}

test('the pinned state contract is what the manifest declares', () => {
  const manifest = JSON.parse(manifestSource());
  assert.equal(manifest.state.key, fixtures.stateKey);
  assert.equal(manifest.format, 1);
  assert.deepEqual(Object.keys(manifest.regions).sort(), ['chart', 'history', 'stats', 'status', 'summary']);
  assert.equal(manifest.actions.log_run.exposed, true);
  assert.equal(manifest.actions.import_state.exposed, false, 'bulk import is not an agent action');
});

test('form strings are coerced to the declared argument types', () => {
  const env = loadArtifact();
  const manifest = JSON.parse(manifestSource());
  const checked = env.ExhibitPortable.validateInput(manifest.actions.log_run.input, {
    distance: '5.5', unit: 'km', date: '2026-08-01', note: ''
  });
  assert.equal(checked.ok, true);
  assert.equal(checked.args.distance, 5.5);
  assert.equal(typeof checked.args.distance, 'number');
});

test('the history renderer escapes a note that looks like markup', () => {
  const env = loadArtifact();
  const manifest = JSON.parse(manifestSource());
  const renderer = env.ExhibitPortable.definition().regions.history;
  const html = renderer.render({
    state: { runs: [{ id: 's1', date: '2026-08-01', km: 5, note: '<script>alert(1)</script>' }] },
    ui: { today: '2026-08-02', regionWidth: 640 },
    h: env.ExhibitPortable
  });
  assert.ok(!html.includes('<script>alert(1)</script>'), 'the note must not become markup');
  assert.ok(html.includes('&lt;script&gt;alert(1)&lt;/script&gt;'));
  assert.ok(html.includes('hx-post="/portable/action/remove_run"'), 'the row binds the remove action');
  assert.ok(html.includes('hx-vals='), 'the row passes the run id as an argument');
});

test('the chart renderer is a pure function of the snapshot', () => {
  const env = loadArtifact();
  const renderer = env.ExhibitPortable.definition().regions.chart;
  const view = {
    state: { runs: [
      { id: 's2', date: '2026-08-01', km: 5, note: 'tempo' },
      { id: 's1', date: '2026-07-30', km: 6, note: '' }
    ] },
    ui: { today: '2026-08-02', regionWidth: 700 },
    h: env.ExhibitPortable
  };
  const first = renderer.render(view);
  const second = renderer.render(view);
  assert.equal(first, second, 'two renders of one snapshot must be identical');
  assert.ok(first.includes('<svg'), 'the chart is inline SVG, not a canvas or a fetch');
  assert.ok(first.includes('aria-label="Cumulative distance'), 'the chart is described for assistive tech');
  assert.ok(!first.includes('http'), 'the chart carries no URL');
});

test('the empty chart is a message, not an empty drawing', () => {
  const env = loadArtifact();
  const renderer = env.ExhibitPortable.definition().regions.chart;
  const html = renderer.render({
    state: { runs: [] },
    ui: { today: '2026-08-02', regionWidth: 640 },
    h: env.ExhibitPortable
  });
  assert.ok(html.includes('No runs logged yet'));
  assert.ok(!html.includes('<svg'));
});

test('stats and summary agree about the total', () => {
  const env = loadArtifact();
  const regions = env.ExhibitPortable.definition().regions;
  const state = { runs: [
    { id: 's2', date: '2026-08-01', km: 5.5, note: '' },
    { id: 's1', date: '2026-07-30', km: 6.25, note: '' }
  ] };
  const view = { state, ui: { today: '2026-08-02', regionWidth: 640 }, h: env.ExhibitPortable };
  const summary = regions.summary.render(view);
  const stats = regions.stats.render(view);
  assert.ok(summary.includes('11.8'), 'summary shows the one-decimal total');
  assert.ok(stats.includes('>2</span>'), 'two runs');
  assert.ok(stats.includes('Longest run'));
});

test('the sample directory keeps its pinned data contract', () => {
  const state = JSON.parse(readFileSync(new URL('state.json', import.meta.url), 'utf8'));
  assert.ok(state[fixtures.stateKey], 'state.json seeds the same key the manifest declares');
  const rows = state[fixtures.stateKey].runs;
  assert.ok(Array.isArray(rows) && rows.length > 0);
  for (const row of rows) {
    assert.match(row.id, /^s\d+$/, 'historical ids are preserved');
    // state.json is a sample seed: plain dates, or Exhibit's ingest-time
    // {{date:-N}} placeholders that become dates when the sample is imported.
    assert.match(row.date, /^(\d{4}-\d{2}-\d{2}|\{\{date:-\d+\}\})$/);
    assert.equal(typeof row.km, 'number');
  }
});
