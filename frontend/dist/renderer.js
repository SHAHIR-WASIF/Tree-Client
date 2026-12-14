'use strict';

const $ = (sel, root) => (root || document).querySelector(sel);
const $$ = (sel, root) => Array.from((root || document).querySelectorAll(sel));

function esc(s) {
  return String(s == null ? '' : s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}
function fmtBytes(b) {
  b = Number(b) || 0;
  if (b < 1024) return b + ' B';
  if (b < 1048576) return (b / 1024).toFixed(1) + ' KB';
  if (b < 1073741824) return (b / 1048576).toFixed(1) + ' MB';
  return (b / 1073741824).toFixed(2) + ' GB';
}
function fmtNum(n) {
  n = Number(n) || 0;
  return n >= 1000000 ? (n / 1000000).toFixed(1) + 'M' : n >= 1000 ? (n / 1000).toFixed(1) + 'k' : String(n);
}
function fmtSpeed(bps) {
  bps = Number(bps) || 0;
  if (bps < 1024) return bps + ' B/s';
  if (bps < 1048576) return (bps / 1024).toFixed(1) + ' KB/s';
  return (bps / 1048576).toFixed(1) + ' MB/s';
}
const debounce = (fn, ms) => { let t; return (...a) => { clearTimeout(t); t = setTimeout(() => fn(...a), ms); }; };

function toast(msg, kind, ms) {
  const t = document.createElement('div');
  t.className = 'toast ' + (kind || 'ok');
  t.textContent = msg;
  $('#toasts').appendChild(t);
  setTimeout(() => t.classList.add('hide'), ms || 3200);
  setTimeout(() => t.remove(), ms ? ms + 350 : 3550);
}

/* surface unexpected failures instead of dying silently */
window.addEventListener('error', (e) => {
  try { toast('Error: ' + String((e && e.message) || 'unknown').slice(0, 120), 'bad', 5000); } catch (_) {}
});
window.addEventListener('unhandledrejection', (e) => {
  try {
    const r = e && e.reason;
    const msg = r && r.message ? r.message : String(r || 'unknown');
    if (/aborted|cancelled/i.test(msg)) return;
    toast('Error: ' + msg.slice(0, 120), 'bad', 5000);
  } catch (_) {}
});

/* auth.js stores {type, username, uuid, accessToken, skin:string};
   normalize to the {name, mode, uuid, accessToken, skinUrl} UI shape */
function normSession(s) {
  if (!s || typeof s !== 'object') return null;
  if (s.session && typeof s.session === 'object') s = s.session;
  const name = s.name || s.username || s.playerName || '';
  if (!name) return null;
  const mode = s.mode || (s.type === 'elyby' ? 'elyby' : s.type === 'microsoft' ? 'microsoft' : 'offline');
  return {
    name: String(name),
    mode: mode,
    uuid: s.uuid || s.id || String(name),
    accessToken: s.accessToken || s.token || s.access_token || '-',
    skinUrl: (s.skin && (s.skin.url || (typeof s.skin === 'string' ? s.skin : ''))) || '',
  };
}

/* ================= custom tooltips ================= */
let tipEl = null;
let tipTimer = null;
function hideTip() {
  if (tipTimer) { clearTimeout(tipTimer); tipTimer = null; }
  if (tipEl) tipEl.classList.remove('show');
}
function bindTooltips() {
  if (!tipEl) {
    tipEl = document.createElement('div');
    tipEl.className = 'tooltip';
    tipEl.id = 'wsTooltip';
    document.body.appendChild(tipEl);
  }
  document.addEventListener('mouseover', (e) => {
    const el = e.target && e.target.closest ? e.target.closest('[data-tip]') : null;
    if (!el || !el.getAttribute('data-tip')) { hideTip(); return; }
    if (tipTimer) clearTimeout(tipTimer);
    tipTimer = setTimeout(() => showTip(el), 350);
  });
  document.addEventListener('mouseout', (e) => {
    if (e.target && e.target.closest && e.target.closest('[data-tip]')) hideTip();
  });
  document.addEventListener('click', hideTip, true);
  window.addEventListener('scroll', hideTip, true);
}
function showTip(el) {
  const text = el.getAttribute('data-tip');
  if (!text) return;
  tipEl.textContent = text;
  tipEl.classList.remove('show', 'tip-above', 'tip-below');
  const r = el.getBoundingClientRect();
  tipEl.style.visibility = 'hidden';
  tipEl.classList.add('show');
  const tw = tipEl.offsetWidth;
  const th = tipEl.offsetHeight;
  tipEl.classList.remove('show');
  tipEl.style.visibility = '';
  let x = Math.max(8, Math.min(window.innerWidth - tw - 8, r.left + r.width / 2 - tw / 2));
  let y = r.top - th - 10;
  let pos = 'tip-above';
  if (y < 8) { y = r.bottom + 10; pos = 'tip-below'; }
  tipEl.style.left = x + 'px';
  tipEl.style.top = y + 'px';
  tipEl.classList.add('show', pos);
}

/* ================= state ================= */
const state = {
  session: null,
  config: null,
  instances: [],
  selectedInstance: null, // instance whose art is the home backdrop
  running: new Map(), // instanceId -> sessionId
  starting: new Set(), // instanceIds currently launching (optimistic UI)
  updating: new Set(), // instanceIds whose content is updating before launch
  checking: new Set(), // instanceIds whose update check is running (orange card)
  installing: new Set(), // instanceIds being downloaded/created right now (blue card)
  pendingInstalls: [], // placeholder cards for installs with no instance id yet
  updateNote: '', // live progress line for the hero while updating
  javaScanCache: null,
  manifest: null,
  manifestByType: { release: [], snapshot: [], old: [], all: [] },
  verItems: [],
  selectedVersion: null, // {id, url}
  createLoader: 'fabric',
  content: { instance: null, type: 'mods', query: '', offset: 0, loading: false, more: false, installed: new Set(), projectSlugs: {} },
  contentBusy: false,
  creating: false,
  sessionLogs: new Map(),
  crashText: '',
  logs: [],
};

const PHASES = {
  version: 'Installing version files…',
  libraries: 'Downloading libraries…',
  assets: 'Downloading game assets…',
  loader: 'Installing mod loader…',
  mods: 'Installing mods…',
  pack: 'Installing modpack files…',
  java: 'Provisioning Java runtime…',
  log: '',
  done: 'Done',
};

function contentGameVersion(inst) {
  return (inst && (inst.baseVersion || inst.version)) || '';
}

/* create-sheet modes: fresh version | modpack | import */
state.createMode = 'fresh';
state.createInstall = 'scratch';
state.mp = { pack: null, version: null, file: null, results: [] };

/* ================= FancySelect (custom dropdown) ================= */
class FancySelect {
  constructor(wrap, opts) {
    this.wrap = wrap;
    this.items = [];
    this.searchable = !!(opts && opts.searchable);
    this.placeholder = (opts && opts.placeholder) || 'Select…';
    this.value = null;
    this.onChange = (opts && opts.onChange) || function () {};
    this.el = document.createElement('div');
    this.el.className = 'fancy-select';
    this.el.innerHTML =
      '<button type="button" class="fs-trigger"><span class="fs-value ' + (this.value == null ? 'fs-ph' : '') + '">' +
      esc(this.placeholder) + '</span><svg class="fs-caret" viewBox="0 0 24 24"><g fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round"><path d="m6 9.5 6 6 6-6"/></g></svg></button>' +
      '<div class="fs-pop">' + (this.searchable ? '<div class="fs-search-in"><input class="input" type="text" placeholder="Search…" /></div>' : '') +
      '<div class="fs-list"></div></div>';
    this.trigger = this.el.querySelector('.fs-trigger');
    this.valueEl = this.el.querySelector('.fs-value');
    this.pop = this.el.querySelector('.fs-pop');
    this.listEl = this.el.querySelector('.fs-list');
    this.searchEl = this.el.querySelector('.fs-search-in input');
    this.trigger._fsSelect = this;
    this._closeTimer = null;
    this.wrap.innerHTML = '';
    this.wrap.appendChild(this.el);

    this.el.addEventListener('click', (e) => e.stopPropagation());
    this.trigger.addEventListener('click', () => {
      const willOpen = !this.trigger.classList.contains('open');
      FancySelect.closeAll();
      if (willOpen) {
        // reopening during a close animation: cancel the hide so the pop stays
        if (this._closeTimer) { clearTimeout(this._closeTimer); this._closeTimer = null; }
        this.pop.classList.remove('closing');
        // the pop lives on document.body while open: cards lift on hover
        // (transform), which would otherwise become the fixed pop's
        // positioning context and fling it off-screen
        try {
          if (this.pop.parentElement !== document.body) document.body.appendChild(this.pop);
        } catch (_) {}
        this.positionPop();
        this.pop.classList.add('show');
        this.trigger.classList.add('open');
        FancySelect.openOne = this;
        if (this.searchEl) {
          this.searchEl.value = '';
          // never yank focus out of a text field the user already claimed
          // (kills the "sometimes I can't type" race on quick clicks)
          setTimeout(() => {
            try {
              const ae = document.activeElement;
              if (ae && (ae.tagName === 'INPUT' || ae.tagName === 'TEXTAREA') && ae !== this.searchEl) return;
              this.searchEl.focus();
            } catch (_) {}
          }, 40);
        }
        this.renderList('');
        this.positionPop();
      }
    });
    if (this.searchEl) {
      this.searchEl.addEventListener('input', () => this.renderList(this.searchEl.value));
    }
    this.listEl.addEventListener('click', (e) => {
      const item = e.target.closest('.fs-item');
      if (!item) return;
      this.setValue(item.dataset.value);
      this.close();
      this.onChange(this.value, this.items.find((i) => i.value === this.value));
    });
    // one shared outside-click dismiss for all selects: clicks inside a
    // floating pop (now a body child) must not dismiss it
    if (!FancySelect._docBound) {
      FancySelect._docBound = true;
      document.addEventListener('click', (e) => {
        try {
          if (e.target && e.target.closest && e.target.closest('.fs-pop')) return;
        } catch (_) {}
        FancySelect.closeAll();
      });
    }
  }
  close() {
    if (FancySelect.openOne === this) FancySelect.openOne = null;
    FancySelect.animateClose(this);
  }
  /* fixed overlay: never clipped, flips above when space is tight */
  positionPop() {
    const r = this.trigger.getBoundingClientRect();
    const pop = this.pop;
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    /* width first, then clamp left inside the window so the panel's right edge
       can never run past the viewport at small sizes */
    const width = Math.max(210, Math.min(r.width, vw - 16));
    pop.style.width = width + 'px';
    const left = Math.max(8, Math.min(vw - width - 8, r.left));
    pop.style.left = left + 'px';
    const maxH = Math.min(340, Math.floor(vh * 0.62));
    pop.style.maxHeight = maxH + 'px';
    const below = vh - r.bottom - 10;
    /* never open into the window-control pill: a panel under it cannot be
       clicked, so a top-right trigger always opens downward below the strip */
    const inStripColumn = left + width > vw - WIN_STRIP_W;
    const underStrip = (top) => inStripColumn && top < WIN_STRIP_H;
    if (below >= 180 || below >= r.top || underStrip(r.top - 6 - maxH)) {
      const top = underStrip(r.bottom + 6) ? WIN_STRIP_H + 6 : r.bottom + 6;
      pop.style.top = top + 'px';
      pop.style.bottom = 'auto';
      pop.style.maxHeight = Math.max(120, Math.min(maxH, vh - top - 8)) + 'px';
      pop.style.transformOrigin = 'top center';
    } else {
      pop.style.top = 'auto';
      pop.style.bottom = (vh - r.top + 6) + 'px';
      pop.style.transformOrigin = 'bottom center';
    }
  }
  setItems(items) {
    this.items = items || [];
    if (this.value && !this.items.some((i) => i.value === this.value)) this.setValue(null);
    else this.refreshTrigger();
    if (!this.trigger.classList.contains('open')) return;
    this.renderList(this.searchEl ? this.searchEl.value : '');
  }
  setValue(v) {
    this.value = v == null ? null : String(v);
    this.refreshTrigger();
  }
  refreshTrigger() {
    const item = this.items.find((i) => i.value === this.value);
    this.valueEl.textContent = item ? item.label : this.placeholder;
    this.valueEl.classList.toggle('fs-ph', !item);
  }
  getValue() { return this.value; }
  renderList(filter) {
    const q = (filter || '').toLowerCase();
    const matches = this.items.filter((i) => !q || String(i.label).toLowerCase().includes(q) || String(i.value).toLowerCase().includes(q));
    const shown = matches.slice(0, 260);
    if (!shown.length) {
      this.listEl.innerHTML = '<div class="fs-empty">No matches</div>';
      return;
    }
    this.listEl.innerHTML = shown.map((i) =>
      '<div class="fs-item' + (i.value === this.value ? ' is-selected' : '') + '" data-value="' + esc(i.value) + '">' +
      '<svg class="fs-check" viewBox="0 0 24 24"><g fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="m4.5 12.8 4.8 4.8L19.5 7"/></g></svg>' +
      '<span class="fs-mid">' + esc(i.label) + '</span>' +
      (i.tag ? '<span class="fs-tag">' + esc(i.tag) + '</span>' : '') +
      (i.sub && !i.tag ? '<span class="fs-sub">' + esc(i.sub) + '</span>' : '') +
      '</div>').join('') +
      (matches.length > shown.length ? '<div class="fs-count">Showing ' + shown.length + ' of ' + matches.length + ' — keep typing to narrow</div>' : '<div class="fs-count">' + matches.length + ' result' + (matches.length === 1 ? '' : 's') + '</div>');
    const sel = this.listEl.querySelector('.fs-item.is-selected');
    if (sel && !q) {
      try { this.listEl.scrollTop = Math.max(0, sel.offsetTop - this.listEl.offsetTop - 60); } catch (_) {}
    } else {
      this.listEl.scrollTop = 0;
    }
    if (this.trigger.classList.contains('open')) this.positionPop();
  }
}

FancySelect.openOne = null;
/* animated dismiss: the trigger hides instantly but the pop keeps its
   .closing class for one last frame while menu-close plays, then hides */
FancySelect.animateClose = function (sel) {
  try {
    if (!sel || !sel.pop || !sel.trigger) return;
    if (!sel.trigger.classList.contains('open') && !sel.pop.classList.contains('closing')
        && !sel.pop.classList.contains('show')) return;
    sel.trigger.classList.remove('open');
    if (sel._closeTimer) { clearTimeout(sel._closeTimer); sel._closeTimer = null; }
    sel.pop.classList.add('closing');
    sel._closeTimer = setTimeout(() => {
      sel._closeTimer = null;
      try { sel.pop.classList.remove('closing'); sel.pop.classList.remove('show'); } catch (_) {}
    }, 190);
  } catch (_) {}
};
FancySelect.closeAll = function () {
  FancySelect.openOne = null;
  $$('.fs-trigger.open').forEach((t) => {
    if (t._fsSelect) FancySelect.animateClose(t._fsSelect);
    else t.classList.remove('open');
  });
};
/* scrolling or resizing anywhere dismisses the floating menu
   (scrolls inside the menu itself are ignored) */
document.addEventListener('scroll', (e) => {
  try {
    if (e.target && e.target.closest && e.target.closest('.fs-pop')) return;
  } catch (_) {}
  FancySelect.closeAll();
}, true);
window.addEventListener('resize', () => FancySelect.closeAll());

/* ================= boot / gate ================= */
/* one stalled source must never wedge boot: each task gets a hard deadline
   and every binder is isolated, so the UI always comes alive */
function bootTimeout(promise, ms, label) {
  let timer = null;
  const giveUp = new Promise((resolve) => {
    timer = setTimeout(() => {
      try { console.warn('[boot] timed out, continuing without: ' + label); } catch (_) {}
      resolve({ __bootTimeout: true, label });
    }, ms);
  });
  return Promise.race([
    Promise.resolve(promise).then((v) => { clearTimeout(timer); return v; },
      (e) => { clearTimeout(timer); throw e; }),
    giveUp,
  ]);
}
/* ================= on-demand scripts =================
   The 3D skin viewer (three.js inside) and the chat island (React + emoji
   library) are the two heaviest scripts the launcher ships. They used to be
   parsed before the interface could appear; now the viewer arrives when the
   Player page is first opened and the chat stack loads right after startup
   finishes, so neither one delays the first frame. */
const VENDOR_BUNDLES = {
  skinview: ['vendor/skinview3d.bundle.js'],
  social: [
    'vendor/react/react.production.min.js',
    'vendor/react/react-dom.production.min.js',
    'vendor/emoji-library.js',
    'social-react.js',
  ],
};
const vendorLoads = {};

function loadScript(src) {
  return new Promise((resolve, reject) => {
    const s = document.createElement('script');
    s.src = src;
    s.async = false; // inserted scripts still run in insertion order
    s.onload = () => resolve(true);
    s.onerror = () => reject(new Error('Could not load ' + src));
    document.body.appendChild(s);
  });
}

function ensureVendor(which) {
  const list = VENDOR_BUNDLES[which];
  if (!list) return Promise.resolve(false);
  if (vendorLoads[which]) return vendorLoads[which];
  vendorLoads[which] = list.reduce((chain, src) => chain.then(() => loadScript(src)), Promise.resolve(true))
    .catch((err) => {
      delete vendorLoads[which];
      throw err;
    });
  return vendorLoads[which];
}

async function boot() {
  const bootT0 = Date.now();
  // Boot splash never traps the user, even if startup hangs halfway.
  const bootFailsafe = setTimeout(() => { try { hideBootScreen(); } catch (_) {} }, 15000);
  try { bootStage(8, 'Preparing interface…'); } catch (_) {}
  // Bind the whole UI first so buttons always work, even before sign-in.
  // Each binder is isolated: one broken panel can never kill the app.
  const runBinder = (name, fn) => {
    try {
      fn();
    } catch (err) {
      try { console.error('[boot] binder failed: ' + name, err); } catch (_) {}
      try { toast('A panel failed to start (' + name + ') — the rest works.', 'bad', 8000); } catch (_) {}
    }
  };
  // Critical binders wire the shell you see first (nav, titlebar, sign-in,
  // setup, theme, logs). Everything behind a page or dialog waits for an
  // idle slot — the splash still covers the screen, so nothing can be
  // clicked before they land, and first paint stops paying for ~13 panels'
  // worth of DOM wiring up front.
  const binders = [
    ['logs', bindLogSubs], ['crash', bindCrashDialog], ['progress', subscribeProgress],
    ['sidebar', bindSidebarToggle], ['visibility', bindVisibility],
    ['tooltips', bindTooltips], ['titlebar', bindTitlebar], ['escape', bindEscape],
    ['player', bindPlayer], ['navs', bindNavs], ['shell', bindLunarShell], ['signin', bindSignin], ['setup', bindSetup],
    ['theme', bindTheme],
  ];
  for (const [name, fn] of binders) runBinder(name, fn);
  const deferredBinders = [
    ['mod-updates', bindModUpdateDialog], ['instance-settings', bindInstanceSettings],
    ['create', bindCreate], ['settings', bindSettings], ['settings-nav', bindSettingsNav],
    ['migration', bindMigration], ['content', bindContent], ['shots', bindShots],
    ['update', bindLauncherUpdate], ['srv-wizard', bindServerWizard],
    ['srv-dash', bindServerDash], ['srv-subs', bindServerSubs], ['social', bindSocial],
  ];
  for (const [name, fn] of deferredBinders) {
    const run = () => runBinder(name, fn);
    if (window.requestIdleCallback) window.requestIdleCallback(run, { timeout: 1000 });
    else setTimeout(run, 50);
  }

  try { bootStage(28, 'Checking session…'); } catch (_) {}
  // Session, instances, settings and app version are independent local
  // reads — run them together instead of paying each round-trip in series.
  const sessionP = bootTimeout(window.ws.auth.session(), 6000, 'session').catch(() => null);
  window.__bootDone = false;
  setTimeout(() => {
    if (!window.__bootDone) {
      try { toast('Still starting — loading continues in the background.', 'bad', 8000); } catch (_) {}
    }
  }, 15000);
  try { bootStage(55, 'Loading worlds…'); } catch (_) {}
  // Only local data gates the splash. Remote catalogs (Mojang versions, loader
  // support, content) stream in after the launcher is already interactive.
  const bootSettled = await Promise.allSettled([
    sessionP,
    bootTimeout(loadInstances(), 10000, 'instances').catch(() => {}),
    bootTimeout(loadConfigAndSettings(), 12000, 'settings').catch(() => {}),
    bootTimeout(loadAppVersion(), 6000, 'app-version').catch(() => {}),
  ]);
  let raw = null;
  try { raw = bootSettled[0].status === 'fulfilled' ? bootSettled[0].value : null; } catch (_) { raw = null; }
  if (raw && raw.__bootTimeout) raw = null;
  state.session = normSession(raw);
  if (state.session) {
    $('#signinOverlay').classList.remove('open');
    buildUserChip();
  }
  state.manifestReady = bootTimeout(loadManifest(), 25000, 'manifest').catch(() => {});
  if (!(state.config && state.config.setupComplete)) {
    // First visit (or an unfinished setup): the wizard owns the screen.
    $('#signinOverlay').classList.remove('open');
    try { openSetupWizard(); } catch (_) {}
  } else if (!state.session) {
    $('#signinOverlay').classList.add('open');
  }
  // Hold the splash while the boot-time update check/download settles
  // (gateBootForUpdate caps itself), then tell the hub the main UI is up so
  // a late-finishing download stages for the next launch instead of
  // restarting mid-session.
  try { await gateBootForUpdate(); } catch (_) {}
  try { window.ws.update.mainReady(); } catch (_) {}
  window.__bootDone = true;
  window.__bootMs = Date.now() - bootT0;
  try { bootStage(100, 'Ready'); } catch (_) {}
  try { clearTimeout(bootFailsafe); } catch (_) {}
  setTimeout(() => { try { hideBootScreen(); } catch (_) {} }, 80);
  // A desktop shortcut asked for a specific instance: launch it once the
  // version list is in, because startInstance needs the resolved profile.
  handleLaunchTarget();
  try { window.ws.inst.onLaunchRequest((id) => { state.pendingLaunch = String(id || ''); runLaunchTarget(); }); } catch (_) {}
  // Everything below is idle work — none of it delays the first paint.
  setTimeout(async () => {
    try { await syncSocialIdentity(true); } catch (_) {}
    try { refreshFriendsRail(); } catch (_) {}
  }, 2200);
  setTimeout(() => { try { netWatch(); } catch (_) {} }, 1200);
  setTimeout(() => { try { loadLoaderSupport(); } catch (_) {} }, 4500);
  // Warm Java detection so pressing Play does not pay the scan cost.
  setTimeout(() => { try { scanJavaOnce(); } catch (_) {} }, 1400);
  setTimeout(prefetchContent, 8000);
  // Signed launcher updates: the hub started checking in parallel with the
  // window (Startup -> autoUpdateBoot); bind the page + ready-watcher now.
  try { initLauncherUpdate(); } catch (_) {}
  try { initChromaWaves(); } catch (_) {}
  try { bindRipple(); } catch (_) {}
}

/* boot splash progress + dismissal */
function bootStage(pct, text) {
  try {
    const fill = $('#bootFill');
    if (fill) fill.style.width = Math.max(4, Math.min(100, Number(pct) || 4)) + '%';
    const stage = $('#bootStage');
    if (stage && text) stage.textContent = text;
  } catch (_) {}
}
function hideBootScreen() {
  try {
    const el = $('#bootScreen');
    if (!el || el.classList.contains('done')) return;
    el.classList.add('done');
    setTimeout(() => { try { el.remove(); } catch (_) {} }, 700);
  } catch (_) {}
}

/* Chroma wavy progress: every .progress-track (and the boot bar) grows an
   SVG sine wave whose length follows its bar's width %, animated on one
   shared rAF loop that only touches tracks currently on screen. The flat
   fill hides while its wave is drawn — the wave IS the bar, Chroma-style. */
const chromaWaves = [];
let chromaWavePhase = 0;
/* Material ripple: an expanding ink circle from the exact press point,
   on every button, nav tab, chip and clickable card.

   Containment rules, and why each exists:
   - the host is forced to a positioned box (position:relative when static).
     An absolutely positioned ink inside a static host resolves against the
     nearest positioned ANCESTOR, so it painted over a completely different
     box — that was the "ripple shows on another place" bug.
   - the ink lives in its own .ripple-layer (inset:0, overflow:hidden,
     border-radius:inherit) rather than directly in the host. A clip on the
     host alone does not hold: CSS does not clip an absolutely positioned
     descendant whose containing block sits outside the clipping box, and
     hosts that carry dropdowns/badges must not gain overflow:hidden anyway.
   - one layer per host, removed before the next press, plus a timer fallback
     because animationend never fires on a hidden/minimised window and a
     stranded ink would otherwise show up later on whatever repaints. */
const RIPPLE_HOSTS = 'button,.chip,.ctab,.nav-tab,.inst-card,.mp-card,.news-card,.add-card,.launch-item,.qp-item,.srv-card';

function bindRipple() {
  document.addEventListener('pointerdown', (e) => {
    const t = e.target;
    if (!t || !t.closest || t.closest('input,select,textarea')) return;
    const host = t.closest(RIPPLE_HOSTS);
    if (!host || host.disabled) return;
    const r = host.getBoundingClientRect();
    if (r.width < 4 || r.height < 4) return;
    if (!host.style.position || getComputedStyle(host).position === 'static') {
      host.style.position = 'relative';
    }
    const stale = host.querySelector(':scope > .ripple-layer');
    if (stale) stale.remove();
    const layer = document.createElement('span');
    layer.className = 'ripple-layer';
    const ink = document.createElement('span');
    ink.className = 'ripple-ink';
    const d = Math.min(Math.max(r.width, r.height) * 2.2, 380);
    ink.style.width = ink.style.height = d + 'px';
    ink.style.left = (e.clientX - r.left - d / 2) + 'px';
    ink.style.top = (e.clientY - r.top - d / 2) + 'px';
    layer.appendChild(ink);
    host.appendChild(layer);
    let gone = false;
    const drop = () => { if (gone) return; gone = true; layer.remove(); };
    ink.addEventListener('animationend', drop, { once: true });
    setTimeout(drop, 800);
  }, true);
}

function initChromaWaves() {
  try {
    document.querySelectorAll('.progress-track, .boot-bar').forEach((track) => {
      if (track.querySelector('.chroma-wave')) return;
      const bar = track.querySelector('.progress-bar, .boot-fill');
      if (!bar) return;
      const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
      svg.setAttribute('class', 'chroma-wave');
      svg.setAttribute('preserveAspectRatio', 'none');
      const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
      path.setAttribute('fill', 'none');
      path.setAttribute('stroke', 'var(--md-primary)');
      path.setAttribute('stroke-width', '6');
      path.setAttribute('stroke-linecap', 'round');
      svg.appendChild(path);
      track.appendChild(svg);
      chromaWaves.push({ track: track, bar: bar, path: path, svg: svg });
    });
    requestAnimationFrame(tickChromaWaves);
  } catch (_) {}
}
function tickChromaWaves() {
  if (document.hidden) { requestAnimationFrame(tickChromaWaves); return; }
  chromaWavePhase += 0.032;
  const phase = chromaWavePhase;
  for (const w of chromaWaves) {
    const W = w.track.clientWidth;
    if (!W) continue;
    const pct = parseFloat(w.bar.style.width) || 0;
    const ratio = Math.max(0, Math.min(1, pct / 100));
    w.bar.style.opacity = '0';
    const width = Math.max(0, W - 16) * ratio;
    const steps = Math.max(8, Math.floor(width / 4));
    let d = '';
    const amp = ratio > 0.04 ? 4.2 : 0;
    for (let i = 0; i <= steps; i++) {
      const x = 8 + (width * i) / steps;
      const y = 12 + Math.sin(x * 0.14 - phase * 4) * amp;
      d += (i === 0 ? 'M' : 'L') + x.toFixed(1) + ',' + y.toFixed(1) + ' ';
    }
    w.path.setAttribute('d', d);
    w.svg.setAttribute('viewBox', '0 0 ' + W + ' 24');
  }
  requestAnimationFrame(tickChromaWaves);
}

async function netWatch() {
  // no navbar pill anymore — connectivity lives in state for offline guards
  state.online = null;
  const ctrl = new AbortController();
  const timer = setTimeout(() => { try { ctrl.abort(); } catch (_) {} }, 8000);
  try {
    // Modrinth answers 404 to every HEAD request, so probe with a real GET and
    // only look at the status. The response is small and left to complete, so
    // the check logs neither a 404 nor an aborted request.
    const res = await fetch('https://api.modrinth.com/v2/tag/loader', { signal: ctrl.signal });
    state.online = res.ok;
  } catch (_) {
    state.online = false;
  } finally {
    clearTimeout(timer);
  }
}

/* ================= custom window chrome ================= */
function paintWinMax(maximized) {
  const maxIco = document.querySelector('#btnWinMax .tb-ico-max');
  const resIco = document.querySelector('#btnWinMax .tb-ico-restore');
  if (maxIco) maxIco.hidden = !!maximized;
  if (resIco) resIco.hidden = !maximized;
  const btn = $('#btnWinMax');
  if (btn) btn.setAttribute('data-tip', maximized ? 'Restore' : 'Maximize');
}
function bindTitlebar() {
  const min = $('#btnWinMin');
  const max = $('#btnWinMax');
  const close = $('#btnWinClose');
  const bar = $('#titlebar');
  if (!min || !max || !close || !bar) return;
  if (bar.dataset.bound) return;
  bar.dataset.bound = '1';
  min.addEventListener('click', () => {
    try { window.ws.app.winMin(); } catch (_) {}
  });
  max.addEventListener('click', async () => {
    try {
      const r = await window.ws.app.winMaxToggle();
      if (r && typeof r.maximized === 'boolean') paintWinMax(r.maximized);
    } catch (_) {}
  });
  close.addEventListener('click', () => {
    try { window.ws.app.winClose(); } catch (_) {}
  });
  bar.addEventListener('dblclick', (e) => {
    if (e.target && e.target.closest && e.target.closest('.tb-controls, button, .quick-play, .user-chip, .inbox-btn')) return;
    max.click();
  });
  try {
    window.ws.on('app:win-state', (p) => {
      if (p && typeof p.maximized === 'boolean') paintWinMax(p.maximized);
    });
  } catch (_) {}
  try {
    window.ws.app.winIsMaxed().then((r) => {
      if (r && typeof r.maximized === 'boolean') paintWinMax(r.maximized);
    }).catch(() => {});
  } catch (_) {}
}

/* ================= keyboard shortcuts ================= */
function bindEscape() {
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape') return;
    const viewer = $('#shotViewer');
    if (viewer && viewer.classList.contains('open')) { closeViewer(); return; }
    const shots = $('#shotsOverlay');
    if (shots && shots.classList.contains('open')) { closeShots(); return; }
    clearInstanceSelection();
  });
}

/* Sidebar toggle: full labels or an icon rail, remembered across launches. */
function applySidebarMode(rail) {
  const bar = document.querySelector('.sidebar');
  const btn = $('#btnSidebarToggle');
  if (!bar) return;
  bar.classList.toggle('is-rail', !!rail);
  if (btn) {
    btn.dataset.tip = rail ? 'Expand the sidebar' : 'Collapse the sidebar';
    btn.setAttribute('aria-expanded', rail ? 'false' : 'true');
    btn.querySelector('svg').innerHTML = rail
      ? '<path d="M3 4h18v2H3zm0 7h12v2H3zm0 7h18v2H3zM17 10v6l4-3z"/>'
      : '<path d="M3 4h18v2H3zm0 7h12v2H3zm0 7h18v2H3z"/>';
  }
  try { localStorage.setItem('tc-sidebar-rail', rail ? '1' : '0'); } catch (_) {}
}

/* Hidden or minimized, the launcher must be quiet: no repaints, slower
   polling, no background network checks. Coming back restores it at once. */
function bindVisibility() {
  document.addEventListener('visibilitychange', () => {
    stopRunningPoll();
    try { reconcileRunning(); } catch (_) {}
    if (!document.hidden) {
      try { renderInstances(); } catch (_) {}
    }
  });
}

function bindSidebarToggle() {
  const btn = $('#btnSidebarToggle');
  if (!btn) return;
  let rail = false;
  try { rail = localStorage.getItem('tc-sidebar-rail') === '1'; } catch (_) {}
  applySidebarMode(rail);
  btn.addEventListener('click', () => {
    const bar = document.querySelector('.sidebar');
    applySidebarMode(!(bar && bar.classList.contains('is-rail')));
  });
}

/* ================= nav — CSS-only active pill + buttery page choreography ================= */
const DISCORD_INVITE_URL = 'https://discord.gg/5C8vtExFd';
const NAV_ORDER = ['home', 'instances', 'logs', 'player', 'servers', 'social', 'updates', 'settings'];
let _navCurrent = 'home';
/* Sliding pill indicators (M3 expressive): one pill springs to the active
   tab in the main sidebar and the Settings rail. Measurement happens only
   while the host is on screen (offsets are 0 in a hidden page), and a
   ResizeObserver re-seats them when the rail collapses or the window moves. */
function placeSlidePill(pill, el, host) {
  if (!pill || !el) return;
  const w = el.offsetWidth;
  const h = el.offsetHeight;
  if (!w || !h) return;
  pill.style.width = w + 'px';
  pill.style.height = h + 'px';
  pill.style.transform = 'translate(' + el.offsetLeft + 'px,' + el.offsetTop + 'px)';
  if (host) host.classList.add('pill-on');
}
function placeNavPills() {
  try {
    $$('.nav-tabs, .sidebar-foot').forEach((host) => {
      placeSlidePill(host.querySelector('.nav-pill'), host.querySelector('.nav-tab.is-active'), host);
    });
  } catch (_) {}
}
function placeSettingsPill() {
  try {
    const nav = $('#settingsNav');
    if (nav) placeSlidePill(nav.querySelector('.settings-pill'), nav.querySelector('.settings-tab.is-active'), nav);
  } catch (_) {}
}
function bindNavs() {
  // Sliding active pill: seat it now, on sidebar resize (rail toggle) and
  // on window resize (responsive collapse changes every tab's offset).
  placeNavPills();
  requestAnimationFrame(placeNavPills);
  try {
    new ResizeObserver(() => placeNavPills()).observe($('.sidebar'));
  } catch (_) {}
  let navRz = null;
  window.addEventListener('resize', () => {
    clearTimeout(navRz);
    navRz = setTimeout(() => {
      placeNavPills();
      const sp = $('#page-settings');
      if (sp && sp.classList.contains('is-active')) placeSettingsPill();
    }, 120);
  });
  $$('.nav-tab').forEach((btn) => {
    btn.addEventListener('click', () => {
      switchPage(btn.dataset.page);
    });
  });
  const discordBtn = $('#btnDiscord');
  if (discordBtn && !discordBtn.dataset.bound) {
    discordBtn.dataset.bound = '1';
    discordBtn.addEventListener('click', () => {
      try {
        if (window.ws && window.ws.app && window.ws.app.openExternal) {
          window.ws.app.openExternal(DISCORD_INVITE_URL).catch(() => window.open(DISCORD_INVITE_URL, '_blank'));
        } else {
          window.open(DISCORD_INVITE_URL, '_blank');
        }
      } catch (_) {
        try { window.open(DISCORD_INVITE_URL, '_blank'); } catch (_) {}
      }
    });
  }
}
/* ============ nav — CSS-only active pill + buttery page choreography ================= */
function switchPage(name) {
  if (!name || (name === _navCurrent && $('.page.is-active'))) {
    return;
  }
  const next = $('#page-' + name);
  if (!next) return; // unknown section: never leave the workspace blank
  const fromIdx = NAV_ORDER.indexOf(_navCurrent);
  const toIdx = NAV_ORDER.indexOf(name);
  const dir = toIdx >= fromIdx ? 'left' : 'right';
  _navCurrent = name;
  $$('.nav-tab').forEach((b) => {
    b.classList.toggle('is-active', b.dataset.page === name);
  });
  const pages = $$('.page');
  pages.forEach((p) => {
    if (p === next) {
      p.classList.remove('slide-left', 'slide-right');
      p.classList.remove('is-active');
      void p.offsetWidth;
      p.classList.add('is-active', dir === 'left' ? 'slide-left' : 'slide-right');
    } else {
      p.classList.remove('is-active', 'slide-left', 'slide-right');
    }
  });
  try {
    const main = $('.main');
    if (main) main.scrollTop = 0;
  } catch (_) {}
  const isHome = name === 'home';
  document.body.classList.toggle('is-home', isHome);
  if (!isHome) clearInstanceSelection();
  if (isHome) reconcileRunning();
  if (name === 'player') openPlayerPage();
  if (name === 'servers') loadServers();
  if (name === 'social') openSocialPage();
  // paint any lines buffered while Logs was hidden, pinned to latest
  if (name === 'logs') {
    try { flushLogs(); } catch (_) {}
    try {
      const c = $('#console');
      if (c) c.scrollTop = c.scrollHeight;
    } catch (_) {}
  }
  if (name === 'instances') renderInstances();
  placeNavPills();
  if (name === 'settings') placeSettingsPill();
  if (name === 'updates') refreshUpdPage();
  requestAnimationFrame(() => {
    placeNavPills();
    if (name === 'settings') placeSettingsPill();
  });
}

function modeLabel(mode) {
  return mode === 'elyby' ? 'Ely.by' : mode === 'microsoft' ? 'Microsoft' : 'Offline';
}

/* ================= user chip ================= */
function letterAvatar(name, color) {
  const ch = (String(name || '?')[0] || '?').toUpperCase();
  return 'data:image/svg+xml;utf8,' + encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"><rect width="64" height="64" rx="32" fill="#1c2531"/><text x="32" y="42" font-size="28" font-family="sans-serif" fill="' + color + '" text-anchor="middle">' + ch + '</text></svg>');
}
/* crop the 8x8 face (+ hat layer) out of a 64x64/64x32 skin for the avatar */
function skinHeadDataUrl(skinUrl) {
  return loadImageEl(skinUrl).then((img) => {
    try {
      const c = document.createElement('canvas');
      c.width = c.height = 64;
      const g = c.getContext('2d');
      g.imageSmoothingEnabled = false;
      const sx = img.width / 64;
      const sy = img.height / (img.height >= 64 ? 64 : 32);
      g.drawImage(img, 8 * sx, 8 * sy, 8 * sx, 8 * sy, 0, 0, 64, 64);
      if (img.height >= 64) g.drawImage(img, 40 * sx, 8 * sy, 8 * sx, 8 * sy, 0, 0, 64, 64);
      return c.toDataURL('image/png');
    } catch (_) {
      return null;
    }
  }).catch(() => null);
}
async function refreshUserAvatar() {
  try {
    const s = state.session;
    if (!s) return;
    const cur = await window.ws.skin.current();
    const url = cur && cur.dataUrl;
    if (!url) {
      // offline / unreachable: Steve head beats a letter, always
      if (state.session === s) {
        const av = $('#userAvatar');
        av.onerror = null;
        av.src = 'https://minotar.net/helm/MHF_Steve/64.png';
      }
      return;
    }
    const head = await skinHeadDataUrl(url);
    if (head && state.session === s) {
      headCacheSet(s.uuid, head);
      const av = $('#userAvatar');
      av.onerror = null;
      av.src = head;
    }
  } catch (_) {}
}

/* Player-head cache for the account dropdown (uuid -> head dataURL).
   Saved accounts carry no skin, so every resolved head is remembered
   locally and reused instantly next time. */
function headCacheGet(uuid) {
  try {
    const m = JSON.parse(localStorage.getItem('treeclient_heads_v2') || '{}');
    const u = m && m[String(uuid)];
    return typeof u === 'string' && u.indexOf('data:image/png') === 0 ? u : null;
  } catch (_) {
    return null;
  }
}
function headCacheSet(uuid, url) {
  try {
    if (!uuid || typeof url !== 'string' || url.indexOf('data:') !== 0) return;
    const m = JSON.parse(localStorage.getItem('treeclient_heads_v2') || '{}') || {};
    m[String(uuid)] = url;
    const ks = Object.keys(m);
    while (ks.length > 10) delete m[ks.shift()];
    localStorage.setItem('treeclient_heads_v2', JSON.stringify(m));
  } catch (_) {}
}
/* live chip head (already cropped PNG) for the active account, if any */
function chipHeadDataUrl() {
  try {
    const cur = document.getElementById('userAvatar');
    // never treat a letter-avatar SVG as a player head
    if (cur && cur.src && cur.src.indexOf('data:image/png') === 0) return cur.src;
  } catch (_) {}
  return null;
}
/* shared local skin head — fallback so rows never sit on letters when
   a skin exists locally. Cached in memory for a minute. */
let _sharedHead = null;
let _sharedHeadAt = 0;
async function sharedLocalHead() {
  try {
    if (_sharedHead && (Date.now() - _sharedHeadAt) < 60000) return _sharedHead;
    const cur = await window.ws.skin.current();
    const url = cur && cur.dataUrl;
    _sharedHead = url ? await skinHeadDataUrl(url) : null;
    _sharedHeadAt = Date.now();
    return _sharedHead;
  } catch (_) {
    return _sharedHead;
  }
}
function setAcctHeadImg(slot, name, head) {
  slot.textContent = '';
  const im = document.createElement('img');
  im.alt = '';
  im.onerror = () => { try { slot.textContent = String((name || '?')[0] || '?').toUpperCase(); } catch (_) {} };
  im.src = head;
  slot.appendChild(im);
}
/* fill a dropdown row's avatar once its head resolves (cached, per-account
   skin, or shared local skin). Rows paint instantly with letters first. */
async function upgradeAcctHead(row, s, myToken) {
  try {
    let slot = row.querySelector('.acct-avatar');
    if (!slot || slot.querySelector('img')) return;
    let head = headCacheGet(s.uuid) || null;
    if (!head && s.mode === 'elyby' && s.skinUrl) head = await skinHeadDataUrl(s.skinUrl);
    if (!head) {
      // fetch this account's own skin — never reuse the selected account's
      // head for everyone, which made every row show the same face
      try {
        const r = await window.ws.skin.account(s.uuid);
        if (r && r.ok && r.dataUrl) head = await skinHeadDataUrl(r.dataUrl);
      } catch (_) {}
    }
    if (!head && state.session && state.session.uuid === s.uuid) head = await sharedLocalHead();
    if (head) headCacheSet(s.uuid, head);
    if (!head || myToken !== state.acctMenuToken || !row.isConnected) return;
    slot = row.querySelector('.acct-avatar');
    if (!slot || slot.querySelector('img')) return;
    setAcctHeadImg(slot, s.name, head);
  } catch (_) {}
}
function buildUserChip() {
  const s = state.session;
  const chip = $('#userChip');
  if (!s) {
    chip.hidden = true;
    return;
  }
  chip.hidden = false;
  $('#userName').textContent = s.name;
  $('#userMode').textContent = modeLabel(s.mode);
  const av = $('#userAvatar');
  av.onerror = null;
  if (s.mode === 'elyby' && s.skinUrl) {
    av.src = s.skinUrl;
    av.onerror = () => { av.onerror = null; av.src = letterAvatar(s.name, '#82daa8'); };
  } else {
    av.src = letterAvatar(s.name, s.mode === 'microsoft' ? '#9ecbff' : '#3ceb91');
  }
  // player head wins over the letter once the skin resolves
  refreshUserAvatar();
  closeAccountMenu();
  if (!chip.dataset.bound) {
    chip.dataset.bound = '1';
    /* Clicks inside the open menu belong to whatever was clicked — the chip's
       own handler used to toggle the menu shut on every one of them, so the
       list felt like it closed itself at random. */
    chip.addEventListener('click', (e) => {
      if (e.target.closest('.user-menu')) return;
      e.stopPropagation();
      if (chip.classList.contains('open')) closeAccountMenu();
      else openAccountMenu();
    });
    document.addEventListener('click', (e) => {
      if (e.target.closest('#userChip') || e.target.closest('#accountMenu')) return;
      closeAccountMenu();
    });
    document.addEventListener('keydown', (e) => {
      if (e.key === 'Escape') closeAccountMenu();
    });
  }
  $('#btnSignOut').onclick = async () => {
    await window.ws.auth.signOut();
    location.reload();
  };
  renderAccountMenu();
}

/* saved accounts vault, shown inside the account dropdown */
async function renderAccountMenu() {
  const list = $('#accountList');
  if (!list) return;
  const myToken = (state.acctMenuToken = (state.acctMenuToken || 0) + 1);
  let accounts = [];
  try { accounts = await window.ws.auth.accounts(); } catch (_) { accounts = []; }
  if (myToken !== state.acctMenuToken) return;
  list.innerHTML = '';
  for (const a of accounts) {
    const s = normSession(a);
    if (!s) continue;
    const active = !!(state.session && state.session.uuid === s.uuid);
    const row = document.createElement('div');
    row.className = 'acct-item' + (active ? ' is-active' : '');
    row.innerHTML =
      '<span class="acct-avatar">' + esc(String(s.name[0] || '?').toUpperCase()) + '</span>' +
      '<span class="acct-names"><b>' + esc(s.name) + '</b><i>' + modeLabel(s.mode) + '</i></span>' +
      '<span class="acct-act">' + (active
        ? '<svg class="acct-check" viewBox="0 0 24 24"><g fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="m4.5 12.8 4.8 4.8L19.5 7"/></g></svg>'
        : '<button class="acct-x" data-tip="Remove this account">×</button>') + '</span>';
    // instant head when already known (live chip or cache), async upgrade below
    const slot = row.querySelector('.acct-avatar');
    const syncHead = (active && chipHeadDataUrl()) || headCacheGet(s.uuid);
    if (slot && syncHead) setAcctHeadImg(slot, s.name, syncHead);
    if (!active) {
      row.addEventListener('click', () => switchToAccount(s.uuid));
      const x = row.querySelector('.acct-x');
      if (x) x.addEventListener('click', (e) => { e.stopPropagation(); removeSavedAccount(s.uuid); });
    }
    list.appendChild(row);
    upgradeAcctHead(row, s, myToken);
  }
  if (!list.children.length) {
    list.innerHTML = '<div class="acct-empty">No saved accounts yet</div>';
  }
  /* rows (and their heads) arrive after the panel was placed, so a late fill
     would otherwise leave the panel sized for an empty list. */
  if ($('#userChip').classList.contains('open')) placeOpenPopovers();
}

async function switchToAccount(uuid) {
  try {
    const raw = await window.ws.auth.switchAccount(uuid);
    if (raw && raw.error) return toast(raw.error, 'bad');
    const s = normSession(raw);
    if (!s) return toast('Could not switch account', 'bad');
    state.session = s;
    closeAccountMenu();
    refreshUserChip();
    renderAccountMenu();
    refreshElyStatusLine();
    toast('Switched to ' + s.name);
  } catch (err) {
    toast('Could not switch account', 'bad');
  }
}

async function removeSavedAccount(uuid) {
  try { await window.ws.auth.removeAccount(uuid); } catch (_) {}
  if (state.session && state.session.uuid === uuid) {
    state.session = null;
    $('#userChip').hidden = true;
    closeAccountMenu();
    openSignin();
  }
  renderAccountMenu();
  refreshMsStatusLine();
  refreshElyStatusLine();
  toast('Account removed');
}

/* refresh the chip after a sign-in that happened while the app is open */
function refreshUserChip() {
  buildUserChip();
  refreshMsStatusLine();
  refreshElyStatusLine();
  // fresh sign-in = fresh chat identity/session
  try { syncSocialIdentity(true); } catch (_) {}
  setTimeout(() => { try { refreshFriendsRail(); } catch (_) {} }, 900);
}

/* ================= dropdown placement =================
   One mechanism for every dropdown panel in the shell. The panel is fixed to
   the viewport and positioned against its anchor, so no ancestor's overflow,
   transform or stacking context can clip it, shift it or stretch it — the
   class of breakage that made the accounts menu unreadable. */

/* the minimise / maximise / close pill is the only element above every layer
   (z 700). Nothing drawn under it can be clicked, so panels step around it
   instead of fighting it — this is the exact corner a dropdown anchored near
   the top of the window used to open into. */
const WIN_STRIP_W = 124;
const WIN_STRIP_H = 52;

function placePopover(panel, anchor, opts) {
  if (!panel || !anchor) return;
  const o = opts || {};
  const gap = o.gap == null ? 8 : o.gap;
  const margin = 8;
  const r = anchor.getBoundingClientRect();
  const vw = window.innerWidth;
  const vh = window.innerHeight;

  /* width: the requested size, never wider than the window */
  const width = Math.min(o.width || 286, Math.max(200, vw - margin * 2));
  panel.style.width = width + 'px';
  panel.style.right = 'auto';
  panel.style.bottom = 'auto';

  /* horizontal: right-aligned by default, clamped inside the window */
  let left = o.align === 'left' ? r.left
    : o.align === 'center' ? r.left + r.width / 2 - width / 2
    : r.right - width;
  left = Math.max(margin, Math.min(vw - width - margin, left));
  panel.style.left = Math.round(left) + 'px';

  /* vertical: choose a side from the measured content, then bind the panel to
     the room on that side. Content that grows after placement (a late account
     row, a re-rendered list) then scrolls inside the panel instead of growing
     past the window edge — the panel can never leave the viewport. */
  const capH = Math.min(o.maxHeight || 460, Math.floor(vh - margin * 2));
  const contentH = Math.min(panel.scrollHeight || 0, capH);
  const spaceBelow = Math.max(0, vh - r.bottom - gap - margin);
  const spaceAbove = Math.max(0, r.top - gap - margin);
  let openDown;
  if (o.prefer === 'up') openDown = false;
  else if (o.prefer === 'down') openDown = true;
  else if (contentH <= spaceBelow) openDown = true;
  else if (contentH <= spaceAbove) openDown = false;
  else openDown = spaceBelow >= spaceAbove;
  const space = openDown ? spaceBelow : spaceAbove;
  const maxH = Math.max(120, Math.min(capH, space));
  panel.style.maxHeight = Math.floor(maxH) + 'px';
  const usedH = Math.min(contentH || maxH, maxH);
  let top = Math.round(openDown
    ? Math.max(margin, Math.min(vh - margin - usedH, r.bottom + gap))
    : Math.max(margin, Math.min(vh - margin - usedH, r.top - gap - usedH)));
  /* inside the window-control pill: drop below it and scroll in the room left */
  if (left + width > vw - WIN_STRIP_W && top < WIN_STRIP_H) {
    top = WIN_STRIP_H + 6;
    panel.style.maxHeight = Math.max(120, Math.min(maxH, vh - margin - top)) + 'px';
  }
  panel.style.top = top + 'px';
  panel.dataset.side = openDown ? 'down' : 'up';
}

function placeOpenPopovers() {
  bindPopoverTracking();
  const chip = $('#userChip');
  const menu = document.getElementById('accountMenu');
  if (chip && menu && chip.classList.contains('open')) placePopover(menu, chip, { width: 286, gap: 8, maxHeight: 620 });
  const launchMenu = $('#launchMenu');
  const split = launchMenu && document.querySelector('.launch-split');
  if (launchMenu && split && !launchMenu.hidden) placePopover(launchMenu, split, { width: 300, gap: 10, align: 'center', maxHeight: 340 });
}

/* While open, a panel is moved to <body>. Any ancestor with a transform,
   filter, backdrop-filter or contain becomes the containing block for a
   position:fixed descendant — the page/hero entrance animations and the chip's
   hover filter all do that — which re-anchored this panel to that ancestor and
   pushed it off screen. Hoisted to <body>, the viewport is always the
   containing block, on every animation frame and every hover. */
const popoverHome = new WeakMap();
function mountPopover(panel) {
  if (!panel) return;
  if (!popoverHome.has(panel)) popoverHome.set(panel, panel.parentNode);
  if (panel.parentNode !== document.body) document.body.appendChild(panel);
  panel.classList.add('pop-open');
}
function unmountPopover(panel) {
  if (!panel) return;
  panel.classList.remove('pop-open');
  const home = popoverHome.get(panel);
  if (home && panel.parentNode !== home) home.appendChild(panel);
}

function openAccountMenu() {
  const chip = $('#userChip');
  const menu = document.getElementById('accountMenu');
  if (!chip || !menu) return;
  chip.classList.add('open');
  mountPopover(menu);
  placeOpenPopovers();
}
function closeAccountMenu() {
  const chip = $('#userChip');
  if (chip) chip.classList.remove('open');
  unmountPopover(document.getElementById('accountMenu'));
}

/* A fixed panel is placed once, so anything that moves or resizes its anchor
   has to place it again: window resize, and scrolling of the pane behind it. */
let popoverTrackingBound = false;
function bindPopoverTracking() {
  if (popoverTrackingBound) return;
  popoverTrackingBound = true;
  window.addEventListener('resize', placeOpenPopovers);
  window.addEventListener('scroll', placeOpenPopovers, true);
}

/* ================= instances ================= */
async function loadInstances() {
  state.instances = await window.ws.inst.list();
  renderInstances();
  try { refreshSkinInstList(); } catch (_) {}
  /* No automatic checks at boot: the update check and the mods-verify gate
     both run at Play time (togglePlay / launch), so entering the launcher
     does no network or jar scanning at all. */
}

const HERO_TITLE_DEFAULT = 'Your worlds,<br /><span id="heroGradient">reimagined.</span>';

function selectedInstance() {
  return state.instances.find((x) => x.id === state.selectedInstance) || null;
}

function instancesSummary() {
  const n = state.instances.length;
  return n
    ? (n === 1 ? '1' : n) + ' instance' + (n === 1 ? '' : 's') + ' living in the <b>treeclient</b> folder.'
    : 'Instances live in a private <b>treeclient</b> folder.';
}

function renderInstances() {
  const grid = $('#instGrid');
  const addCard = $('#cardAddInstance');
  grid.innerHTML = '';
  $('#instCountText').innerHTML = instancesSummary();

  /* A download in flight has no instance id yet, so it gets its own card at
     the front of the grid — the same place the real card will appear, in the
     same dark-blue "Installing" state the rest of the app uses. */
  (state.pendingInstalls || []).forEach((p) => {
    const el = document.createElement('div');
    el.className = 'inst-card is-installing is-pending';
    el.dataset.pendingKey = p.key;
    el.setAttribute('aria-busy', 'true');
    el.innerHTML =
      '<div class="inst-top">' +
      instanceIconTile({ name: p.name }, 30, 'inst-glyph-card') +
      '<span class="inst-ver" data-tip="' + esc(p.version || '') + '"><span class="vdot"></span><span class="inst-ver-txt">' + esc(p.version || '') + '</span></span>' +
      (p.loader ? '<span class="inst-loader">' + esc(p.loader) + '</span>' : '') +
      '<span class="inst-state installing"><i></i>Installing</span>' +
      '</div>' +
      '<div class="inst-bottom">' +
      '<div class="inst-name">' + esc(p.name) + '</div>' +
      '<div class="inst-meta">' + esc(p.note || 'Downloading…') + '</div>' +
      '</div>' +
      '<div class="inst-actions">' +
      '<button class="btn btn-play is-installing" disabled><span class="spin"></span>Installing…</button>' +
      '</div>';
    grid.appendChild(el);
  });

  state.instances.forEach((inst) => {
    const running = state.running.has(inst.id);
    const starting = state.starting.has(inst.id);
    const updating = state.updating.has(inst.id);
    const checking = !updating && state.checking.has(inst.id);
    const installing = state.installing.has(inst.id);
    const stateLabel = installing ? 'Installing' : checking ? 'Checking' : updating ? 'Updating' : starting ? 'Starting' : running ? 'Playing' : 'Ready';
    const stateClass = installing ? 'installing' : checking ? 'checking' : updating ? 'updating' : starting ? 'starting' : running ? 'playing' : '';
    const el = document.createElement('div');
    el.className = 'inst-card' + (running ? ' is-running' : '') + (starting ? ' is-starting' : '') +
      (checking ? ' is-checking' : '') + (installing ? ' is-installing' : '');
    el.dataset.instId = inst.id;
    el.setAttribute('role', 'button');
    el.tabIndex = 0;
    el.setAttribute('aria-label', inst.name + ' — open instance');
    el.innerHTML =
      '<div class="inst-top">' +
      instanceIconTile(inst, 30, 'inst-glyph-card') +
      '<span class="inst-ver" data-tip="' + esc(inst.version) + '"><span class="vdot"></span><span class="inst-ver-txt">' + esc(inst.version) + '</span></span>' +
      '<span class="inst-loader">' + esc(inst.loader) + '</span>' +
      '<span class="inst-state ' + stateClass + '"><i></i>' + stateLabel + '</span>' +
      '</div>' +
      '<div class="inst-bottom">' +
      '<div class="inst-name">' + esc(inst.name) + '</div>' +
      '<div class="inst-meta">' + new Date(inst.created).toLocaleDateString() + (inst.javaMajor ? ' · Java ' + inst.javaMajor : '') + '</div>' +
      '</div>' +
      '<div class="inst-actions">' +
      (installing
        ? '<button class="btn btn-play is-installing" disabled><span class="spin"></span>Installing…</button>'
        : checking
        ? '<button class="btn btn-play is-checking" disabled><span class="spin"></span>Checking…</button>'
        : updating
        ? '<button class="btn btn-play updating" disabled><span class="spin"></span>Updating…</button>'
        : starting
        ? '<button class="btn btn-play" disabled><span class="spin"></span>Starting…</button>'
        : '<button class="btn btn-play' + (running ? ' playing' : '') + '" data-act="play" data-tip="' + (running ? 'Stop ' : 'Play ') + esc(inst.name) + '">' +
          '<svg viewBox="0 0 24 24"><path d="' + (running ? 'M6 5h4v14H6zM14 5h4v14h-4z' : 'M8.6 5.4v13.2c0 .8.9 1.3 1.6.9l9.7-6.6c.6-.4.6-1.4 0-1.8L10.2 4.5c-.7-.4-1.6.1-1.6.9z') + '"/></svg>' +
          (running ? 'Stop' : 'Play') + '</button>') +
      '<button class="btn btn-icon" data-act="content" data-tip="Content">' +
      '<svg viewBox="0 0 24 24"><g fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round"><rect x="4" y="4" width="7" height="7" rx="2"/><rect x="13" y="4" width="7" height="7" rx="2"/><rect x="4" y="13" width="7" height="7" rx="2"/><rect x="13" y="13" width="7" height="7" rx="2"/></g></svg></button>' +
      '<button class="btn btn-icon" data-act="settings" data-tip="Instance settings">' +
      '<svg viewBox="0 0 24 24"><g fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M3.5 7h7M14.5 7h6M3.5 12h3M10.5 12h10M3.5 17h9M16.5 17h4"/><circle cx="12.5" cy="7" r="2"/><circle cx="8.5" cy="12" r="2"/><circle cx="14.5" cy="17" r="2"/></g></svg></button>' +
      '<button class="btn btn-icon" data-act="folder" data-tip="Open instance folder">' +
      '<svg viewBox="0 0 24 24"><g fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M20.5 18.5a2 2 0 0 1-2 2h-13a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2h4.4l2 2.5h6.6a2 2 0 0 1 2 2z"/></g></svg></button>' +
      '</div>' +
      '<div class="inst-tools">' +
      '<button class="btn btn-sm btn-tonal" data-act="shots" data-tip="Screenshots from this instance">' +
      '<svg viewBox="0 0 24 24" aria-hidden="true"><g fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M20.5 18.5a2 2 0 0 1-2 2h-13a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2h4.4l2 2.5h6.6a2 2 0 0 1 2 2z"/><circle cx="12" cy="13.5" r="3.2"/></g></svg>' +
      'Screenshots</button>' +
      '<button class="btn btn-sm btn-tonal danger-ghost" data-act="delete" data-tip="Delete this instance and everything in it">Delete</button>' +
      '</div>';
    el.addEventListener('click', () => selectInstance(inst.id));
    el.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); selectInstance(inst.id); }
    });
    const act = (name) => el.querySelector('[data-act=' + name + ']');
    const playBtn = act('play');
    if (playBtn) playBtn.addEventListener('click', (e) => { e.stopPropagation(); togglePlay(inst); });
    act('content').addEventListener('click', (e) => { e.stopPropagation(); openContent(inst); });
    act('settings').addEventListener('click', (e) => { e.stopPropagation(); openInstanceSettings(inst); });
    act('folder').addEventListener('click', (e) => { e.stopPropagation(); openInstanceFolder(inst); });
    act('shots').addEventListener('click', (e) => { e.stopPropagation(); openShots(inst); });
    act('delete').addEventListener('click', (e) => { e.stopPropagation(); deleteInstance(inst); });
    grid.appendChild(el);
  });
  grid.appendChild(addCard);

  if (state.selectedInstance && !selectedInstance()) state.selectedInstance = null;
  applyInstanceSelection();
  renderHeroActions();
  renderLaunchHero();
}

/* ---- install placeholders: a card exists from the first byte downloaded ---- */
function beginPendingInstall(name, version, loader, note) {
  const key = 'pending-' + Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 6);
  state.pendingInstalls.push({ key: key, name: name, version: version || '', loader: loader || '', note: note || 'Downloading…' });
  renderInstances();
  return key;
}
function updatePendingInstall(key, note) {
  if (!key) return;
  const p = (state.pendingInstalls || []).find((x) => x.key === key);
  if (!p || !note || p.note === note) return;
  p.note = note;
  renderInstances();
}
function endPendingInstall(key) {
  if (!key) return;
  const before = state.pendingInstalls.length;
  state.pendingInstalls = (state.pendingInstalls || []).filter((x) => x.key !== key);
  if (state.pendingInstalls.length !== before) renderInstances();
}

function selectInstance(id) {
  state.selectedInstance = state.selectedInstance === id ? null : id;
  applyInstanceSelection();
  renderHeroActions();
  renderLaunchHero();
}function clearInstanceSelection() {
  if (!state.selectedInstance) return;
  state.selectedInstance = null;
  applyInstanceSelection();
  renderHeroActions();
  renderLaunchHero();
}

function applyInstanceSelection() {
  const inst = selectedInstance();
  document.body.classList.toggle('instance-selected', !!inst);
  $$('#instGrid > .inst-card[data-inst-id]').forEach((el) => {
    el.classList.toggle('is-selected', !!inst && el.dataset.instId === inst.id);
  });
}

function renderHeroActions() {
  const box = $('#heroActions');
  const title = $('#heroTitle');
  const sub = $('#instCountText');
  if (!box) return;
  const inst = selectedInstance();

  if (!inst) {
    box.hidden = true;
    box.innerHTML = '';
    if (title) title.innerHTML = HERO_TITLE_DEFAULT;
    if (sub) sub.innerHTML = instancesSummary();
    return;
  }

  const running = state.running.has(inst.id);
  const starting = state.starting.has(inst.id);
  box.hidden = false;
  box.innerHTML =
    (starting
      ? '<button class="btn btn-play" disabled><span class="spin"></span>Starting…</button>'
      : '<button class="btn btn-play' + (running ? ' playing' : '') + '" data-act="play" data-tip="' + (running ? 'Stop ' : 'Play ') + esc(inst.name) + '">' +
        (running ? 'Stop' : 'Play') + '</button>') +
    '<button class="btn btn-tonal" data-act="content" data-tip="Mods, packs and more">Content</button>' +
    '<button class="btn btn-tonal" data-act="shots" data-tip="Screenshots from this instance">Screenshots</button>' +
    '<button class="btn btn-tonal" data-act="folder" data-tip="Open the instance folder">Folder</button>' +
    '<button class="btn btn-tonal" data-act="settings" data-tip="Instance settings">Settings</button>' +
    '<button class="btn btn-danger" data-act="delete" data-tip="Delete this instance">Delete</button>' +
    '<button class="btn btn-ghost hero-close" data-act="close" data-tip="Close instance view (Esc)">' +
    '<svg viewBox="0 0 24 24"><g fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round"><path d="m6 6 12 12M18 6 6 18"/></g></svg></button>';

  if (title) title.textContent = inst.name;
  if (sub) {
    sub.innerHTML = esc(inst.version) + ' &middot; ' + esc(inst.loader) +
      (inst.javaMajor ? ' &middot; Java ' + esc(String(inst.javaMajor)) : '');
  }

  const play = box.querySelector('[data-act=play]');
  if (play) play.addEventListener('click', () => togglePlay(inst));
  box.querySelector('[data-act=content]').addEventListener('click', () => openContent(inst));
  box.querySelector('[data-act=shots]').addEventListener('click', () => openShots(inst));
  box.querySelector('[data-act=folder]').addEventListener('click', () => openInstanceFolder(inst));
  box.querySelector('[data-act=settings]').addEventListener('click', () => openInstanceSettings(inst));
  box.querySelector('[data-act=delete]').addEventListener('click', () => deleteInstance(inst));
  box.querySelector('[data-act=close]').addEventListener('click', clearInstanceSelection);
}

/* ================= instance icons ================= */
const INSTANCE_ICONS = [
  { n: 'Grass block', c: '#4f8f3a', s: '<rect x="3" y="5" width="18" height="16" rx="3.5" fill="#9a6a3f"/><path d="M3 8.5A3.5 3.5 0 0 1 6.5 5h11A3.5 3.5 0 0 1 21 8.5v1.9l-2.7-1.3v1.7l-3.1-1.6v2l-3-1.5v1.7L9.1 9.9l-3 1.5V9.7L3 11z" fill="#6abe45"/><circle cx="8.5" cy="16.5" r="1.3" fill="#7c5228"/><circle cx="15" cy="18.5" r="1" fill="#7c5228"/>' },
  { n: 'Diamond', c: '#0ea5e9', s: '<path d="M7.2 4h9.6L20.5 9 12 20.5 3.5 9z" fill="#38bdf8"/><path d="M7.2 4h9.6l1.7 2.5H5.5z" fill="#bae6fd"/><path d="M3.5 9h17L12 20.5z" fill="#0284c7" opacity=".38"/><path d="M9 9l3 9.2L15 9" fill="none" stroke="#e0f2fe" stroke-width="1.1" opacity=".8"/><path d="M15.8 2.4l.7 1.9 1.9.7-1.9.7-.7 1.9-.7-1.9-1.9-.7 1.9-.7z" fill="#e0f2fe"/>' },
  { n: 'Pickaxe', c: '#a16207', s: '<path d="M4.8 19.2 12.6 11.4" stroke="#b07a3f" stroke-width="3" stroke-linecap="round"/><path d="M8.5 4.6c4.3-2.5 9.7-1.3 12.5 2.7-3.7-1-7.3-.9-10.5 1-1.3.7-2.6.6-2-3.7z" fill="#d3dde6"/><path d="M10.4 6.3c2.4 1.1 4.4 2 6 3.4" stroke="#94a3b8" stroke-width="1.3" fill="none" stroke-linecap="round"/>' },
  { n: 'Sword', c: '#64748b', s: '<path d="M13.8 3.4 20.6 2.6l-.8 6.8-9.6 9.6-2.8-2.8z" fill="#e8eef4"/><path d="M13.8 3.4 7.4 16.2l2.8 2.8 9.6-9.6z" fill="#c3cedb" opacity=".65"/><rect x="6.9" y="14.6" width="6.2" height="2.6" rx="1.3" transform="rotate(-45 10 15.9)" fill="#d97706"/><path d="M9 15.5 4.8 19.7" stroke="#8a5a2b" stroke-width="2.8" stroke-linecap="round"/><circle cx="4.4" cy="20" r="1.5" fill="#d97706"/>' },
  { n: 'Creeper', c: '#3fa63a', s: '<rect x="3" y="3" width="18" height="18" rx="4" fill="#43a047"/><rect x="6.2" y="5.6" width="3.4" height="3.2" rx="1" fill="#2e7d32"/><rect x="14.4" y="14" width="3.4" height="3.8" rx="1" fill="#2e7d32"/><rect x="7" y="8.4" width="3.8" height="4.2" rx="1" fill="#10240f"/><rect x="13.2" y="8.4" width="3.8" height="4.2" rx="1" fill="#10240f"/><path d="M10 12.6h4v2.6h-4z" fill="#10240f"/><path d="M8.6 16.8h6.8v2.2H8.6z" fill="#10240f"/>' },
  { n: 'Apple', c: '#dc2626', s: '<path d="M12 7.2C10.3 5.4 7.4 5.4 5.7 7.3 3.9 9.3 4.2 12.6 5.6 15.4c1.2 2.4 3 4.6 4.8 4.9.6.1 1-.1 1.6-.1s1 .2 1.6.1c1.8-.3 3.6-2.5 4.8-4.9 1.4-2.8 1.7-6.1-.1-8.1-1.7-1.9-4.6-1.9-6.3-.1z" fill="#ef4444"/><path d="M12 6.8c.2-1.8 1.3-3.1 3.1-3.6.2 1.8-.8 3.4-3.1 3.6z" fill="#4ade80"/><path d="M12 6.8c0-1.2.3-2.3 1-3.2" stroke="#8a5a2b" stroke-width="1.6" fill="none" stroke-linecap="round"/><path d="M7.6 9.8c.7-.8 1.7-1.1 2.7-.9" stroke="#fecaca" stroke-width="1.6" fill="none" stroke-linecap="round"/>' },
  { n: 'Heart', c: '#db2777', s: '<path d="M12 20.2S3.8 15.1 3.8 9.6A4.6 4.6 0 0 1 12 6.7a4.6 4.6 0 0 1 8.2 2.9c0 5.5-8.2 10.6-8.2 10.6z" fill="#f472b6"/><path d="M7.8 8.6c.7-1 1.9-1.5 3-1.2" stroke="#fbcfe8" stroke-width="1.7" fill="none" stroke-linecap="round"/>' },
  { n: 'Torch', c: '#d97706', s: '<rect x="10.6" y="11" width="2.8" height="9.5" rx="1.4" fill="#a16207"/><path d="M12 2.8c2.9 2.9 3.4 5.4 2.2 7.3-.8 1.2-2.4 1.9-2.2 1.9s-1.4-.7-2.2-1.9C8.6 8.2 9.1 5.7 12 2.8z" fill="#fbbf24"/><path d="M12 6.2c1.3 1.3 1.6 2.5 1 3.6-.4.7-1 .9-1 .9s-.6-.2-1-.9c-.6-1.1-.3-2.3 1-3.6z" fill="#fef3c7"/>' },
  { n: 'Ender pearl', c: '#0891b2', s: '<circle cx="12" cy="12" r="8" fill="#22d3ee"/><path d="M6.5 10.5c2-2.6 5-3.4 7.6-2.2 2.3 1.1 3.4 3.4 2.8 5.7-.5 2-2.3 3.4-4.4 3.4-2.4 0-4.3-1.7-4.6-4" stroke="#0e7490" stroke-width="1.7" fill="none" stroke-linecap="round"/><circle cx="9" cy="8.8" r="1.7" fill="#ecfeff" opacity=".85"/>' },
  { n: 'Nether star', c: '#ca8a04', s: '<path d="M12 2.6c.9 4.6 2.1 6.8 3.1 7.6 1 .8 3.4 1.4 6.3 1.8-2.9.4-5.3 1-6.3 1.8-1 .8-2.2 3-3.1 7.6-.9-4.6-2.1-6.8-3.1-7.6-1-.8-3.4-1.4-6.3-1.8 2.9-.4 5.3-1 6.3-1.8 1-.8 2.2-3 3.1-7.6z" fill="#fde047"/><path d="M12 8.2c.5 2 1 3 1.5 3.4.5.4 1.6.7 2.9.9-1.3.2-2.4.5-2.9.9-.5.4-1 1.4-1.5 3.4-.5-2-1-3-1.5-3.4-.5-.4-1.6-.7-2.9-.9 1.3-.2 2.4-.5 2.9-.9.5-.4 1-1.4 1.5-3.4z" fill="#fef9c3"/>' },
  { n: 'Potion', c: '#7c3aed', s: '<path d="M10.2 3h3.6v3.8l2.8 3.8v8.2a2.2 2.2 0 0 1-2.2 2.2H9.6a2.2 2.2 0 0 1-2.2-2.2v-8.2l2.8-3.8z" fill="#c4b5fd"/><path d="M7.4 13.2h9.2v5.6a2.2 2.2 0 0 1-2.2 2.2H9.6a2.2 2.2 0 0 1-2.2-2.2z" fill="#a855f7"/><circle cx="10.8" cy="16.4" r="1.1" fill="#f5d0fe"/><circle cx="13.6" cy="18.2" r=".9" fill="#f5d0fe" opacity=".8"/><rect x="9.8" y="2" width="4.4" height="2.2" rx="1.1" fill="#8b5cf6"/>' },
  { n: 'Chest', c: '#b45309', s: '<rect x="3" y="7.5" width="18" height="12.5" rx="2.5" fill="#a16207"/><path d="M3 10a2.5 2.5 0 0 1 2.5-2.5h13A2.5 2.5 0 0 1 21 10v1.8H3z" fill="#ca8a04"/><rect x="3" y="11.6" width="18" height="1.7" fill="#78350f"/><rect x="10.2" y="10.4" width="3.6" height="4.6" rx="1" fill="#fbbf24"/><rect x="11.3" y="12.2" width="1.4" height="1.9" rx=".6" fill="#78350f"/>' },
  { n: 'Crafting table', c: '#92400e', s: '<rect x="3" y="3" width="18" height="18" rx="3.5" fill="#b45309"/><rect x="5" y="5" width="14" height="14" rx="2" fill="#d97706"/><path d="M5 9.6h14M5 14.3h14M9.6 5v14M14.3 5v14" stroke="#8a4d08" stroke-width="1.5"/><rect x="6.8" y="6.8" width="1.9" height="1.9" rx=".6" fill="#fcd34d"/><rect x="15.3" y="15.3" width="1.9" height="1.9" rx=".6" fill="#fcd34d"/>' },
  { n: 'Furnace', c: '#475569', s: '<rect x="3" y="3" width="18" height="18" rx="3.5" fill="#64748b"/><rect x="5.2" y="5.2" width="13.6" height="13.6" rx="2" fill="#475569"/><rect x="7" y="9.5" width="10" height="7.5" rx="1.5" fill="#1e293b"/><path d="M12 10.8c1.1 1.5 2 2.7 2 4.1a2 2 0 1 1-4 0c0-1.4.9-2.6 2-4.1z" fill="#fb923c"/><path d="M12 13.2c.6.8 1 1.5 1 2.2a1 1 0 1 1-2 0c0-.7.4-1.4 1-2.2z" fill="#fde68a"/><rect x="6.2" y="6.4" width="11.6" height="1.5" rx=".7" fill="#94a3b8"/>' },
  { n: 'TNT', c: '#dc2626', s: '<rect x="3" y="6.5" width="18" height="13.5" rx="3" fill="#dc2626"/><rect x="6.2" y="6.5" width="3.6" height="13.5" fill="#f8fafc"/><rect x="14.2" y="6.5" width="3.6" height="13.5" fill="#f8fafc"/><rect x="3" y="11.4" width="18" height="3.6" fill="#ef4444"/><path d="M15.5 6.5c.4-1.8 1.8-3 3.8-3.2" stroke="#d97706" stroke-width="1.7" fill="none" stroke-linecap="round"/><path d="M19.6 2.2l.7 1.6 1.6.7-1.6.7-.7 1.6-.7-1.6-1.6-.7 1.6-.7z" fill="#fbbf24"/>' },
  { n: 'Book', c: '#1d4ed8', s: '<rect x="5" y="3" width="14.5" height="18" rx="2.5" fill="#2563eb"/><rect x="7.6" y="5.4" width="10.4" height="13.2" rx="1.4" fill="#f8fafc"/><path d="M9.8 8.6h6M9.8 11.4h6M9.8 14.2h4" stroke="#94a3b8" stroke-width="1.5" stroke-linecap="round"/><rect x="5" y="3" width="2.6" height="18" rx="1.3" fill="#1e40af"/>' },
  { n: 'Compass', c: '#475569', s: '<circle cx="12" cy="12" r="8.6" fill="#8fa3b8"/><circle cx="12" cy="12" r="6.3" fill="#16202c"/><path d="m15.8 8.2-2.2 5.4-5.4 2.2 2.2-5.4z" fill="#f87171"/><circle cx="12" cy="12" r="1.3" fill="#e2e8f0"/><path d="M12 3.8v1.7M12 18.5v1.7M3.8 12h1.7M18.5 12h1.7" stroke="#cbd5e1" stroke-width="1.4" stroke-linecap="round"/>' },
  { n: 'Clock', c: '#b45309', s: '<circle cx="12" cy="12" r="8.6" fill="#d97706"/><circle cx="12" cy="12" r="6.6" fill="#fef3c7"/><path d="M12 7.2V12l3.2 2" stroke="#92400e" stroke-width="1.9" fill="none" stroke-linecap="round" stroke-linejoin="round"/><circle cx="12" cy="12" r="1.1" fill="#92400e"/>' },
  { n: 'Bucket', c: '#475569', s: '<path d="M6.2 7.2h11.6l-1.5 12a2 2 0 0 1-2 1.8H9.7a2 2 0 0 1-2-1.8z" fill="#9fb0bf"/><rect x="4.8" y="5.4" width="14.4" height="3" rx="1.5" fill="#cbd5e1"/><path d="M7.6 11h8.8l-.4 3.4H8z" fill="#38bdf8"/>' },
  { n: 'Emerald', c: '#059669', s: '<path d="M8 3.5h8l3.8 6.5L12 20.5 4.2 10z" fill="#10b981"/><path d="M8 3.5h8l1.7 2.8H6.3z" fill="#6ee7b7"/><path d="M4.2 10h15.6L12 20.5z" fill="#059669" opacity=".45"/><path d="M8.5 10h7L12 17.8z" fill="#34d399" opacity=".7"/>' },
  { n: 'Gold ingot', c: '#ca8a04', s: '<path d="M8 7h8l3.5 7.5H4.5z" fill="#eab308"/><path d="M8 7h8l1.7 3.6H6.3z" fill="#fde047"/><path d="M7 12.8h10" stroke="#fef9c3" stroke-width="1.3" opacity=".8" stroke-linecap="round"/>' },
  { n: 'Redstone', c: '#991b1b', s: '<rect x="4" y="4" width="16" height="16" rx="4" fill="#991b1b"/><path d="M8 8.5h8v2h-2v3h2v2H8v-2h2v-3H8z" fill="#ef4444"/><circle cx="8" cy="8.5" r="1.1" fill="#fecaca"/><circle cx="16" cy="15.5" r="1.1" fill="#fecaca" opacity=".75"/>' },
  { n: 'Snowflake', c: '#0369a1', s: '<g stroke="#7dd3fc" stroke-width="2.1" stroke-linecap="round"><path d="M12 3.2v17.6M4.4 7.6l15.2 8.8M4.4 16.4l15.2-8.8"/><path d="M12 6.4 9.8 4.2M12 6.4l2.2-2.2M12 17.6l-2.2 2.2M12 17.6l2.2 2.2M6.2 9.8 3.4 9.2M6.2 9.8l-.6 2.8M17.8 14.2l2.8.6M17.8 14.2l.6-2.8"/></g><circle cx="12" cy="12" r="1.5" fill="#e0f2fe"/>' },
  { n: 'Sun', c: '#d97706', s: '<circle cx="12" cy="12" r="4.6" fill="#fbbf24"/><circle cx="12" cy="12" r="2.8" fill="#fde68a"/><g stroke="#f59e0b" stroke-width="2.2" stroke-linecap="round"><path d="M12 2.4v2.8M12 18.8v2.8M2.4 12h2.8M18.8 12h2.8M4.9 4.9l2 2M17.1 17.1l2 2M19.1 4.9l-2 2M6.9 17.1l-2 2"/></g>' },
];

const ICON_COUNT = INSTANCE_ICONS.length;

function hashIcon(v) {
  const s = String(v == null ? '' : v);
  let h = 0;
  for (let i = 0; i < s.length; i++) h = (h * 31 + s.charCodeAt(i)) >>> 0;
  return h % ICON_COUNT;
}

function iconIndex(value) {
  const n = Number(value);
  if (!Number.isFinite(n)) return null;
  return ((Math.floor(n) % ICON_COUNT) + ICON_COUNT) % ICON_COUNT;
}

function instanceIconIndex(inst) {
  const picked = inst ? iconIndex(inst.icon) : null;
  return picked == null ? hashIcon(inst && (inst.id || inst.name)) : picked;
}

function instanceIconTile(inst, px, cls) {
  const ic = INSTANCE_ICONS[instanceIconIndex(inst)];
  const size = Number(px) || 38;
  return '<span class="inst-glyph ' + (cls || '') + '" style="--tile:' + ic.c + '" data-tip="' + esc(ic.n) + '">' +
    '<svg viewBox="0 0 24 24" width="' + size + '" height="' + size + '" aria-hidden="true">' + ic.s + '</svg></span>';
}

function iconChoiceHtml(selected) {
  return INSTANCE_ICONS.map((ic, i) =>
    '<button type="button" class="icon-choice' + (i === selected ? ' is-active' : '') + '" data-icon="' + i + '" data-tip="' + esc(ic.n) + '" aria-label="' + esc(ic.n) + '" aria-pressed="' + (i === selected ? 'true' : 'false') + '">' +
    '<span class="inst-glyph" style="--tile:' + ic.c + '"><svg viewBox="0 0 24 24" width="22" height="22" aria-hidden="true">' + ic.s + '</svg></span>' +
    '</button>'
  ).join('');
}

function paintIconPicker(el, selected) {
  if (!el) return;
  el.innerHTML = iconChoiceHtml(selected);
}

function randomIconIndex(except) {
  if (ICON_COUNT < 2) return 0;
  let pick = Math.floor(Math.random() * ICON_COUNT);
  if (pick === except) pick = (pick + 1 + Math.floor(Math.random() * (ICON_COUNT - 1))) % ICON_COUNT;
  return pick;
}

/* ================= lunar launcher shell ================= */

function launchTarget() {
  const selected = selectedInstance();
  if (selected) return selected;
  for (const inst of state.instances) {
    if (state.running.has(inst.id) || state.starting.has(inst.id)) return inst;
  }
  return state.instances[0] || null;
}

function quickCrest(inst) {
  if (!inst) return '';
  const running = state.running.has(inst.id);
  return instanceIconTile(inst, 24, 'qp-glyph' + (running ? ' is-running' : ''));
}

function renderQuickPlay() {
  const box = $('#quickPlayList');
  if (!box) return;
  const list = state.instances.slice(0, 10);
  const active = launchTarget();
  let html = list.map((inst, i) =>
    '<button class="qp-item' + (active && active.id === inst.id ? ' is-selected' : '') + '" data-qp-id="' + esc(inst.id) + '" data-tip="' + esc(inst.name + ' — ' + inst.version) + '">' +
    quickCrest(inst) + '</button>'
  ).join('');
  if (list.length < 10) {
    html += '<button class="qp-item qp-add" id="qpAdd" data-tip="Create an instance"><svg viewBox="0 0 24 24"><g fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round"><path d="M12 5v14M5 12h14"/></g></svg></button>';
  }
  if (!list.length) html = '<span class="qp-empty">No instances yet — create one to quick play.</span>' + html;
  box.innerHTML = html;
}

function renderLaunchHero() {
  renderQuickPlay();
  const title = $('#launchTitle');
  if (!title) return;
  const inst = launchTarget();
  const name = $('#launchInstName');
  const badge = $('#launchLoader');
  const version = $('#launchVersion');
  const status = $('#launchStatus');
  const main = $('#btnLaunchMain');
  const menu = $('#launchMenu');
  const caret = $('#btnLaunchMenu');
  const split = main && main.parentElement;
  const icon = $('#launchIcon');
  if (!inst) {
    title.textContent = 'CREATE INSTANCE';
    if (icon) icon.innerHTML = '';
    if (name) name.textContent = 'No instance yet';
    if (badge) badge.textContent = 'NEW';
    if (version) version.textContent = 'setup';
    if (status) status.textContent = 'Ready to play — everything runs on this PC';
    if (main) { main.dataset.mode = 'create'; main.disabled = false; }
    if (caret) caret.hidden = false;
    if (split) split.classList.remove('is-busy');
    if (menu) menu.hidden = true;
    return;
  }
  const running = state.running.has(inst.id);
  const starting = state.starting.has(inst.id);
  const updating = state.updating.has(inst.id);
  const checking = !updating && state.checking.has(inst.id);
  const installing = state.installing.has(inst.id);
  /* The hero button wears the same state colors as the instance card:
     checking (orange) and updating (purple) while Play checks/applies
     mods, starting while Java spawns, STOP GAME while running. */
  const busy = running || starting || updating || installing || checking;
  title.textContent = installing ? 'INSTALLING…' : checking ? 'CHECKING…' : updating ? 'UPDATING…' : starting ? 'STARTING…' : running ? 'STOP GAME' : 'LAUNCH GAME';
  if (icon) icon.innerHTML = instanceIconTile(inst, 20, 'launch-glyph');
  if (name) name.textContent = inst.name;
  if (badge) {
    const loader = String(inst.loader || 'vanilla');
    badge.textContent = loader.slice(0, 8).toUpperCase();
  }
  if (version) version.textContent = inst.version || '';
  if (status) {
    status.textContent = installing
      ? ('Installing ' + inst.name + '…')
      : checking
        ? (state.updateNote || ('Checking mods, textures, shaders and datapacks for ' + inst.name + '…'))
        : updating
          ? (state.updateNote || ('Updating mods for ' + inst.name + '…'))
          : starting
            ? ('Preparing ' + inst.name + '…')
            : running
              ? (inst.name + ' is running')
              : ('Ready - ' + (inst.version || 'local') + ' on ' + (inst.loader || 'vanilla'));
  }
  if (main) {
    main.dataset.mode = installing ? 'installing' : checking ? 'checking' : updating ? 'updating' : starting ? 'starting' : running ? 'stop' : 'play';
    main.disabled = starting || updating || installing || checking;
  }
  // No instance switching while a launch is in flight or the game is running:
  // the dropdown chevron is hidden and any open menu is closed.
  if (caret) caret.hidden = busy;
  if (split) split.classList.toggle('is-busy', busy);
  if (menu && busy) menu.hidden = true;
}

function renderLaunchMenu() {
  const menu = $('#launchMenu');
  if (!menu) return;
  const current = launchTarget();
  const rows = state.instances.map((inst) => {
    const running = state.running.has(inst.id);
    return '<button class="launch-item' + (current && current.id === inst.id ? ' is-active' : '') + '" data-launch-id="' + esc(inst.id) + '">' +
      instanceIconTile(inst, 22, 'launch-item-glyph') +
      '<span class="launch-item-main">' +
      '<span class="launch-item-name">' + esc(inst.name) + '</span>' +
      '<span class="launch-item-sub">' + esc(inst.version || '') + ' · ' + esc(String(inst.loader || 'vanilla')) + '</span>' +
      '</span>' +
      (running ? '<span class="launch-item-badge">RUNNING</span>' : '') +
      '</button>';
  }).join('');
  menu.innerHTML = '<div class="launch-menu-head">Choose an instance</div>' + rows +
    '<button class="launch-item" data-launch-id="__new">' +
    '<span class="launch-item-main"><span class="launch-item-name">+ Create a new instance</span>' +
    '<span class="launch-item-sub">Pick a Minecraft version and loader</span></span>' +
    '</button>';
  /* a re-render changes the panel's height; re-place it if it is on screen */
  if (!menu.hidden) placeOpenPopovers();
}

function friendHeadSvg(hex) {
  const seed = String(hex || '');
  let h = 0;
  for (let i = 0; i < seed.length; i++) h = (h * 31 + seed.charCodeAt(i)) >>> 0;
  const palette = [
    ['#f1c27d', '#1e293b'], ['#eab676', '#422006'], ['#cbd5e1', '#0f172a'],
    ['#d6a273', '#292524'], ['#94a3b8', '#1e1b4b'], ['#a16207', '#422006'],
  ];
  const p = palette[h % palette.length];
  return '<svg viewBox="0 0 8 8" shape-rendering="crispEdges" aria-hidden="true">' +
    '<rect width="8" height="8" fill="' + p[0] + '"/>' +
    '<rect x="0" y="0" width="8" height="2" fill="' + p[1] + '"/>' +
    '<rect x="0" y="2" width="1" height="2" fill="' + p[1] + '"/>' +
    '<rect x="7" y="2" width="1" height="2" fill="' + p[1] + '"/>' +
    '<rect x="1" y="4" width="2" height="1" fill="#ffffff"/>' +
    '<rect x="2" y="4" width="1" height="1" fill="#1e293b"/>' +
    '<rect x="5" y="4" width="2" height="1" fill="#ffffff"/>' +
    '<rect x="5" y="4" width="1" height="1" fill="#1e293b"/>' +
    '<rect x="3" y="6" width="2" height="1" fill="rgba(0,0,0,0.22)"/>' +
    '</svg>';
}

function renderFriendsRail(friends) {
  const box = $('#friendsRailList');
  if (!box) return;
  if (!state.session) {
    box.innerHTML = '<div class="friend-empty">Sign in to see your friends and start a Tree House chat.</div>';
    return;
  }
  const list = Array.isArray(friends) ? friends : ((state.social && state.social.friends) || []);
  if (!list.length) {
    box.innerHTML = '<div class="friend-empty">No friends yet. Add someone in Tree House with their UID.</div>';
    return;
  }
  box.innerHTML = list.slice(0, 40).map((f) => {
    const online = !!(f.presence && f.presence.online);
    const lastAt = f.last && f.last.at ? new Date(f.last.at).toLocaleDateString() : '';
    const status = online
      ? (f.last ? 'Playing Minecraft' : 'Online in launcher')
      : (lastAt ? 'Last seen ' + lastAt : 'Offline');
    const name = f.name || (f.npub ? shortUid(f.npub) : 'Friend');
    const unread = Number(f.unread) || 0;
    return '<button class="friend-row" data-friend-hex="' + esc(f.hex || '') + '" data-tip="' + esc('Open Tree House — ' + name) + '">' +
      '<span class="friend-avatar">' + friendHeadSvg(f.hex) + '<span class="friend-dot' + (online ? ' online' : '') + '"></span></span>' +
      '<span class="friend-meta"><span class="friend-name">' + esc(name) + '</span>' +
      '<span class="friend-status">' + esc(status) + '</span></span>' +
      (unread ? '<span class="friend-unread">' + (unread > 99 ? '99+' : String(unread)) + '</span>' : '') +
      '</button>';
  }).join('');
}

async function refreshFriendsRail(friends) {
  if (Array.isArray(friends)) { renderFriendsRail(friends); return; }
  if (!state.session) { renderFriendsRail([]); return; }
  try {
    const r = await window.ws.social.friends();
    if (r && r.ok) renderFriendsRail(r.friends || []);
    else renderFriendsRail([]);
  } catch (_) {
    renderFriendsRail([]);
  }
}

function bindLunarShell() {
  const logo = $('#btnHomeLogo');
  if (logo) logo.onclick = () => switchPage('home');

  const main = $('#btnLaunchMain');
  if (main && !main.dataset.bound) {
    main.dataset.bound = '1';
    main.onclick = () => {
      const inst = launchTarget();
      if (!inst) { openCreate(); return; }
      togglePlay(inst);
    };
  }

  const caret = $('#btnLaunchMenu');
  if (caret && !caret.dataset.bound) {
    caret.dataset.bound = '1';
    caret.onclick = (e) => {
      e.stopPropagation();
      const menu = $('#launchMenu');
      if (!menu) return;
      if (menu.hidden) {
        renderLaunchMenu();
        menu.hidden = false;
        mountPopover(menu);
        placeOpenPopovers();
      } else {
        menu.hidden = true;
        unmountPopover(menu);
      }
    };
  }

  const menu = $('#launchMenu');
  if (menu && !menu.dataset.bound) {
    menu.dataset.bound = '1';
    menu.onclick = (e) => {
      const btn = e.target.closest('[data-launch-id]');
      if (!btn) return;
      const id = btn.dataset.launchId;
      menu.hidden = true;
      unmountPopover(menu);
      if (id === '__new') { openCreate(); return; }
      state.selectedInstance = id;
      applyInstanceSelection();
      renderLaunchHero();
      const inst = selectedInstance();
      if (inst) toast(inst.name + ' selected');
    };
  }

  document.addEventListener('click', (e) => {
    const m = $('#launchMenu');
    if (m && !m.hidden && !e.target.closest('#launchMenu') && !e.target.closest('#btnLaunchMenu')) {
      m.hidden = true;
      unmountPopover(m);
    }
  });

  const qp = $('#quickPlayList');
  if (qp && !qp.dataset.bound) {
    qp.dataset.bound = '1';
    qp.onclick = (e) => {
      if (e.target.closest('#qpAdd')) { openCreate(); return; }
      const btn = e.target.closest('[data-qp-id]');
      if (!btn) return;
      const inst = state.instances.find((x) => x.id === btn.dataset.qpId);
      if (!inst) return;
      state.selectedInstance = inst.id;
      applyInstanceSelection();
      switchPage('home');
      renderLaunchHero();
      toast(inst.name + ' ready — press Launch to play');
    };
  }

  const inbox = $('#btnInbox');
  if (inbox) inbox.onclick = () => switchPage('social');
  const friendsView = $('#btnFriendsView');
  if (friendsView) friendsView.onclick = () => switchPage('social');
  const house = $('#btnOpenTreeHouse');
  if (house) house.onclick = () => switchPage('social');

  const rail = $('#friendsRailList');
  if (rail && !rail.dataset.bound) {
    rail.dataset.bound = '1';
    rail.onclick = (e) => {
      const row = e.target.closest('[data-friend-hex]');
      if (!row) return;
      const f = ((state.social && state.social.friends) || []).find((x) => x.hex === row.dataset.friendHex);
      switchPage('social');
      toast(f ? ('Open Tree House to chat with ' + f.name) : 'Open Tree House');
    };
  }

  const dismiss = $('#btnDismissAnnounce');
  if (dismiss) dismiss.onclick = () => { const b = $('#announceBanner'); if (b) b.remove(); };

  const newsCreate = $('#newsCreate');
  if (newsCreate) {
    const go = () => openCreate();
    newsCreate.onclick = go;
    newsCreate.onkeydown = (e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); go(); } };
  }
  const newsSocial = $('#newsSocial');
  if (newsSocial) {
    const go = () => switchPage('social');
    newsSocial.onclick = go;
    newsSocial.onkeydown = (e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); go(); } };
  }

  const viewNews = $('#btnViewNews');
  if (viewNews) {
    viewNews.onclick = () => {
      switchPage('settings');
      setTimeout(() => {
        const tab = $('[data-settings-tab="changelog"]');
        if (tab) tab.click();
      }, 80);
    };
  }

  renderLaunchHero();
}

function openInstanceFolder(inst) {
  toast('Opening folder…');
  try {
    Promise.resolve(window.ws.inst.openMinecraft(inst.id))
      .then((r) => { if (r && r.ok === false) toast('Could not open folder', 'bad'); })
      .catch(() => {});
  } catch (_) {}
}

async function deleteInstance(inst) {
  if (!await window.tcConfirm('Delete "' + inst.name + '" and all its files? This cannot be undone.')) return;
  if (state.running.has(inst.id)) window.ws.mc.kill(state.running.get(inst.id));
  state.instances = state.instances.filter((x) => x.id !== inst.id);
  state.running.delete(inst.id);
  // every piece of per-instance UI state has to let go at once, or the card
  // grid keeps a ghost row or the hero keeps pointing at a folder that is gone
  state.starting.delete(inst.id);
  state.checking.delete(inst.id);
  state.updating.delete(inst.id);
  state.installing.delete(inst.id);
  try { state.updateChecks.delete(String(inst.id)); } catch (_) {}
  if (state.dlUpdatesCache && state.dlUpdatesCache.instanceId === inst.id) state.dlUpdatesCache = null;
  if (state.selectedInstance === inst.id) state.selectedInstance = null;
  if (state.content && state.content.instance && state.content.instance.id === inst.id) {
    state.content.instance = null;
    const ov = $('#contentOverlay');
    if (ov) ov.classList.remove('open');
  }
  const ss = state.shots;
  if (ss && ss.instance && ss.instance.id === inst.id) closeShots();
  renderInstances();
  try {
    await window.ws.inst.remove(inst.id);
    toast('Instance deleted');
  } catch (err) {
    toast('Delete failed: ' + ((err && err.message) || err || 'unknown'), 'bad', 5000);
  }
  loadInstances();
}

/* ================= screenshots ================= */
/* One gallery per instance, read from <instance>/minecraft/screenshots.
   Files are served over tcshot:// by the main process: the thumbnail URL
   points at a 512px JPEG the engine builds with createThumbnailFromPath,
   so a folder of 4K frames never lands in the renderer as base64. */
function shotsState() {
  if (!state.shots) state.shots = { instance: null, items: [], sel: new Set(), token: 0, view: -1, viewName: '' };
  return state.shots;
}

function shotUrl(id, name, thumb) {
  return 'tcshot://shot/?id=' + encodeURIComponent(id) +
    '&n=' + encodeURIComponent(name) + (thumb ? '&t=1' : '');
}

function fmtShotBytes(n) {
  const b = Number(n) || 0;
  if (b >= 1048576) return (b / 1048576).toFixed(1) + ' MB';
  if (b >= 1024) return Math.round(b / 1024) + ' KB';
  return b + ' B';
}

function shotDateLabel(name, mtime) {
  let d = null;
  const m = /^(\d{4})-(\d{2})-(\d{2})_(\d{2})\.(\d{2})\.(\d{2})/.exec(String(name));
  if (m) d = new Date(+m[1], +m[2] - 1, +m[3], +m[4], +m[5], +m[6]);
  if (!d || isNaN(d.getTime())) d = new Date(Number(mtime) || Date.now());
  try {
    return d.toLocaleString(undefined, {
      month: 'short', day: 'numeric', year: 'numeric', hour: '2-digit', minute: '2-digit',
    });
  } catch (_) {
    return d.toISOString().slice(0, 16).replace('T', ' ');
  }
}

function openShots(inst) {
  if (!inst) return;
  const s = shotsState();
  s.instance = inst;
  s.sel = new Set();
  s.view = -1;
  s.viewName = '';
  closeViewer(true);
  const nameEl = $('#shotsInstName');
  if (nameEl) nameEl.textContent = inst.name;
  const badge = $('#shotsCountBadge');
  if (badge) badge.textContent = '0';
  const grid = $('#shotsGrid');
  if (grid) grid.innerHTML = '<div class="shots-empty">Reading the screenshots folder…</div>';
  updateShotsSelInfo();
  $('#shotsOverlay').classList.add('open');
  renderShots(false);
  startShotWatch();
}

/* F2 in game drops a file into that folder while the launcher is open —
   the gallery should show it without a manual Refresh. */
let shotPoll = null;
function startShotWatch() {
  stopShotWatch();
  shotPoll = setInterval(async () => {
    try {
      if (document.hidden) return;
      const s = shotsState();
      const ov = $('#shotsOverlay');
      if (!s.instance || !ov || !ov.classList.contains('open')) return;
      const r = await window.ws.inst.screenshots({ instanceId: s.instance.id });
      if (!r || r.ok === false) return;
      const items = r.items || [];
      const key = items.map((i) => i.name + ':' + i.size).join('|');
      if (key === (s.items || []).map((i) => i.name + ':' + i.size).join('|')) return;
      s.items = items;
      const live = new Set(items.map((i) => i.name));
      s.sel = new Set([...s.sel].filter((n) => live.has(n)));
      reanchorViewer();
      const badge = $('#shotsCountBadge');
      if (badge) badge.textContent = String(items.length);
      paintShots();
    } catch (_) {}
  }, 5000);
}
function stopShotWatch() {
  if (shotPoll) { clearInterval(shotPoll); shotPoll = null; }
}

function closeShots() {
  stopShotWatch();
  closeViewer(true);
  const ov = $('#shotsOverlay');
  if (ov) ov.classList.remove('open');
  const s = shotsState();
  s.sel = new Set();
  s.view = -1;
  updateShotsSelInfo();
}

async function renderShots(force) {
  const s = shotsState();
  const inst = s.instance;
  if (!inst) return;
  const myToken = (s.token = (s.token || 0) + 1);
  const grid = $('#shotsGrid');
  if (grid && !s.items.length) grid.innerHTML = '<div class="shots-empty">Reading the screenshots folder…</div>';
  let res = null;
  try {
    res = await window.ws.inst.screenshots({ instanceId: inst.id });
  } catch (_) {}
  if (myToken !== s.token) return;
  if (!res || res.ok === false) {
    if (grid) grid.innerHTML = '<div class="shots-empty">Could not read the screenshots folder.</div>';
    return;
  }
  s.items = res.items || [];
  // selections only survive if the file still exists
  const live = new Set(s.items.map((i) => i.name));
  s.sel = new Set([...s.sel].filter((n) => live.has(n)));
  reanchorViewer();
  const badge = $('#shotsCountBadge');
  if (badge) badge.textContent = String(s.items.length);
  paintShots();
}

function paintShots() {
  const s = shotsState();
  const grid = $('#shotsGrid');
  if (!grid) return;
  grid.innerHTML = '';
  if (!s.items.length) {
    grid.innerHTML = '<div class="shots-empty">No screenshots yet.<br />Press <b>F2</b> in game — the picture lands in this folder and shows up here.</div>';
    updateShotsSelInfo();
    return;
  }
  const frag = document.createDocumentFragment();
  for (const it of s.items) {
    const on = s.sel.has(it.name);
    // the tile itself is the open target, so it cannot be a <button> — the
    // corner box is the real control and both stay reachable by keyboard
    const tile = document.createElement('div');
    tile.className = 'shot-tile' + (on ? ' is-sel' : '');
    tile.dataset.name = it.name;
    tile.setAttribute('role', 'button');
    tile.tabIndex = 0;
    tile.setAttribute('aria-pressed', on ? 'true' : 'false');
    tile.setAttribute('aria-label', 'Open ' + it.name);
    tile.innerHTML =
      '<div class="shot-frame">' +
      '<img loading="lazy" decoding="async" src="' + esc(shotUrl(s.instance.id, it.name, true)) + '" alt="" />' +
      '<button type="button" class="shot-check" data-check="1" aria-label="Select this screenshot" aria-pressed="' +
      (on ? 'true' : 'false') + '">&#10003;</button>' +
      '<span class="shot-badge">' + esc(fmtShotBytes(it.size)) + '</span>' +
      '</div>' +
      '<div class="shot-meta"><span class="shot-name" title="' + esc(it.name) + '">' + esc(it.name) + '</span>' +
      '<span class="shot-date">' + esc(shotDateLabel(it.name, it.mtime)) + '</span></div>';
    frag.appendChild(tile);
  }
  grid.appendChild(frag);
  updateShotsSelInfo();
}

function shotTileEl(name) {
  const grid = $('#shotsGrid');
  if (!grid) return null;
  const safe = (typeof CSS !== 'undefined' && CSS.escape) ? CSS.escape(name) : name.replace(/"/g, '\\"');
  return grid.querySelector('.shot-tile[data-name="' + safe + '"]');
}

function toggleShot(name) {
  const s = shotsState();
  if (s.sel.has(name)) s.sel.delete(name); else s.sel.add(name);
  const tile = shotTileEl(name);
  if (tile) {
    tile.classList.toggle('is-sel', s.sel.has(name));
    tile.setAttribute('aria-pressed', s.sel.has(name) ? 'true' : 'false');
    const check = tile.querySelector('.shot-check');
    if (check) check.setAttribute('aria-pressed', s.sel.has(name) ? 'true' : 'false');
  }
  updateShotsSelInfo();
}

function updateShotsSelInfo() {
  const s = shotsState();
  const n = s.sel.size;
  const info = $('#shotsSelInfo');
  if (info) {
    info.textContent = n
      ? n + (n === 1 ? ' screenshot selected' : ' screenshots selected')
      : (s.items && s.items.length ? 'Tap a picture to open it · tick the corner to select' : 'No screenshots');
    info.classList.toggle('armed', n > 0);
  }
  const del = $('#btnShotsDelete');
  if (del) del.disabled = !n;
  const clr = $('#btnShotsClear');
  if (clr) clr.disabled = !n;
  const all = $('#btnShotsSelectAll');
  if (all) all.disabled = !(s.items && s.items.length) || n === s.items.length;
}

/* ---------- full-frame viewer ----------
   The tapped tile IS the transition: the card is placed on that tile's exact
   screen rect (same 16:9 frame, same corner radius, scaled down) and eases to
   the centre while the scrim's backdrop blur fades up behind it. Close runs
   the frame backwards onto the tile, so the picture lands back where it came
   from instead of vanishing. */
const SHOT_EASE_OPEN = 'cubic-bezier(0.32, 0.72, 0, 1)';
const SHOT_EASE_CLOSE = 'cubic-bezier(0.24, 0.86, 0.28, 1)';
const SHOT_MS_OPEN = 500;
const SHOT_MS_CLOSE = 400;
const SHOT_TILE_RADIUS = 11;

function shotFrameRect(el) {
  if (!el) return null;
  const frame = el.querySelector ? (el.querySelector('.shot-frame') || el) : el;
  const r = frame.getBoundingClientRect();
  if (!r.width || !r.height) return null;
  return { left: r.left, top: r.top, width: r.width, height: r.height };
}

/* the card takes the picture's own proportions, so a 16:10 or ultrawide
   capture fills the frame instead of sitting in letterbox bars */
function shotRatioFor(name) {
  const tile = shotTileEl(name);
  const img = tile && tile.querySelector('.shot-frame img');
  if (img && img.naturalWidth > 0 && img.naturalHeight > 0) return img.naturalWidth / img.naturalHeight;
  return 16 / 9;
}

function sizeViewerCard(card, ratio) {
  const maxW = Math.min(window.innerWidth * 0.92, 1360);
  const maxH = window.innerHeight * 0.84;
  let w = maxW;
  let h = w / ratio;
  if (h > maxH) { h = maxH; w = h * ratio; }
  card.style.width = Math.round(w) + 'px';
  card.style.height = Math.round(h) + 'px';
}

function openViewer(name, tileEl) {
  const s = shotsState();
  const idx = (s.items || []).findIndex((i) => i.name === name);
  if (idx < 0) return;
  paintViewer(idx, shotFrameRect(tileEl || shotTileEl(name)));
}

function paintViewer(idx, fromRect) {
  const s = shotsState();
  const it = (s.items || [])[idx];
  if (!it || !s.instance) return;
  const viewer = $('#shotViewer');
  const card = $('#svCard');
  const thumb = $('#svThumb');
  const full = $('#svFull');
  if (!viewer || !card) return;
  const wasOpen = viewer.classList.contains('open');
  s.view = idx;
  s.viewName = it.name;
  if (card) sizeViewerCard(card, shotRatioFor(it.name));


  const nameEl = $('#svName');
  if (nameEl) nameEl.textContent = it.name;
  const dateEl = $('#svDate');
  if (dateEl) dateEl.textContent = shotDateLabel(it.name, it.mtime) + '  ·  ' + fmtShotBytes(it.size);
  const counter = $('#svCounter');
  if (counter) counter.textContent = (idx + 1) + ' / ' + s.items.length;
  const prev = $('#svPrev');
  if (prev) prev.disabled = idx <= 0;
  const next = $('#svNext');
  if (next) next.disabled = idx >= s.items.length - 1;

  // thumbnail first (already decoded from the grid), full frame fades in over it
  const tUrl = shotUrl(s.instance.id, it.name, true);
  const fUrl = shotUrl(s.instance.id, it.name, false);
  const ambient = $('#svAmbient');
  if (ambient && ambient.getAttribute('src') !== tUrl) ambient.src = tUrl;
  card.classList.remove('sv-ready');
  if (thumb && thumb.getAttribute('src') !== tUrl) thumb.src = tUrl;
  if (full) {
    full.dataset.want = fUrl;
    full.onload = () => { if (full.dataset.want === fUrl) card.classList.add('sv-ready'); };
    full.onerror = () => { card.classList.add('sv-ready'); };
    full.src = fUrl;
  }

  if (!wasOpen) {
    viewer.classList.remove('fading');
    viewer.classList.add('open');
    card.classList.remove('landing');
    const ov = $('#shotsOverlay');
    if (ov) ov.classList.add('viewing');
  }
  if (!fromRect) return;

  const cr = card.getBoundingClientRect();
  if (!cr.width || !cr.height) return;
  // cover, not fit: a tile that crops its picture still grows out of a frame
  // that is already filled to the edges
  const scl = Math.max(0.04, Math.max(fromRect.width / cr.width, fromRect.height / cr.height));
  const dx = (fromRect.left + fromRect.width / 2) - cr.left - (cr.width * scl) / 2;
  const dy = (fromRect.top + fromRect.height / 2) - cr.top - (cr.height * scl) / 2;
  const r0 = Math.round(SHOT_TILE_RADIUS / scl);
  card.animate([
    { transform: 'translate(' + dx + 'px,' + dy + 'px) scale(' + scl + ')', borderRadius: r0 + 'px' },
    { transform: 'translate(0px,0px) scale(1)', borderRadius: '26px' },
  ], { duration: SHOT_MS_OPEN, easing: SHOT_EASE_OPEN, fill: 'none' });
}

/* the folder can change under an open picture (F2 in game, external delete);
   keep the frame on the same file and bow out if that file is gone */
function reanchorViewer() {
  const s = shotsState();
  const viewer = $('#shotViewer');
  if (!viewer || !viewer.classList.contains('open')) return;
  const idx = (s.items || []).findIndex((i) => i.name === s.viewName);
  if (idx < 0) { closeViewer(true); return; }
  if (idx === s.view) return;
  s.view = idx;
  const counter = $('#svCounter');
  if (counter) counter.textContent = (idx + 1) + ' / ' + s.items.length;
  const prev = $('#svPrev');
  if (prev) prev.disabled = idx <= 0;
  const next = $('#svNext');
  if (next) next.disabled = idx >= s.items.length - 1;
}

function stepViewer(dir) {
  const s = shotsState();
  if (!s.instance || !s.items || !s.items.length) return;
  const next = (s.view || 0) + dir;
  if (next < 0 || next >= s.items.length) return;
  const card = $('#svCard');
  if (card) {
    // same beat the gallery uses: the incoming frame eases in from the side
    card.animate([
      { transform: 'translateX(' + (dir > 0 ? 26 : -26) + 'px) scale(0.986)', opacity: 0 },
      { transform: 'translateX(0) scale(1)', opacity: 1 },
    ], { duration: 280, easing: SHOT_EASE_OPEN, fill: 'none' });
  }
  paintViewer(next, null);
}

function closeViewer(instant) {
  const s = shotsState();
  const viewer = $('#shotViewer');
  if (!viewer || !viewer.classList.contains('open')) return;
  const card = $('#svCard');
  const it = s.items && s.items[s.view];
  const target = it ? shotFrameRect(shotTileEl(it.name)) : null;
  const cr = card ? card.getBoundingClientRect() : null;
  viewer.classList.add('fading');
  const done = () => {
    viewer.classList.remove('open', 'fading');
    if (card) card.classList.remove('landing');
    const ov = $('#shotsOverlay');
    if (ov) ov.classList.remove('viewing');
    if (card) card.style.transform = '';
    const full = $('#svFull');
    if (full) { full.onload = null; full.removeAttribute('src'); } // release the decoded frame
    const thumb = $('#svThumb');
    if (thumb) thumb.removeAttribute('src');
    const ambient = $('#svAmbient');
    if (ambient) ambient.removeAttribute('src');
    s.view = -1;
    s.viewName = '';
  };
  if (instant || !target || !cr || !cr.width) { done(); return; }
  // land exactly on the tile rect, non-uniform scale, cropping like the tile
  card.classList.add('landing');
  const sx = Math.max(0.04, target.width / cr.width);
  const sy = Math.max(0.04, target.height / cr.height);
  const dx = target.left - cr.left;
  const dy = target.top - cr.top;
  const r1 = Math.round(SHOT_TILE_RADIUS / Math.min(sx, sy));
  const anim = card.animate([
    { transform: 'translate(0px,0px) scale(1,1)', borderRadius: '26px' },
    { transform: 'translate(' + dx + 'px,' + dy + 'px) scale(' + sx + ',' + sy + ')', borderRadius: r1 + 'px' },
  ], { duration: SHOT_MS_CLOSE, easing: SHOT_EASE_CLOSE, fill: 'forwards' });
  anim.onfinish = () => { anim.cancel(); done(); };
}

function bindViewer() {
  const viewer = $('#shotViewer');
  if (!viewer) return;
  const close = $('#svClose');
  if (close) close.onclick = (e) => { e.stopPropagation(); closeViewer(); };
  const prev = $('#svPrev');
  if (prev) prev.onclick = (e) => { e.stopPropagation(); stepViewer(-1); };
  const next = $('#svNext');
  if (next) next.onclick = (e) => { e.stopPropagation(); stepViewer(1); };
  const reveal = $('#svReveal');
  if (reveal) reveal.onclick = (e) => {
    e.stopPropagation();
    const s = shotsState();
    const it = s.items && s.items[s.view];
    if (!s.instance || !it) return;
    window.ws.inst.revealScreenshot({ instanceId: s.instance.id, name: it.name }).catch(() => {});
  };
  // tapping the backdrop (or the blown-up picture itself) closes it
  viewer.addEventListener('click', (e) => {
    if (e.target === viewer || e.target === $('#svScrim') || e.target === $('#svCard') ||
        (e.target.classList && e.target.classList.contains('sv-img'))) {
      closeViewer();
    }
  });
  document.addEventListener('keydown', (e) => {
    if (!viewer.classList.contains('open')) return;
    if (e.key === 'ArrowLeft') { e.preventDefault(); stepViewer(-1); }
    else if (e.key === 'ArrowRight') { e.preventDefault(); stepViewer(1); }
  });
}

async function deleteSelectedShots() {
  const s = shotsState();
  if (!s.instance || !s.sel.size) return;
  const names = [...s.sel];
  const label = names.length === 1 ? 'this screenshot' : (names.length + ' screenshots');
  if (!await window.tcConfirm('Delete ' + label + '? The files are removed from disk.')) return;
  const btn = $('#btnShotsDelete');
  if (btn) btn.disabled = true;
  let r = null;
  try {
    r = await window.ws.inst.deleteScreenshots({ instanceId: s.instance.id, names });
  } catch (_) {}
  const removed = (r && r.removed) || [];
  const failed = (r && r.failed) || [];
  if (removed.length) toast('Deleted ' + removed.length + (removed.length === 1 ? ' screenshot' : ' screenshots'));
  if (failed.length) toast('Could not delete ' + failed.length + ' file' + (failed.length === 1 ? '' : 's'), 'bad', 5000);
  s.sel = new Set(failed);
  await renderShots(true);
  if (!removed.length && !failed.length) toast('Nothing was deleted', 'bad', 4000);
}

function bindShots() {
  const ov = $('#shotsOverlay');
  if (!ov) return;
  const close = $('#btnCloseShots');
  if (close) close.onclick = closeShots;
  ov.addEventListener('click', (e) => { if (e.target === ov) closeShots(); });
  const grid = $('#shotsGrid');
  if (grid) {
    grid.addEventListener('click', (e) => {
      const tile = e.target.closest('.shot-tile');
      if (!tile || !tile.dataset.name) return;
      // the corner box is the selection control; anywhere else opens the picture
      if (e.target.closest('.shot-check')) {
        e.stopPropagation();
        toggleShot(tile.dataset.name);
        return;
      }
      openViewer(tile.dataset.name, tile);
    });
    grid.addEventListener('keydown', (e) => {
      const tile = e.target.closest('.shot-tile');
      if (!tile || !tile.dataset.name) return;
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        openViewer(tile.dataset.name, tile);
      }
    });
  }
  bindViewer();
  const selAll = $('#btnShotsSelectAll');
  if (selAll) selAll.onclick = () => {
    const s = shotsState();
    s.sel = new Set((s.items || []).map((i) => i.name));
    paintShots();
  };
  const clr = $('#btnShotsClear');
  if (clr) clr.onclick = () => {
    const s = shotsState();
    s.sel = new Set();
    paintShots();
  };
  const del = $('#btnShotsDelete');
  if (del) del.onclick = deleteSelectedShots;
  const folder = $('#btnShotsFolder');
  if (folder) folder.onclick = () => {
    const s = shotsState();
    if (!s.instance) return;
    window.ws.inst.openScreenshots(s.instance.id)
      .then((r) => { if (r && r.ok === false) toast('Could not open the folder', 'bad'); })
      .catch(() => {});
  };
  const refresh = $('#btnShotsRefresh');
  if (refresh) refresh.onclick = () => renderShots(true);
}

/* ================= create instance ================= */
const CLIENT_VERSIONS = { '1.21.11': 1 };

function bindCreate() {
  const newBtn = $('#btnNewInstance');
  if (newBtn) newBtn.onclick = openCreate;
  $('#cardAddInstance').onclick = openCreate;
  $('#btnCloseCreate').onclick = () => {
    if (state.creating) return toast('Use Cancel to stop the download', 'bad');
    closeCreate();
  };
  $('#createOverlay').addEventListener('click', (e) => {
    if (e.target === $('#createOverlay')) {
      if (state.creating) return toast('Use Cancel to stop the download', 'bad');
      closeCreate();
    }
  });

  $$('#createModeTabs .acct-tab').forEach((b) => b.addEventListener('click', () => switchCreateMode(b.dataset.mode)));

  /* Instance icons are picked at random when the sheet opens, and the player
     can override the pick before the instance is created. */
  state.createIcon = randomIconIndex(null);
  paintIconPicker($('#createIconGrid'), state.createIcon);
  const shuffleIcon = (except) => {
    state.createIcon = randomIconIndex(except);
    paintIconPicker($('#createIconGrid'), state.createIcon);
  };
  const randBtn = $('#btnIconRandom');
  if (randBtn) randBtn.onclick = () => shuffleIcon(state.createIcon);
  const createIconGrid = $('#createIconGrid');
  if (createIconGrid) createIconGrid.addEventListener('click', (e) => {
    const btn = e.target.closest('.icon-choice');
    if (!btn) return;
    state.createIcon = Number(btn.dataset.icon);
    paintIconPicker(createIconGrid, state.createIcon);
  });

  /* Flashback is a 210 MB download, so the Tree Client sheet asks instead of
     installing it behind the player's back. */
  state.createFlashback = false;
  const flash = $('#optFlashback');
  if (flash) flash.addEventListener('change', () => {
    state.createFlashback = !!flash.checked;
    requestPlan();
  });

  state.createLoader = 'fabric';
  state.createLoaderVersion = '';
  state.otherLoader = 'fabric';
  $('#verBoxMain').addEventListener('click', () => selectMainVersion(true));
  $('#verBoxMain').addEventListener('keydown', (e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); selectMainVersion(true); } });
  $('#instName').addEventListener('input', () => { state.createNameTouched = true; });
  $$('#createLoaderRow .chip').forEach((c) => c.addEventListener('click', () => {
    state.otherLoader = c.dataset.loader;
    $$('#createLoaderRow .chip').forEach((x) => x.classList.toggle('is-active', x === c));
    renderVersionList(($('#createVerSearch').value || '').trim());
  }));
  $('#createVerSearch').addEventListener('input', () => renderVersionList($('#createVerSearch').value.trim()));

  $('#mpSourceRow').addEventListener('click', (e) => {
    const chip = e.target.closest('.chip');
    if (!chip) return;
    state.mpSource = chip.dataset.source;
    $$('#mpSourceRow .chip').forEach((x) => x.classList.toggle('is-active', x === chip));
    state.mp.offset = 0;
    searchModpacks();
  });
  $('#mpMcList').addEventListener('click', (e) => {
    const row = e.target.closest('.opt-item');
    if (!row) return;
    state.mpMcVersion = row.dataset.value === '' ? '' : row.dataset.value;
    paintMpMcList();
    searchModpacks();
    if (state.mp.pack) applyMpVersionFilter();
  });
  $('#mpVersionList').addEventListener('click', (e) => {
    const row = e.target.closest('.opt-item');
    if (!row) return;
    const list = state.mp.filteredVersions || state.mp.versions || [];
    const item = list.find((x) => x.id === row.dataset.value) || null;
    $$('#mpVersionList .opt-item').forEach((x) => x.classList.toggle('is-selected', x === row));
    paintMpVersion(item);
  });
  $('#btnMpMore').onclick = () => { state.mp.offset += 20; searchModpacks(true); };

  /* Stepped create flow: choose type -> pick version -> install. The mode
     tabs stay in the DOM (hidden) as the state machine; the big cards on
     step 1 drive them. Picking a version on step 2 only selects it — the
     Download button in the footer starts the install on step 3. */
  const stepModeBox = $('#createStepMode');
  if (stepModeBox) stepModeBox.addEventListener('click', (e) => {
    const card = e.target.closest('[data-create-step-mode]');
    if (!card) return;
    const mode = card.dataset.createStepMode;
    switchCreateMode(mode);
    const titles = { treeclient: 'Tree Client', scratch: 'Start from scratch', optimized: 'Optimized versions', modpack: 'Search modpack', import: 'Import modpack' };
    const subs = {
      treeclient: 'The full Tree Client set — only Minecraft 1.21.11 on Fabric.',
      scratch: 'Clean Minecraft + your loader. Add mods afterwards from Content.',
      optimized: 'Fabulously Optimized foundation plus compatible tuning mods.',
      modpack: 'Search thousands of packs, then pick a version to download.',
      import: 'Pick a .mrpack file from this PC and install it as an instance.',
    };
    const t = $('#createStepTitle');
    if (t) t.textContent = titles[mode] || 'Choose a version';
    const s2 = $('#createStepSub');
    if (s2) s2.textContent = subs[mode] || '';
    showCreateStep(2);
  });
  const backBtn = $('#btnCreateBack');
  if (backBtn) backBtn.onclick = () => { if (!state.creating) showCreateStep(1); };
  const instBack = $('#installBack');
  if (instBack) instBack.onclick = () => { if (!state.creating) showCreateStep(2); };

  $('#btnCreate').onclick = () => {
    showCreateStep(3);
    paintInstallSummary();
    if (state.createMode === 'modpack') return createModpackInstance();
    if (state.createMode === 'import') return createImportInstance();
    return createInstance();
  };
  $('#btnCancelCreate').onclick = async () => {
    $('#btnCancelCreate').disabled = true;
    $('#cpLabel').textContent = 'Cancelling…';
    try { await window.ws.inst.cancelCreate(); } catch (_) {}
  };

  $('#btnMpSearch').onclick = searchModpacks;
  $('#mpSearch').addEventListener('keydown', (e) => { if (e.key === 'Enter') searchModpacks(); });
  $('#btnMpChoose').onclick = async () => {
    const r = await window.ws.modpack.choose();
    if (!r.canceled && r.path) {
      state.mp.file = r.path;
      $('#mpFileLabel').value = r.path.split(/[\\/]/).pop();
    }
  };
}

/* The three installation modes share the same "fresh" pane; only what gets
   installed afterwards differs. */
const INSTALL_MODES = {
  scratch: {
    label: 'Start From Scratch',
    hint: 'Nothing is downloaded except the game, its loader and Java. Add mods yourself afterwards from Content.',
    free: true,
  },
  optimized: {
    label: 'Optimized',
    hint: 'Installs the Fabulously Optimized foundation, removes e4mc, then adds every compatible tuning mod for the version you picked.',
    free: true,
  },
  treeclient: {
    label: 'Tree Client',
    hint: 'The Tree Client mod set for 1.21.11 Fabric — its mods from Modrinth plus its own two jars from GitHub. Only 1.21.11 is offered.',
    free: false,
  },
};

function switchCreateMode(mode) {
  const install = INSTALL_MODES[mode] ? mode : null;
  state.createMode = install ? 'fresh' : mode;
  state.createInstall = install || 'scratch';
  $$('#createModeTabs .acct-tab').forEach((b) => b.classList.toggle('is-active', b.dataset.mode === mode));
  $('#cmode-fresh').hidden = !(install || mode === 'fresh');
  $('#cmode-modpack').hidden = mode !== 'modpack';
  $('#cmode-import').hidden = mode !== 'import';
  $('#btnCreate').textContent = install ? 'Download & create' : (mode === 'fresh' ? 'Download & create' : 'Install modpack');
  const hint = $('#createModeHint');
  if (hint && install) hint.textContent = INSTALL_MODES[install].hint;
  if (install) syncInstanceName();
  if (mode === 'treeclient') {
    if (!selectMainVersion(false)) {
      /* 1.21.11 is the only version this mode offers, and the Mojang list may
         still be loading — wait for it instead of showing an empty picker. */
      const optState = $('#optState');
      if (optState) { optState.textContent = 'Loading version list…'; optState.className = 'opt-state'; }
      loadManifest().then(() => { selectMainVersion(false); paintVerBox(); requestPlan(); }).catch(() => {});
    }
  }
  /* Only Tree Client mode pins a version — 1.21.11 is the release its own jars
     are built for. Scratch and Optimized pick straight from the full list. */
  const pinned = mode === 'treeclient';
  const box = $('#verBoxMain');
  if (box) box.hidden = !pinned;
  const pick = $('#createVerPick');
  if (pick) pick.hidden = pinned;
  if (install && !pinned) renderVersionList(($('#createVerSearch').value || '').trim());
  if (mode === 'modpack') {
    paintMpMcList();
    if (!state.mp.results || !state.mp.results.length) searchModpacks();
  } else if (install || mode === 'fresh') paintVerBox();
  if (install) $('#createOptimize').hidden = install === 'scratch';
  const flashRow = $('#optFlashbackRow');
  if (flashRow) flashRow.hidden = install !== 'treeclient';
  if (install !== 'treeclient' && state.createFlashback) {
    state.createFlashback = false;
    const cb = $('#optFlashback');
    if (cb) cb.checked = false;
  }
  if (install === 'optimized' || install === 'treeclient') requestPlan();
}

/* Ask the backend what would actually be installed for this version. */
let planToken = 0;
async function requestPlan() {
  const sel = state.selectedVersion;
  const panel = $('#createOptimize');
  if (!panel || panel.hidden) return;
  const stateEl = $('#optState');
  if (!sel) {
    if (stateEl) { stateEl.textContent = 'Pick a version'; stateEl.className = 'opt-state'; }
    return;
  }
  const mine = ++planToken;
  if (stateEl) { stateEl.textContent = 'Checking compatibility…'; stateEl.className = 'opt-state'; }
  let r = null;
  try {
    r = await window.ws.inst.plan({
      mcVersion: sel.id,
      loader: 'fabric',
      mode: state.createInstall,
      flashback: !!state.createFlashback,
    });
  } catch (err) {
    r = { ok: false, error: (err && err.message) || 'lookup failed' };
  }
  if (mine !== planToken) return;
  paintOptimize(r && r.ok ? r : null, (r && r.error) || 'lookup failed');
}

function paintOptimize(plan, errorText) {
  const rows = $('#optRows');
  const note = $('#optNote');
  // The compatibility status span was removed in 4.0; paint into a detached
  // node so every stateEl assignment below stays a harmless no-op.
  const stateEl = $('#optState') || document.createElement('span');
  if (!rows) return;
  const mode = state.createInstall;
  if (!plan) {
    stateEl.textContent = 'Unavailable';
    stateEl.className = 'opt-state bad';
    rows.innerHTML = '';
    if (note) note.textContent = 'Could not reach Modrinth (' + (errorText || 'offline') + '). The game itself will still install.';
    return;
  }
  const skipped = (plan.skipped || []).length;
  const tree = (plan.mode === 'treeclient') || mode === 'treeclient';
  if (tree) {
    stateEl.textContent = 'Ready · ' + plan.installable.length + ' mods';
    stateEl.className = 'opt-state ok';
  } else if (!plan.optimizedAvailable) {
    stateEl.textContent = 'No foundation for ' + plan.mcVersion;
    stateEl.className = 'opt-state warn';
  } else {
    stateEl.textContent = 'Ready · ' + (plan.installable.length + plan.covered.length) + ' mods';
    stateEl.className = 'opt-state ok';
  }
  const line = (label, value) => '<div class="opt-row"><b>' + esc(label) + '</b><span>' + value + '</span></div>';
  const out = [];
  if (tree) {
    /* No Fabulously Optimized for this mode — the profile below is the set. */
    out.push(line('Profile', 'Tree Client ' + esc(plan.mcVersion) + ' · ' + plan.installable.length + ' mods from Modrinth'));
    out.push(line('Client jar', 'Tree.Client.jar — bundled with the launcher'));
    const opt = (plan.optional || [])[0];
    if (opt) out.push(line(opt.title, (plan.flashback ? 'included' : 'not included') + ' · ' + opt.size));
  } else {
    out.push(line('Foundation', plan.optimizedAvailable
      ? esc(plan.foundation.title + ' ' + plan.foundation.number)
      : 'not published for this version — installing verified mods only'));
    out.push(line('Extra mods', plan.installable.length + ' to install' + (plan.covered.length ? ' · ' + plan.covered.length + ' already in foundation' : '')));
  }
  out.push(line('e4mc', 'removed after install'));
  if (skipped) out.push(line('Skipped', skipped + ' with no compatible release'));
  out.push(line('Fabric loader', esc(plan.loaderVersion || 'latest stable')));
  out.push(line('Java', 'preferred ' + plan.java.preferred + ' · will use ' + plan.java.chosen));
  rows.innerHTML = out.join('');
  if (note) {
    const bits = [];
    if (!tree && !plan.optimizedAvailable) bits.push('Fabulously Optimized has no release for <b>' + esc(plan.mcVersion) + '</b>, so the safe fallback runs: only individually verified mods are installed.');
    if (tree && plan.optional && plan.optional[0]) {
      bits.push(plan.flashback
        ? 'Flashback is included — about 210 MB of the download.'
        : 'Flashback is not included. Turn it on above if you want replay recording.');
    }
    if (skipped) bits.push(esc(plan.skipped.slice(0, 3).map((s) => s.title).join(', ')) + (skipped > 3 ? ' and ' + (skipped - 3) + ' more' : '') + ' have no build for this version and will be skipped.');
    if (plan.java.chosen !== plan.java.preferred) bits.push(esc(plan.java.notes[0] || ('Java ' + plan.java.chosen + ' will be used instead of ' + plan.java.preferred + '.')));
    note.innerHTML = bits.length ? bits.join(' ') : 'Every requested mod publishes a compatible stable build for this version.';
  }
}

async function openCreate() {
  switchCreateMode('scratch');
  state.mp = { pack: null, version: null, file: null, results: [], versions: [], filteredVersions: [], offset: 0, more: false };
  state.mpSource = state.mpSource || 'modrinth';
  state.mpMcVersion = '';
  $('#mpResults').innerHTML = '<div class="mp-empty">Loading modpacks…</div>';
  $('#mpMore').hidden = true;
  $('#mpVersionRow').hidden = true;
  $('#mpSearch').value = '';
  $('#mpName').value = '';
  $('#mpImportName').value = '';
  $('#mpFileLabel').value = '';
  showCreateStep(1);
  $('#createOverlay').classList.add('open');
  $('#instName').focus();
  state.createNameTouched = false;
  state.createIcon = randomIconIndex(null);
  paintIconPicker($('#createIconGrid'), state.createIcon);
  if (!state.manifest) await loadManifest();
  selectMainVersion(false);
  setCreateDefaultName();
}

/* default pick: Tree Client 1.21.11 + Fabric (custom client jar included) */
function selectMainVersion(announce) {
  const list = (state.manifest && state.manifest.versions) || [];
  const entry = list.find((v) => v.id === '1.21.11') || null;
  if (!entry) {
    if (announce) toast('Version list not loaded (offline?)', 'bad');
    return false;
  }
  state.selectedVersion = { id: entry.id, url: entry.url };
  state.createLoader = 'fabric';
  state.createLoaderVersion = '';
  paintVerBox();
  syncInstanceName();
  if (announce) toast('Selected Minecraft 1.21.11 · Fabric');
  return true;
}

function paintVerBox() {
  const sel = state.selectedVersion;
  const name = $('#verBoxName');
  const loader = $('#verBoxLoader');
  const client = $('#verBoxClient');
  const sub = $('#verBoxSub');
  const box = $('#verBoxMain');
  if (!sel) {
    /* Nothing picked: clear the whole box, including the footer line, which
       otherwise keeps naming the version that was just dropped. */
    if (name) name.textContent = 'Pick a version';
    if (loader) loader.textContent = '';
    if (client) client.hidden = true;
    if (box) box.classList.remove('is-selected');
    const none = $('#createVerdict');
    if (none) none.innerHTML = 'Pick a Minecraft version — game files, libraries and assets install into the instance.';
    return;
  }
  const isClient = sel.id === '1.21.11' && (state.createLoader || 'fabric') === 'fabric';
  if (name) name.textContent = 'Minecraft ' + sel.id;
  if (loader) loader.textContent = loaderLabel(state.createLoader || 'vanilla').toUpperCase();
  if (client) client.hidden = !isClient;
  if (sub) sub.textContent = isClient
    ? 'Tree Client profile + its own jars from GitHub'
    : 'Plain game + ' + loaderLabel(state.createLoader || 'vanilla') + ' loader, no custom client jar';
  if (box) box.classList.toggle('is-selected', !!isClient);
  const mode = state.createInstall || 'scratch';
  const verdict = $('#createVerdict');
  if (verdict) {
    verdict.innerHTML = sel
      ? 'Installing <b>' + esc(sel.id) + '</b>' + (mode === 'scratch'
        ? ' — game files, libraries and assets.'
        : mode === 'treeclient'
          ? ' — game, loader, the Tree Client mod set from Modrinth plus its own two jars, then verification.'
          : ' — game, loader, optimization mods, then verification.')
      : 'Game files, libraries and assets will be installed into the instance.';
  }
  if (mode !== 'scratch') { try { requestPlan(); } catch (_) {} }
}

/* The version picker lives inside the create sheet: loader chips narrow the
   Mojang release list and one click selects it. New releases land on their
   own, so the list is refreshed quietly whenever support data arrives. */
function renderVersionList(filter) {
  const box = $('#createVerList');
  if (!box) return;
  const q = String(filter || '').toLowerCase();
  const loader = state.otherLoader || 'fabric';
  const list = ((state.manifest && state.manifest.versions) || []).filter((v) => v.type === 'release');
  /* fail closed: a loader whose build list is unknown must not fall open to
     the whole Mojang list, because that is how versions with no build at all
     get offered and then fail to install */
  const needKeys = supportKeys(loader);
  const supNow = state.loaderSupport || {};
  const missingKeys = needKeys.filter((k) => !(supNow[k] && supNow[k].length));
  if (missingKeys.length) {
    offerSupportRetry(box, loader);
    return;
  }
  const allow = loaderSupportSet(loader);
  /* A version chosen under another loader may have no build for this one — it
     is dropped rather than carried into an install that would fail. */
  if (state.selectedVersion && allow && !allow.has(state.selectedVersion.id)) {
    state.selectedVersion = null;
    paintVerBox();
    syncInstanceName();
  }
  const sup = state.loaderSupport || {};
  const hits = list.filter((v) => {
    if (q && v.id.toLowerCase().indexOf(q) < 0) return false;
    if (allow && !allow.has(v.id)) return false;
    return true;
  });
  const count = $('#createVerCount');
  if (count) count.textContent = hits.length + ' with ' + loaderLabel(loader);
  if (!hits.length) {
    box.innerHTML = '<div class="mp-empty">' + (allow
      ? 'No ' + esc(loader) + ' builds match. Try another search — or Vanilla for every version.'
      : 'No versions found. The list needs internet once, then it is cached.') + '</div>';
    return;
  }
  const sel = state.selectedVersion;
  box.innerHTML = '';
  for (const v of hits) {
    const el = document.createElement('div');
    const picked = !!sel && sel.id === v.id && (state.createLoader || 'fabric') === loader;
    el.className = 'mp-card pickable' + (picked ? ' is-picked' : '');
    el.innerHTML = '<div class="mp-meta"><div class="mp-title">' + esc(v.id) + '</div>' +
      '<div class="mp-sub">' + esc(loaderLabel(loader)) + ' · plain install' + '</div></div>';
    el.addEventListener('click', () => {
      state.selectedVersion = { id: v.id, url: v.url };
      state.createLoader = loader;
      state.createLoaderVersion = '';
      paintVerBox();
      syncInstanceName();
      renderVersionList(($('#createVerSearch').value || '').trim());
      if (state.createInstall === 'optimized' || state.createInstall === 'treeclient') requestPlan();
    });
    box.appendChild(el);
  }
}

/* A loader whose build list could not be fetched shows this instead of the
   full version list — the point of the chips is that everything they list can
   actually be downloaded. One automatic retry, then an explicit button. */
function offerSupportRetry(box, loader) {
  state.loaderSupportTries = state.loaderSupportTries || {};
  const last = state.loaderSupportTries[loader] || 0;
  const cooling = Date.now() - last < 30000;
  const label = esc(loaderLabel(loader));
  box.innerHTML = '<div class="mp-empty">' + (cooling
    ? 'Could not fetch ' + label + ' builds — offline, or the list service is down. Versions are hidden rather than offered and then failing.'
    : 'Checking ' + label + ' builds…') +
    ' <button type="button" class="btn btn-tonal btn-sm" id="verSupportRetry">Try again</button></div>';
  const go = () => {
    state.loaderSupportTries[loader] = Date.now();
    loadLoaderSupport(true).then(() => {
      if ((state.otherLoader || 'fabric') !== loader) return;
      renderVersionList(($('#createVerSearch').value || '').trim());
    });
  };
  const retry = $('#verSupportRetry');
  if (retry) retry.onclick = () => { state.loaderSupportTries[loader] = 0; go(); };
  if (!cooling) go();
}

/* loader -> MC support filter. Vanilla shows everything; every other
   loader shows only versions it actually publishes a build for. */
function loaderSupportSet(loader) {
  const l = String(loader || 'fabric').toLowerCase();
  const sup = state.loaderSupport || {};
  if (l === 'vanilla') return null;
  const arr = sup[l];
  if (!arr || !arr.length) return null;
  return new Set(arr);
}

/* display names for the virtual loaders */
function loaderLabel(loader) {
  const l = String(loader || '').toLowerCase();
  return String(loader || '');
}

async function loadLoaderSupport(force) {
  if (state.loaderSupportLoading) {
    try { await state.loaderSupportLoading; } catch (_) {}
    return state.loaderSupport || null;
  }
  let done = null;
  state.loaderSupportLoading = new Promise((r) => { done = r; });
  try {
    const s = await window.ws.loaders.support(force ? { fresh: true } : undefined);
    if (s && typeof s === 'object') state.loaderSupport = s;
  } catch (_) {}
  state.loaderSupportAttempted = true;
  try { if (done) done(); } catch (_) {}
  state.loaderSupportLoading = null;
  return state.loaderSupport || null;
}

/* Which support lists a loader needs before its versions can be trusted. */
function supportKeys(loader) {
  const l = String(loader || 'fabric').toLowerCase();
  if (l === 'vanilla') return [];
  return [l];
}

/* The Minecraft-version filter for the modpack tab, shown as chips so the
   whole choice is visible instead of folded into a menu. */
function paintMpMcList() {
  const box = $('#mpMcList');
  if (!box) return;
  const releases = ((state.manifest && state.manifest.versions) || []).filter((v) => v.type === 'release');
  const items = [{ value: '', label: 'Any version' }].concat(releases.map((v) => ({ value: v.id, label: v.id, chip: true })));
  box.innerHTML = items.map((o) => optRow({
    value: o.value, label: o.label, chip: true, selected: (state.mpMcVersion || '') === o.value,
  })).join('');
  // a new release appears in the chips without waiting for the next cold boot
  refreshManifest(false).then(() => {
    if ($('#createOverlay').classList.contains('open') && state.createMode === 'modpack') paintMpMcList();
  }).catch(() => {});
}
function showCreateStep(n) {
  state.createStep = n;
  const mode = $('#createStepMode');
  const pick = $('#createStepPick');
  const inst = $('#createStepInstall');
  if (mode) mode.hidden = n !== 1;
  if (pick) pick.hidden = n !== 2;
  if (inst) inst.hidden = n !== 3;
  const foot = $('#createOverlay .sheet-foot');
  if (foot) foot.hidden = n === 1;
  const verdict = $('#createVerdict');
  if (verdict) verdict.hidden = n === 3;
  const btnCreate = $('#btnCreate');
  if (btnCreate) btnCreate.hidden = n === 3;
  const back = $('#installBack');
  if (back && n === 3) back.hidden = !!state.creating;
  const body = $('#createOverlay .sheet-body');
  if (body) body.scrollTop = 0;
}

function paintInstallSummary() {
  const box = $('#installSummary');
  if (!box) return;
  const mode = state.createMode === 'fresh' ? (state.createInstall || 'scratch') : (state.createMode || 'scratch');
  const titles = { treeclient: 'Tree Client', scratch: 'Start from scratch', optimized: 'Optimized versions', modpack: 'Search modpack', import: 'Import modpack' };
  const bits = [titles[mode] || mode];
  let name = '';
  if (mode === 'modpack') {
    if (state.mp && state.mp.pack) bits.push(state.mp.pack.title);
    if (state.mp && state.mp.version) bits.push(state.mp.version.version_number || state.mp.version.name || '');
    name = ($('#mpName') || {}).value || '';
  } else if (mode === 'import') {
    bits.push((($('#mpFileLabel') || {}).value || 'modpack file'));
    name = ($('#mpImportName') || {}).value || '';
  } else {
    if (state.selectedVersion) bits.push('Minecraft ' + state.selectedVersion.id);
    bits.push(loaderLabel(state.createLoader || state.otherLoader || 'fabric'));
    name = ($('#instName') || {}).value || '';
  }
  box.innerHTML = '<span class="install-chip is-mode">' + esc(bits.filter(Boolean).join(' · ')) + '</span>' +
    (name ? '<span class="install-chip">' + esc(name) + '</span>' : '');
}

function closeCreate() {
  $('#createOverlay').classList.remove('open');
  showCreateStep(1);
  const ib = $('#installBack');
  if (ib) ib.hidden = true;
  $('#createProgress').hidden = true;
  $('#cpLog').innerHTML = '';
  $('#cpBar').style.width = '0%';
  $('#btnCreate').disabled = false;
  $('#btnCancelCreate').hidden = true;
  $('#btnCancelCreate').disabled = false;
  state.creating = false;
}
/* The instance name follows the version the player picks — "Tree Client
   1.21.11", "Optimized 1.20.1", "World 1.19.4" — until they type their own,
   at which point we stop overwriting it. */
function autoInstanceName() {
  const mode = state.createInstall || 'scratch';
  const v = (state.selectedVersion && state.selectedVersion.id) || '';
  const prefix = mode === 'treeclient' ? 'Tree Client' : mode === 'optimized' ? 'Optimized' : 'World';
  return (v ? prefix + ' ' + v : prefix + ' Instance').slice(0, 32);
}

function looksAutoGenerated(name) {
  return /^(Tree Client|Optimized|World)( \d[\w.+-]*)?( Instance)?$/i.test(String(name || '').trim());
}

function syncInstanceName() {
  const n = $('#instName');
  if (!n) return;
  const cur = n.value.trim();
  if (state.createNameTouched && !looksAutoGenerated(cur)) return;
  n.value = autoInstanceName();
}

function setCreateDefaultName() {
  syncInstanceName();
}

async function createInstance() {
  const name = $('#instName').value.trim();
  const sel = state.selectedVersion;
  if (!name) return toast('Give your instance a name', 'bad');
  if (instanceNameTaken(name, '')) return toast('An instance named "' + name.slice(0, 40) + '" already exists', 'bad');
  if (!sel) return toast('Pick a Minecraft version', 'bad');
  state.creating = true;
  $('#btnCreate').disabled = true;
  $('#btnCancelCreate').hidden = false;
  $('#btnCancelCreate').disabled = false;
  const prog = $('#createProgress');
  prog.hidden = false;
  $('#cpLabel').textContent = 'Contacting Mojang…';
  $('#cpCounter').textContent = '';
  $('#cpLog').innerHTML = '';
  const pendingKey = beginPendingInstall(name, sel.id, state.createLoader, 'Contacting Mojang…');
  state.pendingKey = pendingKey;
  try {
    const r = await window.ws.inst.create({ name, version: sel.id, loader: state.createLoader, loaderVersion: state.createLoaderVersion || '', entry: { url: sel.url }, mode: state.createInstall || 'scratch', flashback: !!state.createFlashback, icon: state.createIcon });
    if (r && r.cancelled) {
      closeCreate();
      toast('Download cancelled', 'bad');
      return;
    }
    if (r && !r.ok) throw new Error(r.error || 'Failed to install');
    closeCreate();
    const mf = r && r.manifest;
    if (mf && mf.modsInstalled) {
      toast('Instance "' + name + '" created — ' + mf.modsInstalled + ' mods' + (mf.foundation ? ' on ' + mf.foundation.number : '') + (mf.status === 'verified' ? ', verified' : ', check the manifest'));
    } else {
      toast('Instance "' + name + '" created — Java ready');
    }
    await loadInstances();
  } catch (err) {
    state.creating = false;
    $('#btnCancelCreate').hidden = true;
    $('#btnCreate').disabled = false;
    const ibFail = $('#installBack');
    if (ibFail) ibFail.hidden = false;
    appendCPLog('error: ' + err.message + (err.error || ''), 'warn');
    $('#cpLabel').textContent = 'Install failed — see log below.';
    toast((err.error || err.message || 'Failed to install').slice(0, 90), 'bad', 5200);
  } finally {
    state.pendingKey = '';
    endPendingInstall(pendingKey);
  }
}
function appendCPLog(line, kind) {
  const div = document.createElement('div');
  div.textContent = line;
  if (kind) div.className = kind;
  $('#cpLog').appendChild(div);
  $('#cpLog').scrollTop = 99999;
}

/* progress events can fire hundreds of times per second (assets) —
   coalesce them to one DOM write per animation frame */
let cpPending = null;
let cpScheduled = false;
function onInstanceProgress(p) {
  if (!state.creating && p.phase !== 'log') return;
  if (p.phase === 'log') {
    appendCPLog(p.file, p.kind === 'warn' ? 'warn' : p.kind === 'sys' ? 'sys' : '');
    return;
  }
  cpPending = p;
  if (cpScheduled) return;
  cpScheduled = true;
  requestAnimationFrame(() => {
    cpScheduled = false;
    const q = cpPending;
    cpPending = null;
    if (q) paintCreateProgress(q);
  });
}

function paintCreateProgress(p) {
  // dependency downloads reuse the generic content phase
  const key = p.phase === 'content' ? 'mods' : p.phase;
  const phase = PHASES[key];
  $('#cpLabel').textContent = phase || 'Working…';
  /* The card in the grid shows the same phase as the sheet, so the install
     is visible without the create sheet being open. */
  updatePendingInstall(state.pendingKey, phase || 'Installing…');
  if (p.phase === 'assets' || p.phase === 'libraries' || p.phase === 'java' || p.phase === 'loader' || p.phase === 'pack') {
    $('#cpCounter').textContent = p.total ? (p.current || 0) + ' / ' + p.total : (p.note || p.file || '');
    $('#cpBar').style.width = p.total ? Math.round(((p.current || 0) / p.total) * 100) + '%' : (p.phase === 'loader' ? '30%' : '65%');
  } else {
    $('#cpBar').style.width = p.phase === 'version' ? '25%' : p.phase === 'done' ? '100%' : '50%';
    if (p.file) $('#cpCounter').textContent = p.file;
  }
  if (p.phase === 'log') appendCPLog(p.file, p.kind === 'warn' ? 'warn' : p.kind === 'sys' ? 'sys' : '');
}

/* ================= modpacks =================
   Modrinth packs render through one card shape, one version list and one
   install button. */
const MP_PAGE = 20;

function paintMpCards() {
  const box = $('#mpResults');
  const hits = state.mp.results || [];
  if (!hits.length) {
    box.innerHTML = '<div class="mp-empty">No modpacks found. Try another search or clear the version filter.</div>';
    return;
  }
  const picked = state.mp.pack && String(state.mp.pack.id);
  box.innerHTML = '';
  for (const h of hits) {
    const el = document.createElement('div');
    el.className = 'mp-card' + (picked === String(h.id) ? ' is-picked' : '');
    el.innerHTML =
      (h.icon ? '<img class="mp-icon" loading="lazy" decoding="async" src="' + esc(h.icon) + '" onerror="this.style.visibility=\'hidden\'" />' : '<div class="mp-icon"></div>') +
      '<div class="mp-meta"><div class="mp-title">' + esc(h.title) + '</div>' +
      '<div class="mp-sub">by ' + esc(h.author || 'unknown') + ' · ' + fmtNum(h.downloads || 0) + ' downloads' +
      ((h.gameVersions && h.gameVersions.length) ? ' · ' + esc(h.gameVersions.slice(0, 3).join(', ')) : '') + '</div></div>' +
      '<button class="btn btn-tonal btn-sm">Use</button>';
    el.querySelector('button').addEventListener('click', () => pickModpack(h, el));
    box.appendChild(el);
  }
}

async function searchModpacks(more) {
  const box = $('#mpResults');
  const source = state.mpSource || 'modrinth';
  const q = $('#mpSearch').value.trim();
  if (more) state.mp.offset += MP_PAGE;
  else { state.mp.offset = 0; box.innerHTML = '<div class="mp-empty">Searching Modrinth…</div>'; }
  let r = null;
  try {
    r = await window.ws.modpack.search({
      source: source, query: q, gameVersion: state.mpMcVersion || '', offset: state.mp.offset, limit: MP_PAGE,
    });
  } catch (err) {
    r = { ok: false, error: (err && err.message) || String(err) };
  }
  if (state.mpSource !== source) return;
  if (!r || r.ok === false) {
    state.mp.results = more ? state.mp.results : [];
    box.innerHTML = '<div class="mp-empty">Search failed: ' + esc((r && r.error) || 'no response') + '</div>';
    $('#mpMore').hidden = true;
    return;
  }
  const items = r.items || [];
  state.mp.results = more ? (state.mp.results || []).concat(items) : items;
  state.mp.more = items.length === MP_PAGE;
  $('#mpMore').hidden = !state.mp.more;
  const line = $('#mpCountLine');
  if (line) line.textContent = state.mp.results.length + ' on Modrinth';
  paintMpCards();
}

async function pickModpack(h, el) {
  $$('#mpResults .mp-card').forEach((x) => x.classList.remove('is-picked'));
  if (el) el.classList.add('is-picked');
  state.mp.pack = h;
  state.mp.version = null;
  state.mp.versions = [];
  state.mp.filteredVersions = [];
  $('#mpVersionRow').hidden = false;
  $('#mpVersionHint').textContent = 'Loading versions…';
  $('#mpVersionList').innerHTML = '<div class="mp-empty">Loading pack versions…</div>';
  try {
    const versions = await window.ws.modpack.versions({ source: h.source || 'modrinth', ref: h.slug || String(h.id) });
    if (!versions || versions.ok === false) throw new Error((versions && versions.error) || 'no versions');
    if (!versions.items.length) throw new Error('no versions');
    state.mp.versions = versions.items;
    applyMpVersionFilter();
    if (!$('#mpName').value.trim()) {
      const gv = (state.mp.version && state.mp.version.game_versions) || [];
      $('#mpName').value = (h.title + ' ' + (gv[0] || '')).trim().slice(0, 48);
    }
  } catch (err) {
    $('#mpVersionList').innerHTML = '';
    $('#mpVersionHint').textContent = 'Could not load pack versions: ' + ((err && err.message) || err);
    const verdict = $('#createVerdict');
    if (verdict) verdict.textContent = 'Pick a modpack and a pack version to install it as a ready-to-play instance.';
  }
}

function fmtMpDate(iso) {
  try {
    if (!iso) return '';
    const d = new Date(iso);
    if (isNaN(d.getTime())) return '';
    return d.toLocaleDateString();
  } catch (_) {
    return '';
  }
}

/* paint the chosen pack version everywhere: hint line + footer verdict,
   so the Install button always states exactly what will be downloaded */
function paintMpVersion(item) {
  state.mp.version = item || null;
  const hint = $('#mpVersionHint');
  const verdict = $('#createVerdict');
  if (!item) {
    if (hint && !hint.textContent) hint.textContent = '';
    return;
  }
  const gv = item.game_versions || [];
  const loaders = item.loaders || [];
  const dt = fmtMpDate(item.date_published);
  if (hint) {
    hint.innerHTML = 'Minecraft <b>' + esc(gv.join(', ') || '—') + '</b> · ' + esc(loaders.join(', ') || '—') +
      (dt ? ' · ' + esc(dt) : '') +
      (state.mpMcVersion ? ' · filtered to <b>' + esc(state.mpMcVersion) + '</b>' : '');
  }
  if (verdict && state.createMode === 'modpack') {
    const pack = (state.mp.pack && state.mp.pack.title) || 'Modpack';
    verdict.innerHTML = 'Installing <b>' + esc(pack) + '</b> <b>' + esc(item.version_number || item.name || item.id) +
      '</b> for Minecraft <b>' + esc(gv[0] || '') + '</b> — pack files, loader and mods.';
  }
}

/* narrow the pack's versions to the selected Minecraft version.
   Newest first, newest flagged LATEST, loader shown per row so the
   download choice is explicit before hitting Install. */
function applyMpVersionFilter() {
  const all = state.mp.versions || [];
  const want = state.mpMcVersion || '';
  const list = want ? all.filter((v) => (v.game_versions || []).includes(want)) : all;
  state.mp.filteredVersions = list;
  const box = $('#mpVersionList');
  if (!box) return;
  if (!list.length) {
    box.innerHTML = '';
    state.mp.version = null;
    $('#mpVersionHint').textContent = 'This pack has no build for Minecraft ' + want + ' — clear the version filter.';
    return;
  }
  box.innerHTML = list.slice(0, 100).map((v, i) => optRow({
    value: v.id,
    label: v.version_number || v.name || v.id,
    sub: ((v.game_versions || []).slice(0, 2).join(', ') +
      (v.loaders && v.loaders.length ? ' · ' + v.loaders.slice(0, 2).join('/') : '')) || '',
    tag: i === 0 ? 'LATEST' : '',
    selected: i === 0,
  })).join('');
  paintMpVersion(list[0]);
}

function beginCreateProgress(label) {
  state.creating = true;
  const ib = $('#installBack');
  if (ib) ib.hidden = true;
  $('#btnCreate').disabled = true;
  $('#btnCancelCreate').hidden = false;
  $('#btnCancelCreate').disabled = false;
  $('#createProgress').hidden = false;
  $('#cpLabel').textContent = label;
  $('#cpCounter').textContent = '';
  $('#cpLog').innerHTML = '';
}

/* instance names are unique (case-insensitive): instant check before any
   download starts; the main process enforces the same rule */
function instanceNameTaken(name, ignoreId) {
  const want = String(name || '').trim().toLowerCase();
  if (!want) return false;
  try {
    return (state.instances || []).some((i) =>
      String(i.name || '').trim().toLowerCase() === want && (!ignoreId || i.id !== ignoreId));
  } catch (_) {
    return false;
  }
}

async function createModpackInstance() {
  const v = state.mp.version;
  if (!v) return toast('Pick a modpack and a pack version first', 'bad');
  const file = (v.files || []).find((f) => /\.mrpack$/i.test(f.filename)) || (v.files || [])[0];
  if (!file || !file.url) return toast('This pack version has no downloadable file', 'bad');
  const name = $('#mpName').value.trim() || ((state.mp.pack && state.mp.pack.title) || 'Modpack');
  if (instanceNameTaken(name, '')) return toast('An instance named "' + name.slice(0, 40) + '" already exists', 'bad');
  beginCreateProgress('Downloading modpack…');
  const pendingKey = beginPendingInstall(name, (state.mp.version && state.mp.version.version_number) || '', 'modpack', 'Downloading modpack…');
  state.pendingKey = pendingKey;
  try {
    const r = await window.ws.inst.createModpack({
      name, source: { url: file.url },
      icon: state.createIcon,
      pack: { source: 'modrinth' },
    });
    if (r && r.cancelled) { closeCreate(); toast('Download cancelled', 'bad'); return; }
    if (r && !r.ok) throw new Error(r.error || 'Failed to install modpack');
    closeCreate();
    toast('Modpack instance "' + name + '" created');
    await loadInstances();
  } catch (err) {
    state.creating = false;
    $('#btnCancelCreate').hidden = true;
    $('#btnCreate').disabled = false;
    const ibFail = $('#installBack');
    if (ibFail) ibFail.hidden = false;
    appendCPLog('error: ' + err.message, 'warn');
    $('#cpLabel').textContent = 'Install failed — see log below.';
    toast((err.message || 'Failed').slice(0, 90), 'bad', 5200);
  } finally {
    state.pendingKey = '';
    endPendingInstall(pendingKey);
  }
}

async function createImportInstance() {
  if (!state.mp.file) return toast('Choose a .mrpack file first', 'bad');
  const name = $('#mpImportName').value.trim();
  if (name && instanceNameTaken(name, '')) return toast('An instance named "' + name.slice(0, 40) + '" already exists', 'bad');
  beginCreateProgress('Reading modpack file…');
  const pendingKey = beginPendingInstall(name || 'Imported modpack', '', 'modpack', 'Reading modpack file…');
  state.pendingKey = pendingKey;
  try {
    const r = await window.ws.inst.createModpack({ name, source: { file: state.mp.file }, icon: state.createIcon });
    if (r && r.cancelled) { closeCreate(); toast('Import cancelled', 'bad'); return; }
    if (r && !r.ok) throw new Error(r.error || 'Failed to import modpack');
    closeCreate();
    toast('Modpack imported as "' + ((r.instance && r.instance.name) || name || 'instance') + '"');
    await loadInstances();
  } catch (err) {
    state.creating = false;
    $('#btnCancelCreate').hidden = true;
    $('#btnCreate').disabled = false;
    const ibFail = $('#installBack');
    if (ibFail) ibFail.hidden = false;
    appendCPLog('error: ' + err.message, 'warn');
    $('#cpLabel').textContent = 'Install failed — see log below.';
    toast((err.message || 'Failed').slice(0, 90), 'bad', 5200);
  } finally {
    state.pendingKey = '';
    endPendingInstall(pendingKey);
  }
}

/* ================= crash analyzer (pure logic, no DOM) ================= */
function analyzeCrashReport(text, facts) {
  const t = String(text || '');
  const f = facts || {};
  const causes = [];
  const fixes = [];
  const has = (re) => re.test(t);
  const memMB = Number(f.memMB) || 0;
  const totalMemMB = Number(f.totalMemMB) || 0;

  const nativeCrash = /EXCEPTION_ACCESS_VIOLATION|0xC0000005|SIGSEGV|SIGBUS|fatal error.*runtime environment/is.test(t);
  const allocator = /jemalloc|lwjgl.*alloc|Direct buffer memory|native code/is.test(t);
  if (nativeCrash) {
    causes.push({
      level: 'high',
      title: 'Native crash outside Java (exit ' + (f.code != null ? f.code : '?') + ')',
      detail: (allocator
        ? 'The crash happened inside native memory code, not in a mod. This pattern is typical for RAM pressure or graphics-driver faults, not broken mods.'
        : 'The game died in native code rather than throwing a Java error, which points at memory pressure or the graphics driver.'),
    });
    fixes.push('memory');
  }
  if (/OutOfMemoryError|heap space|Metaspace|GC overhead limit/i.test(t)) {
    causes.push({
      level: 'high',
      title: 'Java ran out of memory',
      detail: 'Increase allocation — but never beyond ~75% of installed RAM.',
    });
    fixes.push('memory');
  }
  if (totalMemMB && memMB && memMB >= totalMemMB - 1536) {
    causes.push({
      level: 'high',
      title: 'Almost all system RAM is given to Minecraft (' + memMB + ' of ' + totalMemMB + ' MB)',
      detail: 'Windows itself needs room. When Java plus native buffers exceed physical RAM, the allocator crashes exactly like this — often right when joining a world.',
    });
    if (!fixes.includes('memory')) fixes.push('memory');
  }
  const gpuM = t.match(/Found graphics adapter:\s*([^\n]+)|OpenGL Renderer:\s*([^\n]+)/i);
  const gpu = ((gpuM && (gpuM[1] || gpuM[2])) || '').trim();
  const hasSodium = /sodium/i.test(t);
  if (/Intel\(R\) HD Graphics/i.test(gpu || '')) {
    causes.push({
      level: 'medium',
      title: 'Very old Intel graphics (' + gpu.slice(0, 60) + ')',
      detail: (hasSodium ? 'Sodium already shows shader/pipeline errors in this log. ' : '') +
        'Update the Intel graphics driver if any update still exists for this chip, lower render distance, or test without Sodium.',
    });
  }
  if (/Couldn't compile pipeline|Couldn't find source for .*shader/i.test(t)) {
    causes.push({
      level: 'medium',
      title: 'Broken graphics pipelines (shaders failed to compile)',
      detail: 'Usually a driver/mod-render conflict. Try Safe Mode to confirm the game itself is fine.',
    });
  }
  const depM = t.match(/(?:requires?|missing|needs?)\s+([A-Za-z0-9_.\- ]{2,40}?)(?:\s+version|\s*,|\s*\.|\s*$)/im) ||
    t.match(/NoClassDefFoundError:\s*([A-Za-z0-9_.$/]+)/) ||
    t.match(/ClassNotFoundException:\s*([A-Za-z0-9_.$/]+)/);
  if (/Unmet dependency|requires [a-z]|NoClassDefFoundError|ClassNotFoundException/i.test(t)) {
    causes.push({
      level: 'medium',
      title: 'A mod is missing something it needs' + (depM ? ' (' + String(depM[1]).slice(0, 60).trim() + ')' : ''),
      detail: 'Install the missing library/dependency from the Content tab (dependencies auto-install), or remove the complaining mod.',
    });
  }
  if (/MixinApplyError|mixin.*failed|already decorated|Mixin .*(could not|failed to) apply/i.test(t)) {
    causes.push({
      level: 'medium',
      title: 'Mod conflict (Mixin apply failure)',
      detail: 'Two mods edit the same game code. Remove recently added mods one by one, or test in Safe Mode.',
    });
  }
  fixes.push('safe');
  if (!causes.length) {
    causes.push({
      level: 'info',
      title: 'No known pattern matched this crash',
      detail: 'The full report is below for manual inspection. Safe Mode tells you whether mods are involved.',
    });
  }
  return { causes, fixes: [...new Set(fixes)], gpu };
}

/* ================= play / logs ================= */
function scanJavaOnce() {
  if (!state.javaScanCache) {
    state.javaScanCache = window.ws.mc.detectJava('').catch(() => null);
  }
  return state.javaScanCache;
}

/* ================= pre-play mod updates =================
   Play asks the backend what has a newer build; only then does the player see
   the choice. Updating runs through the safe-batch engine, which holds back
   any build that would give this instance a problem it does not already have. */
state.updateGate = null; // { resolve, stage }
state.updateChecks = new Map(); // instanceId -> { at, items }

function upLog(line, kind) {
  const box = $('#upLog');
  if (!box) return;
  const div = document.createElement('div');
  div.textContent = line;
  if (kind) div.className = kind;
  box.appendChild(div);
  box.scrollTop = box.scrollHeight;
}

function upPhase(text) {
  const el = $('#upPhase');
  if (el) el.textContent = text;
}

function upBar(current, total) {
  const track = $('#upTrack');
  const bar = $('#upBar');
  if (!track || !bar) return;
  track.hidden = false;
  const pct = total ? Math.max(2, Math.round((current / total) * 100)) : 2;
  bar.style.width = pct + '%';
}

function onUpdateProgress(p) {
  const overlay = $('#updateOverlay');
  const overlayOpen = !!(overlay && overlay.classList.contains('open'));
  if (!overlayOpen) {
    /* The play button starts updates without a sheet: turn the hero status
       into a live counter so a long catalog check never looks frozen. */
    if (state.updating && state.updating.size) {
      let note = '';
      if (p.phase === 'scan') {
        note = p.total
          ? 'Checking ' + (p.current || 0) + ' of ' + p.total + ' files for updates…'
          : 'Checking for updates…';
      } else if (p.phase === 'preview') {
        note = 'Installing ' + (p.total || 0) + ' update' + (p.total === 1 ? '' : 's') + '…';
      } else if (p.phase === 'apply') {
        note = 'Updating ' + (p.current || 0) + ' of ' + (p.total || 0) + '…';
      } else if (p.phase === 'done') {
        note = 'Updates finished — starting the game…';
      }
      if (note) {
        state.updateNote = note;
        const status = $('#launchStatus');
        if (status) status.textContent = note;
      }
    }
    return;
  }
  if (p.phase === 'log') upLog(p.file || '', p.kind);
  else if (p.phase === 'scan') { upPhase('Checking ' + (p.current || 0) + '/' + (p.total || 0) + ' files…'); upBar(p.current, p.total); }
  else if (p.phase === 'preview') { upPhase('Installing ' + (p.total || 0) + ' compatible update(s)…'); upBar(0, p.total); }
  else if (p.phase === 'apply') { upPhase('Installing ' + (p.current || 0) + '/' + (p.total || 0) + '…'); upBar(p.current, p.total); }
  else if (p.phase === 'done') { upBar(1, 1); upPhase('Done.'); }
}

function upRows(info) {
  const box = $('#upList');
  if (!box) return;
  const rows = (info.items || []).map((m) => {
    const kind = m.type === 'texture' ? 'texture' : m.type === 'shader' ? 'shader' : m.type === 'datapack' ? 'datapack' : 'mod';
    return '<div class="opt-item is-static"><span class="oi-main"><span class="oi-title">' + esc(m.title) + '</span>' +
      '<span class="oi-sub">' + esc(m.from || 'unknown') + ' → ' + esc(m.to || 'latest') + '</span></span>' +
      '<span class="oi-tag">' + kind + '</span></div>';
  });
  /* Shown so a mod that is deliberately not moved is explained rather than
     looking ignored — these are the builds the safety checks refused. */
  for (const h of info.held || []) {
    rows.push('<div class="opt-item is-static is-held"><span class="oi-main"><span class="oi-title">' + esc(h.title) + '</span>' +
      '<span class="oi-sub">kept on ' + esc(h.from || 'its current build') + ' — ' + esc(h.reason || 'not compatible with this instance') + '</span></span>' +
      '<span class="oi-tag">held</span></div>');
  }
  box.innerHTML = rows.join('');
}

function setUpButtons(busy) {
  const choices = $('#upChoices');
  const running = $('#upRunning');
  if (choices) choices.hidden = busy;
  if (running) running.hidden = !busy;
}

function openUpdatePrompt(inst, info) {
  return new Promise((resolve) => {
    state.updateGate = { resolve: resolve, stage: 'choice' };
    const badge = $('#upBadge');
    if (badge) badge.textContent = info.items.length + ' available';
    $('#upLog').innerHTML = '';
    $('#upTrack').hidden = true;
    $('#upBar').style.width = '0%';
    $('#upRunSec').hidden = true;
    upPhase('Ready.');
    $('#upHint').textContent = 'Minecraft starts as soon as this finishes — updating never blocks the game.';
    upRows(info);
    const proceed = $('#btnUpProceed');
    if (proceed) proceed.textContent = 'Proceed to update';
    const notNow = $('#btnUpNotNow');
    if (notNow) notNow.textContent = 'Not now';
    const always = $('#btnUpAlways');
    if (always) always.hidden = false;
    setUpButtons(false);
    $('#updateOverlay').classList.add('open');
  });
}

/* The finished dialog waits on the player: the buttons resolve this promise
   with true (launch) or false (stay where you are). */
function waitUpdateChoice() {
  return new Promise((resolve) => {
    state.updateGate = { resolve: resolve, stage: 'finished' };
  });
}

/* The dialog only closes when the decision is final: choosing to update keeps
   it open so the progress and the log stay visible. */
function settleUpdateGate(value, close) {
  const gate = state.updateGate;
  state.updateGate = null;
  if (close) $('#updateOverlay').classList.remove('open');
  if (gate && gate.resolve) gate.resolve(value);
}

/* Runs the safe batch. Returns true when the game should launch. Never throws:
   a failed update must not strand the Play button, it falls back to whatever
   is already on disk. */
async function applyUpdates(inst) {
  state.updateGate = { resolve: null, stage: 'applying' };
  $('#updateOverlay').classList.add('open');
  $('#upRunSec').hidden = false;
  setUpButtons(true);
  const always = $('#btnUpAlways');
  if (always) always.hidden = true;
  upPhase('Checking compatibility…');
  upBar(0, 1);
  let res = null;
  try {
    res = await window.ws.inst.autoUpdateMods({ id: inst.id });
  } catch (err) {
    res = { ok: false, error: (err && err.message) || String(err) };
  }
  setUpButtons(false);
  const proceed = $('#btnUpProceed');
  const notNow = $('#btnUpNotNow');
  // the answer is now stale: whatever was updatable either moved or was
  // deliberately held back, so the next Play must re-check
  state.updateChecks.delete(String(inst.id));
  if (!res || res.cancelled) {
    upLog('Update cancelled — anything already installed stays installed.', 'warn');
    if (proceed) proceed.textContent = 'Play';
    if (notNow) notNow.textContent = 'Do not play';
    $('#upHint').textContent = 'Read the log, then choose.';
    return await waitUpdateChoice();
  }
  if (res.error) {
    upLog('Update failed: ' + res.error, 'err');
    $('#upHint').textContent = 'Nothing changed — the game starts on the versions you already have.';
    await new Promise((r) => setTimeout(r, 1600));
    $('#updateOverlay').classList.remove('open');
    return true;
  }
  const updated = res.updated || [];
  const restored = res.restored || [];
  const held = (res.skipped || []).length + (res.failed || []).length;
  if (restored.length) {
    upLog(restored.length + ' update(s) undone — they introduced a problem, so the previous versions were restored.', 'err');
    (res.problems || []).forEach((p) => upLog('Problem : ' + (p.text || ''), 'err'));
  }
  if (updated.length) {
    upLog(updated.length + ' update(s) installed and verified against this instance.', 'sys');
    updated.forEach((u) => upLog(u.title + ' ' + (u.from || '?') + ' → ' + u.to, 'sys'));
  } else if (!restored.length) {
    upLog(held ? 'Nothing was changed — see the notes below.' : 'Everything already matches the newest compatible build.', held ? 'warn' : 'sys');
  }
  (res.skipped || []).slice(0, 40).forEach((s) => upLog('Kept ' + s.title + ' on ' + (s.from || 'its current build') + ' — ' + s.reason, 'warn'));
  (res.failed || []).forEach((f) => upLog('Could not install ' + f.title + ' — ' + f.reason, 'err'));
  $('#upHint').textContent = res.verified
    ? updated.length + ' updated, ' + held + ' left as they were — verified before launch.'
    : 'Updating finished, but this instance still reports problems. Read the log, then choose.';
  upBar(1, 1);
  if (res.verified && !restored.length) {
    /* Nothing left to decide: lock the choices so the pause before launch
       can't be mistaken for a second chance to press the same button. */
    if (proceed) proceed.disabled = true;
    if (notNow) notNow.disabled = true;
    await new Promise((r) => setTimeout(r, 1100));
    if (proceed) proceed.disabled = false;
    if (notNow) notNow.disabled = false;
    $('#updateOverlay').classList.remove('open');
    return true;
  }
  if (proceed) proceed.textContent = 'Play anyway';
  if (notNow) notNow.textContent = 'Do not play';
  return await waitUpdateChoice();
}

async function prePlayUpdates(inst, opts) {
  if (!window.ws.inst.pendingUpdates) return true;
  const mode = (state.config && state.config.autoUpdateMods) === 'always' ? 'always' : 'ask';
  // A desktop shortcut promises one click into the game, so it only runs
  // updates the player has already authorised.
  if (opts && opts.viaShortcut && mode !== 'always') return true;
  const info = await updateCheckForPlay(inst);
  if (!info || !info.ok || !info.items || !info.items.length) return true;
  if (mode !== 'always') {
    const choice = await openUpdatePrompt(inst, info);
    if (choice === 'abort') return false;
    if (choice === 'skip') return true;
    if (choice === 'always') saveSettings({ autoUpdateMods: 'always' });
    return await applyUpdates(inst);
  }
  /* "Always update" never asks: the dialog opens straight into the running
     view, so the player still sees what happened before the game starts. */
  $('#upBadge').textContent = info.items.length + ' available';
  $('#upLog').innerHTML = '';
  $('#upRunSec').hidden = true;
  upRows(info);
  return await applyUpdates(inst);
}

/* Play must never wait on the network. The available-updates list is kept in
   a short-lived cache that is warmed in the background as soon as the instance
   list loads; on a cold cache Play gives the check a fraction of a second and
   then launches, refreshing the cache for the next time. */
const UPDATE_TTL = 15 * 60 * 1000;
/* Play must not stall on the network. The cache is warmed while the instance
   list renders, so this is only ever the short grace before giving up and
   launching. */
const UPDATE_BUDGET = 350;

async function fetchPendingUpdates(id) {
  const key = String(id);
  /* The card shows a dark-orange "Checking…" for as long as this is in
     flight, so a Play press never looks like it was ignored. */
  if (!state.checking.has(key)) {
    state.checking.add(key);
    renderInstances();
  }
  try {
    const r = await window.ws.inst.pendingUpdates({ id: key });
    if (r && r.ok) state.updateChecks.set(key, { at: Date.now(), items: r.items || [], held: r.held || [] });
    return r;
  } finally {
    state.checking.delete(key);
    renderInstances();
  }
}

async function updateCheckForPlay(inst) {
  const id = String(inst.id);
  const hit = state.updateChecks.get(id);
  if (hit && Date.now() - hit.at < UPDATE_TTL) return { ok: true, items: hit.items, held: hit.held || [] };
  let timer = null;
  const budget = new Promise((r) => { timer = setTimeout(() => r('late'), UPDATE_BUDGET); });
  const check = fetchPendingUpdates(inst.id).catch(() => ({ ok: false }));
  const outcome = await Promise.race([check, budget]);
  if (outcome === 'late') {
    clearTimeout(timer);
    // the check keeps running and fills the cache for the next launch
    check.catch(() => {});
    return null;
  }
  return outcome;
}

/* Launch keeps every installed content type current: the purple updating state
   covers the safe updater, then the game starts on its own when it finishes. */
async function autoUpdateBeforePlay(inst) {
  if (!window.ws.inst.autoUpdateMods) return;
  /* Checking first: the card says Checking while the catalog scan runs and
     flips to Updating only when downloads actually start (phase 'apply'). */
  state.checking.add(inst.id);
  state.updateNote = 'Checking mods, textures, shaders and datapacks…';
  renderInstances();
  const status = $('#launchStatus');
  if (status) status.textContent = state.updateNote;
  const offProgress = window.ws.on('progress', (p) => {
    if (!p || p.op !== 'mod-update' || p.phase !== 'apply') return;
    state.checking.delete(inst.id);
    state.updating.add(inst.id);
    state.updateNote = 'Updating mods…';
    if (status) status.textContent = state.updateNote;
    renderInstances();
  });
  try {
    const res = await window.ws.inst.autoUpdateMods({ id: inst.id });
    state.updateChecks.delete(String(inst.id));
    if (res && res.ok) {
      const n = (res.updated || []).length;
      if (n) toast(n + ' update' + (n === 1 ? '' : 's') + ' installed — launching', 'ok', 2800);
    } else if (res && res.cancelled) {
      toast('Update stopped — launching the installed versions', 'bad', 4200);
    } else if (res && res.error) {
      toast('Update check failed — launching installed versions', 'bad', 4200);
    }
  } catch (_) {
    toast('Update check failed — launching installed versions', 'bad', 4200);
  } finally {
    try { offProgress(); } catch (_) {}
    state.checking.delete(inst.id);
    state.updating.delete(inst.id);
    state.updateNote = '';
    renderInstances();
  }
}

async function togglePlay(inst, opts) {
  if (state.running.has(inst.id)) {
    await window.ws.mc.kill(state.running.get(inst.id));
    state.running.delete(inst.id);
    renderInstances();
    return;
  }
  if (state.starting.has(inst.id)) return;
  if (!state.session) { openSignin(); return; }
  // Microsoft tokens expire: refresh silently when needed, abort if it fails
  if (state.session.mode === 'microsoft') {
    try {
      const raw = await window.ws.auth.msRefresh();
      if (raw && raw.error) throw new Error(raw.error);
      const s = normSession(raw);
      if (s) {
        state.session = s;
        refreshUserChip();
      }
    } catch (err) {
      toast('Microsoft sign-in expired: ' + (err.message || err).slice(0, 80), 'bad', 6000);
      return;
    }
  }
  // Optimistic UI first: the card flips to "Starting…" the instant Play is
  // pressed, then the update check and Java resolution run behind it.
  // Play lands on Home first — the hero button wears the Checking /
  // Updating / Starting colors there — and startInstance moves to Logs
  // once the update phase is done.
  state.starting.add(inst.id);
  state.selectedInstance = inst.id;
  renderInstances();
  switchPage('home');
  try {
    const mode = (state.config && state.config.autoUpdateMods) === 'always' ? 'always' : 'ask';
    if (mode === 'always') {
      await autoUpdateBeforePlay(inst);
    } else if ((await prePlayUpdates(inst, opts)) === false) {
      return; // the player chose to stay on the current versions
    }
    await startInstance(inst);
  } finally {
    state.updating.delete(inst.id);
    state.starting.delete(inst.id);
    renderInstances();
  }
}

/* Desktop shortcut support: "--launch <id>" arrives either at boot or through
   the second-instance signal. Wait for the version list, then play directly —
   the shortcut's whole point is one click into the game. */
function runLaunchTarget() {
  const id = state.pendingLaunch;
  if (!id) return;
  if (!(state.config && state.config.setupComplete)) return;
  if (!state.session) {
    state.pendingLaunch = '';
    $('#signinOverlay').classList.add('open');
    toast('Sign in first, then your shortcut will launch straight into the game', 'bad', 6000);
    return;
  }
  const inst = (state.instances || []).find((x) => String(x.id) === String(id));
  if (!inst) {
    state.pendingLaunch = '';
    toast('That shortcut points at an instance which no longer exists', 'bad', 5000);
    return;
  }
  if (state.starting.has(inst.id)) { state.pendingLaunch = ''; return; }
  state.pendingLaunch = '';
  switchPage('home');
  selectInstance(inst.id);
  togglePlay(inst, { viaShortcut: true });
}

async function handleLaunchTarget() {
  let target = '';
  try {
    const r = await window.ws.app.launchTarget();
    target = (r && r.id) || '';
  } catch (_) { return; }
  if (!target) return;
  state.pendingLaunch = target;
  // Wait on the manifest promise itself (bounded), not a 400 ms poll loop,
  // and skip the redundant reload when boot already fetched the instances.
  try { await bootTimeout(state.manifestReady || Promise.resolve(), 8000, 'manifest-wait'); } catch (_) {}
  if (!state.instances || !state.instances.length) await loadInstances().catch(() => {});
  runLaunchTarget();
}

async function startInstance(inst, opts) {
  if (!state.config) state.config = (await window.ws.auth.config()) || {};
  const safeMode = !!(opts && opts.vanilla);
  // Safe Mode runs the plain game version so mods can't interfere
  const versionId = safeMode ? contentGameVersion(inst) : inst.version;

  // 1) instance runtime saved at download time, 2) manual override, 3) auto detect/download
  let javaPath = (inst.javaPath || '').trim() || (state.config.javaPath || '').trim();
  if (!javaPath) {
    try {
      const detected = await scanJavaOnce();
      const vers = (detected && detected.versions) || [];
      const need = Number(inst.javaMajor) || 17;
      const ok = vers.filter((v) => (Number(v.major) || 0) >= need).sort((a, b) => a.major - b.major)[0];
      if (ok && ok.path) javaPath = ok.path;
    } catch (_) {}
  }
  if (!javaPath) {
    const need = Number(inst.javaMajor) || 17;
    toast('No Java ' + need + ' found — downloading a private runtime…', 'ok', 4000);
    switchPage('logs');
    $('#logTitle').textContent = 'Session · ' + inst.name;
    $('#console').innerHTML = '<div class="console-empty">Provisioning Java ' + need + '…</div>';
    try {
      const r = await window.ws.java.ensure(need);
      if (!r.ok) throw new Error(r.error);
      javaPath = r.javaPath;
      try { await window.ws.inst.setJava(inst.id, javaPath); inst.javaPath = javaPath; } catch (_) {}
      toast('Java ready: ' + javaPath, 'ok', 4500);
      loadJavaList();
    } catch (err) {
      appendLog('Java provisioning failed: ' + (err.message || err), 'err');
      toast('Could not get Java: ' + (err.message || err).slice(0, 80), 'bad', 6000);
      return;
    }
  }
  switchPage('logs');
  $('#logTitle').textContent = 'Session · ' + inst.name + ' (' + versionId + ')' + (safeMode ? ' [Safe Mode]' : '');
  $('#console').innerHTML = '<div class="console-empty">Starting ' + esc(versionId) + '…</div>';

  // The backend resolves mcDir from instanceId — no separate paths round-trip.
  // per-instance overrides fall back to the global settings;
  // never hand the whole machine to Java (native allocator crashes)
  let memMB = Number(inst.memory) || Number(state.config.memory) || 4096;
  const memCap = maxSafeMem();
  if (memMB > memCap) {
    appendLog('Memory capped to ' + memCap + ' MB for stability (1 GB kept for Windows).', 'warn');
    memMB = memCap;
  }
  const res = inst.resolution || state.config.resolution || '854x480';
  const extraJvm = (inst.jvmArgs != null && String(inst.jvmArgs).trim() !== '') ? inst.jvmArgs : (state.config.jvmArgs || '');

  // preflight: catch incomplete installs with a specific, fixable error
  const preflightWhy = async () => {
    let pre = null;
    try {
      pre = await window.ws.mc.preflight({ versionId, instanceId: inst.id });
    } catch (_) { pre = null; }
    if (!pre || !pre.ok) return (pre && pre.error) || 'version metadata unreadable';
    if (!pre.hasJar) return 'client jar is missing';
    if (!pre.mainClass) return 'no main class in version metadata';
    if ((pre.missing || 0) > 0) return pre.missing + ' librar' + (pre.missing === 1 ? 'y' : 'ies') + ' missing';
    if (!pre.hasAssets) return 'game assets are incomplete';
    return '';
  };
  // refresh this account's skin + cape into the instance, together with the
  // preflight check instead of after it (independent work, one wait).
  // The game must never wait on a stalled skin/cape fetch: short grace,
  // then launch — the sync keeps finishing in the background.
  const preflightP = preflightWhy();
  const skinP = window.ws.skin.sync({ instanceId: inst.id }).catch(() => null);
  let problem = await preflightP;
  // Skins are cosmetic at launch: give them a moment, then go. The sync keeps
  // running and lands before the player reaches the multiplayer screen.
  await Promise.race([skinP, new Promise((r) => setTimeout(r, 250))]);
  if (problem) {
    appendLog('Preflight: ' + problem + ' — repairing "' + inst.name + '"…', 'warn');
    toast('Incomplete files (' + problem + ') — repairing…', 'ok', 4500);
    try {
      const rr = await window.ws.inst.repair(inst.id);
      if (!rr.ok) throw new Error(rr.error);
      problem = await preflightWhy();
      if (problem) throw new Error(problem);
      toast('Repair complete — launching…');
    } catch (err) {
      appendLog('Repair failed: ' + (err.message || err), 'err');
      $('#logTitle').textContent = 'Session · failed';
      toast('Could not launch: ' + (err.message || err).slice(0, 80), 'bad', 6000);
      return;
    }
  }

  const launchRes = await window.ws.mc.launch({
    gameDirectory: null,
    versionId: versionId,
    instanceId: inst.id,
    username: state.session.name,
    uuid: state.session.uuid || state.session.name,
    token: state.session.accessToken || state.session.token || '-',
    userType: state.session.mode === 'microsoft' ? 'msa' : 'mojang',
    memory: memMB,
    jvmArgs: extraJvm,
    resolution: res,
    instanceName: inst.name,
    javaPath: javaPath,
    safeMode: safeMode,
  });
  if (launchRes && launchRes.blocked) {
    const list = (launchRes.problems || []).map((p) => '• ' + p.text).join('\n');
    appendLog('Launch blocked — ' + (launchRes.problems || []).length + ' compatibility problem(s):', 'err');
    for (const p of (launchRes.problems || [])) appendLog('  ' + p.kind + ': ' + p.text, 'err');
    const go = await window.tcConfirm(
      'Tree Client stopped this launch because the mods conflict:\n\n' + list +
      '\n\nOK launches anyway (it may crash). Cancel leaves the instance alone — you can remove the mods from Content.',
    );
    state.starting.delete(inst.id);
    renderInstances();
    if (go) {
      const again = await window.ws.mc.launch(Object.assign({}, {
        gameDirectory: null, versionId: versionId, instanceId: inst.id,
        username: state.session.name, uuid: state.session.uuid || state.session.name,
        token: state.session.accessToken || state.session.token || '-',
        userType: state.session.mode === 'microsoft' ? 'msa' : 'mojang',
        memory: memMB, jvmArgs: extraJvm, resolution: res, instanceName: inst.name,
        javaPath: javaPath, allowUnsafe: true,
      }));
      return again;
    }
    return { ok: false, error: 'Cancelled — compatibility problems', cancelled: true };
  }
  if (!launchRes.ok) {
    appendLog(('Launch failed: ' + launchRes.error), 'err');
    $('#logTitle').textContent = 'Session · failed';
    toast('Could not launch: ' + ((launchRes.error || '').slice(0, 80)), 'bad', 5000);
    return;
  }
  state.running.set(inst.id, launchRes.sessionId);
  renderInstances();
  reconcileRunning();
}

/* Sync Play/Stop buttons with ground truth in the main process. */
let runningPollTimer = null;
let runningPollPeriod = 0;
async function reconcileRunning() {
  let live = [];
  try {
    live = await window.ws.mc.running();
  } catch (_) { return; }
  const liveIds = new Set((live || []).map((s) => s.instanceId).filter(Boolean));
  let changed = false;
  for (const instId of [...state.running.keys()]) {
    if (!liveIds.has(instId)) { state.running.delete(instId); changed = true; }
  }
  for (const s of live || []) {
    if (s.instanceId && !state.running.has(s.instanceId)) {
      state.running.set(s.instanceId, s.sessionId);
      changed = true;
    }
  }
  if (changed && !document.hidden) renderInstances();
  /* 4 s while the player can see the launcher, 20 s once it is out of the way:
     a hidden launcher must not take CPU away from the game it started. The
     interval id is a plain number here, so its period is tracked beside it. */
  const anyRunning = state.running.size > 0;
  const period = document.hidden ? 20000 : 4000;
  if (!anyRunning) {
    stopRunningPoll();
    return;
  }
  if (runningPollTimer && runningPollPeriod === period) return;
  if (runningPollTimer) clearInterval(runningPollTimer);
  runningPollPeriod = period;
  runningPollTimer = setInterval(() => {
    if (!state.running.size) {
      stopRunningPoll();
      return;
    }
    reconcileRunning();
  }, period);
}

function stopRunningPoll() {
  if (runningPollTimer) {
    clearInterval(runningPollTimer);
    runningPollTimer = null;
  }
  runningPollPeriod = 0;
}

const LN_CLASS = { out: 'ln1', err: 'ln5', fat: 'ln5', warn: 'ln4', err2: 'ln5', sys: 'ln6', mod: 'ln7' };
/* color-code raw game output so errors, warnings and mod loader lines pop */
function autoLogClass(line) {
  if (/\[.*(ERROR|FATAL).*\]|Exception|Caused by|\bcrash\b|FAILED TO|failed to load/i.test(line)) return 'ln5';
  if (/WARN(ING)?\b/i.test(line)) return 'ln4';
  if (/\[Knot\]|\[Fabric\]|Mixin|fabric-loader|KnotClient/i.test(line)) return 'ln3';
  if (/^\s*at [a-zA-Z0-9_$.]+\(.*\)/i.test(line)) return 'ln3';
  return 'ln1';
}
/* Log loading system: game output can burst thousands of lines per second
   (Forge startup), so lines are buffered in JS and painted in batches on
   requestAnimationFrame — one reflow per frame max, zero layout work while
   the Logs page is hidden, and auto-follow only when the user is already
   pinned to the bottom. */
const LOG_DOM_CAP = 800;
const LOG_BUF_CAP = 3000;
state.logBuffer = state.logBuffer || [];
state.logPending = state.logPending || [];
state.logSeq = state.logSeq || 0;
state.logFlushQueued = false;
function logLineMeta(line, kind, cls) {
  const c = cls || (kind === 'out' ? autoLogClass(line) : (LN_CLASS[kind] || 'ln1'));
  const s = String(line);
  return { line: s, cls: c, lf: c === 'ln5' ? 'error' : c === 'ln4' ? 'warn' : 'info', n: ++state.logSeq };
}
function logsPageVisible() {
  try {
    const p = $('#page-logs');
    return !!(p && p.classList.contains('is-active'));
  } catch (_) {
    return true;
  }
}
function logNodeFor(e) {
  const div = document.createElement('div');
  div.className = e.cls + ' log-line';
  div.dataset.lf = e.lf;
  const no = document.createElement('span');
  no.className = 'log-no';
  no.textContent = e.n || '';
  div.appendChild(no);
  div.appendChild(document.createTextNode(e.line));
  if (state.logFilter && state.logFilter !== 'all' && e.lf !== state.logFilter) {
    div.style.display = 'none';
  }
  return div;
}
function queueLogFlush() {
  if (state.logFlushQueued) return;
  state.logFlushQueued = true;
  try {
    requestAnimationFrame(() => {
      state.logFlushQueued = false;
      try { flushLogs(); } catch (_) {}
    });
  } catch (_) {
    state.logFlushQueued = false;
    try { flushLogs(); } catch (_) {}
  }
}
function flushLogs() {
  const consoleEl = $('#console');
  if (!consoleEl) return;
  if (!logsPageVisible()) return; // keep buffering, paint on show
  if (!state.logPending.length) {
    // the placeholder is removed once any line was painted; keep an empty
    // console from ever looking like a dead black box
    if (!consoleEl.textContent.trim()) {
      consoleEl.innerHTML = '<span class="console-empty">Nothing launched yet. Press Play on an instance and the output appears here.</span>';
    }
    return;
  }
  if (consoleEl.querySelector('.console-empty')) consoleEl.innerHTML = '';
  let pinned = true;
  try {
    pinned = consoleEl.scrollHeight - consoleEl.scrollTop - consoleEl.clientHeight < 48;
  } catch (_) {}
  const frag = document.createDocumentFragment();
  const batch = state.logPending.splice(0, state.logPending.length);
  for (const e of batch) frag.appendChild(logNodeFor(e));
  consoleEl.appendChild(frag);
  // cap DOM nodes so long sessions stay smooth (buffer keeps the history)
  while (consoleEl.children.length > LOG_DOM_CAP) consoleEl.removeChild(consoleEl.firstChild);
  if (pinned) {
    try { consoleEl.scrollTop = consoleEl.scrollHeight; } catch (_) {}
  }
}
function appendLog(line, kind, cls) {
  const e = logLineMeta(line, kind, cls);
  state.logBuffer.push(e);
  if (state.logBuffer.length > LOG_BUF_CAP) state.logBuffer.splice(0, state.logBuffer.length - LOG_BUF_CAP);
  state.logPending.push(e);
  queueLogFlush();
}

function setLogFilter(f) {
  state.logFilter = f || 'all';
  $$('#logFilterRow .chip').forEach((c) => c.classList.toggle('is-active', c.dataset.logfilter === state.logFilter));
  // rebuild the visible window from the buffer (cheap: <=800 nodes, one reflow)
  const consoleEl = $('#console');
  if (!consoleEl) return;
  consoleEl.innerHTML = '';
  const tail = state.logBuffer.slice(-LOG_DOM_CAP);
  const frag = document.createDocumentFragment();
  for (const e of tail) frag.appendChild(logNodeFor(e));
  consoleEl.appendChild(frag);
  // pending entries were folded into the rebuild above
  state.logPending.length = 0;
  try { consoleEl.scrollTop = consoleEl.scrollHeight; } catch (_) {}
}

function bindLogSubs() {
  $$('#logFilterRow .chip').forEach((c) => c.addEventListener('click', () => setLogFilter(c.dataset.logfilter)));
  window.ws.on('mc:log', (p) => {
    if (p.sessionId === 'auth') return;
    if (p.sessionId === 'discord' || p.sessionId === 'updater' || p.sessionId === 'mods') {
      appendLog(p.line, p.kind);
      return;
    }
    // per-session ring buffer for crash reports
    if (p.sessionId) {
      let arr = state.sessionLogs.get(p.sessionId);
      if (!arr) { arr = []; state.sessionLogs.set(p.sessionId, arr); }
      arr.push(p.line);
      if (arr.length > 400) arr.splice(0, arr.length - 400);
    }
    appendLog(p.line, p.kind);
  });
  window.ws.on('mc:status', (p) => {
    if (p.value === 'running') { (state.sessionStartedAt = state.sessionStartedAt || {})[p.sessionId] = Date.now(); }
    if (p.value === 'exited' || p.value === 'errored' || p.value === 'crashed') {
      let crashedInst = null;
      for (const [instId, sid] of state.running) {
        if (sid === p.sessionId) {
          crashedInst = state.instances.find((i) => i.id === instId) || null;
          state.running.delete(instId);
        }
      }
      renderInstances();
      if (p.value === 'crashed') {
        appendLog('[process crashed, exit code ' + p.code + ']', 'fat');
        openCrashDialog(crashedInst, p.sessionId, p.code);
      } else if (p.value === 'errored') {
        appendLog('[process exited with an error]', 'fat');
      }
    }
  });
}

async function openCrashDialog(inst, sessionId, code) {
  const name = inst ? inst.name : 'Minecraft';
  state.crashInst = inst || null;
  state.crashCode = code;
  $('#crashSub').textContent = name + ' · exit code ' + code;
  $('#crashText').textContent = 'Loading crash report…';
  $('#crashAnalysis').innerHTML = '';
  $('#crashAnalysis').hidden = true;
  $('#crashOverlay').classList.add('open');
  switchPage('logs');
  $('#logTitle').textContent = 'Session · crashed (' + name + ')';

  let text = '';
  /* Freshness guard: a report from an earlier session must never be blamed
     on this one — only files written since this launch (60 s grace) count. */
  const startedAt = (state.sessionStartedAt && state.sessionStartedAt[sessionId]) || 0;
  const freshEnough = (m) => !m || !startedAt || m >= startedAt - 60000;
  // 1) JVM fatal error log (native crashes like this one)
  try {
    if (inst) {
      const paths = await window.ws.inst.paths(inst.id);
      const h = await window.ws.mc.hsErr(paths.minecraft);
      if (h && h.ok && h.text && freshEnough(h.mtime)) text = '--- ' + h.file + ' ---\n' + h.text;
    }
  } catch (_) {}
  // 2) prefer the official crash-report file written by the game
  if (!text) {
    try {
      if (inst) {
        const paths = await window.ws.inst.paths(inst.id);
        const r = await window.ws.mc.crashReport(paths.minecraft);
        if (r && r.ok && r.text && freshEnough(r.mtime)) {
          text = '--- ' + r.file + ' ---\n' + r.text;
        }
      }
    } catch (_) {}
  }
  // 3) fall back to the captured session log tail
  if (!text) {
    const arr = state.sessionLogs.get(sessionId) || [];
    text = arr.length ? arr.join('\n') : 'No log output was captured for this session.';
  }
  state.crashText = text;
  $('#crashText').textContent = text;

  /* Diagnosis: the launcher reads the report, matches it against known
     failure signatures and the instance's own jars, then offers a real
     action for each cause. Memory advice from the launch numbers is folded
     in as a fallback when the report itself says nothing recognisable. */
  try {
    const cfgMem = Number(inst && inst.memory) || Number(state.config.memory) || 4096;
    state.crashAdvice = analyzeCrashReport(text, {
      memMB: Math.min(cfgMem, maxSafeMem()),
      totalMemMB: state.totalMem || 0,
      code,
    });
  } catch (_) { state.crashAdvice = null; }
  renderCrashCauses(inst);
}

const CRASH_ACTION_LABEL = {
  repair: 'Repair files', install: 'Install', update: 'Update', updateAll: 'Update all mods',
  remove: 'Delete mod', setJava: 'Change Java', setLoader: 'Change Fabric Loader',
  memory: 'Fix memory', jvm: 'Fix JVM arguments', safeMode: 'Launch vanilla (Safe Mode)',
};

const CRASH_ACTION_ASK = {
  remove: 'Remove {file}? A backup is kept in mods/.ws-backup so this can be undone.',
  update: 'Update {file} to the newest build for this Minecraft version?',
  setJava: 'Switch this instance to Java {target}?',
  setLoader: 'Rebuild this instance on Fabric Loader {target}?',
  install: 'Download and install {project} from Modrinth?',
};

async function renderCrashCauses(inst) {
  const box = $('#crashAnalysis');
  if (!box) return;
  box.hidden = false;
  box.innerHTML = '<div class="cause-loading">Analysing the crash report…</div>';
  let d = null;
  try { d = inst ? await window.ws.mc.crashDiagnose({ id: inst.id }) : null; } catch (_) { d = null; }
  const causes = (d && d.ok && d.causes) ? d.causes : [];
  if (!causes.length) {
    box.innerHTML = '<div class="cause-card info"><h4>Nothing recognised</h4><p>The report does not match a known failure signature.</p></div>';
    return;
  }
  const fixable = crashlabSafe(causes);
  const rows = causes.map((c, i) => causeCard(c, i, inst));
  box.innerHTML =
    '<div class="cause-bar">' +
      '<div class="cause-bar-txt"><b>' + causes.length + '</b> possible cause' + (causes.length > 1 ? 's' : '') +
      ', most likely first' + (d.jars ? ' · ' + d.jars + ' mods installed' : '') + '</div>' +
      (fixable ? '<button class="btn btn-filled btn-sm" id="btnCrashFixAll" data-tip="Apply every safe fix in one go">Fix all</button>' : '') +
    '</div>' + rows.join('') +
    '<div class="crash-log" id="crashFixLog"></div>';
  const all = document.getElementById('btnCrashFixAll');
  if (all) all.onclick = function () { runCrashFixAll(inst, all); };
  causes.forEach(function (c, i) {
    const btn = document.getElementById('crash-act-' + i);
    if (btn) btn.onclick = function () { runCrashFix(inst, c, btn); };
  });
  [].forEach.call(box.querySelectorAll('.crash-safe'), function (b) {
    b.onclick = function () {
      $('#crashOverlay').classList.remove('open');
      if (!inst) return toast('Instance gone', 'bad');
      toast('Safe Mode: launching vanilla, mods stay off', 'ok', 3500);
      startInstance(inst, { vanilla: true });
    };
  });
  [].forEach.call(box.querySelectorAll('.crash-reveal'), function (b) {
    b.onclick = function () {
      if (!inst) return;
      try { window.ws.content.openFolder({ id: inst.id, type: 'mods' }); toast('Mods folder opened — look for ' + b.dataset.file); } catch (_) {}
    };
  });
  /* a report that matches nothing still deserves the launch-time advice
     (memory, GPU) gathered from the actual session numbers */
  if (causes.length === 1 && causes[0].id === 'unknown' && state.crashAdvice && state.crashAdvice.causes) {
    for (const a of state.crashAdvice.causes) {
      box.insertAdjacentHTML('beforeend',
        '<div class="cause-card ' + a.level + '"><div class="cause-head"><span class="cause-badge ' + a.level + '">From this launch</span><h4>' + esc(a.title) + '</h4></div>' +
        '<p class="cause-why">' + esc(a.detail) + '</p></div>');
    }
  }
}

function crashlabSafe(causes) {
  const actions = { repair: 1, remove: 1, install: 1, update: 1, updateAll: 1, memory: 1, jvm: 1, setJava: 1, setLoader: 1 };
  return causes.some(function (c) { return actions[c.action] && !c.resolved; });
}

function causeCard(c, i, inst) {
  const conf = Math.round((c.confidence || 0.5) * 100);
  const label = c.level === 'info' ? 'Not a fault' : (conf >= 80 ? 'Very likely' : conf >= 60 ? 'Likely' : 'Possible');
  const canAct = CRASH_ACTION_LABEL[c.action];
  const ask = canAct ? (CRASH_ACTION_ASK[c.action] || 'Apply this fix?')
    .replace('{file}', c.file || 'that mod')
    .replace('{target}', c.target || '')
    .replace('{project}', c.project || 'it') : '';
  return '<div class="cause-card ' + c.level + (c.resolved ? ' done' : '') + '" id="cause-' + i + '">' +
    '<div class="cause-head">' +
      '<span class="cause-badge ' + (c.resolved ? 'info' : c.level) + '">' + (c.resolved ? 'Fixed' : label + ' · ' + conf + '%') + '</span>' +
      '<h4>' + esc(c.title) + '</h4>' +
    '</div>' +
    '<p class="cause-why">' + esc(c.why) + '</p>' +
    (c.resolved
      ? '<p class="cause-fix"><b>Sorted:</b> ' + esc(c.resolveNote || 'this is no longer present in the instance') + ' — press Play to try again.</p>'
      : '<p class="cause-fix"><b>Fix:</b> ' + esc(c.fix) + '</p>') +
    (c.evidence ? '<pre class="cause-evidence">' + esc(c.evidence) + '</pre>' : '') +
    '<div class="cause-act">' +
      (canAct && !c.resolved && c.action !== 'safeMode'
        ? '<button class="btn btn-filled btn-sm" id="crash-act-' + i + '" data-tip="' + esc(ask) + '">' + CRASH_ACTION_LABEL[c.action] + '</button>'
        : '') +
      (!c.resolved && c.action === 'safeMode' ? '<button class="btn btn-tonal btn-sm crash-safe" data-tip="Start the game without any mods to prove mods are the problem">Launch vanilla (Safe Mode)</button>' : '') +
      (c.file && !c.resolved ? '<button class="btn btn-tonal btn-sm crash-reveal" data-file="' + esc(c.file) + '" data-tip="Open the mods folder and find this file">Show file</button>' : '') +
      '<span class="cause-state" id="cause-state-' + i + '"></span>' +
    '</div>' +
    (!canAct && !c.resolved ? '<p class="cause-manual">No automatic fix exists for this. ' + esc(c.fix) + '</p>' : '') +
  '</div>';
}

function crashLogLine(line, kind) {
  const box = document.getElementById('crashFixLog');
  if (!box) return;
  const div = document.createElement('div');
  div.textContent = line;
  if (kind) div.className = kind;
  box.appendChild(div);
  box.scrollTop = box.scrollHeight;
}

async function runCrashFix(inst, cause, btn) {
  if (!inst) return;
  const ask = (CRASH_ACTION_ASK[cause.action] || 'Apply this fix?')
    .replace('{file}', cause.file || 'that mod')
    .replace('{target}', cause.target || '')
    .replace('{project}', cause.project || 'it');
  if (!await window.tcConfirm(ask + '\n\n' + cause.fix)) return;
  if (btn) btn.disabled = true;
  const state = document.getElementById('cause-state-' + causesIndexOf(cause));
  if (state) state.textContent = 'Working…';
  crashLogLine('Applying: ' + cause.title, 'sys');
  let r = null;
  try {
    r = await window.ws.mc.crashFix({ id: inst.id, action: cause.action, target: cause.target || '', file: cause.file || '', project: cause.project || '' });
  } catch (err) {
    r = { ok: false, error: (err && err.message) || 'failed' };
  }
  if (btn) btn.disabled = false;
  if (!r || !r.ok) {
    crashLogLine('✗ ' + ((r && r.error) || 'failed'), 'err');
    if (state) state.textContent = 'Failed';
    return;
  }
  /* never claim a fix on trust: ask the backend to re-check the actual
     condition (file gone, dependency present, loader moved) */
  let v = null;
  try { v = await window.ws.mc.crashVerify({ id: inst.id, cause: cause }); } catch (_) { v = null; }
  const verified = !!(v && v.ok && v.check.verified);
  crashLogLine((verified ? '✓ Fixed: ' : '⚠ Applied, but not verified: ') + cause.title + (verified ? '' : ' (' + ((v && v.check.note) || 'still present') + ')'), verified ? 'sys' : 'warn');
  if (state) state.textContent = verified ? 'Fixed ✓' : 'Needs a look';
  if (verified && state) state.className = 'cause-state ok';
  if (!verified && state) state.className = 'cause-state warn';
  return verified;
}

function causesIndexOf(cause) {
  const cards = document.querySelectorAll('#crashAnalysis .cause-card');
  for (let i = 0; i < cards.length; i++) {
    const h = cards[i].querySelector('h4');
    if (h && h.textContent === cause.title) return i;
  }
  return 0;
}

async function runCrashFixAll(inst, btn) {
  if (!inst) return;
  if (!await window.tcConfirm('Fix all will apply every automatic fix that is safe to automate:\n\n• re-download missing game files\n• remove duplicate or damaged mod jars (backed up first)\n• install missing dependencies\n• update mods that have a compatible build\n\nIt will tell you what it changed and what still needs you.')) return;
  btn.disabled = true;
  btn.textContent = 'Working…';
  crashLogLine('Fix all started.', 'sys');
  let r = null;
  try { r = await window.ws.mc.crashFixAll({ id: inst.id }); } catch (err) { r = { ok: false, error: err.message }; }
  btn.disabled = false;
  btn.textContent = 'Fix all';
  if (!r || !r.ok) { crashLogLine('✗ ' + ((r && r.error) || 'failed'), 'err'); return; }
  for (const s of r.steps || []) {
    crashLogLine((s.ok && s.verified ? '✓ ' : s.ok ? '⚠ ' : '✗ ') + s.title + (s.verified ? '' : ' — ' + (s.note || 'not verified')), s.ok && s.verified ? 'sys' : 'warn');
  }
  const left = (r.remaining || []).length;
  crashLogLine(left ? left + ' issue(s) still need you — see the cards above.' : 'No blocking causes remain. Try launching again.', left ? 'warn' : 'sys');
  renderCrashCauses(inst);
}

function bindCrashDialog() {
  $('#btnCloseCrash').onclick = () => $('#crashOverlay').classList.remove('open');
  $('#crashOverlay').addEventListener('click', (e) => { if (e.target === $('#crashOverlay')) $('#crashOverlay').classList.remove('open'); });
  $('#btnCopyCrash').onclick = async () => {
    const text = state.crashText || $('#crashText').textContent || '';
    if (!text) return toast('Nothing to copy', 'bad');
    try {
      await window.ws.app.copy(text);
      toast('Crash report copied');
    } catch (_) {
      toast('Could not copy', 'bad');
    }
  };
  $('#btnCrashSafe').onclick = () => {
    const inst = state.crashInst;
    $('#crashOverlay').classList.remove('open');
    if (!inst) return toast('Instance gone', 'bad');
    toast('Safe Mode: launching vanilla, mods stay off', 'ok', 3500);
    startInstance(inst, { vanilla: true });
  };
}

function bindModUpdateDialog() {
  const gate = () => state.updateGate || { stage: 'choice', resolve: null };
  const settled = (value) => settleUpdateGate(value, true);
  /* While jars are being swapped, closing only asks for a stop: the dialog has
     to stay up until the backend reports the mods folder is consistent again. */
  const requestStop = () => {
    if (gate().stage !== 'applying') return false;
    upLog('Cancelling — files already updated stay updated, the rest are skipped.', 'warn');
    window.ws.inst.cancelCreate().catch(() => {});
    return true;
  };
  $('#btnUpProceed').onclick = () => {
    if (gate().stage === 'choice') settleUpdateGate('update', false);
    else settled(true);
  };
  $('#btnUpNotNow').onclick = () => settled(gate().stage === 'finished' ? false : 'skip');
  $('#btnUpAlways').onclick = () => settleUpdateGate('always', false);
  $('#btnUpCancel').onclick = () => { if (!requestStop()) settled(false); };
  $('#btnCloseUpdate').onclick = () => { if (!requestStop()) settled(gate().stage === 'finished' ? false : 'abort'); };
  $('#updateOverlay').addEventListener('click', (e) => {
    if (e.target !== $('#updateOverlay')) return;
    if (!requestStop()) settled(gate().stage === 'finished' ? false : 'abort');
  });
}

/* ================= settings ================= */
async function loadConfigAndSettings() {
  state.config = (await window.ws.auth.config()) || {};
  reconcileTheme();
  try { state.sysinfo = await window.ws.app.sysinfo(); } catch (_) { state.sysinfo = null; }
  state.totalMem = Math.max(2048, (state.sysinfo && state.sysinfo.totalMemMB) || 16384);
  $('#memSlider').max = String(maxSafeMem());
  $('#memInput').max = String(maxSafeMem());
  $('#javaPathInput').value = state.config.javaPath || '';
  $('#jvmArgsInput').value = state.config.jvmArgs || '';
  $('#discordEnabled').checked = state.config.discordEnabled !== false;
  $('#msClientId').value = state.config.msClientId || '';
  $('#javaHint').textContent = state.config.javaPath ? 'Using custom Java: ' + state.config.javaPath : 'Automatic: installed Java first, private download as fallback.';
  syncMemUI(Number(state.config.memory) || 4096, true);
  paintAutoUpdate();
  refreshElyStatusLine();
  refreshMsStatusLine();
  refreshDiscordHint();
  // Discord now initializes shortly after the window appears; repaint its
  // status once that has happened so the hint is never stale.
  setTimeout(() => { try { refreshDiscordHint(); } catch (_) {} }, 1400);
  if (!(state.config.javaPath || '').trim()) {
    $('#javaHint').textContent = 'Automatic: checking installed runtimes…';
  }
  // Runtime scan runs once the shell is visible — never gates the splash.
  setTimeout(() => { loadJavaList().catch(() => {}); }, 300);
  setTimeout(() => { loadJavaDownloads().catch(() => {}); }, 600);
  const d = await window.ws.app.dataRoot();
  state.dataRoot = d.root;
  $('#dataRootPath').textContent = d.root;
  if (!state.resSelect) {
    state.resSelect = new FancySelect($('#resSelectWrap'), { placeholder: 'Resolution…', onChange: (v) => saveSettings({ resolution: v }) });
    state.resSelect.setItems([
      { value: '854x480', label: '854 × 480' },
      { value: '1280x720', label: '1280 × 720' },
      { value: '1600x900', label: '1600 × 900' },
      { value: '1920x1080', label: '1920 × 1080' },
      { value: '2560x1440', label: '2560 × 1440' },
      { value: 'fullscreen', label: 'Fullscreen' },
    ]);
    state.resSelect.setValue(state.config.resolution || '854x480');
  }
}
/* never offer the OS's last gigabyte — over-allocation crashes native code */
function maxSafeMem() {
  const t = state.totalMem || 16384;
  return Math.max(2048, t - 1024);
}
function updateMemHint() {
  const v = Number($('#memInput').value) || 4096;
  const cap = maxSafeMem();
  const t = state.totalMem || 16384;
  const lbl = v >= 8192 ? 'generous' : v >= 4096 ? 'default' : 'low';
  const gb = (t / 1024).toFixed(t % 1024 ? 1 : 0);
  const over = v >= cap
    ? ' — that leaves nothing for Windows; expect native crashes!'
    : (v > cap * 0.8 ? ' — quite a lot for this PC.' : '');
  $('#memHint').innerHTML = v + ' MB <b>· ' + lbl + '</b> · your PC has ' + gb + ' GB' + over;
}
/* single source of truth for the memory controls: number input, slider
   position and the green fill always agree, clamped to safe RAM */
function syncMemUI(v, silent) {
  const cap = maxSafeMem();
  v = Math.max(512, Math.min(cap, Number(v) || 4096));
  $('#memInput').value = v;
  const sl = $('#memSlider');
  const clamped = Math.max(1024, Math.min(cap, v));
  sl.max = String(cap);
  sl.value = String(clamped);
  const pct = ((clamped - 1024) / Math.max(1, cap - 1024)) * 100;
  sl.style.setProperty('--fill', pct.toFixed(1) + '%');
  if (!silent) saveSettings({ memory: v });
  updateMemHint();
}

/* ---- java runtimes ---- */
function updateJavaHint(list) {
  const cur = (state.config.javaPath || '').trim();
  if (cur) {
    $('#javaHint').textContent = 'Using: ' + cur;
    return;
  }
  const n = list ? list.length : 0;
  $('#javaHint').textContent = n
    ? 'Automatic: ' + n + ' runtime(s) found — the newest suitable one is picked per game.'
    : 'Automatic: no Java detected yet — one downloads automatically when needed.';
}

const JAVA_CACHE_KEY = 'tc-java-list';

function cachedJavaList() {
  try {
    const c = JSON.parse(localStorage.getItem(JAVA_CACHE_KEY) || 'null');
    if (c && Array.isArray(c.list) && Date.now() - c.at < 24 * 60 * 60 * 1000) return c.list;
  } catch (_) {}
  return null;
}

function applyJavaList(list) {
  state.javaList = list || [];
  if (!state.javaSelect) {
    state.javaSelect = new FancySelect($('#javaSelectWrap'), {
      placeholder: 'Automatic (recommended)…',
      onChange: (v) => {
        saveSettings({ javaPath: v || '' });
        $('#javaPathInput').value = v || '';
        updateJavaHint(state.javaList || []);
      },
    });
  }
  state.javaSelect.setItems([{ value: '', label: 'Automatic (recommended)' }].concat(
    state.javaList.map((j) => ({
      value: j.path,
      label: 'Java ' + (j.major || '?') + (j.source === 'downloaded' ? ' · TREE runtime' : ''),
      sub: (j.label || '').slice(0, 44),
    }))
  ));
  const cur = (state.config.javaPath || '').trim();
  state.javaSelect.setValue(state.javaList.some((j) => j.path === cur) ? cur : '');
  updateJavaHint(state.javaList);
}

async function loadJavaList() {
  const cached = cachedJavaList();
  if (cached) applyJavaList(cached);
  let list = [];
  try { list = await window.ws.java.list(); } catch (_) { list = cached || []; }
  if (list && list.length) {
    try { localStorage.setItem(JAVA_CACHE_KEY, JSON.stringify({ at: Date.now(), list })); } catch (_) {}
  }
  applyJavaList(list || []);
  return list;
}

/* ---- manual Java version downloader (all Adoptium releases) ---- */
function renderJavaDownloads(data) {
  const grid = $('#javaVersionGrid');
  if (!grid) return;
  const installed = new Set((data && data.installed) || []);
  const releases = (data && data.releases) || [];
  if (!releases.length) {
    grid.innerHTML = '<div class="hint">Could not load the Java version list. Check your connection.</div>';
    return;
  }
  grid.innerHTML = '';
  for (const rel of releases) {
    const has = installed.has(rel.major);
    const b = document.createElement('button');
    b.className = 'java-version' + (has ? ' installed' : '');
    b.type = 'button';
    b.disabled = has || !!state.javaDlActive;
    b.innerHTML =
      '<span class="jv-major">Java ' + rel.major + '</span>' +
      '<span class="jv-tags">' +
      (rel.lts ? '<span class="jv-tag">LTS</span>' : '') +
      (has ? '<span class="jv-tag ok">Installed</span>' : '<span class="jv-tag">Download</span>') +
      '</span>';
    if (!has) b.addEventListener('click', () => downloadJavaVersion(rel.major));
    grid.appendChild(b);
  }
}

async function loadJavaDownloads() {
  try {
    const data = await window.ws.java.available();
    if (data && data.ok) renderJavaDownloads(data);
  } catch (_) {}
}

function javaDlLog(line, kind) {
  const box = $('#javaDlLog');
  if (!box) return;
  const d = document.createElement('div');
  d.textContent = line;
  if (kind) d.className = kind;
  box.appendChild(d);
  box.scrollTop = box.scrollHeight;
}

function onJavaManualProgress(p) {
  if (p.phase === 'log') {
    javaDlLog(p.file, p.kind === 'warn' ? 'warn' : p.kind === 'sys' ? 'sys' : '');
    return;
  }
  const label = $('#javaDlLabel');
  const count = $('#javaDlCount');
  const bar = $('#javaDlBar');
  if (label) {
    label.textContent = p.phase === 'done' ? 'Java installed'
      : p.note === 'extracting' ? 'Extracting Java…'
      : 'Downloading Java…';
  }
  if (count) count.textContent = p.total ? fmtBytes(p.current || 0) + ' / ' + fmtBytes(p.total) : (p.file || '');
  if (bar) {
    if (p.phase === 'done') bar.style.width = '100%';
    else if (p.total) bar.style.width = Math.min(100, Math.round(((p.current || 0) / p.total) * 100)) + '%';
    else bar.style.width = '12%';
  }
}

async function downloadJavaVersion(major) {
  if (state.javaDlActive) return;
  state.javaDlActive = true;
  const box = $('#javaDlProgress');
  if (box) box.hidden = false;
  const label = $('#javaDlLabel');
  if (label) label.textContent = 'Starting Java ' + major + '…';
  const count = $('#javaDlCount');
  if (count) count.textContent = '';
  const bar = $('#javaDlBar');
  if (bar) bar.style.width = '6%';
  const log = $('#javaDlLog');
  if (log) log.innerHTML = '';
  $$('#javaVersionGrid .java-version').forEach((b) => { b.disabled = true; });
  try {
    const r = await window.ws.java.download(major);
    if (!r || !r.ok) throw new Error((r && r.error) || 'Download failed.');
    javaDlLog('Java ' + major + ' installed at ' + r.javaPath, 'sys');
    toast('Java ' + major + ' installed');
    await loadJavaList();
    await loadJavaDownloads();
  } catch (err) {
    javaDlLog((err && err.message) || 'Download failed.', 'warn');
    toast('Java download failed: ' + String((err && err.message) || err).slice(0, 90), 'bad', 6000);
  } finally {
    state.javaDlActive = false;
    $$('#javaVersionGrid .java-version').forEach((b) => { if (!b.classList.contains('installed')) b.disabled = false; });
  }
}
/* ================= theme colour =================
   The palette maths lives in theme.js so it can also run before the first
   frame; this is only the picker, the preview and the persistence. */
const THEME_DEFAULT = (window.TCTheme && window.TCTheme.DEFAULT) || '#79da9f';

function themePresets() {
  return (window.TCTheme && window.TCTheme.PRESETS) || [{ name: 'emerald', hex: THEME_DEFAULT }];
}

function applyThemeColor(hex, opts) {
  if (!window.TCTheme) return false;
  const applied = window.TCTheme.apply(hex);
  try { localStorage.setItem('tc-theme', applied); } catch (_) {}
  if (!(opts && opts.localOnly)) saveSettings({ themeColor: applied });
  syncThemeControls(applied);
  return applied;
}

function syncThemeControls(hex) {
  const clean = (window.TCTheme && window.TCTheme.normHex(hex)) || THEME_DEFAULT;
  const picker = $('#themePicker');
  const hexInput = $('#themeHex');
  const tag = $('#themeTagName');
  if (picker && picker.value !== clean) picker.value = clean;
  if (hexInput && document.activeElement !== hexInput) hexInput.value = clean;
  if (tag) tag.textContent = window.TCTheme ? window.TCTheme.nameFor(clean) : 'custom';
  const box = $('#themeSwatches');
  if (box) {
    $$('.swatch', box).forEach((s) => s.classList.toggle('is-active', s.dataset.hex === clean));
  }
  const prev = $('#themePreview');
  if (prev) prev.innerHTML = themePreviewMarkup(clean);
}

/* A miniature of the launcher painted with the candidate palette, so the
   colour can be judged before committing to it. */
function themePreviewMarkup(hex) {
  if (!window.TCTheme) return '';
  const v = window.TCTheme.palette(hex);
  const style = [
    '--canvas:' + v['--canvas'], '--panel-2:' + v['--panel-2'], '--panel-3:' + v['--panel-3'],
    '--line:' + v['--line'], '--text:' + v['--text'], '--text-3:' + v['--text-3'],
    '--accent:' + v['--accent'], '--accent-ink:' + v['--accent-ink'],
    '--accent-dim:' + v['--accent-dim'], '--accent-line:' + v['--accent-line'],
  ].join(';');
  return '<div class="tp-row" style="' + style + '">' +
    '<div class="tp-side"><span class="tp-dot"></span><span class="tp-bar"></span><span class="tp-bar short"></span></div>' +
    '<div class="tp-main"><div class="tp-title">Tree Client</div>' +
    '<div class="tp-card"><span>Pick a version</span><em>Play</em></div>' +
    '<div class="tp-chips"><i class="on">Fabric</i><i>Forge</i><i>Vanilla</i></div>' +
    '<div class="tp-tools"><span class="tp-switch"><i></i></span><span class="tp-slider"><i></i></span><span class="tp-progress"><i></i></span></div></div>' +
    '</div>';
}

function paintThemeSwatches() {
  const box = $('#themeSwatches');
  if (!box) return;
  box.innerHTML = themePresets().map((p) =>
    '<button type="button" class="swatch" data-hex="' + p.hex + '" style="--sw:' + p.hex + '" data-tip="' + p.name + '" aria-label="' + p.name + '"><span class="sw-fill"></span><span class="sw-name">' + esc(p.name) + '</span></button>'
  ).join('');
}

function bindTheme() {
  paintThemeSwatches();
  const current = cleanThemeHex((state.config && state.config.themeColor) || localStorage.getItem('tc-theme') || '');
  syncThemeControls(current);
  const box = $('#themeSwatches');
  if (box) box.addEventListener('click', (e) => {
    const s = e.target.closest('.swatch');
    if (s) applyThemeColor(s.dataset.hex);
  });
  const picker = $('#themePicker');
  if (picker) picker.addEventListener('input', () => applyThemeColor(picker.value));
  const hexInput = $('#themeHex');
  const commit = () => {
    /* normHex is the gate: an unusable value must leave the theme alone, not
       silently fall back to emerald and make the field look ignored. */
    const typed = (window.TCTheme && window.TCTheme.normHex(hexInput.value)) || '';
    if (!typed) {
      flashThemeHint('That is not a colour — use a hex value like #34d399.');
      syncThemeControls(currentThemeHex());
      return;
    }
    applyThemeColor(typed);
  };
  if (hexInput) {
    hexInput.addEventListener('change', commit);
    hexInput.addEventListener('keydown', (e) => { if (e.key === 'Enter') commit(); });
  }
  const applyBtn = $('#btnThemeApply');
  if (applyBtn) applyBtn.onclick = commit;
  const reset = $('#btnThemeReset');
  if (reset) reset.onclick = () => { applyThemeColor(THEME_DEFAULT); flashThemeHint('Back to Botanical Pulse (emerald).'); };
}

function currentThemeHex() {
  try {
    return localStorage.getItem('tc-theme') || THEME_DEFAULT;
  } catch (_) {
    return THEME_DEFAULT;
  }
}

function cleanThemeHex(hex) {
  return (window.TCTheme && window.TCTheme.normHex(hex)) || THEME_DEFAULT;
}

/* theme.js paints the document from a localStorage cache before the first
   frame, but the saved setting is the durable record: a pick made just before
   the launcher closed can already be in the config and not yet in the cache.
   Once the settings have arrived the saved colour wins and the cache is
   corrected. Running this earlier would overwrite that cache with the default,
   which is why it hangs off the config load instead of the binder. */
function reconcileTheme() {
  if (!window.TCTheme || !state.config) return;
  const saved = window.TCTheme.normHex(state.config.themeColor);
  if (!saved || saved === currentThemeHex()) return;
  window.TCTheme.apply(saved);
  try { localStorage.setItem('tc-theme', saved); } catch (_) {}
  syncThemeControls(saved);
}

function flashThemeHint(text) {
  const el = $('#themeHint');
  if (el) el.textContent = text;
}

function saveSettings(patch) {
  state.config = Object.assign({}, state.config, patch);
  window.ws.auth.configSave(state.config);
  if (patch && Object.prototype.hasOwnProperty.call(patch, 'autoUpdateMods')) paintAutoUpdate();
}

const AUTO_UPDATE_MODES = [
  { value: 'ask', label: 'Ask me before Play', sub: 'Newer builds are listed before launch; nothing changes unless you choose to update.' },
  { value: 'always', label: 'Always update', sub: 'Mods, textures, shaders and datapacks update automatically, then the game starts.' },
];

function paintAutoUpdate() {
  const box = $('#autoUpdateList');
  if (!box) return;
  const mode = (state.config && state.config.autoUpdateMods) === 'always' ? 'always' : 'ask';
  box.innerHTML = AUTO_UPDATE_MODES.map((o) => optRow({
    value: o.value, label: o.label, sub: o.sub, selected: mode === o.value,
  })).join('');
  const hint = $('#autoUpdateHint');
  if (hint) {
    hint.textContent = mode === 'always'
      ? 'Runs before every launch, including desktop-shortcut launches. Mods are checked for compatibility; packs are swapped with the old file kept in .ws-backup.'
      : 'Play shows the available updates first. “Not now” starts the game on the files you already have.';
  }
}
function bindSettingsNav() {
  const tabs = $$('#settingsNav .settings-tab');
  const panels = $('#settingsPanels') ? $$('#settingsPanels .settings-panel') : [];
  if (!tabs.length || !panels.length) return;
  const show = (name) => {
    tabs.forEach((t) => t.classList.toggle('is-active', t.dataset.settingsTab === name));
    panels.forEach((p) => {
      const on = p.dataset.settingsPanel === name;
      p.hidden = !on;
      p.classList.toggle('is-active', on);
    });
    try { placeSettingsPill(); requestAnimationFrame(placeSettingsPill); } catch (_) {}
  };
  tabs.forEach((tab) => {
    tab.addEventListener('click', () => {
      if (!tab.classList.contains('is-active')) show(tab.dataset.settingsTab);
    });
  });
  const initial = tabs.find((t) => t.classList.contains('is-active')) || tabs[0];
  show(initial.dataset.settingsTab);
}

/* ================= game files migration ================= */
function bindMigration() {
  const destEl = $('#migrateDest');
  if (!destEl) return;
  $('#btnMigrateChoose').onclick = async () => {
    try {
      const r = await window.ws.app.chooseDataRoot();
      if (r && !r.canceled && r.path) destEl.value = r.path;
    } catch (_) {
      toast('Could not open the folder picker', 'bad');
    }
  };
  $('#btnMigrateStart').onclick = migrateGameFiles;
  $('#btnMigrateCancel').onclick = async () => {
    const label = $('#migrateLabel');
    if (label) label.textContent = 'Cancelling…';
    try { await window.ws.app.cancelMigration(); } catch (_) {}
  };
}

function migrateLog(line, kind) {
  const box = $('#migrateLog');
  if (!box) return;
  const d = document.createElement('div');
  d.textContent = line;
  if (kind) d.className = kind;
  box.appendChild(d);
  box.scrollTop = box.scrollHeight;
}

function onMigrateProgress(p) {
  if (!p) return;
  if (p.phase === 'log') {
    migrateLog(p.file, p.kind === 'warn' ? 'warn' : p.kind === 'sys' ? 'sys' : '');
    return;
  }
  if (p.phase !== 'migrate') return;
  const label = $('#migrateLabel');
  if (label) {
    label.textContent = p.note === 'scanning' ? 'Scanning files…'
      : p.note === 'verifying' ? 'Verifying the copy…'
      : 'Copying game files…';
  }
  const count = $('#migrateCount');
  if (count) count.textContent = p.total ? fmtBytes(p.current || 0) + ' / ' + fmtBytes(p.total) : (p.file || '');
  const bar = $('#migrateBar');
  if (bar) bar.style.width = p.total ? Math.round(((p.current || 0) / p.total) * 100) + '%' : '6%';
}

async function migrateGameFiles() {
  const dest = String(($('#migrateDest') && $('#migrateDest').value) || '').trim();
  if (!dest) return toast('Choose an empty destination folder first', 'bad');
  const question = 'Move all game files to:\n\n' + dest +
    '\n\nEvery file is copied and verified first. After that, the old folder is deleted completely.' +
    '\n\nClose Minecraft and stop all servers first. Continue?';
  if (!await window.tcConfirm(question)) return;
  const start = $('#btnMigrateStart');
  const choose = $('#btnMigrateChoose');
  const cancel = $('#btnMigrateCancel');
  start.disabled = true;
  choose.disabled = true;
  cancel.hidden = false;
  cancel.disabled = false;
  $('#migrateProgress').hidden = false;
  $('#migrateLabel').textContent = 'Scanning files…';
  $('#migrateCount').textContent = '';
  $('#migrateBar').style.width = '4%';
  $('#migrateLog').innerHTML = '';
  try {
    const r = await window.ws.app.migrateDataRoot({ dest });
    if (r && r.cancelled) {
      $('#migrateLabel').textContent = 'Migration cancelled.';
      toast('Migration cancelled', 'bad');
      return;
    }
    if (!r || !r.ok) throw new Error((r && r.error) || 'Migration failed.');
    $('#migrateBar').style.width = '100%';
    $('#migrateLabel').textContent = 'Migration complete';
    migrateLog('Copied ' + fmtBytes(r.bytes) + ' in ' + r.files + ' files.', 'sys');
    migrateLog('New data folder: ' + r.root, 'sys');
    if (r.oldRemoved) migrateLog('Old folder deleted completely.', 'sys');
    else migrateLog('Old folder is still locked; deletion will be retried on the next launch.', 'warn');
    toast('Game files migrated — reloading…', 'ok', 3500);
    setTimeout(() => { try { location.reload(); } catch (_) {} }, 1000);
  } catch (err) {
    $('#migrateLabel').textContent = 'Migration failed.';
    migrateLog((err && err.message) || 'Migration failed.', 'warn');
    toast('Migration failed: ' + String((err && err.message) || err).slice(0, 90), 'bad', 6000);
  } finally {
    start.disabled = false;
    choose.disabled = false;
    cancel.hidden = true;
  }
}

/* ================= first-run setup ================= */
const SETUP_STEPS = ['welcome', 'language', 'folder', 'account', 'privacy'];
const SETUP_LANGUAGES = [
  { code: 'en_us', name: 'English' },
  { code: 'es_es', name: 'Español' },
  { code: 'fr_fr', name: 'Français' },
  { code: 'de_de', name: 'Deutsch' },
  { code: 'it_it', name: 'Italiano' },
  { code: 'pt_br', name: 'Português (Brasil)' },
  { code: 'pt_pt', name: 'Português (Portugal)' },
  { code: 'nl_nl', name: 'Nederlands' },
  { code: 'pl_pl', name: 'Polski' },
  { code: 'ru_ru', name: 'Русский' },
  { code: 'uk_ua', name: 'Українська' },
  { code: 'tr_tr', name: 'Türkçe' },
  { code: 'zh_cn', name: '简体中文' },
  { code: 'zh_tw', name: '繁體中文' },
  { code: 'ja_jp', name: '日本語' },
  { code: 'ko_kr', name: '한국어' },
  { code: 'ar_sa', name: 'العربية' },
  { code: 'he_il', name: 'עברית' },
  { code: 'hi_in', name: 'हिन्दी' },
  { code: 'bn_bd', name: 'বাংলা' },
  { code: 'ur_pk', name: 'اردو' },
  { code: 'fa_ir', name: 'فارسی' },
  { code: 'th_th', name: 'ไทย' },
  { code: 'vi_vn', name: 'Tiếng Việt' },
  { code: 'id_id', name: 'Bahasa Indonesia' },
  { code: 'ms_my', name: 'Bahasa Melayu' },
  { code: 'fil_ph', name: 'Filipino' },
  { code: 'sv_se', name: 'Svenska' },
  { code: 'nb_no', name: 'Norsk Bokmål' },
  { code: 'da_dk', name: 'Dansk' },
  { code: 'fi_fi', name: 'Suomi' },
  { code: 'cs_cz', name: 'Čeština' },
  { code: 'sk_sk', name: 'Slovenčina' },
  { code: 'hu_hu', name: 'Magyar' },
  { code: 'ro_ro', name: 'Română' },
  { code: 'bg_bg', name: 'Български' },
  { code: 'hr_hr', name: 'Hrvatski' },
  { code: 'sr_sp', name: 'Српски' },
  { code: 'sl_si', name: 'Slovenščina' },
  { code: 'lt_lt', name: 'Lietuvių' },
  { code: 'lv_lv', name: 'Latviešu' },
  { code: 'et_ee', name: 'Eesti' },
  { code: 'el_gr', name: 'Ελληνικά' },
  { code: 'ka_ge', name: 'ქართული' },
  { code: 'hy_am', name: 'Հայերեն' },
  { code: 'az_az', name: 'Azərbaycanca' },
  { code: 'kk_kz', name: 'Қазақша' },
  { code: 'uz_uz', name: 'Oʻzbekcha' },
  { code: 'af_za', name: 'Afrikaans' },
  { code: 'zu_za', name: 'isiZulu' },
  { code: 'ca_es', name: 'Català' },
  { code: 'eu_es', name: 'Euskara' },
  { code: 'gl_es', name: 'Galego' },
  { code: 'cy_gb', name: 'Cymraeg' },
  { code: 'ga_ie', name: 'Gaeilge' },
  { code: 'is_is', name: 'Íslenska' },
  { code: 'mt_mt', name: 'Malti' },
  { code: 'sq_al', name: 'Shqip' },
  { code: 'mk_mk', name: 'Македонски' }
];
state.setup = state.setup || { step: 0, language: 'en_us', folder: '' };
state.setupLangSelect = null;

function setupAccountTab(tab) {
  $$('#setupAcctTabs .acct-tab').forEach((b) => b.classList.toggle('is-active', b.dataset.setupAtab === tab));
  $$('#setupOverlay .setup-acct-pane').forEach((p) => { p.hidden = p.dataset.setupApane !== tab; });
}

function setupRefreshAccount() {
  const el = $('#setupAccountStatus');
  if (!el) return;
  if (state.session) {
    el.textContent = 'Signed in as ' + state.session.name + ' · ' + modeLabel(state.session.mode);
    el.className = 'setup-status ok';
  } else {
    el.textContent = 'No account selected.';
    el.className = 'setup-status';
  }
}

function setupLangSelectInit() {
  if (state.setupLangSelect) return;
  state.setupLangSelect = new FancySelect($('#setupLangWrap'), {
    searchable: true,
    placeholder: 'Choose a language…',
    onChange: (v) => { state.setup.language = v || 'en_us'; },
  });
  state.setupLangSelect.setItems(SETUP_LANGUAGES.map((l) => ({ value: l.code, label: l.name, sub: l.code })));
  let pick = 'en_us';
  try {
    const nav = String(navigator.language || '').toLowerCase().replace('-', '_');
    const base = nav.split('_')[0];
    const hit = SETUP_LANGUAGES.find((l) => l.code === nav) || SETUP_LANGUAGES.find((l) => l.code.split('_')[0] === base);
    if (hit) pick = hit.code;
  } catch (_) {}
  if (state.config && SETUP_LANGUAGES.some((l) => l.code === state.config.language)) pick = state.config.language;
  state.setup.language = pick;
  state.setupLangSelect.setValue(pick);
}

function openSetupWizard() {
  const overlay = $('#setupOverlay');
  if (!overlay) return;
  state.setup.step = 0;
  state.setup.folder = state.dataRoot || '';
  setupLangSelectInit();
  const pathEl = $('#setupFolderPath');
  if (pathEl) pathEl.textContent = state.setup.folder || 'Default folder';
  const nameInput = $('#setupOfflineName');
  if (nameInput && state.session && !nameInput.value) nameInput.value = state.session.name || '';
  setupAccountTab('offline');
  setupRefreshAccount();
  const privacy = $('#setupPrivacy');
  if (privacy) privacy.checked = false;
  const hint = $('#setupFootHint');
  if (hint) hint.textContent = '';
  paintSetupStep(0);
  $('#signinOverlay').classList.remove('open');
  overlay.classList.add('open');
}

function paintSetupStep(n) {
  state.setup.step = Math.max(0, Math.min(SETUP_STEPS.length - 1, Number(n) || 0));
  const name = SETUP_STEPS[state.setup.step];
  $$('#setupOverlay .setup-step').forEach((s) => {
    const on = s.dataset.setupStep === name;
    s.hidden = !on;
    s.classList.toggle('is-active', on);
  });
  $$('#setupSteps span').forEach((d) => {
    const idx = SETUP_STEPS.indexOf(d.dataset.setupDot);
    d.classList.toggle('is-active', idx === state.setup.step);
    d.classList.toggle('is-done', idx < state.setup.step);
  });
  const foot = $('#setupFoot');
  if (foot) foot.hidden = state.setup.step === 0;
  const back = $('#setupBack');
  if (back) back.hidden = state.setup.step <= 1;
  const next = $('#setupNext');
  if (next) next.textContent = state.setup.step === 4 ? 'Finish setup' : 'Next';
  const hint = $('#setupFootHint');
  if (hint) hint.textContent = '';
  if (state.setup.step === 1 && state.setupLangSelect) state.setupLangSelect.setValue(state.setup.language);
  if (state.setup.step === 2) {
    const pathEl = $('#setupFolderPath');
    if (pathEl) pathEl.textContent = state.setup.folder || 'Default folder';
  }
  if (state.setup.step === 3) setupRefreshAccount();
}

function setupSetSession(raw) {
  const s = normSession(raw);
  if (!s) throw new Error('Sign-in failed.');
  state.session = s;
  refreshUserChip();
  renderAccountMenu();
  setupRefreshAccount();
  return s;
}

async function setupOffline() {
  const input = $('#setupOfflineName');
  const name = input ? input.value.trim() : '';
  const status = $('#setupAccountStatus');
  if (!/^[a-zA-Z0-9_.]{1,16}$/.test(name)) {
    if (status) { status.textContent = 'Use 1–16 letters, numbers, _ or .'; status.className = 'setup-status bad'; }
    return;
  }
  if (status) { status.textContent = 'Signing in…'; status.className = 'setup-status'; }
  try {
    setupSetSession(await window.ws.auth.offline(name));
  } catch (err) {
    if (status) { status.textContent = (err && err.message) || 'Sign-in failed.'; status.className = 'setup-status bad'; }
  }
}

async function setupElyby() {
  const id = $('#setupElyUser').value.trim();
  const pw = $('#setupElyPass').value;
  const status = $('#setupAccountStatus');
  if (!id || !pw) {
    if (status) { status.textContent = 'Enter your Ely.by email and password.'; status.className = 'setup-status bad'; }
    return;
  }
  if (status) { status.textContent = 'Signing in to Ely.by…'; status.className = 'setup-status'; }
  try {
    const raw = await window.ws.auth.elybyPassword(id, pw);
    if (raw && raw.error) throw new Error(raw.error);
    setupSetSession(raw);
    $('#setupElyPass').value = '';
  } catch (err) {
    if (status) { status.textContent = (err && err.message) || 'Ely.by sign-in failed.'; status.className = 'setup-status bad'; }
  }
}

async function setupMicrosoft() {
  const btn = $('#btnSetupMs');
  const status = $('#setupAccountStatus');
  if (btn) btn.disabled = true;
  if (status) { status.textContent = 'Opening Microsoft sign-in…'; status.className = 'setup-status'; }
  try {
    const raw = await window.ws.auth.msStart();
    if (raw && raw.error) throw new Error(raw.error);
    setupSetSession(raw);
  } catch (err) {
    if (status) { status.textContent = (err && err.message) || 'Microsoft sign-in failed.'; status.className = 'setup-status bad'; }
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function finishSetup() {
  const privacy = $('#setupPrivacy');
  const hint = $('#setupFootHint');
  if (!privacy || !privacy.checked) {
    if (hint) hint.textContent = 'Accept the privacy notes to finish.';
    return;
  }
  if (!state.session) {
    if (hint) hint.textContent = 'Choose an account to continue.';
    return;
  }
  const next = $('#setupNext');
  if (next) next.disabled = true;
  try {
    let dataRoot = state.dataRoot || '';
    if (state.setup.folder && state.setup.folder !== state.dataRoot) {
      const r = await window.ws.app.useDataRoot(state.setup.folder);
      if (!r || !r.ok) throw new Error((r && r.error) || 'Could not use that folder.');
      dataRoot = r.root;
      state.dataRoot = dataRoot;
    }
    state.config = Object.assign({}, state.config, {
      dataRoot,
      setupComplete: true,
      language: state.setup.language || 'en_us',
      privacyAcceptedAt: Date.now(),
    });
    await window.ws.auth.configSave(state.config);
    $('#setupOverlay').classList.remove('open');
    try { hideBootScreen(); } catch (_) {}
    toast('Setup complete — welcome to Tree Client');
    setTimeout(() => { try { location.reload(); } catch (_) {} }, 700);
  } catch (err) {
    if (hint) hint.textContent = (err && err.message) || 'Could not finish setup.';
    if (next) next.disabled = false;
  }
}

async function setupNext() {
  const hint = $('#setupFootHint');
  if (hint) hint.textContent = '';
  if (state.setup.step === 1) {
    if (!state.setup.language) state.setup.language = 'en_us';
    return paintSetupStep(2);
  }
  if (state.setup.step === 2) return paintSetupStep(3);
  if (state.setup.step === 3) {
    if (!state.session) {
      if (hint) hint.textContent = 'Choose an account to continue.';
      return;
    }
    return paintSetupStep(4);
  }
  if (state.setup.step === 4) return finishSetup();
}

function bindSetup() {
  const overlay = $('#setupOverlay');
  if (!overlay || overlay.dataset.bound) return;
  overlay.dataset.bound = '1';
  $('#setupWelcomeContinue').onclick = () => paintSetupStep(1);
  $('#setupNext').onclick = setupNext;
  $('#setupBack').onclick = () => paintSetupStep(state.setup.step - 1);
  $('#setupQuit').onclick = () => { try { window.ws.app.winClose(); } catch (_) {} };
  /* Step dots are navigable: jump back to any step already reached. */
  $$('#setupSteps span').forEach((d) => {
    d.addEventListener('click', () => {
      const idx = SETUP_STEPS.indexOf(d.dataset.setupDot);
      if (idx >= 0 && idx <= (state.setup.step || 0)) paintSetupStep(idx);
    });
  });
  $$('#setupAcctTabs .acct-tab').forEach((b) => b.addEventListener('click', () => setupAccountTab(b.dataset.setupAtab)));
  $('#btnSetupOffline').onclick = setupOffline;
  $('#btnSetupElyby').onclick = setupElyby;
  $('#btnSetupMs').onclick = setupMicrosoft;
  $('#setupOfflineName').addEventListener('keydown', (e) => { if (e.key === 'Enter') setupOffline(); });
  $('#setupChooseFolder').onclick = async () => {
    try {
      const r = await window.ws.app.chooseDataRoot();
      if (r && !r.canceled && r.path) {
        state.setup.folder = r.path;
        const p = $('#setupFolderPath');
        if (p) p.textContent = r.path;
        const h = $('#setupFolderHint');
        if (h) h.textContent = '';
      }
    } catch (_) {
      toast('Could not open the folder picker', 'bad');
    }
  };
  $('#setupDefaultFolder').onclick = () => {
    state.setup.folder = state.dataRoot || '';
    const p = $('#setupFolderPath');
    if (p) p.textContent = state.setup.folder || 'Default folder';
  };
  $('#setupPrivacy').addEventListener('change', () => {
    const hint = $('#setupFootHint');
    if (hint) hint.textContent = '';
  });
}

function bindSettings() {
  $('#btnBrowseJava').onclick = async () => {
    const r = await window.ws.mc.chooseJava();
    if (!r.canceled && r.path) {
      $('#javaPathInput').value = r.path;
      saveSettings({ javaPath: r.path });
      if (state.javaSelect) state.javaSelect.setValue('');
      updateJavaHint();
    }
  };
  $('#btnDetectJava').onclick = async () => {
    $('#javaHint').textContent = 'Detecting…';
    await window.ws.mc.detectJava($('#javaPathInput').value.trim()).catch(() => null);
    const list = await loadJavaList();
    if (list.length) toast(list.length + ' Java runtime(s) found');
    else { $('#javaHint').textContent = 'No Java found — leave empty and Tree Client will download one automatically.'; }
  };
  $('#javaPathInput').addEventListener('change', (e) => {
    saveSettings({ javaPath: e.target.value.trim() });
    if (state.javaSelect) state.javaSelect.setValue('');
    updateJavaHint();
  });
  $('#memInput').addEventListener('input', (e) => syncMemUI(e.target.value));
  $('#memSlider').addEventListener('input', (e) => syncMemUI(e.target.value));
  $('#jvmArgsInput').addEventListener('change', (e) => saveSettings({ jvmArgs: e.target.value }));
  $('#autoUpdateList').addEventListener('click', (e) => {
    const row = e.target.closest('.opt-item');
    if (!row) return;
    saveSettings({ autoUpdateMods: row.dataset.value === 'always' ? 'always' : 'ask' });
  });
  $('#btnOpenData').onclick = () => window.ws.app.openData();
  bindResetAll();
  $('#discordEnabled').addEventListener('change', async (e) => {
    const on = !!e.target.checked;
    saveSettings({ discordEnabled: on });
    try {
      const r = await window.ws.discord.save({ enabled: on });
      refreshDiscordHint(r && r.status);
      toast(on ? 'Discord Rich Presence enabled' : 'Discord Rich Presence disabled');
    } catch (_) {
      toast('Discord settings saved');
    }
  });
  $('#btnSaveMs').onclick = () => { saveSettings({ msClientId: $('#msClientId').value.trim() }); toast('Microsoft client ID saved'); };
  $('#btnManageMs').onclick = () => openAccountOverlay('microsoft');
  $('#btnClearLog').onclick = () => {
    state.logBuffer.length = 0;
    state.logSeq = 0;
    state.logPending.length = 0;
    $('#console').innerHTML = '<div class="console-empty">Log cleared.</div>';
  };
  $('#btnCopyLog').onclick = async () => {
    // copy from the buffer (full recent history, honors the active filter),
    // not just the 800-node DOM window
    const f = state.logFilter || 'all';
    const text = state.logBuffer.filter((e) => f === 'all' || e.lf === f).map((e) => (e.n ? '[' + e.n + '] ' : '') + e.line).join('\n');
    if (!text.trim()) return toast('Nothing to copy', 'bad');
    try {
      await window.ws.app.copy(text);
      toast('Log copied (' + text.split('\n').length + ' lines)');
    } catch (_) {
      toast('Could not copy', 'bad');
    }
  };
}

/* two-step factory reset: arm, then confirm within 6 seconds */
let resetArmedTimer = null;
function bindResetAll() {
  const btn = $('#btnResetAll');
  if (!btn || btn.dataset.bound) return;
  btn.dataset.bound = '1';
  btn.onclick = async () => {
    if (!btn.classList.contains('armed')) {
      btn.classList.add('armed');
      btn.textContent = 'Click again to confirm';
      $('#resetHint').textContent = 'This wipes every account, instance, world, mod and setting.';
      clearTimeout(resetArmedTimer);
      resetArmedTimer = setTimeout(() => {
        btn.classList.remove('armed');
        btn.textContent = 'Delete all data';
        $('#resetHint').textContent = '';
      }, 6000);
      return;
    }
    clearTimeout(resetArmedTimer);
    btn.classList.remove('armed');
    btn.disabled = true;
    btn.textContent = 'Deleting…';
    $('#resetHint').textContent = 'Wiping all launcher data…';
    try {
      await window.ws.app.resetAllData();
    } catch (_) {}
    location.reload();
  };
}

async function refreshDiscordHint(st) {
  const el = $('#discordHint');
  if (!el) return;
  try {
    st = st || await window.ws.discord.status();
  } catch (_) { st = null; }
  if (!st) { el.textContent = ''; return; }
  if (!st.lib) { el.textContent = 'Discord library missing.'; return; }
  if (!st.enabled) { el.textContent = 'Disabled.'; return; }
  el.innerHTML = st.connected ? '<b>Connected to Discord.</b>' : 'Connecting… (open the Discord desktop app)';
}

/* ================= content panel ================= */
/* Update-check results survive Content re-opens (30 min TTL) so the
   Downloaded tab doesn't re-resolve every mod over the network each time.
   Project blurbs and jar artwork survive too: they belong to the file, not
   to this visit, and re-asking Modrinth or re-reading 120 jars on every
   open is exactly what made the tab feel late. */
state.dlUpdatesCache = null;
state.dlBriefs = state.dlBriefs || {}; // slug -> { title, icon, author }
state.dlIcons = state.dlIcons || {};   // instanceId|filename -> data URL
function resetDlState() {
  state.dl = {
    filter: 'all', items: [], updates: {},
    briefs: state.dlBriefs, icons: state.dlIcons,
    token: ((state.dl && state.dl.token) || 0) + 1,
  };
}
state.dl = { filter: 'all', items: [], briefs: state.dlBriefs, icons: state.dlIcons, updates: {}, token: 0 };

function bindContent() {
  $('#btnCloseContent').onclick = () => { $('#contentOverlay').classList.remove('open'); };
  $('#contentOverlay').addEventListener('click', (e) => { if (e.target === $('#contentOverlay')) $('#contentOverlay').classList.remove('open'); });
  $$('#contentTabs .ctab').forEach((tab) => {
    tab.addEventListener('click', () => switchContentTab(tab.dataset.type));
  });
  $('#contentSearch').addEventListener('input', debounce(() => {
    state.content.query = $('#contentSearch').value.trim();
    if (state.content.type === 'downloaded') { paintDownloaded(); return; }
    state.content.offset = 0;
    searchContent();
  }, 450));
  $('#btnMoreResults').onclick = () => { state.content.offset += 24; searchContent(); };
  $('#contentSourceRow').addEventListener('click', (e) => {
    const chip = e.target.closest('.chip');
    if (!chip) return;
    state.content.source = 'modrinth';
    $$('#contentSourceRow .chip').forEach((x) => x.classList.toggle('is-active', x === chip));
    paintContentSource();
    state.content.offset = 0;
    searchContent();
  });
  $('#btnContentOpenFolder').onclick = () => {
    if (!state.content.instance) return;
    toast('Opening folder…');
    const p = state.content.type === 'downloaded'
      ? window.ws.inst.open(state.content.instance.id)
      : window.ws.content.openFolder({ instanceId: state.content.instance.id, type: state.content.type, source: state.content.source });
    try {
      Promise.resolve(p).then((r) => { if (r && r.ok === false) toast('Could not open folder', 'bad'); }).catch(() => {});
    } catch (_) {}
  };
  $$('#dlFilterChips .chip').forEach((c) => c.addEventListener('click', () => {
    state.dl.filter = c.dataset.filter;
    $$('#dlFilterChips .chip').forEach((x) => x.classList.toggle('is-active', x === c));
    paintDownloaded();
    // the Updates tab must reflect fresh releases, not the 30-min cache:
    // re-check in the background and repaint on arrival
    if (c.dataset.filter === 'updates') {
      const tok = state.dl.token;
      refreshDlUpdates(true).then(() => { if (tok === state.dl.token) paintDownloaded(); });
    }
  }));
  $('#btnDlRefresh').onclick = () => renderDownloaded(true);
}

async function openContent(inst) {
  state.content.instance = inst;
  // Vanilla has no mod loader: only texture packs (+ downloaded) apply.
  const isVanilla = (inst.loader || 'vanilla') === 'vanilla';
  state.content.type = isVanilla ? 'texture' : 'mods';
  state.content.source = 'modrinth';
  state.content.query = '';
  state.content.offset = 0;
  state.content.installed = new Set();
  state.content.projectSlugs = {};
  state.content.lastHits = [];
  state.content.token = (state.content.token || 0) + 1;
  resetDlState();
  $$('#contentSourceRow .chip').forEach((x) => x.classList.toggle('is-active', x.dataset.source === 'modrinth'));
  paintContentSource();
  $$('#dlFilterChips .chip').forEach((x) => x.classList.toggle('is-active', x.dataset.filter === 'all'));
  $('#contentInstName').textContent = inst.name;
  $('#contentInstBadge').textContent = contentGameVersion(inst) + ' · ' + inst.loader;
  $('#contentSearch').value = '';
  $$('#contentTabs .ctab').forEach((t) => {
    const hide = isVanilla && t.dataset.type !== 'texture' && t.dataset.type !== 'downloaded';
    t.style.display = hide ? 'none' : '';
    t.classList.toggle('is-active', t.dataset.type === state.content.type);
  });
  $('#dlTools').hidden = true;
  $('#dlDrawer').hidden = true;
  paintContentSkeletons(8);
  $('#contentOverlay').classList.add('open');
  // Load search + installed-state in parallel so results paint as fast as
  // the network allows instead of waiting for local hashing first.
  const myToken = state.content.token;
  searchContent();
  refreshContentInstalled().then(() => {
    if (myToken !== state.content.token) return;
    repaintInstalledStates();
  });
}

/* Instant skeleton rows so the grid never sits on a blank loader. */
function paintContentSkeletons(n) {
  const grid = $('#contentGrid');
  if (!grid) return;
  grid.innerHTML = '';
  const frag = document.createDocumentFragment();
  for (let i = 0; i < (n || 8); i++) {
    const d = document.createElement('div');
    d.className = 'ct-row';
    d.innerHTML =
      '<div class="ct-icon sk"></div>' +
      '<div class="ct-row-main"><div class="sk sk-line"></div><div class="sk sk-row-sub"></div></div>' +
      '<div class="ct-row-side"><span class="sk sk-pillbtn"></span></div>';
    frag.appendChild(d);
  }
  grid.appendChild(frag);
}
/* Warm the search cache after boot idles so opening Content feels instant.
   One cheap request for the first modded instance's default Mods view —
   never blocks boot, never repeats. */
let contentPrefetched = false;
function prefetchContent() {
  try {
    if (contentPrefetched) return;
    const inst = (state.instances || [])[0];
    if (!inst) { setTimeout(prefetchContent, 10000); return; } // boot still loading → retry once later
    if ((inst.loader || 'vanilla') === 'vanilla') return;
    try {
      if (state.online === false) return;
    } catch (_) {}
    contentPrefetched = true;
    state.content.searchCache = state.content.searchCache || new Map();
    const gv = contentGameVersion(inst);
    const key = ['modrinth', 'mods', gv, inst.loader, '', 0].join('|');
    if (state.content.searchCache.has(key)) return;
    window.ws.content.search({
      source: 'modrinth', type: 'mods', gameVersion: gv, loader: inst.loader, query: '', offset: 0,
    })
      .then((r) => {
        const hits = (r && r.items) || (Array.isArray(r) ? r : []);
        if (Array.isArray(hits) && hits.length) {
          if (state.content.searchCache.size > 120) state.content.searchCache.clear();
          state.content.searchCache.set(key, hits);
        }
      }).catch(() => {});
  } catch (_) {}
}
function repaintInstalledStates() {  const c = state.content;
  const grid = $('#contentGrid');
  if (!grid || !c.lastHits || !c.lastHits.length) return;
  const cards = grid.querySelectorAll('.ct-row');
  const byId = new Map((c.lastHits || []).map((h) => [String(h.id), h]));
  cards.forEach((card) => {
    const h = byId.get(String(card.dataset.project));
    if (h) markCardState(card, h);
  });
}

/* Modrinth is the only source: the Downloaded tab is this instance's own
   folders, everything else searches Modrinth. */
function paintContentSource() {
  const el = $('#contentSourceHint');
  const row = $('#contentSourceRow');
  const input = $('#contentSearch');
  const c = state.content;
  if (row) row.hidden = true;
  if (input) {
    input.placeholder = c.type === 'downloaded'
      ? 'Filter what is installed in this instance…'
      : 'Search Modrinth for this instance…';
  }
  if (el) el.textContent = '';
}

function switchContentTab(type) {
  state.content.type = type;
  paintContentSource();
  state.content.offset = 0;
  state.content.lastHits = [];
  state.content.token = (state.content.token || 0) + 1;
  $$('#contentTabs .ctab').forEach((t) => t.classList.toggle('is-active', t.dataset.type === type));
  $('#dlDrawer').hidden = true;
  if (type === 'downloaded') {
    $('#dlTools').hidden = false;
    $('#contentMore').hidden = true;
    renderDownloaded();
    return;
  }
  $('#dlTools').hidden = true;
  paintContentSkeletons(8);
  const myToken = state.content.token;
  searchContent();
  refreshContentInstalled().then(() => {
    if (myToken !== state.content.token) return;
    repaintInstalledStates();
  });
}

async function refreshContentInstalled() {
  const c = state.content;
  if (!c.instance) return;
  c.installed = new Set();
  c.installedSlugs = new Set();
  c.projectSlugs = {};
  try {
    const found = await window.ws.content.installed({ instanceId: c.instance.id, type: c.type });
    for (const filename of Object.keys(found || {})) {
      c.installed.add(filename);
      const s = found[filename];
      if (s && s.slug) {
        c.installedSlugs.add(s.slug);
        c.projectSlugs[s.slug] = s.slug;
      }
    }
  } catch (_) {
    try {
      c.installed = new Set(await window.ws.content.list({ instanceId: c.instance.id, type: c.type }));
    } catch (_) {}
  }
  // Registry fallback: hash identification can miss auto-installed pack
  // mods (offline, unknown hashes). The registry always knows their slugs,
  // so merge it to avoid showing "Install" for mods already on disk.
  try {
    const data = await window.ws.content.registry({ instanceId: c.instance.id });
    const list = ((data && data.registry) || {})[c.type] || [];
    for (const e of list) {
      if (e && e.slug) {
        c.installedSlugs.add(e.slug);
        if (e.filename) c.installed.add(e.filename);
      }
    }
  } catch (_) {}
}

async function searchContent() {
  const c = state.content;
  if (!c.instance || c.loading) return;
  c.loading = true;
  const source = c.source || 'modrinth';
  const myToken = c.token || 0;
  if (c.offset === 0) paintContentSkeletons(8);
  try {
    const gv = contentGameVersion(c.instance);
    const key = [source, c.type, gv, c.instance.loader, c.query, c.offset].join('|');
    c.searchCache = c.searchCache || new Map();
    let hits = c.searchCache.get(key);
    if (!hits) {
      const r = await window.ws.content.search({
        source: source,
        type: c.type, gameVersion: gv, loader: c.instance.loader, query: c.query, offset: c.offset,
      });
      if (r && r.ok === false) {
        $('#contentGrid').innerHTML = '<div class="content-loading">Could not reach Modrinth: ' + esc(r.error || 'no response') + '</div>';
        $('#contentMore').hidden = true;
        return;
      }
      hits = (r && r.items) || (Array.isArray(r) ? r : []);
      if (c.searchCache.size > 120) c.searchCache.clear();
      c.searchCache.set(key, hits);
    }
    if (myToken !== (c.token || 0)) return;
    c.more = hits.length === 24;
    $('#contentMore').hidden = !c.more;
    if (c.offset === 0) $('#contentGrid').innerHTML = '';
    if (!hits.length && c.offset === 0) {
      $('#contentGrid').innerHTML = '<div class="content-loading">Nothing found. Try a different search, or a loader/version that has builds.</div>';
    }
    if (c.offset === 0) c.lastHits = hits.slice();
    else c.lastHits = (c.lastHits || []).concat(hits);
    for (const h of hits) {
      c.projectSlugs[h.id] = h.slug;
      const card = renderContentCard(h);
      $('#contentGrid').appendChild(card);
      markCardState(card, h);
    }
  } catch (err) {
    if (myToken !== (c.token || 0)) return;
    $('#contentGrid').innerHTML = '<div class="content-loading">Could not reach Modrinth: ' + esc(err.message) + '</div>';
  } finally {
    c.loading = false;
  }
}

function renderContentCard(h) {
  const card = document.createElement('div');
  card.className = 'ct-row';
  card.dataset.project = h.id;
  const sub = 'by ' + h.author + ' · ' + fmtNum(h.downloads) + ' downloads' + (h.description ? ' · ' + h.description : '');
  card.innerHTML =
    (h.icon ? '<img class="ct-icon" loading="lazy" decoding="async" src="' + esc(h.icon) + '" alt="" onerror="this.style.visibility=\'hidden\'" />' : '<div class="ct-icon" aria-hidden="true"></div>') +
    '<div class="ct-row-main"><div class="ct-row-title"><span class="ct-row-name" title="' + esc(h.title) + '">' + esc(h.title) + '</span></div>' +
    '<div class="ct-row-sub" title="' + esc(sub) + '">' + esc(sub) + '</div></div>' +
    '<div class="ct-row-side"><span class="ct-state"><span class="spin"></span></span>' +
    '<button class="btn btn-tonal btn-sm" data-slug="' + esc(h.slug) + '" data-tip="Download to this instance">Install</button></div>';
  card.querySelector('[data-slug]').addEventListener('click', () => installContent(h, card));
  return card;
}

function markCardState(card, h) {
  const c = state.content;
  const btn = card.querySelector('[data-slug]');
  const spin = card.querySelector('.ct-state');
  if (!btn) return;
  if (isSlugInstalled(h)) {
    spin.classList.remove('show');
    btn.textContent = 'Installed';
    btn.disabled = true;
    btn.classList.add('is-installed');
  } else if (!spin.classList.contains('show')) {
    // file deleted by hand (or never installed): offer Install again
    btn.textContent = 'Install';
    btn.disabled = false;
    btn.classList.remove('is-installed');
  }
}
function isSlugInstalled(h) {
  const c = state.content;
  if (!h) return false;
  const slug = String(h.slug || '').toLowerCase();
  const pid = String(h.id || '').toLowerCase();
  if (c.installedSlugs) {
    for (const s of c.installedSlugs) {
      const ls = String(s || '').toLowerCase();
      if ((slug && ls === slug) || (pid && ls === pid)) return true;
    }
    // project id -> slug mapping recorded during search
    try {
      const mapped = c.projectSlugs && (c.projectSlugs[h.id] || c.projectSlugs[h.slug]);
      if (mapped && c.installedSlugs.has(mapped)) return true;
    } catch (_) {}
  }
  if (c.installed.has(h.slug) || c.installed.has(h.id)) return true;
  return false;
}

async function installContent(h, card) {
  const c = state.content;
  if (!c.instance) return;
  const btn = card.querySelector('[data-slug]');
  const spin = card.querySelector('.ct-state');
  btn.disabled = true;
  btn.textContent = '…';
  spin.classList.add('show');
  beginDlDrawer();
  try {
    const res = await window.ws.content.install({
      instanceId: c.instance.id,
      source: c.source || 'modrinth',
      type: c.type,
      project: h,
      gameVersion: contentGameVersion(c.instance),
      loader: c.instance.loader,
    });
    if (!res.ok) throw new Error(res.error);
    const files = res.files || [];
    for (const f of files) addDlLine((f.root ? '· dep of ' + f.root + ' — ' : '') + f.name, f.root ? 'dep' : 'done');
    c.installed.add(h.slug);
    c.installed.add(h.id);
    if (c.installedSlugs) { c.installedSlugs.add(h.slug); c.installedSlugs.add(h.id); }
    // every dependency landed on disk too: remember them all, or their rows
    // keep offering Install for files already downloaded
    for (const f of files) {
      if (f.name) c.installed.add(f.name);
      if (f.slug && c.installedSlugs) c.installedSlugs.add(f.slug);
    }
    toast('Installed ' + h.title + (res.deps && res.deps.length ? ' (+' + res.deps.length + ' deps)' : ''), 'ok', 3600);
  } catch (err) {
    addDlLine('failed: ' + err.message, 'warn');
    toast((err.message || 'Install failed').slice(0, 100), 'bad', 4600);
  } finally {
    spin.classList.remove('show');
    btn.disabled = false;
    const done = state.content.installed.has(h.slug) || state.content.installed.has(h.id);
    btn.textContent = done ? 'Installed' : 'Install';
    btn.disabled = done;
    btn.classList.toggle('is-installed', done);
    finishDlDrawer();
    // repaint every visible row (dependency rows included), not just this card
    repaintInstalledStates();
  }
}

/* ================= downloaded manager ================= */
const DL_TYPE_LABEL = { mods: 'Mod', texture: 'Texture Pack', shader: 'Shader', datapack: 'Data Pack' };

async function renderDownloaded(force) {
  const c = state.content;
  if (!c.instance) return;
  const myToken = (state.dl.token = (state.dl.token || 0) + 1);
  $('#contentGrid').innerHTML = '<div class="content-loading">Scanning instance…</div>';
  $('#contentMore').hidden = true;
  // Paint the fast local registry first so the list appears instantly,
  // then hash-identify in the background to pick up manually added jars.
  const paintFromData = (data) => {
    const items = [];
    for (const t of ['mods', 'texture', 'shader', 'datapack']) {
      const seen = new Set();
      for (const e of ((data.registry || {})[t] || [])) {
        items.push({ type: t, external: false, slug: e.slug || '', title: e.title || '', filename: e.filename, version_number: e.version_number || '' });
        seen.add(e.filename);
      }
      for (const f of ((data.disk || {})[t] || [])) {
        if (!seen.has(f)) items.push({ type: t, external: true, slug: '', title: '', filename: f, version_number: '' });
      }
    }
    state.dl.items = items;
    paintDownloaded(); // instant — enrich below without blocking
  };
  let data = { registry: {}, disk: {} };
  try {
    data = await window.ws.content.registry({ instanceId: c.instance.id });
  } catch (_) {}
  if (myToken !== state.dl.token) return;
  paintFromData(data);
  // One repaint per enrichment round, and only when something actually
  // arrived — rebuilding 120 rows for an empty response is wasted frames.
  const enrich = () => Promise.all([fillDlBriefs(), fillDlIcons()]).then(([b, i]) => {
    if (myToken !== state.dl.token) return 0;
    if (b || i) paintDownloaded();
    return (b || 0) + (i || 0);
  });
  enrich();
  refreshDlUpdates(force).then(() => { if (myToken === state.dl.token) paintDownloaded(); });
  // Background hash-identification for manually added jars; re-paint only
  // if the registry gained new entries.
  Promise.all(['mods', 'texture', 'shader', 'datapack'].map((t) =>
    window.ws.content.installed({ instanceId: c.instance.id, type: t }).catch(() => null)
  )).then(async () => {
    if (myToken !== state.dl.token) return;
    try {
      const fresh = await window.ws.content.registry({ instanceId: c.instance.id });
      if (myToken !== state.dl.token) return;
      const before = JSON.stringify((data.registry || {}));
      paintFromData(fresh);
      data = fresh;
      if (JSON.stringify(fresh.registry || {}) !== before) enrich();
    } catch (_) {}
  });
}

/* Embedded artwork for hand-made files (Tree Client jar, custom packs):
   only requested for items Modrinth gave no icon for. Returns how many new
   pictures landed, so the caller knows whether a repaint buys anything. */
async function fillDlIcons() {
  const c = state.content;
  if (!c.instance) return 0;
  state.dl.icons = state.dl.icons || {};
  const iid = c.instance.id;
  const need = [];
  for (const i of state.dl.items) {
    if (state.dl.icons[iid + '|' + i.filename]) continue;
    const brief = (!i.external && i.slug && state.dl.briefs[i.slug]) || null;
    if (brief && brief.icon) continue;
    need.push(i.filename);
    if (need.length >= 200) break;
  }
  if (!need.length) return 0;
  try {
    const icons = await window.ws.content.icons({ instanceId: c.instance.id, only: need });
    const keys = Object.keys(icons || {});
    for (const f of keys) state.dl.icons[iid + '|' + f] = icons[f];
    return keys.length;
  } catch (_) {
    return 0;
  }
}

async function fillDlBriefs() {
  const slugs = [...new Set(state.dl.items.filter((i) => !i.external && i.slug && !state.dl.briefs[i.slug]).map((i) => i.slug))];
  if (!slugs.length) return 0;
  try {
    const briefs = await window.ws.content.briefs({ slugs });
    const keys = Object.keys(briefs || {});
    for (const s of keys) state.dl.briefs[s] = briefs[s];
    return keys.length;
  } catch (_) {
    return 0;
  }
}

async function refreshDlUpdates(force) {
  const c = state.content;
  if (!c.instance) return;
  const cached = state.dlUpdatesCache;
  if (!force && cached && cached.instanceId === c.instance.id && (Date.now() - cached.at) < 30 * 60 * 1000) {
    state.dl.updates = cached.data;
    return;
  }
  try {
    // offline → stay instant, keep whatever we had
    if (!force && state.online === false) return;
    const data = await window.ws.content.checkUpdates({ instanceId: c.instance.id });
    state.dl.updates = data;
    state.dlUpdatesCache = { instanceId: c.instance.id, at: Date.now(), data };
  } catch (_) {}
}

function paintDownloaded() {
  const grid = $('#contentGrid');
  grid.innerHTML = '';
  const q = (state.content.query || '').toLowerCase();
  const f = state.dl.filter || 'all';
  const list = state.dl.items.filter((i) => {
    if (f === 'updates') {
      const u = (state.dl.updates[i.type] || {})[i.filename];
      if (!u || !u.hasUpdate) return false;
    } else if (f !== 'all' && i.type !== f) {
      return false;
    }
    if (q) {
      const t = ((i.title || '') + ' ' + (i.filename || '')).toLowerCase();
      if (!t.includes(q)) return false;
    }
    return true;
  });
  if (!list.length) {
    grid.innerHTML = '<div class="content-loading">' +
      (state.dl.items.length ? 'Nothing matches this filter.' : 'Nothing downloaded yet. Install something from the other tabs.') + '</div>';
    return;
  }
  for (const i of list) grid.appendChild(dlCard(i));
}

function dlCard(i) {
  const brief = (!i.external && i.slug && state.dl.briefs[i.slug]) || null;
  const base = i.filename.replace(/\.disabled$/i, '');
  const title = i.title || (brief && brief.title) || base;
  const author = (brief && brief.author) ? 'by ' + esc(brief.author) : (i.external ? 'external file' : '');
  const iid = (state.content.instance && state.content.instance.id) || '';
  const icon = (brief && brief.icon) || ((state.dl.icons || {})[iid + '|' + i.filename]) || '';
  const upd = (state.dl.updates[i.type] || {})[i.filename];
  const disabled = /\.disabled$/i.test(i.filename);
  const card = document.createElement('div');
  card.className = 'ct-row';
  let badges = '<span class="ct-badge">' + esc(DL_TYPE_LABEL[i.type] || i.type) + '</span>';
  if (i.version_number) badges += '<span class="ct-version">' + esc(i.version_number) + '</span>';
  if (disabled) badges += '<span class="ct-badge off">Disabled</span>';
  if (upd && upd.hasUpdate) badges += '<span class="ct-badge update">Update: ' + esc(upd.latest_version || '') + '</span>';
  if (i.external) badges += '<span class="ct-badge">External</span>';
  const sub = esc(base) + (i.version_number ? ' · v' + i.version_number : '') + (author ? ' · ' + author : '') + ((upd && upd.hasUpdate) ? ' · update to ' + (upd.latest_version || 'latest') + ' available' : '');
  card.innerHTML =
    (icon ? '<img class="ct-icon" loading="lazy" decoding="async" src="' + esc(icon) + '" alt="" onerror="this.style.visibility=\'hidden\'" />' : '<div class="ct-icon" aria-hidden="true"></div>') +
    '<div class="ct-row-main"><div class="ct-row-title"><span class="ct-row-name" title="' + esc(title) + '">' + esc(title) + '</span>' +
    '<span class="ct-badges inline">' + badges + '</span></div>' +
    '<div class="ct-row-sub" title="' + esc(base) + '">' + sub + '</div></div>' +
    '<div class="ct-row-side">' +
    (upd && upd.hasUpdate ? '<button class="btn btn-filled btn-sm" data-act="update" data-tip="Update to ' + esc(upd.latest_version || 'latest') + '">Update</button>' : '') +
    '<button class="btn btn-tonal btn-sm" data-act="toggle" data-tip="' + (disabled ? 'Enable this file' : 'Disable without deleting') + '">' + (disabled ? 'Enable' : 'Disable') + '</button>' +
    '<button class="btn btn-tonal btn-sm danger" data-act="delete" data-tip="Delete this file">Delete</button>' +
    '</div>';
  const btns = card.querySelectorAll('[data-act]');
  btns.forEach((b) => b.addEventListener('click', () => dlAction(i, b.dataset.act, b)));
  return card;
}

async function dlAction(i, act, btn) {
  const c = state.content;
  if (!c.instance) return;
  if (act === 'delete') {
    if (!await window.tcConfirm('Delete "' + i.filename + '" from this instance?')) return;
    btn.disabled = true;
    const r = await window.ws.content.removeMod({ instanceId: c.instance.id, type: i.type, filename: i.filename });
    if (!r.ok) { toast('Delete failed: ' + r.error, 'bad'); btn.disabled = false; return; }
    toast('Deleted ' + i.filename);
    renderDownloaded();
    return;
  }
  if (act === 'toggle') {
    btn.disabled = true;
    const r = await window.ws.content.toggleMod({ instanceId: c.instance.id, type: i.type, filename: i.filename });
    if (!r.ok) { toast('Toggle failed: ' + r.error, 'bad'); btn.disabled = false; return; }
    toast(r.enabled ? 'Enabled ' + r.filename : 'Disabled ' + r.filename);
    renderDownloaded();
    return;
  }
  if (act === 'update') {
    btn.disabled = true;
    btn.textContent = '…';
    const r = await window.ws.content.updateMod({ instanceId: c.instance.id, type: i.type, filename: i.filename });
    if (!r.ok) { toast('Update failed: ' + (r.error || ''), 'bad'); btn.disabled = false; btn.textContent = 'Update'; return; }
    if (r.upToDate) { toast('Already up to date'); btn.disabled = false; btn.textContent = 'Update'; return; }
    toast('Updated to ' + (r.version || r.filename) + ' — old file kept in .ws-backup', 'ok', 4200);
    renderDownloaded(true);
  }
}

/* ================= player (3D skin preview + upload + apply) ================= */
state.player = { viewer: null, anim: 'idle', model: 'classic', dataUrl: '', source: '', hasCustom: false, capeUrl: '', skinFor: '', applying: false };

function playerAnimClass(name) {
  const lib = window.skinview3d || {};
  const map = {
    idle: lib.IdleAnimation,
    walk: lib.WalkingAnimation,
    run: lib.RunningAnimation,
    crouch: lib.CrouchAnimation,
  };
  return map[name] || map.idle;
}

function openPlayerPage() {
  const who = state.session ? state.session.name : 'player';
  $('#playerSub').textContent = 'Playing as ' + who + ' — upload a skin, it applies to every instance automatically.';
  refreshSkinInstList();
  const cacheKey = state.session ? (state.session.uuid || state.session.name || '') : '';
  if (state.player.skinFor === cacheKey && (state.player.dataUrl || state.player.capeUrl)) {
    // instant: reuse this session's skin, viewer already warm
    initPlayerViewer();
    applyPendingPlayerSkin();
    setPlayerSkin(state.player.dataUrl, state.player.model, state.player.source, state.player.hasCustom);
    setPlayerCape(state.player.capeUrl, state.player.capeSource || '');
    requestAnimationFrame(placeAllSegPills);
    return;
  }
  /* Paint first, build the heavy 3D viewer right after. rAF is throttled (or
     parked) while the window is minimised, so a plain timer is the fallback:
     either one gets the viewer built, and the vendor load applies the skin
     when it finally arrives. */
  const paint = () => {
    try { initPlayerViewer(); applyPendingPlayerSkin(); } catch (_) {}
  };
  try { requestAnimationFrame(() => setTimeout(paint, 24)); } catch (_) { setTimeout(paint, 24); }
  setTimeout(paint, 160);
  requestAnimationFrame(placeAllSegPills);
  loadPlayerSkin();
}

/* per-instance apply: skin + cape (custom upload, else the account's own
   Ely.by / Microsoft cape) into one chosen instance */
function refreshSkinInstList() {
  if (!state.skinInstSelect) return;
  const modded = (state.instances || []).filter((i) =>
    ['fabric', 'forge', 'neoforge', 'quilt'].includes(i.loader || ''));
  const cur = state.skinInstSelect.getValue();
  state.skinInstSelect.setItems(modded.map((i) => ({
    value: i.id,
    label: i.name,
    sub: contentGameVersion(i) + ' · ' + (i.loader || ''),
  })));
  state.skinInstSelect.setValue(modded.some((i) => i.id === cur) ? cur : (modded.length ? modded[0].id : ''));
  const hint = $('#skinApplyStatus');
  if (hint && !modded.length) hint.textContent = 'Create a modded instance first.';
  else if (hint && hint.textContent === 'Create a modded instance first.') hint.textContent = '';
}

function initPlayerViewer() {
  if (state.player.viewer) return;
  const stage = $('#playerStage');
  if (!stage) return;
  if (!window.skinview3d) {
    // three.js is fetched the first time the preview is actually asked for
    stage.innerHTML = '<div class="content-loading">Loading the 3D preview…</div>';
    ensureVendor('skinview')
      .then(() => {
        if (!state.player.viewer) initPlayerViewer();
        /* The skin fetch can finish before three.js does; without this the
           viewer appears on the first visit with nothing loaded. */
        applyPendingPlayerSkin();
      })
      .catch(() => { stage.innerHTML = '<div class="content-loading">3D preview unavailable.</div>'; });
    return;
  }
  try {
    const canvas = document.createElement('canvas');
    stage.innerHTML = '';
    stage.appendChild(canvas);
    const viewer = new window.skinview3d.SkinViewer({
      canvas,
      width: stage.clientWidth || 420,
      height: 440,
      antialias: true,
    });
    // cap DPR: full-res 3D on 4K screens melts integrated GPUs
    try {
      if (viewer.renderer && viewer.renderer.setPixelRatio) {
        viewer.renderer.setPixelRatio(Math.min(window.devicePixelRatio || 1, 2));
      }
    } catch (_) {}
    if (viewer.controls) {
      viewer.controls.enableRotate = true;
      viewer.controls.enableZoom = true;
    }
    viewer.animation = new (playerAnimClass('idle'))();
    state.player.viewer = viewer;
    if (window.ResizeObserver) {
      new ResizeObserver(() => {
        try {
          const w = stage.clientWidth || 0;
          if (w > 0) viewer.setSize(w, 440);
        } catch (_) {}
      }).observe(stage);
    }
    // a viewer built before the stage had a real width, or before the skin
    // arrived, must not stay empty
    try { applyPendingPlayerSkin(); } catch (_) {}
  } catch (err) {
    stage.innerHTML = '<div class="content-loading">3D preview unavailable.</div>';
  }
}

/* applies stored skin/cape/anim to the viewer (no-op when not ready) */
function applyPendingPlayerSkin() {
  const v = state.player.viewer;
  if (!v) return;
  try {
    if (state.player.dataUrl) {
      v.loadSkin(state.player.dataUrl, { model: state.player.model === 'slim' ? 'slim' : 'default' });
    }
  } catch (_) {}
  try {
    if (state.player.capeUrl) v.loadCape(state.player.capeUrl);
    else if (typeof v.resetCape === 'function') v.resetCape();
  } catch (_) {}
  try {
    if (playerAnimClass(state.player.anim)) v.animation = new (playerAnimClass(state.player.anim))();
  } catch (_) {}
}

function setPlayerAnim(name) {
  state.player.anim = name;
  $$('#playerAnims .chip').forEach((c) => c.classList.toggle('is-active', c.dataset.anim === name));
  placeSegPill($('#playerAnims'));
  const v = state.player.viewer;
  if (v && playerAnimClass(name)) {
    try {
      try { if (v.animation && typeof v.animation.dispose === 'function') v.animation.dispose(); } catch (_) {}
      v.animation = new (playerAnimClass(name))();
    } catch (_) {}
  }
}

function syncSkinModelChips() {
  $$('#skinModelRow .chip').forEach((c) => c.classList.toggle('is-active', c.dataset.model === state.player.model));
  placeSegPill($('#skinModelRow'));
}

/* M3 expressive segmented indicator: one pill slides/springs between chips.
   No-op while the page is hidden (offsets are 0) — re-placed on page open. */
function placeSegPill(row) {
  if (!row) return;
  const active = row.querySelector('.chip.is-active');
  const pill = row.querySelector('.seg-pill');
  if (!active || !pill) return;
  const w = active.offsetWidth;
  if (!w) return;
  pill.style.width = w + 'px';
  pill.style.transform = 'translateX(' + active.offsetLeft + 'px)';
  row.classList.add('pill-on');
}
function placeAllSegPills() {
  placeSegPill($('#playerAnims'));
  placeSegPill($('#skinModelRow'));
}
/* spring-pop the 3D stage whenever a new skin/model lands on the viewer */
function popPlayerStage() {
  const st = $('#playerStage');
  if (!st) return;
  st.classList.remove('skin-pop');
  void st.offsetWidth;
  st.classList.add('skin-pop');
}

function setPlayerCape(url, source) {
  state.player.capeUrl = url || '';
  if (source !== undefined) state.player.capeSource = source || '';
  const has = !!url;
  $('#capeSourceLine').textContent = has
    ? 'Cape equipped' + (source ? ' — ' + source : '') + ' — visible on the back.'
    : 'No cape uploaded.';
  const rm = $('#btnRemoveCape');
  if (rm) rm.hidden = !has;
  // race-proof like setPlayerSkin: cape fetch may beat viewer init
  let v = state.player.viewer;
  if (!v && url) {
    try { initPlayerViewer(); } catch (_) {}
    v = state.player.viewer;
  }
  if (!v) return;
  try {
    if (url) v.loadCape(url);
    else if (typeof v.resetCape === 'function') v.resetCape();
  } catch (_) {}
}

async function loadPlayerSkin() {
  const line = $('#skinSourceLine');
  if (line) line.textContent = 'Loading…';
  // stale-guard: ignore arrivals after an account switch
  const myKey = state.session ? (state.session.uuid || state.session.name || '') : '';
  const fresh = () => (state.session ? (state.session.uuid || state.session.name || '') : '') === myKey;
  try {
    const r = await Promise.race([
      window.ws.skin.current(),
      new Promise((_, rej) => setTimeout(() => rej(new Error('skin timeout')), 8000)),
    ]);
    if (!fresh()) return;
    if (r && r.dataUrl) {
      state.player.skinFor = myKey;
      setPlayerSkin(r.dataUrl, r.model || 'classic', r.source || 'account', !!r.hasCustom);
      setPlayerCape(r.cape || '', r.capeSource || '');
    } else {
      setPlayerSkin('', 'classic', 'none', false);
      setPlayerCape('');
      if (line) line.textContent = 'No skin found — upload one below.';
    }
  } catch (_) {
    if (!fresh()) return;
    // keep the last look instead of blanking on timeout
    if (line) line.textContent = state.player.dataUrl
      ? 'Slow network — showing your last look.'
      : 'Could not load skin — upload one below.';
  }
}

function setPlayerSkin(url, model, source, hasCustom) {
  state.player.dataUrl = url || '';
  state.player.model = model === 'slim' ? 'slim' : 'classic';
  state.player.source = source || '';
  state.player.hasCustom = !!hasCustom;
  syncSkinModelChips();
  if (url) {
    $('#skinSourceLine').innerHTML = 'Source: <b>' + esc(source || 'account') + '</b>' + (hasCustom ? '' : ' — upload your own below');
  }
  // race-proof: the skin fetch may beat viewer init — build it now, then apply
  let v = state.player.viewer;
  if (!v && url) {
    try { initPlayerViewer(); } catch (_) {}
    v = state.player.viewer;
  }
  if (v && url) {
    try {
      v.loadSkin(url, { model: state.player.model === 'slim' ? 'slim' : 'default' });
      setPlayerAnim(state.player.anim);
      popPlayerStage();
    } catch (_) {}
  }
}

function readFileAsDataURL(file) {
  return new Promise((resolve, reject) => {
    const fr = new FileReader();
    fr.onload = () => resolve(fr.result);
    fr.onerror = () => reject(new Error('Could not read file.'));
    fr.readAsDataURL(file);
  });
}

function loadImageEl(url) {
  return new Promise((resolve, reject) => {
    const img = new Image();
    img.onload = () => resolve(img);
    img.onerror = () => reject(new Error('Not an image.'));
    img.src = url;
  });
}

/* uploads apply to EVERY modded instance automatically (skin + cape ride together) */
async function applySkinToAll() {
  const modded = (state.instances || []).filter((i) => ['fabric', 'forge', 'neoforge', 'quilt'].includes(i.loader || ''));
  if (!modded.length) {
    $('#skinStatus').textContent = 'Saved. Create a modded instance and it will pick the skin up automatically.';
    return;
  }
  $('#skinStatus').textContent = 'Applying to ' + modded.length + ' instance(s)…';
  let ok = 0;
  for (const m of modded) {
    try {
      const r = await window.ws.skin.apply({ instanceId: m.id });
      if (r && r.ok) ok++;
    } catch (_) {}
  }
  if (ok) {
    $('#skinStatus').textContent = 'Applied ✓ to ' + ok + ' of ' + modded.length + ' instance(s). Launch to see it in-game.';
    toast('Skin applied to ' + ok + ' instance(s)', 'ok', 4200);
    loadInstances();
  } else {
    $('#skinStatus').textContent = '';
    toast('Could not apply to any instance', 'bad', 4600);
  }
}

function bindPlayer() {
  $$('#playerAnims .chip').forEach((c) => c.addEventListener('click', () => setPlayerAnim(c.dataset.anim)));
  $$('#skinModelRow .chip').forEach((c) => c.addEventListener('click', async () => {
    state.player.model = c.dataset.model === 'slim' ? 'slim' : 'classic';
    syncSkinModelChips();
    if (state.player.dataUrl) {
      const v = state.player.viewer;
      if (v) {
        try { v.loadSkin(state.player.dataUrl, { model: state.player.model === 'slim' ? 'slim' : 'default' }); popPlayerStage(); } catch (_) {}
      }
    }
    if (state.player.hasCustom) {
      try { await window.ws.skin.model(state.player.model); } catch (_) {}
    }
  }));
  $('#btnUploadSkin').onclick = () => $('#skinFile').click();
  $('#skinFile').addEventListener('change', async (e) => {
    const f = e.target.files && e.target.files[0];
    e.target.value = '';
    if (!f) return;
    try {
      const dataUrl = await readFileAsDataURL(f);
      if (!/^data:image\/png;base64,/.test(dataUrl)) {
        toast('Upload a PNG file', 'bad');
        return;
      }
      const img = await loadImageEl(dataUrl);
      if (!(img.width === 64 && (img.height === 64 || img.height === 32))) {
        toast('Skin must be 64×64 pixels (64×32 legacy also works)', 'bad');
        return;
      }
      const r = await window.ws.skin.upload({ dataUrl, model: state.player.model });
      if (!r.ok) throw new Error(r.error);
      toast('Skin saved — applying to all instances…');
      loadPlayerSkin();
      refreshUserAvatar();
      applySkinToAll();
    } catch (err) {
      toast((err && err.message) || 'Upload failed', 'bad');
    }
  });
  $('#btnUploadCape').onclick = () => $('#capeFile').click();
  $('#capeFile').addEventListener('change', async (e) => {
    const f = e.target.files && e.target.files[0];
    e.target.value = '';
    if (!f) return;
    try {
      const dataUrl = await readFileAsDataURL(f);
      if (!/^data:image\/png;base64,/.test(dataUrl)) {
        toast('Upload a PNG file', 'bad');
        return;
      }
      const img = await loadImageEl(dataUrl);
      if (!(img.width === 64 && img.height === 32)) {
        toast('Cape must be 64×32 pixels', 'bad');
        return;
      }
      const r = await window.ws.skin.uploadCape({ dataUrl });
      if (!r.ok) throw new Error(r.error);
      toast('Cape saved — applying to all instances…');
      setPlayerCape(dataUrl);
      applySkinToAll();
    } catch (err) {
      toast((err && err.message) || 'Cape upload failed', 'bad');
    }
  });
  $('#btnRemoveCape').onclick = async () => {
    try {
      await window.ws.skin.removeCape();
    } catch (_) {}
    setPlayerCape('');
    toast('Cape removed');
  };
  state.skinInstSelect = new FancySelect($('#skinInstWrap'), { placeholder: 'Choose instance…' });
  refreshSkinInstList();
  $('#btnApplySkinInst').onclick = async () => {
    if (state.player.applying) return;
    const id = state.skinInstSelect && state.skinInstSelect.getValue();
    if (!id) return toast('Choose an instance first', 'bad');
    state.player.applying = true;
    $('#skinApplyStatus').textContent = 'Applying skin + cape…';
    try {
      const r = await window.ws.skin.apply({ instanceId: id });
      if (!r.ok) throw new Error(r.error);
      $('#skinApplyStatus').textContent = 'Applied skin' + (r.cape ? ' + cape' : '') + ' to this instance.';
      toast('Skin applied to instance');
    } catch (err) {
      $('#skinApplyStatus').textContent = '';
      toast((err && err.message) || 'Apply failed', 'bad', 5000);
    } finally {
      state.player.applying = false;
    }
  };
  /* status lines fade through (M3 expressive) when their text changes,
     instead of snapping to the new message */
  ['skinSourceLine', 'capeSourceLine', 'skinApplyStatus', 'skinStatus'].forEach((id) => {
    const el = document.getElementById(id);
    if (!el) return;
    new MutationObserver(() => {
      el.classList.remove('swap-in');
      void el.offsetWidth;
      el.classList.add('swap-in');
    }).observe(el, { childList: true, characterData: true, subtree: true });
  });
  /* keep segmented pills glued to their chips across resizes */
  let segRz = null;
  window.addEventListener('resize', () => {
    clearTimeout(segRz);
    segRz = setTimeout(() => {
      const p = $('#page-player');
      if (p && p.classList.contains('is-active')) placeAllSegPills();
    }, 120);
  });
  requestAnimationFrame(placeAllSegPills);
}

function beginDlDrawer() {
  const d = $('#dlDrawer');
  d.hidden = false;
  $('#dlBar').style.width = '85%';
  $('#dlCount').textContent = 'downloading…';
}
function finishDlDrawer() {
  $('#dlBar').style.width = '100%';
  setTimeout(() => $('#dlDrawer').hidden = true, 1200);
  $('#dlCount').textContent = '';
}
function addDlLine(text, kind) {
  const el = document.createElement('div');
  el.textContent = text;
  if (kind) el.className = kind === 'dep' ? 'dep' : kind;
  $('#dlFiles').appendChild(el);
  $('#dlFiles').scrollTop = 99999;
}
function onContentProgress(p) {
  if (p.phase === 'log') { addDlLine(p.file, p.kind === 'warn' ? 'warn' : 'log'); return; }
  if (p.phase === 'content') {
    const note = p.note ? ' (' + p.note + ')' : '';
    addDlLine((p.file || 'file') + note, p.file.includes(':') ? 'dep' : '');
    $('#dlCount').textContent = p.file;
  }
}

/* ================= instance settings ================= */
state.editingInst = null;

function instMemSync(setInput) {
  const raw = $('#isMemory').value.trim();
  const sl = $('#isMemSlider');
  const t = state.totalMem || 16384;
  const cap = maxSafeMem();
  sl.max = String(cap);
  const gb = (t / 1024).toFixed(t % 1024 ? 1 : 0);
  const place = (val) => {
    const clamped = Math.max(1024, Math.min(cap, val));
    sl.value = String(clamped);
    sl.style.setProperty('--fill', (((clamped - 1024) / Math.max(1, cap - 1024)) * 100).toFixed(1) + '%');
  };
  if (!raw) {
    const eff = Math.max(512, Math.min(cap, Number(state.config.memory) || 4096));
    place(eff);
    $('#isMemHint').textContent = 'Using global setting (' + eff + ' MB). Type a value to override. PC has ' + gb + ' GB.';
    return;
  }
  const v = Math.max(512, Math.min(cap, Number(raw) || 4096));
  if (setInput) $('#isMemory').value = v;
  place(v);
  $('#isMemHint').textContent = v + ' MB for this instance. (PC has ' + gb + ' GB)';
}

const IS_RESolutions = [
  { value: '', label: 'Use global window size', sub: 'Whatever the Settings page says' },
  { value: '854x480', label: '854 × 480', sub: 'Light' },
  { value: '1280x720', label: '1280 × 720', sub: 'HD' },
  { value: '1600x900', label: '1600 × 900', sub: 'HD+' },
  { value: '1920x1080', label: '1920 × 1080', sub: 'Full HD' },
  { value: '2560x1440', label: '2560 × 1440', sub: '2K' },
  { value: 'fullscreen', label: 'Fullscreen', sub: 'Monitor resolution' },
];

function optRow(o) {
  return '<button type="button" class="opt-item' + (o.chip ? ' opt-chip' : '') + (o.selected ? ' is-selected' : '') + (o.disabled ? ' is-disabled' : '') + '"'
    + ' data-value="' + esc(o.value) + '"' + (o.title ? ' data-tip="' + esc(o.title) + '"' : '') + '>'
    + '<span class="oi-main"><span class="oi-title">' + esc(o.label) + '</span>'
    + (o.sub ? '<span class="oi-sub">' + esc(o.sub) + '</span>' : '') + '</span>'
    + (o.tag ? '<span class="oi-tag">' + esc(o.tag) + '</span>' : '')
    + '</button>';
}

function openInstanceSettings(inst) {
  state.editingInst = inst;
  state.isRes = inst.resolution || '';
  state.isJava = inst.javaPath || '';
  state.isIcon = instanceIconIndex(inst);
  $('#isName').value = inst.name || '';
  $('#isBadge').textContent = contentGameVersion(inst) + ' · ' + (inst.loader || 'vanilla');
  paintIconPicker($('#isIconGrid'), state.isIcon);
  $('#isMemory').value = inst.memory || '';
  $('#isJvm').value = inst.jvmArgs || '';
  $('#isStatus').textContent = '';
  $('#isLog').innerHTML = '';
  $('#isFilesList').hidden = true;
  $('#isFilesList').innerHTML = '';
  $('#isFilesStat').textContent = 'Not checked yet.';
  renderIsResolutions();
  loadIsJava();
  loadIsLoader();
  refreshIsShortcut();
  instMemSync(false);
  const parts = [];
  parts.push('Version <b>' + esc(inst.version) + '</b>' + (inst.baseVersion && inst.baseVersion !== inst.version ? ' (game <b>' + esc(inst.baseVersion) + '</b>)' : ''));
  parts.push('Loader <b>' + esc(inst.loader || 'vanilla') + '</b>' + (inst.loaderVersion ? ' ' + esc(inst.loaderVersion) : ''));
  parts.push('Java ' + (inst.javaMajor ? '<b>' + inst.javaMajor + '</b>' : 'auto'));
  parts.push('Created ' + new Date(inst.created).toLocaleDateString());
  $('#isInfo').innerHTML = parts.join('<br />');
  $('#isOverlay').classList.add('open');
}

function renderIsResolutions() {
  const box = $('#isResList');
  if (!box) return;
  box.innerHTML = IS_RESolutions.map((r) => optRow({
    value: r.value, label: r.label, sub: r.sub, chip: true, selected: (state.isRes || '') === r.value,
  })).join('');
  $$('#isResList .opt-item').forEach((b) => b.addEventListener('click', () => {
    state.isRes = b.dataset.value;
    renderIsResolutions();
  }));
}

/* ---------------------------- java runtime ------------------------------ */

async function loadIsJava() {
  const box = $('#isJavaList');
  if (!box) return;
  box.innerHTML = '<div class="opt-empty">Scanning this PC for Java…</div>';
  let list = [];
  try {
    const r = await window.ws.java.list();
    /* java:list resolves to a plain array; the old `.versions` read made the
       runtime list look permanently empty. */
    list = Array.isArray(r) ? r : ((r && r.versions) || []);
  } catch (_) { list = []; }
  state.isJavaList = list;
  const inst = state.editingInst || {};
  const chosen = state.isJava || '';
  const rows = [optRow({
    value: '', label: 'Automatic', sub: 'Tree Client picks a runtime that fits this version',
    selected: !chosen, tag: chosen ? '' : 'active',
  })];
  if (!list.length) {
    rows.push('<div class="opt-empty">No Java found yet — download one below or let the launcher fetch it on the next play.</div>');
  }
  for (const j of list) {
    rows.push(optRow({
      value: j.path,
      label: 'Java ' + j.major,
      sub: (j.label || '') + (j.path ? ' · ' + j.path : ''),
      title: j.path,
      tag: j.source === 'downloaded' ? 'downloaded' : 'system',
      selected: String(j.path).toLowerCase() === String(chosen).toLowerCase(),
    }));
  }
  box.innerHTML = rows.join('');
  $$('#isJavaList .opt-item').forEach((b) => b.addEventListener('click', () => {
    state.isJava = b.dataset.value;
    loadIsJava();
    $('#isJavaHint').textContent = state.isJava ? 'This instance will run with the selected runtime as soon as you save.' : 'This instance will pick a runtime automatically.';
  }));
  loadIsJavaOptions();
}

async function loadIsJavaOptions() {
  const box = $('#isJavaDlList');
  if (!box) return;
  let r = null;
  try { r = await window.ws.java.available(); } catch (_) { r = null; }
  if (!r || !r.ok || !r.releases || !r.releases.length) {
    box.innerHTML = '<div class="opt-empty">Could not reach the runtime service (offline?).</div>';
    return;
  }
  const installed = new Set((r.installed || []).map(Number));
  const have = new Set((state.isJavaList || []).map((j) => Number(j.major)));
  box.innerHTML = r.releases.map((rel) => optRow({
    value: String(rel.major),
    label: 'Java ' + rel.major,
    sub: rel.lts ? 'Long-term support' : 'Short-term support',
    chip: true,
    tag: installed.has(Number(rel.major)) || have.has(Number(rel.major)) ? 'on this PC' : 'download',
    selected: false,
  })).join('');
  $$('#isJavaDlList .opt-item').forEach((b) => b.addEventListener('click', () => downloadIsJava(Number(b.dataset.value), b)));
}

async function downloadIsJava(major, btn) {
  if (!major || major < 6 || major > 60) return;
  if (btn) btn.disabled = true;
  $('#isJavaHint').textContent = 'Downloading Java ' + major + '…';
  try {
    const r = await window.ws.java.download({ major: major });
    if (!r || r.ok === false) {
      $('#isJavaHint').textContent = 'Java ' + major + ' download failed: ' + ((r && r.error) || 'unknown');
    } else {
      $('#isJavaHint').textContent = 'Java ' + major + ' is ready.';
      await loadIsJava();
    }
  } catch (err) {
    $('#isJavaHint').textContent = 'Java ' + major + ' download failed.';
  } finally {
    if (btn) btn.disabled = false;
  }
}

/* ------------------------------ loader ---------------------------------- */

async function loadIsLoader() {
  const box = $('#isLoaderList');
  if (!box) return;
  const inst = state.editingInst;
  if (!inst) return;
  box.innerHTML = '<div class="opt-empty">Loading loader builds…</div>';
  let r = null;
  try { r = await window.ws.inst.loaderOptions({ id: inst.id }); } catch (_) { r = null; }
  const opts = (r && r.ok && r.versions) ? r.versions : [];
  if (!opts.length) {
    box.innerHTML = '<div class="opt-empty">' + ((r && r.error) || 'No switchable loader builds for ' + ((r && r.loader) || inst.loader || 'vanilla') + ' ' + ((r && r.base) || inst.baseVersion || inst.version) + '.') + '</div>';
    return;
  }
  const current = inst.loaderVersion || '';
  const rows = [optRow({
    value: '', label: 'Latest stable', sub: 'Chosen by the launcher for ' + (inst.baseVersion || inst.version),
    tag: current ? '' : 'active', selected: !current,
  })];
  for (const v of opts.slice(0, 40)) {
    rows.push(optRow({
      value: v.version, label: v.version,
      sub: v.stable === false ? 'pre-release — only pick this if you know why' : 'stable release',
      tag: String(v.version) === String(current) ? 'installed' : (v.stable === false ? 'beta' : ''),
      selected: String(v.version) === String(current),
    }));
  }
  box.innerHTML = rows.join('');
  $$('#isLoaderList .opt-item').forEach((b) => b.addEventListener('click', () => applyIsLoader(b.dataset.value)));
}

async function applyIsLoader(version) {
  const inst = state.editingInst;
  if (!inst) return;
  if (String(version) === String(inst.loaderVersion || '')) return;
  if (!await window.tcConfirm('Switch this instance to ' + (inst.loader || 'fabric') + (version ? ' ' + version : ' latest stable') + '?\n\nMods and worlds are kept; the launcher profile is rebuilt.')) return;
  isBusy(true);
  isLog('Switching loader to ' + (version || 'latest stable') + '…', 'sys');
  /* A loader switch downloads and rebuilds the profile — that is an install,
     so the card and the hero both go blue for the duration. */
  state.installing.add(inst.id);
  renderInstances();
  try {
    const r = await window.ws.inst.setLoader({ id: inst.id, version: version });
    if (!r || !r.ok) { isLog('Loader switch failed: ' + ((r && r.error) || 'unknown'), 'err'); toast('Loader switch failed', 'bad'); return; }
    toast('Loader is now ' + (r.loaderVersion || 'latest stable'));
    await loadInstances();
    const fresh = (state.instances || []).find((x) => x.id === inst.id);
    if (fresh) openInstanceSettings(fresh);
  } catch (err) {
    isLog('Loader switch failed: ' + err.message, 'err');
  } finally {
    state.installing.delete(inst.id);
    renderInstances();
    isBusy(false);
  }
}

function isLog(line, kind) {
  const box = $('#isLog');
  if (!box) return;
  const div = document.createElement('div');
  div.textContent = line;
  if (kind === 'warn' || kind === 'err') div.className = kind;
  box.appendChild(div);
  box.scrollTop = box.scrollHeight;
}

function isBusy(busy) {
  ['#btnIsVerify', '#btnIsReset', '#btnIsResetAll', '#btnIsShortcut', '#btnIsShortcutRemove', '#btnIsSave'].forEach((sel) => {
    const el = $(sel);
    if (el) el.disabled = !!busy;
  });
}

/* ---------------------------- verify / reset ---------------------------- */

async function verifyIsFiles(repair) {
  const inst = state.editingInst;
  if (!inst) return;
  isBusy(true);
  $('#isFilesStat').textContent = 'Checking files…';
  $('#isLog').innerHTML = '';
  try {
    const check = await window.ws.inst.verifyFiles({ id: inst.id, checkOnly: true });
    if (!check || !check.ok) { $('#isFilesStat').textContent = 'Check failed: ' + ((check && check.error) || 'unknown'); return; }
    const missing = check.missing || [];
    if (!missing.length) {
      $('#isFilesStat').innerHTML = 'Everything is present — <b>' + ((check.size / 1048576) | 0) + ' MB</b> of game files verified.';
      $('#isFilesList').hidden = true;
      toast('Files verified — nothing missing');
      return;
    }
    $('#isFilesList').hidden = false;
    $('#isFilesList').innerHTML = missing.map((m) => '<div class="opt-item is-disabled"><span class="oi-main"><span class="oi-title">' + esc(m.detail) + '</span></span><span class="oi-tag">missing</span></div>').join('');
    if (!repair) { $('#isFilesStat').innerHTML = '<b>' + missing.length + '</b> file(s) missing — press Verify files again to re-download them.'; return; }
    $('#isFilesStat').innerHTML = '<b>' + missing.length + '</b> file(s) missing — re-downloading…';
    const fix = await window.ws.inst.verifyFiles({ id: inst.id });
    if (!fix || !fix.ok) { $('#isFilesStat').textContent = 'Repair failed: ' + ((fix && fix.error) || 'unknown'); return; }
    const left = fix.remaining || 0;
    $('#isFilesStat').innerHTML = left
      ? 'Re-downloaded <b>' + fix.fixed + '</b> item(s); <b>' + left + '</b> still missing.'
      : 'Re-downloaded <b>' + fix.fixed + '</b> item(s) — the instance is complete again.';
    toast(left ? 'Still missing ' + left + ' file(s)' : 'Files repaired', left ? 'bad' : 'good');
    await loadInstances();
  } catch (err) {
    $('#isFilesStat').textContent = 'Verify failed: ' + err.message;
  } finally {
    isBusy(false);
  }
}

async function resetInstance(wipeEverything) {
  const inst = state.editingInst;
  if (!inst) return;
  const msg = wipeEverything
    ? 'Delete EVERYTHING in "' + inst.name + '" — worlds, packs, mods and configs — and download a clean copy?'
    : 'Re-download the game files for "' + inst.name + '"? Worlds, resource packs, shader packs and installed mods are kept.';
  if (!await window.tcConfirm(msg)) return;
  isBusy(true);
  $('#isLog').innerHTML = '';
  isLog(wipeEverything ? 'Resetting the whole instance…' : 'Resetting game files…', 'warn');
  try {
    const r = await window.ws.inst.reset({ id: inst.id, wipeWorlds: !!wipeEverything });
    if (!r || !r.ok) { isLog('Reset failed: ' + ((r && r.error) || 'unknown'), 'err'); toast('Reset failed', 'bad'); return; }
    isLog('Reset complete.', 'sys');
    toast('Instance reset — files re-downloaded');
    $('#isFilesStat').textContent = 'Reset complete. Run Verify files if you want a fresh check.';
    await loadInstances();
    const fresh = (state.instances || []).find((x) => x.id === inst.id);
    if (fresh) openInstanceSettings(fresh);
  } catch (err) {
    isLog('Reset failed: ' + err.message, 'err');
  } finally {
    isBusy(false);
  }
}

/* --------------------------- desktop shortcut --------------------------- */

async function refreshIsShortcut() {
  const inst = state.editingInst;
  const btn = $('#btnIsShortcut');
  const rm = $('#btnIsShortcutRemove');
  const hint = $('#isShortcutHint');
  if (!inst || !btn) return;
  let r = null;
  try { r = await window.ws.inst.shortcutStatus({ id: inst.id }); } catch (_) { r = null; }
  const exists = !!(r && r.exists);
  btn.hidden = exists;
  if (rm) rm.hidden = !exists;
  if (hint) {
    hint.innerHTML = exists
      ? 'Shortcut <b>' + esc((r.name || '').replace(/&/g, '&amp;')) + '</b> is on your desktop — double-click it to play this instance.'
      : 'No shortcut on the desktop yet.';
  }
}

async function makeIsShortcut(remove) {
  const inst = state.editingInst;
  if (!inst) return;
  const btn = remove ? $('#btnIsShortcutRemove') : $('#btnIsShortcut');
  if (btn) btn.disabled = true;
  try {
    const r = await window.ws.inst.shortcut({ id: inst.id, remove: !!remove });
    if (!r || !r.ok) { toast((remove ? 'Could not remove: ' : 'Could not create: ') + ((r && r.error) || 'unknown'), 'bad'); return; }
    toast(remove ? 'Shortcut removed' : 'Shortcut created on your desktop');
    await refreshIsShortcut();
  } finally {
    if (btn) btn.disabled = false;
  }
}

function bindInstanceSettings() {
  $('#btnCloseIs').onclick = () => $('#isOverlay').classList.remove('open');
  $('#isOverlay').addEventListener('click', (e) => { if (e.target === $('#isOverlay')) $('#isOverlay').classList.remove('open'); });
  $('#isMemory').addEventListener('input', () => instMemSync(false));
  $('#isMemSlider').addEventListener('input', (e) => { $('#isMemory').value = e.target.value; instMemSync(false); });
  $('#btnIsOpenFolder').onclick = () => {
    if (!state.editingInst) return;
    toast('Opening folder…');
    try {
      Promise.resolve(window.ws.inst.open(state.editingInst.id))
        .then((r) => { if (r && r.ok === false) toast('Could not open folder', 'bad'); })
        .catch(() => {});
    } catch (_) {}
  };
  $('#btnIsJavaUse').onclick = async () => {
    const p = ($('#isJavaManual').value || '').trim();
    if (!p) return toast('Type a path to java.exe first', 'bad');
    state.isJava = p;
    await loadIsJava();
    $('#isJavaHint').textContent = 'Using ' + p;
  };
  $('#btnIsJavaPath').onclick = async () => {
    try {
      const r = await window.ws.app.pickJava && await window.ws.app.pickJava();
      if (r && r.path) { $('#isJavaManual').value = r.path; state.isJava = r.path; await loadIsJava(); }
    } catch (_) {
      $('#isJavaManual').focus();
      toast('Paste the java.exe path here', 'bad');
    }
  };
  $('#btnIsVerify').onclick = () => verifyIsFiles(true);
  $('#btnIsReset').onclick = () => resetInstance(false);
  $('#btnIsResetAll').onclick = () => resetInstance(true);
  $('#btnIsShortcut').onclick = () => makeIsShortcut(false);
  $('#btnIsShortcutRemove').onclick = () => makeIsShortcut(true);
  const isIconGrid = $('#isIconGrid');
  if (isIconGrid) isIconGrid.addEventListener('click', (e) => {
    const btn = e.target.closest('.icon-choice');
    if (!btn) return;
    state.isIcon = Number(btn.dataset.icon);
    paintIconPicker(isIconGrid, state.isIcon);
  });
  $('#btnIsSave').onclick = async () => {
    if (!state.editingInst) return;
    const memRaw = $('#isMemory').value.trim();
    const newName = $('#isName').value.trim();
    if (newName && instanceNameTaken(newName, state.editingInst.id)) {
      return toast('An instance named "' + newName.slice(0, 40) + '" already exists', 'bad');
    }
    const r = await window.ws.inst.update(state.editingInst.id, {
      name: $('#isName').value.trim(),
      memory: memRaw === '' ? null : Number(memRaw),
      resolution: state.isRes || '',
      jvmArgs: $('#isJvm').value,
      icon: state.isIcon,
    });
    if (!r.ok) return toast(r.error || 'Could not save', 'bad');
    if (typeof state.isJava === 'string') {
      try { await window.ws.inst.setJava(state.editingInst.id, state.isJava); } catch (_) {}
    }
    state.editingInst = r.instance;
    $('#isOverlay').classList.remove('open');
    toast('Instance settings saved');
    await loadInstances();
  };
  $('#btnIsExport').onclick = async () => {
    if (!state.editingInst) return;
    const btn = $('#btnIsExport');
    btn.disabled = true;
    $('#isStatus').textContent = 'Building .mrpack…';
    try {
      const r = await window.ws.inst.exportModpack(state.editingInst.id);
      if (r.cancelled) { $('#isStatus').textContent = ''; }
      else if (!r.ok) { $('#isStatus').textContent = 'Export failed: ' + (r.error || ''); }
      else { $('#isStatus').textContent = 'Exported ✓ (saves excluded)'; toast('Modpack exported'); }
    } catch (err) {
      $('#isStatus').textContent = 'Export failed.';
    } finally {
      btn.disabled = false;
    }
  };
}

/* ================= sign-in ================= */
function openSignin() { $('#signinOverlay').classList.add('open'); }

function openAccountOverlay(tab) {
  const t = tab === 'elyby' ? 'elyby' : tab === 'microsoft' ? 'microsoft' : 'offline';
  switchAccountTab(t);
  $('#signinOverlay').classList.add('open');
  setTimeout(() => {
    const input = t === 'elyby' ? $('#elyUser') : t === 'offline' ? $('#offlineUser') : null;
    if (input) input.focus();
  }, 60);
}

function switchAccountTab(tab) {
  $$('.acct-tab').forEach((b) => b.classList.toggle('is-active', b.dataset.atab === tab));
  $('#atab-offline').hidden = tab !== 'offline';
  $('#atab-elyby').hidden = tab !== 'elyby';
  $('#atab-microsoft').hidden = tab !== 'microsoft';
}

function bindSignin() {
  $$('.acct-tab').forEach((b) => b.addEventListener('click', () => switchAccountTab(b.dataset.atab)));

  $('#btnCloseSignin').onclick = () => {
    if (!state.session) return toast('Sign in to continue', 'bad');
    $('#signinOverlay').classList.remove('open');
  };

  $('#btnOffline').onclick = async () => {
    const name = $('#offlineUser').value.trim();
    if (!name) return toast('Enter a username', 'bad');
    if (!/^[a-zA-Z0-9_.]{1,16}$/.test(name)) return toast('3-16 chars: letters, numbers, _ and .', 'bad');
    try {
      const raw = await window.ws.auth.offline(name);
      const s = normSession(raw);
      if (!s) throw new Error('Sign-in failed.');
      state.session = s;
      $('#signinOverlay').classList.remove('open');
      refreshUserChip();
      renderAccountMenu();
      toast('Welcome, ' + s.name);
    } catch (err) {
      toast((err && err.message) || 'Sign-in failed.', 'bad');
    }
  };
  $('#offlineUser').addEventListener('keydown', (e) => { if (e.key === 'Enter') $('#btnOffline').click(); });

  const doElyby = async () => {
    const id = $('#elyUser').value.trim();
    const pw = $('#elyPass').value;
    if (!id || !pw) return toast('Enter your Ely.by email (or username) and password', 'bad');
    const st = $('#elybyStatus');
    st.hidden = false;
    st.innerHTML = '<span class="spin"></span> signing in to Ely.by…';
    $('#btnElyby').disabled = true;
    try {
      const raw = await window.ws.auth.elybyPassword(id, pw);
      if (raw && raw.error) throw new Error(raw.error);
      const s = normSession(raw);
      if (!s) throw new Error('Ely.by sign-in failed.');
      state.session = s;
      $('#elyPass').value = '';
      st.hidden = true;
      $('#signinOverlay').classList.remove('open');
      refreshUserChip();
      renderAccountMenu();
      refreshElyStatusLine();
      toast('Signed in with Ely.by as ' + s.name);
    } catch (err) {
      st.textContent = (err && err.message) || 'Ely.by sign-in failed.';
    } finally {
      $('#btnElyby').disabled = false;
    }
  };
  $('#btnElyby').onclick = doElyby;
  $('#elyPass').addEventListener('keydown', (e) => { if (e.key === 'Enter') doElyby(); });
  $('#elyUser').addEventListener('keydown', (e) => { if (e.key === 'Enter') $('#elyPass').focus(); });

  state.msWaiting = false;
  $('#btnMs').onclick = async () => {
    const st = $('#msStatus');
    st.hidden = false;
    st.innerHTML = '<span class="spin"></span> opening Microsoft sign-in…';
    $('#btnMs').disabled = true;
    $('#btnMsCancel').hidden = false;
    state.msWaiting = true;
    pollMsStatus();
    try {
      const raw = await window.ws.auth.msStart();
      if (raw && raw.error) throw new Error(raw.error);
      const s = normSession(raw);
      if (!s) throw new Error('Microsoft sign-in failed.');
      state.session = s;
      st.hidden = true;
      $('#signinOverlay').classList.remove('open');
      refreshUserChip();
      renderAccountMenu();
      refreshMsStatusLine();
      toast('Signed in with Microsoft as ' + s.name);
    } catch (err) {
      st.textContent = (err && err.message) || 'Microsoft sign-in failed.';
    } finally {
      state.msWaiting = false;
      $('#btnMs').disabled = false;
      $('#btnMsCancel').hidden = true;
    }
  };
  $('#btnMsCancel').onclick = async () => {
    try { await window.ws.auth.msCancel(); } catch (_) {}
    state.msWaiting = false;
    $('#msStatus').textContent = 'Cancelled.';
    setTimeout(() => { if (!state.msWaiting) $('#msStatus').hidden = true; }, 2000);
  };

  const addOffline = $('#btnAddOffline');
  if (addOffline) addOffline.onclick = () => { closeAccountMenu(); openAccountOverlay('offline'); };
  const addElyby = $('#btnAddElyby');
  if (addElyby) addElyby.onclick = () => { closeAccountMenu(); openAccountOverlay('elyby'); };
  const addMs = $('#btnAddMs');
  if (addMs) addMs.onclick = () => { closeAccountMenu(); openAccountOverlay('microsoft'); };
  const manage = $('#btnManageAccounts');
  if (manage) manage.onclick = () => openAccountOverlay(state.session && (state.session.mode === 'elyby' || state.session.mode === 'microsoft') ? state.session.mode : 'offline');
}

async function pollMsStatus() {
  if (!state.msWaiting) return;
  try {
    const st = await window.ws.auth.msStatus();
    if (st && st.text && state.msWaiting) {
      const el = $('#msStatus');
      el.hidden = false;
      el.innerHTML = '<span class="spin"></span> ' + esc(st.text);
    }
  } catch (_) {}
  if (state.msWaiting) setTimeout(pollMsStatus, 800);
}

function refreshMsStatusLine() {
  const el = $('#msStatusLine');
  if (!el) return;
  if (state.session && state.session.mode === 'microsoft') {
    el.innerHTML = 'Signed in as <b>' + esc(state.session.name) + '</b> via Microsoft.';
  } else {
    el.textContent = 'Sign in with the Microsoft account that owns Minecraft for skins, capes and servers.';
  }
}
function refreshElyStatusLine() {
  const el = $('#elyStatusLine');
  if (!el) return;
  if (state.session && state.session.mode === 'elyby') {
    el.innerHTML = 'Signed in as <b>' + esc(state.session.name) + '</b> via Ely.by — skins &amp; capes active.';
  } else {
    el.textContent = 'Sign in with your Ely.by email and password for skins & capes.';
  }
}


async function loadAppVersion() {
  try {
    const info = await window.ws.app.info();
    const upCur = $('#upCurVer'); if (upCur) upCur.textContent = 'v' + (info.appVersion || '');
    const updCur = $('#updCurVer'); if (updCur) updCur.textContent = 'v' + (info.appVersion || '');
    if ($('#aboutVersion')) $('#aboutVersion').textContent = 'v' + (info.appVersion || '');
    if ($('#aboutRuntime')) {
      $('#aboutRuntime').textContent = 'Version ' + (info.appVersion || '—');
    }
    /* Second line: which engine is doing the heavy file work. The native one is
       optional, so this reports the truth either way instead of advertising a
       speed-up that is not running. */
    if ($('#aboutEngine')) {
      let engineLine = 'Engine · Go';
      try {
        const backend = await window.ws.app.backend();
        if (backend && backend.available) {
          engineLine = 'Engine · Go ' + (backend.version || '') +
            ' · ' + (backend.cores || '?') + ' threads';
        } else if (backend && backend.error) {
          engineLine = 'Engine · unavailable (' + backend.error + ')';
        }
      } catch (_) {}
      $('#aboutEngine').textContent = engineLine;
    }
  } catch (_) {}
}


/* ================= launcher self-update =================
   Signed releases from GitHub. This side only paints what the backend reports:
   the Ed25519 manifest check and the SHA-256 of the exe both happen in Go, and
   the swap is done by a detached copy of the launcher. Nothing here decides
   whether an update is safe — it only refuses to offer one the backend has not
   already verified. */
const TCU = { res: null, op: '', downloading: false, applied: false, checked: false, manual: false, readyNotified: false, readyTimer: null, lastProgress: null };

function tcuEl(id) { return document.getElementById(id); }
function tcuSet(id, text) { const el = tcuEl(id); if (el) el.textContent = text; }
function tcuShow(id, on) { const el = tcuEl(id); if (el) el.hidden = !on; }

function tcuSpeed(bps) {
  const n = Number(bps) || 0;
  if (n <= 0) return '';
  return fmtBytes(n) + '/s';
}
function tcuEta(sec) {
  const s = Number(sec) || 0;
  if (s <= 0) return '';
  if (s < 60) return Math.round(s) + 's left';
  const m = Math.round(s / 60);
  return m + 'm left';
}

/* Release notes are markdown. Only the shapes GitHub releases actually use are
   rendered — headings, bullets, bold, inline code — and everything is escaped
   first, so a release body can never inject markup or a handler. */
function tcNotesHTML(md) {
  const text = String(md || '').replace(/\r\n/g, '\n').trim();
  if (!text) return '<p>No release notes were attached to this build.</p>';
  const inline = (t) => esc(t)
    .replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>')
    .replace(/`([^`]+)`/g, '<code>$1</code>')
    .replace(/\[([^\]]+)\]\((?:https?:)?\/\/[^)\s]+\)/g, '$1');
  const out = [];
  let bullets = null;
  const flush = () => { if (bullets) { out.push('<ul>' + bullets.join('') + '</ul>'); bullets = null; } };
  for (const raw of text.split('\n')) {
    const line = raw.trimEnd();
    if (!line.trim()) { flush(); continue; }
    const h = line.match(/^#{1,6}\s+(.*)$/);
    if (h) { flush(); out.push('<h4>' + inline(h[1]) + '</h4>'); continue; }
    const li = line.match(/^[-*+]\s+(.*)$/);
    if (li) { bullets = bullets || []; bullets.push('<li>' + inline(li[1]) + '</li>'); continue; }
    flush();
    out.push('<p>' + inline(line) + '</p>');
  }
  flush();
  return out.join('');
}

function tcPublished(iso) {
  if (!iso) return '';
  const d = new Date(iso);
  if (isNaN(d.getTime())) return '';
  return d.toLocaleDateString(undefined, { year: 'numeric', month: 'long', day: 'numeric' });
}

/* Automatic updates: no sheet, no prompts. The hub checks during the boot
   sequence (autoUpdateBoot) and reports progress through update:info; this
   block paints the Updates page, the ready toast/badge, and holds the
   loading screen (gateBootForUpdate) while a boot-time update lands. */

function updSetStatus(text) { tcuSet('updStatus', text); }
function updSetErr(text) {
  const box = tcuEl('updErr');
  if (!box) return;
  box.textContent = text || '';
  box.hidden = !text;
}
function updShowProgress(on) {
  const w = tcuEl('updProgWrap'); if (w) w.hidden = !on;
  const c = tcuEl('btnUpdCancel'); if (c) c.hidden = !on;
}
function paintUpdProgress(p) {
  if (!p) return;
  const bar = tcuEl('updBar');
  const pct = Number(p.percent) || 0;
  if (bar) bar.style.width = Math.max(1, Math.min(100, pct)) + '%';
  tcuSet('updPct', pct.toFixed(pct < 10 ? 1 : 0) + '%');
  tcuSet('updSize', fmtBytes(p.received || 0) + ' of ' + fmtBytes(p.total || 0));
  tcuSet('updSpeed', tcuSpeed(p.speed));
  tcuSet('updEta', tcuEta(p.eta));
  updShowProgress(true);
  if (p.phase === 'verify') updSetStatus('Verifying the download…');
  else if (p.phase === 'download') updSetStatus(p.part === 'assets' ? 'Downloading bundled assets…' : 'Downloading Tree Client ' + ((TCU.res && TCU.res.latest) || '') + '…');
}
async function updInfoSafe() {
  try { return await window.ws.update.info(); } catch (_) { return null; }
}
async function paintUpdInfo(info) {
  if (!info) return;
  const cur = tcuEl('updCurVer');
  if (cur) cur.textContent = 'v' + (info.current || '');
  const latest = tcuEl('updLatestVer');
  if (latest) latest.textContent = info.latest ? ('v' + info.latest) : '—';
  const badge = tcuEl('updBadge');
  if (badge) badge.hidden = !(info.phase === 'ready' || (info.staged && info.staged !== info.current));
  if (info.phase === 'downloading' && TCU.lastProgress) paintUpdProgress(TCU.lastProgress);
  switch (info.phase) {
    case 'checking': updSetStatus('Checking for updates…'); break;
    case 'available': updSetStatus('Version ' + (info.latest || '') + ' is available — downloading automatically.'); break;
    case 'ready': updSetStatus('Update v' + (info.latest || info.staged || '') + ' is downloaded and verified — it installs automatically on the next launch.'); break;
    case 'uptodate': updSetStatus('Tree Client is up to date (v' + (info.current || '') + ').'); break;
    case 'applying': updSetStatus('Installing… Tree Client is restarting.'); break;
    case 'error': if (info.error) updSetErr(info.error); break;
    default: break;
  }
}
async function refreshUpdPage() {
  const info = await updInfoSafe();
  await paintUpdInfo(info);
  if (TCU.res && TCU.res.hasUpdate && TCU.res.notes) {
    const n = tcuEl('updNotes'); if (n) n.innerHTML = tcNotesHTML(TCU.res.notes);
    const w = tcuEl('updNotesWrap'); if (w) w.hidden = false;
    const t = tcuEl('updNotesTitle'); if (t) t.textContent = "What's new in v" + (TCU.res.latest || '');
  }
}
function updFail(msg) {
  TCU.downloading = false;
  TCU.manual = false;
  updSetErr(msg || 'The update failed before anything was installed.');
  updSetStatus('Nothing was changed. Check again when you are ready.');
  const b = tcuEl('btnUpdCheck'); if (b) b.disabled = false;
  updShowProgress(false);
}
async function updApplyNow() {
  if (TCU.applied) return;
  TCU.applied = true;
  TCU.downloading = false;
  TCU.manual = false;
  updSetStatus('Installing — Tree Client will close, swap and reopen on the new version…');
  updSetErr('');
  paintUpdProgress({ phase: 'verify', percent: 100, received: 0, total: 0 });
  let r = null;
  try { r = await window.ws.update.apply(); }
  catch (err) { r = { ok: false, error: (err && err.message) || String(err) }; }
  if (!r || !r.ok) {
    TCU.applied = false;
    updFail((r && r.error) || 'The installer helper did not start.');
  }
}
function onTcUpdateProgress(p) {
  const phase = String((p && p.phase) || '');
  TCU.lastProgress = p;
  if (phase === 'download' || phase === 'verify') { paintUpdProgress(p); return; }
  if (phase === 'done') {
    TCU.downloading = false;
    paintUpdProgress({ phase: 'verify', percent: 100, received: p.received, total: p.total });
    if (TCU.manual) updApplyNow();
    return;
  }
  if (phase === 'error') { if (TCU.manual) updFail(p.error || 'The update failed.'); return; }
  if (phase === 'cancelled') { if (TCU.manual) updFail('Download cancelled — nothing was installed.'); }
}
async function updManualCheck() {
  const btn = tcuEl('btnUpdCheck');
  if (btn) btn.disabled = true;
  TCU.manual = true;
  TCU.readyNotified = false;
  updSetErr('');
  updShowProgress(false);
  updSetStatus('Checking for a signed release…');
  let res = null;
  try { res = await window.ws.update.check({ force: true }); }
  catch (err) { res = { ok: false, error: (err && err.message) || String(err) }; }
  TCU.res = res || null;
  if (!res || !res.ok) { updFail((res && res.error) || 'Could not reach GitHub.'); return; }
  if (res.hasUpdate && res.notes) {
    const n = tcuEl('updNotes'); if (n) n.innerHTML = tcNotesHTML(res.notes);
    const w = tcuEl('updNotesWrap'); if (w) w.hidden = false;
    const t = tcuEl('updNotesTitle'); if (t) t.textContent = "What's new in v" + (res.latest || '');
  }
  if (!res.hasUpdate) {
    updSetStatus('Tree Client is up to date (v' + (res.current || '') + ').');
    toast('Tree Client is up to date', 'good');
    if (btn) btn.disabled = false;
    TCU.manual = false;
    return;
  }
  if (res.manualInstall) {
    updSetStatus('Version ' + res.latest + ' needs the installer — this build is too far behind for a safe in-place update.');
    if (btn) btn.disabled = false;
    TCU.manual = false;
    return;
  }
  // Already downloaded (e.g. by the boot flow) and verified: install now.
  const info = await updInfoSafe();
  if (info && info.staged === res.latest && info.phase === 'ready') { updApplyNow(); return; }
  updSetStatus('Version ' + res.latest + ' found — downloading…');
  let r = null;
  try { r = await window.ws.update.download(); }
  catch (err) { r = { ok: false, error: (err && err.message) || String(err) }; }
  if (!r || !r.ok) {
    if (r && /already running/i.test(r.error || '')) {
      // The boot flow is downloading this same update; progress events and
      // the done handler above will carry it into the install.
      TCU.downloading = true;
      return;
    }
    updFail((r && r.error) || 'The download did not start.');
    return;
  }
  TCU.op = r.op || '';
  TCU.downloading = true;
}
function bindLauncherUpdate() {
  const check = tcuEl('btnUpdCheck');
  if (check && !check.dataset.bound) {
    check.dataset.bound = '1';
    check.onclick = () => { updManualCheck(); };
  }
  const cancel = tcuEl('btnUpdCancel');
  if (cancel && !cancel.dataset.bound) {
    cancel.dataset.bound = '1';
    cancel.onclick = () => { try { window.ws.update.cancel(); } catch (_) {} };
  }
}
async function initLauncherUpdate() {
  bindLauncherUpdate();
  if (TCU.checked) return;
  TCU.checked = true;
  await refreshUpdPage();
  const tick = async () => {
    const info = await updInfoSafe();
    if (!info) return;
    await paintUpdInfo(info);
    if (info.phase === 'ready' && !TCU.readyNotified) {
      TCU.readyNotified = true;
      toast('Update downloaded — Tree Client installs it automatically on the next launch', 'good', 6000);
    }
  };
  tick();
  TCU.readyTimer = setInterval(tick, 6000);
}
/* Loading-screen gate: hold the splash while the boot check/download runs
   (fast path), but never trap the user — a slow network gives up to the
   main UI and the update simply lands on the next launch. */
async function gateBootForUpdate() {
  const t0 = Date.now();
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  try { bootStage(88, 'Checking for updates…'); } catch (_) {}
  while (Date.now() - t0 < 25000) {
    let info = null;
    try { info = await window.ws.update.info(); } catch (_) { return; }
    if (!info || !info.phase || info.phase === 'idle') { await sleep(200); continue; }
    const elapsed = Date.now() - t0;
    if (info.phase === 'checking') {
      if (elapsed > 3500) return;
      await sleep(200);
      continue;
    }
    if (info.phase === 'downloading') {
      const pct = Number(info.percent) || 0;
      try { bootStage(88 + pct * 0.11, 'Updating Tree Client' + (info.latest ? ' v' + info.latest : '') + ' — ' + Math.round(pct) + '%'); } catch (_) {}
      await sleep(250);
      continue;
    }
    if (info.phase === 'applying') {
      try { bootStage(99, 'Installing update…'); } catch (_) {}
      await sleep(250);
      continue;
    }
    return;
  }
}

/* ================= subscription routing ================= */
function subscribeProgress() {
  window.ws.on('progress', (p) => {
    if (p.op === 'inst-create') onInstanceProgress(p);
    else if (p.op === 'mod-update') onUpdateProgress(p);
    else if (p.op === 'inst-admin') {
      if (p.phase === 'log') isLog(p.file, p.kind === 'warn' || p.kind === 'err' ? p.kind : 'sys');
      else if (p.file) isLog((p.note || p.phase) + ': ' + p.file + (p.total ? ' (' + p.current + '/' + p.total + ')' : ''), 'sys');
    }
    else if (p.op === 'content-install') onContentProgress(p);
    else if (p.op === 'migrate') onMigrateProgress(p);
    else if (p.op === 'java-manual') onJavaManualProgress(p);
    else if (p.op === 'java-ensure') {
      if (p.phase === 'log') appendLog(p.file, p.kind === 'warn' ? 'warn' : 'sys');
      else if (p.phase === 'java') appendLog('Java runtime: ' + (p.note || '') + (p.total ? ' ' + p.current + '/' + p.total : ''), 'sys');
    }
    else if (p.op === 'srv-create') onSrvCreateProgress(p);
    else if (p.op === 'srv-backup' && p.phase === 'log') {
      const m = $('#srvDashMsg');
      if (m) m.textContent = p.file || 'Backing up…';
    }
    else if (String(p.op || '').indexOf('launcher-update') === 0) onTcUpdateProgress(p);
  });
}

/* ================= manifest ================= */
const MANIFEST_TTL = 24 * 60 * 60 * 1000; // boot never waits on Mojang: use cache, refresh quietly

function groupManifest() {
  const byType = { release: [], snapshot: [], old: [], all: [] };
  for (const v of state.manifest.versions) {
    byType.all.push(v);
    if (v.type === 'release') byType.release.push(v);
    else if (v.type === 'snapshot') byType.snapshot.push(v);
    else byType.old.push(v);
  }
  state.manifestByType = byType;
}

async function refreshManifest(announce) {
  try {
    const data = await window.ws.manifest.versions();
    if (!data || !data.versions) throw new Error('bad manifest');
    state.manifest = data;
    groupManifest();
    try { localStorage.setItem('tc-manifest', JSON.stringify({ at: Date.now(), data })); } catch (_) {}
    /* The version list arrives after boot, so a create overlay that was
       already open — especially Tree Client mode, which pins 1.21.11 — has
       to be pointed at it, or the download button has nothing to install. */
    if ($('#createOverlay') && $('#createOverlay').classList.contains('open')) {
      if (!state.selectedVersion || (state.createInstall === 'treeclient' && state.selectedVersion.id !== '1.21.11')) selectMainVersion(false);
      paintVerBox();
    }
  } catch (_) {
    if (announce) toast('Could not load the Mojang version list (offline?).', 'bad', 5000);
  }
}

function loadManifest() {
  if (state.manifestLoading) return state.manifestLoading;
  state.manifestLoading = (async () => {
    try {
      const raw = localStorage.getItem('tc-manifest');
      if (raw) {
        const cached = JSON.parse(raw);
        if (cached && cached.at && (Date.now() - cached.at) < MANIFEST_TTL && cached.data && cached.data.versions) {
          state.manifest = cached.data;
          groupManifest();
          refreshManifest(false); // fresh list arrives quietly in the background
          return;
        }
      }
    } catch (_) {}
    await refreshManifest(true);
  })().finally(() => { state.manifestLoading = null; });
  return state.manifestLoading;
}

/* ================= self-hosted servers (this PC is the host) ================= */
state.servers = [];
state.srvStatus = {}; // id -> last srv:status payload
state.srvWiz = null;
state.srvDash = { id: null, tab: 'overview', poll: null, lines: [], hw: null, net: null };
const SRV_REGIONS = ['Bangladesh', 'India', 'Singapore', 'Japan', 'Germany', 'United Kingdom', 'United States'];
const SRV_REGION_FLAG = { Bangladesh: '🇧🇩', India: '🇮🇳', Singapore: '🇸🇬', Japan: '🇯🇵', Germany: '🇩🇪', 'United Kingdom': '🇬🇧', 'United States': '🇺🇸' };
const SRV_STEPS = ['Name', 'Software', 'Resources', 'Review'];

function srvStatusOf(s) {
  const live = state.srvStatus[s.id];
  const st = (live && live.status) || s.status || 'offline';
  return st === 'online' || st === 'starting' || st === 'stopping' ? st : 'offline';
}
function srvStatusLabel(st) {
  return st === 'online' ? 'Online' : st === 'starting' ? 'Starting' : st === 'stopping' ? 'Stopping' : 'Offline';
}
function srvDotClass(st) {
  return st === 'online' ? 'on' : st === 'starting' || st === 'stopping' ? 'busy' : 'off';
}

async function loadServers() {
  try {
    state.servers = await window.ws.srv.list();
  } catch (_) {
    state.servers = [];
  }
  renderServerCards();
}
function renderServerCards() {
  const grid = $('#srvGrid');
  if (!grid) return;
  grid.innerHTML = '';
  const n = state.servers.length;
  $('#srvCountText').innerHTML = n
    ? 'Hosting <b>' + n + '</b> server' + (n === 1 ? '' : 's') + ' on <b>this PC</b> — no cloud, no fees.'
    : 'Your PC is the host — no cloud, no hosting fees.';
  for (const s of state.servers) {
    const st = srvStatusOf(s);
    const el = document.createElement('div');
    el.className = 'inst-card srv-card is-srv-' + st;
    el.innerHTML =
      '<div class="inst-top">' +
      '<span class="inst-ver" data-tip="' + esc(s.version) + '"><span class="vdot"></span><span class="inst-ver-txt">' + esc(s.version) + '</span></span>' +
      '<span class="inst-loader">' + esc(s.software) + '</span>' +
      '<span class="srv-pill ' + srvDotClass(st) + '">' + srvStatusLabel(st) + '</span>' +
      '</div>' +
      '<div class="inst-name">' + esc(s.name) + '</div>' +
      '<div class="inst-meta">:' + esc(String(s.port)) + (s.region ? ' · ' + esc(s.region) : '') + '</div>' +
      '<div class="inst-actions">' +
      (st === 'starting'
        ? '<button class="btn-play is-starting" data-act="start" disabled><span class="spin"></span>Starting…</button>'
        : st === 'stopping'
        ? '<button class="btn-play is-starting" data-act="stop" disabled><span class="spin"></span>Stopping…</button>'
        : st === 'online'
        ? '<button class="btn-play is-running" data-act="start" disabled><svg viewBox="0 0 24 24"><g fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="m4.5 12.8 4.8 4.8L19.5 7"/></g></svg>Running</button>' +
          '<button class="btn-ghost" data-act="stop" data-tip="Stop server"><svg viewBox="0 0 24 24"><rect x="6.5" y="6.5" width="11" height="11" rx="2.5"/></svg></button>'
        : '<button class="btn-play" data-act="start"><svg viewBox="0 0 24 24"><path d="M8.6 5.4v13.2c0 .8.9 1.3 1.6.9l9.7-6.6c.6-.4.6-1.4 0-1.8L10.2 4.5c-.7-.4-1.6.1-1.6.9z"/></svg>Start</button>') +
      '<button class="btn-ghost" data-act="dash" data-tip="Server dashboard"><svg viewBox="0 0 24 24"><g fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round"><rect x="4" y="4" width="7.5" height="10" rx="2"/><rect x="13.5" y="4" width="6.5" height="6" rx="2"/><rect x="13.5" y="12" width="6.5" height="8" rx="2"/><rect x="4" y="16" width="7.5" height="4" rx="2"/></g></svg></button>' +
      '<button class="btn-ghost" data-act="open" data-tip="Open server folder"><svg viewBox="0 0 24 24"><g fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M20.5 18.5a2 2 0 0 1-2 2h-13a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2h4.4l2 2.5h6.6a2 2 0 0 1 2 2z"/></g></svg></button>' +
      '<button class="btn-ghost danger" data-act="delete" data-tip="Delete server"><svg viewBox="0 0 24 24"><g fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M4 6.5h16M9.5 6V4.2A1.2 1.2 0 0 1 10.7 3h2.6a1.2 1.2 0 0 1 1.2 1.2V6M6.5 6.5l.9 12A2 2 0 0 0 9.4 20.5h5.2a2 2 0 0 0 2-1.9l.9-12"/><path d="M10 10.5v6M14 10.5v6"/></g></svg></button>' +
      '</div>';
    el.querySelectorAll('[data-act=start], [data-act=stop]').forEach((b) => {
      b.addEventListener('click', (e) => {
        e.stopPropagation();
        toggleServer(s);
      });
    });
    el.querySelector('[data-act=dash]').addEventListener('click', () => openSrvDash(s.id));
    el.querySelector('[data-act=open]').addEventListener('click', () => window.ws.srv.openFolder({ id: s.id, dir: '.' }));
    el.querySelector('[data-act=delete]').addEventListener('click', async () => {
      if (srvStatusOf(s) === 'online') return toast('Stop the server before deleting it', 'bad');
      if (!await window.tcConfirm('Delete "' + s.name + '" and all its files? This cannot be undone.')) return;
      const r = await window.ws.srv.remove(s.id);
      if (!r.ok) return toast('Delete failed', 'bad');
      toast('Server deleted');
      loadServers();
    });
    grid.appendChild(el);
  }
  if (!n) {
    const d = document.createElement('div');
    d.className = 'inst-card add-card';
    d.innerHTML = '<div class="add-plus"><svg viewBox="0 0 24 24"><g fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round"><path d="M12 5v14M5 12h14"/></g></svg></div>' +
      '<div class="add-label">No servers yet</div><div class="add-sub">Create one — it runs right here on your PC.</div>';
    d.addEventListener('click', openSrvCreate);
    grid.appendChild(d);
  }
}
async function toggleServer(s) {
  const st = srvStatusOf(s);
  if (st === 'starting' || st === 'stopping') return;
  if (st === 'online') {
    toast('Stopping ' + s.name + '…');
    await window.ws.srv.stop(s.id);
  } else if (st === 'offline') {
    const r = await window.ws.srv.start(s.id);
    if (!r.ok) toast('Could not start: ' + (r.error || ''), 'bad', 6000);
    else { toast(s.name + ' starting…'); openSrvDash(s.id); }
  }
}

/* ---------- server subscriptions ---------- */
function bindServerSubs() {
  try {
    window.ws.on('srv:log', (p) => {
      if (!p || !p.serverId) return;
      const d = state.srvDash;
      if ($('#srvDashOverlay').classList.contains('open') && d.id === p.serverId) appendSrvLine(p);
    });
  } catch (_) {}
  try {
    window.ws.on('srv:status', (p) => {
      if (!p || !p.serverId) return;
      state.srvStatus[p.serverId] = p;
      if ($('#page-servers').classList.contains('is-active')) renderServerCards();
      const d = state.srvDash;
      if ($('#srvDashOverlay').classList.contains('open') && d.id === p.serverId) {
        paintSrvHead();
        refreshSrvStats();
      }
    });
  } catch (_) {}
}

/* ================= create-server wizard ================= */
function srvWizDefaults() {
  return { step: 0, name: '', region: 'Bangladesh', version: null, software: null, loaderVersion: '', ram: 0, players: 0, view: 8, sim: 6, port: 25565, motd: '', eula: false, onlineMode: undefined, stopOnClose: true, creating: false };
}
function openSrvCreate() {
  state.srvWiz = srvWizDefaults();
  $('#srvName').value = '';
  $('#srvMotd').value = '';
  $('#srvEula').checked = false;
  $('#srvStopOnClose').checked = true;
  $('#srvCreateProgress').hidden = true;
  $('#srvCpLog').innerHTML = '';
  $('#srvCpBar').style.width = '0%';
  $('#btnSrvCancelCreate').hidden = true;
  $('#btnSrvNext').disabled = false;
  paintSrvSteps();
  srvStep(0);
  $('#srvCreateOverlay').classList.add('open');
  setTimeout(() => $('#srvName').focus(), 60);
}
function closeSrvCreate() {
  if (state.srvWiz && state.srvWiz.creating) return toast('Use Cancel to stop the install', 'bad');
  $('#srvCreateOverlay').classList.remove('open');
  state.srvWiz = null;
}
function paintSrvSteps() {
  const box = $('#srvSteps');
  box.innerHTML = '';
  SRV_STEPS.forEach((label, i) => {
    const d = document.createElement('div');
    d.className = 'srv-step' + (i === state.srvWiz.step ? ' is-active' : '') + (i < state.srvWiz.step ? ' is-done' : '');
    d.innerHTML = '<span class="srv-step-n">' + (i + 1) + '</span><span>' + label + '</span>';
    box.appendChild(d);
  });
  $('#btnSrvBack').disabled = state.srvWiz.step === 0;
  $('#btnSrvNext').textContent = state.srvWiz.step === SRV_STEPS.length - 1 ? 'Create server' : 'Next';
}
function srvStep(n) {
  state.srvWiz.step = Math.max(0, Math.min(SRV_STEPS.length - 1, n));
  $$('#srvCreateOverlay .srv-pane').forEach((p) => { p.hidden = true; });
  const panes = ['name', 'software', 'resources', 'review'];
  const pane = $('#srvCreateOverlay .srv-pane[data-pane="' + panes[state.srvWiz.step] + '"]');
  if (pane) pane.hidden = false;
  paintSrvSteps();
  if (state.srvWiz.step === 1) initSrvSoftware();
  if (state.srvWiz.step === 2) initSrvResources();
  if (state.srvWiz.step === 3) paintSrvReview();
}
/* software step: loader chips (Vanilla/Fabric live, rest disabled with a
   "soon" note) + Minecraft version dropdown (newest release by default) */
function srvSoftwareLabel(sw) {
  return sw === 'fabric' ? 'Fabric' : 'Vanilla';
}
function initSrvSoftware() {
  const w = state.srvWiz;
  if (!w.software) w.software = 'vanilla';
  $$('#srvLoaderRow .chip').forEach((c) => {
    c.classList.toggle('is-active', c.dataset.loader === w.software);
  });
  if (!state.srvVerSelect) {
    try {
      state.srvVerSelect = new FancySelect($('#srvVersionWrap'), { searchable: true, placeholder: 'Newest release (auto)' });
      state.srvVerSelect.onChange = (v) => { if (state.srvWiz) state.srvWiz.version = v || null; };
    } catch (_) {}
  }
  let releases = [];
  try {
    const byType = state.manifestByType || {};
    releases = ((byType.release || []).map((v) => v.id || v.version || v).filter(Boolean));
  } catch (_) {}
  if (!releases.length) {
    try {
      const m = state.manifest || {};
      releases = ((m.versions || []).filter((v) => v && v.type === 'release').map((v) => v.id).filter(Boolean));
    } catch (_) {}
  }
  releases = [...new Set(releases)].slice(0, 30);
  try {
    if (state.srvVerSelect) {
      state.srvVerSelect.setItems(releases.map((id, i) => ({
        value: id, label: 'Minecraft ' + id, sub: i === 0 ? 'newest' : '', tag: i === 0 ? 'LATEST' : '',
      })));
      if (w.version && releases.includes(w.version)) state.srvVerSelect.setValue(w.version);
      else state.srvVerSelect.setValue(null);
    }
  } catch (_) {}
  const hint = $('#srvVersionHint');
  if (hint) {
    hint.innerHTML = releases.length
      ? 'Newest release is picked automatically — change it any time.'
      : 'Version list is offline — the newest release will be used automatically.';
  }
}
async function initSrvResources() {
  const hwLine = $('#srvHwLine');
  let hw = null;
  try {
    hw = await window.ws.srv.hardware();
  } catch (_) {}
  if (!hw) {
    hwLine.textContent = 'Could not read this PC — safe defaults will be used.';
    hw = { cpu: { model: 'Unknown', cores: 2 }, mem: { totalMB: 4096, freeMB: 2048 }, gpu: 'Unknown', disk: { freeMB: 10240 }, os: {} };
  }
  state.srvWiz.hw = hw;
  let rec = { ramMB: 2048, maxPlayers: 8, viewDistance: 8, simulationDistance: 6 };
  try {
    rec = await window.ws.srv.recommend();
  } catch (_) {}
  const w = state.srvWiz;
  if (!w.ram) {
    w.ram = rec.ramMB;
    w.players = rec.maxPlayers;
    w.view = rec.viewDistance;
    w.sim = rec.simulationDistance;
  }
  const gb = (m) => (m / 1024).toFixed(m % 1024 ? 1 : 0) + ' GB';
  hwLine.innerHTML = '<b>' + esc(hw.cpu.model) + '</b> · ' + hw.cpu.cores + ' cores · ' +
    gb(hw.mem.totalMB) + ' RAM (' + gb(hw.mem.freeMB) + ' free) · ' + esc(hw.gpu) +
    ' · ' + (hw.disk.freeMB > 1024 ? gb(hw.disk.freeMB) : hw.disk.freeMB + ' MB') + ' disk free<br>' +
    'Recommended: <b>' + gb(w.ram) + ' RAM</b> · ' + w.players + ' players · view ' + w.view + ' / sim ' + w.sim;
  const ram = $('#srvRamSlider');
  ram.min = '512';
  ram.max = String(Math.max(2048, Math.min(16384, Math.floor(hw.mem.totalMB * 0.75 / 256) * 256)));
  ram.step = '256';
  ram.value = String(Math.min(w.ram, Number(ram.max)));
  w.ram = Number(ram.value);
  $('#srvPlayersSlider').value = String(w.players);
  paintSrvSliderFills();
  $('#srvViewInput').value = String(w.view);
  $('#srvSimInput').value = String(w.sim);
  if (!$('#srvPortInput').value) $('#srvPortInput').value = '25565';
  paintSrvResiduum();
}
function paintSrvSliderFills() {
  for (const id of ['srvRamSlider', 'srvPlayersSlider']) {
    const el = document.getElementById(id);
    if (!el) continue;
    const min = Number(el.min);
    const max = Number(el.max);
    const v = Number(el.value);
    const pct = max > min ? ((v - min) / (max - min)) * 100 : 0;
    el.style.setProperty('--fill', Math.max(0, Math.min(100, pct)).toFixed(1) + '%');
  }
}
function paintSrvResiduum() {
  const w = state.srvWiz;
  w.ram = Number($('#srvRamSlider').value);
  w.players = Number($('#srvPlayersSlider').value);
  w.view = Math.max(2, Math.min(32, Number($('#srvViewInput').value) || 8));
  w.sim = Math.max(2, Math.min(16, Number($('#srvSimInput').value) || 6));
  w.port = Math.max(1024, Math.min(65535, Number($('#srvPortInput').value) || 25565));
  $('#srvRamVal').textContent = (w.ram / 1024).toFixed(w.ram % 1024 ? 1 : 0) + ' GB';
  $('#srvPlayersVal').textContent = w.players + ' players';
  paintSrvSliderFills();
  const hw = w.hw;
  const hint = $('#srvRamHint');
  if (hw && w.ram > Math.max(0, hw.mem.freeMB - 512)) {
    hint.innerHTML = 'Do not allocate more resources than your PC can safely provide — only <b>' +
      (hw.mem.freeMB / 1024).toFixed(1) + ' GB</b> free right now.';
  } else {
    hint.textContent = '';
  }
}
function paintSrvReview() {
  const w = state.srvWiz;
  if (!$('#srvMotd').value) $('#srvMotd').value = w.name + ' — Tree Client';
  if (w.onlineMode === undefined) {
    const mode = state.session ? state.session.mode : '';
    w.onlineMode = mode !== 'elyby' && mode !== 'offline';
  }
  $('#srvOnlineMode').checked = !!w.onlineMode;
  $('#srvReviewBox').innerHTML =
    '<b>' + esc(w.name || 'Server') + '</b> · Minecraft <b>' + esc(w.version || 'newest') + '</b> · ' + esc(srvSoftwareLabel(w.software)) +
    '<br>RAM <b>' + (w.ram / 1024).toFixed(w.ram % 1024 ? 1 : 0) + ' GB</b> · ' + w.players + ' players · ' +
    'view ' + w.view + ' / sim ' + w.sim + ' · port <b>' + w.port + '</b>' +
    (w.software === 'fabric' ? '<br>Mods drop straight into the server <b>mods</b> folder.' : '<br>Plain Mojang server jar — no mods needed.') +
    (w.region ? '<br>Preferred region: <b>' + esc(w.region) + '</b> (hosted on your PC)' : '') +
    '<br><span style="opacity:.75">Everything installs into the treeclient servers folder on this PC.</span>';
}
async function srvCreateNext() {
  const w = state.srvWiz;
  if (!w || w.creating) return;
  if (w.step === 0) {
    w.name = $('#srvName').value.trim().slice(0, 48);
    if (!w.name) return toast('Give your server a name', 'bad');
    w.region = ($('#srvRegionRow .chip.is-active') || {}).dataset?.region || '';
    w.stopOnClose = $('#srvStopOnClose').checked;
    return srvStep(1);
  }
  if (w.step === 1) {
    const active = $('#srvLoaderRow .chip.is-active:not([disabled])');
    w.software = (active && active.dataset.loader) || w.software || 'vanilla';
    if (state.srvVerSelect) w.version = state.srvVerSelect.getValue() || null;
    return srvStep(2);
  }
  if (w.step === 2) {
    paintSrvResiduum();
    const pf = await window.ws.srv.portfree({ port: w.port }).catch(() => ({ free: true }));
    if (!pf.free) {
      $('#srvPortHint').textContent = 'Port ' + w.port + ' is busy (' + (pf.reason || 'in use') + '). Pick another.';
      return;
    }
    $('#srvPortHint').textContent = '';
    return srvStep(3);
  }
  // review -> create
  w.motd = $('#srvMotd').value.trim().slice(0, 80);
  w.eula = $('#srvEula').checked;
  if (!w.eula) return toast('Accept the Mojang EULA to continue', 'bad');
  w.onlineMode = $('#srvOnlineMode').checked;
  w.creating = true;
  $('#btnSrvNext').disabled = true;
  $('#btnSrvCancelCreate').hidden = false;
  $('#srvCreateProgress').hidden = false;
  $('#srvCpLabel').textContent = 'Starting…';
  $('#srvCpLog').innerHTML = '';
  try {
    const r = await window.ws.srv.create({
      name: w.name, region: w.region,
      version: w.version || undefined, software: w.software || 'vanilla',
      ramMB: w.ram, maxPlayers: w.players, viewDistance: w.view, simDistance: w.sim,
      port: w.port, motd: w.motd || (w.name + ' — Tree Client'), eula: true,
      onlineMode: !!w.onlineMode, stopOnClose: w.stopOnClose,
    });
    if (r && r.cancelled) {
      $('#srvCpLabel').textContent = 'Cancelled.';
      toast('Server install cancelled', 'bad');
      w.creating = false;
      $('#btnSrvNext').disabled = false;
      $('#btnSrvCancelCreate').hidden = true;
      return;
    }
    if (!r || !r.ok) throw new Error((r && r.error) || 'Install failed.');
    $('#srvCreateOverlay').classList.remove('open');
    state.srvWiz = null;
    toast('Server "' + r.server.name + '" created — press Start when ready.');
    await loadServers();
    openSrvDash(r.server.id);
  } catch (err) {
    w.creating = false;
    $('#btnSrvNext').disabled = false;
    $('#btnSrvCancelCreate').hidden = true;
    srvCpLog('error: ' + (err.error || err.message || err), 'warn');
    $('#srvCpLabel').textContent = 'Install failed — see log.';
    toast((err.error || err.message || 'Install failed').slice(0, 90), 'bad', 5200);
  }
}
function srvCpLog(line, kind) {
  const box = $('#srvCpLog');
  if (!box) return;
  const div = document.createElement('div');
  div.textContent = line;
  if (kind) div.className = kind;
  box.appendChild(div);
  box.scrollTop = 99999;
}
let srvCpPending = null;
let srvCpScheduled = false;
function onSrvCreateProgress(p) {
  if (!state.srvWiz || !state.srvWiz.creating) {
    if (p && p.phase === 'log') srvCpLog(p.file, p.kind === 'warn' ? 'warn' : p.kind === 'sys' ? 'sys' : '');
    return;
  }
  if (p.phase === 'log') {
    srvCpLog(p.file, p.kind === 'warn' ? 'warn' : p.kind === 'sys' ? 'sys' : '');
    return;
  }
  srvCpPending = p;
  if (srvCpScheduled) return;
  srvCpScheduled = true;
  requestAnimationFrame(() => {
    srvCpScheduled = false;
    const q = srvCpPending;
    srvCpPending = null;
    if (!q) return;
    $('#srvCpLabel').textContent = q.phase === 'done' ? 'Ready' :
      q.phase === 'server' ? 'Downloading server…' :
      q.phase === 'java' ? 'Java runtime…' :
      q.phase === 'config' ? 'Writing configuration…' : 'Working…';
    $('#srvCpCounter').textContent = q.total ? ((q.current || 0) + ' / ' + q.total) : (q.note || q.file || '');
    const pct = { server: 55, java: 80, config: 92, done: 100 };
    $('#srvCpBar').style.width = (pct[q.phase] != null ? pct[q.phase] : 30) + '%';
  });
}
/* ================= social (friend chat) ================= */
state.social = { me: null, friends: [], activeHex: null, relays: [], poll: null };

function shortUid(s) {
  s = String(s || '');
  return s.length > 18 ? s.slice(0, 10) + '…' + s.slice(-6) : s;
}

function paintSocialBadge(total) {
  try {
    const n = Number(total) || 0;
    const text = n > 99 ? '99+' : String(n);
    const b = $('#socialBadge');
    if (b) { b.hidden = n <= 0; b.textContent = text; }
    const inbox = $('#inboxBadge');
    if (inbox) { inbox.hidden = n <= 0; inbox.textContent = text; }
  } catch (_) {}
}

async function syncSocialIdentity(silent) {
  if (!state.session) {
    state.social.me = null;
    return null;
  }
  try {
    const r = await window.ws.social.me();
    if (r && r.ok) {
      state.social.me = r;
      paintSocialBadge(r.unread || 0);
      const uid = $('#socialUid');
      if (uid) uid.value = r.uid || '';
      const chip = $('#socialRelayChip');
      if (chip) {
        chip.classList.toggle('online', !!r.online);
        chip.classList.toggle('offline', !r.online);
        const rt = $('#socialRelayText');
        if (rt) rt.textContent = r.online ? 'online' : 'offline';
      }
      return r;
    }
    if (!silent) toast('Chat offline: ' + ((r && r.error) || 'sign in first'), 'bad');
  } catch (_) {}
  return null;
}

function friendRow(f) {
  const el = document.createElement('div');
  el.className = 'acct-item friend-item' + (state.social.activeHex === f.hex ? ' is-active' : '');
  const initial = esc((f.name || '?').slice(0, 1).toUpperCase());
  // a real-looking Minecraft name gets the player head, anything else keeps
  // the letter avatar (broken images remove themselves, never a broken icon)
  const mcName = /^[A-Za-z0-9_]{2,16}$/.test(f.name || '') ? f.name : '';
  el.innerHTML =
    '<span class="acct-avatar friend-ava"><span class="f-letter">' + initial + '</span></span>' +
    '<span class="acct-names"><b>' + esc(f.name || shortUid(f.npub)) + '</b>' +
    '<i>' + esc(shortUid(f.npub)) + '</i></span>' +
    '<span class="acct-act">' +
    ((f.unread > 0) ? '<span class="friend-unread">' + (f.unread > 99 ? '99+' : f.unread) + '</span>' : '') +
    '<button class="acct-x" data-tip="Remove friend" title="Remove">×</button></span>';
  if (mcName) {
    try {
      const ava = el.querySelector('.friend-ava');
      const img = document.createElement('img');
      img.loading = 'lazy';
      img.alt = '';
      img.src = 'https://minotar.net/helm/' + encodeURIComponent(mcName) + '/64.png';
      img.addEventListener('error', () => { try { img.remove(); } catch (_) {} });
      ava.appendChild(img);
    } catch (_) {}
  }
  el.querySelector('.acct-names').addEventListener('click', () => openSocialChat(f.hex));
  el.querySelector('.acct-x').addEventListener('click', async (e) => {
    e.stopPropagation();
    try {
      const r = await window.ws.social.remove(f.npub);
      if (r && r.ok) { toast('Friend removed'); await loadSocialFriends(); }
      else toast((r && r.error) || 'Could not remove', 'bad');
    } catch (_) {}
  });
  return el;
}

async function loadSocialFriends() {
  const box = $('#socialFriendList');
  let friends = [];
  try {
    const r = await window.ws.social.friends();
    if (r && r.ok) {
      friends = r.friends || [];
      state.social.relays = r.relays || [];
      paintSocialBadge(r.unread || 0);
      const chip = $('#socialRelayChip');
      if (chip && state.social.me) {
        const up = (r.relays || []).some((x) => x.up);
        chip.classList.toggle('online', up);
        chip.classList.toggle('offline', !up);
        $('#socialRelayText').textContent = up ? 'online' : 'offline';
      }
    }
  } catch (_) {}
  state.social.friends = friends;
  try { renderFriendsRail(friends); } catch (_) {}
  if (!box) return;
  box.innerHTML = '';
  if (!friends.length) {
    box.innerHTML = '<div class="mp-empty">No friends yet — paste a UID above.</div>';
    return;
  }
  for (const f of friends) box.appendChild(friendRow(f));
}

function paintSocialChat(messages) {
  const log = $('#socialChatLog');
  if (!log) return;
  log.innerHTML = '';
  if (!messages || !messages.length) {
    log.innerHTML = '<div class="mp-empty">No conversation yet — say hi.</div>';
    return;
  }
  for (const m of messages) {
    const d = document.createElement('div');
    d.className = 'chat-msg ' + (m.d === 'out' ? 'out' : 'in');
    const when = m.at ? new Date(m.at) : null;
    d.innerHTML = esc(m.t || '') +
      '<span class="chat-time">' + (when ? when.toLocaleString() : '') + '</span>';
    log.appendChild(d);
  }
  try { log.scrollTop = log.scrollHeight; } catch (_) {}
}

async function openSocialChat(hex) {
  state.social.activeHex = hex;
  const f = (state.social.friends || []).find((x) => x.hex === hex);
  $('#socialChatTitle').textContent = f ? ('Chat · ' + (f.name || shortUid(f.npub))) : 'Chat';
  $('#socialChatSub').textContent = f ? shortUid(f.npub) : '';
  try {
    const r = await window.ws.social.history(hex, 100);
    paintSocialChat(r && r.ok ? r.messages : []);
  } catch (_) {
    paintSocialChat([]);
  }
  try {
    const rr = await window.ws.social.read(hex);
    if (rr && rr.ok) paintSocialBadge(rr.unread || 0);
  } catch (_) {}
  await loadSocialFriends();
}

async function sendSocialMsg() {
  const hex = state.social.activeHex;
  const inp = $('#socialMsgInput');
  if (!hex) return toast('Pick a friend first', 'bad');
  const text = (inp.value || '').trim();
  if (!text) return;
  inp.value = '';
  try {
    const r = await window.ws.social.send(hex, text);
    if (r && r.ok) {
      try {
        const h = await window.ws.social.history(hex, 100);
        paintSocialChat(h && h.ok ? h.messages : []);
      } catch (_) {}
    } else {
      toast((r && r.error) || 'Could not send', 'bad');
      inp.value = text;
    }
  } catch (_) {
    toast('Could not send', 'bad');
    inp.value = text;
  }
}

async function openSocialPage() {
  // React island owns the Social tab now; the vanilla panel below is only a
  // fallback when React fails to mount.
  if (!window.__socialReactMounted) {
    try { await ensureVendor('social'); } catch (_) {}
  }
  if (window.__socialReactMounted) return;
  if (!state.session) {
    const box = $('#socialFriendList');
    if (box) box.innerHTML = '<div class="mp-empty">Sign in to chat with friends.</div>';
    return;
  }
  await syncSocialIdentity(true);
  await loadSocialFriends();
  try {
    const bg = await window.ws.social.bgGet();
    const cb = $('#socialBgMode');
    if (cb) cb.checked = !bg || bg.on !== false;
  } catch (_) {}
  if (state.social.poll) clearInterval(state.social.poll);
  state.social.poll = setInterval(async () => {
    try {
      if (window.__socialReactMounted) return;
      if (!$('#page-social') || !$('#page-social').classList.contains('is-active')) return;
      await loadSocialFriends();
      if (state.social.activeHex) {
        const h = await window.ws.social.history(state.social.activeHex, 100);
        if (h && h.ok) paintSocialChat(h.messages);
      }
    } catch (_) {}
  }, 15000);
}

function bindSocial() {
  const on = (id, fn) => { try { const el = $(id); if (el) el.onclick = fn; } catch (_) {} };
  /* The chat stack (React + emoji + the island itself) is heavy and only Tree
     House needs it, so it is no longer parsed at startup. These two listeners
     live in the always-loaded shell instead: they keep the unread badge
     correct and warm the chat UI the moment a message actually arrives. */
  try {
    window.ws.on('social:dm', () => {
      try { ensureVendor('social').catch(() => {}); } catch (_) {}
      try {
        window.ws.social.status().then((st) => { if (st && st.ok) paintSocialBadge(st.unread || 0); }).catch(() => {});
      } catch (_) {}
    });
  } catch (_) {}
  try {
    window.ws.on('social:open', (p) => {
      try { ensureVendor('social').catch(() => {}); } catch (_) {}
      try { switchPage('social'); } catch (_) {}
      if (p && p.from) state.social.activeHex = p.from;
    });
  } catch (_) {}
  on('#btnCopyUid', async () => {
    const el = $('#socialUid');
    const v = (el && el.value) || '';
    if (!v) return toast('Sign in to get your UID', 'bad');
    try { await window.ws.app.copy(v); toast('UID copied — share it with friends'); }
    catch (_) { toast('Could not copy', 'bad'); }
  });
  on('#btnAddFriend', async () => {
    const inp = $('#socialAddInput');
    if (!inp) return;
    const v = (inp.value || '').trim();
    if (!v) return toast('Paste a friend UID first', 'bad');
    const hint = $('#socialAddHint');
    if (hint) hint.textContent = 'Adding…';
    try {
      const r = await window.ws.social.add(v);
      if (r && r.ok) {
        inp.value = '';
        if (hint) hint.textContent = 'Added ' + ((r.friend && r.friend.name) || 'friend') + '.';
        toast('Friend added');
        await loadSocialFriends();
        if (r.friend && r.friend.hex) openSocialChat(r.friend.hex);
      } else {
        if (hint) hint.textContent = '';
        toast((r && r.error) || 'Could not add friend', 'bad', 5000);
      }
    } catch (_) {
      if (hint) hint.textContent = '';
      toast('Could not add friend', 'bad');
    }
  });
  const sendBtn = $('#btnSendMsg');
  if (sendBtn) sendBtn.onclick = sendSocialMsg;
  const msgInp = $('#socialMsgInput');
  if (msgInp) msgInp.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); sendSocialMsg(); }
  });
  const bgEl = $('#socialBgMode');
  if (bgEl) bgEl.addEventListener('change', async (e) => {
    try { await window.ws.social.bgSet(!!e.target.checked); } catch (_) {}
    toast(e.target.checked ? 'Stays in tray for notifications' : 'Closing the window quits fully');
  });
  try {
    window.ws.social.autostartGet().then((az) => {
      const st = $('#startupLaunch');
      if (st) st.checked = !!(az && az.on);
    }).catch(() => {});
  } catch (_) {}
  const startupEl = $('#startupLaunch');
  if (startupEl) startupEl.addEventListener('change', async (e) => {
    try {
      const r = await window.ws.social.autostartSet(!!e.target.checked);
      if (!r || !r.ok) throw new Error((r && r.error) || 'failed');
      toast(e.target.checked ? 'Tree Client will start with Windows' : 'Automatic startup off');
    } catch (_) {
      e.target.checked = !e.target.checked;
      toast('Could not change startup setting', 'bad');
    }
  });
  try {
    window.ws.social.onDm(async (p) => {
      if (!p || !p.from) return;
      const friends = state.social.friends || [];
      const known = friends.find((f) => f.hex === p.from);
      // live-append only if chatting with the sender right now
      if (state.social.activeHex === p.from && $('#page-social') && $('#page-social').classList.contains('is-active')) {
        try {
          const h = await window.ws.social.history(p.from, 100);
          if (h && h.ok) paintSocialChat(h.messages);
          await window.ws.social.read(p.from);
        } catch (_) {}
      } else {
        toast('New message from ' + ((known && known.name) || shortUid(p.from)), 'ok', 5000);
      }
      await loadSocialFriends();
      try {
        const st = await window.ws.social.status().catch(() => null);
        if (st && st.ok) paintSocialBadge(st.unread || 0);
      } catch (_) {}
    });
  } catch (_) {}
}

function bindServerWizard() {
  $('#btnNewServer').onclick = openSrvCreate;
  $('#btnCloseSrvCreate').onclick = closeSrvCreate;
  $('#srvCreateOverlay').addEventListener('click', (e) => {
    if (e.target === $('#srvCreateOverlay')) closeSrvCreate();
  });
  $('#btnSrvBack').onclick = () => { if (state.srvWiz && !state.srvWiz.creating) srvStep(state.srvWiz.step - 1); };
  $('#btnSrvNext').onclick = srvCreateNext;
  $('#btnSrvCancelCreate').onclick = async () => {
    $('#btnSrvCancelCreate').disabled = true;
    try { await window.ws.srv.cancelCreate(); } catch (_) {}
  };
  const regions = $('#srvRegionRow');
  regions.innerHTML = '';
  SRV_REGIONS.forEach((r, i) => {
    const b = document.createElement('button');
    b.className = 'chip' + (i === 0 ? ' is-active' : '');
    b.dataset.region = r;
    b.textContent = (SRV_REGION_FLAG[r] || '') + ' ' + r;
    b.addEventListener('click', () => {
      $$('#srvRegionRow .chip').forEach((x) => x.classList.toggle('is-active', x === b));
    });
    regions.appendChild(b);
  });
  // loader chips: Vanilla/Fabric selectable, the rest visibly disabled
  $$('#srvLoaderRow .chip').forEach((b) => {
    b.addEventListener('click', () => {
      if (b.disabled) return;
      $$('#srvLoaderRow .chip').forEach((x) => x.classList.toggle('is-active', x === b));
      if (state.srvWiz) state.srvWiz.software = b.dataset.loader || 'vanilla';
    });
  });
  for (const id of ['srvRamSlider', 'srvPlayersSlider', 'srvViewInput', 'srvSimInput', 'srvPortInput']) {
    $('#' + id).addEventListener('input', paintSrvResiduum);
    $('#' + id).addEventListener('change', paintSrvResiduum);
  }
  $('#srvOnlineMode').addEventListener('change', (e) => {
    if (state.srvWiz) state.srvWiz.onlineMode = e.target.checked;
  });
  $('#lnkEula').onclick = (e) => {
    e.preventDefault();
    try {
      if (window.ws && window.ws.app && window.ws.app.openExternal) {
        window.ws.app.openExternal('https://aka.ms/MinecraftEULA').catch(() => window.open('https://aka.ms/MinecraftEULA', '_blank'));
      } else window.open('https://aka.ms/MinecraftEULA', '_blank');
    } catch (_) {}
  };
}

/* ================= server dashboard ================= */
function srvGet(id) {
  return (state.servers || []).find((s) => s.id === id) || null;
}
function openSrvDash(id) {
  const s = srvGet(id);
  if (!s) return;
  state.srvDash.id = id;
  state.srvDash.lines = [];
  state.srvDash.tab = 'overview';
  $$('#srvDashTabs .ctab').forEach((t) => t.classList.toggle('is-active', t.dataset.stab === 'overview'));
  $$('#srvDashOverlay .srv-pane').forEach((p) => { p.hidden = p.dataset.spane !== 'overview'; });
  $('#srvDashOverlay').classList.add('open');
  paintSrvHead();
  refreshSrvStats();
  loadSrvConsoleHistory();
  if (state.srvDash.poll) clearInterval(state.srvDash.poll);
  state.srvDash.poll = setInterval(() => {
    if (!$('#srvDashOverlay').classList.contains('open')) return;
    refreshSrvStats();
  }, 3000);
}
function closeSrvDash() {
  $('#srvDashOverlay').classList.remove('open');
  if (state.srvDash.poll) { clearInterval(state.srvDash.poll); state.srvDash.poll = null; }
  state.srvDash.id = null;
}
function paintSrvHead() {
  const s = srvGet(state.srvDash.id);
  if (!s) return;
  const st = srvStatusOf(s);
  $('#srvDashName').textContent = s.name;
  $('#srvDashBadge').textContent = s.version + ' · ' + s.software;
  const dot = $('#srvDashDot');
  dot.className = 'srv-dot ' + srvDotClass(st);
  /* Button states follow the same machine as the cards: Start shows its
     transitional label and stays disabled while starting/online. */
  const btnStart = $('#btnSrvStart');
  const btnStop = $('#btnSrvStop');
  const btnRestart = $('#btnSrvRestart');
  const btnKill = $('#btnSrvKill');
  if (btnStart) {
    btnStart.disabled = st !== 'offline';
    btnStart.textContent = st === 'starting' ? 'Starting…' : st === 'stopping' ? 'Stopping…' : st === 'online' ? 'Running' : 'Start';
  }
  if (btnStop) btnStop.disabled = !(st === 'online' || st === 'starting');
  if (btnRestart) btnRestart.disabled = st !== 'online';
  if (btnKill) btnKill.disabled = st === 'offline' || st === 'stopping';
}
function fmtUptime(ms) {
  if (!ms || ms <= 0) return '—';
  const s = Math.floor(ms / 1000);
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  if (h) return h + 'h ' + m + 'm';
  if (m) return m + 'm ' + (s % 60) + 's';
  return s + 's';
}
function fmtMB(mb) {
  if (mb == null) return '—';
  return mb >= 1024 ? (mb / 1024).toFixed(1) + ' GB' : mb + ' MB';
}
async function refreshSrvStats() {
  const s = srvGet(state.srvDash.id);
  if (!s) return;
  let st = null;
  try {
    const r = await window.ws.srv.stats(s.id);
    if (r.ok) st = r.stats;
  } catch (_) {}
  const online = st ? st.status !== 'offline' : srvStatusOf(s) !== 'offline';
  const players = st ? st.players : [];
  const statusWord = srvStatusLabel(st ? st.status : srvStatusOf(s));
  const grid = $('#srvStatGrid');
  grid.innerHTML =
    srvStatCard('Status', '<b class="' + (statusWord === 'Online' ? 'srv-ok' : statusWord === 'Offline' ? 'srv-bad' : 'srv-warn') + '">● ' + statusWord + '</b>' + (st && st.adopted ? ' (background)' : '')) +
    srvStatCard('Players', players.length + ' / ' + s.maxPlayers + (players.length ? '<br><span class="srv-dim">' + esc(players.slice(0, 6).join(', ')) + (players.length > 6 ? '…' : '') + '</span>' : '')) +
    srvStatCard('Server RAM', st && st.serverMB != null ? fmtMB(st.serverMB) + ' / ' + fmtMB(s.ramMB) : '— / ' + fmtMB(s.ramMB)) +
    srvStatCard('PC CPU', st && st.sysCpu != null ? st.sysCpu + '%' + (st.sysCpu >= 85 ? ' <b class="srv-bad">high</b>' : '') : '—') +
    srvStatCard('Uptime', fmtUptime(st ? st.uptime : 0)) +
    srvStatCard('Host', 'This PC' + (s.region ? '<br><span class="srv-dim">' + esc(s.region) + '</span>' : ''));
  const addr = srvJoinAddress(s);
  $('#srvAddrLine').innerHTML = addr
    ? 'Join: <b>' + esc(addr) + '</b> <span class="srv-dim">(' + esc(s.version) + ' · ' + esc(s.software) + ')</span>'
    : 'Start the server to get its join address.';
  // eula + stop-on-close reflect live state
  try {
    const e = await window.ws.srv.fileRead({ id: s.id, path: 'eula.txt' });
    $('#srvDashEula').checked = /eula\s*=\s*true/i.test(e.text || '');
  } catch (_) {}
  $('#srvDashStopOnClose').checked = s.stopOnClose !== false;
  if (state.srvDash.tab === 'players') paintSrvPlayers(players);
}
function srvStatCard(label, html) {
  return '<div class="srv-stat"><span class="srv-stat-l">' + label + '</span><span class="srv-stat-v">' + html + '</span></div>';
}
function srvJoinAddress(s) {
  const d = state.srvDash;
  if (d.shareAddrs && d.shareAddrs.length) return d.shareAddrs[0].addr;
  if (d.netAddrs && d.netAddrs.length) return d.netAddrs[0];
  return null;
}
async function runSrvDiag() {
  const s = srvGet(state.srvDash.id);
  if (!s) return;
  const box = $('#srvDiagBox');
  if (!box) return;
  box.textContent = 'Checking connection…';
  try {
    $('#srvDashLanCast').checked = s.lanBroadcast !== false;
  } catch (_) {}
  let d = null;
  try {
    const r = await window.ws.srv.diag(s.id);
    if (r.ok) d = r.diag;
  } catch (_) {}
  if (!d) {
    box.textContent = 'Connection check failed.';
    return;
  }
  const lines = [];
  if (d.status !== 'online') {
    lines.push('Server is <b>offline</b> — press Start first, then retest.');
  } else {
    lines.push(d.loopback.ok
      ? 'This PC reaches the server (<b class="srv-ok">connected in ' + d.loopback.ms + 'ms</b>).'
      : 'This PC CANNOT reach it (<b class="srv-bad">' + esc(d.loopback.error || 'refused') + '</b>) — still starting? Check the Console tab.');
    const lanOk = (d.lan || []).filter((x) => x.ok);
    const lanBad = (d.lan || []).filter((x) => !x.ok);
    if (lanOk.length) {
      lines.push('Wi-Fi players can reach it via <b>' + esc(lanOk.map((x) => x.ip + ':' + d.port).join(', ')) + '</b>.');
    } else if (lanBad.length) {
      lines.push('<b class="srv-bad">Wi-Fi players are blocked</b> — Windows Firewall is the usual cause: use “Allow through firewall”.');
    }
    if (String(d.onlineMode).toLowerCase() === 'true') {
      lines.push('Online mode is ON — offline/cracked clients get rejected. Turn it off in Settings for them (less secure).');
    }
    if (d.firewall === 'missing') lines.push('No firewall rule for port ' + d.port + ' — add one below if Wi-Fi joins fail.');
  }
  box.innerHTML = lines.join('<br>');
}
async function refreshSrvNet() {
  const s = srvGet(state.srvDash.id);
  if (!s) return;
  const box = $('#srvNetBox');
  const share = $('#srvShareBox');
  const upnpBox = $('#srvUpnpBox');
  box.textContent = 'Checking network…';
  upnpBox.textContent = 'Public join: checking…';
  let net = null;
  let up = null;
  try {
    net = await window.ws.srv.net({ port: s.port });
  } catch (_) {}
  try {
    up = await window.ws.srv.upnp({ op: 'status', port: s.port });
  } catch (_) {}
  if (!net) {
    box.textContent = 'Network check failed.';
    share.textContent = 'Start the server, then share an address below.';
    upnpBox.textContent = 'Public join: unavailable.';
    return;
  }
  // join addresses use this PC only: verified UPnP public IP, then LAN.
  // The raw public IP is shown as info (not a join option) — behind CGNAT
  // or without forwarding it never connects, and listing it misleads.
  const addrs = [];
  const upIP = up && up.ok && up.mapped && up.externalIP ? up.externalIP + ':' + s.port : null;
  if (upIP) addrs.push({ label: 'Public (UPnP verified)', addr: upIP });
  const lan = (net.localIPs && net.localIPs[0]) || null;
  if (lan) addrs.push({ label: 'This PC (same Wi-Fi)', addr: lan + ':' + s.port });
  state.srvDash.shareAddrs = addrs;
  state.srvDash.netAddrs = addrs.map((a) => a.addr);
  share.innerHTML = addrs.length
    ? addrs.map((a) => esc(a.label) + ': <b>' + esc(a.addr) + '</b>').join('<br>')
    : 'No join address detected yet.';
  const pubInfo = (!upIP && net.publicIP)
    ? '<br>Public IP ' + esc(net.publicIP) + ' <span class="srv-dim">(info only — joinable solely with port forwarding or UPnP)</span>' : '';
  let fw = 'Firewall: ' + (net.firewall === 'allowed' ? '<b class="srv-ok">rule present</b>' : net.firewall === 'missing' ? '<b class="srv-bad">no rule for port ' + s.port + '</b> — use the button below (asks first)' : 'unknown');
  box.innerHTML = 'Port <b>' + s.port + '</b>: ' + (net.portFree ? '<b class="srv-ok">free</b>' : '<b class="srv-bad">busy</b> ' + esc(net.portReason || '')) + '<br>' + fw + pubInfo;
  if (!up || !up.ok) {
    upnpBox.textContent = 'Public join: unavailable (' + ((up && up.error) || (up && up.reason) || 'no UPnP on this network') + '). Friends outside your Wi-Fi need manual port forwarding.';
  } else if (up.mapped && up.externalIP) {
    upnpBox.innerHTML = 'Public join: <b class="srv-ok">ON</b> — anyone can join at <b>' + esc(up.externalIP + ':' + s.port) + '</b>';
  } else {
    upnpBox.textContent = 'Public join: off. Enable it to map the port on the router automatically — then anyone can join.';
  }
}
/* console */
function srvLineClass(kind) {
  return kind === 'err' ? 'ln5' : kind === 'warn' ? 'ln4' : kind === 'sys' ? 'ln6' : 'ln2';
}
function paintSrvConsole() {
  const q = ($('#srvConsoleSearch').value || '').toLowerCase();
  const box = $('#srvConsole');
  const lines = state.srvDash.lines.filter((l) => !q || l.line.toLowerCase().includes(q));
  box.innerHTML = lines.length
    ? lines.map((l) => '<span class="' + srvLineClass(l.kind) + '">' + esc(l.line) + '</span>').join('\n')
    : '<span class="console-empty">No output yet — start the server.</span>';
  box.scrollTop = box.scrollHeight;
}
function appendSrvLine(p) {
  state.srvDash.lines.push({ time: p.time || Date.now(), kind: p.kind || 'out', line: String(p.line || '').slice(0, 2000) });
  if (state.srvDash.lines.length > 600) state.srvDash.lines.splice(0, state.srvDash.lines.length - 600);
  if (state.srvDash.tab === 'console') paintSrvConsole();
}
async function loadSrvConsoleHistory() {
  state.srvDash.lines = [];
  paintSrvConsole();
  try {
    const r = await window.ws.srv.history(state.srvDash.id);
    if (r.ok && r.lines) {
      state.srvDash.lines = r.lines.slice(-400);
      paintSrvConsole();
    }
  } catch (_) {}
}
async function srvSendCommand() {
  const inp = $('#srvCmdInput');
  const cmd = inp.value.trim();
  if (!cmd) return;
  inp.value = '';
  appendSrvLine({ time: Date.now(), kind: 'sys', line: '> ' + cmd });
  const r = await window.ws.srv.command({ id: state.srvDash.id, command: cmd }).catch((e) => ({ ok: false, error: String((e && e.message) || e) }));
  if (!r.ok) toast('Command failed: ' + (r.error || ''), 'bad');
}
/* players */
async function paintSrvPlayers(online) {
  const s = srvGet(state.srvDash.id);
  const onBox = $('#srvOnlineList');
  const onlineList = online || [];
  onBox.innerHTML = '';
  if (!onlineList.length) {
    onBox.innerHTML = '<div class="mp-empty">' + (srvStatusOf(s) === 'online' ? 'Nobody online right now.' : 'Server is offline.') + '</div>';
  }
  for (const name of onlineList) {
    const row = document.createElement('div');
    row.className = 'mp-card';
    row.innerHTML = '<div class="mp-meta"><div class="mp-title">' + esc(name) + '</div><div class="mp-sub">online</div></div>' +
      '<button class="btn btn-tonal btn-sm" data-a="kick">Kick</button>' +
      '<button class="btn btn-tonal btn-sm" data-a="op">OP</button>' +
      '<button class="btn btn-tonal btn-sm" data-a="deop">De-OP</button>' +
      '<button class="btn btn-tonal btn-sm danger" data-a="ban">Ban</button>';
    row.querySelectorAll('[data-a]').forEach((b) => b.addEventListener('click', () => srvPlayerAction(b.dataset.a, name)));
    onBox.appendChild(row);
  }
  try {
    const r = await window.ws.srv.lists(s.id);
    if (!r.ok) return;
    const wl = $('#srvWlList');
    wl.innerHTML = '';
    const wls = r.whitelist || [];
    wl.innerHTML = wls.length ? '' : '<div class="mp-empty">Whitelist is empty.</div>';
    for (const e of wls) {
      const row = document.createElement('div');
      row.className = 'mp-card';
      row.innerHTML = '<div class="mp-meta"><div class="mp-title">' + esc(e.name || e.uuid || '?') + '</div><div class="mp-sub">whitelisted</div></div>' +
        '<button class="btn btn-tonal btn-sm danger" data-a="unwl">Remove</button>';
      row.querySelector('[data-a]').addEventListener('click', () => srvPlayerAction('unwl', e.name || ''));
      wl.appendChild(row);
    }
    const ops = $('#srvOpsList');
    ops.innerHTML = '';
    const lines = [];
    for (const e of r.ops || []) lines.push({ t: (e.name || e.uuid || '?') + ' — OP', a: 'deop', n: e.name || '' });
    for (const e of r.bannedPlayers || []) lines.push({ t: (e.name || e.uuid || '?') + ' — banned', a: 'pardon', n: e.name || '' });
    if (!lines.length) ops.innerHTML = '<div class="mp-empty">No operators, no bans.</div>';
    for (const l of lines) {
      const row = document.createElement('div');
      row.className = 'mp-card';
      row.innerHTML = '<div class="mp-meta"><div class="mp-title">' + esc(l.t) + '</div><div class="mp-sub">entry</div></div>' +
        '<button class="btn btn-tonal btn-sm" data-a="' + l.a + '">' + (l.a === 'deop' ? 'De-OP' : 'Unban') + '</button>';
      row.querySelector('[data-a]').addEventListener('click', () => srvPlayerAction(l.a, l.n));
      ops.appendChild(row);
    }
  } catch (_) {}
}
async function srvPlayerAction(act, name) {
  if (!name) return toast('Pick a player first', 'bad');
  const cmds = {
    kick: 'kick ' + name, op: 'op ' + name, deop: 'deop ' + name, ban: 'ban ' + name,
    pardon: 'pardon ' + name, unwl: 'whitelist remove ' + name, wladd: 'whitelist add ' + name,
  };
  if (act === 'ban' && !await window.tcConfirm('Ban "' + name + '"?')) return;
  const cmd = cmds[act];
  if (!cmd) return;
  const r = await window.ws.srv.command({ id: state.srvDash.id, command: cmd }).catch(() => ({ ok: false }));
  if (!r.ok) return toast('Server must be online for that', 'bad');
  toast('Sent: ' + cmd);
  setTimeout(() => { if (state.srvDash.tab === 'players') paintSrvPlayers(); }, 1200);
}
/* files */
async function paintSrvFiles() {
  const s = srvGet(state.srvDash.id);
  const rel = $('#srvFilePath').value.trim() || '.';
  const box = $('#srvFileList');
  $('#srvFileEditor').hidden = true;
  try {
    const r = await window.ws.srv.files({ id: s.id, dir: rel });
    if (!r.ok) throw new Error(r.error);
    $('#srvFilePath').value = r.dir;
    box.innerHTML = '';
    if (r.dir !== '.') {
      const up = document.createElement('div');
      up.className = 'mp-card pickable';
      up.innerHTML = '<div class="mp-meta"><div class="mp-title">… up</div></div>';
      up.addEventListener('click', () => { $('#srvFilePath').value = r.dir.split('/').slice(0, -1).join('/') || '.'; paintSrvFiles(); });
      box.appendChild(up);
    }
    for (const e of r.entries) {
      const row = document.createElement('div');
      row.className = 'mp-card pickable';
      row.innerHTML = '<div class="mp-meta"><div class="mp-title">' + esc(e.name) + '</div>' +
        '<div class="mp-sub">' + (e.dir ? 'folder' : fmtBytes(e.size)) + '</div></div>';
      row.addEventListener('click', () => {
        const p = (r.dir === '.' ? '' : r.dir + '/') + e.name;
        if (e.dir) { $('#srvFilePath').value = p; paintSrvFiles(); }
        else openSrvFileEditor(p);
      });
      box.appendChild(row);
    }
  } catch (err) {
    box.innerHTML = '<div class="mp-empty">' + esc(err.message || 'Cannot list files.') + '</div>';
  }
}
async function openSrvFileEditor(rel) {
  const s = srvGet(state.srvDash.id);
  try {
    const r = await window.ws.srv.fileRead({ id: s.id, path: rel });
    if (!r.ok) throw new Error(r.error);
    $('#srvEditName').textContent = rel;
    $('#srvEditText').value = r.text;
    $('#srvFileEditor').hidden = false;
    $('#srvFileEditor').scrollIntoView({ block: 'nearest' });
  } catch (err) {
    toast(err.message || 'Cannot open file', 'bad');
  }
}
/* settings */
const SRV_PROP_FIELDS = [
  ['motd', 'MOTD', 'text', 80], ['max-players', 'Max players', 'number', null],
  ['view-distance', 'View distance', 'number', null], ['simulation-distance', 'Simulation distance', 'number', null],
  ['gamemode', 'Gamemode', 'select:survival,creative,adventure,spectator', null],
  ['difficulty', 'Difficulty', 'select:peaceful,easy,normal,hard', null],
  ['pvp', 'PvP', 'bool', null], ['online-mode', 'Online mode', 'bool', null],
  ['white-list', 'Whitelist', 'bool', null], ['spawn-protection', 'Spawn protection', 'number', null],
  ['allow-nether', 'Allow Nether', 'bool', null], ['spawn-animals', 'Spawn animals', 'bool', null],
  ['spawn-monsters', 'Spawn monsters', 'bool', null],
];
async function paintSrvSettings() {
  const s = srvGet(state.srvDash.id);
  if (!s) return;
  // identity block: logo, name, port
  $('#srvNameInput').value = s.name || '';
  $('#srvPortInput2').value = String(s.port || 25565);
  $('#srvIdentityMsg').textContent = '';
  try {
    const ic = await window.ws.srv.iconGet(s.id);
    const img = $('#srvIconPrev');
    if (ic.ok && ic.dataUrl) img.src = ic.dataUrl;
    else img.removeAttribute('src');
  } catch (_) {}
  const grid = $('#srvSettingsGrid');
  grid.innerHTML = '<div class="mp-empty">Loading…</div>';
  try {
    const r = await window.ws.srv.propsGet(s.id);
    if (!r.ok) throw new Error(r.error);
    const cur = r.props || {};
    grid.innerHTML = '';
    for (const [key, label, kind] of SRV_PROP_FIELDS) {
      const wrap = document.createElement('div');
      const val = cur[key] != null ? String(cur[key]) : '';
      if (kind === 'bool') {
        wrap.innerHTML = '<label class="switch-row"><span class="switch"><input type="checkbox" data-prop="' + key + '"' + (val === 'true' ? ' checked' : '') + ' /><span class="switch-track"><span class="switch-thumb"></span></span></span><span class="switch-label">' + label + '</span></label>';
      } else if (String(kind).startsWith('select:')) {
        const opts = String(kind).slice(7).split(',');
        wrap.innerHTML = '<label class="lab">' + label + '</label><select class="input" data-prop="' + key + '">' +
          opts.map((o) => '<option value="' + o + '"' + (val === o ? ' selected' : '') + '>' + o + '</option>').join('') + '</select>';
      } else if (kind === 'number') {
        wrap.innerHTML = '<label class="lab">' + label + '</label><input class="input" type="number" data-prop="' + key + '" value="' + esc(val) + '" />';
      } else {
        wrap.innerHTML = '<label class="lab">' + label + '</label><input class="input" data-prop="' + key + '" value="' + esc(val) + '" maxlength="80" />';
      }
      grid.appendChild(wrap);
    }
  } catch (err) {
    grid.innerHTML = '<div class="mp-empty">' + esc(err.message || 'Cannot load settings.') + '</div>';
  }
}
/* backups + world */
async function paintSrvBackups() {
  const s = srvGet(state.srvDash.id);
  const box = $('#srvBackupList');
  box.innerHTML = '<div class="mp-empty">Loading…</div>';
  try {
    const r = await window.ws.srv.backupList(s.id);
    const list = (r.ok && r.backups) || [];
    box.innerHTML = list.length ? '' : '<div class="mp-empty">No backups yet — they stay on this PC.</div>';
    for (const b of list) {
      const row = document.createElement('div');
      row.className = 'mp-card';
      row.innerHTML = '<div class="mp-meta"><div class="mp-title">' + esc(b.name) + '</div>' +
        '<div class="mp-sub">' + fmtBytes(b.size) + ' · ' + new Date(b.mtime).toLocaleString() + '</div></div>' +
        '<button class="btn btn-tonal btn-sm" data-a="restore">Restore</button>' +
        '<button class="btn btn-tonal btn-sm danger" data-a="del">Delete</button>';
      row.querySelector('[data-a=restore]').addEventListener('click', async () => {
        if (srvStatusOf(s) !== 'offline') return toast('Stop the server before restoring', 'bad');
        if (!await window.tcConfirm('Restore "' + b.name + '" over the current world?')) return;
        const rr = await window.ws.srv.backupRestore({ id: s.id, name: b.name });
        if (!rr.ok) return toast('Restore failed: ' + (rr.error || ''), 'bad');
        toast('Backup restored');
      });
      row.querySelector('[data-a=del]').addEventListener('click', async () => {
        if (!await window.tcConfirm('Delete backup "' + b.name + '"?')) return;
        await window.ws.srv.backupDelete({ id: s.id, name: b.name });
        paintSrvBackups();
      });
      box.appendChild(row);
    }
  } catch (_) {
    box.innerHTML = '<div class="mp-empty">Cannot list backups.</div>';
  }
}
function bindServerDash() {
  $('#btnCloseSrvDash').onclick = closeSrvDash;
  $('#srvDashOverlay').addEventListener('click', (e) => {
    if (e.target === $('#srvDashOverlay')) closeSrvDash();
  });
  $$('#srvDashTabs .ctab').forEach((t) => t.addEventListener('click', () => {
    state.srvDash.tab = t.dataset.stab;
    $$('#srvDashTabs .ctab').forEach((x) => x.classList.toggle('is-active', x === t));
    $$('#srvDashOverlay .srv-pane').forEach((p) => { p.hidden = p.dataset.spane !== t.dataset.stab; });
    if (t.dataset.stab === 'console') paintSrvConsole();
    if (t.dataset.stab === 'players') paintSrvPlayers();
    if (t.dataset.stab === 'files') paintSrvFiles();
    if (t.dataset.stab === 'settings') paintSrvSettings();
    if (t.dataset.stab === 'backups') paintSrvBackups();
    if (t.dataset.stab === 'share') { refreshSrvNet(); runSrvDiag(); }
    if (t.dataset.stab === 'overview') refreshSrvStats();
  }));
  $('#btnSrvStart').onclick = async () => {
    const s = srvGet(state.srvDash.id);
    if (!s) return;
    const r = await window.ws.srv.start(s.id);
    if (!r.ok) toast('Could not start: ' + (r.error || ''), 'bad', 6000);
    else toast(s.name + ' starting…');
    refreshSrvStats();
  };
  $('#btnSrvStop').onclick = async () => {
    const s = srvGet(state.srvDash.id);
    if (!s) return;
    toast('Stopping…');
    await window.ws.srv.stop(s.id);
    refreshSrvStats();
  };
  $('#btnSrvRestart').onclick = async () => {
    const s = srvGet(state.srvDash.id);
    if (!s) return;
    toast('Restarting…');
    const r = await window.ws.srv.restart(s.id);
    if (!r.ok) toast('Restart failed: ' + (r.error || ''), 'bad');
    refreshSrvStats();
  };
  $('#btnSrvKill').onclick = async () => {
    const s = srvGet(state.srvDash.id);
    if (!s) return;
    if (!await window.tcConfirm('Force kill "' + s.name + '"? Unsaved world data may be lost.')) return;
    await window.ws.srv.kill(s.id);
    refreshSrvStats();
  };
  $('#btnSrvTps').onclick = async () => {
    const s = srvGet(state.srvDash.id);
    if (!s) return;
    toast('Asking the server for TPS…');
    const r = await window.ws.srv.tps(s.id).catch((e) => ({ ok: false, error: String((e && e.message) || e) }));
    if (!r.ok) return toast(r.error || 'TPS unavailable', 'bad');
    toast('TPS 1m/5m/15m: ' + r.tps.tps1 + ' / ' + r.tps.tps5 + ' / ' + r.tps.tps15);
  };
  $('#srvDashEula').addEventListener('change', async (e) => {
    const s = srvGet(state.srvDash.id);
    if (!s) return;
    if (e.target.checked && !await window.tcConfirm('Accept the Mojang EULA (https://aka.ms/MinecraftEULA) for this server?')) {
      e.target.checked = false;
      return;
    }
    await window.ws.srv.eula({ id: s.id, agree: e.target.checked });
    toast(e.target.checked ? 'EULA accepted' : 'EULA revoked — the server cannot start');
  });
  $('#srvDashStopOnClose').addEventListener('change', async (e) => {
    const s = srvGet(state.srvDash.id);
    if (!s) return;
    await window.ws.srv.update(s.id, { stopOnClose: e.target.checked });
    s.stopOnClose = e.target.checked;
  });
  $('#srvConsoleSearch').addEventListener('input', paintSrvConsole);
  $('#btnSrvConsoleCopy').onclick = () => {
    const t = state.srvDash.lines.map((l) => l.line).join('\n');
    try {
      if (window.ws && window.ws.app && window.ws.app.copy) window.ws.app.copy(t).catch(() => {});
      else throw new Error();
      toast('Console copied');
    } catch (_) {
      toast('Copy failed', 'bad');
    }
  };
  $('#btnSrvConsoleClear').onclick = () => { state.srvDash.lines = []; paintSrvConsole(); };
  $('#btnSrvLogSave').onclick = async () => {
    const r = await window.ws.srv.saveLog(state.srvDash.id);
    if (!r.ok && !r.cancelled) toast('Save failed: ' + (r.error || ''), 'bad');
    else if (r.ok) toast('Log saved');
  };
  $('#btnSrvSendCmd').onclick = srvSendCommand;
  $('#srvCmdInput').addEventListener('keydown', (e) => { if (e.key === 'Enter') srvSendCommand(); });
  $('#btnSrvWlAdd').onclick = () => {
    const n = $('#srvWlName').value.trim();
    if (!n) return toast('Type a player name', 'bad');
    srvPlayerAction('wladd', n);
  };
  $('#btnSrvWlToggle').onclick = async () => {
    const r = await window.ws.srv.propsGet(state.srvDash.id).catch(() => null);
    const cur = r && r.ok && r.props ? String(r.props['white-list'] || 'false') : 'false';
    const cmd = cur === 'true' ? 'whitelist off' : 'whitelist on';
    const rr = await window.ws.srv.command({ id: state.srvDash.id, command: cmd }).catch(() => ({ ok: false }));
    toast(rr.ok ? 'Sent: ' + cmd : 'Server must be online for that', rr.ok ? 'ok' : 'bad');
  };
  $('#btnSrvFileGo').onclick = paintSrvFiles;
  $('#srvFilePath').addEventListener('keydown', (e) => { if (e.key === 'Enter') paintSrvFiles(); });
  $('#btnSrvFolderOpen').onclick = () => window.ws.srv.openFolder({ id: state.srvDash.id, dir: $('#srvFilePath').value.trim() || '.' });
  $('#btnSrvFileSave').onclick = async () => {
    const r = await window.ws.srv.fileSave({ id: state.srvDash.id, path: $('#srvEditName').textContent, text: $('#srvEditText').value });
    if (!r.ok) return toast('Save failed: ' + (r.error || ''), 'bad');
    toast('File saved — restart the server if it reads this at boot');
  };
  $('#btnSrvFileDel').onclick = async () => {
    const rel = $('#srvEditName').textContent;
    if (!rel || !await window.tcConfirm('Delete "' + rel + '"?')) return;
    const r = await window.ws.srv.fileDelete({ id: state.srvDash.id, path: rel });
    if (!r.ok) return toast('Delete failed: ' + (r.error || ''), 'bad');
    toast('Deleted');
    paintSrvFiles();
  };
  $('#btnSrvSettingsSave').onclick = async () => {
    const patch = {};
    $$('#srvSettingsGrid [data-prop]').forEach((el) => {
      const k = el.dataset.prop;
      patch[k] = el.type === 'checkbox' ? (el.checked ? 'true' : 'false') : el.value;
    });
    const r = await window.ws.srv.propsSave({ id: state.srvDash.id, patch });
    if (!r.ok) return toast('Save failed: ' + (r.error || ''), 'bad');
    toast(r.restart ? 'Saved — restart required' : 'Saved');
  };
  $('#btnSrvBackupNow').onclick = async () => {
    toast('Backing up world…');
    const r = await window.ws.srv.backupCreate(state.srvDash.id);
    if (!r.ok) return toast('Backup failed: ' + (r.error || ''), 'bad');
    toast('Backup saved: ' + r.file);
    paintSrvBackups();
  };
  $('#btnSrvWorldReset').onclick = async () => {
    const s = srvGet(state.srvDash.id);
    if (srvStatusOf(s) !== 'offline') return toast('Stop the server first', 'bad');
    if (!await window.tcConfirm('Delete ALL world folders of "' + s.name + '"? Back up first if it matters.')) return;
    const r = await window.ws.srv.worldReset(s.id);
    if (!r.ok) return toast('Reset failed: ' + (r.error || ''), 'bad');
    toast('World reset — a fresh world generates on start');
    paintSrvFiles();
  };
  $('#btnSrvWorldImport').onclick = async () => {
    const s = srvGet(state.srvDash.id);
    if (srvStatusOf(s) !== 'offline') return toast('Stop the server first', 'bad');
    const pick = await window.ws.srv.chooseFolder();
    if (pick.canceled) return;
    const r = await window.ws.srv.worldImport({ id: s.id, path: pick.path });
    if (!r.ok) return toast('Import failed: ' + (r.error || ''), 'bad', 6000);
    toast('World added — press Start to play it');
    paintSrvFiles();
  };
  $('#btnSrvWorldImportZip').onclick = async () => {
    const s = srvGet(state.srvDash.id);
    if (srvStatusOf(s) !== 'offline') return toast('Stop the server first', 'bad');
    const pick = await window.ws.srv.chooseZip();
    if (pick.canceled) return;
    toast('Importing world zip…');
    const r = await window.ws.srv.worldImportZip({ id: s.id, path: pick.path });
    if (!r.ok) return toast('Import failed: ' + (r.error || ''), 'bad', 6000);
    toast('World added — press Start to play it');
    paintSrvFiles();
    paintSrvBackups();
  };
  $('#btnSrvWorldExport').onclick = async () => {
    const r = await window.ws.srv.worldExport(state.srvDash.id);
    if (!r.ok) return toast('Export failed: ' + (r.error || ''), 'bad');
    toast('Exported: ' + r.file + ' (in backups)');
    paintSrvBackups();
  };
  $('#btnSrvCopyAddr').onclick = () => {
    const a = (state.srvDash.netAddrs && state.srvDash.netAddrs[0]) || '';
    if (!a) return toast('Start the server and open Share first', 'bad');
    try { window.ws.app.copy(a).catch(() => {}); toast('Address copied'); } catch (_) {}
  };
  $('#btnSrvCopyIp').onclick = () => {
    const a = srvJoinAddress(srvGet(state.srvDash.id)) || '';
    if (!a) return toast('Start the server and open Share first', 'bad');
    try { window.ws.app.copy(a).catch(() => {}); toast('IP copied: ' + a); } catch (_) {}
  };
  $('#btnSrvDiagRetest').onclick = () => {
    refreshSrvNet();
    runSrvDiag();
  };
  $('#srvDashLanCast').addEventListener('change', async (e) => {
    const s = srvGet(state.srvDash.id);
    if (!s) return;
    await window.ws.srv.update(s.id, { lanBroadcast: e.target.checked });
    s.lanBroadcast = e.target.checked;
    toast(e.target.checked ? 'Server shows on LAN scans' : 'LAN broadcast off');
  });
  $('#btnSrvCopyInvite').onclick = () => {
    const s = srvGet(state.srvDash.id);
    if (!s) return;
    const a = (state.srvDash.netAddrs && state.srvDash.netAddrs[0]) || ('localhost:' + s.port);
    const txt = 'Join my Minecraft server "' + s.name + '" (' + s.version + ' ' + s.software + '): ' + a;
    try { window.ws.app.copy(txt).catch(() => {}); toast('Invite copied'); } catch (_) {}
  };
  $('#btnSrvFwAdd').onclick = async () => {
    const s = srvGet(state.srvDash.id);
    if (!s) return;
    if (!await window.tcConfirm('Add a Windows Firewall rule allowing TCP port ' + s.port + ' in? (Needs admin. Nothing else changes.)')) return;
    const r = await window.ws.srv.firewallAdd({ port: s.port });
    if (!r.ok) return toast(r.error || 'Could not add the rule', 'bad', 6000);
    toast('Firewall rule added');
    refreshSrvNet();
  };
  $('#btnSrvIconUp').onclick = () => $('#srvIconFile').click();
  $('#srvIconFile').addEventListener('change', async (e) => {
    const f = e.target.files && e.target.files[0];
    e.target.value = '';
    if (!f) return;
    try {
      const dataUrl = await readFileAsDataURL(f);
      if (!/^data:image\/png;base64,/.test(dataUrl)) return toast('Upload a PNG file', 'bad');
      const img = await loadImageEl(dataUrl);
      if (!(img.width === 64 && img.height === 64)) return toast('Logo must be 64×64 pixels', 'bad');
      const r = await window.ws.srv.iconSave({ id: state.srvDash.id, dataUrl });
      if (!r.ok) throw new Error(r.error);
      $('#srvIconPrev').src = dataUrl;
      toast('Logo saved — shows in the multiplayer list');
    } catch (err) {
      toast((err && err.message) || 'Logo upload failed', 'bad');
    }
  });
  $('#btnSrvIconDel').onclick = async () => {
    await window.ws.srv.iconRemove(state.srvDash.id);
    $('#srvIconPrev').removeAttribute('src');
    toast('Logo removed');
  };
  $('#btnSrvIdentitySave').onclick = async () => {
    const s = srvGet(state.srvDash.id);
    if (!s) return;
    const patch = {
      name: $('#srvNameInput').value.trim(),
      port: Number($('#srvPortInput2').value),
    };
    const r = await window.ws.srv.update(s.id, patch);
    if (!r.ok) {
      $('#srvIdentityMsg').textContent = '';
      return toast('Save failed: ' + (r.error || ''), 'bad');
    }
    Object.assign(s, r.server);
    $('#srvIdentityMsg').textContent = '';
    paintSrvHead();
    loadServers();
    toast(r.restart ? 'Saved — restart the server for the port' : 'Identity saved');
  };
  $('#btnSrvUpnpOn').onclick = async () => {
    const s = srvGet(state.srvDash.id);
    if (!s) return;
    $('#srvUpnpBox').textContent = 'Public join: asking the router…';
    const r = await window.ws.srv.upnp({ op: 'map', port: s.port });
    if (!r.ok) {
      $('#srvUpnpBox').textContent = 'Public join: unavailable.';
      return toast(r.error || 'UPnP failed', 'bad', 6000);
    }
    toast('Port mapped — anyone can join at ' + ((r.externalIP || '') + ':' + s.port));
    refreshSrvNet();
  };
  $('#btnSrvUpnpOff').onclick = async () => {
    const s = srvGet(state.srvDash.id);
    if (!s) return;
    await window.ws.srv.upnp({ op: 'unmap', port: s.port });
    toast('Router mapping removed');
    refreshSrvNet();
  };
  $('#btnSrvProxyFix').onclick = async () => {
    const s = srvGet(state.srvDash.id);
    if (!s) return;
    toast('Checking cross-version plugins…');
    const r = await window.ws.srv.proxy(s.id).catch((e) => ({ ok: false, error: String((e && e.message) || e) }));
    if (!r.ok) return toast(r.error || 'Not available for this server', 'bad', 6000);
    if (r.already) return toast('Already set — any client version can join');
    toast('Installed: ' + (r.installed || []).join(', ') + ' — restart to apply');
  };
}

/* ================= init ================= */
boot();
