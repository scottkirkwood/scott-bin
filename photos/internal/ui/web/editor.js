// <photo-editor> Web Component: Crop, Horizon Straightening, Brightness/Contrast,
// Interactive Spline Tone Curve, and Original Vault thumbnail integration.

import {
  clamp,
  buildToneLUT,
  horizonAngleDeltaFromLine,
  maxInscribedCrop,
  constrainCrop,
} from './math.js';
import { imageURL, escapeHTML } from './components.js';

const ASPECT_OPTIONS = [
  { id: 'free', label: 'Free', ratio: null },
  { id: 'orig', label: 'Orig', ratio: 'orig' },
  { id: '4:3', label: '4:3', ratio: 4 / 3 },
  { id: '3:2', label: '3:2', ratio: 3 / 2 },
  { id: '16:9', label: '16:9', ratio: 16 / 9 },
  { id: '1:1', label: '1:1', ratio: 1 },
];

class PhotoEditorElement extends HTMLElement {
  constructor() {
    super();
    this._open = false;
    this._photo = null;
    this._source = 'current'; // 'current' (default) | 'original'
    this._focusSection = 'crop'; // 'crop' | 'tone'

    this._img = null;
    this._imgW = 0;
    this._imgH = 0;

    // Offscreen downsampled working buffers for instant 60fps LUT + histogram
    this._baseCanvas = document.createElement('canvas');
    this._basePixels = null; // Uint8ClampedArray copy of untouched preview pixels
    this._tonedCanvas = document.createElement('canvas');

    // Edit parameters
    this._angleDeg = 0;
    this._crop = { x: 0, y: 0, w: 1, h: 1 };
    this._cropTouched = false;
    this._aspectId = 'free';
    this._swapAspect = false; // portrait/landscape toggle for fixed aspects
    this._brightness = 0;
    this._contrast = 0;
    this._curve = [[0, 0], [1, 1]];

    // Interaction state
    this._horizonMode = false;
    this._drag = null; // { kind: 'move'|'handle'|'horizon', handle?, startX, startY, startCrop, line? }
    this._showFineGrid = false;
    this._fineGridTimer = null;
    this._saving = false;
  }

  get isOpen() {
    return this._open;
  }

  async open(photo, focusSection = 'crop') {
    this._open = true;
    this._photo = photo;
    this._source = 'current';
    this._focusSection = focusSection;
    this._saving = false;
    this._resetParams();
    this.renderShell();
    await this._loadSourceImage('current');
  }

  close() {
    this._open = false;
    this._img = null;
    this._basePixels = null;
    this.innerHTML = '';
    this.style.display = 'none';
  }

  _resetParams() {
    this._angleDeg = 0;
    this._crop = { x: 0, y: 0, w: 1, h: 1 };
    this._cropTouched = false;
    this._aspectId = 'free';
    this._swapAspect = false;
    this._brightness = 0;
    this._contrast = 0;
    this._curve = [[0, 0], [1, 1]];
    this._horizonMode = false;
    this._drag = null;
  }

  async _loadSourceImage(source) {
    const p = this._photo;
    if (!p) return;
    this._source = source;
    const v = source === 'original' ? p.origV || p.v : p.v;
    const url = imageURL(p.rel, v, source === 'original' ? 'orig' : 'current');

    const statusEl = this.querySelector('.editor-loading');
    if (statusEl) statusEl.style.display = 'flex';

    try {
      const img = new Image();
      img.decoding = 'async';
      await new Promise((resolve, reject) => {
        img.onload = resolve;
        img.onerror = () => reject(new Error('Failed to load image'));
        img.src = url;
      });
      this._img = img;
      this._imgW = img.naturalWidth || img.width;
      this._imgH = img.naturalHeight || img.height;

      this._buildWorkingBuffers();
      this._reapplyTonePreview();
      this._syncSidebarControls();
      this.drawCanvas();
    } catch (err) {
      this.dispatchEvent(
        new CustomEvent('editor-error', { detail: { message: err.message }, bubbles: true }),
      );
    } finally {
      if (statusEl) statusEl.style.display = 'none';
    }
  }

