/* Runs the shipped Modify classifier (modify-geometry.js) and frame resolver
 * (snippet.go) over an artifact in a browser, without a server. The ring
 * benchmark and specs/modify-ring.spec.ts share it.
 */
import { readFileSync } from 'node:fs';
import path from 'node:path';

const HOST = 'http://host.test';
export const RENDER = 'http://render.test';

export async function loadSubject(root) {
  const geometry = await import(path.resolve(root, 'web/gallery/modify-geometry.js'));
  const go = readFileSync(path.join(root, 'internal/render/snippet.go'), 'utf8');
  const template = name => go.match(new RegExp('const ' + name + ' = `([\\s\\S]*?)`'))[1];
  const drawing = 'rasterizeMark(node, finishReply, expired);';
  const capture = template('modifyCaptureTemplate').replace('%s', '1').replaceAll('%%', '%');
  if (!capture.includes(drawing)) throw new Error('The mark picture call moved; update the benchmark');
  // Pictures do not affect the choice and take most of each reply's time.
  const script = template('snippetTemplate').replace('%q', JSON.stringify(HOST))
    .replace('%s', () => capture.replace(drawing, 'reply.took = performance.now() - ringStarted; finishReply(null);').replace('function answerQuery(data) {', 'var ringStarted; function answerQuery(data) { ringStarted = performance.now();'));
  return { geometry, script };
}

// Where the renderer puts it: before the doctype it would change the layout.
function withScript(html, script) {
  const at = html.match(/<head[^>]*>/i) ?? html.match(/<!doctype[^>]*>/i);
  const end = at ? at.index + at[0].length : 0;
  return html.slice(0, end) + script + html.slice(end);
}

// The same query modify-marks.js sends for a finished stroke.
export function queryFor(geometry, points, view) {
  const stroke = geometry.strokeOf(points);
  const verdict = geometry.classifyStrokes([stroke]);
  const rect = geometry.clampRectToViewport(geometry.padRect(stroke.box, 4), view);
  if (!rect) return null;
  const query = verdict.gesture === 'point' || verdict.gesture === 'arrow'
    ? { kind: 'point', tip: verdict.tip, rect } : { kind: 'region', rect };
  if (verdict.outline) query.outline = verdict.outline;
  return { gesture: verdict.gesture, query };
}

// The host half: post each query to the frame and collect the correlated replies.
const HOST_PAGE = `<!doctype html><style>html,body{margin:0}iframe{border:0;width:100vw;height:100vh;display:block}</style>
<iframe src="${RENDER}/"></iframe><script>
window.ask = queries => new Promise(resolve => {
  const replies = new Array(queries.length); let left = queries.length;
  const take = event => {
    if (!event.data || event.data.__exSnippet !== 'modify-result') return;
    replies[event.data.requestId.slice(1)] = event.data;
    if (!--left) { removeEventListener('message', take); resolve(replies.map(reply => ({ took: reply.took, selectors: (reply.elements || []).map(e => e.selector) }))); }
  };
  addEventListener('message', take);
  queries.forEach((query, i) => frames[0].postMessage({ __exSnippet: 'modify-query', requestId: 'r' + i, query }, '*'));
});</script>`;

// Opens the artifact in a frame of a host page and returns the frame. The host
// page's ask(queries) resolves to the elements chosen for each query.
export async function openArtifact(page, subject, html) {
  await page.route('**/*', route => {
    const url = route.request().url();
    if (url === `${HOST}/`) return route.fulfill({ contentType: 'text/html', body: HOST_PAGE });
    if (url === `${RENDER}/`) return route.fulfill({ contentType: 'text/html', body: withScript(html, subject.script) });
    return route.abort();
  });
  await page.goto(`${HOST}/`);
  return page.frame({ url: `${RENDER}/` });
}
