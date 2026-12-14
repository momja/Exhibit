import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

test('log and summary retain nested, interrupted and build failures', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'go-report-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const input = join(dir, 'events.jsonl');
  const summary = join(dir, 'summary');
  const events = [
    { Action: 'output', Test: 'TestParent/phone', Output: 'field missing\n' },
    { Action: 'fail', Test: 'TestParent/phone' },
    { Action: 'output', Test: 'TestParent', Output: 'cleanup error\n' },
    { Action: 'fail', Test: 'TestParent' },
    { Action: 'run', Test: 'TestOK' },
    { Action: 'pass', Test: 'TestOK' },
    { Action: 'run', Test: 'TestSkipped' },
    { Action: 'skip', Test: 'TestSkipped' },
    { Action: 'run', Test: 'TestSlow' },
    { Action: 'output', Test: 'TestSlow', Output: 'panic: test timed out\n' + 'stack frame\n'.repeat(80) },
    { Action: 'fail' },
  ].map(event => ({ Package: 'api', ...event }));
  events.unshift({ Package: 'other', Action: 'run', Test: 'TestConcurrent' });
  events.push(
    { Package: 'other', Action: 'pass', Test: 'TestConcurrent' },
    { Action: 'build-output', ImportPath: 'lib [lib.test]', Output: 'undefined: missing\n' },
    { Action: 'build-fail', ImportPath: 'lib [lib.test]' },
    { Action: 'fail', Package: 'lib', FailedBuild: 'lib [lib.test]' },
  );
  writeFileSync(input, events.map(event => JSON.stringify(event)).join('\n'));
  const log = execFileSync(process.execPath, [fileURLToPath(new URL('./report-go-failures.mjs', import.meta.url)), input], {
    encoding: 'utf8', env: { GITHUB_STEP_SUMMARY: summary },
  });
  for (const report of [log, readFileSync(summary, 'utf8')]) {
    for (const text of ['TestParent/phone', 'field missing', 'cleanup error', 'TestSlow', 'panic: test timed out', 'undefined: missing']) {
      assert.ok(report.includes(text), `Missing ${text}`);
    }
    assert.doesNotMatch(report, /TestOK|TestSkipped|TestConcurrent/);
  }
});
