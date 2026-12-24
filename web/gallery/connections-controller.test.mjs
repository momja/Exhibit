import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const script = fileURLToPath(new URL('../../internal/api/assets/gallery/connections-controller.js', import.meta.url));

async function setup(responses = []) {
  const calls = [], approvals = [], confirmations = [], changes = [];
  let confirm = true;
  const page = loadPageScript([], {
    CustomEvent, Headers, URL, URLSearchParams, AbortController, TextEncoder,
    FormData: class {
      constructor(fields) { this.fields = fields.formDataFields || fields; }
      [Symbol.iterator]() { return Object.entries(this.fields)[Symbol.iterator](); }
      get(name) { return this.fields[name] ?? null; }
      has(name) { return name in this.fields; }
      getAll(name) { return this.fields[name] || []; }
    },
    fetch: async (path, options = {}) => {
      calls.push({ path, method: options.method || 'GET', data: options.body ? JSON.parse(options.body) : null });
      const response = responses.shift();
      if (response) return response;
      if (path === '/api/connections') return Response.json({ connections: [{ id: 'selected-connection', origins: ['https://accounts.example.test'] }] });
      return options.method === 'DELETE' ? new Response(null, { status: 204 }) : Response.json({}, { status: 201 });
    },
    apiFetch: async (path, options) => { approvals.push({ path, data: JSON.parse(options.body) }); return Response.json({}); },
    confirm: message => { confirmations.push(message); return confirm; },
  });
  const { default: Connections } = await page.loadModule(script);
  page.document.body.addEventListener('jigsmith:connections-changed', () => changes.push('connections-changed'));
  const controller = Object.create(Connections.prototype);
  controller.connect();
  controller.artifactIdValue = 'connected-app';
  controller.returnUrlValue = '/connections?artifact=connected-app';
  page.window.location.href = 'https://app.example.test/connections';
  page.window.location.assign = page.window.location.replace = url => { page.window.location.href = url; };
  controller.feedbackTarget = page.byId('feedback');
  let pending;
  controller.action = (_event, work) => { pending = work(); return pending; };
  return {
    ...page, calls, approvals, confirmations, changes, controller,
    setConfirmation(value) { confirm = value; },
    async grant(fields) { controller.grant({ currentTarget: fields }); await pending; },
    async clear() { controller.clearData({}); await pending; },
    async reconnect(dataset) { controller.reconnect({ currentTarget: { dataset } }); await pending; },
    async repair(id, fields) { controller.repair({ currentTarget: { dataset: { connectionId: id }, formDataFields: fields, reset() {} } }); await pending; },
  };
}

function mismatchResponse(origin = 'https://api-openai.co') {
  return Response.json({
    error: 'this looks like an Anthropic API key, which normally goes to https://api.anthropic.com, but it would be sent to ' + origin,
    code: 'credential_origin_mismatch',
    credential: 'Anthropic API key',
    expected_origin: 'https://api.anthropic.com',
    origin,
  }, { status: 409 });
}

function fieldSection(recipes, ...inputs) {
  return { dataset: { recipes }, hidden: false, querySelectorAll: () => inputs };
}

