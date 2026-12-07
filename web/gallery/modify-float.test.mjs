/* The floating picture's rules (Exh-xj41), tested as the plain geometry they
 * are: corners, throws, tucking and the keyboard, with no page involved. */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  TUCK_PEEK_PX, arrowMove, floatSize, parsePlacement, placementBox, pointerVelocity,
  releaseCorner, tuckEdgeAt, tuckFraction, untuck
} from './modify-float.js';

const phone = { width: 390, height: 844 };
const area = { x: 12, y: 68, width: 366, height: 680 };

test('a phone picture is a thumbnail in the artifact\'s own proportions', () => {
  const size = floatSize({ width: 390, height: 760 }, phone, 640);
  assert.ok(size.width >= 96 && size.width <= 132, 'width ' + size.width);
  assert.ok(Math.abs(size.height / size.width - 760 / 390) < 0.02);
});

test('a wide picture fits the margin beside the reading column', () => {
  const size = floatSize({ width: 1280, height: 720 }, { width: 1280, height: 800 }, 640);
  assert.equal(size.width, (1280 - 640) / 2 - 32);
});

test('a tall artifact is narrowed rather than allowed past its height ceiling', () => {
  const size = floatSize({ width: 100, height: 1000 }, phone, 640);
  assert.ok(size.height <= 844 * 0.34 + 1);
});

test('corners sit inside the free area', () => {
  const size = { width: 100, height: 200 };
  assert.deepEqual(placementBox({ mode: 'corner', corner: 'tl' }, size, area, phone), { x: 12, y: 68, ...size });
  assert.deepEqual(placementBox({ mode: 'corner', corner: 'br' }, size, area, phone), { x: 278, y: 548, ...size });
});

test('a tucked picture leaves a sliver on its side at its height', () => {
  const size = { width: 100, height: 200 };
  const right = placementBox({ mode: 'tucked', edge: 'right', yFraction: 0.5 }, size, area, phone);
  assert.equal(right.x, 390 - TUCK_PEEK_PX);
  assert.equal(right.y, 68 + 240);
  const left = placementBox({ mode: 'tucked', edge: 'left', yFraction: 0 }, size, area, phone);
  assert.equal(left.x + left.width, TUCK_PEEK_PX);
});

test('only a release at the very edge tucks', () => {
  assert.equal(tuckEdgeAt(10, 390), 'left');
  assert.equal(tuckEdgeAt(380, 390), 'right');
  assert.equal(tuckEdgeAt(200, 390), null);
});

test('a throw carries the picture to the quadrant it is heading for', () => {
  const size = { width: 100, height: 200 };
  assert.equal(releaseCorner({ x: 60, y: 150 }, size, { x: 0, y: 0 }, area), 'tl');
  assert.equal(releaseCorner({ x: 150, y: 250 }, size, { x: 1, y: 1.5 }, area), 'br');
});

test('velocity reads the last moments and is zero after a rest', () => {
  const samples = [{ t: 0, x: 0, y: 0 }, { t: 40, x: 40, y: 0 }, { t: 80, x: 80, y: 0 }];
  assert.deepEqual(pointerVelocity(samples, 80), { x: 1, y: 0 });
  assert.deepEqual(pointerVelocity(samples, 300), { x: 0, y: 0 });
});

test('the keyboard walks the corners, tucks past a side and comes back', () => {
  let p = { mode: 'corner', corner: 'tr' };
  p = arrowMove(p, 'ArrowDown');
  assert.deepEqual(p, { mode: 'corner', corner: 'br' });
  p = arrowMove(p, 'ArrowRight');
  assert.deepEqual(p, { mode: 'tucked', edge: 'right', yFraction: 1 });
  assert.equal(arrowMove(p, 'ArrowRight'), null);
  assert.deepEqual(arrowMove(p, 'ArrowLeft'), { mode: 'corner', corner: 'br' });
  assert.equal(arrowMove({ mode: 'corner', corner: 'tl' }, 'Enter'), null);
});

test('untucking returns to the nearer corner on the same side', () => {
  assert.deepEqual(untuck({ mode: 'tucked', edge: 'left', yFraction: 0.2 }), { mode: 'corner', corner: 'tl' });
  assert.deepEqual(untuck({ mode: 'tucked', edge: 'right', yFraction: 0.9 }), { mode: 'corner', corner: 'br' });
});

test('tuckFraction keeps the height within the area', () => {
  const size = { width: 100, height: 200 };
  assert.equal(tuckFraction(0, size, area), 0);
  assert.equal(tuckFraction(9999, size, area), 1);
});

test('a stored placement is trusted only in a shape the module writes', () => {
  assert.deepEqual(parsePlacement({ mode: 'corner', corner: 'bl' }), { mode: 'corner', corner: 'bl' });
  assert.deepEqual(parsePlacement({ mode: 'corner', corner: 'xx' }), { mode: 'corner', corner: 'tr' });
  assert.deepEqual(parsePlacement({ mode: 'tucked', edge: 'left', yFraction: 4 }), { mode: 'tucked', edge: 'left', yFraction: 1 });
  assert.deepEqual(parsePlacement('nonsense'), { mode: 'corner', corner: 'tr' });
  assert.deepEqual(parsePlacement(null), { mode: 'corner', corner: 'tr' });
});
