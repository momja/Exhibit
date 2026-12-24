/* Source/widget conflicts must preserve the visible editor and its read token.
 * The successful retry uses the returned token, never a newer head's token. */
import {test} from 'node:test';
import assert from 'node:assert/strict';
import path from 'node:path';
import {fileURLToPath} from 'node:url';
import {loadPageScript, recordingApi} from './testdom.mjs';
const script = path.join(path.dirname(fileURLToPath(import.meta.url)), '../../internal/api/assets/gallery/edit.js');

async function load(responses, widgetBody = '<b>my tile</b>') {
 const api = recordingApi(responses);
 const timers = [];
 const page = loadPageScript([], {
  TOKEN:'', READ_ONLY:false, ID:'art-1', INITIAL_SOURCE_FOOTPRINT:[],
  allowlist:[], unapproved:[], blocked:[],
  downloadsApproved:false, clipboardApproved:false, linksApproved:false,
  cameraApproved:false, microphoneApproved:false, geolocationApproved:false, inferenceApproved:false, networkUnrestricted:false, agentStatePrivate:false,
  apiFetch:api.apiFetch, confirm:()=>true,
  CustomEvent:class {constructor(type) {this.type=type;}},
  // Navigation must wait until both documents have been saved.
  setTimeout:callback=>timers.push(callback),
  // Clearing a timer removes its callback, as the browser's does: the
  // recovery module's bounded-read timer is scheduled and cleared on
  // every decided read, and must not read as a leaked timer.
  clearTimeout:id=>{ if(id) timers.splice(id-1,1); }
 }, {
  title:{value:'Draft title'},
  body:{value:'<p>my source</p>', dataset:{revision:'source-v1'}},
  'widget-src':{value:widgetBody, dataset:{revision:'widget-v1'}},
  'scan-result':{style:{}}
 });
 const session = await page.loadModule(new URL('../../internal/api/assets/gallery/editor-session.js', import.meta.url).pathname);
 const module = await page.loadModule(script, ['save', 'artifactDirty', 'artifactDraft']);
 Object.assign(page.context, module, { saveEditorChanges: session.saveEditorChanges });
 // The glance row in the settings index carries one value word, kept
 // current by the widget panel wherever the saved state changes.
 const glanceValue = {textContent: ''};
 const query = page.document.querySelector;
 page.document.querySelector = sel => sel === '[data-settings-row="widget-panel"] .settings-nav-value' ? glanceValue : query.call(page.document, sel);
 const shownSummary = () => glanceValue.textContent;
 return {...page,api,timers,shownSummary};
}
const conflict = {ok:false,status:409,json:async()=>({error:'changed elsewhere'})};
const sourceSaved = {ok:true,status:200,json:async()=>({artifact:{source_revision:'source-v2'}})};
const widgetSaved = {ok:true,status:200,json:async()=>({widget_revision:'widget-v2'})};

test('the page Save persists both documents and stays in the editor', async()=>{
 let finishWidget;
 const pendingWidget = new Promise(resolve=>{finishWidget=resolve;});
 const p=await load([sourceSaved,pendingWidget]);
 p.byId('title').value='Edited title';
 p.byId('widget-src').value='<b>edited tile</b>';
 let refreshed=0;
 p.document.body.addEventListener('jigsmith:widget-saved',()=>refreshed++);
 const saving=p.context.save();
 await new Promise(resolve=>setImmediate(resolve));
 assert.equal(p.api.calls.length,2);
 assert.equal(p.api.calls[0].method,'PATCH');
 assert.equal(p.api.calls[1].method,'PUT');
 assert.equal(p.api.calls[1].path,'/api/artifacts/art-1/widget');
 assert.equal(JSON.parse(p.api.calls[1].body).body,'<b>edited tile</b>');
 assert.equal(p.timers.length,0);
 assert.equal(p.byId('widget-status').textContent,'Saving…');
 finishWidget(widgetSaved);
 await saving;
 assert.equal(refreshed,1);
 assert.equal(p.byId('widget-status').textContent,'Saved');
 assert.equal(p.byId('widget-src').dataset.revision,'widget-v2');
 assert.equal(p.shownSummary(),'Custom');
 assert.equal(p.timers.length,0);
 assert.equal(p.window.location.href,undefined);
});

test('an unchanged glance is not written during an artifact save', async()=>{
 const p=await load([sourceSaved]);
 p.byId('title').value='Edited title';
 assert.equal(await p.context.save(),true);
 assert.deepEqual(p.api.calls.map(call=>call.method),['PATCH'],'only the title ships; the clean glance is left alone');
 assert.equal(p.context.artifactDirty(),false);
 assert.equal(p.timers.length,0);
});

