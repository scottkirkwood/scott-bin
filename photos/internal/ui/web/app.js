// <photo-app> Root Web Component:
// Virtualized zoomable photo grid, 1-up full-screen loupe, right metadata & Original-thumbnail
// sidebar, full VI keybindings, visual batch selection, and SSE desktop lifecycle connection.

import { clamp, extractAlbumSummaries, filterPhotos, groupAndSortPhotos } from './math.js';
import { thumbURL, imageURL, escapeHTML, escapeAttr } from './components.js';
import './editor.js';

const SORT_MODES = [
  { id: 'time-desc', label: 'Time (Newest)' },
  { id: 'time-asc', label: 'Time (Oldest)' },
  { id: 'tag', label: 'Tags / Albums' },
  { id: 'rating-desc', label: 'Rating (★)' },
];

class PhotoAppElement extends HTMLElement {
  constructor() {
    super();
    this._allPhotos = [];
    this._byRel = new Map();
    this._knownTags = [];
    this._rootDir = '';
    this._originalsDir = '';
    this._trashCount = 0;
    this._trashUndoStack = []; // [{ paths, prevCursor }]

    // View & filter state
    this._query = '';
    this._sortMode = 'time-desc';
    this._cols = 5; // Default 5 across as requested
    this._viewMode = 'grid'; // 'grid' | 'loupe'
    this._sidebarOpen = true;
    this._hideAlbumPhotos = true; // Hide photos that belong to Album|* from main timeline by default
    this._activeAlbum = null; // e.g. 'Album|Hawaii' when drilled into an album card
    this._albums = [];
    this._lastRefreshAt = 0;

    // Loupe state
    this._pixelZoom = false;
    this._panX = 0;
    this._panY = 0;
    this._compareOrig = false;

    // Navigation & VI visual selection
    this._flat = [];
    this._sections = [];
    this._cursor = 0;
    this._selected = new Set(); // relPaths
    this._visualRangeAnchor = -1;
    this._pendingG = false;
    this._pendingGTimer = null;

    // Virtual scroll layout cache
    this._vRows = [];
    this._photoRowMap = new Map(); // flatIdx -> { top, bottom }
    this._totalHeight = 0;
    this._lastGridWidth = 0;

    this._toastTimer = null;
  }

  connectedCallback() {
    this.renderShell();
    this._connectLifecycleSSE();
    this._bindGlobalKeys();
    document.addEventListener('visibilitychange', () => {
      if (!document.hidden && Date.now() - this._lastRefreshAt > 30000) {
        this.loadPhotos(true, true);
      }
    });
    this.loadPhotos(false);
  }

  _connectLifecycleSSE() {
    try {
      this._es = new EventSource('/api/events');
    } catch (_) {
      // Ignore in headless tests without EventSource
    }
  }

  renderShell() {
    this.innerHTML = `
      <div class="app-root">
        <header class="topbar">
          <div class="topbar-left">
            <span class="brand-title">Photos</span>
            <span class="photo-counter">Loading…</span>
            <span class="selection-badge" style="display:none"></span>
            <button type="button" class="trash-pill-btn" title="Undo last trash (u)" style="display:none"></button>
          </div>

          <div class="topbar-center">
            <div class="filter-box">
              <span class="slash-icon">/</span>
              <input type="text" class="filter-input" placeholder="Filter: stars:>=4 tag:Beach album:Trip orig 2023…" />
              <button type="button" class="clear-filter-btn" title="Clear filter" style="display:none">✕</button>
            </div>
          </div>

          <div class="topbar-right">
            <label class="toolbar-ctrl" title="Cycle sort order (o)">
              <select class="sort-select">
                ${SORT_MODES.map((m) => `<option value="${m.id}">${m.label}</option>`).join('')}
              </select>
            </label>

            <div class="zoom-ctrl" title="Zoom grid columns (+ / -)">
              <button type="button" class="btn btn-xs zoom-out-btn" title="More columns (-)">−</button>
              <span class="cols-label">5 across</span>
              <button type="button" class="btn btn-xs zoom-in-btn" title="Larger images (+)">+</button>
            </div>

            <button type="button" class="btn btn-secondary btn-xs toggle-albums-btn active" title="Hide/Show photos that are already in albums (A)">Hide Albums (A)</button>
            <button type="button" class="btn btn-secondary btn-xs toggle-view-btn" title="Toggle 1-up view (Enter / f)">1-Up</button>
            <button type="button" class="btn btn-secondary btn-xs toggle-sidebar-btn active" title="Toggle Info & Original sidebar (i)">Info (i)</button>
            <button type="button" class="btn btn-secondary btn-xs help-btn" title="VI Shortcuts (?)">?</button>
          </div>
        </header>

        <div class="main-area">
          <div class="viewport-col">
            <div class="album-breadcrumb" style="display:none">
              <button type="button" class="btn btn-xs btn-secondary album-back-btn" title="Back to all photos & albums (Esc / Backspace)">← Back to Library</button>
              <span class="album-crumb-title"></span>
            </div>
            <div class="grid-scroll" tabindex="0">
              <div class="grid-virtual-stage"></div>
            </div>

            <div class="loupe-stage" style="display:none">
              <div class="loupe-canvas-wrap">
                <img class="loupe-img" alt="" draggable="false" />
              </div>
              <button type="button" class="loupe-nav prev" title="Previous (h / k)">‹</button>
              <button type="button" class="loupe-nav next" title="Next (l / j)">›</button>
              <div class="loupe-hud"></div>
            </div>
          </div>

          <aside class="info-sidebar">
            <div class="sidebar-content"></div>
          </aside>
        </div>

        <div class="toast-banner" style="display:none"></div>
        <photo-editor style="display:none"></photo-editor>
        <tag-modal style="display:none"></tag-modal>
        <vi-help style="display:none"></vi-help>
      </div>
    `;

    this._gridScroll = this.querySelector('.grid-scroll');
    this._gridStage = this.querySelector('.grid-virtual-stage');
    this._loupeStage = this.querySelector('.loupe-stage');
    this._loupeImg = this.querySelector('.loupe-img');
    this._sidebar = this.querySelector('.info-sidebar');
    this._sidebarContent = this.querySelector('.sidebar-content');
    this._editor = this.querySelector('photo-editor');
    this._tagModal = this.querySelector('tag-modal');
    this._viHelp = this.querySelector('vi-help');

    this._bindToolbarAndEvents();
  }