// The create form is one form with a recipe select. This drives the shipped
// controller over the same fields a browser submits, including disabled ones,
// so a stale value can be caught where it would actually be read.
async function setupCreate(responses = []) {
  const calls = [], finished = [];
  const queue = [...responses];
  let currentAction;
  const page = loadPageScript([], {
    CustomEvent, Headers, URL, URLSearchParams, AbortController, TextEncoder,
    FormData: class {
      constructor(form) { this.fields = form.formDataFields || form; }
      [Symbol.iterator]() { return Object.entries(this.fields)[Symbol.iterator](); }
      get(name) { return this.fields[name] ?? null; }
      has(name) { return name in this.fields; }
      getAll(name) { return this.fields[name] || []; }
    },
    fetch: async (path, options = {}) => {
      calls.push({ path, method: options.method || 'GET', data: options.body ? JSON.parse(options.body) : null });
      const response = queue.shift();
      if (typeof response === 'function') return response();
      return response || Response.json({ id: 'new-connection' }, { status: 201 });
    },
    confirm: () => true,
  });
  const { default: Connections } = await page.loadModule(script);
  page.window.location.href = 'https://app.example.test/connections';
  const provider = page.byId('connection-kind');
  const elements = {
    name: page.byId('connection-name'),
    origin: page.byId('connection-origin'),
    secret: page.byId('connection-secret'),
    access_url: page.byId('connection-access-url'),
    username: page.byId('connection-user'),
    password: page.byId('connection-password'),
    daily_limit: page.byId('connection-daily-limit'),
    cache_minutes: page.byId('connection-cache-minutes'),
    header: page.byId('connection-header'),
  };
  const createFormTarget = {
    elements,
    get formDataFields() {
      return {
        recipe: provider.value,
        ...Object.fromEntries(Object.entries(elements).map(([name, element]) => [name, element.value])),
      };
    },
  };
  const controller = Object.create(Connections.prototype);
  controller.connect();
  Object.assign(controller, {
    artifactIdValue: 'connected-app',
    returnUrlValue: '/connections',
    providerTarget: provider,
    fieldsTargets: [],
    createFormTarget,
    createErrorTarget: page.byId('create-error'),
    createButtonTarget: page.byId('create-button'),
    createWarningTarget: page.byId('create-warning'),
    createWarningTextTarget: page.byId('create-warning-text'),
    confirmButtonTarget: page.byId('confirm-button'),
    destinationTarget: page.byId('destination'),
    destinationHostTarget: page.byId('destination-host'),
    feedbackTarget: page.byId('feedback'),
    hasCreateWarningTarget: true,
    hasCreateErrorTarget: true,
    hasDestinationTarget: true,
  });
  controller.createWarningTarget.scrollIntoView = () => {};
  controller.action = (_event, work) => { currentAction = work(); return currentAction; };
  controller.setupFinished = id => finished.push(id);
  const submitEvent = () => ({ preventDefault() {}, submitter: page.byId('create-button') });
  return {
    ...page, controller, calls, finished, provider, elements, createFormTarget,
    async create() { await controller.create(submitEvent()); },
    async confirm() { controller.confirmCreate(submitEvent()); await currentAction; },
  };
}

test('granting a connector sends only personal credential access', async () => {
  const page = await setup();
  await page.grant({ connection: 'selected-connection', sharing: 'on', egress: 'https://legacy.example.test' });
  assert.deepEqual(page.calls, [{
    path: '/api/artifacts/connected-app/connections', method: 'POST',
    data: { connection_id: 'selected-connection' },
  }]);
  assert.deepEqual(page.approvals, []);
  assert.equal(page.window.location.href, 'https://app.example.test/connections?artifact=connected-app&connection=selected-connection');
});

test('custom setup keeps the reviewed suggestion through sign-in and resolves it with the grant', async () => {
  const page = await setup();
  page.controller.requestIdValue = 'events-suggestion';
  page.controller.setupFinished('saved-events');
  const destination = new URL(page.window.location.href);
  assert.equal(destination.searchParams.get('request'), 'events-suggestion');
  assert.equal(destination.searchParams.get('connection'), 'saved-events');
  await page.grant({ connection: 'saved-events' });
  assert.deepEqual(page.calls[0].data, { connection_id: 'saved-events', request_id: 'events-suggestion' });
});

test('optional origin approval adds only the selected connector API without replacing other approvals', async () => {
  const page = await setup();
  await page.grant({ connection: 'selected-connection', approve_origins: 'on', origin: ['https://accounts.example.test'] });
  assert.deepEqual(page.approvals, []);
  assert.deepEqual(page.calls, [{
    path: '/api/artifacts/connected-app/connections', method: 'POST',
    data: { connection_id: 'selected-connection', approve_origins: ['https://accounts.example.test'] },
  }]);
});

