// Pure math, curve spline, crop geometry, and filter/sort helpers for Photos UI.
// Shared by Web Components in the browser and Node unit tests.

export function clamp(v, lo, hi) {
  return v < lo ? lo : v > hi ? hi : v;
}

// normalizeCurvePoints mirrors Go's imgedit.normalizeCurvePoints.
export function normalizeCurvePoints(points) {
  if (!Array.isArray(points) || points.length === 0) {
    return [[0, 0], [1, 1]];
  }
  const cp = points.map((p) => [clamp(Number(p[0]) || 0, 0, 1), clamp(Number(p[1]) || 0, 0, 1)]);
  cp.sort((a, b) => a[0] - b[0]);

  const dedup = [];
  for (const p of cp) {
    if (dedup.length > 0 && p[0] - dedup[dedup.length - 1][0] < 1e-4) {
      dedup[dedup.length - 1] = p;
      continue;
    }
    dedup.push(p);
  }
  if (dedup.length === 0) return [[0, 0], [1, 1]];
  if (dedup[0][0] > 0) dedup.unshift([0, dedup[0][1]]);
  if (dedup[dedup.length - 1][0] < 1) dedup.push([1, dedup[dedup.length - 1][1]]);
  return dedup;
}

// buildMonotonicSpline mirrors Go's Fritsch-Carlson cubic Hermite spline.
export function buildMonotonicSpline(pts) {
  const n = pts.length;
  if (n === 1) {
    const y = pts[0][1];
    return () => y;
  }
  if (n === 2) {
    const [x0, y0] = pts[0];
    const [x1, y1] = pts[1];
    const dx = x1 - x0;
    return (x) => {
      if (dx <= 0) return y0;
      const t = clamp((x - x0) / dx, 0, 1);
      return y0 + t * (y1 - y0);
    };
  }

  const dx = new Array(n - 1);
  const dy = new Array(n - 1);
  const sec = new Array(n - 1);
  for (let i = 0; i < n - 1; i++) {
    dx[i] = pts[i + 1][0] - pts[i][0];
    dy[i] = pts[i + 1][1] - pts[i][1];
    sec[i] = dx[i] > 0 ? dy[i] / dx[i] : 0;
  }

  const m = new Array(n);
  m[0] = sec[0];
  m[n - 1] = sec[n - 2];
  for (let i = 1; i < n - 1; i++) {
    m[i] = sec[i - 1] * sec[i] <= 0 ? 0 : 0.5 * (sec[i - 1] + sec[i]);
  }
  for (let i = 0; i < n - 1; i++) {
    if (Math.abs(sec[i]) < 1e-12) {
      m[i] = 0;
      m[i + 1] = 0;
      continue;
    }
    const a = m[i] / sec[i];
    const b = m[i + 1] / sec[i];
    const hypot = Math.hypot(a, b);
    if (hypot > 3.0) {
      const tau = 3.0 / hypot;
      m[i] = tau * a * sec[i];
      m[i + 1] = tau * b * sec[i];
    }
  }

  return (x) => {
    if (x <= pts[0][0]) return pts[0][1];
    if (x >= pts[n - 1][0]) return pts[n - 1][1];
    let lo = 0;
    let hi = n - 2;
    let idx = n - 2;
    while (lo <= hi) {
      const mid = (lo + hi) >> 1;
      if (pts[mid + 1][0] >= x) {
        idx = mid;
        hi = mid - 1;
      } else {
        lo = mid + 1;
      }
    }
    const h = dx[idx];
    if (h <= 0) return pts[idx][1];
    const t = (x - pts[idx][0]) / h;
    const t2 = t * t;
    const t3 = t2 * t;
    const h00 = 2 * t3 - 3 * t2 + 1;
    const h10 = t3 - 2 * t2 + t;
    const h01 = -2 * t3 + 3 * t2;
    const h11 = t3 - t2;
    return h00 * pts[idx][1] + h10 * h * m[idx] + h01 * pts[idx + 1][1] + h11 * h * m[idx + 1];
  };
}