  _buildWorkingBuffers() {
    if (!this._img) return;
    const maxPreview = 1440;
    let pw = this._imgW;
    let ph = this._imgH;
    if (pw > maxPreview || ph > maxPreview) {
      if (pw >= ph) {
        ph = Math.max(1, Math.round((ph * maxPreview) / pw));
        pw = maxPreview;
      } else {
        pw = Math.max(1, Math.round((pw * maxPreview) / ph));
        ph = maxPreview;
      }
    }
    this._baseCanvas.width = pw;
    this._baseCanvas.height = ph;
    this._tonedCanvas.width = pw;
    this._tonedCanvas.height = ph;

    const bctx = this._baseCanvas.getContext('2d', { willReadFrequently: true });
    bctx.drawImage(this._img, 0, 0, pw, ph);
    const imgData = bctx.getImageData(0, 0, pw, ph);
    this._basePixels = new Uint8ClampedArray(imgData.data);

    // Compute luminance histogram for <tone-curve>
    const bins = new Uint32Array(256);
    const d = this._basePixels;
    for (let i = 0; i < d.length; i += 16) {
      const lum = Math.round(0.299 * d[i] + 0.587 * d[i + 1] + 0.114 * d[i + 2]);
      bins[lum]++;
    }
    let maxBin = 1;
    // Ignore extreme 0 and 255 clipping spikes when normalizing display height
    for (let i = 2; i < 254; i++) {
      if (bins[i] > maxBin) maxBin = bins[i];
    }
    const hist = new Float32Array(256);
    for (let i = 0; i < 256; i++) {
      hist[i] = Math.min(1, bins[i] / maxBin);
    }
    const tc = this.querySelector('tone-curve');
    if (tc) tc.histogram = hist;
  }

  _reapplyTonePreview() {
    if (!this._basePixels) return;
    const pw = this._tonedCanvas.width;
    const ph = this._tonedCanvas.height;
    const tctx = this._tonedCanvas.getContext('2d');
    const { lut, isIdentity } = buildToneLUT(this._brightness, this._contrast, this._curve);

    if (isIdentity) {
      tctx.drawImage(this._baseCanvas, 0, 0);
      return;
    }
    const out = tctx.createImageData(pw, ph);
    const src = this._basePixels;
    const dst = out.data;
    for (let i = 0; i < src.length; i += 4) {
      dst[i] = lut[src[i]];
      dst[i + 1] = lut[src[i + 1]];
      dst[i + 2] = lut[src[i + 2]];
      dst[i + 3] = 255;
    }
    tctx.putImageData(out, 0, 0);
  }

  _targetAspectRatio() {
    const opt = ASPECT_OPTIONS.find((o) => o.id === this._aspectId);
    if (!opt || !opt.ratio) return null;
    if (opt.ratio === 'orig') {
      return this._imgW && this._imgH ? this._imgW / this._imgH : null;
    }
    let r = opt.ratio;
    const isPortrait = this._imgH > this._imgW;
    if (isPortrait !== this._swapAspect) {
      r = 1 / r;
    }
    return r;
  }

  _setAngle(deg) {
    this._angleDeg = clamp(Math.round(deg * 100) / 100, -45, 45);
    if (!this._cropTouched && this._aspectId === 'free') {
      this._crop = maxInscribedCrop(this._imgW || 100, this._imgH || 100, this._angleDeg);
    } else {
      this._crop = constrainCrop(
        this._crop,
        this._imgW || 100,
        this._imgH || 100,
        this._angleDeg,
        this._targetAspectRatio(),
      );
    }
    this._flashFineGrid();
    this._syncAngleControls();
    this.drawCanvas();
  }

  _flashFineGrid() {
    this._showFineGrid = true;
    clearTimeout(this._fineGridTimer);
    this._fineGridTimer = setTimeout(() => {
      this._showFineGrid = false;
      this.drawCanvas();
    }, 900);
  }

