// Custom Web Components for Photos UI:
//   <star-rating>, <tone-curve>, <orig-card>, <tag-modal>, <vi-help>

import { clamp, normalizeCurvePoints, buildMonotonicSpline } from './math.js';

export function thumbURL(rel, v, size = 420, source = 'current') {
  const params = new URLSearchParams({
    path: rel,
    size: String(size),
    v: String(v || 0),
  });
  if (source && source !== 'current') params.set('source', source);
  return `/api/thumb?${params.toString()}`;
}

export function imageURL(rel, v, source = 'current') {
  const params = new URLSearchParams({
    path: rel,
    v: String(v || 0),
  });
  if (source && source !== 'current') params.set('source', source);
  return `/api/image?${params.toString()}`;
}

// 1. <star-rating value="3"></star-rating>
class StarRatingElement extends HTMLElement {
  constructor() {
    super();
    this._value = 0;
  }

  connectedCallback() {
    if (this.hasAttribute('value')) {
      this._value = Number(this.getAttribute('value')) || 0;
    }
    this.render();
  }

  get value() {
    return this._value;
  }

  set value(v) {
    this._value = Number(v) || 0;
    this.render();
  }

  render() {
    this.classList.add('star-rating-widget');
    this.innerHTML = '';
    for (let i = 1; i <= 5; i++) {
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'star-btn' + (i <= this._value ? ' active' : '');
      btn.textContent = i <= this._value ? '★' : '☆';
      btn.title = `${i} star${i > 1 ? 's' : ''} (click again to clear, or press ${i})`;
      btn.addEventListener('click', (e) => {
        e.stopPropagation();
        const next = this._value === i ? 0 : i;
        this._value = next;
        this.render();
        this.dispatchEvent(
          new CustomEvent('rate-change', { detail: { rating: next }, bubbles: true }),
        );
      });
      this.appendChild(btn);
    }
    const status = document.createElement('span');
    status.className = 'star-status-label' + (this._value > 0 ? ' rated' : '');
    status.textContent = this._value > 0 ? `${this._value}/5` : 'Unstarred';
    this.appendChild(status);
  }
}
customElements.define('star-rating', StarRatingElement);

// 2. <tone-curve></tone-curve>
class ToneCurveElement extends HTMLElement {
  constructor() {
    super();
    this._points = [[0, 0], [1, 1]];
    this._histogram = null; // Float32Array(256) normalized 0..1
    this._dragIdx = -1;
    this._size = 228;
  }

  connectedCallback() {
    this.classList.add('tone-curve-widget');
    this.innerHTML = `
      <div class="curve-canvas-wrap">
        <canvas width="${this._size}" height="${this._size}" class="curve-canvas"></canvas>
      </div>
      <div class="curve-presets">
        <button type="button" data-preset="linear" title="Reset curve to linear">Linear</button>
        <button type="button" data-preset="shadows" title="Lift dark shadows">Lift Shadows</button>
        <button type="button" data-preset="brighten" title="Brighten midtones">Brighten</button>
        <button type="button" data-preset="scurve" title="Gentle S-Curve contrast">S-Curve</button>
      </div>
      <div class="curve-hint">Click to add point · Drag to adjust · Right-click point to remove</div>
    `;
    this._canvas = this.querySelector('canvas');
    this._ctx = this._canvas.getContext('2d');
    this._bindEvents();
    this.draw();
  }

  get points() {
    return this._points.map((p) => [p[0], p[1]]);
  }

  set points(pts) {
    this._points = normalizeCurvePoints(pts);
    this.draw();
  }

  set histogram(hist) {
    this._histogram = hist;
    this.draw();
  }

