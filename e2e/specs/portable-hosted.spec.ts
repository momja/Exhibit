import { randomUUID } from 'node:crypto';
import { mkdir, readFile } from 'node:fs/promises';
import { test, expect, loginAs, type Credentials } from '../fixtures';

// The portable run tracker, running the way a person uses it: the real server,
// the real render origin, a real browser, and a sandboxed frame that talks to
// the authenticated page over the host bridge (docs/designs/portable-format.md
// §5). Nothing here stubs a bridge: every state change is a real revisioned
// commit against the store and every live update arrives over the real
// notification stream.
//
// Most tests below open a second authenticated browser as the same viewer,
// which is what a phone or a second window looks like to the server. The
// sharing test adds a second account instead: there a grant and the artifact's
// share_state_mode decide whether the two pages resolve one state principal or
// one each (portable-artifact-actions §5).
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

  // The grant is what makes a second account able to open the artifact at all;
  // share_state_mode is what decides whether the two people are on one board or
  // one each. Both are real server decisions, set through the same API the app
  // uses, and the browser only ever acts through the page it signed in as.
  test("a granted recipient's shared run reaches the owner, while own rows and a revoke do not", async ({ browser, api, artifacts }) => {
    test.setTimeout(90_000);
    const recipient = await createRecipient(api, {
      username: `recipient-${randomUUID().slice(0, 8)}`,
      password: 'recipient-pass-1'
    });

    // Default 'own': a grant admits the recipient, but each viewer keeps their
    // own rows. This is the isolation a shared board must not quietly change.
    const own = await artifacts.create(source, 'Portable own state');
    await grantArtifact(api, own.id, recipient);
    const owner = await openPortableViewer(browser, own.id);
    const collaborator = await openPortableViewer(browser, own.id, recipient);
    try {
      await logRunCommitted(collaborator.page, collaborator.frame, own.id, { km: '4', note: 'Recipient-only run' });
      await expect(collaborator.frame.locator('#history')).toContainText('Recipient-only run');
      const recipientRows = await portableState(collaborator.context.request, own.id);
      expect(parseRuns(recipientRows).map((run) => run.note)).toEqual(['Recipient-only run']);
      expect(recipientRows.revision).not.toBe('0');

      // The recipient's commit is theirs. A page cannot use a grant on the
      // artifact to see rows on somebody else's principal, and the owner's
      // tracker must stay as empty as it was.
      await owner.page.waitForTimeout(1500);
      await expect(owner.frame.locator('#history #runList > li')).toHaveCount(0);
      const ownerRows = await portableState(api, own.id);
      expect(ownerRows.revision).toBe('0');
      expect(parseRuns(ownerRows)).toHaveLength(0);

      const board = await artifacts.create(source, 'Portable shared board');
      await shareBoard(api, board.id, recipient);

      await owner.page.goto(`/artifacts/${board.id}`);
      const ownerFrame = await waitForPortableFrame(owner.page);
      await collaborator.page.goto(`/artifacts/${board.id}`);
      const recipientFrame = await waitForPortableFrame(collaborator.page);

      // A real action in the recipient's frame: the runtime answers it in the
      // document, and the host commits it with the recipient's own credential.
      await logRunCommitted(collaborator.page, recipientFrame, board.id, { km: '6.2', note: 'Shared run from the recipient' });
      await expect(recipientFrame.locator('#history')).toContainText('Shared run from the recipient');

      // One shared principal means the owner's already-open tracker is told
      // over the notification stream and swaps the regions without a reload.
      await expect(ownerFrame.locator('#history')).toContainText('Shared run from the recipient', { timeout: 10_000 });
      await expect(ownerFrame.locator('#history #runList > li')).toHaveCount(1);
      await expect(ownerFrame.locator('#summary .hero-val')).toHaveText('6.2');

      const boardRows = await portableState(api, board.id);
      expect(boardRows.revision).not.toBe('0');
      expect(parseRuns(boardRows).map((run) => run.note)).toEqual(['Shared run from the recipient']);
      const recipientBoardRows = await portableState(collaborator.context.request, board.id);
      expect(recipientBoardRows.revision).toBe(boardRows.revision);
      expect(parseRuns(recipientBoardRows)).toEqual(parseRuns(boardRows));

      const evidence = process.env.EXHIBIT_PORTABLE_EVIDENCE || '/tmp/exhibit-review';
      await mkdir(evidence, { recursive: true });
      await owner.page.locator('#live-artifact-frame').screenshot({ path: `${evidence}/portable-tracker-shared-commit.png` });

      // Revocation removes reach, not just new writes. The recipient's next
      // real action is refused at the commit route, the owner's durable board
      // does not move, and the recipient can no longer load the artifact.
      const revoke = await api.delete(`/api/artifacts/${board.id}/grants?recipient=${recipient.id}`);
      expect(revoke.ok(), await revoke.text()).toBeTruthy();
      expect((await collaborator.context.request.get(`/api/artifacts/${board.id}/portable-state`)).status()).toBe(404);

      const refused = collaborator.page.waitForResponse((response) =>
        response.url().includes(`/api/artifacts/${board.id}/portable-state/commit`));
      await logRun(recipientFrame, { km: '7', note: 'Run after revoke' });
      expect((await refused).status()).toBe(404);
      expect(parseRuns(await portableState(api, board.id))).toEqual(parseRuns(boardRows));
      await expect(ownerFrame.locator('#history')).not.toContainText('Run after revoke');
      expect((await collaborator.page.goto(`/artifacts/${board.id}`))?.status()).toBe(404);
    } finally {
      await owner.context.close();
      await collaborator.context.close();
    }
  });

  // A change entered before the host has answered used to be written to the
  // legacy storage key, where the shared board never reads it. The person sees
  // their run immediately; the command is held and committed once the snapshot
  // gives it a revision, exactly once.
  test('an action entered before the first snapshot is committed once the frame goes live', async ({ browser, api, artifacts }) => {
    test.setTimeout(60_000);
    const artifact = await artifacts.create(source, 'Portable early input');
    const context = await browser.newContext();
    await loginAs(context);
    const page = await context.newPage();
    try {
      // Hold every snapshot read, not just the first: the page also refetches
      // when the notification stream opens, and a single read getting through
      // would give the frame a revision before the person acts.
      let release;
      const gate = new Promise((resolve) => { release = resolve; });
      await page.route(`**/api/artifacts/${artifact.id}/portable-state`, async (route) => {
        if (route.request().method() === 'GET') await gate;
        await route.continue();
      });

      await page.goto(`/artifacts/${artifact.id}`);
      const frame = await openFrame(page);
      await expect(frame.locator('#history #listH')).toBeVisible({ timeout: 15_000 });

      // The frame is live enough to use and has no snapshot: no revision exists
      // to commit against.
      await logRun(frame, { km: '3.3', note: 'Entered before the snapshot' });
      await expect(frame.locator('#history')).toContainText('Entered before the snapshot');

      const committed = page.waitForResponse((response) =>
        response.url().includes(`/api/artifacts/${artifact.id}/portable-state/commit`) &&
        response.request().method() === 'POST');
      release();

      expect((await committed).status()).toBe(200);
      await expect.poll(async () => parseRuns(await portableState(api, artifact.id)).length,
        { timeout: 15_000 }).toBe(1);
      const state = await portableState(api, artifact.id);
      expect(parseRuns(state).map((row) => row.note)).toEqual(['Entered before the snapshot']);
      await expect(page.locator('#portable-sync-banner')).toBeHidden({ timeout: 15_000 });
    } finally {
      await context.close();
    }
  });

  // Two commands in one turn of the world: the second is computed on top of the
  // first and must wait for its answer, then commit against the revision that
  // answer produced rather than the one the first was built on.
  test('two actions queued before the first is acknowledged commit in order, once each', async ({ browser, api, artifacts }) => {
    test.setTimeout(60_000);
    const artifact = await artifacts.create(source, 'Portable queued pair');
    const context = await browser.newContext();
    await loginAs(context);
    const page = await context.newPage();
    try {
      let clickedSecond;
      const secondClicked = new Promise((resolve) => { clickedSecond = resolve; });
      const bodies: Array<{ expected_revision: string; operation_id: string }> = [];

      await page.route(`**/api/artifacts/${artifact.id}/portable-state/commit`, async (route) => {
        const body = route.request().postDataJSON() as { expected_revision: string; operation_id: string };
        bodies.push(body);
        if (bodies.length === 1) {
          // The server commits the first command; the page is told only after
          // the second click, which is what a slow answer looks like.
          const response = await route.fetch();
          await secondClicked;
          await route.fulfill({ response });
          return;
        }
        await route.continue();
      });

      await page.goto(`/artifacts/${artifact.id}`);
      const frame = await waitForPortableFrame(page);

      await logRun(frame, { km: '2', note: 'Queued first' });
      await logRun(frame, { km: '4', note: 'Queued second' });
      clickedSecond();

      await expect.poll(() => bodies.length, { timeout: 15_000 }).toBe(2);
      expect(bodies[0].expected_revision).not.toBe(bodies[1].expected_revision);
      expect(bodies[0].operation_id).not.toBe(bodies[1].operation_id);

      await expect.poll(async () => parseRuns(await portableState(api, artifact.id)).length,
        { timeout: 15_000 }).toBe(2);
      const state = await portableState(api, artifact.id);
      expect(parseRuns(state).map((row) => row.note).sort()).toEqual(['Queued first', 'Queued second']);
      await expect(frame.locator('#history #runList > li')).toHaveCount(2);
      await expect(page.locator('#portable-sync-banner')).toBeHidden({ timeout: 15_000 });
    } finally {
      await context.close();
    }
  });

  // A commit the server applied whose answer never arrived. The retry keeps the
  // operation id, so the store answers with the recorded revision instead of
  // applying the run twice.
  test('a lost acknowledgement lands once and drains the queue', async ({ browser, api, artifacts }) => {
    test.setTimeout(90_000);
    const artifact = await artifacts.create(source, 'Portable lost acknowledgement');
    const context = await browser.newContext();
    await loginAs(context);
    const page = await context.newPage();
    try {
      let aborted = false;
      await page.route(`**/api/artifacts/${artifact.id}/portable-state/commit`, async (route) => {
        if (!aborted) {
          aborted = true;
          // Deliver the commit to the server and drop the answer on the floor.
          await route.fetch();
          await route.abort();
          return;
        }
        await route.continue();
      });

      await page.goto(`/artifacts/${artifact.id}`);
      const frame = await waitForPortableFrame(page);
      await logRun(frame, { km: '5.5', note: 'Answer was lost' });
      await expect(frame.locator('#history')).toContainText('Answer was lost');

      // The retry is the same command: one run in the store, one row, and the
      // banner goes away when the receipt comes back.
      await expect.poll(async () => parseRuns(await portableState(api, artifact.id)).length,
        { timeout: 25_000 }).toBe(1);
      await expect(page.locator('#portable-sync-banner')).toBeHidden({ timeout: 25_000 });
      await expect(frame.locator('#history #runList > li')).toHaveCount(1);
      expect(parseRuns(await portableState(api, artifact.id)).map((row) => row.note)).toEqual(['Answer was lost']);
    } finally {
      await context.close();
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

type Recipient = Credentials & { id: number };

// createRecipient is a real local account, provisioned the way the admin screen
// provisions one. A second person is the point: the same-owner contexts in the
// tests above exercise sync, not sharing.
async function createRecipient(api: import('@playwright/test').APIRequestContext, who: Credentials): Promise<Recipient> {
  const response = await api.post('/api/admin/users', { data: who });
  expect(response.status(), await response.text()).toBe(201);
  const user = await response.json();
  return { ...who, id: user.id };
}

// grantArtifact grants the named account, as the share panel does.
async function grantArtifact(api: import('@playwright/test').APIRequestContext, artifactID: string, recipient: Recipient) {
  const response = await api.post('/api/shares', {
    data: { artifact_id: artifactID, recipients: [recipient.username] }
  });
  expect(response.ok(), await response.text()).toBeTruthy();
  const result = await response.json();
  expect(result.results).toEqual([{ name: recipient.username, status: 'granted' }]);
}

// shareBoard turns the granted artifact into one board for every viewer. The
// owner sets this; a recipient's page can only read it.
async function shareBoard(api: import('@playwright/test').APIRequestContext, artifactID: string, recipient: Recipient) {
  await grantArtifact(api, artifactID, recipient);
  const response = await api.patch(`/api/artifacts/${artifactID}`, { data: { share_state_mode: 'shared' } });
  expect(response.ok(), await response.text()).toBeTruthy();
}

// openPortableViewer is one authenticated browser on the artifact's detail page.
// The page is the host; the frame is the artifact. Both are real.
async function openPortableViewer(browser: import('@playwright/test').Browser, artifactID: string, who?: Credentials) {
  const context = await browser.newContext();
  await loginAs(context, who);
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

// logRunCommitted waits for the host's revisioned commit, not just the frame's
// optimistic render. The commit is the only proof the server accepted the run.
async function logRunCommitted(
  page: import('@playwright/test').Page,
  frame: import('@playwright/test').Frame,
  artifactID: string,
  run: { km: string; note: string }
) {
  const committed = page.waitForResponse((response) =>
    response.url().includes(`/api/artifacts/${artifactID}/portable-state/commit`));
  await logRun(frame, run);
  expect((await committed).status()).toBe(200);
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