// buildToneLUT returns { lut: Uint8Array(256), isIdentity: boolean } matching Go's BuildToneLUT.
export function buildToneLUT(brightness = 0, contrast = 0, points = null) {
  const pts = normalizeCurvePoints(points);
  const curveIdentity =
    pts.length === 2 && pts[0][0] === 0 && pts[0][1] === 0 && pts[1][0] === 1 && pts[1][1] === 1;
  const lut = new Uint8Array(256);
  if (curveIdentity && Math.abs(brightness) < 1e-6 && Math.abs(contrast) < 1e-6) {
    for (let i = 0; i < 256; i++) lut[i] = i;
    return { lut, isIdentity: true };
  }

  const evalSpline = buildMonotonicSpline(pts);
  const c = clamp(contrast, -0.95, 0.95);
  const cFactor = (1.0 + c) / (1.0 - c);

  for (let i = 0; i < 256; i++) {
    const x = i / 255.0;
    let y = evalSpline(x);
    if (Math.abs(brightness) >= 1e-6) {
      const gamma = Math.pow(2.0, -brightness * 1.25);
      y = 0.8 * Math.pow(clamp(y, 0, 1), gamma) + 0.2 * (y + brightness * 0.5);
    }
    if (Math.abs(c) >= 1e-6) {
      y = (y - 0.5) * cFactor + 0.5;
    }
    lut[i] = clamp(Math.round(clamp(y, 0, 1) * 255.0), 0, 255);
  }
  return { lut, isIdentity: false };
}

// horizonAngleDeltaFromLine returns the clockwise rotation delta (in degrees) needed to level
// a user-drawn line (x1,y1)->(x2,y2). If the drawn line is closer to vertical (>45 deg),
// it aligns it to true vertical instead!
export function horizonAngleDeltaFromLine(x1, y1, x2, y2) {
  let dx = x2 - x1;
  let dy = y2 - y1;
  if (Math.hypot(dx, dy) < 3) return 0;

  if (Math.abs(dx) >= Math.abs(dy)) {
    // Near-horizontal guide: normalize left-to-right so dx >= 0.
    if (dx < 0) {
      dx = -dx;
      dy = -dy;
    }
    // Line tilted down-right has dy > 0 (+angle), so rotate counter-clockwise (-angle) to level it.
    const lineDeg = (Math.atan2(dy, dx) * 180) / Math.PI;
    return -lineDeg;
  } else {
    // Near-vertical guide: normalize top-to-bottom so dy >= 0.
    if (dy < 0) {
      dx = -dx;
      dy = -dy;
    }
    // If top-to-bottom leans right (dx > 0), rotating clockwise (+angle) brings bottom left?
    // Wait: clockwise rotation of (0, +1) gives (-sin, +cos), moving bottom-left.
    // A vector (dx > 0, dy > 0) is tilted counter-clockwise from (0,1), so rotating clockwise (+atan2(dx, dy)) makes x'=0!
    const vertTiltDeg = (Math.atan2(dx, dy) * 180) / Math.PI;
    return vertTiltDeg;
  }
}

// maxInscribedCrop mirrors Go's MaxInscribedCrop: largest centered crop (preserving original aspect)
// inside a W x H image rotated by angleDeg.
export function maxInscribedCrop(w, h, angleDeg) {
  if (w <= 0 || h <= 0 || Math.abs(angleDeg) < 1e-6) {
    return { x: 0, y: 0, w: 1, h: 1 };
  }
  const theta = (Math.abs(angleDeg) * Math.PI) / 180.0;
  const sinA = Math.sin(theta);
  const cosA = Math.cos(theta);
  const s1 = w / (w * cosA + h * sinA);
  const s2 = h / (w * sinA + h * cosA);
  const s = Math.min(1, s1, s2);
  return {
    x: 0.5 * (1 - s),
    y: 0.5 * (1 - s),
    w: s,
    h: s,
  };
}