  _bindToolbarAndEvents() {
    const filterInp = this.querySelector('.filter-input');
    const clearBtn = this.querySelector('.clear-filter-btn');

    filterInp.addEventListener('input', () => {
      this._query = filterInp.value;
      clearBtn.style.display = this._query ? 'inline-block' : 'none';
      this._recomputeView(true);
    });
    filterInp.addEventListener('keydown', (e) => {
      e.stopPropagation();
      if (e.key === 'Escape') {
        if (this._query) {
          filterInp.value = '';
          this._query = '';
          clearBtn.style.display = 'none';
          this._recomputeView(true);
        }
        filterInp.blur();
        this._gridScroll.focus();
      } else if (e.key === 'Enter') {
        filterInp.blur();
        this._gridScroll.focus();
      }
    });
    clearBtn.addEventListener('click', () => {
      filterInp.value = '';
      this._query = '';
      clearBtn.style.display = 'none';
      this._recomputeView(true);
    });

    const sortSel = this.querySelector('.sort-select');
    sortSel.addEventListener('change', () => {
      this._sortMode = sortSel.value;
      this._recomputeView(false);
    });

    this.querySelector('.zoom-in-btn').addEventListener('click', () => this.zoomStep(-1));
    this.querySelector('.zoom-out-btn').addEventListener('click', () => this.zoomStep(+1));
    this.querySelector('.toggle-albums-btn').addEventListener('click', () => this.toggleHideAlbumPhotos());
    this.querySelector('.album-back-btn').addEventListener('click', () => this.exitAlbum());
    this.querySelector('.toggle-view-btn').addEventListener('click', () => this.toggleLoupe());
    this.querySelector('.toggle-sidebar-btn').addEventListener('click', () => this.toggleSidebar());
    this.querySelector('.help-btn').addEventListener('click', () => this._viHelp.toggle());
    this.querySelector('.trash-pill-btn').addEventListener('click', () => this.undoLastTrash());

    // Virtual scroll handler
    this._gridScroll.addEventListener('scroll', () => this._renderVisibleGridRows(), {
      passive: true,
    });
    this._gridScroll.addEventListener(
      'wheel',
      (e) => {
        if (e.ctrlKey) {
          e.preventDefault();
          this.zoomStep(e.deltaY > 0 ? +1 : -1);
        }
      },
      { passive: false },
    );

    this._resizeObs = new ResizeObserver(() => {
      if (this._viewMode === 'grid') {
        const w = this._gridScroll.clientWidth;
        if (Math.abs(w - this._lastGridWidth) > 2) {
          this._buildVirtualLayout();
          this._renderVisibleGridRows();
        }
      }
    });
    this._resizeObs.observe(this._gridScroll);

    // Loupe nav & mouse pan in 100% zoom
    this.querySelector('.loupe-nav.prev').addEventListener('click', () => this.moveCursor(-1));
    this.querySelector('.loupe-nav.next').addEventListener('click', () => this.moveCursor(+1));
    this._loupeStage.addEventListener('dblclick', () => this.toggleLoupe());
    this._bindLoupeDragPan();

    // Custom events from sub-components
    this.addEventListener('rate-change', (e) => {
      this.setRating(e.detail.rating);
    });
    this.addEventListener('tags-modify', (e) => {
      this.modifyTags(e.detail);
    });
    this.addEventListener('orig-compare-toggle', () => {
      this.toggleCompareOriginal();
    });
    this.addEventListener('orig-revert', () => {
      this.revertSelected();
    });
    this.addEventListener('editor-saved', (e) => {
      this._applyUpdatedItems([e.detail.item]);
      this.showToast('Saved edited photo (original preserved in ~/Pictures/originals/)');
    });
    this.addEventListener('editor-error', (e) => {
      this.showToast(`Edit error: ${e.detail.message}`, true);
    });
  }

  _bindLoupeDragPan() {
    let dragging = false;
    let sx = 0;
    let sy = 0;
    this._loupeImg.addEventListener('pointerdown', (e) => {
      if (!this._pixelZoom) return;
      dragging = true;
      sx = e.clientX - this._panX;
      sy = e.clientY - this._panY;
      this._loupeImg.setPointerCapture(e.pointerId);
    });
    this._loupeImg.addEventListener('pointermove', (e) => {
      if (!dragging) return;
      this._panX = e.clientX - sx;
      this._panY = e.clientY - sy;
      this._applyLoupeZoomTransform();
    });
    const stop = () => {
      dragging = false;
    };
    this._loupeImg.addEventListener('pointerup', stop);
    this._loupeImg.addEventListener('pointercancel', stop);
  }

  async loadPhotos(refresh = false, silent = false) {
    try {
      const url = refresh ? '/api/photos?refresh=true' : '/api/photos';
      const resp = await fetch(url);
      const data = await resp.json();
      if (!resp.ok) throw new Error(data.error || `HTTP ${resp.status}`);

      this._lastRefreshAt = Date.now();
      this._rootDir = data.root || '';
      this._originalsDir = data.originalsRoot || '';
      this._trashCount = data.trashCount || 0;
      this._allPhotos = data.photos || [];
      this._knownTags = data.tags || [];
      this._byRel.clear();
      for (const p of this._allPhotos) {
        this._byRel.set(p.rel, p);
      }
      this._recomputeView(false);
      if (refresh && !silent) {
        this.showToast(`Rescanned library (${this._allPhotos.length} photos)`);
      }
    } catch (err) {
      if (!silent) {
        this.showToast(`Failed to load library: ${err.message}`, true);
      }
    }
  }

  _recomputeView(resetCursor = false) {
    const prevRel = !resetCursor && this._flat[this._cursor] ? this._flat[this._cursor].rel : null;
    this._albums = extractAlbumSummaries(this._allPhotos);
    const filtered = filterPhotos(this._allPhotos, this._query, {
      hideAlbumPhotos: this._hideAlbumPhotos,
      activeAlbum: this._activeAlbum,
    });
    const { flat, sections } = groupAndSortPhotos(filtered, this._sortMode);
    this._flat = flat;
    this._sections = sections;

    if (prevRel) {
      const idx = this._flat.findIndex((p) => p.rel === prevRel);
      this._cursor = idx >= 0 ? idx : clamp(this._cursor, 0, Math.max(0, this._flat.length - 1));
    } else {
      this._cursor = clamp(this._cursor, 0, Math.max(0, this._flat.length - 1));
    }

    this._updateHeaderCounts();
    this._buildVirtualLayout();
    if (this._viewMode === 'grid') {
      this._renderVisibleGridRows();
      this._ensureCursorVisible();
    } else {
      this._renderLoupe();
    }
    this._renderSidebar();
  }

  _updateHeaderCounts() {
    const el = this.querySelector('.photo-counter');
    if (el) {
      if (this._query) {
        el.textContent = `${this._flat.length.toLocaleString()} / ${this._allPhotos.length.toLocaleString()} photos`;
      } else {
        el.textContent = `${this._allPhotos.length.toLocaleString()} photos`;
      }
    }
    const selEl = this.querySelector('.selection-badge');
    if (selEl) {
      if (this._selected.size > 0) {
        selEl.style.display = 'inline-block';
        selEl.textContent = `${this._selected.size} selected`;
      } else {
        selEl.style.display = 'none';
      }
    }
    const trashBtn = this.querySelector('.trash-pill-btn');
    if (trashBtn) {
      if (this._trashCount > 0 || this._trashUndoStack.length > 0) {
        trashBtn.style.display = 'inline-flex';
        trashBtn.textContent = `🗑 ${this._trashCount}`;
        trashBtn.title =
          this._trashUndoStack.length > 0
            ? `Trash (${this._trashCount}) — click or press u to undo last delete`
            : `${this._trashCount} trashed photo(s) in ~/Pictures/trash/`;
      } else {
        trashBtn.style.display = 'none';
      }
    }
    const colsEl = this.querySelector('.cols-label');
    if (colsEl) {
      colsEl.textContent = this._viewMode === 'loupe' ? '1-Up' : `${this._cols} across`;
    }
    const viewBtn = this.querySelector('.toggle-view-btn');
    if (viewBtn) {
      viewBtn.textContent = this._viewMode === 'loupe' ? 'Grid (Esc)' : '1-Up (Enter)';
      viewBtn.classList.toggle('active', this._viewMode === 'loupe');
    }
    const albBtn = this.querySelector('.toggle-albums-btn');
    if (albBtn) {
      albBtn.classList.toggle('active', this._hideAlbumPhotos);
      albBtn.textContent = this._hideAlbumPhotos ? 'Hide Albums (A)' : 'All Photos (A)';
    }
    const crumb = this.querySelector('.album-breadcrumb');
    const crumbTitle = this.querySelector('.album-crumb-title');
    if (crumb && crumbTitle) {
      if (this._activeAlbum) {
        crumb.style.display = 'flex';
        const name = this._activeAlbum.replace(/^Album\|/, '');
        crumbTitle.textContent = `📁 ${name} (${this._flat.length} photos)`;
      } else {
        crumb.style.display = 'none';
      }
    }
  }