  renderShell() {
    this.style.display = 'flex';
    this.className = 'editor-overlay';
    const p = this._photo;

    this.innerHTML = `
      <div class="editor-workspace">
        <div class="editor-topbar">
          <div class="editor-title">
            <strong>Edit Photo</strong>
            <span class="editor-path">${escapeHTML(p.rel)}</span>
            <span class="editor-out-dims"></span>
          </div>
          <div class="editor-top-actions">
            <button type="button" class="btn btn-secondary btn-sm editor-reset-all-btn" title="Reset crop, angle, and curve">Reset All</button>
            <button type="button" class="btn btn-secondary btn-sm editor-cancel-btn" title="Cancel (Esc)">Cancel (Esc)</button>
            <button type="button" class="btn btn-primary btn-sm editor-save-btn" title="Save high-quality JPEG (Enter)">Save (Enter)</button>
          </div>
        </div>

        <div class="editor-body">
          <div class="editor-stage-wrap">
            <canvas class="editor-stage-canvas"></canvas>
            <div class="editor-stage-hint">
              Drag handles to crop · <strong>Shift+Drag</strong> (or press <strong>H</strong>) along horizon/wall to auto-level · <strong>[ / ]</strong> ±0.1° · <strong>Enter</strong> save
            </div>
            <div class="editor-loading">Loading image…</div>
          </div>

          <aside class="editor-sidebar">
            <div class="editor-section ${this._focusSection === 'crop' ? 'focused-section' : ''}">
              <div class="section-header">
                <h4>Horizon & Crop</h4>
                <button type="button" class="btn btn-xs horizon-tool-btn" title="Draw a line along the horizon or vertical wall (H)">
                  📏 Draw Horizon (H)
                </button>
              </div>

              <div class="control-row">
                <label>Angle <span class="angle-val">0.0°</span></label>
                <div class="slider-with-zero">
                  <input type="range" class="angle-slider" min="-25" max="25" step="0.1" value="0" />
                  <button type="button" class="btn btn-xs zero-angle-btn" title="Reset angle to 0° (0)">0°</button>
                </div>
              </div>

              <div class="aspect-bar">
                ${ASPECT_OPTIONS.map(
                  (a) =>
                    `<button type="button" class="aspect-btn ${a.id === this._aspectId ? 'active' : ''}" data-aspect="${a.id}">${a.label}</button>`,
                ).join('')}
                <button type="button" class="aspect-btn swap-aspect-btn" title="Swap Portrait / Landscape ratio">⇄</button>
              </div>
              <div class="crop-reset-row">
                <button type="button" class="btn btn-xs full-crop-btn">Full Inscribed Crop</button>
              </div>
            </div>

            <div class="editor-section ${this._focusSection === 'tone' ? 'focused-section' : ''}">
              <div class="section-header">
                <h4>Brightness & Tone Curve</h4>
                <button type="button" class="btn btn-xs zero-tone-btn">Reset Tone</button>
              </div>
              <div class="control-row">
                <label>Brightness <span class="bright-val">0</span></label>
                <input type="range" class="bright-slider" min="-0.6" max="0.6" step="0.02" value="0" />
              </div>
              <div class="control-row">
                <label>Contrast <span class="contrast-val">0</span></label>
                <input type="range" class="contrast-slider" min="-0.6" max="0.6" step="0.02" value="0" />
              </div>
              <tone-curve></tone-curve>
            </div>

            <div class="editor-section orig-section">
              <orig-card></orig-card>
              ${
                !p.hasOrig
                  ? `<div class="vault-note">Untouched original will be stashed in <code>~/Pictures/originals/</code> on save (invisible to Immich).</div>`
                  : ''
              }
            </div>
          </aside>
        </div>
      </div>
    `;

    this._canvas = this.querySelector('.editor-stage-canvas');
    this._ctx = this._canvas.getContext('2d');
    this._bindControls();
    this._syncSidebarControls();

    this._resizeObserver?.disconnect();
    this._resizeObserver = new ResizeObserver(() => this.drawCanvas());
    this._resizeObserver.observe(this.querySelector('.editor-stage-wrap'));
  }