test('an empty default widget is left absent', async()=>{
 const p=await load([sourceSaved],' \n ');
 p.byId('title').value='Edited title';
 assert.equal(await p.context.save(),true);
 assert.equal(p.api.calls.length,1);
 assert.equal(p.context.artifactDirty(),false,'the clean result is reported by the header, not a footer line');
 assert.equal(p.timers.length,0);
});

test('Save and leave accepts whitespace typed into an empty default widget', async()=>{
 const p=await load([sourceSaved],'');
 p.byId('widget-src').value=' \n ';
 assert.equal(p.context.artifactDirty(),true);
 assert.equal(await p.context.saveEditorChanges(),true);
 assert.equal(p.context.artifactDirty(),false);
 assert.deepEqual(p.api.calls.map(call=>call.method),[],'nothing changed on the server, so no empty PATCH is sent');
});

test('the page Save creates a newly written widget', async()=>{
 const p=await load([widgetSaved],'');
 p.byId('widget-src').value='<b>new tile</b>';
 await p.context.save();
 assert.deepEqual(p.api.calls.map(call=>call.method),['PUT'],'a widget-only change sends no artifact PATCH');
 assert.equal(JSON.parse(p.api.calls[0].body).body,'<b>new tile</b>');
 assert.equal(p.byId('widget-generate-label').textContent,'Regenerate');
});

test('a source conflict preserves edits and sends no follow-up requests', async()=>{
 const p=await load([conflict]);
 p.byId('body').value='<p>edited source</p>';
 const outcome=await p.context.save();
 assert.match(outcome.message,/Copy your edits, then reload\./);
 assert.equal(p.api.calls.length,1);
 assert.equal(JSON.parse(p.api.calls[0].body).expected_source_revision,'source-v1');
 assert.equal(p.byId('body').value,'<p>edited source</p>');
 assert.equal(p.byId('body').dataset.revision,'source-v1');
 assert.equal(p.byId('title').value,'Draft title');
});

test('success remembers the source token returned for the submitted bytes', async()=>{
 const p=await load([sourceSaved,conflict]);
 p.byId('body').value='<p>edited source</p>';
 await p.context.save();
 p.byId('body').value='<p>another edit</p>';
 await p.context.save();
 assert.equal(JSON.parse(p.api.calls[1].body).expected_source_revision,'source-v2');
 assert.equal(p.byId('body').value,'<p>another edit</p>');
});

test('a widget conflict preserves its buffer and read token', async()=>{
 const p=await load([sourceSaved,conflict]);
 p.byId('title').value='Edited title';
 p.byId('widget-src').value='<b>edited tile</b>';
 const outcome=await p.context.save();
 assert.equal(outcome.area,'widget-panel');
 assert.equal(p.api.calls.length,2);
 assert.equal(JSON.parse(p.api.calls[1].body).expected_widget_revision,'widget-v1');
 assert.equal(p.byId('widget-src').value,'<b>edited tile</b>');
 assert.equal(p.byId('widget-src').dataset.revision,'widget-v1');
 assert.equal(p.byId('widget-status').textContent,'','the shared save carries the report in the header, not the local line');
 assert.match(outcome.message,/Copy your edits, then reload/,'the glance outcome carries its own reason to the session');
 assert.equal(p.timers.length,0);
});

test('a second widget save uses the first save response token', async()=>{
 const p=await load([sourceSaved,widgetSaved,conflict]);
 p.byId('title').value='Edited title';
 p.byId('widget-src').value='<b>first tile</b>';
 await p.context.save();
 p.byId('widget-src').value='<b>second tile</b>';
 await p.context.save();
 assert.equal(JSON.parse(p.api.calls[2].body).expected_widget_revision,'widget-v2');
});