  _bindEvents() {
    const c = this._canvas;
    const toNorm = (e) => {
      const rect = c.getBoundingClientRect();
      const x = clamp((e.clientX - rect.left) / rect.width, 0, 1);
      const y = clamp(1 - (e.clientY - rect.top) / rect.height, 0, 1);
      return [x, y];
    };

    const findNearIdx = (x, y, radiusPx = 13) => {
      const tol = radiusPx / this._size;
      let best = -1;
      let bestDist = tol;
      for (let i = 0; i < this._points.length; i++) {
        const d = Math.hypot(this._points[i][0] - x, this._points[i][1] - y);
        if (d <= bestDist) {
          bestDist = d;
          best = i;
        }
      }
      return best;
    };

    c.addEventListener('pointerdown', (e) => {
      if (e.button === 2) return;
      e.preventDefault();
      c.setPointerCapture(e.pointerId);
      const [x, y] = toNorm(e);
      let idx = findNearIdx(x, y);
      if (idx < 0) {
        this._points.push([x, y]);
        this._points.sort((a, b) => a[0] - b[0]);
        idx = findNearIdx(x, y, 25);
        this._emit();
      }
      this._dragIdx = idx;
      this.draw();
    });

    c.addEventListener('pointermove', (e) => {
      if (this._dragIdx < 0) return;
      const [x, y] = toNorm(e);
      const i = this._dragIdx;
      if (i === 0) {
        this._points[0] = [0, y];
      } else if (i === this._points.length - 1) {
        this._points[i] = [1, y];
      } else {
        const minX = this._points[i - 1][0] + 0.02;
        const maxX = this._points[i + 1][0] - 0.02;
        this._points[i] = [clamp(x, minX, maxX), y];
      }
      this.draw();
      this._emit();
    });

    const endDrag = () => {
      this._dragIdx = -1;
    };
    c.addEventListener('pointerup', endDrag);
    c.addEventListener('pointercancel', endDrag);

    const removePoint = (e) => {
      e.preventDefault();
      const [x, y] = toNorm(e);
      const idx = findNearIdx(x, y, 16);
      if (idx > 0 && idx < this._points.length - 1) {
        this._points.splice(idx, 1);
        this.draw();
        this._emit();
      }
    };
    c.addEventListener('contextmenu', removePoint);
    c.addEventListener('dblclick', removePoint);

    this.querySelectorAll('[data-preset]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const p = btn.dataset.preset;
        if (p === 'linear') {
          this._points = [[0, 0], [1, 1]];
        } else if (p === 'shadows') {
          this._points = [[0, 0], [0.22, 0.34], [0.6, 0.66], [1, 1]];
        } else if (p === 'brighten') {
          this._points = [[0, 0], [0.45, 0.58], [1, 1]];
        } else if (p === 'scurve') {
          this._points = [[0, 0], [0.25, 0.19], [0.75, 0.81], [1, 1]];
        }
        this.draw();
        this._emit();
      });
    });
  }

  _emit() {
    this.dispatchEvent(
      new CustomEvent('curve-change', {
        detail: { points: this.points },
        bubbles: true,
      }),
    );
  }

  draw() {
    if (!this._ctx) return;
    const ctx = this._ctx;
    const S = this._size;
    ctx.clearRect(0, 0, S, S);

    // Background
    ctx.fillStyle = '#111418';
    ctx.fillRect(0, 0, S, S);

    // Luminance histogram backdrop
    if (this._histogram && this._histogram.length === 256) {
      ctx.fillStyle = 'rgba(130, 155, 190, 0.22)';
      ctx.beginPath();
      ctx.moveTo(0, S);
      for (let i = 0; i < 256; i++) {
        const x = (i / 255) * S;
        const h = clamp(this._histogram[i], 0, 1) * (S * 0.82);
        ctx.lineTo(x, S - h);
      }
      ctx.lineTo(S, S);
      ctx.closePath();
      ctx.fill();
    }

    // Quarter grid lines + diagonal reference
    ctx.strokeStyle = 'rgba(255,255,255,0.08)';
    ctx.lineWidth = 1;
    for (let g = 1; g <= 3; g++) {
      const pos = (g / 4) * S;
      ctx.beginPath();
      ctx.moveTo(pos, 0);
      ctx.lineTo(pos, S);
      ctx.moveTo(0, pos);
      ctx.lineTo(S, pos);
      ctx.stroke();
    }
    ctx.strokeStyle = 'rgba(255,255,255,0.18)';
    ctx.setLineDash([4, 4]);
    ctx.beginPath();
    ctx.moveTo(0, S);
    ctx.lineTo(S, 0);
    ctx.stroke();
    ctx.setLineDash([]);

    // Monotonic spline curve
    const evalFn = buildMonotonicSpline(this._points);
    ctx.strokeStyle = '#58a6ff';
    ctx.lineWidth = 2.2;
    ctx.beginPath();
    for (let px = 0; px <= S; px++) {
      const x = px / S;
      const y = clamp(evalFn(x), 0, 1);
      const py = (1 - y) * S;
      if (px === 0) ctx.moveTo(px, py);
      else ctx.lineTo(px, py);
    }
    ctx.stroke();

    // Control points
    for (let i = 0; i < this._points.length; i++) {
      const [x, y] = this._points[i];
      const px = x * S;
      const py = (1 - y) * S;
      ctx.fillStyle = i === this._dragIdx ? '#f5b041' : '#ffffff';
      ctx.strokeStyle = '#111418';
      ctx.lineWidth = 2;
      ctx.beginPath();
      ctx.arc(px, py, 5, 0, Math.PI * 2);
      ctx.fill();
      ctx.stroke();
    }
  }
}
customElements.define('tone-curve', ToneCurveElement);