  _syncSidebarControls() {
    this._syncAngleControls();
    const bSlider = this.querySelector('.bright-slider');
    const cSlider = this.querySelector('.contrast-slider');
    const bVal = this.querySelector('.bright-val');
    const cVal = this.querySelector('.contrast-val');
    if (bSlider) bSlider.value = String(this._brightness);
    if (cSlider) cSlider.value = String(this._contrast);
    if (bVal) bVal.textContent = (this._brightness >= 0 ? '+' : '') + Math.round(this._brightness * 100);
    if (cVal) cVal.textContent = (this._contrast >= 0 ? '+' : '') + Math.round(this._contrast * 100);

    const tc = this.querySelector('tone-curve');
    if (tc) tc.points = this._curve;

    const hBtn = this.querySelector('.horizon-tool-btn');
    if (hBtn) hBtn.classList.toggle('active', this._horizonMode);
    if (this._canvas) {
      this._canvas.style.cursor = this._horizonMode ? 'crosshair' : 'default';
    }

    this.querySelectorAll('.aspect-btn[data-aspect]').forEach((btn) => {
      btn.classList.toggle('active', btn.dataset.aspect === this._aspectId);
    });

    const origCard = this.querySelector('orig-card');
    if (origCard) {
      origCard.setConfig({
        photo: this._photo,
        mode: 'editor',
        editingFromOrig: this._source === 'original',
      });
    }
  }

  _syncAngleControls() {
    const aSlider = this.querySelector('.angle-slider');
    const aVal = this.querySelector('.angle-val');
    if (aSlider) aSlider.value = String(clamp(this._angleDeg, -25, 25));
    if (aVal) aVal.textContent = `${this._angleDeg >= 0 ? '+' : ''}${this._angleDeg.toFixed(1)}°`;
    this._updateDimsBadge();
  }

  _updateDimsBadge() {
    const el = this.querySelector('.editor-out-dims');
    if (!el || !this._imgW) return;
    const ow = Math.max(1, Math.round(this._crop.w * this._imgW));
    const oh = Math.max(1, Math.round(this._crop.h * this._imgH));
    const srcTag = this._source === 'original' ? ' · Source: Original' : '';
    el.textContent = `${ow} × ${oh} px${srcTag}`;
  }

  _bindControls() {
    this.querySelector('.editor-cancel-btn').addEventListener('click', () => this.close());
    this.querySelector('.editor-save-btn').addEventListener('click', () => this.save());
    this.querySelector('.editor-reset-all-btn').addEventListener('click', () => {
      this._resetParams();
      this._reapplyTonePreview();
      this._syncSidebarControls();
      this.drawCanvas();
    });

    const hBtn = this.querySelector('.horizon-tool-btn');
    hBtn.addEventListener('click', () => {
      this._horizonMode = !this._horizonMode;
      this._syncSidebarControls();
    });

    const angleSlider = this.querySelector('.angle-slider');
    angleSlider.addEventListener('input', () => {
      this._setAngle(Number(angleSlider.value));
    });
    this.querySelector('.zero-angle-btn').addEventListener('click', () => this._setAngle(0));

    this.querySelectorAll('.aspect-btn[data-aspect]').forEach((btn) => {
      btn.addEventListener('click', () => {
        this._aspectId = btn.dataset.aspect;
        this._cropTouched = this._aspectId !== 'free';
        this._crop = constrainCrop(
          this._crop,
          this._imgW || 100,
          this._imgH || 100,
          this._angleDeg,
          this._targetAspectRatio(),
        );
        this._syncSidebarControls();
        this.drawCanvas();
      });
    });

    this.querySelector('.swap-aspect-btn').addEventListener('click', () => {
      this._swapAspect = !this._swapAspect;
      if (this._aspectId !== 'free' && this._aspectId !== 'orig') {
        this._crop = constrainCrop(
          this._crop,
          this._imgW || 100,
          this._imgH || 100,
          this._angleDeg,
          this._targetAspectRatio(),
        );
        this._updateDimsBadge();
        this.drawCanvas();
      }
    });

    this.querySelector('.full-crop-btn').addEventListener('click', () => {
      this._aspectId = 'free';
      this._cropTouched = false;
      this._crop = maxInscribedCrop(this._imgW || 100, this._imgH || 100, this._angleDeg);
      this._syncSidebarControls();
      this.drawCanvas();
    });

    const bSlider = this.querySelector('.bright-slider');
    const cSlider = this.querySelector('.contrast-slider');
    const onToneSlider = () => {
      this._brightness = Number(bSlider.value);
      this._contrast = Number(cSlider.value);
      this._syncSidebarControls();
      this._reapplyTonePreview();
      this.drawCanvas();
    };
    bSlider.addEventListener('input', onToneSlider);
    cSlider.addEventListener('input', onToneSlider);

    this.querySelector('tone-curve').addEventListener('curve-change', (e) => {
      this._curve = e.detail.points;
      this._reapplyTonePreview();
      this.drawCanvas();
    });

    this.querySelector('.zero-tone-btn').addEventListener('click', () => {
      this._brightness = 0;
      this._contrast = 0;
      this._curve = [[0, 0], [1, 1]];
      this._syncSidebarControls();
      this._reapplyTonePreview();
      this.drawCanvas();
    });

    this.addEventListener('orig-load-editor', () => {
      const next = this._source === 'original' ? 'current' : 'original';
      this._resetParams();
      this._loadSourceImage(next);
    });

    this._bindCanvasPointer();
  }

