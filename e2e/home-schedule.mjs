// Optional live fetch against the repository's public, immutable sample.
// Run only with dev/iosserver -scheduled-sample -mock-model=false.
import { basename, join } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { expect } from '@playwright/test';

const source = 'https://raw.githubusercontent.com/momja/Jigsmith/bfc13620b786671a0009787c8a5b9f45241fe7de/dev/samples/reading-list/state.json';
const title = 'Shelf report';
const key = 'shelf.v1';
const view = `<h1>Shelf report</h1><p id="progress">Waiting for the first report</p>
<script>
function show() {
  const saved = JSON.parse(localStorage.getItem('shelf.v1') || 'null');
  const book = saved?.['exhibit.reading-list.v1'].books.find(b => b.current && b.status === 'reading');
  if (book) document.querySelector('#progress').textContent = book.read + ' pages read';
}
show();
addEventListener('storage', show);
</script>`;

async function configure(api) {
  const created = await api('/api/artifacts', 'POST', { title, body: view });
  const path = '/api/artifacts/' + (created.artifact ?? created).id;
  await api(path + '/origins', 'POST', { origin: new URL(source).origin, decision: 'allow' });
  const current = await api(path + '/home-widget');
  const body = JSON.stringify({
    schema: 1, title, empty: 'Waiting for a report',
    bindings: { pages: { key, type: 'integer', path: ['exhibit.reading-list.v1', 'books'],
      select: 'only', where: { current: true, status: 'reading' }, field: 'read' } },
    actions: {}, components: { count: { kind: 'metric', value: 'pages', unit: 'pages' } },
    layouts: { small: ['count'], medium: ['count'], large: ['count'], extraLarge: ['count'] }
  });
  await api(path + '/home-widget', 'PUT', { body, expected_source_revision: current.source_revision,
    expected_home_widget_revision: current.home_widget_revision });
  await api(path + '/relay-grant', 'PUT', { allowed: true });
  await api(path + '/relay-schedules', 'POST', { url: source, state_key: key, interval_hours: 1 });
}

// Advance only the due time in the disposable database. The production
// scheduler must claim the job, apply policy, fetch it and persist the result.
async function tick(db, api, path, before) {
  const result = db.prepare(`UPDATE relay_schedules SET next_run_at = 0
    WHERE id = ? AND url = ? AND state_key = ? AND last_run_at = ?`)
    .run(before.id, source, key, before.last_run_at);
  expect(result.changes).toBe(1);
  console.log('Waiting for the scheduler’s next minute tick.');
  let next;
  await expect.poll(async () => {
    [next] = await api(path + '/relay-schedules');
    return next.last_run_at;
  }, { timeout: 90000, intervals: [1000, 3000] }).toBeGreaterThan(before.last_run_at);
  return next;
}

export async function report(page, api, evidence, directory, journey) {
  expect(basename(directory)).toMatch(/^jigsmith-ios-[0-9]+$/);
  const reports = async () => (await api('/api/artifacts/')).filter(tool => tool.title === title);
  if (journey === 'schedule-create') {
    expect(await reports()).toHaveLength(0);
    await configure(api);
  }
  const tools = await reports();
  expect(tools).toHaveLength(1);
  const id = tools[0].id;
  const path = '/api/artifacts/' + id;
  const jobs = await api(path + '/relay-schedules');
  const db = new DatabaseSync(join(directory, 'app.db'), { timeout: 3000 });
  try {
    if (journey === 'schedule-stopped') {
      expect(jobs).toHaveLength(0);
    } else {
      expect(jobs).toHaveLength(1);
      const [job] = jobs;
      expect(job).toMatchObject({ url: source, state_key: key, enabled: true });
      if (journey === 'schedule-create') {
        const saved = job.last_run_at ? job : await tick(db, api, path, job);
        expect(saved).toMatchObject({ last_status: 200, last_error: '' });
        expect(saved.last_success_at).toBeGreaterThan(0);
      } else {
        expect(job.last_success_at).toBeGreaterThan(0);
        await api(path + '/relay-grant', 'PUT', { allowed: false });
        const refused = await tick(db, api, path, job);
        expect(refused.last_error).not.toBe('');
        expect(refused.last_success_at).toBe(job.last_success_at);
      }
    }
    const saved = JSON.parse((await api(path + '/state'))[key]);
    expect(saved['exhibit.reading-list.v1'].books[0]).toMatchObject({ id: 'b1', read: 142 });
    await page.goto('/artifacts/' + id);
    await expect(page.frameLocator('#live-artifact-frame').getByText('142 pages read')).toBeVisible();
    await page.screenshot({ path: join(evidence, journey + '.png') });
    const requests = db.prepare('SELECT method, status, cached FROM relay_activity WHERE artifact_id = ?').all(id);
    expect(requests).toEqual([{ method: 'GET', status: 200, cached: 0 }]);
    expect(db.prepare('SELECT count(*) AS charges FROM agent_usage').get().charges).toBe(0);
    console.log('142 pages read. One server GET, no model usage.');
  } finally {
    db.close();
  }
}