// 3. <orig-card></orig-card> — Displays the untouched original's thumbnail & actions!
class OrigCardElement extends HTMLElement {
  constructor() {
    super();
    this._photo = null;
    this._mode = 'viewer'; // 'viewer' | 'editor'
    this._comparing = false;
    this._editingFromOrig = false;
  }

  setConfig({ photo, mode = 'viewer', comparing = false, editingFromOrig = false }) {
    this._photo = photo;
    this._mode = mode;
    this._comparing = comparing;
    this._editingFromOrig = editingFromOrig;
    this.render();
  }

  render() {
    const p = this._photo;
    if (!p || !p.hasOrig) {
      this.innerHTML = '';
      this.style.display = 'none';
      return;
    }
    this.style.display = 'block';
    this.className = 'orig-vault-card';

    const origSrc = thumbURL(p.rel, p.origV || p.v, 320, 'orig');
    const origDims = p.origW && p.origH ? `${p.origW} × ${p.origH}` : 'Saved in originals/';
    const curDims = p.w && p.h ? `${p.w} × ${p.h}` : '';

    this.innerHTML = `
      <div class="orig-card-header">
        <span class="orig-badge">ORIGINAL SAVED</span>
        <span class="orig-dims">${origDims}</span>
      </div>
      <div class="orig-thumb-box" title="Untouched original in ~/Pictures/originals/${escapeHTML(p.rel)}">
        <img src="${origSrc}" alt="Original thumbnail" class="orig-thumb-img" />
      </div>
      <div class="orig-meta-sub">
        Current: ${curDims} · Hidden from Immich
      </div>
      <div class="orig-actions">
        ${
          this._mode === 'editor'
            ? `<button type="button" class="btn btn-secondary btn-sm orig-load-btn ${this._editingFromOrig ? 'active' : ''}">
                 ${this._editingFromOrig ? '✓ Editing from Original' : 'Load Original in Editor (O)'}
               </button>`
            : `<button type="button" class="btn btn-secondary btn-sm orig-compare-btn ${this._comparing ? 'active' : ''}">
                 ${this._comparing ? 'Viewing Original (p)' : 'Compare Original (p)'}
               </button>`
        }
        <button type="button" class="btn btn-danger-outline btn-sm orig-revert-btn" title="Restore untouched original back into organized/">
          Revert (U)
        </button>
      </div>
    `;

    const cmpBtn = this.querySelector('.orig-compare-btn');
    if (cmpBtn) {
      cmpBtn.addEventListener('click', () => {
        this.dispatchEvent(new CustomEvent('orig-compare-toggle', { bubbles: true }));
      });
    }
    const loadBtn = this.querySelector('.orig-load-btn');
    if (loadBtn) {
      loadBtn.addEventListener('click', () => {
        this.dispatchEvent(new CustomEvent('orig-load-editor', { bubbles: true }));
      });
    }
    const revBtn = this.querySelector('.orig-revert-btn');
    if (revBtn) {
      revBtn.addEventListener('click', () => {
        this.dispatchEvent(new CustomEvent('orig-revert', { bubbles: true }));
      });
    }
  }
}
customElements.define('orig-card', OrigCardElement);