test('deferred site approval requires the original link and stays put on failure', async () => {
  const page = await setup([Response.json({ error: 'Account unlinked' }, { status: 404 })]);
  const original = page.window.location.href;
  await assert.rejects(page.grant({ connection: 'stale', linked: '1', approve_origins: 'on',
    origin: ['https://service.test'] }), /Account unlinked/);
  assert.deepEqual(page.calls, [{
    path: '/api/artifacts/connected-app/connections', method: 'POST',
    data: { connection_id: 'stale', linked_only: true, approve_origins: ['https://service.test'] },
  }]);
  assert.deepEqual(page.approvals, []);
  assert.equal(page.window.location.href, original);
});

test('saved-data cleanup is optional and does not change connection grants or origin approvals', async () => {
  const page = await setup();
  page.setConfirmation(false);
  await page.clear();
  assert.deepEqual(page.calls, []);
  page.setConfirmation(true);
  await page.clear();
  assert.deepEqual(page.calls, [{ path: '/api/artifacts/connected-app/connection-data', method: 'DELETE', data: null }]);
  assert.deepEqual(page.approvals, []);
  assert.match(page.confirmations[0], /Account and network permissions stay the same/);
  assert.equal(page.controller.feedbackTarget.textContent, 'Saved data cleared.');
});


test('OAuth reconnect carries the existing account and originating tool', async () => {
  const page = await setup([Response.json({url:'https://provider.example/authorize'})]);
  const navigations = [];
  page.window.location.assign = url => navigations.push(url);
  await page.reconnect({connectionId:'existing-account',connectionKind:'oauth',provider:'github',connectionName:'My GitHub'});
  assert.deepEqual(page.calls, [{path:'/api/connections/oauth/github/begin',method:'POST',data:{name:'My GitHub',artifact_id:'connected-app',connection_id:'existing-account'}}]);
  assert.deepEqual(navigations,['https://provider.example/authorize']);
});

test('native reconnect replaces credentials on the same account instead of creating another', async () => {
  const page = await setup([Response.json({id:'existing-account'})]);
  const finished = [];
  page.controller.setupFinished = id => finished.push(id);
  await page.repair('existing-account',{secret:'replacement-secret'});
  assert.deepEqual(page.calls,[{path:'/api/connections/existing-account/reconnect',method:'POST',data:{secret:'replacement-secret'}}]);
  assert.deepEqual(finished,['existing-account']);
});

test('failed repair stays on setup and does not recreate dependent access', async () => {
  const page = await setup([Response.json({error:'The credential could not be replaced.'},{status:503})]);
  let finished = false;
  page.controller.setupFinished = () => { finished = true; };
  await assert.rejects(page.repair('existing-account',{secret:'replacement-secret'}),/could not be replaced/);
  assert.equal(finished,false);
  assert.equal(page.calls.length,1);
});

test('the destination follows the active recipe instead of a disabled Basic URL', async () => {
  const page = await setupCreate();
  page.controller.fieldsTargets = [
    fieldSection('api-key bearer basic', page.elements.origin),
    fieldSection('api-key bearer', page.elements.secret),
    fieldSection('basic', page.elements.access_url, page.elements.username, page.elements.password),
    fieldSection('api-key bearer basic', page.elements.daily_limit, page.elements.cache_minutes),
  ];

  page.provider.value = 'basic';
  page.controller.providerChanged();
  page.elements.access_url.value = 'https://basic-user:basic-pass@basic.example.test/base';
  page.controller.basicURLChanged();
  assert.equal(page.controller.destinationHostTarget.textContent, 'basic.example.test');
  assert.equal(page.elements.origin.disabled, true);

  page.provider.value = 'bearer';
  page.controller.providerChanged();
  assert.equal(page.elements.access_url.disabled, true);
  assert.equal(page.controller.destinationTarget.hidden, true, 'a disabled Basic credential URL is not the destination');
  assert.equal(page.controller.destinationHostTarget.textContent, '');

  page.elements.origin.value = 'https://api-openai.co';
  page.controller.destinationChanged();
  assert.equal(page.controller.destinationTarget.hidden, false);
  assert.equal(page.controller.destinationHostTarget.textContent, 'api-openai.co');
});

