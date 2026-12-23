import { test } from 'node:test';
import assert from 'node:assert/strict';
import { differsFromAny, reconcileUnknown } from './unknown-outcome.js';

test('a read matching the submitted value means the lost write landed', () => {
  assert.equal(reconcileUnknown({ base: 'off', submitted: 'on', server: 'on' }), 'landed');
});

test('a read matching the base means the lost write never landed', () => {
  assert.equal(reconcileUnknown({ base: 'off', submitted: 'on', server: 'off' }), 'not-landed');
});

test('a read matching neither is a real conflict', () => {
  assert.equal(reconcileUnknown({ base: 'off', submitted: 'on', server: 'other' }), 'conflict');
});

test('on screen is unsaved while it differs from base or from submitted', () => {
  // The lost-approval untick: back at base, but not at what was submitted.
  assert.equal(differsFromAny('off', ['off', 'on']), true);
  assert.equal(differsFromAny('on', ['off', 'on']), true);
  assert.equal(differsFromAny('on', ['on', 'on']), false);
});

test('the caller equality decides, so objects reconcile by value', () => {
  const same = (a, b) => a.modify === b.modify && a.grants.join() === b.grants.join();
  const base = { modify: false, grants: [] };
  const submitted = { modify: true, grants: [] };
  assert.equal(reconcileUnknown({ base, submitted, server: { modify: true, grants: [] } }, same), 'landed');
  assert.equal(differsFromAny({ modify: false, grants: [] }, [base, submitted], same), true);
});