// 4. <tag-modal></tag-modal>
class TagModalElement extends HTMLElement {
  constructor() {
    super();
    this._open = false;
    this._paths = [];
    this._commonTags = [];
    this._allKnownTags = [];
    this._suggestions = [];
    this._sugIdx = -1;
  }

  get isOpen() {
    return this._open;
  }

  open({ paths, photos, allKnownTags, initialPrefix = '' }) {
    this._open = true;
    this._paths = paths;
    this._allKnownTags = allKnownTags || [];

    // Compute tags present on ALL selected photos
    if (photos.length > 0) {
      const first = new Set(photos[0].tags || []);
      for (let i = 1; i < photos.length; i++) {
        const s = new Set(photos[i].tags || []);
        for (const t of first) {
          if (!s.has(t)) first.delete(t);
        }
      }
      this._commonTags = Array.from(first);
    } else {
      this._commonTags = [];
    }

    this.render(initialPrefix);
    const inp = this.querySelector('.tag-input');
    if (inp) {
      inp.focus();
      inp.setSelectionRange(inp.value.length, inp.value.length);
      this._updateSuggestions(inp.value);
    }
  }

  close() {
    this._open = false;
    this.innerHTML = '';
    this.style.display = 'none';
  }

  render(initialValue = '') {
    this.style.display = 'flex';
    this.className = 'modal-backdrop';
    const countLabel =
      this._paths.length === 1 ? this._paths[0] : `${this._paths.length} selected photos`;

    this.innerHTML = `
      <div class="modal-panel tag-modal-panel" role="dialog" aria-modal="true">
        <div class="modal-header">
          <h3>Tags & Albums <span class="modal-sub">${escapeHTML(countLabel)}</span></h3>
          <button type="button" class="icon-close-btn" title="Close (Esc)">✕</button>
        </div>
        <div class="tag-chips-area">
          ${
            this._commonTags.length === 0
              ? `<span class="muted-hint">No tags yet</span>`
              : this._commonTags
                  .map(
                    (t) => `
                <span class="tag-chip ${t.startsWith('Album|') ? 'album-chip' : t.startsWith('AI|') ? 'ai-chip' : ''}">
                  ${escapeHTML(t)}
                  <button type="button" class="chip-x" data-tag="${escapeAttr(t)}" title="Remove tag">×</button>
                </span>`,
                  )
                  .join('')
          }
        </div>
        <div class="tag-input-wrap">
          <input type="text" class="tag-input" placeholder="Add tag or Album|Trip Name (Enter to add, Esc to close)" value="${escapeAttr(initialValue)}" />
          <div class="tag-suggestions"></div>
        </div>
        <div class="tag-quick-hints">
          Tip: Prefix with <code>Album|</code> (e.g. <code>Album|Hawaii 2024</code>) for Immich albums & Darktable hierarchy.
        </div>
      </div>
    `;

    this.addEventListener('click', (e) => {
      if (e.target === this) this.close();
    });
    this.querySelector('.icon-close-btn').addEventListener('click', () => this.close());

    this.querySelectorAll('.chip-x').forEach((btn) => {
      btn.addEventListener('click', () => {
        const tag = btn.dataset.tag;
        this._commonTags = this._commonTags.filter((t) => t !== tag);
        this.dispatchEvent(
          new CustomEvent('tags-modify', {
            detail: { paths: this._paths, removeTags: [tag] },
            bubbles: true,
          }),
        );
        const curVal = this.querySelector('.tag-input')?.value || '';
        this.render(curVal);
        const inp = this.querySelector('.tag-input');
        if (inp) {
          inp.focus();
          this._updateSuggestions(inp.value);
        }
      });
    });

    const inp = this.querySelector('.tag-input');
    inp.addEventListener('input', () => {
      this._sugIdx = -1;
      this._updateSuggestions(inp.value);
    });

    inp.addEventListener('keydown', (e) => {
      e.stopPropagation();
      if (e.key === 'Escape') {
        e.preventDefault();
        this.close();
        return;
      }
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        if (this._suggestions.length > 0) {
          this._sugIdx = (this._sugIdx + 1) % this._suggestions.length;
          this._renderSuggestionList();
        }
        return;
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault();
        if (this._suggestions.length > 0) {
          this._sugIdx = (this._sugIdx - 1 + this._suggestions.length) % this._suggestions.length;
          this._renderSuggestionList();
        }
        return;
      }
      if (e.key === 'Tab' && this._suggestions.length > 0) {
        e.preventDefault();
        const pick = this._suggestions[Math.max(0, this._sugIdx)];
        inp.value = pick.tag;
        this._sugIdx = -1;
        this._updateSuggestions(inp.value);
        return;
      }
      if (e.key === 'Enter') {
        e.preventDefault();
        let val = inp.value.trim();
        if (this._sugIdx >= 0 && this._suggestions[this._sugIdx]) {
          val = this._suggestions[this._sugIdx].tag;
        }
        if (!val || val === 'Album|') {
          this.close();
          return;
        }
        if (!this._commonTags.includes(val)) {
          this._commonTags.push(val);
        }
        this.dispatchEvent(
          new CustomEvent('tags-modify', {
            detail: { paths: this._paths, addTags: [val] },
            bubbles: true,
          }),
        );
        this.render('');
        const nextInp = this.querySelector('.tag-input');
        if (nextInp) {
          nextInp.focus();
          this._updateSuggestions('');
        }
      }
    });
  }

  _updateSuggestions(raw) {
    const q = (raw || '').trim().toLowerCase();
    const existing = new Set(this._commonTags);
    this._suggestions = this._allKnownTags
      .filter((item) => !existing.has(item.tag) && (!q || item.tag.toLowerCase().includes(q)))
      .slice(0, 8);
    this._renderSuggestionList();
  }

  _renderSuggestionList() {
    const box = this.querySelector('.tag-suggestions');
    if (!box) return;
    if (this._suggestions.length === 0) {
      box.innerHTML = '';
      return;
    }
    box.innerHTML = this._suggestions
      .map(
        (s, idx) => `
        <div class="tag-sug-item ${idx === this._sugIdx ? 'active' : ''}" data-idx="${idx}">
          <span>${escapeHTML(s.tag)}</span>
          <span class="sug-count">${s.count}</span>
        </div>`,
      )
      .join('');

    box.querySelectorAll('.tag-sug-item').forEach((el) => {
      el.addEventListener('mousedown', (e) => {
        e.preventDefault();
        const idx = Number(el.dataset.idx);
        const pick = this._suggestions[idx];
        if (!pick) return;
        if (!this._commonTags.includes(pick.tag)) {
          this._commonTags.push(pick.tag);
        }
        this.dispatchEvent(
          new CustomEvent('tags-modify', {
            detail: { paths: this._paths, addTags: [pick.tag] },
            bubbles: true,
          }),
        );
        this.render('');
        const nextInp = this.querySelector('.tag-input');
        if (nextInp) {
          nextInp.focus();
          this._updateSuggestions('');
        }
      });
    });
  }
}
customElements.define('tag-modal', TagModalElement);