  // Virtualized Grid Layout
  _buildVirtualLayout() {
    const pad = 16;
    const gap = 10;
    const width = Math.max(320, (this._gridScroll?.clientWidth || 1100) - pad * 2);
    this._lastGridWidth = this._gridScroll?.clientWidth || 1100;

    const cols = clamp(this._cols, 1, 10);
    const cellW = Math.floor((width - gap * (cols - 1)) / cols);
    const metaH = cols >= 8 ? 22 : 30;
    const cellH = Math.round(cellW * 0.78) + metaH;

    const rows = [];
    const map = new Map();
    let y = 8;

    // Render clickable Album Cards at the top when in main library view (not drilled into an album or searching)
    if (!this._activeAlbum && !this._query && this._albums.length > 0) {
      rows.push({
        type: 'header',
        title: 'Albums',
        count: this._albums.length,
        top: y,
        height: 36,
      });
      y += 36;

      const albCols = clamp(Math.max(3, this._cols), 3, 8);
      const albW = Math.floor((width - gap * (albCols - 1)) / albCols);
      const albH = Math.round(albW * 0.68) + 42;
      for (let i = 0; i < this._albums.length; i += albCols) {
        const slice = this._albums.slice(i, i + albCols);
        rows.push({
          type: 'albums',
          items: slice,
          top: y,
          height: albH,
          cellW: albW,
          cellH: albH,
          gap,
          pad,
        });
        y += albH + gap;
      }
      y += 10;
    }

    for (const sec of this._sections) {
      rows.push({
        type: 'header',
        title: sec.title,
        count: sec.count,
        top: y,
        height: 36,
      });
      y += 36;

      for (let i = 0; i < sec.items.length; i += cols) {
        const slice = sec.items.slice(i, i + cols);
        const startFlat = sec.startIndex + i;
        const rowTop = y;
        const rowHeight = cellH;
        rows.push({
          type: 'photos',
          items: slice,
          startFlat,
          top: rowTop,
          height: rowHeight,
          cellW,
          cellH,
          gap,
          pad,
        });
        for (let k = 0; k < slice.length; k++) {
          map.set(startFlat + k, { top: rowTop, bottom: rowTop + rowHeight });
        }
        y += rowHeight + gap;
      }
      y += 8;
    }

    this._vRows = rows;
    this._photoRowMap = map;
    this._totalHeight = Math.max(y + 24, 120);
    if (this._gridStage) {
      this._gridStage.style.height = `${this._totalHeight}px`;
    }
  }

  _renderVisibleGridRows() {
    if (!this._gridStage || this._viewMode !== 'grid') return;
    if (this._flat.length === 0 && (this._activeAlbum || this._query || this._albums.length === 0)) {
      this._gridStage.innerHTML = `<div class="empty-state">No matching JPEG photos found.</div>`;
      return;
    }

    const scrollTop = this._gridScroll.scrollTop;
    const viewH = this._gridScroll.clientHeight || 800;
    const minY = scrollTop - 500;
    const maxY = scrollTop + viewH + 500;

    // Binary search first row whose bottom >= minY
    let lo = 0;
    let hi = this._vRows.length - 1;
    let startIdx = 0;
    while (lo <= hi) {
      const mid = (lo + hi) >> 1;
      const r = this._vRows[mid];
      if (r.top + r.height >= minY) {
        startIdx = mid;
        hi = mid - 1;
      } else {
        lo = mid + 1;
      }
    }

    const thumbReqSize = this._cols <= 2 ? 900 : this._cols <= 4 ? 560 : 380;
    const htmlParts = [];

    for (let i = startIdx; i < this._vRows.length; i++) {
      const row = this._vRows[i];
      if (row.top > maxY) break;

      if (row.type === 'header') {
        htmlParts.push(`
          <div class="v-sec-header" style="top:${row.top}px;height:${row.height}px">
            <span class="sec-title">${escapeHTML(row.title)}</span>
            <span class="sec-count">${row.count}</span>
          </div>
        `);
      } else if (row.type === 'albums') {
        for (let k = 0; k < row.items.length; k++) {
          const alb = row.items[k];
          const left = row.pad + k * (row.cellW + row.gap);
          const imgH = row.cellH - 42;
          const rangeLabel =
            alb.minYm && alb.maxYm
              ? alb.minYm === alb.maxYm
                ? alb.minYm
                : `${alb.minYm} – ${alb.maxYm}`
              : '';
          htmlParts.push(`
            <div class="album-card" data-album="${escapeAttr(alb.fullTag)}"
                 style="top:${row.top}px;left:${left}px;width:${row.cellW}px;height:${row.cellH}px">
              <div class="album-cover-box" style="height:${imgH}px">
                <img src="${thumbURL(alb.coverPhoto.rel, alb.coverPhoto.v, 420)}" loading="lazy" decoding="async" alt="" />
                <span class="album-count-pill">${alb.count}</span>
              </div>
              <div class="album-card-meta">
                <div class="album-card-title" title="${escapeAttr(alb.name)}">📁 ${escapeHTML(alb.name)}</div>
                <div class="album-card-dates">${escapeHTML(rangeLabel)}</div>
              </div>
            </div>
          `);
        }
      } else {
        for (let k = 0; k < row.items.length; k++) {
          const p = row.items[k];
          const flatIdx = row.startFlat + k;
          const left = row.pad + k * (row.cellW + row.gap);
          const isCur = flatIdx === this._cursor;
          const isSel = this._selected.has(p.rel);
          const imgH = row.cellH - (this._cols >= 8 ? 22 : 30);

          const stars = p.rating > 0 ? '★'.repeat(p.rating) : p.rating < 0 ? '✕' : '';
          const userTags = (p.tags || []).filter((t) => !t.startsWith('AI|'));
          const tagBadge =
            userTags.length > 0
              ? `<span class="card-tag-pill">${escapeHTML(userTags[0].replace(/^Album\|/, '📁 '))}${userTags.length > 1 ? ` +${userTags.length - 1}` : ''}</span>`
              : '';

          htmlParts.push(`
            <div class="photo-card ${isCur ? 'cursor' : ''} ${isSel ? 'selected' : ''}"
                 data-idx="${flatIdx}"
                 style="top:${row.top}px;left:${left}px;width:${row.cellW}px;height:${row.cellH}px">
              <div class="card-img-box" style="height:${imgH}px">
                <img src="${thumbURL(p.rel, p.v, thumbReqSize)}" loading="lazy" decoding="async" alt="" />
                ${p.hasOrig ? `<span class="card-orig-badge" title="Original saved in ~/Pictures/originals/">ORIG</span>` : ''}
                ${isSel ? `<span class="card-sel-check">✓</span>` : ''}
                ${p.desc ? `<span class="card-desc-dot" title="${escapeAttr(p.desc)}">💬</span>` : ''}
              </div>
              <div class="card-footer">
                <span class="card-stars">${stars}</span>
                ${this._cols <= 7 ? tagBadge : ''}
                <span class="card-name" title="${escapeAttr(p.rel)}">${escapeHTML(p.date ? p.date.slice(0, 10) : p.rel.split('/').pop())}</span>
              </div>
            </div>
          `);
        }
      }
    }

    this._gridStage.innerHTML = htmlParts.join('');
    this._gridStage.querySelectorAll('.album-card').forEach((el) => {
      el.addEventListener('click', () => {
        this.openAlbum(el.dataset.album);
      });
    });
    this._gridStage.querySelectorAll('.photo-card').forEach((el) => {
      el.addEventListener('click', (e) => {
        const idx = Number(el.dataset.idx);
        if (e.shiftKey) {
          const from = this._cursor;
          const [a, b] = from <= idx ? [from, idx] : [idx, from];
          for (let i = a; i <= b; i++) this._selected.add(this._flat[i].rel);
        } else if (e.ctrlKey || e.metaKey) {
          const rel = this._flat[idx].rel;
          if (this._selected.has(rel)) this._selected.delete(rel);
          else this._selected.add(rel);
        }
        this.setCursor(idx);
      });
      el.addEventListener('dblclick', (e) => {
        const idx = Number(el.dataset.idx);
        this.setCursor(idx);
        this.toggleLoupe(true);
      });
    });
  }