// isCropInsideRotated checks if all 4 corners of normalized crop {x,y,w,h} in screen frame
// map strictly inside [0, imgW] x [0, imgH] of the source image rotated clockwise by angleDeg.
export function isCropInsideRotated(crop, imgW, imgH, angleDeg, eps = 1e-4) {
  const theta = (angleDeg * Math.PI) / 180.0;
  const cosT = Math.cos(theta);
  const sinT = Math.sin(theta);
  const cx = imgW * 0.5;
  const cy = imgH * 0.5;

  const x0 = crop.x * imgW;
  const y0 = crop.y * imgH;
  const x1 = (crop.x + crop.w) * imgW;
  const y1 = (crop.y + crop.h) * imgH;

  const corners = [
    [x0, y0],
    [x1, y0],
    [x1, y1],
    [x0, y1],
  ];
  for (const [px, py] of corners) {
    const dx = px - cx;
    const dy = py - cy;
    const sx = cx + dx * cosT + dy * sinT;
    const sy = cy - dx * sinT + dy * cosT;
    if (sx < -eps || sx > imgW + eps || sy < -eps || sy > imgH + eps) {
      return false;
    }
  }
  return true;
}

// constrainCrop ensures crop {x,y,w,h} fits inside the rotated W x H image (scaling around crop center
// and translating toward image center if needed), while optionally enforcing targetAspect (pixel W/H).
export function constrainCrop(crop, imgW, imgH, angleDeg, targetAspect = null) {
  let wPx = clamp(crop.w * imgW, 16, imgW * 1.4);
  let hPx = clamp(crop.h * imgH, 16, imgH * 1.4);

  if (targetAspect && targetAspect > 0) {
    if (wPx / hPx > targetAspect) {
      wPx = hPx * targetAspect;
    } else {
      hPx = wPx / targetAspect;
    }
  }

  let centerX = (crop.x + crop.w * 0.5) * imgW;
  let centerY = (crop.y + crop.h * 0.5) * imgH;

  const theta = (angleDeg * Math.PI) / 180.0;
  const cosT = Math.cos(theta);
  const sinT = Math.sin(theta);
  const absCos = Math.abs(cosT);
  const absSin = Math.abs(sinT);

  // Half-extents of the crop box when projected onto the source image's axes:
  // In source coordinates relative to image center (imgW/2, imgH/2):
  // |scx| + (wPx/2)*|cosT| + (hPx/2)*|sinT| <= imgW/2
  // |scy| + (wPx/2)*|sinT| + (hPx/2)*|cosT| <= imgH/2
  const reqHalfX = 0.5 * wPx * absCos + 0.5 * hPx * absSin;
  const reqHalfY = 0.5 * wPx * absSin + 0.5 * hPx * absCos;

  let scale = 1.0;
  if (reqHalfX > imgW * 0.5) {
    scale = Math.min(scale, (imgW * 0.5) / reqHalfX);
  }
  if (reqHalfY > imgH * 0.5) {
    scale = Math.min(scale, (imgH * 0.5) / reqHalfY);
  }
  if (scale < 1.0) {
    wPx *= scale;
    hPx *= scale;
  }

  const finalHalfX = 0.5 * wPx * absCos + 0.5 * hPx * absSin;
  const finalHalfY = 0.5 * wPx * absSin + 0.5 * hPx * absCos;
  const maxSrcOffsetX = Math.max(0, imgW * 0.5 - finalHalfX);
  const maxSrcOffsetY = Math.max(0, imgH * 0.5 - finalHalfY);

  // Transform crop center offset into source axes, clamp there, and rotate back!
  const dScreenX = centerX - imgW * 0.5;
  const dScreenY = centerY - imgH * 0.5;
  const dSrcX = clamp(dScreenX * cosT + dScreenY * sinT, -maxSrcOffsetX, maxSrcOffsetX);
  const dSrcY = clamp(-dScreenX * sinT + dScreenY * cosT, -maxSrcOffsetY, maxSrcOffsetY);

  centerX = imgW * 0.5 + dSrcX * cosT - dSrcY * sinT;
  centerY = imgH * 0.5 + dSrcX * sinT + dSrcY * cosT;

  return {
    x: (centerX - wPx * 0.5) / imgW,
    y: (centerY - hPx * 0.5) / imgH,
    w: wPx / imgW,
    h: hPx / imgH,
  };
}

export function hasAnyAlbumTag(p) {
  return (p.tags || []).some((t) => t.startsWith('Album|'));
}