// 5. <vi-help></vi-help>
class ViHelpElement extends HTMLElement {
  constructor() {
    super();
    this._open = false;
  }

  get isOpen() {
    return this._open;
  }

  toggle(force) {
    this._open = force !== undefined ? force : !this._open;
    this.render();
  }

  render() {
    if (!this._open) {
      this.innerHTML = '';
      this.style.display = 'none';
      return;
    }
    this.style.display = 'flex';
    this.className = 'modal-backdrop';
    this.innerHTML = `
      <div class="modal-panel help-modal-panel" role="dialog" aria-modal="true">
        <div class="modal-header">
          <h3>VI Keyboard Shortcuts</h3>
          <button type="button" class="icon-close-btn">✕</button>
        </div>
        <div class="help-columns">
          <div>
            <h4>Navigation & Zoom</h4>
            <dl class="shortcut-list">
              <dt>h j k l</dt><dd>Move across grid (or prev/next in 1-up)</dd>
              <dt>gg / G</dt><dd>Jump to first / last photo</dd>
              <dt>Ctrl-f / Ctrl-b</dt><dd>Page down / up</dd>
              <dt>Ctrl-d / Ctrl-u</dt><dd>Half-page down / up</dd>
              <dt>+ / -</dt><dd>Zoom grid columns (1..10 across)</dd>
              <dt>Enter / f</dt><dd>Toggle 1-up full-screen view</dd>
              <dt>z</dt><dd>Toggle 100% 1:1 pixel zoom in 1-up (pan with hjkl)</dd>
              <dt>i</dt><dd>Toggle metadata & Original thumbnail sidebar</dd>
              <dt>A</dt><dd>Toggle hiding album photos from main timeline</dd>
              <dt>Esc / Backspace</dt><dd>Exit open album back to main view</dd>
              <dt>o</dt><dd>Cycle sort: Time ↓ → Time ↑ → Tag/Album → Stars</dd>
              <dt>/</dt><dd>Filter bar (e.g. <code>stars:>=4 tag:Beach orig 2023</code>)</dd>
            </dl>
          </div>
          <div>
            <h4>Editing, Metadata & Vault</h4>
            <dl class="shortcut-list">
              <dt>r / R</dt><dd>Lossless 90° CW / CCW rotate (no backup needed)</dd>
              <dt>c</dt><dd>Crop & Horizon Straighten editor</dd>
              <dt>b</dt><dd>Brightness & Spline Tone Curve editor</dd>
              <dt>p</dt><dd>Compare Edited vs Original in 1-up view</dd>
              <dt>x / u</dt><dd>Trash photo(s) to <code>~/Pictures/trash/</code> / Undo last trash</dd>
              <dt>U</dt><dd>Revert photo(s) from <code>~/Pictures/originals/</code></dd>
              <dt>1–5 / 0</dt><dd>Rate 1–5 stars (0 clears to Unstarred)</dd>
              <dt>t / a</dt><dd>Edit tags (<code>a</code> pre-fills <code>Album|</code>)</dd>
              <dt>m</dt><dd>Edit photo comment / description</dd>
              <dt>v / V</dt><dd>Visual toggle / range select for batch actions</dd>
              <dt>gd / gg</dt><dd>Open in Darktable (<code>gd</code>) or GIMP (<code>gg</code>)</dd>
              <dt>gr</dt><dd>Rescan disk changes after external app edit</dd>
            </dl>
          </div>
        </div>
      </div>
    `;
    this.addEventListener('click', (e) => {
      if (e.target === this) this.toggle(false);
    });
    this.querySelector('.icon-close-btn').addEventListener('click', () => this.toggle(false));
  }
}
customElements.define('vi-help', ViHelpElement);

export function escapeHTML(s) {
  return String(s || '')
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;');
}

export function escapeAttr(s) {
  return escapeHTML(s);
}