  _stageLayout() {
    const c = this._canvas;
    if (!c || !this._imgW || !this._imgH) return null;
    const cw = c.width;
    const ch = c.height;
    const pad = 36;
    const availW = Math.max(80, cw - pad * 2);
    const availH = Math.max(80, ch - pad * 2);
    // Leave slight headroom for rotated corners
    const scale = Math.min(availW / this._imgW, availH / this._imgH) * 0.94;
    const drawW = this._imgW * scale;
    const drawH = this._imgH * scale;
    const originX = (cw - drawW) * 0.5;
    const originY = (ch - drawH) * 0.5;
    return { cw, ch, scale, drawW, drawH, originX, originY };
  }

  _hitTestHandles(mx, my, lay) {
    const x0 = lay.originX + this._crop.x * lay.drawW;
    const y0 = lay.originY + this._crop.y * lay.drawH;
    const x1 = x0 + this._crop.w * lay.drawW;
    const y1 = y0 + this._crop.h * lay.drawH;
    const xm = (x0 + x1) * 0.5;
    const ym = (y0 + y1) * 0.5;

    const handles = [
      ['nw', x0, y0],
      ['ne', x1, y0],
      ['se', x1, y1],
      ['sw', x0, y1],
      ['n', xm, y0],
      ['s', xm, y1],
      ['w', x0, ym],
      ['e', x1, ym],
    ];
    for (const [id, hx, hy] of handles) {
      if (Math.hypot(mx - hx, my - hy) <= 12) return { kind: 'handle', handle: id };
    }
    if (mx >= x0 && mx <= x1 && my >= y0 && my <= y1) {
      return { kind: 'move' };
    }
    return null;
  }