  _ensureCursorVisible() {
    if (this._viewMode !== 'grid') return;
    const pos = this._photoRowMap.get(this._cursor);
    if (!pos) return;
    const st = this._gridScroll.scrollTop;
    const vh = this._gridScroll.clientHeight || 600;
    const margin = 44;
    if (pos.top - margin < st) {
      this._gridScroll.scrollTop = Math.max(0, pos.top - margin);
    } else if (pos.bottom + margin > st + vh) {
      this._gridScroll.scrollTop = pos.bottom + margin - vh;
    }
  }

  // 1-Up Loupe View
  _renderLoupe() {
    if (this._viewMode !== 'loupe') return;
    const p = this._flat[this._cursor];
    if (!p) {
      this._loupeImg.removeAttribute('src');
      return;
    }
    const showOrig = this._compareOrig && p.hasOrig;
    const v = showOrig ? p.origV || p.v : p.v;
    this._loupeImg.src = imageURL(p.rel, v, showOrig ? 'orig' : 'current');
    this._applyLoupeZoomTransform();

    // Preload neighbors for instant h/l stepping
    for (const delta of [-1, 1]) {
      const nb = this._flat[this._cursor + delta];
      if (nb) {
        const pre = new Image();
        pre.src = imageURL(nb.rel, nb.v);
      }
    }

    const stars = p.rating > 0 ? '★'.repeat(p.rating) : '';
    const hud = this.querySelector('.loupe-hud');
    if (hud) {
      hud.innerHTML = `
        <span>${this._cursor + 1} / ${this._flat.length}</span>
        <span>${escapeHTML(p.rel)}</span>
        <span>${escapeHTML(p.date || '')}</span>
        ${stars ? `<span class="hud-stars">${stars}</span>` : ''}
        ${showOrig ? `<span class="hud-orig-active">SHOWING ORIGINAL (press p for Edited)</span>` : p.hasOrig ? `<span class="hud-orig-pill">ORIG saved (p compare · U revert)</span>` : ''}
        ${this._pixelZoom ? `<span class="hud-zoom-pill">100% 1:1 (hjkl pan · z fit)</span>` : ''}
      `;
    }
  }

  _applyLoupeZoomTransform() {
    if (!this._loupeImg) return;
    if (this._pixelZoom) {
      this._loupeImg.classList.add('pixel-zoom');
      this._loupeImg.style.transform = `translate(${this._panX}px, ${this._panY}px)`;
    } else {
      this._loupeImg.classList.remove('pixel-zoom');
      this._loupeImg.style.transform = '';
    }
  }

