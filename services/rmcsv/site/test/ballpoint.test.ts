import assert from 'node:assert/strict';
import { test } from 'node:test';
import { ballpointMask } from '../src/render/ballpoint.ts';

// Expected paper-unit scanlines come from the native ink.rs texture() routine.
function packed(x: number, y: number, width = 4, pressure = 25, speed = 90) {
  return { x, y, width: width * 4, pressure, speed, direction: 0 };
}

test('ballpoint tracks use the native direction at integer boundaries', () => {
  const horizontal = [packed(1, 0.5), packed(50, 0.5)];
  assert.equal(
    ballpointMask(horizontal, [4, 4], true),
    'M1 -2h49v1h-49zM0 -1h52v1h-52zM-1 0h53v1h-53zM-1 1h53v1h-53zM1 2h49v1h-49z',
  );
  const diagonal = [packed(0.5, 0.5), packed(6.5, 8.5)];
  assert.equal(
    ballpointMask(diagonal, [4, 4], true),
    'M0 -2h1v1h-1zM-1 -1h3v1h-3zM-2 0h5v1h-5zM-1 1h5v1h-5zM0 2h5v1h-5zM0 3h5v1h-5z' +
      'M1 4h5v1h-5zM2 5h5v1h-5zM3 6h4v1h-4zM3 7h5v1h-5zM4 8h5v1h-5zM5 9h3v1h-3zM6 10h1v1h-1z',
  );
  assert.equal(ballpointMask([packed(0, 0), packed(5e-7, 0)], [4, 4], true), '');
});

test('packed and float samples preserve pressure, speed and distance through a pen reversal', () => {
  const points = [
    packed(3, 0.5, 3, 0, 10),
    packed(55.5, 6, 10, 75, 49),
    packed(60.5, 6.5, 5, 128, 85),
    packed(80, 9.5, 2, 9, 81),
    packed(-0.5, -0.5, 3, 0, 15),
  ];
  const legacy = points.map((p) => ({
    ...p,
    width: p.width / 4,
    pressure: p.pressure / 255,
    speed: p.speed / 4,
  }));
  const widths = legacy.map((p) => p.width);
  const expected =
    'M0 -2h3v1h-3zM-2 -1h1v1h-1zM2 -1h11v1h-11zM-2 0h24v1h-24zM29 0h3v1h-3zM2 1h39v1h-39z' +
    'M51 1h7v1h-7zM6 2h45v1h-45zM56 2h3v1h-3zM12 3h48v1h-48zM22 4h41v1h-41zM32 5h35v1h-35z' +
    'M41 6h31v1h-31zM51 7h25v1h-25zM55 8h22v1h-22zM46 9h13v1h-13zM67 9h7v1h-7zM52 10h6v1h-6z';
  assert.equal(ballpointMask(points, widths, true), expected);
  assert.equal(ballpointMask(legacy, widths, false), expected);
});

test('the shared texture budget counts only the part of each scan inside the stroke bounds', () => {
  const taper = [packed(0, 0, 2), packed(10, 0, 10)];
  // Each taper allocates an 18 x 12 grid, then scans 17 x 10 cells.
  const budget = { remaining: 2 * (18 * 12 + 17 * 10) - 1 };
  assert.ok(ballpointMask(taper, [2, 10], true, budget));
  assert.equal(budget.remaining, 385);
  assert.equal(ballpointMask(taper, [2, 10], true, budget), null);
  assert.equal(budget.remaining, 169);
  assert.equal(ballpointMask(taper, [2, 10], true, budget), null);
  assert.equal(budget.remaining, 169);
  assert.ok(ballpointMask([packed(0, 0, 2), packed(1, 0, 2)], [2, 2], true, budget));
});

test('long narrow strokes retain their texture subject to the native area and path limits', () => {
  const line = [packed(0, 0, 2, 255, 10), packed(18000, 0, 2, 255, 10)];
  assert.equal(ballpointMask(line, [2, 2], true), 'M-1 -1h18002v1h-18002zM-1 0h18002v1h-18002z');
  assert.equal(ballpointMask([packed(0, 0), packed(3000, 3000)], [4, 4], true), null);
  assert.equal(ballpointMask([packed(0, 0, 8), packed(0, 110000, 8)], [8, 8], true), null);
});