test('editing the form after a mismatch warning requires a fresh submit', async () => {
  const page = await setupCreate([mismatchResponse(), mismatchResponse()]);
  page.provider.value = 'bearer';
  page.elements.name.value = 'Anthropic account';
  page.elements.origin.value = 'https://api-openai.co';
  page.elements.secret.value = 'sk-ant-api03-not-a-real-key';

  await page.create();
  assert.equal(page.controller.createWarningTarget.hidden, false);
  assert.match(page.controller.createWarningTextTarget.textContent, /api-openai\.co/);
  assert.equal(page.calls.length, 1);
  assert.equal(page.calls[0].data.confirm_origin_mismatch, undefined);

  page.controller.formEdited();
  assert.equal(page.controller.createWarningTarget.hidden, true);
  assert.equal(page.controller.pendingCreate, null);
  await page.confirm();
  assert.equal(page.calls.length, 1, 'a stale confirmation cannot post');

  await page.create();
  assert.equal(page.calls.length, 2);
  assert.equal(page.calls[1].data.confirm_origin_mismatch, undefined, 'the fresh submit is unconfirmed');
  assert.equal(page.controller.createWarningTarget.hidden, false);
  assert.match(page.controller.createWarningTextTarget.textContent, /api-openai\.co/);

  await page.confirm();
  assert.equal(page.calls.length, 3);
  assert.equal(page.calls[2].data.confirm_origin_mismatch, true);
  assert.deepEqual(page.finished, ['new-connection']);
});

test('a mismatch answer that arrives after an edit cannot restore the warning', async () => {
  let release;
  const page = await setupCreate([() => new Promise(resolve => {
    release = () => resolve(mismatchResponse());
  })]);
  page.provider.value = 'bearer';
  page.elements.name.value = 'Anthropic account';
  page.elements.origin.value = 'https://api-openai.co';
  page.elements.secret.value = 'sk-ant-api03-not-a-real-key';

  const creating = page.create();
  assert.equal(page.calls.length, 1);
  page.controller.formEdited();
  release();
  await creating;

  assert.equal(page.controller.createWarningTarget.hidden, true);
  assert.equal(page.controller.pendingCreate, null);
  await page.confirm();
  assert.equal(page.calls.length, 1, 'the obsolete answer never lights a confirm button');
});

test('disconnecting during a save prevents the old response from redirecting a reconnected page', async () => {
  let finish;
  const page = await setupCreate([() => new Promise(resolve => { finish = resolve; })]);
  page.provider.value = 'bearer';
  page.elements.name.value = 'Work';
  const saving = page.create();
  page.controller.disconnect();
  page.controller.connect();
  finish(Response.json({ id: 'saved-elsewhere' }));
  await assert.rejects(saving, { name: 'AbortError' });
  assert.deepEqual(page.finished, []);
  assert.equal(page.controller.createErrorTarget.textContent, '');
});

test('an overlong multibyte name is refused before sign-in', async () => {
  const page = await setupCreate();
  page.provider.value = 'vendor:calendar';
  page.elements.name.value = '日'.repeat(34);
  await page.create();
  assert.match(page.controller.createErrorTarget.textContent, /shorter account name/);
  assert.deepEqual(page.calls, []);
});

test('a suggestion handoff follows account setup and grant but is absent in the directory', async () => {
  const page = await setup();
  const handoff = '1b1782ec-d288-4b68-b322-ac1ca7a53c27';
  page.window.location.href += '?provider=vendor%3Acalendar&handoff=' + handoff;
  page.controller.setupFinished('work');
  assert.equal(new URL(page.window.location.href).searchParams.get('handoff'), handoff);
  await page.grant({ connection: 'work' });
  assert.equal(new URL(page.window.location.href).searchParams.get('handoff'), handoff);
  page.window.location.href = 'https://app.example.test/connections?artifact=connected-app';
  await page.grant({ connection: 'home' });
  assert.equal(new URL(page.window.location.href).searchParams.has('handoff'), false);
});