  _bindCanvasPointer() {
    const c = this._canvas;
    const toLocal = (e) => {
      const rect = c.getBoundingClientRect();
      const dpr = window.devicePixelRatio || 1;
      return [(e.clientX - rect.left) * dpr, (e.clientY - rect.top) * dpr];
    };

    c.addEventListener('pointerdown', (e) => {
      const lay = this._stageLayout();
      if (!lay) return;
      c.setPointerCapture(e.pointerId);
      const [mx, my] = toLocal(e);

      if (this._horizonMode || e.shiftKey) {
        this._drag = {
          kind: 'horizon',
          x1: mx,
          y1: my,
          x2: mx,
          y2: my,
        };
        this._showFineGrid = true;
        this.drawCanvas();
        return;
      }

      const hit = this._hitTestHandles(mx, my, lay);
      if (hit) {
        this._drag = {
          ...hit,
          startX: mx,
          startY: my,
          startCrop: { ...this._crop },
        };
      }
    });

    c.addEventListener('pointermove', (e) => {
      const lay = this._stageLayout();
      if (!lay) return;
      const [mx, my] = toLocal(e);

      if (!this._drag) {
        if (this._horizonMode || e.shiftKey) {
          c.style.cursor = 'crosshair';
        } else {
          const hit = this._hitTestHandles(mx, my, lay);
          if (!hit) c.style.cursor = 'default';
          else if (hit.kind === 'move') c.style.cursor = 'move';
          else {
            const cursors = {
              nw: 'nwse-resize',
              se: 'nwse-resize',
              ne: 'nesw-resize',
              sw: 'nesw-resize',
              n: 'ns-resize',
              s: 'ns-resize',
              e: 'ew-resize',
              w: 'ew-resize',
            };
            c.style.cursor = cursors[hit.handle] || 'pointer';
          }
        }
        return;
      }

      if (this._drag.kind === 'horizon') {
        this._drag.x2 = mx;
        this._drag.y2 = my;
        this.drawCanvas();
        return;
      }

      const dxNorm = (mx - this._drag.startX) / lay.drawW;
      const dyNorm = (my - this._drag.startY) / lay.drawH;
      const sc = this._drag.startCrop;
      this._cropTouched = true;

      if (this._drag.kind === 'move') {
        const cand = { x: sc.x + dxNorm, y: sc.y + dyNorm, w: sc.w, h: sc.h };
        this._crop = constrainCrop(
          cand,
          this._imgW,
          this._imgH,
          this._angleDeg,
          this._targetAspectRatio(),
        );
      } else if (this._drag.kind === 'handle') {
        let x0 = sc.x;
        let y0 = sc.y;
        let x1 = sc.x + sc.w;
        let y1 = sc.y + sc.h;
        const h = this._drag.handle;
        if (h.includes('w')) x0 = clamp(x0 + dxNorm, -0.2, x1 - 0.03);
        if (h.includes('e')) x1 = clamp(x1 + dxNorm, x0 + 0.03, 1.2);
        if (h.includes('n')) y0 = clamp(y0 + dyNorm, -0.2, y1 - 0.03);
        if (h.includes('s')) y1 = clamp(y1 + dyNorm, y0 + 0.03, 1.2);

        const cand = { x: x0, y: y0, w: x1 - x0, h: y1 - y0 };
        this._crop = constrainCrop(
          cand,
          this._imgW,
          this._imgH,
          this._angleDeg,
          this._targetAspectRatio(),
        );
      }
      this._updateDimsBadge();
      this.drawCanvas();
    });

    const finishDrag = () => {
      if (!this._drag) return;
      if (this._drag.kind === 'horizon') {
        const delta = horizonAngleDeltaFromLine(
          this._drag.x1,
          this._drag.y1,
          this._drag.x2,
          this._drag.y2,
        );
        this._drag = null;
        this._horizonMode = false;
        this._syncSidebarControls();
        if (Math.abs(delta) > 0.02) {
          this._setAngle(this._angleDeg + delta);
        } else {
          this._showFineGrid = false;
          this.drawCanvas();
        }
        return;
      }
      this._drag = null;
    };
    c.addEventListener('pointerup', finishDrag);
    c.addEventListener('pointercancel', finishDrag);
  }

