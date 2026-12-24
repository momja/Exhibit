/* The relay consent prompt echoes the revision the server showed it, so a tab
 * left open across a rollback must read it under the old header name too
 * (Exh-i55c). Drives the built controller with just enough of a page.
 */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
const built = path.join(here, '../../internal/api/assets/gallery/relay-host-controller.js');
const { default: RelayHost } = await import(pathToFileURL(built).href);

for (const header of ['X-Jigsmith-Prompt-Revision', 'X-Exhibit-Prompt-Revision']) {
  test(`allowing relay sends back the revision read from ${header}`, async () => {
    globalThis.document = { addEventListener() {}, removeEventListener() {}, getElementById: () => null };
    let sent;
    globalThis.fetch = async (url, options) => {
      if (options.method !== 'PUT') return Response.json({ allowed: false }, { headers: { [header]: '7' } });
      sent = options.headers;
      return Response.json({});
    };
    // Stimulus would supply these; the prototype is used without it.
    let asked;
    const shown = new Promise(resolve => { asked = resolve; });
    const host = Object.assign(Object.create(RelayHost.prototype), {
      active: true, generation: 0, artifactIdValue: 'a1', policyValue: 'policy', hasConsentTarget: true,
      allowTarget: {}, destinationTarget: {}, errorTarget: {},
      consentTarget: { showModal() { this.open = true; asked(); }, close() { this.open = false; } },
    });

    const consent = host.askConsent({ url: 'https://api.example.test/' }, new AbortController().signal);
    await shown;
    await host.approve();
    assert.equal(await consent, true);
    assert.equal(sent.get('X-Jigsmith-Prompt-Revision'), '7');
  });
}