test('a blocked provider window asks for popup permission on Jigsmith', async () => {
  const page = await setupCreate();
  page.window.open = () => null;
  page.provider.value = 'vendor:calendar';
  page.elements.name.value = 'Work';
  await page.create();
  assert.equal(page.controller.createErrorTarget.textContent, 'Allow popups for Jigsmith, then try again.');
  assert.equal(page.calls.length, 0);
});

test('a setup page sends the original suggestion ID before opening the provider', async () => {
  for (const recipe of ['github', 'vendor:calendar']) {
    const page = await setupCreate([Response.json({ error: 'This suggestion is no longer available.' }, { status: 409 })]);
    let closed = false;
    page.window.open = () => ({ close() { closed = true; } });
    page.controller.requestIdValue = 'reviewed-suggestion';
    page.provider.value = recipe;
    page.elements.name.value = 'Work';
    await page.create();
    assert.equal(page.calls.length, 1);
    assert.equal(page.calls[0].data.request_id, 'reviewed-suggestion');
    assert.equal(page.calls[0].data.artifact_id, 'connected-app');
    assert.equal(closed, recipe !== 'github');
    assert.match(page.controller.createErrorTarget.textContent, /no longer available/);
    assert.deepEqual(page.finished, []);
  }
});

test('artifact review preserves its setup through sign-in and links only on explicit confirmation', async () => {
  const page = await setup();
  const review = { id: 'setup-1', provider: 'calendar', revision: 'current-settings' };
  const home = '/artifacts/connected-app?review_access=setup-1';
  Object.assign(page.controller, {
    reviewIdValue: review.id, reviewProviderValue: review.provider,
    reviewRevisionValue: review.revision, reviewUrlValue: home,
    returnUrlValue: '/connections?artifact=connected-app&setup=setup-1&provider=calendar',
  });
  page.window.location.href += '?handoff=another-conversation&return_to=https://outside.example.test';
  page.controller.setupFinished('work');
  const approval = new URL(page.window.location.href);
  assert.equal(approval.pathname, '/connections');
  assert.equal(approval.searchParams.get('connection'), 'work');
  assert.equal(approval.searchParams.get('setup'), review.id);
  assert.equal(approval.searchParams.has('handoff'), false);
  assert.equal(page.calls.length, 0);
  await page.grant({ connection: 'work' });
  assert.deepEqual(page.calls.map(call => call.data), [{ connection_id: 'work', review }]);
  assert.equal(page.window.location.href, home);
});

test('managed reconnect pauses after sign-in and requires an explicit choice for this account', async () => {
  for (const confirm of [true, false]) {
    const review = '/connections?reconnect=old&replace=decision';
    const applied = '/connections?connection=old&connected=1';
    const cancelled = '/artifacts/connected-app?review_access=review';
    const page = await setup([
      Response.json({ session_id: 'private-session', url: 'https://provider.example/authorize' }),
      Response.json({ status: 'review_replacement', return_url: review }),
      Response.json(confirm ? { status: 'connected', return_url: applied } : { status: 'cancelled' }),
    ]);
    let closed = false;
    page.window.open = () => ({ location: { replace() {} }, close() { closed = true; } });
    await page.reconnect({ connectionId: 'old', connectionKind: 'vendor', provider: 'team', connectionName: 'Work' });
    assert.equal(closed, true);
    assert.equal(page.window.location.href, review);
    assert.equal(page.calls.length, 2);
    assert.equal(page.calls[1].path, '/api/connections/vendor/complete');
    await page.controller.replace({ currentTarget: {
      dataset: { connectionId: 'old', replacement: 'decision', confirm: String(confirm) }, href: cancelled,
    } });
    assert.deepEqual(page.calls[2], {
      path: '/api/connections/old/reconnect', method: 'POST', data: { replacement: 'decision', confirm },
    });
    assert.equal(page.window.location.href, confirm ? applied : cancelled);
  }
});