  drawCanvas() {
    if (!this._canvas || !this._ctx) return;
    const wrap = this.querySelector('.editor-stage-wrap');
    if (!wrap) return;
    const dpr = window.devicePixelRatio || 1;
    const rect = wrap.getBoundingClientRect();
    const cw = Math.max(200, Math.floor(rect.width * dpr));
    const ch = Math.max(200, Math.floor(rect.height * dpr));
    if (this._canvas.width !== cw || this._canvas.height !== ch) {
      this._canvas.width = cw;
      this._canvas.height = ch;
    }

    const ctx = this._ctx;
    ctx.clearRect(0, 0, cw, ch);
    ctx.fillStyle = '#0d1014';
    ctx.fillRect(0, 0, cw, ch);

    if (!this._img || !this._imgW) return;
    const lay = this._stageLayout();
    const cx = lay.originX + lay.drawW * 0.5;
    const cy = lay.originY + lay.drawH * 0.5;
    const theta = (this._angleDeg * Math.PI) / 180.0;

    // 1. Draw rotated tone-adjusted image
    ctx.save();
    ctx.translate(cx, cy);
    ctx.rotate(theta);
    ctx.drawImage(this._tonedCanvas, -lay.drawW * 0.5, -lay.drawH * 0.5, lay.drawW, lay.drawH);
    ctx.restore();

    // 2. Darken exterior outside the crop box
    const rx = lay.originX + this._crop.x * lay.drawW;
    const ry = lay.originY + this._crop.y * lay.drawH;
    const rw = this._crop.w * lay.drawW;
    const rh = this._crop.h * lay.drawH;

    ctx.fillStyle = 'rgba(8, 10, 13, 0.68)';
    ctx.fillRect(0, 0, cw, ry); // top
    ctx.fillRect(0, ry + rh, cw, ch - (ry + rh)); // bottom
    ctx.fillRect(0, ry, rx, rh); // left
    ctx.fillRect(rx + rw, ry, cw - (rx + rw), rh); // right

    // 3. Crop border + rule-of-thirds (or dense straightening grid when rotating)
    ctx.strokeStyle = 'rgba(255, 255, 255, 0.9)';
    ctx.lineWidth = 1.5 * dpr;
    ctx.strokeRect(rx, ry, rw, rh);

    const divs = this._showFineGrid || this._drag?.kind === 'horizon' ? 9 : 3;
    ctx.strokeStyle =
      divs === 9 ? 'rgba(88, 166, 255, 0.35)' : 'rgba(255, 255, 255, 0.28)';
    ctx.lineWidth = 1 * dpr;
    ctx.beginPath();
    for (let i = 1; i < divs; i++) {
      const gx = rx + (rw * i) / divs;
      const gy = ry + (rh * i) / divs;
      ctx.moveTo(gx, ry);
      ctx.lineTo(gx, ry + rh);
      ctx.moveTo(rx, gy);
      ctx.lineTo(rx + rw, gy);
    }
    ctx.stroke();

    // 4. Resize handles
    const xm = rx + rw * 0.5;
    const ym = ry + rh * 0.5;
    const hPts = [
      [rx, ry],
      [rx + rw, ry],
      [rx + rw, ry + rh],
      [rx, ry + rh],
      [xm, ry],
      [xm, ry + rh],
      [rx, ym],
      [rx + rw, ym],
    ];
    const hs = 4.5 * dpr;
    ctx.fillStyle = '#ffffff';
    ctx.strokeStyle = '#0d1014';
    ctx.lineWidth = 1.2 * dpr;
    for (const [hx, hy] of hPts) {
      ctx.fillRect(hx - hs, hy - hs, hs * 2, hs * 2);
      ctx.strokeRect(hx - hs, hy - hs, hs * 2, hs * 2);
    }

    // 5. Active horizon measurement line
    if (this._drag && this._drag.kind === 'horizon') {
      const { x1, y1, x2, y2 } = this._drag;
      ctx.strokeStyle = '#f5b041';
      ctx.lineWidth = 2.5 * dpr;
      ctx.beginPath();
      ctx.moveTo(x1, y1);
      ctx.lineTo(x2, y2);
      ctx.stroke();

      const delta = horizonAngleDeltaFromLine(x1, y1, x2, y2);
      const label = `${delta >= 0 ? '+' : ''}${delta.toFixed(1)}°`;
      ctx.font = `bold ${12 * dpr}px system-ui, sans-serif`;
      ctx.fillStyle = '#f5b041';
      ctx.fillText(label, x2 + 10 * dpr, y2 - 10 * dpr);
    }
  }

