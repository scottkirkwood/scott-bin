import test from 'node:test';
import assert from 'node:assert/strict';

import {
  buildToneLUT,
  horizonAngleDeltaFromLine,
  maxInscribedCrop,
  isCropInsideRotated,
  constrainCrop,
  extractAlbumSummaries,
  filterPhotos,
  groupAndSortPhotos,
} from './web/math.js';

test('buildToneLUT identity and monotonic spline curve', () => {
  const id = buildToneLUT(0, 0, [[0, 0], [1, 1]]);
  assert.equal(id.isIdentity, true);
  assert.equal(id.lut[0], 0);
  assert.equal(id.lut[128], 128);
  assert.equal(id.lut[255], 255);

  const lifted = buildToneLUT(0, 0, [[0, 0], [0.5, 0.75], [1, 1]]);
  assert.equal(lifted.isIdentity, false);
  assert.ok(lifted.lut[128] >= 180 && lifted.lut[128] <= 200);
  for (let i = 1; i < 256; i++) {
    assert.ok(lifted.lut[i] >= lifted.lut[i - 1], `non-monotonic at ${i}`);
  }
});

test('horizonAngleDeltaFromLine levels tilted horizons and vertical walls', () => {
  // Horizon tilted down to the right by 3 degrees -> rotate -3 degrees (CCW) to level
  const rad3 = (3 * Math.PI) / 180;
  const d1 = horizonAngleDeltaFromLine(100, 200, 100 + 300 * Math.cos(rad3), 200 + 300 * Math.sin(rad3));
  assert.ok(Math.abs(d1 - -3.0) < 0.01, `expected -3.0, got ${d1}`);

  // Drawn right-to-left gives identical leveling angle
  const d2 = horizonAngleDeltaFromLine(100 + 300 * Math.cos(rad3), 200 + 300 * Math.sin(rad3), 100, 200);
  assert.ok(Math.abs(d2 - -3.0) < 0.01, `expected -3.0, got ${d2}`);

  // Near-vertical wall leaning right (bottom shifted +dx) -> rotate +angle CW to make vertical
  const dVert = horizonAngleDeltaFromLine(200, 50, 200 + 300 * Math.sin(rad3), 50 + 300 * Math.cos(rad3));
  assert.ok(Math.abs(dVert - 3.0) < 0.01, `expected +3.0, got ${dVert}`);
});

test('constrainCrop guarantees all 4 corners stay inside rotated image', () => {
  const W = 4000;
  const H = 3000;
  for (const angle of [-18.5, -3.2, 0, 2.4, 14.0]) {
    const insc = maxInscribedCrop(W, H, angle);
    assert.equal(
      isCropInsideRotated(insc, W, H, angle, 1e-3),
      true,
      `maxInscribedCrop outside at angle=${angle}`,
    );

    // Off-center oversized crop with 16:9 aspect must be tucked inside cleanly
    const c = constrainCrop({ x: 0.4, y: 0.4, w: 0.9, h: 0.9 }, W, H, angle, 16 / 9);
    assert.equal(
      isCropInsideRotated(c, W, H, angle, 1e-3),
      true,
      `constrainCrop outside at angle=${angle}: ${JSON.stringify(c)}`,
    );
    const ratio = (c.w * W) / (c.h * H);
    assert.ok(Math.abs(ratio - 16 / 9) < 0.01, `aspect mismatch: ${ratio}`);
  }
});

test('filterPhotos and groupAndSortPhotos', () => {
  const sample = [
    { rel: '2024/07/a.jpg', ym: '2024-07', ts: 200, rating: 5, hasOrig: true, hasGps: true, tags: ['Album|Trip', 'Beach'], desc: 'Sunset', aiDesc: 'Golden ocean horizon' },
    { rel: '2023/01/b.jpg', ym: '2023-01', ts: 100, rating: 0, hasOrig: false, hasGps: false, tags: ['AI|Category|Info'], desc: '', aiDesc: 'Receipt on a wooden desk' },
    { rel: '2024/07/c.jpg', ym: '2024-07', ts: 150, rating: 4, hasOrig: false, hasGps: false, tags: ['Family'], desc: '' },
  ];

  assert.equal(filterPhotos(sample, 'stars:>=4').length, 2);
  assert.equal(filterPhotos(sample, 'unstarred').length, 1);
  assert.equal(filterPhotos(sample, 'gps').length, 1);
  assert.equal(filterPhotos(sample, 'ocean').length, 1);
  assert.equal(filterPhotos(sample, 'orig').length, 1);
  assert.equal(filterPhotos(sample, 'album:trip').length, 1);
  assert.equal(filterPhotos(sample, 'stars:>=2 -tag:Info').length, 2);

  const byTag = groupAndSortPhotos(sample, 'tag');
  assert.equal(byTag.sections[0].title, 'Album|Trip');
  assert.equal(byTag.sections[1].title, 'Family');
  assert.equal(byTag.sections[2].title, '(Untagged)');
});

test('extractAlbumSummaries and hideAlbumPhotos / activeAlbum filtering', () => {
  const sample = [
    { rel: '2024/07/a.jpg', ym: '2024-07', ts: 200, rating: 3, tags: ['Album|Hawaii'] },
    { rel: '2024/07/b.jpg', ym: '2024-07', ts: 250, rating: 5, tags: ['Album|Hawaii', 'Album|Highlights'] },
    { rel: '2024/08/c.jpg', ym: '2024-08', ts: 300, rating: 4, tags: ['Family'] },
    { rel: '2024/08/d.jpg', ym: '2024-08', ts: 100, rating: 0, tags: [] },
  ];

  const albums = extractAlbumSummaries(sample);
  assert.equal(albums.length, 2);
  assert.equal(albums[0].name, 'Hawaii');
  assert.equal(albums[0].count, 2);
  assert.equal(albums[0].coverPhoto.rel, '2024/07/b.jpg');
  assert.equal(albums[1].name, 'Highlights');
  assert.equal(albums[1].count, 1);

  // Hiding album photos leaves only loose photos (c.jpg and d.jpg)
  assert.equal(filterPhotos(sample, '', { hideAlbumPhotos: true }).length, 2);
  // Searching in:all or album: still finds album photos
  assert.equal(filterPhotos(sample, 'in:all', { hideAlbumPhotos: true }).length, 4);
  assert.equal(filterPhotos(sample, 'album:hawaii', { hideAlbumPhotos: true }).length, 2);
  // Drilling into activeAlbum shows only that album's photos
  assert.equal(filterPhotos(sample, '', { hideAlbumPhotos: true, activeAlbum: 'Album|Hawaii' }).length, 2);
});