  // Right Metadata & Original-Thumbnail Sidebar
  _renderSidebar() {
    this._sidebar.style.display = this._sidebarOpen ? 'flex' : 'none';
    if (!this._sidebarOpen) return;

    const p = this._flat[this._cursor];
    if (!p) {
      this._sidebarContent.innerHTML = `<div class="sidebar-empty">No photo selected</div>`;
      return;
    }

    const batchCount = this._selected.size;
    const targetLabel =
      batchCount > 1 ? `${batchCount} selected photos (cursor: ${p.rel})` : p.rel;
    const userTags = (p.tags || []).filter((t) => !t.startsWith('AI|'));
    const aiTags = (p.tags || []).filter((t) => t.startsWith('AI|'));
    const mapsURL = p.hasGps
      ? `https://www.google.com/maps/search/?api=1&query=${p.lat.toFixed(6)},${p.lon.toFixed(6)}`
      : '';

    this._sidebarContent.innerHTML = `
      <div class="sb-block">
        <div class="sb-path" title="${escapeAttr(p.rel)}">${escapeHTML(targetLabel)}</div>
        <div class="sb-meta-grid">
          <div><span class="sb-k">Date</span><span class="sb-v">${escapeHTML(p.date || '—')}</span></div>
          <div><span class="sb-k">Size</span><span class="sb-v">${p.w && p.h ? `${p.w} × ${p.h}` : '—'}</span></div>
          ${p.cam ? `<div class="sb-span2"><span class="sb-k">Camera</span><span class="sb-v">${escapeHTML(p.cam)}</span></div>` : ''}
          ${
            p.hasGps
              ? `<div class="sb-span2 sb-gps-row">
                   <div>
                     <span class="sb-k">GPS</span>
                     <span class="sb-v sb-gps-coords">${p.lat.toFixed(5)}, ${p.lon.toFixed(5)}</span>
                   </div>
                   <a class="btn btn-xs btn-secondary sb-map-link" href="${escapeAttr(mapsURL)}" target="_blank" rel="noopener noreferrer" title="Open location in Google Maps">Map ↗</a>
                 </div>`
              : ''
          }
        </div>
      </div>

      <div class="sb-block">
        <div class="sb-label-row">
          <span class="sb-title">Rating (1–5, 0)</span>
        </div>
        <star-rating value="${p.rating || 0}"></star-rating>
      </div>

      <div class="sb-block">
        <div class="sb-label-row">
          <span class="sb-title">Tags & Albums</span>
          <div class="sb-mini-btns">
            <button type="button" class="btn btn-xs sb-add-album-btn" title="Add Album (a)">+ Album (a)</button>
            <button type="button" class="btn btn-xs sb-add-tag-btn" title="Edit tags (t)">+ Tag (t)</button>
          </div>
        </div>
        <div class="sb-tags-wrap">
          ${
            userTags.length === 0
              ? `<span class="muted-hint">No user tags</span>`
              : userTags
                  .map(
                    (t) => `
                <span class="tag-chip ${t.startsWith('Album|') ? 'album-chip' : ''}" data-filter-tag="${escapeAttr(t)}" title="Click to filter by ${escapeAttr(t)}">
                  ${escapeHTML(t)}
                  <button type="button" class="chip-x sb-remove-tag" data-tag="${escapeAttr(t)}" title="Remove tag">×</button>
                </span>`,
                  )
                  .join('')
          }
        </div>
      </div>

      ${
        p.aiDesc || aiTags.length > 0
          ? `<div class="sb-block sb-ai-block">
               <div class="sb-label-row">
                 <span class="sb-title">AI Keywords & Summary</span>
               </div>
               ${p.aiDesc ? `<div class="sb-ai-summary">${escapeHTML(p.aiDesc)}</div>` : ''}
               <div class="sb-tags-wrap">
                 ${aiTags
                   .map(
                     (t) => `
                   <span class="tag-chip ai-chip" data-filter-tag="${escapeAttr(t)}" title="Click to filter by ${escapeAttr(t)}">
                     ${escapeHTML(t.replace(/^AI\|/, '').replace(/\|/g, ': '))}
                     <button type="button" class="chip-x sb-remove-tag" data-tag="${escapeAttr(t)}" title="Remove tag">×</button>
                   </span>`,
                   )
                   .join('')}
               </div>
             </div>`
          : ''
      }

      <div class="sb-block">
        <div class="sb-label-row">
          <span class="sb-title">Comment (m)</span>
        </div>
        <textarea class="sb-comment-box" rows="3" placeholder="Add photo comment / description…">${escapeHTML(p.desc || '')}</textarea>
        <div class="sb-comment-actions">
          <button type="button" class="btn btn-xs btn-secondary sb-save-comment-btn">Save Comment</button>
        </div>
      </div>

      <div class="sb-block">
        <div class="sb-label-row"><span class="sb-title">Quick Edit</span></div>
        <div class="sb-action-grid">
          <button type="button" class="btn btn-secondary btn-sm sb-rot-ccw" title="Lossless 90° CCW (R)">↺ 90° (R)</button>
          <button type="button" class="btn btn-secondary btn-sm sb-rot-cw" title="Lossless 90° CW (r)">↻ 90° (r)</button>
          <button type="button" class="btn btn-primary btn-sm sb-crop-btn" title="Crop & Horizon Straighten (c)">Crop / Horizon (c)</button>
          <button type="button" class="btn btn-primary btn-sm sb-curve-btn" title="Brightness & Tone Curve (b)">Brightness / Curve (b)</button>
          <button type="button" class="btn btn-danger-outline btn-sm sb-span2 sb-trash-btn" title="Move to ~/Pictures/trash/ (x, press u to undo)">🗑 Move to Trash (x)</button>
        </div>
      </div>

      <orig-card></orig-card>

      <div class="sb-block sb-external-block">
        <div class="sb-label-row"><span class="sb-title">External Apps</span></div>
        <div class="sb-action-grid">
          <button type="button" class="btn btn-secondary btn-xs sb-open-dt" title="Open in Darktable (gd)">Darktable (gd)</button>
          <button type="button" class="btn btn-secondary btn-xs sb-open-gimp" title="Backup original & open in GIMP (ge)">GIMP (ge)</button>
          <button type="button" class="btn btn-secondary btn-xs sb-rescan" title="Rescan disk after external edit (gr)">Rescan Disk (gr)</button>
        </div>
      </div>
    `;

    const origCard = this._sidebarContent.querySelector('orig-card');
    if (origCard) {
      origCard.setConfig({
        photo: p,
        mode: 'viewer',
        comparing: this._compareOrig,
      });
    }

    this._sidebarContent.querySelector('.sb-add-tag-btn').addEventListener('click', () =>
      this.openTagModal(''),
    );
    this._sidebarContent.querySelector('.sb-add-album-btn').addEventListener('click', () =>
      this.openTagModal('Album|'),
    );

    this._sidebarContent.querySelectorAll('.tag-chip[data-filter-tag]').forEach((chip) => {
      chip.addEventListener('click', (e) => {
        if (e.target.classList.contains('sb-remove-tag')) return;
        const t = chip.dataset.filterTag;
        const filterInp = this.querySelector('.filter-input');
        filterInp.value = t.includes(' ') ? `tag:"${t}"` : `tag:${t}`;
        this._query = filterInp.value;
        this.querySelector('.clear-filter-btn').style.display = 'inline-block';
        this._recomputeView(true);
      });
    });

    this._sidebarContent.querySelectorAll('.sb-remove-tag').forEach((btn) => {
      btn.addEventListener('click', (e) => {
        e.stopPropagation();
        this.modifyTags({ paths: this.targetPaths(), removeTags: [btn.dataset.tag] });
      });
    });

    const commentBox = this._sidebarContent.querySelector('.sb-comment-box');
    const saveComment = () => {
      this.saveDescription(commentBox.value);
    };
    this._sidebarContent.querySelector('.sb-save-comment-btn').addEventListener('click', saveComment);
    commentBox.addEventListener('keydown', (e) => {
      e.stopPropagation();
      if (e.key === 'Escape') {
        commentBox.value = p.desc || '';
        commentBox.blur();
        this._gridScroll.focus();
      } else if (e.key === 'Enter' && !e.shiftKey) {
        e.preventDefault();
        saveComment();
        commentBox.blur();
        this._gridScroll.focus();
      }
    });

    this._sidebarContent.querySelector('.sb-rot-cw').addEventListener('click', () =>
      this.rotateLossless(90),
    );
    this._sidebarContent.querySelector('.sb-rot-ccw').addEventListener('click', () =>
      this.rotateLossless(270),
    );
    this._sidebarContent.querySelector('.sb-crop-btn').addEventListener('click', () =>
      this.openEditor('crop'),
    );
    this._sidebarContent.querySelector('.sb-curve-btn').addEventListener('click', () =>
      this.openEditor('tone'),
    );
    this._sidebarContent.querySelector('.sb-trash-btn').addEventListener('click', () =>
      this.trashSelected(),
    );
    this._sidebarContent.querySelector('.sb-open-dt').addEventListener('click', () =>
      this.openExternal('darktable', false),
    );
    this._sidebarContent.querySelector('.sb-open-gimp').addEventListener('click', () =>
      this.openExternal('gimp', true),
    );
    this._sidebarContent.querySelector('.sb-rescan').addEventListener('click', () =>
      this.loadPhotos(true),
    );
  }