  handleKeyDown(e) {
    if (!this._open) return false;
    if (e.target && (e.target.tagName === 'INPUT' || e.target.tagName === 'TEXTAREA')) {
      if (e.key === 'Escape') {
        e.target.blur();
        return true;
      }
      if (e.key !== 'Enter') return false;
    }

    if (e.key === 'Escape') {
      e.preventDefault();
      if (this._horizonMode) {
        this._horizonMode = false;
        this._syncSidebarControls();
        return true;
      }
      this.close();
      return true;
    }
    if (e.key === 'Enter' || ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's')) {
      e.preventDefault();
      this.save();
      return true;
    }
    if (e.key === '[') {
      e.preventDefault();
      this._setAngle(this._angleDeg - 0.1);
      return true;
    }
    if (e.key === ']') {
      e.preventDefault();
      this._setAngle(this._angleDeg + 0.1);
      return true;
    }
    if (e.key === '{') {
      e.preventDefault();
      this._setAngle(this._angleDeg - 1.0);
      return true;
    }
    if (e.key === '}') {
      e.preventDefault();
      this._setAngle(this._angleDeg + 1.0);
      return true;
    }
    if (e.key === '0') {
      e.preventDefault();
      this._setAngle(0);
      return true;
    }
    if (e.key === 'H' || e.key === 'd') {
      e.preventDefault();
      this._horizonMode = !this._horizonMode;
      this._syncSidebarControls();
      return true;
    }
    if (e.key === 'O' && this._photo?.hasOrig) {
      e.preventDefault();
      const next = this._source === 'original' ? 'current' : 'original';
      this._resetParams();
      this._loadSourceImage(next);
      return true;
    }

    // VI crop box nudge: h j k l
    const step = e.shiftKey ? 0.03 : 0.01;
    if (['h', 'j', 'k', 'l'].includes(e.key)) {
      e.preventDefault();
      this._cropTouched = true;
      const cand = { ...this._crop };
      if (e.key === 'h') cand.x -= step;
      if (e.key === 'l') cand.x += step;
      if (e.key === 'k') cand.y -= step;
      if (e.key === 'j') cand.y += step;
      this._crop = constrainCrop(
        cand,
        this._imgW || 100,
        this._imgH || 100,
        this._angleDeg,
        this._targetAspectRatio(),
      );
      this._updateDimsBadge();
      this.drawCanvas();
      return true;
    }
    if (e.key === '-' || e.key === '=' || e.key === '+') {
      e.preventDefault();
      this._cropTouched = true;
      const factor = e.key === '-' ? 1.04 : 0.96;
      const cx = this._crop.x + this._crop.w * 0.5;
      const cy = this._crop.y + this._crop.h * 0.5;
      const nw = clamp(this._crop.w * factor, 0.05, 1.0);
      const nh = clamp(this._crop.h * factor, 0.05, 1.0);
      this._crop = constrainCrop(
        { x: cx - nw * 0.5, y: cy - nh * 0.5, w: nw, h: nh },
        this._imgW || 100,
        this._imgH || 100,
        this._angleDeg,
        this._targetAspectRatio(),
      );
      this._updateDimsBadge();
      this.drawCanvas();
      return true;
    }

    return false;
  }

  async save() {
    if (this._saving || !this._photo) return;
    this._saving = true;
    const saveBtn = this.querySelector('.editor-save-btn');
    if (saveBtn) {
      saveBtn.disabled = true;
      saveBtn.textContent = 'Saving…';
    }

    try {
      const resp = await fetch('/api/edit', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          path: this._photo.rel,
          source: this._source,
          angleDeg: this._angleDeg,
          crop: this._crop,
          brightness: this._brightness,
          contrast: this._contrast,
          curve: this._curve,
        }),
      });
      const data = await resp.json();
      if (!resp.ok) {
        throw new Error(data.error || `HTTP ${resp.status}`);
      }
      this.dispatchEvent(
        new CustomEvent('editor-saved', { detail: { item: data.item }, bubbles: true }),
      );
      this.close();
    } catch (err) {
      this._saving = false;
      if (saveBtn) {
        saveBtn.disabled = false;
        saveBtn.textContent = 'Save (Enter)';
      }
      this.dispatchEvent(
        new CustomEvent('editor-error', { detail: { message: err.message }, bubbles: true }),
      );
    }
  }
}

customElements.define('photo-editor', PhotoEditorElement);
