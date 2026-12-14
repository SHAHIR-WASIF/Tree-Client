/* ws-bridge.js — the IPC seam, re-pointed.
 *
 * preload.js used to build window.ws out of contextBridge + ipcRenderer. The
 * renderer is byte-identical, so this file rebuilds the same object with the
 * same twelve namespaces and the same one-shot `on` subscriber — except every
 * call now crosses into the Go service through the Wails 3 runtime instead of
 * Electron's ipcMain.
 *
 * Two things this file owns that preload.js did not:
 *   1. tcshot:// — Electron registered a custom protocol. The page is served
 *      over http now, so those URLs are rewritten onto the same-origin handler
 *      at /__tcshot (see ShotPath in internal/hub/instance.go).
 *   2. Late runtime — the renderer calls boot() at parse time. If the Wails
 *      runtime module has not finished evaluating yet, calls queue on a ready
 *      promise instead of throwing.
 *   3. Native chrome — the webview's own right-click menu, alert bars and
 *      browser-naming user agent never surface. window.tcConfirm is the
 *      in-app replacement for the native dialogs (see "native chrome").
 */
(function () {
  'use strict';

  /* --------------------------------- runtime -------------------------------- */

  // Built by bindings.go as packagePath + "." + typeName + "." + methodName.
  var CANDIDATES = ['treeclient/internal/hub.Hub.Invoke', 'Hub.Invoke'];
  var chosen = null;      // the FQN that answered first, cached for the session
  var readyPromise = null;

  function runtime() {
    var w = typeof window !== 'undefined' ? window.wails : null;
    return w && w.Call && typeof w.Call.ByName === 'function' ? w.Call : null;
  }

  function events() {
    var w = typeof window !== 'undefined' ? window.wails : null;
    return w && w.Events ? w.Events : null;
  }

  // ready() settles once window.wails.Call exists. The poll is 10 ms so the
  // first boot-time invokes land in the same frame as the module evaluation.
  function ready() {
    if (runtime()) return Promise.resolve(runtime());
    if (!readyPromise) {
      readyPromise = new Promise(function (resolve) {
        var tries = 0;
        (function poll() {
          var rt = runtime();
          if (rt) return resolve(rt);
          if (++tries > 900) return resolve(null);
          setTimeout(poll, 10);
        })();
      });
    }
    return readyPromise;
  }

  // A rejected candidate that means "this method does not exist" is the only
  // case worth trying the next spelling for; anything else is a real handler
  // error and belongs to the caller.
  function missingMethod(err) {
    var text = String((err && (err.message || err.error)) || err || '');
    return /not found|unknown method|no such method|method .*does not exist/i.test(text);
  }

  function decode(raw) {
    if (raw === null || raw === undefined) return null;
    if (typeof raw !== 'string') return raw;
    try {
      return JSON.parse(raw);
    } catch (_) {
      return raw;
    }
  }

  // invoke(channel, args) — the moral equivalent of ipcRenderer.invoke.
  function invoke(channel, args) {
    var body = JSON.stringify(args || []);
    return ready().then(function (rt) {
      if (!rt) throw new Error('The launcher backend is still starting.');
      if (chosen) return rt.ByName(chosen, channel, body);
      var i = 0;
      function attempt() {
        if (i >= CANDIDATES.length) {
          throw new Error('No bound launcher method answered for ' + channel + '.');
        }
        var fqn = CANDIDATES[i++];
        return rt.ByName(fqn, channel, body).then(function (res) {
          chosen = fqn;
          return res;
        }, function (err) {
          if (missingMethod(err)) return attempt();
          throw err;
        });
      }
      return attempt();
    }).then(decode);
  }

  /* -------------------------------- subscribe ------------------------------- */

  // Same allow-list preload.js enforced; an unknown channel is a silent no-op
  // rather than a listener that never fires.
  var ALLOWED = [
    'mc:log', 'mc:status', 'progress', 'srv:log', 'srv:status',
    'social:dm', 'social:open', 'app:win-state', 'app:launchRequest',
  ];

  function subscribe(channel, callback) {
    if (ALLOWED.indexOf(channel) === -1) return function () {};
    if (typeof callback !== 'function') return function () {};
    var off = null;
    var cancelled = false;

    ready().then(function () {
      if (cancelled) return;
      var ev = events();
      if (!ev) return;
      // Go emits on "tc:" + channel; the payload is the event's data field.
      off = ev.On('tc:' + channel, function (e) {
        callback(e && e.data !== undefined ? e.data : null);
      });
    });

    return function () {
      cancelled = true;
      if (typeof off === 'function') {
        try { off(); } catch (_) {}
      }
      off = null;
    };
  }

  /* ---------------------------------- tcshot -------------------------------- */

  var SHOT_PATH = '/__tcshot';

  // tcshot://shot/?id=X&n=Y&t=1  ->  /__tcshot?id=X&n=Y&t=1
  function rewriteShot(url) {
    if (typeof url !== 'string' || url.indexOf('tcshot://') !== 0) return url;
    var rest = url.slice('tcshot://'.length);
    var q = rest.indexOf('?');
    return SHOT_PATH + (q >= 0 ? rest.slice(q) : '');
  }

  // Inline markup: the tile builder composes <img src="tcshot://shot/?..."> as
  // a string and assigns it to innerHTML, so the setter rewrites the substring.
  function rewriteMarkup(html) {
    if (typeof html !== 'string' || html.indexOf('tcshot://') === -1) return html;
    return html
      .split('tcshot://shot/?').join(SHOT_PATH + '?')
      .split('tcshot://shot?').join(SHOT_PATH + '?');
  }

  function patchDOM() {
    if (typeof HTMLImageElement !== 'undefined') {
      var srcDesc = Object.getOwnPropertyDescriptor(HTMLImageElement.prototype, 'src');
      if (srcDesc && srcDesc.set && srcDesc.get) {
        Object.defineProperty(HTMLImageElement.prototype, 'src', {
          configurable: true,
          enumerable: srcDesc.enumerable,
          get: srcDesc.get,
          set: function (value) { srcDesc.set.call(this, rewriteShot(value)); },
        });
      }
    }

    if (typeof Element !== 'undefined') {
      var htmlDesc = Object.getOwnPropertyDescriptor(Element.prototype, 'innerHTML');
      if (htmlDesc && htmlDesc.set && htmlDesc.get) {
        Object.defineProperty(Element.prototype, 'innerHTML', {
          configurable: true,
          enumerable: htmlDesc.enumerable,
          get: htmlDesc.get,
          set: function (value) {
            htmlDesc.set.call(this, typeof value === 'string' ? rewriteMarkup(value) : value);
          },
        });
      }

      // setAttribute('src', tcshot://...) and style background images.
      var setAttr = Element.prototype.setAttribute;
      if (typeof setAttr === 'function') {
        Element.prototype.setAttribute = function (name, value) {
          if (typeof value === 'string' && value.indexOf('tcshot://') === 0) {
            value = rewriteShot(value);
          }
          return setAttr.call(this, name, value);
        };
      }
    }
  }

  patchDOM();

  /* --------------------------------- window.ws ------------------------------ */

  var ws = {
    app: {
      info: function () { return invoke('app:info', []); },
      launchTarget: function () { return invoke('app:launchTarget', []); },
      pickJava: function () { return invoke('app:pickJava', []); },
      openExternal: function (url) { return invoke('app:openExternal', [url]); },
      copy: function (text) { return invoke('app:copy', [text]); },
      winMin: function () { return invoke('app:win-min', []); },
      winMaxToggle: function () { return invoke('app:win-maxtoggle', []); },
      winIsMaxed: function () { return invoke('app:win-ismax', []); },
      winClose: function () { return invoke('app:win-close', []); },
      dataRoot: function () { return invoke('app:dataRoot', []); },
      sysinfo: function () { return invoke('app:sysinfo', []); },
      openData: function () { return invoke('app:openData', []); },
      chooseDataRoot: function () { return invoke('app:chooseDataRoot', []); },
      useDataRoot: function (root) { return invoke('app:useDataRoot', [root]); },
      migrateDataRoot: function (opts) { return invoke('app:migrateDataRoot', [opts]); },
      cancelMigration: function () { return invoke('app:cancelMigration', []); },
      resetAllData: function () { return invoke('app:resetAllData', []); },
      backend: function () { return invoke('app:backend', []); },
    },

    inst: {
      list: function () { return invoke('inst:list', []); },
      create: function (opts) { return invoke('inst:create', [opts]); },
      createModpack: function (opts) { return invoke('inst:createModpack', [opts]); },
      repair: function (id) { return invoke('inst:repair', [id]); },
      update: function (id, patch) { return invoke('inst:update', [id, patch]); },
      exportModpack: function (id) { return invoke('inst:exportModpack', [id]); },
      cancelCreate: function () { return invoke('inst:cancelCreate', []); },
      plan: function (opts) { return invoke('inst:plan', [opts]); },
      optimizable: function () { return invoke('inst:optimizable', []); },
      manifest: function (opts) { return invoke('inst:manifest', [opts]); },
      verify: function (opts) { return invoke('inst:verify', [opts]); },
      prewarmVerify: function (opts) { return invoke('inst:prewarmVerify', [opts]); },
      updateMods: function (opts) { return invoke('inst:updateMods', [opts]); },
      pendingUpdates: function (opts) { return invoke('inst:pendingUpdates', [opts]); },
      autoUpdateMods: function (opts) { return invoke('inst:autoUpdateMods', [opts]); },
      rollback: function (opts) { return invoke('inst:rollback', [opts]); },
      setJava: function (id, javaPath) { return invoke('inst:setJava', [id, javaPath]); },
      loaderOptions: function (opts) { return invoke('inst:loaderOptions', [opts]); },
      setLoader: function (opts) { return invoke('inst:setLoader', [opts]); },
      inspect: function (opts) {
        return invoke('inst:verifyFiles', [Object.assign({}, opts, { checkOnly: true })]);
      },
      verifyFiles: function (opts) { return invoke('inst:verifyFiles', [opts]); },
      reset: function (opts) { return invoke('inst:reset', [opts]); },
      shortcut: function (opts) { return invoke('inst:shortcut', [opts]); },
      shortcutStatus: function (opts) { return invoke('inst:shortcutStatus', [opts]); },
      onLaunchRequest: function (cb) { return subscribe('app:launchRequest', cb); },
      remove: function (id) { return invoke('inst:delete', [id]); },
      open: function (id) { return invoke('inst:open', [id]); },
      openMinecraft: function (id) { return invoke('inst:openMinecraft', [id]); },
      screenshots: function (opts) { return invoke('inst:screenshots', [opts]); },
      deleteScreenshots: function (opts) { return invoke('inst:deleteScreenshots', [opts]); },
      openScreenshots: function (id) { return invoke('inst:openScreenshots', [id]); },
      revealScreenshot: function (opts) { return invoke('inst:revealScreenshot', [opts]); },
      paths: function (id) { return invoke('inst:paths', [id]); },
    },

    java: {
      ensure: function (major) { return invoke('java:ensure', [major]); },
      list: function () { return invoke('java:list', []); },
      available: function () { return invoke('java:available', []); },
      download: function (major) { return invoke('java:download', [major]); },
    },

    discord: {
      save: function (opts) { return invoke('discord:save', [opts]); },
      status: function () { return invoke('discord:status', []); },
    },

    skin: {
      current: function () { return invoke('skin:current', []); },
      account: function (uuid) { return invoke('skin:account', [uuid]); },
      upload: function (opts) { return invoke('skin:upload', [opts]); },
      uploadCape: function (opts) { return invoke('skin:uploadCape', [opts]); },
      removeCape: function () { return invoke('skin:removeCape', []); },
      model: function (model) { return invoke('skin:model', [model]); },
      apply: function (opts) { return invoke('skin:apply', [opts]); },
      sync: function (opts) { return invoke('skin:sync', [opts]); },
    },

    manifest: {
      versions: function () { return invoke('manifest:versions', []); },
    },

    content: {
      search: function (opts) { return invoke('content:search', [opts]); },
      list: function (opts) { return invoke('content:list', [opts]); },
      install: function (opts) { return invoke('content:install', [opts]); },
      openFolder: function (opts) { return invoke('content:openFolder', [opts]); },
      registry: function (opts) { return invoke('content:registry', [opts]); },
      icons: function (opts) { return invoke('content:icons', [opts]); },
      installed: function (opts) { return invoke('content:installed', [opts]); },
      briefs: function (opts) { return invoke('content:briefs', [opts]); },
      checkUpdates: function (opts) { return invoke('content:checkUpdates', [opts]); },
      updateMod: function (opts) { return invoke('content:updateMod', [opts]); },
      toggleMod: function (opts) { return invoke('content:toggleMod', [opts]); },
      removeMod: function (opts) { return invoke('content:removeMod', [opts]); },
    },

    modpack: {
      search: function (opts) { return invoke('modpack:search', [opts]); },
      versions: function (opts) { return invoke('modpack:versions', [opts]); },
      choose: function () { return invoke('modpack:choose', []); },
    },

    update: {
      info: function () { return invoke('update:info', []); },
      check: function (opts) { return invoke('update:check', [opts || {}]); },
      download: function () { return invoke('update:download', []); },
      cancel: function () { return invoke('update:cancel', []); },
      apply: function () { return invoke('update:apply', []); },
      mainReady: function () { return invoke('update:mainReady', []); },
      later: function (opts) { return invoke('update:later', [opts || {}]); },
      openData: function () { return invoke('update:openData', []); },
    },

    loaders: {
      versions: function (opts) { return invoke('loaders:versions', [opts]); },
      support: function (opts) { return invoke('loaders:support', [opts]); },
    },

    mc: {
      detectJava: function (preferred) { return invoke('mc:detectJava', [preferred]); },
      chooseJava: function () { return invoke('mc:chooseJava', []); },
      openPath: function (target) { return invoke('mc:openPath', [target]); },
      crashReport: function (gameDir) { return invoke('mc:crashReport', [gameDir]); },
      crashDiagnose: function (opts) { return invoke('mc:crashDiagnose', [opts]); },
      crashFix: function (opts) { return invoke('mc:crashFix', [opts]); },
      crashFixAll: function (opts) { return invoke('mc:crashFixAll', [opts]); },
      crashVerify: function (opts) { return invoke('mc:crashVerify', [opts]); },
      hsErr: function (gameDir) { return invoke('mc:hsErr', [gameDir]); },
      preflight: function (opts) { return invoke('mc:preflight', [opts]); },
      running: function () { return invoke('mc:running', []); },
      launch: function (options) { return invoke('mc:launch', [options]); },
      kill: function (sessionId) { return invoke('mc:kill', [sessionId]); },
    },

    srv: {
      list: function () { return invoke('srv:list', []); },
      hardware: function () { return invoke('srv:hardware', []); },
      recommend: function () { return invoke('srv:recommend', []); },
      softversions: function () { return invoke('srv:softversions', []); },
      loadervers: function (opts) { return invoke('srv:loadervers', [opts]); },
      upnp: function (opts) { return invoke('srv:upnp', [opts]); },
      iconGet: function (id) { return invoke('srv:icon-get', [id]); },
      iconSave: function (opts) { return invoke('srv:icon-save', [opts]); },
      iconRemove: function (id) { return invoke('srv:icon-remove', [id]); },
      net: function (opts) { return invoke('srv:net', [opts]); },
      portfree: function (opts) { return invoke('srv:portfree', [opts]); },
      firewallAdd: function (opts) { return invoke('srv:firewall-add', [opts]); },
      chooseFolder: function () { return invoke('srv:choose-folder', []); },
      chooseZip: function () { return invoke('srv:choose-zip', []); },
      create: function (opts) { return invoke('srv:create', [opts]); },
      cancelCreate: function () { return invoke('srv:cancel-create', []); },
      remove: function (id) { return invoke('srv:remove', [id]); },
      update: function (id, patch) { return invoke('srv:update', [id, patch]); },
      start: function (id) { return invoke('srv:start', [id]); },
      stop: function (id) { return invoke('srv:stop', [id]); },
      restart: function (id) { return invoke('srv:restart', [id]); },
      kill: function (id) { return invoke('srv:kill', [id]); },
      command: function (opts) { return invoke('srv:command', [opts]); },
      stats: function (id) { return invoke('srv:stats', [id]); },
      diag: function (id) { return invoke('srv:diag', [id]); },
      proxy: function (id) { return invoke('srv:proxy', [id]); },
      tps: function (id) { return invoke('srv:tps', [id]); },
      history: function (id) { return invoke('srv:history', [id]); },
      saveLog: function (id) { return invoke('srv:save-log', [id]); },
      files: function (opts) { return invoke('srv:files', [opts]); },
      fileRead: function (opts) { return invoke('srv:file-read', [opts]); },
      fileSave: function (opts) { return invoke('srv:file-save', [opts]); },
      fileDelete: function (opts) { return invoke('srv:file-delete', [opts]); },
      openFolder: function (opts) { return invoke('srv:open-folder', [opts]); },
      propsGet: function (id) { return invoke('srv:props-get', [id]); },
      propsSave: function (opts) { return invoke('srv:props-save', [opts]); },
      eula: function (opts) { return invoke('srv:eula', [opts]); },
      lists: function (id) { return invoke('srv:lists', [id]); },
      backupCreate: function (id) { return invoke('srv:backup-create', [id]); },
      backupList: function (id) { return invoke('srv:backup-list', [id]); },
      backupRestore: function (opts) { return invoke('srv:backup-restore', [opts]); },
      backupDelete: function (opts) { return invoke('srv:backup-delete', [opts]); },
      worldReset: function (id) { return invoke('srv:world-reset', [id]); },
      worldImport: function (opts) { return invoke('srv:world-import', [opts]); },
      worldImportZip: function (opts) { return invoke('srv:world-import-zip', [opts]); },
      worldExport: function (id) { return invoke('srv:world-export', [id]); },
    },

    social: {
      me: function () { return invoke('social:me', []); },
      friends: function () { return invoke('social:friends', []); },
      add: function (npub) { return invoke('social:add', [{ npub: npub }]); },
      remove: function (npub) { return invoke('social:remove', [{ npub: npub }]); },
      groups: function () { return invoke('social:groups', []); },
      groupCreate: function (opts) { return invoke('social:groupCreate', [opts]); },
      policy: function () { return invoke('social:policy', []); },
      policySet: function (policy) { return invoke('social:policySet', [{ policy: policy }]); },
      block: function (npub) { return invoke('social:block', [{ npub: npub }]); },
      unblock: function (hex) { return invoke('social:unblock', [{ hex: hex }]); },
      archive: function (peer, on) { return invoke('social:archive', [{ peer: peer, on: on }]); },
      typing: function (peer) { return invoke('social:typing', [{ peer: peer }]); },
      handleGet: function () { return invoke('social:handleGet', []); },
      handleClaim: function (name) { return invoke('social:handleClaim', [{ name: name }]); },
      handleLookup: function (name) { return invoke('social:handleLookup', [{ name: name }]); },
      filePick: function () { return invoke('social:filePick', []); },
      fileInfo: function (id) { return invoke('social:fileInfo', [{ id: id }]); },
      fileChunk: function (opts) { return invoke('social:fileChunk', [opts]); },
      fileOffer: function (opts) { return invoke('social:fileOffer', [opts]); },
      fileState: function (opts) { return invoke('social:fileState', [opts]); },
      fileSignal: function (opts) { return invoke('social:fileSignal', [opts]); },
      fileSendInline: function (opts) { return invoke('social:fileSendInline', [opts]); },
      fileBegin: function (info) { return invoke('social:fileBegin', [info]); },
      fileAppend: function (id, b64) { return invoke('social:fileAppend', [{ id: id, b64: b64 }]); },
      fileFinalize: function (id) { return invoke('social:fileFinalize', [{ id: id }]); },
      fileDrop: function (id) { return invoke('social:fileDrop', [{ id: id }]); },
      fileOpen: function (p) { return invoke('social:fileOpen', [{ path: p }]); },
      fileShow: function (p) { return invoke('social:fileShow', [{ path: p }]); },
      fileStat: function (opts) { return invoke('social:fileStat', [opts]); },
      fileOpenInbox: function () { return invoke('social:fileOpenInbox', []); },
      history: function (peer, limit) { return invoke('social:history', [{ peer: peer, limit: limit }]); },
      send: function (peer, text) { return invoke('social:send', [{ peer: peer, text: text }]); },
      react: function (peer, msgId, emoji) {
        return invoke('social:react', [{ peer: peer, msgId: msgId, emoji: emoji }]);
      },
      clear: function (peer) { return invoke('social:clear', [{ peer: peer }]); },
      delMsg: function (peer, msgId, everyone) {
        return invoke('social:delete', [{ peer: peer, msgId: msgId, everyone: everyone }]);
      },
      read: function (peer) { return invoke('social:read', [{ peer: peer }]); },
      status: function () { return invoke('social:status', []); },
      bgGet: function () { return invoke('social:bg-get', []); },
      bgSet: function (on) { return invoke('social:bg-set', [{ on: on }]); },
      autostartGet: function () { return invoke('social:autostart-get', []); },
      autostartSet: function (on) { return invoke('social:autostart-set', [{ on: on }]); },
      onDm: function (fn) { return subscribe('social:dm', fn); },
    },

    auth: {
      session: function () { return invoke('auth:session', []); },
      offline: function (username) { return invoke('auth:offline', [username]); },
      elybyPassword: function (identifier, password) {
        return invoke('auth:elybyPassword', [identifier, password]);
      },
      msStart: function () { return invoke('auth:msStart', []); },
      msStatus: function () { return invoke('auth:msStatus', []); },
      msCancel: function () { return invoke('auth:msCancel', []); },
      msRefresh: function () { return invoke('auth:msRefresh', []); },
      accounts: function () { return invoke('auth:accounts', []); },
      switchAccount: function (uuid) { return invoke('auth:switchAccount', [uuid]); },
      removeAccount: function (uuid) { return invoke('auth:removeAccount', [uuid]); },
      signOut: function () { return invoke('auth:signOut', []); },
      elybyStart: function (opts) { return invoke('auth:elybyStart', [opts]); },
      elybyStatus: function () { return invoke('auth:elybyStatus', []); },
      elybyCancel: function () { return invoke('auth:elybyCancel', []); },
      config: function () { return invoke('auth:config', []); },
      configSave: function (cfg) { return invoke('auth:configSave', [cfg]); },
    },

    on: subscribe,
  };

  /* ----------------------------- native chrome ------------------------------ */

  // The embedded webview brings its own browser furniture: a default
  // right-click menu, native alert/confirm bars, and a user agent that names
  // the browser. None of it surfaces — the page is the whole product. The
  // host also disables the menu at the webview level
  // (DefaultContextMenuDisabled in main.go); this is the belt to that brace,
  // and it owns the dialogs the renderer asks for.

  document.addEventListener('contextmenu', function (e) { e.preventDefault(); }, true);

  // Plain Chrome-flavoured navigator identity for anything that reads it —
  // the stock string advertises the host browser outright.
  (function () {
    var ua = 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36';
    var nav = window.navigator;
    if (!nav) return;
    try { Object.defineProperty(nav, 'userAgent', { configurable: true, get: function () { return ua; } }); } catch (_) {}
    try { Object.defineProperty(nav, 'vendor', { configurable: true, get: function () { return 'Google Inc.'; } }); } catch (_) {}
    try {
      var brands = [
        { brand: 'Not/A)Brand', version: '8' },
        { brand: 'Chromium', version: '131' },
        { brand: 'Google Chrome', version: '131' },
      ];
      var uaData = {
        brands: brands, mobile: false, platform: 'Windows',
        getHighEntropyValues: function () {
          return Promise.resolve({
            architecture: 'x86', bitness: '64', brands: brands, fullVersionList: brands,
            mobile: false, model: '', platform: 'Windows', platformVersion: '15.0.0', uaFullVersion: '131.0.0.0',
          });
        },
        toJSON: function () { return { brands: brands, mobile: false, platform: 'Windows' }; },
      };
      Object.defineProperty(nav, 'userAgentData', { configurable: true, get: function () { return uaData; } });
    } catch (_) {}
  })();

  /* ------------------------------ in-app confirm ---------------------------- */

  var tcDialogOpen = null; // finish() of the visible dialog, if any

  function ensureDialogStyle() {
    if (document.getElementById('tc-ui-style')) return;
    var st = document.createElement('style');
    st.id = 'tc-ui-style';
    st.textContent =
      '.tc-ui-overlay{position:fixed;inset:0;background:rgba(4,6,8,.62);display:flex;align-items:center;justify-content:center;z-index:2147483000;font-family:Poppins,system-ui,sans-serif}' +
      '.tc-ui-card{background:var(--panel-2,#141a1e);border:1px solid var(--line-strong,#324047);border-radius:12px;max-width:480px;width:calc(100vw - 48px);padding:22px 22px 18px;color:#e8eef2}' +
      '.tc-ui-title{font-size:15px;font-weight:600;margin:0 0 10px}' +
      '.tc-ui-msg{font-size:13px;line-height:1.55;color:#9fb0bc;white-space:pre-line;word-break:break-word}' +
      '.tc-ui-actions{display:flex;justify-content:flex-end;gap:10px;margin-top:20px}' +
      '.tc-ui-btn{appearance:none;border:1px solid var(--line,#26313a);background:var(--panel-3,#1a2227);color:#e8eef2;font:inherit;font-size:13px;font-weight:600;padding:8px 18px;border-radius:8px;cursor:pointer}' +
      '.tc-ui-btn:hover{filter:brightness(1.18)}' +
      '.tc-ui-btn:focus-visible{outline:2px solid #35d07f;outline-offset:2px}' +
      '.tc-ui-ok{background:#35d07f;border-color:transparent;color:#04120a}' +
      '.tc-ui-ok.danger{background:#c8394a;color:#fff}';
    (document.head || document.documentElement).appendChild(st);
  }

  // tcConfirm(message, opts) -> Promise<boolean>. The in-app stand-in for
  // window.confirm: same question, Tree Client chrome, no browser bar.
  // Destructive wording styles the OK button red and starts focus on Cancel,
  // so a stray Enter can never be the thing that deletes.
  function tcConfirm(message, opts) {
    opts = opts || {};
    var text = String(message == null ? '' : message);
    var danger = !!opts.danger || /delet|force kill|\bban\b|remove|wipe/i.test(text);
    return new Promise(function (resolve) {
      // One dialog at a time: a second ask cancels the first, never stacks.
      if (tcDialogOpen) tcDialogOpen(false);
      ensureDialogStyle();

      var overlay = document.createElement('div');
      overlay.className = 'tc-ui-overlay';
      var card = document.createElement('div');
      card.className = 'tc-ui-card';
      var title = document.createElement('div');
      title.className = 'tc-ui-title';
      title.textContent = opts.title || 'Tree Client';
      var msg = document.createElement('div');
      msg.className = 'tc-ui-msg';
      msg.textContent = text;
      var actions = document.createElement('div');
      actions.className = 'tc-ui-actions';
      var okBtn = document.createElement('button');
      okBtn.type = 'button';
      okBtn.className = 'tc-ui-btn tc-ui-ok' + (danger ? ' danger' : '');
      okBtn.textContent = opts.okText || 'OK';

      card.appendChild(title);
      card.appendChild(msg);
      card.appendChild(actions);
      overlay.appendChild(card);

      var settled = false;
      function finish(v) {
        if (settled) return;
        settled = true;
        document.removeEventListener('keydown', onKey, true);
        if (tcDialogOpen === finish) tcDialogOpen = null;
        if (overlay.parentNode) overlay.parentNode.removeChild(overlay);
        resolve(!!v);
      }
      function onKey(e) {
        if (e.key === 'Escape') { e.preventDefault(); finish(false); }
      }

      var cancelBtn = null;
      if (!opts.hideCancel) {
        cancelBtn = document.createElement('button');
        cancelBtn.type = 'button';
        cancelBtn.className = 'tc-ui-btn';
        cancelBtn.textContent = opts.cancelText || 'Cancel';
        cancelBtn.addEventListener('click', function () { finish(false); });
        actions.appendChild(cancelBtn);
      }
      actions.appendChild(okBtn);
      okBtn.addEventListener('click', function () { finish(true); });
      overlay.addEventListener('mousedown', function (e) { if (e.target === overlay) finish(false); });
      document.addEventListener('keydown', onKey, true);

      tcDialogOpen = finish;
      (document.body || document.documentElement).appendChild(overlay);
      (danger && cancelBtn ? cancelBtn : okBtn).focus();
    });
  }

  function tcAlert(message) {
    // Single-button info dialog; alert() callers are fire-and-forget.
    tcConfirm(message, { okText: 'OK', hideCancel: true }).catch(function () {});
  }

  window.tcConfirm = tcConfirm;
  window.tcAlert = tcAlert;

  // Safety net: a stray synchronous caller must never reach the webview's
  // native bars again. confirm() answers "no" — the safe direction, nothing
  // is deleted on a lost ask — alert() becomes the in-app dialog, prompt()
  // reads as cancelled.
  window.confirm = function () { return false; };
  window.alert = function (msg) { tcAlert(msg); };
  window.prompt = function () { return null; };

  // Expose before renderer.js runs, and keep the old name visible for anything
  // that still probes for it.
  window.ws = ws;
  window.__tcBridge = { invoke: invoke, ready: ready, rewriteShot: rewriteShot };
})();