  // Actions & Navigation
  targetPaths() {
    if (this._selected.size > 0) return Array.from(this._selected);
    const cur = this._flat[this._cursor];
    return cur ? [cur.rel] : [];
  }

  targetPhotos() {
    return this.targetPaths()
      .map((r) => this._byRel.get(r))
      .filter(Boolean);
  }

  setCursor(idx) {
    if (this._flat.length === 0) return;
    const prev = this._cursor;
    this._cursor = clamp(idx, 0, this._flat.length - 1);
    if (this._cursor !== prev) {
      this._compareOrig = false;
      this._panX = 0;
      this._panY = 0;
    }

    if (this._visualRangeAnchor >= 0) {
      this._selected.clear();
      const [a, b] =
        this._visualRangeAnchor <= this._cursor
          ? [this._visualRangeAnchor, this._cursor]
          : [this._cursor, this._visualRangeAnchor];
      for (let i = a; i <= b; i++) {
        this._selected.add(this._flat[i].rel);
      }
    }

    this._updateHeaderCounts();
    if (this._viewMode === 'grid') {
      this._ensureCursorVisible();
      this._renderVisibleGridRows();
    } else {
      this._renderLoupe();
    }
    this._renderSidebar();
  }

  moveCursor(delta) {
    this.setCursor(this._cursor + delta);
  }

  zoomStep(colDelta) {
    if (this._viewMode === 'loupe') {
      if (colDelta > 0) {
        this.toggleLoupe(false);
      }
      return;
    }
    if (colDelta < 0 && this._cols === 1) {
      this.toggleLoupe(true);
      return;
    }
    this._cols = clamp(this._cols + colDelta, 1, 10);
    this._updateHeaderCounts();
    this._buildVirtualLayout();
    this._renderVisibleGridRows();
    this._ensureCursorVisible();
  }

  toggleLoupe(force) {
    const next = force !== undefined ? (force ? 'loupe' : 'grid') : this._viewMode === 'grid' ? 'loupe' : 'grid';
    if (next === 'loupe' && this._flat.length === 0) return;
    this._viewMode = next;
    this._pixelZoom = false;
    this._panX = 0;
    this._panY = 0;
    this._compareOrig = false;

    this._gridScroll.style.display = next === 'grid' ? 'block' : 'none';
    this._loupeStage.style.display = next === 'loupe' ? 'flex' : 'none';
    this._updateHeaderCounts();

    if (next === 'loupe') {
      this._renderLoupe();
    } else {
      this._buildVirtualLayout();
      this._renderVisibleGridRows();
      this._ensureCursorVisible();
    }
  }

  toggleHideAlbumPhotos() {
    this._hideAlbumPhotos = !this._hideAlbumPhotos;
    this._recomputeView(false);
    this.showToast(
      this._hideAlbumPhotos
        ? 'Hiding album photos from main timeline (click an Album card to view)'
        : 'Showing all photos (including album photos) in timeline',
    );
  }

  openAlbum(fullTag) {
    if (!fullTag) return;
    this._activeAlbum = fullTag;
    this._selected.clear();
    this._visualRangeAnchor = -1;
    this._cursor = 0;
    if (this._gridScroll) this._gridScroll.scrollTop = 0;
    this._recomputeView(true);
  }

  exitAlbum() {
    if (!this._activeAlbum) return;
    this._activeAlbum = null;
    this._selected.clear();
    this._visualRangeAnchor = -1;
    this._cursor = 0;
    if (this._viewMode === 'loupe') this.toggleLoupe(false);
    if (this._gridScroll) this._gridScroll.scrollTop = 0;
    this._recomputeView(true);
  }

  toggleSidebar() {
    this._sidebarOpen = !this._sidebarOpen;
    this.querySelector('.toggle-sidebar-btn').classList.toggle('active', this._sidebarOpen);
    this._renderSidebar();
    if (this._viewMode === 'grid') {
      this._buildVirtualLayout();
      this._renderVisibleGridRows();
    }
  }

  toggleCompareOriginal() {
    const p = this._flat[this._cursor];
    if (!p || !p.hasOrig) {
      this.showToast('No saved original for this photo');
      return;
    }
    if (this._viewMode === 'grid') {
      this.toggleLoupe(true);
    }
    this._compareOrig = !this._compareOrig;
    this._renderLoupe();
    this._renderSidebar();
  }

  cycleSortMode() {
    const idx = SORT_MODES.findIndex((m) => m.id === this._sortMode);
    const next = SORT_MODES[(idx + 1) % SORT_MODES.length];
    this._sortMode = next.id;
    this.querySelector('.sort-select').value = next.id;
    this._recomputeView(false);
    this.showToast(`Sorted by ${next.label}`);
  }

  openEditor(focusSection = 'crop') {
    const p = this._flat[this._cursor];
    if (!p) return;
    this._editor.open(p, focusSection);
  }

  openTagModal(prefix = '') {
    const paths = this.targetPaths();
    if (paths.length === 0) return;
    this._tagModal.open({
      paths,
      photos: this.targetPhotos(),
      allKnownTags: this._knownTags,
      initialPrefix: prefix,
    });
  }

