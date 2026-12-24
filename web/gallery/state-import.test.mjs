import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { loadPageScript } from './testdom.mjs';

const assets = new URL('../../internal/api/assets/gallery/', import.meta.url);
const settle = () => new Promise(resolve => setTimeout(resolve, 0));

function deferred() {
  let resolve, reject;
  const promise = new Promise((yes, no) => { resolve = yes; reject = no; });
  return { promise, resolve, reject };
}

async function inspector(apiFetch, unprotected = false) {
  const page = loadPageScript(fileURLToPath(new URL('state-api.js', assets)), {
    ID: 'artifact-1', TITLE: 'Demo', Event, CustomEvent, confirm: () => true, apiFetch,
  });
  if (unprotected) {
    // The fake DOM creates elements on lookup, so the protected marker
    // would always exist; report it absent for editable rendering.
    page.document.getElementById = id => id === 'action-protected' ? null : page.byId(id);
  }
  const create = page.document.createElement;
  page.document.createElement = tag => {
    const element = create(tag);
    element.append = (...children) => element.children.push(...children);
    element.prepend = (...children) => element.children.unshift(...children);
    const attributes = new Map();
    element.setAttribute = (name, value) => attributes.set(name, String(value));
    element.getAttribute = name => attributes.get(name) ?? null;
    element.removeAttribute = name => attributes.delete(name);
    // Class/tag descendant queries over the fake tree, enough for the
    // restructure callbacks that locate a record inside its collection.
    const simple = (node, part) => {
      const [tag, ...classes] = part.split('.');
      if (tag && node.id !== tag && node.tagName?.toLowerCase() !== tag.toLowerCase()) return false;
      return classes.every(c => (node.className || '').split(' ').includes(c));
    };
    element.querySelectorAll = sel => {
      const found = [];
      const walk = (node, chain) => {
        for (const child of node.children || []) {
          const next = [...chain, child];
          for (const part of sel.split(',').map(s => s.trim().split(/\s+/))) {
            let at = 0;
            for (const entry of next) if (at < part.length && simple(entry, part[at])) at++;
            if (at === part.length && simple(child, part[part.length - 1])) { found.push(child); break; }
          }
          walk(child, next);
        }
      };
      walk(element, [element]);
      return found;
    };
    element.querySelector = sel => element.querySelectorAll(sel)[0] ?? null;
    element.replaceWith = replacement => {
      const parent = element.parent;
      if (!parent) return;
      const at = parent.children.indexOf(element);
      if (at >= 0) parent.children[at] = replacement;
      replacement.parent = parent;
      element.parent = null;
    };
    return element;
  };
  await page.loadModule(fileURLToPath(new URL('state.js', assets)));
  await page.loadModule(fileURLToPath(new URL('storage-import.js', assets)));
  await page.document.body.dispatchEvent({ type: 'jigsmith:section-shown', detail: { id: 'state-panel' } });
  await settle();
  page.add = async key => {
    page.byId('state-add-key').value = key;
    page.byId('state-add-type').value = 'string';
    await page.byId('state-add-btn').click();
  };
  page.upload = () => {
    page.byId('state-import-file').files = [new Blob(['{"imported":"new"}'])];
    return page.byId('state-import-file').dispatchEvent({ type: 'change' });
  };
  return page;
}

test('a pending multi-key save finishes before a state import can start', async () => {
  let data = {}, writes = 0;
  const firstWrite = deferred(), calls = [];
  const page = await inspector(async (url, options = {}) => {
    calls.push(options.method);
    if (url.endsWith('/import')) {
      data = JSON.parse(await options.body.text());
      return new Response(null, { status: 204 });
    }
    if (options.method === 'GET') return Response.json(data);
    const { key, value } = JSON.parse(options.body);
    data[key] = value;
    if (++writes === 1) return firstWrite.promise;
    return new Response(null, { status: 204 });
  });
  await page.add('a');
  await page.add('b');
  const saving = page.byId('state-save').click();
  assert.equal(page.byId('state-controls').disabled, true);
  await page.upload();
  assert.equal(calls.includes('POST'), false, 'an upload cannot overlap the captured save loop');
  firstWrite.resolve(new Response(null, { status: 204 }));
  await saving;
  assert.equal(page.byId('state-controls').disabled, false);
  await page.upload();
  assert.deepEqual(data, { imported: 'new' });
  assert.deepEqual(calls, ['GET', 'PUT', 'PUT', 'POST', 'GET']);
});