// extractAlbumSummaries returns sorted album descriptors [{ fullTag, name, count, coverPhoto, latestTs, minYm, maxYm }]
// sorted newest-first by latestTs.
export function extractAlbumSummaries(photos) {
  const map = new Map();
  for (const p of photos) {
    for (const t of p.tags || []) {
      if (!t.startsWith('Album|')) continue;
      let entry = map.get(t);
      if (!entry) {
        entry = {
          fullTag: t,
          name: t.slice('Album|'.length) || t,
          count: 0,
          coverPhoto: p,
          latestTs: p.ts || 0,
          minYm: p.ym && p.ym !== 'undated' ? p.ym : '',
          maxYm: p.ym && p.ym !== 'undated' ? p.ym : '',
        };
        map.set(t, entry);
      }
      entry.count++;
      const ts = p.ts || 0;
      if (ts > entry.latestTs) entry.latestTs = ts;
      if (p.ym && p.ym !== 'undated') {
        if (!entry.minYm || p.ym < entry.minYm) entry.minYm = p.ym;
        if (!entry.maxYm || p.ym > entry.maxYm) entry.maxYm = p.ym;
      }
      // Cover preference: highest rating, then newest timestamp
      const curR = entry.coverPhoto.rating || 0;
      const newR = p.rating || 0;
      if (newR > curR || (newR === curR && ts > (entry.coverPhoto.ts || 0))) {
        entry.coverPhoto = p;
      }
    }
  }
  const list = Array.from(map.values());
  list.sort((a, b) => (b.latestTs !== a.latestTs ? b.latestTs - a.latestTs : a.name.localeCompare(b.name)));
  return list;
}

