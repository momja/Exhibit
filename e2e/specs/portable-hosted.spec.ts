import { readFile } from 'node:fs/promises';
import { test, expect, login } from '../fixtures';

// The portable run tracker, running the way a person uses it: the real server,
// the real render origin, a real browser, and a sandboxed frame that talks to
// the authenticated page over the host bridge (docs/designs/portable-format.md
// §5). Nothing here stubs a bridge: every state change is a real revisioned
// commit against the store and every live update arrives over the real
// notification stream.
//
// The second context is a second authenticated browser, which is what a phone
// or a second window looks like to the server. It is the same viewer, so both
// pages resolve the same state principal; that is the shared-board case the
// design promises (portable-artifact-actions §5).
const source = await readFile(new URL('../../dev/samples/run-tracker/artifact.html', import.meta.url), 'utf8');

test.describe('portable artifact on the hosted render', () => {
  test('a remote commit swaps the regions and keeps a half-typed note', async ({ browser, api, artifacts }) => {
    const artifact = await artifacts.create(source, 'Portable collaboration');
    const author = await openPortableViewer(browser, artifact.id);
    const collaborator = await openPortableViewer(browser, artifact.id);
    try {
      const draft = author.frame.locator('#note');
      await author.frame.locator('#distance').fill('2.5');
      await draft.fill('Half-typed note that must survive the swap');
      // Focus is the draft's other half: a swap that replaced the form would
      // take it, and the person would notice before they noticed the rows.
      await expect.poll(() => author.frame.evaluate(() => document.activeElement?.id)).toBe('note');

      // One commit is one render: the row appears once and the summary agrees
      // with it, without either frame reloading the other's document.
      await logRun(collaborator.frame, { km: '5', note: 'Remote run from the other window' });
      await expect(collaborator.frame.locator('#history')).toContainText('Remote run from the other window');

      await expect(author.frame.locator('#history')).toContainText('Remote run from the other window', { timeout: 15_000 });
      await expect(author.frame.locator('#history #runList > li')).toHaveCount(1);
      await expect(author.frame.locator('#summary .hero-val')).toHaveText('5.0');
      // A duplicate delivery would settle into a second row a moment later.
      await author.page.waitForTimeout(1000);
      await expect(author.frame.locator('#history #runList > li')).toHaveCount(1);

      // The draft is still the draft: value, and still the focused field.
      await expect(draft).toHaveValue('Half-typed note that must survive the swap');
      await expect(author.frame.locator('#distance')).toHaveValue('2.5');
      await expect.poll(() => author.frame.evaluate(() => document.activeElement?.id)).toBe('note');

      // The commit really reached the store at a revision, rather than living
      // only in the two frames.
      const state = await portableState(api, artifact.id);
      expect(state.revision).not.toBe('0');
      const runs = parseRuns(state);
      expect(runs).toHaveLength(1);
      expect(runs[0].note).toBe('Remote run from the other window');
    } finally {
      await author.context.close();
      await collaborator.context.close();
    }
  });

  test('a run logged offline survives reconnect and joins a remote run', async ({ browser, api, artifacts }) => {
    const artifact = await artifacts.create(source, 'Portable reconnect');
    const offline = await openPortableViewer(browser, artifact.id);
    const remote = await openPortableViewer(browser, artifact.id);
    try {
      await offline.context.setOffline(true);
      await logRun(offline.frame, { km: '3.2', note: 'Offline run' });
      // The frame renders the change immediately; the page says it is saved on
      // this device and Exhibit is offline.
      await expect(offline.frame.locator('#history')).toContainText('Offline run');
      await expect(offline.page.locator('#portable-sync-banner')).toBeVisible();
      await expect(offline.page.locator('#portable-sync-status')).toContainText('offline');

      // A second authenticated view commits while the first is disconnected. The
      // first cannot see it: this is the missed-notification case, not a merge.
      await logRun(remote.frame, { km: '5', note: 'Remote run' });
      await expect(remote.frame.locator('#history')).toContainText('Remote run');
      await expect(offline.frame.locator('#history')).not.toContainText('Remote run');

      await offline.context.setOffline(false);

      // Reconnect has to do two things: refetch the revision it missed, and put
      // its own pending operation on top of it. The row must appear once, not
      // twice, and not vanish with the snapshot it lost the race with.
      await expect(offline.frame.locator('#history')).toContainText('Remote run', { timeout: 20_000 });
      await expect(offline.frame.locator('#history')).toContainText('Offline run', { timeout: 20_000 });
      await expect(offline.frame.locator('#history #runList > li')).toHaveCount(2);
      await expect(offline.page.locator('#portable-sync-banner')).toBeHidden({ timeout: 20_000 });

      const state = await portableState(api, artifact.id);
      expect(parseRuns(state).map((run) => run.note).sort()).toEqual(['Offline run', 'Remote run']);

      // A reload reads the committed document, not either frame's memory.
      await offline.page.reload();
      const reloaded = await openFrame(offline.page);
      await expect(reloaded.locator('#history')).toContainText('Offline run', { timeout: 15_000 });
      await expect(reloaded.locator('#history')).toContainText('Remote run');
      await expect(reloaded.locator('#history #runList > li')).toHaveCount(2);
    } finally {
      await offline.context.close();
      await remote.context.close();
    }
  });

  test('an agent action commits into an open page without touching the draft', async ({ browser, api, artifacts }) => {
    const artifact = await artifacts.create(source, 'Portable agent action');
    const author = await openPortableViewer(browser, artifact.id);
    try {
      const draft = author.frame.locator('#note');
      await draft.fill('Draft the agent must not clear');
      await expect.poll(() => author.frame.evaluate(() => document.activeElement?.id)).toBe('note');

      // Discovery is the surface an agent reads before it acts: the tracker's
      // exposed action, its version and its argument schema, with nothing run.
      const listed = await api.get(`/api/artifacts/${artifact.id}/actions`);
      expect(listed.ok(), await listed.text()).toBeTruthy();
      const actions = await listed.json();
      expect(actions.actions.map((action: { name: string }) => action.name)).toEqual(['log_run', 'remove_run']);
      expect(actions.actions[0].input.properties.distance.type).toBe('number');

      const invoked = await api.post(`/api/artifacts/${artifact.id}/actions`, {
        data: {
          name: 'log_run',
          args: { distance: 8.05, unit: 'km', note: 'Agent run', date: '2026-12-09' },
          operation_id: 'e2e-agent-log-run-1',
          today: '2026-12-09'
        }
      });
      expect(invoked.ok(), await invoked.text()).toBeTruthy();
      const outcome = await invoked.json();
      expect(outcome.action).toBe('log_run');
      expect(outcome.revision).not.toBe('0');
      expect(outcome.result.run.km).toBe(8.05);

      // The commit was announced inside the request, so the open page swaps the
      // regions before any turn could finish — and the note field, which is not
      // in a region, keeps its value and its focus.
      await expect(author.frame.locator('#history')).toContainText('Agent run', { timeout: 15_000 });
      await expect(author.frame.locator('#history #runList > li')).toHaveCount(1);
      await expect(author.frame.locator('#summary .hero-val')).toHaveText('8.1');
      await expect(draft).toHaveValue('Draft the agent must not clear');
      await expect.poll(() => author.frame.evaluate(() => document.activeElement?.id)).toBe('note');

      const state = await portableState(api, artifact.id);
      expect(state.revision).toBe(outcome.revision);
      expect(parseRuns(state)[0].note).toBe('Agent run');
    } finally {
      await author.context.close();
    }
  });

  test('a downloaded file reimported into Exhibit renders one hosted runtime', async ({ page, api, artifacts }) => {
    // Source reimport is the round trip that used to double the runtime: the
    // stored body is the export, which already carries htmx, a bootstrap and
    // the runtime. Rendering it must switch to the hosted bootstrap and keep one
    // copy of each script.
    const artifact = await artifacts.create(source, 'Portable reimport');
    const exported = await api.get(`/api/artifacts/${artifact.id}/export`);
    expect(exported.ok(), await exported.text()).toBeTruthy();
    const downloaded = await exported.text();
    expect(downloaded).toContain('"mode":"local"');

    await page.goto(`/artifacts/${artifact.id}`);
    await waitForPortableFrame(page);
    const renderURL = await page.locator('#live-artifact-frame').getAttribute('src');
    expect(renderURL).toBeTruthy();

    const reimported = await artifacts.create(downloaded, 'Portable reimported export');
    // The reimported file is still the same artifact to the agent surface: the
    // manifest travelled in the bytes and the action is discoverable again.
    const actions = await api.get(`/api/artifacts/${reimported.id}/actions`);
    expect(actions.ok(), await actions.text()).toBeTruthy();
    const listed = await actions.json();
    expect(listed.actions.map((action: { name: string }) => action.name)).toContain('log_run');
    await page.goto(`/artifacts/${reimported.id}`);
    const frame = await waitForPortableFrame(page);
    const hostedURL = await page.locator('#live-artifact-frame').getAttribute('src');
    expect(hostedURL).toBeTruthy();

    // The frame the browser actually got, read from the render origin.
    const rendered = await api.get(hostedURL as string);
    expect(rendered.ok(), await rendered.text()).toBeTruthy();
    const hosted = await rendered.text();
    expect(hosted.match(/var ExhibitPortable = \(function \(\)/g)).toHaveLength(1);
    expect(hosted.match(/window\.ExhibitPortableBootstrap=/g)).toHaveLength(1);
    expect(hosted.match(/var htmx=\(\(\)=>\{/g)).toHaveLength(1);
    expect(hosted).toContain('"mode":"hosted"');
    expect(hosted).not.toContain('"mode":"local"');
    // The runtime really booted: the renderer's own heading is in the frame,
    // not only in the bytes.
    await expect(frame.locator('#history #listH')).toHaveText('Runs');

    // And the export of the reimported body is still one copy, so the cycle can
    // be repeated.
    const reexported = await api.get(`/api/artifacts/${reimported.id}/export`);
    expect(reexported.ok(), await reexported.text()).toBeTruthy();
    const again = await reexported.text();
    expect(again.match(/var ExhibitPortable = \(function \(\)/g)).toHaveLength(1);
    expect(again.match(/window\.ExhibitPortableBootstrap=/g)).toHaveLength(1);
    expect(again.match(/var htmx=\(\(\)=>\{/g)).toHaveLength(1);
    expect(again).toContain('"mode":"local"');
  });
});

// openPortableViewer is one authenticated browser on the artifact's detail page.
// The page is the host; the frame is the artifact. Both are real.
async function openPortableViewer(browser: import('@playwright/test').Browser, artifactID: string) {
  const context = await browser.newContext();
  await login(context);
  const page = await context.newPage();
  await page.goto(`/artifacts/${artifactID}`);
  const frame = await waitForPortableFrame(page);
  return { context, page, frame };
}

// openFrame finds the live artifact frame without assuming iframe order.
async function openFrame(page: import('@playwright/test').Page) {
  const handle = await page.locator('#live-artifact-frame').elementHandle();
  const frame = await handle?.contentFrame();
  if (!frame) throw new Error('the detail page has no live artifact frame');
  return frame;
}

// waitForPortableFrame waits until the frame has booted the runtime and painted
// at least once. The run list heading is the renderer's own output, so seeing it
// is proof the portable runtime ran rather than the static markup loading.
async function waitForPortableFrame(page: import('@playwright/test').Page) {
  const frame = await openFrame(page);
  await expect(frame.locator('#history #listH')).toBeVisible({ timeout: 15_000 });
  return frame;
}

// logRun is one local htmx action: the runtime answers it in the frame, renders
// the result, and posts the revisioned commit to the host.
async function logRun(frame: import('@playwright/test').Frame, run: { km: string; note: string }) {
  await frame.getByLabel('Distance (km)').fill(run.km);
  await frame.getByLabel('Note').fill(run.note);
  await frame.getByRole('button', { name: 'Add run' }).click();
}

// portableState reads the revisioned snapshot the same way the host does.
async function portableState(api: import('@playwright/test').APIRequestContext, artifactID: string) {
  const response = await api.get(`/api/artifacts/${artifactID}/portable-state`);
  expect(response.ok(), await response.text()).toBeTruthy();
  return response.json() as Promise<{ revision: string; state: Record<string, string> }>;
}

// parseRuns reads the tracker's pinned state document out of the revisioned
// snapshot.
function parseRuns(state: { state: Record<string, string> }): Array<{ id: string; note: string; km: number }> {
  const raw = state.state['exhibit.run-tracker.v1'] ?? '{"runs":[]}';
  return JSON.parse(raw).runs;
}

// Frame is a type-only import from Playwright; the specs compile with it
// through @playwright/test's own declaration merging.