test('a failed widget save preserves edits and does not navigate', async()=>{
 const p=await load([sourceSaved,{ok:false,status:500,text:async()=>'Storage unavailable'}]);
 p.byId('title').value='Edited title';
 p.byId('widget-src').value='<b>edited tile</b>';
 const outcome=await p.context.save();
 assert.match(outcome.message,/Couldn't reach Jigsmith/);
 assert.doesNotMatch(outcome.message,/Storage unavailable/, 'a raw transport phrase is never the reason');
 assert.equal(p.byId('widget-status').textContent,'','the local glance line stays empty under the shared save');
 assert.notEqual(outcome,true);
 assert.equal(p.byId('widget-src').value,'<b>edited tile</b>');
 assert.equal(p.byId('widget-src').dataset.revision,'widget-v1');
 assert.equal(p.timers.length,0);
});

test('retrying a failed widget save retains the source network approval gate', async()=>{
 const sourceWithNewOrigin={ok:true,status:200,json:async()=>({
  artifact:{source_revision:'source-v2'},
  footprint_changed:true,network_footprint:['https://new.example.com']
 })};
 const widgetUnchanged = {ok:true,status:200,json:async()=>({body:'<b>my tile</b>',widget_revision:'widget-v1'})};
 const p=await load([sourceWithNewOrigin,conflict,widgetUnchanged,widgetSaved]);
 let reviews=0;
 p.document.body.addEventListener('jigsmith:network-approval-changed',()=>reviews++);
 p.byId('body').value='<p>edited source</p>';
 p.byId('widget-src').value='<b>edited tile</b>';
 await p.context.save();
 assert.equal(p.timers.length,0);
 await p.context.save();
 assert.equal(p.byId('scan-result').style.display,'block');
 assert.equal(reviews,1,'approval markup is refreshed by htmx from the saved source');
 assert.equal(p.timers.length,0);
});

test('new network warnings require review even when the origin footprint is unchanged', async()=>{
 const p=await load([{ok:true,status:200,json:async()=>({
  artifact:{source_revision:'source-v2'},footprint_changed:false,
  network_warnings:[{code:'no_cors',message:'Opaque response'}]
 })}],'');
 let warnings=0,reviews=0;
 p.document.body.addEventListener('jigsmith:network-warnings-changed',()=>warnings++);
 p.document.body.addEventListener('jigsmith:network-approval-changed',()=>reviews++);
 // A body edit: only a save that concerned the source adopts the
 // warnings its answer carries (a title-only save answers with
 // none and must not clear a review already waiting).
 p.byId('body').value='<p>edited source</p>';
 assert.equal((await p.context.save()).pending,true);
 assert.equal(p.context.artifactDirty(),true,'warning review keeps Save and leave from navigating');
 assert.equal(warnings,1);
 assert.equal(reviews,1);
 assert.equal(p.byId('scan-result').style.display,'block');
 assert.equal(p.timers.length,0,'the warning must not disappear into an automatic navigation');
 p.window.finishEdit();
 assert.equal(p.context.artifactDirty(),false);
 assert.equal(p.byId('source-network-warnings').hidden,false);
});

test('clearing an existing widget requires explicit removal', async()=>{
 const p=await load([sourceSaved]);
 p.byId('widget-src').value='';
 const outcome=await p.context.save();
 assert.equal(p.api.calls.length,0,'no empty PATCH and no PUT are sent for a cleared glance');
 assert.match(outcome.message,/choose Restore default/);
 assert.equal(p.byId('widget-status').textContent,'');
 assert.equal(p.timers.length,0);
});

test('Save after removing a widget keeps the default tile', async()=>{
 const p=await load([{ok:true,status:204,headers:new Map([['X-Widget-Revision','widget-removed']])},sourceSaved]);
 await p.byId('widget-remove').click();
 p.byId('title').value='Edited title';
 await p.context.save();
 assert.deepEqual(p.api.calls.map(call=>call.method),['DELETE','PATCH']);
 assert.equal(p.shownSummary(),'Default');
 assert.equal(p.context.artifactDirty(),false);
});

test('a conflicting widget removal leaves the editor intact', async()=>{
 const p=await load([conflict]);
 await p.byId('widget-remove').click();
 assert.equal(p.api.calls[0].method,'DELETE');
 assert.equal(p.byId('widget-src').value,'<b>my tile</b>');
 assert.equal(p.byId('widget-src').dataset.revision,'widget-v1');
 assert.match(p.byId('widget-status').textContent,/Copy your edits, then reload/);
});

test('typing while a source save is pending keeps the later draft dirty', async()=>{
 let finishSource;
 const response = new Promise(resolve=>{finishSource=resolve;});
 const p=await load([response,widgetSaved]);
 p.byId('body').value='<p>initial edit</p>';
 const saving=p.context.save();
 p.byId('body').value='<p>typed while saving</p>';
 p.byId('title').value='A later title';
 finishSource(sourceSaved);
 await saving;
 assert.equal(p.byId('body').dataset.revision,'source-v2');
 assert.equal(p.byId('body').value,'<p>typed while saving</p>');
 assert.equal(p.byId('title').value,'A later title');
 assert.equal(p.context.artifactDirty(),true);
});

test('a successful save clears dirtiness without redirecting', async()=>{
 const p=await load([sourceSaved,widgetSaved]);
 p.byId('body').value='<p>new source</p>';
 assert.equal(p.context.artifactDirty(),true);
 assert.equal(await p.context.save(),true);
 assert.equal(p.context.artifactDirty(),false);
 assert.equal(p.window.location.href,undefined);
});

test('a source conflict leaves unsaved edits dirty', async()=>{
 const p=await load([conflict]);
 p.byId('body').value='<p>unsaved draft</p>';
 assert.notEqual(await p.context.save(),true);
 assert.equal(p.context.artifactDirty(),true);
});

test('Save and leave joins a pending save and refuses to leave with later edits', async()=>{
 let finishSource;
 const response = new Promise(resolve=>{finishSource=resolve;});
 const p=await load([response,widgetSaved]);
 p.byId('title').value='Submitted title';
 const first=p.context.saveEditorChanges();
 await new Promise(resolve=>setImmediate(resolve));
 const second=p.context.saveEditorChanges();
 assert.equal(first,second);
 assert.equal(p.api.calls.length,1);
 p.byId('body').value='<p>typed after Save</p>';
 finishSource(sourceSaved);
 assert.equal(await first,false);
 assert.equal(p.context.artifactDirty(),true);
 assert.equal(p.byId('body').value,'<p>typed after Save</p>');
});

test('changing presentation preserves the original source and widget bytes', async () => {
 const page = await load([sourceSaved]);
 const choices = page.byId('artifact-themes');
 // The server names each theme on its radio, in the page's language.
 choices.querySelector = () => ({
  dataset: {chromeLight: '#f5e8d4', chromeDark: '#190f0a'},
  getAttribute: name => name === 'aria-label' ? 'Kiln' : null,
 });
 page.document.documentElement = {dataset: {galleryTheme: 'folio'}};
 const lightMeta = {};
 const darkMeta = {};
 const querySelector = page.document.querySelector;
 page.document.querySelector = selector => {
  if (selector.includes('prefers-color-scheme: light')) return lightMeta;
  if (selector.includes('prefers-color-scheme: dark')) return darkMeta;
  return querySelector(selector);
 };
 await choices.dispatchEvent({type: 'change', target: {value: 'kiln'}});
 assert.equal(page.byId('presentation-summary-text').textContent, 'Kiln');
 await page.context.save();
 assert.deepEqual(page.api.calls.map(call => call.method), ['PATCH']);
 const patch = JSON.parse(page.api.calls[0].body);
 assert.deepEqual(patch, {look: 'kiln'});
 assert.equal(page.document.documentElement.dataset.galleryTheme, 'kiln');
 assert.equal(lightMeta.content, '#f5e8d4');
 assert.equal(darkMeta.content, '#190f0a');
 assert.equal(page.byId('body').dataset.revision, 'source-v1');
});

const lostAnswer = () => Promise.reject(new TypeError('Failed to fetch'));
const artifactGet = (body, footprint = []) => ({ ok: true, status: 200, json: async () => ({
  title: 'Draft title', body, source_revision: 'source-v2', look: '', network_footprint: footprint,
  network_allowlist: [], downloads_approved: false, clipboard_approved: false,
  links_approved: false, camera_approved: false, microphone_approved: false,
  geolocation_approved: false, inference_approved: false, network_unrestricted: false,
  agent_state_private: false,
})});

test('a lost source answer that landed is adopted from the next read, not a false conflict', async () => {
  const p = await load([lostAnswer(), artifactGet('<p>edited</p>'), {ok:true,status:200,text:async()=>'<h3 data-network-review-heading>Review</h3>'}, artifactGet('<p>edited</p>')]);
  p.byId('body').value = '<p>edited</p>';
  const first = await p.context.save();
  assert.notEqual(first, true);
  assert.match(first.message, /Couldn't reach Jigsmith to save the source/);
  const second = await p.context.save();
  assert.equal(second, true, 'the landed write is confirmed by the read');
  assert.equal(p.api.calls.filter(call => call.method === 'PATCH').length, 1, 'no second PATCH is sent');
  assert.equal(p.byId('body').dataset.revision, 'source-v2');
  assert.equal(p.byId('body').value, '<p>edited</p>');
});

test('after a lost answer, putting the old source back is still unsaved work', async () => {
  const p = await load([lostAnswer()]);
  p.byId('body').value = '<p>edited</p>';
  const first = await p.context.save();
  assert.notEqual(first, true);
  // Revert to the confirmed (pre-submit) source: the server may still
  // hold the submitted edit, so the page must not claim Saved.
  p.byId('body').value = '<p>my source</p>';
  assert.equal(p.context.artifactDirty(), true, 'reverted-to-base still differs from the submitted value');
});

test('a failed reconcile read stops with unreachable and keeps the unknown state', async () => {
  const unavailable = { ok: false, status: 503, json: async () => ({ error: 'down' }) };
  const p = await load([lostAnswer(), unavailable, artifactGet('<p>edited</p>'), {ok:true,status:200,text:async()=>'<h3 data-network-review-heading>Review</h3>'}]);
  p.byId('body').value = '<p>edited</p>';
  assert.notEqual(await p.context.save(), true);
  const stopped = await p.context.save();
  assert.notEqual(stopped, true, 'a failed read must not fall through to a blind PATCH');
  assert.match(stopped.message, /Couldn't reach Jigsmith to save the source/);
  assert.deepEqual(p.api.calls.map(call => call.method), ['PATCH', 'GET'], 'no second PATCH was sent');
  // The unknown state survived: the next read can still settle it.
  assert.equal(await p.context.save(), true);
  assert.equal(p.byId('body').dataset.revision, 'source-v2');
});

test('an unchanged field moved by someone else does not block a landed save', async () => {
  const otherTitle = artifactGet('<p>edited</p>');
  const origJson = otherTitle.json;
  otherTitle.json = async () => ({ ...(await origJson()), title: 'Someone else' });
  const p = await load([lostAnswer(), otherTitle, {ok:true,status:200,text:async()=>'<h3 data-network-review-heading>Review</h3>'}, artifactGet('<p>edited</p>')]);
  p.byId('body').value = '<p>edited</p>';
  assert.notEqual(await p.context.save(), true);
  const second = await p.context.save();
  assert.equal(second, true, 'the title was never ours to conflict over');
  assert.equal(p.byId('title').value, 'Someone else', "the untouched title adopts the other writer's value as base");
  assert.equal(p.context.artifactDirty(), false);
});

test('a landed source with a new site goes through the shared success path into review', async () => {
  const siteBody = '<p><script src="https://new.example.com/x.js"></script>edited</p>';
  const p = await load([lostAnswer(), artifactGet(siteBody, ['https://new.example.com'])]);
  p.byId('body').value = siteBody;
  assert.notEqual(await p.context.save(), true);
  let savedEvents = 0;
  p.document.body.addEventListener('jigsmith:artifact-saved', () => savedEvents++);
  const second = await p.context.save();
  assert.equal(second.pending, true, 'the landed new site is offered for review, not silently saved');
  assert.equal(second.kind, 'review');
  assert.equal(savedEvents, 1, 'the artifact-saved event fires so Home read-back and refreshes run');
});

test('a truncated successful source answer is unsettled, not adopted from the draft', async () => {
  const truncated = { ok: true, status: 200, json: async () => { throw new SyntaxError('Unexpected end of JSON input'); } };
  const p = await load([truncated, artifactGet('<p>edited</p>')]);
  p.byId('body').value = '<p>edited</p>';
  const first = await p.context.save();
  assert.notEqual(first, true, 'a success naming no revision confirms nothing');
  assert.match(first.message, /Couldn't reach Jigsmith to save the source/);
  assert.equal(p.byId('body').dataset.revision, 'source-v1', 'the last known revision stays');
  assert.equal(p.context.artifactDirty(), true);
  assert.equal(await p.context.save(), true, 'the next read decides it');
  assert.equal(p.api.calls.filter(call => call.method === 'PATCH').length, 1, 'no second PATCH is sent');
  assert.equal(p.byId('body').dataset.revision, 'source-v2');
});

test('a reconciled permission grant is confirmed, not sent a second time', async () => {
  const landedCamera = artifactGet('<p>my source</p>');
  const origJson = landedCamera.json;
  landedCamera.json = async () => ({ ...(await origJson()), camera_approved: true });
  const p = await load([lostAnswer(), landedCamera]);
  await p.byId('cam-select').dispatchEvent({ type: 'change', target: { checked: true } });
  assert.notEqual(await p.context.save(), true);
  assert.deepEqual(JSON.parse(p.api.calls[0].body), { camera_approved: true, expected_source_revision: 'source-v1' });
  assert.equal(await p.context.save(), true);
  assert.equal(p.api.calls.filter(call => call.method === 'PATCH').length, 1,
    'the read confirmed the grant, so no second PATCH can restore a later revocation');
  assert.equal(p.api.calls[1].path, '/api/artifacts/art-1',
    'a recovery that does not involve the source reads metadata only, not ?body=true');
  assert.equal(p.context.artifactDirty(), false);
});

test('a landed allowlist adopts the server spelling, not the submitted one', async () => {
  const landedAllowlist = artifactGet('<p>my source</p>');
  const origJson = landedAllowlist.json;
  landedAllowlist.json = async () => ({ ...(await origJson()), network_allowlist: ['https://cdn.example.com'] });
  const p = await load([lostAnswer(), landedAllowlist]);
  p.byId('al-add-input').value = 'https://CDN.example.com/';
  await p.byId('al-add-btn').click();
  assert.notEqual(await p.context.save(), true);
  assert.equal(await p.context.save(), true);
  assert.equal(p.api.calls.filter(call => call.method === 'PATCH').length, 1,
    'the normalised spelling is the base; it does not ship again as a change');
  assert.deepEqual(Array.from(p.context.artifactDraft().allowlist), ['https://cdn.example.com']);
  assert.equal(p.context.artifactDirty(), false);
});

test('a lost glance answer that landed is confirmed by the next read, with the new revision', async () => {
  const widgetGet = { ok: true, status: 200, json: async () => ({ body: '<b>edited tile</b>', widget_revision: 'widget-v2' }) };
  const p = await load([lostAnswer(), widgetGet]);
  p.byId('widget-src').value = '<b>edited tile</b>';
  const first = await p.context.save();
  assert.notEqual(first, true, 'the lost glance write is unsettled');
  assert.equal(first.area, 'widget-panel');
  // Putting the old glance back does not make the page clean while the
  // server may hold the submitted one.
  p.byId('widget-src').value = '<b>my tile</b>';
  assert.equal(p.context.artifactDirty(), true);
  p.byId('widget-src').value = '<b>edited tile</b>';
  assert.equal(await p.context.save(), true, 'the read confirms the submitted glance landed');
  assert.deepEqual(p.api.calls.map(call => call.method), ['PUT', 'GET'], 'no second PUT is sent');
  assert.equal(p.byId('widget-src').dataset.revision, 'widget-v2');
  assert.equal(p.context.artifactDirty(), false);
});

test('a glance success naming no revision is unsettled, not adopted from the buffer', async () => {
  const truncated = { ok: true, status: 200, json: async () => { throw new SyntaxError('Unexpected end'); } };
  const widgetGet = { ok: true, status: 200, json: async () => ({ body: '<b>edited tile</b>', widget_revision: 'widget-v2' }) };
  const p = await load([truncated, widgetGet]);
  p.byId('widget-src').value = '<b>edited tile</b>';
  const first = await p.context.save();
  assert.notEqual(first, true);
  assert.equal(p.byId('widget-src').dataset.revision, 'widget-v1', 'no revision was adopted from an unreadable answer');
  assert.equal(await p.context.save(), true);
  assert.deepEqual(p.api.calls.map(call => call.method), ['PUT', 'GET'], 'the read, not a resend, confirms it');
  assert.equal(p.byId('widget-src').dataset.revision, 'widget-v2');
});

test('a permission-only save carries the source revision and a mismatch saves nothing', async () => {
  const p = await load([conflict]);
  await p.byId('cam-select').dispatchEvent({ type: 'change', target: { checked: true } });
  const outcome = await p.context.save();
  assert.deepEqual(JSON.parse(p.api.calls[0].body), { camera_approved: true, expected_source_revision: 'source-v1' },
    'widening permissions is fenced by the reviewed source revision');
  assert.equal(outcome.message, 'The code changed since you opened this page. Reload, then set permissions again.');
  assert.equal(outcome.area, 'security-panel', 'a permissions-only conflict stays in Permissions');
  assert.equal(p.context.artifactDraft().cameraApproved, true, 'the draft grant stays on screen');
  assert.equal(p.context.artifactDirty(), true, 'nothing was saved');
});

test('a 409 carrying a source edit keeps the source message and area', async () => {
  const p = await load([conflict]);
  await p.byId('cam-select').dispatchEvent({ type: 'change', target: { checked: true } });
  p.byId('body').value = '<p>my edited source</p>';
  const outcome = await p.context.save();
  assert.equal(outcome.message, 'The source changed elsewhere. Copy your edits, then reload.');
  assert.equal(outcome.area, 'source-panel');
  assert.equal(p.context.artifactDirty(), true, 'nothing was saved');
});

test('a title-only save sends no source revision', async () => {
  const p = await load([sourceSaved]);
  p.byId('title').value = 'Edited title';
  assert.equal(await p.context.save(), true);
  assert.deepEqual(Object.keys(JSON.parse(p.api.calls[0].body)), ['title']);
});

test('a lost permission save is not approved for a source the owner never saw', async () => {
  const p = await load([lostAnswer(), artifactGet('<p>their source</p>'), conflict]);
  await p.byId('dl-select').dispatchEvent({ type: 'change', target: { checked: true } });
  assert.notEqual(await p.context.save(), true, 'the first answer never arrived');
  const outcome = await p.context.save();
  assert.equal(outcome.message, 'The code changed since you opened this page. Reload, then set permissions again.');
  const resent = JSON.parse(p.api.calls.filter(call => call.method === 'PATCH')[1].body);
  assert.equal(resent.expected_source_revision, 'source-v1', 'fenced by the source on screen, not the one just fetched');
  assert.equal(p.context.artifactDirty(), true);
});

test('source typed after a lost title save cannot overwrite another writer', async () => {
  const p = await load([lostAnswer(), artifactGet('<p>their source</p>'), conflict]);
  p.byId('title').value = 'My title';
  assert.notEqual(await p.context.save(), true);
  p.byId('body').value = '<p>typed later</p>';
  assert.notEqual(await p.context.save(), true);
  const resent = JSON.parse(p.api.calls.filter(call => call.method === 'PATCH')[1].body);
  assert.equal(resent.body, '<p>typed later</p>');
  assert.equal(resent.expected_source_revision, 'source-v1');
});

test('a permission answer naming no artifact is unreadable, then decided by the next read', async () => {
  const landedCamera = artifactGet('<p>my source</p>');
  const origJson = landedCamera.json;
  landedCamera.json = async () => ({ ...(await origJson()), camera_approved: true });
  const p = await load([{ ok: true, status: 200, json: async () => ({}) }, landedCamera]);
  await p.byId('cam-select').dispatchEvent({ type: 'change', target: { checked: true } });
  const first = await p.context.save();
  assert.notEqual(first, true, 'a 200 naming no artifact confirms nothing');
  assert.match(first.message, /Couldn't reach Jigsmith to save permissions/);
  assert.equal(JSON.parse(p.api.calls[0].body).expected_source_revision, 'source-v1');
  assert.equal(p.context.artifactDirty(), true);
  assert.equal(await p.context.save(), true, 'the read confirms the landed grant though the source revision moved');
  assert.equal(p.api.calls.filter(call => call.method === 'PATCH').length, 1, 'no second PATCH is sent');
  assert.equal(p.context.artifactDirty(), false);
});

for (const cleared of ['', ' \n ']) {
  test(`clearing the source during a recovery read (${JSON.stringify(cleared)} cleared) sends no empty-body PATCH`, async () => {
    let releaseGet;
    const heldGet = new Promise(resolve => { releaseGet = resolve; });
    const p = await load([
      { ok: false, status: 503, json: async () => ({ error: 'down' }) },
      heldGet,
    ]);
    p.byId('title').value = 'Edited title';
    assert.notEqual(await p.context.save(), true, 'the title save is unsettled');
    const saving = p.context.save();
    while (p.api.calls.length < 2) await new Promise(resolve => setImmediate(resolve));
    p.byId('body').value = cleared;
    releaseGet(artifactGet('<p>my source</p>'));
    const outcome = await saving;
    assert.notEqual(outcome, true);
    assert.match(outcome.message, /HTML source cannot be empty/);
    assert.deepEqual(p.api.calls.map(call => call.method), ['PATCH', 'GET'],
      'the draft actually submitted is validated, so the empty body never ships as a no-op');
    assert.equal(p.context.artifactDirty(), true);
  });
}

test('an unmarked 504 glance answer never shows the proxy phrase', async () => {
  const p = await load([{ ok: false, status: 504, statusText: 'Gateway Timeout', json: async () => ({ error: 'proxy wording' }) }]);
  p.byId('widget-src').value = '<b>edited tile</b>';
  const outcome = await p.context.save();
  assert.match(outcome.message, /Couldn't reach Jigsmith\. Try again\./);
  assert.doesNotMatch(outcome.message, /Gateway Timeout|proxy wording/);
  assert.equal(p.context.artifactDirty(), true, 'the write is unsettled, kept for the next read');
});

test('a marked 503 glance answer carries the server sentence', async () => {
  const marked = { ok: false, status: 503, statusText: 'Service Unavailable',
    headers: { get: name => name.toLowerCase() === 'x-jigsmith-error' ? 'true' : null },
    json: async () => ({ error: 'The store is down.' }) };
  const p = await load([marked]);
  p.byId('widget-src').value = '<b>edited tile</b>';
  const outcome = await p.context.save();
  assert.equal(outcome.message, 'The store is down.');
});

const widgetGone = { ok: false, status: 404, json: async () => ({ body: '', widget_revision: 'widget-v2' }) };

test('a landed lost Restore default never republishes the discarded glance draft', async () => {
  const p = await load([lostAnswer(), sourceSaved, widgetGone]);
  p.byId('widget-src').value = '<b>discarded draft</b>';
  let changed = 0;
  p.document.body.addEventListener('jigsmith:editor-changed', () => { changed++; });
  await p.byId('widget-remove').click();
  assert.ok(changed >= 1, 'the unresolved removal is announced to the editor session');
  p.byId('title').value = 'Edited title';
  assert.equal(await p.context.save(), true);
  assert.deepEqual(p.api.calls.map(call => call.method), ['DELETE', 'PATCH', 'GET'],
    'recovery confirms the deletion and sends no PUT of the discarded draft');
  assert.equal(p.byId('widget-src').value, '', 'the buffer confirmed as discarded is cleared');
  assert.equal(p.context.artifactDirty(), false);
});

test('a Restore default that never arrived is not a conflict with the discarded draft', async () => {
  const stillThere = { ok: true, status: 200, json: async () => ({ body: '<b>my tile</b>', widget_revision: 'widget-v1' }) };
  const p = await load([lostAnswer(), stillThere, widgetSaved]);
  p.byId('widget-src').value = '<b>draft</b>';
  await p.byId('widget-remove').click();
  assert.equal(await p.context.save(), true, 'the server still holds the saved tile, so nobody else changed it');
  assert.deepEqual(p.api.calls.map(call => call.method), ['DELETE', 'GET', 'PUT']);
});

test('text typed after confirming Restore default survives its landed recovery', async () => {
  const p = await load([lostAnswer(), sourceSaved, widgetGone, widgetSaved]);
  p.byId('widget-src').value = '<b>discarded draft</b>';
  await p.byId('widget-remove').click();
  p.byId('widget-src').value = '<b>typed after</b>';
  p.byId('title').value = 'Edited title';
  assert.equal(await p.context.save(), true);
  const put = p.api.calls.find(call => call.method === 'PUT');
  assert.equal(JSON.parse(put.body).body, '<b>typed after</b>', 'only the newer typing is saved');
  assert.equal(p.byId('widget-src').value, '<b>typed after</b>');
});

test('a confirmed removal clears the outstanding recovery record', async () => {
  const removed = { ok: true, status: 204, headers: new Map([['X-Widget-Revision', 'widget-v2']]) };
  const p = await load([lostAnswer(), removed, sourceSaved]);
  await p.byId('widget-remove').click();
  await p.byId('widget-remove').click();
  p.byId('title').value = 'Edited title';
  assert.equal(await p.context.save(), true);
  assert.deepEqual(p.api.calls.map(call => call.method), ['DELETE', 'DELETE', 'PATCH'],
    'no recovery read is left to decide after a confirmed removal');
});

test('an unmarked 503 Restore default answer reads as unreachable, never the proxy phrase', async () => {
  const down = { ok: false, status: 503, statusText: 'Service Unavailable', json: async () => ({ error: 'proxy wording' }) };
  const p = await load([down]);
  let changed = 0;
  p.document.body.addEventListener('jigsmith:editor-changed', () => { changed++; });
  await p.byId('widget-remove').click();
  assert.equal(p.byId('widget-status').textContent, "Couldn't reach Jigsmith. Try again.");
  assert.ok(changed >= 1, 'the unresolved removal is announced to the editor session');
});

test('a lost glance write the server never received saves again against the read revision', async () => {
  const widgetGet = { ok: true, status: 200, json: async () => ({ body: '<b>my tile</b>', widget_revision: 'widget-v1' }) };
  const p = await load([lostAnswer(), widgetGet, widgetSaved]);
  p.byId('widget-src').value = '<b>edited tile</b>';
  assert.notEqual(await p.context.save(), true);
  assert.equal(await p.context.save(), true);
  assert.deepEqual(p.api.calls.map(call => call.method), ['PUT', 'GET', 'PUT']);
  assert.equal(JSON.parse(p.api.calls[2].body).expected_widget_revision, 'widget-v1');
  assert.equal(p.context.artifactDirty(), false);
});