// filterPhotos parses VI `/` filter queries like:
//   "stars:>=4 tag:Highlight -tag:Info orig 2023-07 beach"
// When opts.activeAlbum is set, only photos in that album are included.
// Otherwise when opts.hideAlbumPhotos is true (and query doesn't explicitly search album:/tag:/in:all),
// photos belonging to any Album|* tag are hidden from the main timeline.
export function filterPhotos(photos, rawQuery, opts = {}) {
  const q = (rawQuery || '').trim();
  const { hideAlbumPhotos = false, activeAlbum = null } = opts;

  let base = photos;
  if (activeAlbum) {
    base = base.filter((p) => (p.tags || []).includes(activeAlbum));
  } else if (hideAlbumPhotos) {
    const qLower = q.toLowerCase();
    const explicitAlbumOrAll =
      /\b(?:in:all|album:|tag:)/i.test(qLower);
    if (!explicitAlbumOrAll) {
      base = base.filter((p) => !hasAnyAlbumTag(p));
    }
  }

  if (!q) return base;

  const tokens = q.match(/(?:[^\s"]+|"[^"]*")+/g) || [];
  const predicates = [];

  for (let tok of tokens) {
    let neg = false;
    if (tok.startsWith('-') && tok.length > 1) {
      neg = true;
      tok = tok.slice(1);
    }
    const unquote = (s) => s.replace(/^"|"$/g, '').toLowerCase();
    const lower = unquote(tok);
    if (lower === 'in:all') continue;

    let fn = null;
    if (lower === 'orig' || lower === 'edited' || lower === 'has:orig') {
      fn = (p) => Boolean(p.hasOrig);
    } else if (lower === 'untagged') {
      fn = (p) => !p.tags || p.tags.length === 0;
    } else if (lower === 'unstarred') {
      fn = (p) => !p.rating || p.rating === 0;
    } else if (lower === 'gps' || lower === 'has:gps') {
      fn = (p) => Boolean(p.hasGps);
    } else if (lower === 'commented' || lower === 'has:desc') {
      fn = (p) => Boolean(p.desc);
    } else if (/^(?:stars?|r|rating):([<>]=?|=)?(-?\d)$/.test(lower)) {
      const m = lower.match(/^(?:stars?|r|rating):([<>]=?|=)?(-?\d)$/);
      const op = m[1] || '=';
      const val = Number(m[2]);
      fn = (p) => {
        const r = p.rating || 0;
        if (op === '>=') return r >= val;
        if (op === '>') return r > val;
        if (op === '<=') return r <= val;
        if (op === '<') return r < val;
        return r === val;
      };
    } else if (lower.startsWith('tag:')) {
      const needle = lower.slice(4);
      fn = (p) => (p.tags || []).some((t) => t.toLowerCase().includes(needle));
    } else if (lower.startsWith('album:')) {
      const needle = lower.slice(6);
      fn = (p) =>
        (p.tags || []).some(
          (t) => t.toLowerCase().startsWith('album|') && t.toLowerCase().includes(needle),
        );
    } else {
      fn = (p) => {
        if (p.rel.toLowerCase().includes(lower)) return true;
        if (p.date && p.date.toLowerCase().includes(lower)) return true;
        if (p.cam && p.cam.toLowerCase().includes(lower)) return true;
        if (p.desc && p.desc.toLowerCase().includes(lower)) return true;
        if (p.aiDesc && p.aiDesc.toLowerCase().includes(lower)) return true;
        if ((p.tags || []).some((t) => t.toLowerCase().includes(lower))) return true;
        return false;
      };
    }

    predicates.push(neg ? (p) => !fn(p) : fn);
  }

  return base.filter((p) => predicates.every((pred) => pred(p)));
}

// groupAndSortPhotos returns { flat: PhotoItem[], sections: [{ title, count, items, startIndex }] }
// supporting sortMode: 'time-desc' | 'time-asc' | 'tag' | 'rating-desc'.
export function groupAndSortPhotos(photos, sortMode = 'time-desc', includeAITagsInGrouping = false) {
  const list = photos.slice();

  if (sortMode === 'time-asc') {
    list.sort((a, b) => (a.ts !== b.ts ? a.ts - b.ts : a.rel.localeCompare(b.rel)));
    return buildLinearSections(list, (p) => p.ym || 'undated');
  }

  if (sortMode === 'rating-desc') {
    list.sort((a, b) => {
      const ra = a.rating || 0;
      const rb = b.rating || 0;
      if (ra !== rb) return rb - ra;
      return b.ts - a.ts;
    });
    return buildLinearSections(list, (p) => {
      const r = p.rating || 0;
      if (r > 0) return '★'.repeat(r) + ` (${r} Star${r > 1 ? 's' : ''})`;
      if (r < 0) return 'Rejected';
      return 'Unrated';
    });
  }

  if (sortMode === 'tag') {
    // Group by primary user/album tag (or all non-AI tags, falling back to AI tags if opted in).
    // A photo with multiple user tags appears under its highest-priority group (Album|* first, then user tag)
    // so keyboard flat navigation indexes remain 1-to-1 with photos!
    const primaryTagOf = (p) => {
      const tags = p.tags || [];
      const album = tags.find((t) => t.startsWith('Album|'));
      if (album) return album;
      const userTag = tags.find((t) => !t.startsWith('AI|'));
      if (userTag) return userTag;
      if (includeAITagsInGrouping && tags.length > 0) return tags[0];
      return '(Untagged)';
    };

    const buckets = new Map();
    for (const p of list) {
      const g = primaryTagOf(p);
      if (!buckets.has(g)) buckets.set(g, []);
      buckets.get(g).push(p);
    }
    const keys = Array.from(buckets.keys()).sort((a, b) => {
      if (a === '(Untagged)') return 1;
      if (b === '(Untagged)') return -1;
      const aAlb = a.startsWith('Album|');
      const bAlb = b.startsWith('Album|');
      if (aAlb !== bAlb) return aAlb ? -1 : 1;
      return a.localeCompare(b);
    });

    const flat = [];
    const sections = [];
    for (const k of keys) {
      const items = buckets.get(k);
      items.sort((a, b) => b.ts - a.ts);
      sections.push({
        title: k,
        count: items.length,
        startIndex: flat.length,
        items,
      });
      for (const it of items) flat.push(it);
    }
    return { flat, sections };
  }

  // Default: 'time-desc'
  list.sort((a, b) => (a.ts !== b.ts ? b.ts - a.ts : a.rel.localeCompare(b.rel)));
  return buildLinearSections(list, (p) => p.ym || 'undated');
}

function buildLinearSections(sortedList, keyFn) {
  const sections = [];
  let cur = null;
  for (let i = 0; i < sortedList.length; i++) {
    const p = sortedList[i];
    const title = keyFn(p);
    if (!cur || cur.title !== title) {
      cur = { title, count: 0, startIndex: i, items: [] };
      sections.push(cur);
    }
    cur.items.push(p);
    cur.count++;
  }
  return { flat: sortedList, sections };
}