test('state import blocks saves and erasure until its inspector refresh completes', async () => {
  const imported = deferred(), refresh = deferred(), calls = [];
  let reads = 0;
  const page = await inspector(async (url, options = {}) => {
    calls.push(options.method);
    if (options.method === 'POST') return imported.promise;
    if (options.method === 'GET') return ++reads === 1 ? Response.json({}) : refresh.promise;
    throw new Error('old state must not be written');
  });
  await page.add('old');
  const uploading = page.upload();
  await page.byId('state-save').click();
  await page.byId('state-erase').click();
  imported.resolve(new Response(null, { status: 204 }));
  await settle();
  assert.equal(page.byId('state-controls').disabled, true, 'the gate includes the refresh GET');
  await page.byId('state-save').click();
  refresh.resolve(Response.json({ imported: 'new' }));
  await uploading;
  assert.equal(page.byId('state-controls').disabled, false);
  assert.deepEqual(calls, ['GET', 'POST', 'GET']);
  assert.deepEqual(page.byId('state-rows').children.map(row => row.dataset.key), ['imported']);
});

test('a failed post-import refresh cannot leave old drafts available for saving', async () => {
  let reads = 0;
  const calls = [];
  const page = await inspector(async (url, options = {}) => {
    calls.push(options.method);
    if (options.method === 'POST') return new Response(null, { status: 204 });
    if (options.method === 'GET' && ++reads === 1) return Response.json({});
    throw new Error('refresh offline');
  });
  await page.add('old-draft');
  await page.upload();
  assert.match(page.byId('state-status').textContent, /Couldn't load saved data\. Try again\./, 'a raw fetch error never reaches the status line');
  assert.equal(page.byId('state-controls').disabled, false);
  assert.deepEqual(page.byId('state-rows').children, []);
  await page.byId('state-save').click();
  assert.deepEqual(calls, ['GET', 'POST', 'GET']);
});

for (const olderRead of ['response', 'JSON body', 'network error', 'HTTP error']) {
  test('import refresh ignores an obsolete ' + olderRead, async () => {
    const old = deferred();
    const imported = deferred();
    let calls = 0;
    const page = loadPageScript(fileURLToPath(new URL('state-api.js', assets)), {
      ID: 'artifact-1',
      apiFetch: () => (++calls === 1 ? old.promise : imported.promise),
    });
    const createElement = page.document.createElement;
    page.document.createElement = tag => {
      const element = createElement(tag);
      element.append = (...children) => element.children.push(...children);
    element.prepend = (...children) => element.children.unshift(...children);
    const attributes = new Map();
    element.setAttribute = (name, value) => attributes.set(name, String(value));
    element.getAttribute = name => attributes.get(name) ?? null;
    element.removeAttribute = name => attributes.delete(name);
      return element;
    };
    await page.loadModule(fileURLToPath(new URL('state.js', assets)));
    await page.document.body.dispatchEvent({ type: 'jigsmith:section-shown', detail: { id: 'state-panel' } });
    let finishOld;
    if (olderRead === 'JSON body') {
      const body = deferred();
      old.resolve({ ok: true, json: () => body.promise });
      finishOld = () => body.resolve({ obsolete: 'old' });
      await settle();
    } else {
      finishOld = () => {
        if (olderRead === 'network error') old.reject(new Error('old failure'));
        else old.resolve(olderRead === 'HTTP error' ? new Response(null, { status: 500 }) : Response.json({ obsolete: 'old' }));
      };
    }
    const refresh = page.document.body.dispatchEvent({ type: 'jigsmith:state-imported' });
    imported.resolve(Response.json({ imported: 'new' }));
    await refresh;
    const keys = () => page.byId('state-rows').children.map(row => row.dataset.key);
    assert.deepEqual(keys(), ['imported']);
    finishOld();
    await settle();
    assert.deepEqual(keys(), ['imported']);
    assert.equal(page.byId('state-status').textContent, '');
    assert.equal(page.byId('state-summary-text').textContent, '1 key');
    assert.equal(calls, 2);
  });
}

test('a status with nothing unsaved behind it is still shown, never hidden in the save bar', async () => {
  const page = await inspector(async (url, options = {}) => {
    if (options.method === 'GET') return Response.json({});
    return new Response(null, { status: 204 });
  });
  // No key named: the status lives in the always-rendered bar, not in a
  // container that collapses while nothing is dirty.
  await page.add('');
  assert.match(page.byId('state-status').textContent, /Give the new key a name/);
  assert.equal(page.byId('state-savebar').hidden, false);
  // A duplicate name says so in the same visible place.
  await page.add('taken');
  await page.add('taken');
  assert.match(page.byId('state-status').textContent, /already exists/);
  assert.equal(page.byId('state-savebar').hidden, false);
  // And a completed save's "Saved" stays readable after the edits clear.
  await page.byId('state-save').click();
  assert.match(page.byId('state-status').textContent, /Saved/);
  assert.equal(page.byId('state-savebar').hidden, false);
});

test('a failed first read disables Add key until Retry succeeds', async () => {
  let reads = 0;
  const page = await inspector(async (url, options = {}) => {
    if (options.method === 'GET' && ++reads === 1) return new Response('offline', { status: 503 });
    if (options.method === 'GET') return Response.json({ serverkey: '1' });
    throw new Error('unexpected write');
  });
  assert.equal(page.byId('state-add-btn').disabled, true, 'no adding before the first read lands');
  assert.equal(page.byId('state-retry').hidden, false, 'the failure offers an explicit Retry');
  await page.add('localkey');
  assert.deepEqual(page.byId('state-rows').children.map(row => row.dataset.key), [], 'nothing was added locally');
  await page.byId('state-retry').click();
  await settle();
  assert.equal(page.byId('state-add-btn').disabled, false);
  assert.equal(page.byId('state-retry').hidden, true);
  assert.deepEqual(page.byId('state-rows').children.map(row => row.dataset.key), ['serverkey']);
});

test('records with duplicate titles get distinct identities and positioned names', async () => {
  const page = await inspector(async (url, options = {}) => {
    if (options.method === 'GET') return Response.json({
      items: JSON.stringify([{ title: 'Same', n: 1 }, { title: 'Same', n: 2 }]),
    });
    throw new Error('unexpected');
  }, true);
  const cards = [];
  const walk = node => {
    for (const child of node.children || []) {
      if ((child.className || '').split(' ').includes('state-record')) cards.push(child);
      walk(child);
    }
  };
  walk(page.byId('state-rows'));
  assert.equal(cards.length, 2);
  assert.notEqual(cards[0].dataset.recordId, cards[1].dataset.recordId, 'identity is the record, not its caption');
  const toggles = cards.map(card => {
    let found = null;
    const find = node => {
      for (const child of node.children || []) {
        if ((child.className || '').split(' ').includes('state-record-toggle')) found = child;
        find(child);
      }
    };
    find(card);
    return found;
  });
  assert.match(toggles[0].getAttribute('aria-label') || '', /Same \(1\)/);
  assert.match(toggles[1].getAttribute('aria-label') || '', /Same \(2\)/);
});

test('the routine unsaved status is marked live-only; real results are not', async () => {
  const page = await inspector(async (url, options = {}) => {
    if (options.method === 'GET') return Response.json({});
    return new Response(null, { status: 204 });
  });
  await page.add('a');
  assert.equal(page.byId('state-status').dataset.routine, 'true');
  await page.byId('state-save').click();
  await settle();
  assert.equal(page.byId('state-status').dataset.routine, 'false');
});

test('undoing a staged deletion recomputes dirtiness instead of leaving an empty unsaved bar', async () => {
  const page = await inspector(async (url, options = {}) => {
    if (options.method === 'GET') return Response.json({ keep: '"v"' });
    return new Response(null, { status: 204 });
  }, true);
  const findByClass = (root, cls) => {
    let found = null;
    const walk = node => {
      for (const child of node.children || []) {
        if ((child.className || '').split(' ').includes(cls)) found = child;
        walk(child);
      }
    };
    walk(root);
    return found;
  };
  const del = findByClass(page.byId('state-rows'), 'btn') && [...page.byId('state-rows').children].length ? null : null;
  // Stage the deletion through the row's delete button, then undo it.
  let deleteButton = null;
  const walkAll = node => {
    for (const child of node.children || []) {
      if (child.getAttribute?.('aria-label') === 'Delete key keep') deleteButton = child;
      walkAll(child);
    }
  };
  walkAll(page.byId('state-rows'));
  assert.ok(deleteButton, 'the delete control exists');
  await deleteButton.click();
  assert.match(page.byId('state-status').textContent, /Unsaved changes/);
  const undo = findByClass(page.byId('state-rows'), 'state-undo');
  assert.ok(undo, 'the staged row offers Undo');
  await undo.click();
  assert.equal(page.byId('state-status').textContent, '', 'nothing is outstanding after the undo');
  assert.equal(page.byId('state-savebar').hidden, true, 'the floating bar goes away with the dirtiness');
});

test('editing a record title refreshes collision labels of its siblings', async () => {
  const page = await inspector(async (url, options = {}) => {
    if (options.method === 'GET') return Response.json({
      items: JSON.stringify([{ title: 'Same', n: 1 }, { title: 'Same', n: 2 }]),
    });
    throw new Error('unexpected');
  }, true);
  const cards = [];
  const walk = node => {
    for (const child of node.children || []) {
      if ((child.className || '').split(' ').includes('state-record')) cards.push(child);
      walk(child);
    }
  };
  walk(page.byId('state-rows'));
  const findIn = (root, pred) => {
    let found = null;
    const search = node => {
      for (const child of node.children || []) {
        if (!found && pred(child)) found = child;
        search(child);
      }
    };
    search(root);
    return found;
  };
  const toggleOf = card => findIn(card, n => (n.className || '').split(' ').includes('state-record-toggle'));
  assert.match(toggleOf(cards[1]).getAttribute('aria-label') || '', /Same \(2\)/);
  const titleInput = findIn(cards[0], n => n.id === 'input');
  titleInput.value = 'Unique';
  await titleInput.dispatchEvent({ type: 'input' });
  assert.equal(toggleOf(cards[1]).getAttribute('aria-label'), null,
    'the sibling label drops its position once the collision is gone');
  assert.equal(toggleOf(cards[0]).getAttribute('aria-label'), null);
});

test('adding a record focuses the new record in its own collection, not a sibling one', async () => {
  const page = await inspector(async (url, options = {}) => {
    if (options.method === 'GET') return Response.json({
      obj: JSON.stringify({ a: [{ title: 'A' }], b: [{ title: 'B' }] }),
    });
    throw new Error('unexpected');
  }, true);
  const addButtons = [];
  const walk = node => {
    for (const child of node.children || []) {
      if ((child.className || '').split(' ').includes('state-inline-add')) addButtons.push(child);
      walk(child);
    }
  };
  walk(page.byId('state-rows'));
  assert.ok(addButtons.length >= 2, 'both collections offer Add record');
  await addButtons[0].click(); // collection a's button, first in the row
  // The fake DOM tracks focus per element rather than on the document.
  let active = null;
  const findFocused = node => {
    for (const child of node.children || []) {
      if (child.focused) active = child;
      findFocused(child);
    }
  };
  findFocused(page.byId('state-rows'));
  assert.ok(active, 'focus landed somewhere');
  assert.equal(active.value, '', 'focus is in the blank new record, not in B');
  const pathTo = (node, target, trail) => {
    if (node === target) return trail;
    for (const child of node.children || []) {
      const hit = pathTo(child, target, [...trail, child]);
      if (hit) return hit;
    }
    return null;
  };
  const path = pathTo(page.byId('state-rows'), active, []);
  const card = path.find(n => (n.className || '').split(' ').includes('state-record'));
  assert.ok(card, 'focus is inside a record');
  assert.notEqual(card.dataset.recordTitle, 'B', 'the sibling collection did not steal the new record');
});

function deleteButtonFor(page, key) {
  let found = null;
  const walk = node => {
    for (const child of node.children || []) {
      if (child.getAttribute?.('aria-label') === 'Delete key ' + key) found = child;
      walk(child);
    }
  };
  walk(page.byId('state-rows'));
  return found;
}

test('deleting a newly added key drops it without a server round-trip', async () => {
  const calls = [];
  const page = await inspector(async (url, options = {}) => {
    calls.push(options.method);
    if (options.method === 'GET') return Response.json({});
    return new Response(null, { status: 204 });
  }, true);
  await page.add('fresh');
  const del = deleteButtonFor(page, 'fresh');
  assert.ok(del, 'the new key offers Delete');
  await del.click();
  assert.equal(page.byId('state-rows').children.some(row => row.dataset.key === 'fresh'), false,
    'a key that was never written is dropped outright, with nothing to undo');
  assert.deepEqual(calls, ['GET'], 'no deletion was sent for a key the server never held');
});

test('a committed import resets recovery records from before the import', async () => {
  let data = {};
  let puts = 0;
  const page = await inspector(async (url, options = {}) => {
    if (url.endsWith('/import')) {
      data = JSON.parse(await options.body.text());
      return new Response(null, { status: 204 });
    }
    if (options.method === 'GET') return Response.json({ ...data });
    const { key, value } = JSON.parse(options.body);
    if (++puts === 1) return Response.json({ error: 'down' }, { status: 503 });
    data[key] = value;
    return new Response(null, { status: 204 });
  }, true);
  await page.add('k');
  await page.byId('state-save').click();
  assert.match(page.byId('state-status').textContent, /Couldn't save "k"/, 'the first write is unsettled');
  page.byId('state-import-file').files = [new Blob([JSON.stringify({ k: '"imported"' })])];
  await page.byId('state-import-file').dispatchEvent({ type: 'change' });
  assert.deepEqual(page.byId('state-rows').children.map(row => row.dataset.key), ['k']);
  await page.add('other');
  await page.byId('state-save').click();
  assert.match(page.byId('state-status').textContent, /Saved/, 'no pre-import record conflicts with the imported value');
  assert.equal(data.k, '"imported"', 'the imported value stands');
  assert.equal(data.other, '', 'the unrelated later key is written');
});

test('a landed deletion followed by a failed write renders and saves again', async () => {
  const data = { gone: '"g"' };
  let puts = 0;
  const page = await inspector(async (url, options = {}) => {
    if (options.method === 'GET') return Response.json({ ...data });
    if (options.method === 'DELETE') { delete data.gone; return new Response(null, { status: 204 }); }
    const { key, value } = JSON.parse(options.body);
    if (++puts === 1) return Response.json({ error: 'down' }, { status: 503 });
    data[key] = value;
    return new Response(null, { status: 204 });
  }, true);
  await page.add('fresh');
  const del = deleteButtonFor(page, 'gone');
  assert.ok(del, 'the saved key offers Delete');
  await del.click();
  await page.byId('state-save').click();
  assert.equal(data.gone, undefined, 'the deletion landed');
  assert.equal(data.fresh, undefined, 'the failed write did not land');
  assert.match(page.byId('state-status').textContent, /Couldn't save "fresh"/,
    'the remaining draft renders and its failure is named');
  await page.byId('state-save').click();
  assert.match(page.byId('state-status').textContent, /Saved/);
  assert.equal(data.fresh, '', 'the retry writes the surviving draft');
  assert.deepEqual(page.byId('state-rows').children.map(row => row.dataset.key), ['fresh']);
});

function buttonWithClass(page, cls) {
  let found = null;
  const walk = node => {
    if ((node.className || '').split(' ').includes(cls)) found = node;
    walkChildren(node);
  };
  const walkChildren = node => { for (const child of node.children || []) walk(child); };
  walk(page.byId('state-rows'));
  return found;
}

test('undoing a deletion the server confirmed restores the key on the next save', async () => {
  const data = { gone: '"g"' };
  let puts = 0;
  const page = await inspector(async (url, options = {}) => {
    if (options.method === 'GET') return Response.json({ ...data });
    if (options.method === 'DELETE') { delete data.gone; return new Response(null, { status: 204 }); }
    const { key, value, expected } = JSON.parse(options.body);
    if (expected?.value !== (data[key] ?? null)) return Response.json({ error: 'conflict' }, { status: 409 });
    if (++puts === 1) return Response.json({ error: 'down' }, { status: 503 });
    data[key] = value;
    return new Response(null, { status: 204 });
  }, true);
  await page.add('fresh');
  await deleteButtonFor(page, 'gone').click();
  await page.byId('state-save').click();
  assert.equal(data.gone, undefined, 'the deletion landed before the later write failed');
  const undo = buttonWithClass(page, 'state-undo');
  assert.ok(undo, 'the landed deletion still offers Undo while the draft is stranded');
  await undo.click();
  await page.byId('state-save').click();
  assert.match(page.byId('state-status').textContent, /Saved/, 'undo then save recreates the key instead of conflicting on its old value');
  assert.equal(data.gone, '"g"');
  assert.equal(data.fresh, '');
});

test('blurring a number field emptied after a valid edit restores that edit, not the first value', async () => {
  const page = await inspector(async (url, options = {}) => {
    if (options.method === 'GET') return Response.json({ n: '2' });
    return new Response(null, { status: 204 });
  }, true);
  let inp = null;
  const walk = node => {
    if (node.type === 'number') inp = node;
    for (const child of node.children || []) walk(child);
  };
  walk(page.byId('state-rows'));
  assert.ok(inp, 'the saved number renders a number field');
  inp.value = '5';
  await inp.dispatchEvent({ type: 'input' });
  inp.value = '';
  await inp.dispatchEvent({ type: 'input' });
  await inp.dispatchEvent({ type: 'blur' });
  assert.equal(inp.value, '5', 'blur restores the last valid value');
});