  async rotateLossless(degrees) {
    const paths = this.targetPaths();
    if (paths.length === 0) return;
    try {
      const resp = await fetch('/api/rotate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ paths, degrees }),
      });
      const data = await resp.json();
      if (!resp.ok) throw new Error(data.error || `HTTP ${resp.status}`);
      this._applyUpdatedItems(data.updated || []);
      const dir = degrees === 90 ? '90° CW' : '90° CCW';
      this.showToast(`Rotated ${paths.length} photo${paths.length > 1 ? 's' : ''} ${dir} (lossless)`);
    } catch (err) {
      this.showToast(`Rotate failed: ${err.message}`, true);
    }
  }

  async setRating(rating) {
    const paths = this.targetPaths();
    if (paths.length === 0) return;
    try {
      const resp = await fetch('/api/metadata', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ paths, rating }),
      });
      const data = await resp.json();
      if (!resp.ok) throw new Error(data.error || `HTTP ${resp.status}`);
      this._applyUpdatedItems(data.updated || []);
      const label = rating > 0 ? '★'.repeat(rating) : 'Unrated';
      this.showToast(`Rated ${paths.length > 1 ? `${paths.length} photos ` : ''}${label}`);
    } catch (err) {
      this.showToast(`Rating failed: ${err.message}`, true);
    }
  }

  async modifyTags({ paths, addTags = [], removeTags = [] }) {
    try {
      const resp = await fetch('/api/metadata', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ paths, addTags, removeTags }),
      });
      const data = await resp.json();
      if (!resp.ok) throw new Error(data.error || `HTTP ${resp.status}`);
      this._applyUpdatedItems(data.updated || []);
      this._rebuildKnownTags();
    } catch (err) {
      this.showToast(`Tag update failed: ${err.message}`, true);
    }
  }

  async saveDescription(description) {
    const paths = this.targetPaths();
    if (paths.length === 0) return;
    try {
      const resp = await fetch('/api/metadata', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ paths, description }),
      });
      const data = await resp.json();
      if (!resp.ok) throw new Error(data.error || `HTTP ${resp.status}`);
      this._applyUpdatedItems(data.updated || []);
      this.showToast('Saved comment to XMP');
    } catch (err) {
      this.showToast(`Comment save failed: ${err.message}`, true);
    }
  }

  async revertSelected() {
    const paths = this.targetPaths().filter((r) => this._byRel.get(r)?.hasOrig);
    if (paths.length === 0) {
      this.showToast('No saved original to revert for current selection');
      return;
    }
    try {
      const resp = await fetch('/api/revert', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ paths }),
      });
      const data = await resp.json();
      if (!resp.ok) throw new Error(data.error || `HTTP ${resp.status}`);
      this._compareOrig = false;
      this._applyUpdatedItems(data.updated || []);
      this.showToast(
        `Reverted ${paths.length} photo${paths.length > 1 ? 's' : ''} to untouched original`,
      );
    } catch (err) {
      this.showToast(`Revert failed: ${err.message}`, true);
    }
  }

  async trashSelected() {
    const paths = this.targetPaths();
    if (paths.length === 0) return;

    const prevCursor = this._cursor;
    const targetSet = new Set(paths);

    // Cute poof animation before removing from the active view
    const animEls = [];
    if (this._viewMode === 'loupe') {
      if (this._loupeImg) {
        this._loupeImg.classList.add('trashing');
        animEls.push(this._loupeImg);
      }
    } else if (this._gridStage) {
      this._gridStage.querySelectorAll('.photo-card').forEach((card) => {
        const idx = Number(card.dataset.idx);
        const item = this._flat[idx];
        if (item && targetSet.has(item.rel)) {
          card.classList.add('trashing');
          animEls.push(card);
        }
      });
    }

    const animDelay = animEls.length > 0 ? new Promise((r) => setTimeout(r, 250)) : Promise.resolve();

    try {
      const [resp] = await Promise.all([
        fetch('/api/trash', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ paths }),
        }),
        animDelay,
      ]);
      const data = await resp.json();
      if (!resp.ok) throw new Error(data.error || `HTTP ${resp.status}`);

      for (const el of animEls) el.classList.remove('trashing');

      this._trashCount = data.trashCount ?? this._trashCount + paths.length;
      this._trashUndoStack.push({ paths, prevCursor });

      for (const rel of paths) {
        this._byRel.delete(rel);
        this._selected.delete(rel);
      }
      this._visualRangeAnchor = -1;
      this._allPhotos = this._allPhotos.filter((p) => !targetSet.has(p.rel));
      this._rebuildKnownTags();
      this._recomputeView(false);

      this.showToast(
        `Moved ${paths.length} photo${paths.length > 1 ? 's' : ''} to trash`,
        false,
        { label: 'Undo (u)', onClick: () => this.undoLastTrash() },
      );
    } catch (err) {
      for (const el of animEls) el.classList.remove('trashing');
      this.showToast(`Trash failed: ${err.message}`, true);
    }
  }

  async undoLastTrash() {
    const entry = this._trashUndoStack.pop();
    if (!entry || entry.paths.length === 0) {
      this.showToast('Nothing to undo');
      return;
    }
    try {
      const resp = await fetch('/api/untrash', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ paths: entry.paths }),
      });
      const data = await resp.json();
      if (!resp.ok) throw new Error(data.error || `HTTP ${resp.status}`);

      this._trashCount = data.trashCount ?? Math.max(0, this._trashCount - entry.paths.length);
      const restored = data.restored || [];
      this._applyUpdatedItems(restored);
      this._rebuildKnownTags();

      if (restored.length > 0) {
        const idx = this._flat.findIndex((p) => p.rel === restored[0].rel);
        if (idx >= 0) this.setCursor(idx);
      }
      this.showToast(
        `Restored ${restored.length} photo${restored.length > 1 ? 's' : ''} from trash`,
      );
    } catch (err) {
      this._trashUndoStack.push(entry);
      this.showToast(`Undo failed: ${err.message}`, true);
    }
  }

  async openExternal(app, backupOriginal) {
    const p = this._flat[this._cursor];
    if (!p) return;
    try {
      const resp = await fetch('/api/open-external', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ path: p.rel, app, backupOriginal }),
      });
      const data = await resp.json();
      if (!resp.ok) throw new Error(data.error || `HTTP ${resp.status}`);
      if (data.item) this._applyUpdatedItems([data.item]);
      this.showToast(`Opened in ${app} (press gr to rescan when done)`);
    } catch (err) {
      this.showToast(`Open ${app} failed: ${err.message}`, true);
    }
  }

  _applyUpdatedItems(updated) {
    for (const it of updated) {
      this._byRel.set(it.rel, it);
      const idx = this._allPhotos.findIndex((p) => p.rel === it.rel);
      if (idx >= 0) this._allPhotos[idx] = it;
      else this._allPhotos.push(it);
    }
    this._recomputeView(false);
  }

  _rebuildKnownTags() {
    const counts = new Map();
    for (const p of this._allPhotos) {
      for (const t of p.tags || []) {
        counts.set(t, (counts.get(t) || 0) + 1);
      }
    }
    this._knownTags = Array.from(counts.entries())
      .map(([tag, count]) => ({ tag, count }))
      .sort((a, b) => b.count - a.count || a.tag.localeCompare(b.tag));
  }

  showToast(msg, isError = false, action = null) {
    const el = this.querySelector('.toast-banner');
    if (!el) return;
    el.innerHTML = '';
    const span = document.createElement('span');
    span.textContent = msg;
    el.appendChild(span);
    if (action && action.label && typeof action.onClick === 'function') {
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'toast-action-btn';
      btn.textContent = action.label;
      btn.addEventListener('click', () => {
        el.style.display = 'none';
        action.onClick();
      });
      el.appendChild(btn);
    }
    el.className = 'toast-banner' + (isError ? ' error' : '');
    el.style.display = 'flex';
    clearTimeout(this._toastTimer);
    this._toastTimer = setTimeout(() => {
      el.style.display = 'none';
    }, action ? 5500 : 3200);
  }

  _pageStepCount(fraction = 1) {
    if (this._viewMode !== 'grid') {
      return Math.max(1, Math.round(16 * fraction));
    }
    const sampleRow = this._vRows.find((r) => r.type === 'photos');
    const rowH = sampleRow ? sampleRow.height + sampleRow.gap : 200;
    const viewH = this._gridScroll?.clientHeight || 600;
    const visibleRows = Math.max(1, Math.floor(viewH / rowH));
    return Math.max(this._cols, Math.round(visibleRows * fraction) * this._cols);
  }

  // Global VI Keybindings
  _bindGlobalKeys() {
    window.addEventListener('keydown', (e) => {
      // 1. Modal delegations
      if (this._editor?.isOpen) {
        this._editor.handleKeyDown(e);
        return;
      }
      if (this._tagModal?.isOpen) {
        if (e.key === 'Escape') this._tagModal.close();
        return;
      }
      if (this._viHelp?.isOpen) {
        if (e.key === 'Escape' || e.key === '?' || e.key === 'q') {
          e.preventDefault();
          this._viHelp.toggle(false);
        }
        return;
      }

      // Ignore when typing in filter input or comment textarea
      const tag = e.target?.tagName;
      if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') {
        return;
      }

      // Handle `g` prefix sequences: gg (top), gd (darktable), ge/gp (gimp), gr (rescan)
      if (this._pendingG) {
        this._pendingG = false;
        clearTimeout(this._pendingGTimer);
        e.preventDefault();
        if (e.key === 'g') {
          this.setCursor(0);
        } else if (e.key === 'd') {
          this.openExternal('darktable', false);
        } else if (e.key === 'e' || e.key === 'p') {
          this.openExternal('gimp', true);
        } else if (e.key === 'r') {
          this.loadPhotos(true);
        }
        return;
      }

      if (e.ctrlKey && e.key.toLowerCase() === 'f') {
        e.preventDefault();
        this.moveCursor(this._pageStepCount(1));
        return;
      }
      if (e.ctrlKey && e.key.toLowerCase() === 'b') {
        e.preventDefault();
        this.moveCursor(-this._pageStepCount(1));
        return;
      }
      if (e.ctrlKey && e.key.toLowerCase() === 'd') {
        e.preventDefault();
        this.moveCursor(this._pageStepCount(0.5));
        return;
      }
      if (e.ctrlKey && e.key.toLowerCase() === 'u') {
        e.preventDefault();
        this.moveCursor(-this._pageStepCount(0.5));
        return;
      }

      // 100% pixel zoom panning with hjkl in Loupe
      if (this._viewMode === 'loupe' && this._pixelZoom && ['h', 'j', 'k', 'l'].includes(e.key)) {
        e.preventDefault();
        const panStep = 70;
        if (e.key === 'h') this._panX += panStep;
        if (e.key === 'l') this._panX -= panStep;
        if (e.key === 'k') this._panY += panStep;
        if (e.key === 'j') this._panY -= panStep;
        this._applyLoupeZoomTransform();
        return;
      }

      switch (e.key) {
        case 'h':
        case 'ArrowLeft':
          e.preventDefault();
          this.moveCursor(-1);
          break;
        case 'l':
        case 'ArrowRight':
          e.preventDefault();
          this.moveCursor(+1);
          break;
        case 'j':
        case 'ArrowDown':
          e.preventDefault();
          this.moveCursor(this._viewMode === 'grid' ? this._cols : +1);
          break;
        case 'k':
        case 'ArrowUp':
          e.preventDefault();
          this.moveCursor(this._viewMode === 'grid' ? -this._cols : -1);
          break;
        case 'g':
          e.preventDefault();
          this._pendingG = true;
          this._pendingGTimer = setTimeout(() => {
            this._pendingG = false;
          }, 700);
          break;
        case 'G':
          e.preventDefault();
          this.setCursor(this._flat.length - 1);
          break;
        case 'Enter':
        case 'f':
          e.preventDefault();
          this.toggleLoupe();
          break;
        case ' ':
          e.preventDefault();
          if (this._viewMode === 'loupe') this.moveCursor(+1);
          else this.toggleLoupe(true);
          break;
        case 'Escape':
        case 'q':
          if (this._visualRangeAnchor >= 0 || this._selected.size > 0) {
            e.preventDefault();
            this._visualRangeAnchor = -1;
            this._selected.clear();
            this._updateHeaderCounts();
            this._renderVisibleGridRows();
            this._renderSidebar();
          } else if (this._viewMode === 'loupe') {
            e.preventDefault();
            if (this._pixelZoom) {
              this._pixelZoom = false;
              this._panX = 0;
              this._panY = 0;
              this._renderLoupe();
            } else {
              this.toggleLoupe(false);
            }
          } else if (this._activeAlbum) {
            e.preventDefault();
            this.exitAlbum();
          }
          break;
        case 'Backspace':
          if (this._activeAlbum && this._viewMode === 'grid') {
            e.preventDefault();
            this.exitAlbum();
          }
          break;
        case '+':
        case '=':
          e.preventDefault();
          this.zoomStep(-1);
          break;
        case '-':
          e.preventDefault();
          this.zoomStep(+1);
          break;
        case 'z':
          if (this._viewMode === 'loupe') {
            e.preventDefault();
            this._pixelZoom = !this._pixelZoom;
            this._panX = 0;
            this._panY = 0;
            this._renderLoupe();
          } else {
            e.preventDefault();
            this.toggleLoupe(true);
          }
          break;
        case 'i':
          e.preventDefault();
          this.toggleSidebar();
          break;
        case 'o':
          e.preventDefault();
          this.cycleSortMode();
          break;
        case '/':
          e.preventDefault();
          this.querySelector('.filter-input')?.focus();
          this.querySelector('.filter-input')?.select();
          break;
        case 'r':
          e.preventDefault();
          this.rotateLossless(90);
          break;
        case 'R':
          e.preventDefault();
          this.rotateLossless(270);
          break;
        case 'c':
          e.preventDefault();
          this.openEditor('crop');
          break;
        case 'b':
          e.preventDefault();
          this.openEditor('tone');
          break;
        case 'p':
          e.preventDefault();
          this.toggleCompareOriginal();
          break;
        case 'x':
        case 'Delete':
          e.preventDefault();
          this.trashSelected();
          break;
        case 'u':
          e.preventDefault();
          this.undoLastTrash();
          break;
        case 'U':
          e.preventDefault();
          this.revertSelected();
          break;
        case '0':
        case '1':
        case '2':
        case '3':
        case '4':
        case '5':
          if (!e.ctrlKey && !e.altKey && !e.metaKey) {
            e.preventDefault();
            this.setRating(Number(e.key));
          }
          break;
        case 't':
          e.preventDefault();
          this.openTagModal('');
          break;
        case 'a':
          e.preventDefault();
          this.openTagModal('Album|');
          break;
        case 'A':
          e.preventDefault();
          this.toggleHideAlbumPhotos();
          break;
        case 'm':
          e.preventDefault();
          if (!this._sidebarOpen) this.toggleSidebar();
          setTimeout(() => {
            const box = this.querySelector('.sb-comment-box');
            if (box) {
              box.focus();
              box.setSelectionRange(box.value.length, box.value.length);
            }
          }, 10);
          break;
        case 'v': {
          e.preventDefault();
          this._visualRangeAnchor = -1;
          const cur = this._flat[this._cursor];
          if (cur) {
            if (this._selected.has(cur.rel)) this._selected.delete(cur.rel);
            else this._selected.add(cur.rel);
            this._updateHeaderCounts();
            this._renderVisibleGridRows();
            this._renderSidebar();
          }
          break;
        }
        case 'V': {
          e.preventDefault();
          if (this._visualRangeAnchor >= 0) {
            this._visualRangeAnchor = -1;
            this.showToast('Exited visual range mode');
          } else {
            this._visualRangeAnchor = this._cursor;
            const cur = this._flat[this._cursor];
            if (cur) this._selected.add(cur.rel);
            this._updateHeaderCounts();
            this._renderVisibleGridRows();
            this.showToast('Visual range select (move with hjkl, Esc to clear)');
          }
          break;
        }
        case '?':
          e.preventDefault();
          this._viHelp.toggle();
          break;
      }
    });
  }
}

customElements.define('photo-app', PhotoAppElement);
