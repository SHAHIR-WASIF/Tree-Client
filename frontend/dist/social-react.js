'use strict';
/* Tree House chat — React island (no build step, no JSX).
 * Mounts into #socialReactRoot. UID is shown SMALL (truncated pill).
 * Own bubbles right, theirs left. Hover any bubble: copy / reply /
 * WhatsApp-style emoji picker (categories + search, synced over Nostr
 * kind-7) / forward / delete for me / delete for everyone (kind-5). */

(function () {
  function shortUid(s) {
    s = String(s || '');
    return s.length > 18 ? s.slice(0, 10) + '…' + s.slice(-6) : s;
  }
  function esc(s) { return String(s == null ? '' : s); }
  function headUrl(name) {
    var n = String(name || '').trim();
    if (/^[A-Za-z0-9_]{2,16}$/.test(n)) return 'https://minotar.net/helm/' + encodeURIComponent(n) + '/64.png';
    return null;
  }
  function splitQuote(t) {
    var s = String(t || '');
    if (s.slice(0, 2) === '> ') {
      var nl = s.indexOf('\n');
      if (nl > 2) return { q: s.slice(2, nl).slice(0, 140), body: s.slice(nl + 1) };
    }
    return { q: '', body: s };
  }

  var ICONS = {
    copy: 'M16 1H4c-1.1 0-2 .9-2 2v14h2V3h12V1zm3 4H8c-1.1 0-2 .9-2 2v14c0 1.1.9 2 2 2h11c1.1 0 2-.9 2-2V7c0-1.1-.9-2-2-2zm0 16H8V7h11v14z',
    reply: 'M12 5V1L7 6l5 5V7c3.3 0 6 2.7 6 6s-2.7 6-6 6-6-2.7-6-6H4c0 4.4 3.6 8 8 8s8-3.6 8-8-3.6-8-8-8z',
    forward: 'M12 5V1l5 5-5 5V7c-3.3 0-6 2.7-6 6s2.7 6 6 6 6-2.7 6-6h2c0 4.4-3.6 8-8 8s-8-3.6-8-8 3.6-8 8-8z',
    smile: 'M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20zM7 9.5a1.5 1.5 0 1 1 0 3 1.5 1.5 0 0 1 0-3zm10 0a1.5 1.5 0 1 1 0 3 1.5 1.5 0 0 1 0-3zM12 17.5c-2.34 0-4.35-1.33-5.35-3.26.5-.66 1.29-1.08 2.18-1.08 1.14 0 2.16.63 2.68 1.56.23.39.75.39.98 0 .52-.93 1.54-1.56 2.68-1.56.89 0 1.68.42 2.18 1.08-1 1.93-3.01 3.26-5.35 3.26z',
    trash: 'M6 19c0 1.1.9 2 2 2h8c1.1 0 2-.9 2-2V7H6v12zM19 4h-3.5l-1-1h-5l-1 1H5v2h14V4z'
  };

  var RXN_CATS = [
    { name: 'Smileys', icon: '😀', list: ['😀','😃','😄','😁','😆','😅','🤣','😂','🙂','🙃','😉','😊','😇','🥰','😍','🤩','😘','😗','😚','😙','🥲','😋','😛','😜','🤪','😝','🤑','🤗','🤭','🤫','🤔','😐','🙄','😏','😬','😴','🤤','😪','😷','🤒','🤕','🤢','🤮','🤧','🥵','🥶','🥴','😵','🤯','🤠','🥳','🥸','😎','🤓','🧐','😕','🙁','☹️','😮','😯','😲','😳','🥺','😦','😧','😨','😰','😥','😢','😭','😱','😖','😣','😞','😓','😩','😫','🥱','😤','😡','😠','🤬','😈','👿','💀','☠️','🤡','👹','👺','👻','👽','👾','🤖','💩','😺','😸','😹','😻','😼','😽','🙀','😿','😾'] },
    { name: 'People', icon: '👋', list: ['👋','🤚','🖐','✋','🖖','👌','🤌','✌️','🤞','🤟','🤘','🤙','👈','👉','👆','👇','☝️','👍','👎','✊','👊','🤛','🤜','👏','🙌','👐','🤲','🤝','🙏','✍️','💅','🤳','💪','🦾','👂','👃','👀','👁','👅','👄','💋','👶','🧒','👦','👧','🧑','👨','👩','🧓','👴','👵','💁','🙋','🙇','🤦','🤷','🕵','👷','🦸','🦹','🎅','🧙','🧝','💃','🕺'] },
    { name: 'Animals', icon: '🐶', list: ['🐵','🐒','🦍','🐶','🐕','🐩','🐺','🦊','🦝','🐱','🦁','🐯','🐅','🐆','🐴','🦄','🦓','🦌','🐮','🐷','🐏','🐑','🐐','🐪','🦙','🦒','🐘','🦏','🐭','🐹','🐰','🦔','🦇','🐻','🐨','🐼','🦥','🦦','🦨','🦘','🐾','🦃','🐔','🐓','🐣','🐤','🐥','🐦','🐧','🦅','🦆','🦢','🦉','🦩','🦚','🦜','🐸','🐊','🐢','🦎','🐍','🐲','🐉','🦕','🦖','🐳','🐋','🐬','🐟','🐠','🐡','🦈','🐙','🐚','🐌','🦋','🐛','🐜','🐝','🐞','🦗','🕷','🦂','💐','🌸','🌹','🌺','🌻','🌼','🌷','🌱','🌲','🌳','🌴','🌵','🍀','🍁','🦀','🦞','🦐','🦑','🌊','🌈','☀️','⛅','☁️','🌧','⛈','❄️','☃️','🌙','⭐','🌟','✨','🔥'] },
    { name: 'Food', icon: '🍕', list: ['🍏','🍎','🍐','🍊','🍋','🍌','🍉','🍇','🍓','🫐','🍒','🍑','🥭','🍍','🥥','🥝','🍅','🥑','🍆','🥔','🥕','🌽','🌶','🥒','🥬','🥦','🧄','🍄','🥜','🍞','🥐','🥖','🥨','🥯','🥞','🧇','🧀','🍖','🍗','🥩','🍔','🍟','🍕','🌭','🥪','🌮','🌯','🥙','🥚','🍳','🦪','🍣','🍱','🥟','🍤','🍙','🍚','🍛','🍜','🍲','🥘','🍡','🍧','🍨','🍦','🥧','🧁','🍰','🎂','🍮','🍭','🍬','🍫','🍿','🍩','🍪','🍯','🥛','🍼','☕','🍵','🧃','🥤','🧋','🍺','🍻','🥂','🍷','🍸','🍹','🍾'] },
    { name: 'Activity', icon: '⚽', list: ['⚽','🏀','🏈','⚾','🎾','🏐','🏉','🎱','🏓','🏸','🏒','🏑','🏏','⛳','🏹','🎣','🥊','🥋','🎽','🛹','⛸','🎿','🏂','🪂','🏋','🤸','🏇','🧘','🎯','🎮','🕹','🎰','🎲','🧩','🧸','🎨','👓','🕶','🎒','💄','💍','💎','📢','🎙','🎤','🎧','🎷','🎸','🎹','🎺','🎻','🥁','🎬'] },
    { name: 'Travel', icon: '🚗', list: ['🚗','🚕','🚙','🚌','🚎','🏎','🚓','🚑','🚒','🚐','🚚','🚜','🛴','🚲','🛵','🏍','🚨','🚔','🚖','🚡','🚠','🚟','🚃','🚋','🚞','🚝','🚄','🚅','🚂','🚇','✈️','🛫','🛬','🪂','🚀','🛸','🛶','⛵','🚤','🛥','🛳','⛴','🚢','⚓','⛽','🚧','🚦','🚏','🗺','🗿','🗽','🗼','🏰','🏯','🏟','🎡','🎢','🎠','⛲','🏖','🏝','🏜','⛰','🏔','🗻','🏕','⛺','🏠','🏡'] },
    { name: 'Objects', icon: '💡', list: ['💡','🔦','🏮','📔','📕','📖','📗','📘','📙','📚','💰','🪙','💴','💵','💶','💷','💳','✉️','📧','📨','📩','📦','📫','✏️','🖊','📝','💼','📁','📅','📊','📋','📌','📍','📎','✂️','🔒','🔓','🔑','🗝','🔨','⛏','🛠','🗡','⚔️','🔫','🛡','🔧','⚙️','🔗','⛓','🧲','⚗️','🧪','🔬','🔭','📡','💉','💊','🚪','🪞','🛏','🛋','🚽','🛁','🧴','🧹','🧼','🛒'] },
    { name: 'Symbols', icon: '❤️', list: ['❤️','🧡','💛','💚','💙','💜','🖤','🤍','🤎','💔','❣️','💕','💞','💓','💗','💖','💘','💝','☮️','✝️','☪️','🕉','☸️','✡️','☯️','♈','♉','♊','♋','♌','♍','♎','♏','♐','♑','♒','♓','⚛️','☢️','📴','✴️','💮','🈴','🅰️','🅱️','🆘','❌','⭕','🛑','⛔','📛','🚫','💯','💢','♨️','✅','❇️','✳️','🌐','💠','🌀','💤','🏧','♿','🅿️','📶','ℹ️','🎵','🎶','🔔','🔕','🙏','💪'] }
  ];
  /* full Unicode emoji set (WhatsApp-style categories) */
  if (window.EMOJI_GROUPS && window.EMOJI_GROUPS.length) RXN_CATS = window.EMOJI_GROUPS;

  function mount() {
    var rootEl = document.getElementById('socialReactRoot');
    if (!rootEl) return;
    if (!window.React || !window.ReactDOM) {
      rootEl.innerHTML = '<div class="mp-empty">Chat could not start (UI library missing).</div>';
      return;
    }
    var React = window.React;
    var e = React.createElement;
    var useState = React.useState;
    var useEffect = React.useEffect;
    var useRef = React.useRef;

    function Avatar(props) {
      var name = esc(props.name || '?');
      var initial = (name.slice(0, 1) || '?').toUpperCase();
      var mcName = /^[A-Za-z0-9_]{2,16}$/.test(name) ? name : '';
      var _showImg = useState(true);
      var showImg = _showImg[0];
      var setShowImg = _showImg[1];
      return e('span', { className: 'acct-avatar friend-ava' },
        e('span', { className: 'f-letter' }, initial),
        (mcName && showImg) ? e('img', {
          loading: 'lazy', alt: '',
          src: 'https://minotar.net/helm/' + encodeURIComponent(mcName) + '/64.png',
          onError: function () { setShowImg(false); },
        }) : null
      );
    }

    function HeadDot(props) {
      var url = headUrl(props.name);
      var _ok = useState(true);
      var ok = _ok[0];
      var setOk = _ok[1];
      if (url && ok) {
        return e('img', {
          className: 'msg-head', alt: '', loading: 'lazy', src: url,
          onError: function () { setOk(false); },
        });
      }
      return e('span', { className: 'msg-head msg-head-letter' },
        esc((props.name || '?').slice(0, 1).toUpperCase()));
    }

    function IcoBtn(props) {
      return e('button', {
        className: 'msg-icobtn', title: props.tip || '', 'data-tip': props.tip || '',
        onClick: props.onClick,
      }, e('svg', { viewBox: '0 0 24 24' }, e('path', { d: ICONS[props.icon] || '' })));
    }

  /* ===================== file transfers ======================
     Small files (≤96 KB) ride inside an encrypted chat event, so they arrive
     even when the other person is offline. Anything bigger goes over a direct
     encrypted link between the two launchers — no server ever holds it — with
     the relays used only to exchange the connection handshake. */

  var FILE_STORE_KEY = 'treeclient-house-files';
  var STUN_SERVERS = [
    { urls: 'stun:stun.l.google.com:19302' },
    { urls: 'stun:stun1.l.google.com:19302' },
    { urls: 'stun:openrelay.metered.ca:80' },
  ];

  function fileStoreRead() {
    try { return JSON.parse(localStorage.getItem(FILE_STORE_KEY) || '{}') || {}; } catch (_) { return {}; }
  }
  function fileStoreSave(peer, list) {
    var all = fileStoreRead();
    all[peer] = (list || []).slice(-120);
    try { localStorage.setItem(FILE_STORE_KEY, JSON.stringify(all)); } catch (_) {}
  }
  function fmtBytes(n) {
    var v = Number(n) || 0;
    if (v < 1024) return v + ' B';
    if (v < 1048576) return (v / 1024).toFixed(v < 10240 ? 1 : 0) + ' KB';
    if (v < 1073741824) return (v / 1048576).toFixed(1) + ' MB';
    return (v / 1073741824).toFixed(2) + ' GB';
  }
  function isImageMime(m) { return /^image\//.test(String(m || '')); }

  /* One RTCPeerConnection per friend, reused for every file to that friend. */
  var links = {};
  function linkFor(peer) {
    if (links[peer]) return links[peer];
    var pc = new RTCPeerConnection({ iceServers: STUN_SERVERS });
    var l = { pc: pc, dc: null, ready: false, queue: [], active: null, peer: peer };
    links[peer] = l;
    return l;
  }
  function closeLink(peer) {
    var l = links[peer];
    if (!l) return;
    try { if (l.dc) l.dc.close(); } catch (_) {}
    try { l.pc.close(); } catch (_) {}
    delete links[peer];
  }

  /* The engine reports through this so React can re-render; SocialApp
     registers a handler when it mounts. */
  var fileListener = function () {};
  function setFileListener(fn) { fileListener = typeof fn === 'function' ? fn : function () {}; }

  function updateTransfer(peer, patch) {
    var list = fileStoreRead()[peer] || [];
    var found = false;
    for (var i = 0; i < list.length; i++) {
      if (list[i].id === patch.id) { list[i] = Object.assign({}, list[i], patch); found = true; break; }
    }
    if (!found) list.push(Object.assign({ at: Date.now() }, patch));
    fileStoreSave(peer, list);
    fileListener(peer, list);
  }

  async function sendChunkOverLink(peer, id) {
    var l = links[peer];
    if (!l || !l.dc || l.dc.readyState !== 'open') return;
    try {
      if (!l.announced) {
        l.announced = id;
        var inf = await window.ws.social.fileInfo(id);
        if (!inf.ok) return;
        l.dc.send(JSON.stringify({ type: 'meta', id: id, name: inf.info.name, size: inf.info.size, mime: inf.info.mime, hash: inf.info.hash }));
      }
      var r = await window.ws.social.fileChunk({ id: id, offset: l.offset || 0 });
      if (!r.ok || !r.chunk) return;
      if (r.chunk.done || !r.chunk.base64) {
        try { l.dc.send(JSON.stringify({ type: 'end', id: id })); } catch (_) {}
        updateTransfer(peer, { id: id, state: 'sent' });
        try { await window.ws.social.fileState({ peer: peer, id: id, state: 'done' }); } catch (_) {}
        l.offset = 0; l.active = null; l.announced = null;
        drainQueue(peer);
        return;
      }
      l.dc.send(JSON.stringify({ type: 'data', id: id, b64: r.chunk.base64 }));
      l.offset = r.chunk.offset;
      updateTransfer(peer, { id: id, state: 'sending', sent: r.chunk.offset });
      /* wait for the channel to drain before reading more — an unbounded loop
         would fill the buffer and drop the tab */
      if (l.dc.bufferedAmount > 4 * 1024 * 1024) {
        l.pc.addEventListener('bufferedamountlow', function once() {
          l.pc.removeEventListener('bufferedamountlow', once);
          sendChunkOverLink(peer, id);
        });
        return;
      }
      sendChunkOverLink(peer, id);
    } catch (_) {
      updateTransfer(peer, { id: id, state: 'failed', reason: 'the direct link stopped' });
    }
  }

  function drainQueue(peer) {
    var l = links[peer];
    if (!l || !l.ready || l.active) return;
    var next = l.queue.shift();
    if (!next) return;
    l.active = next;
    l.offset = 0;
    sendChunkOverLink(peer, next);
  }

  async function openDataChannel(peer) {
    var l = linkFor(peer);
    if (l.dc) return l;
    l.dc = l.pc.createDataChannel('tree-file', { ordered: true });
    l.dc.binaryType = 'arraybuffer';
    l.dc.onopen = function () { l.ready = true; drainQueue(peer); };
    l.dc.onclose = function () { l.ready = false; };
    return l;
  }

  async function startOffer(peer) {
    var l = linkFor(peer);
    await openDataChannel(peer);
    var offer = await l.pc.createOffer();
    await l.pc.setLocalDescription(offer);
    await window.ws.social.fileSignal({ peer: peer, id: 'link-' + peer, kind: 'offer', sdp: offer.sdp });
  }

  async function handleSignal(peer, sig) {
    try {
      var l = linkFor(peer);
      if (sig.kind === 'offer') {
        await l.pc.setRemoteDescription({ type: 'offer', sdp: sig.sdp });
        var answer = await l.pc.createAnswer();
        await l.pc.setLocalDescription(answer);
        await window.ws.social.fileSignal({ peer: peer, id: sig.id, kind: 'answer', sdp: answer.sdp });
      } else if (sig.kind === 'answer') {
        await l.pc.setRemoteDescription({ type: 'answer', sdp: sig.sdp });
      } else if (sig.kind === 'ice' && sig.candidate) {
        await l.pc.addIceCandidate(sig.candidate);
      }
    } catch (_) { /* a bad candidate must not break the chat */ }
  }

  function wirePcEvents(peer) {
    var l = linkFor(peer);
    l.pc.onicecandidate = function (ev) {
      if (!ev.candidate) return;
      try { window.ws.social.fileSignal({ peer: peer, id: 'link-' + peer, kind: 'ice', candidate: ev.candidate.toJSON ? ev.candidate.toJSON() : ev.candidate }); } catch (_) {}
    };
    l.pc.ondatachannel = function (ev) {
      var dc = ev.channel;
      l.dc = dc;
      dc.onopen = function () { l.ready = true; drainQueue(peer); };
      dc.onmessage = function (m) { onChannelMessage(peer, dc, m.data); };
      dc.onclose = function () { l.ready = false; };
      if (dc.readyState === 'open') { l.ready = true; drainQueue(peer); }
    };
    if (l.dc && !l.dc.onmessage) l.dc.onmessage = function (m) { onChannelMessage(peer, l.dc, m.data); };
  }

  async function onChannelMessage(peer, dc, raw) {
    var m = null;
    try { m = JSON.parse(String(raw)); } catch (_) { return; }
    if (!m || !m.id) return;
    if (m.type === 'meta') {
      updateTransfer(peer, { id: m.id, dir: 'in', name: m.name, size: m.size, mime: m.mime, hash: m.hash, state: 'receiving', received: 0 });
      try { await window.ws.social.fileBegin({ id: m.id, name: m.name, size: m.size, mime: m.mime, hash: m.hash, from: peer }); } catch (_) {}
      return;
    }
    if (m.type === 'data') {
      try {
        var r = await window.ws.social.fileAppend(m.id, m.b64);
        if (r.ok) updateTransfer(peer, { id: m.id, state: 'receiving', received: r.state.received, size: r.state.size });
      } catch (_) {}
      return;
    }
    if (m.type === 'end') {
      try {
        var fin = await window.ws.social.fileFinalize(m.id);
        updateTransfer(peer, fin.ok
          ? { id: m.id, state: 'received', path: fin.saved.path, name: fin.saved.name }
          : { id: m.id, state: 'failed', reason: (fin && fin.error) || 'checksum mismatch' });
      } catch (err) {
        updateTransfer(peer, { id: m.id, state: 'failed', reason: err.message });
      }
      return;
    }
  }

  /* The sender never initiates the WebRTC handshake: the person accepting the
     file does. Both sides offering at once is a glare, and it never connects. */
  async function queueP2PFile(peer, info) {
    var l = linkFor(peer);
    if (!l.wired) { wirePcEvents(peer); l.wired = true; }
    l.queue.push(info.id);
    l.announced = l.announced || null;
    updateTransfer(peer, { id: info.id, dir: 'out', name: info.name, size: info.size, mime: info.mime, state: 'waiting' });
    if (l.ready) drainQueue(peer);
  }
  /* =================== end file transfers ==================== */

    function SocialApp() {
      var _me = useState(null); var me = _me[0]; var setMe = _me[1];
      var _friends = useState([]); var friends = _friends[0]; var setFriends = _friends[1];
      var _activeHex = useState(null); var activeHex = _activeHex[0]; var setActiveHex = _activeHex[1];
      var _msgs = useState([]); var msgs = _msgs[0]; var setMsgs = _msgs[1];
      var _files = useState([]); var files = _files[0]; var setFiles = _files[1];
      var _pending = useState(null); var pending = _pending[0]; var setPending = _pending[1];
      var _previews = useState({}); var previews = _previews[0]; var setPreviews = _previews[1];
      var _addInput = useState(''); var addInput = _addInput[0]; var setAddInput = _addInput[1];
      var _hint = useState(''); var hint = _hint[0]; var setHint = _hint[1];
      var _msgInput = useState(''); var msgInput = _msgInput[0]; var setMsgInput = _msgInput[1];
      var _online = useState(false); var online = _online[0]; var setOnline = _online[1];
      var _sending = useState(false); var sending = _sending[0]; var setSending = _sending[1];
      var _showFull = useState(false); var showFull = _showFull[0]; var setShowFull = _showFull[1];
      var _handle = useState(''); var handle = _handle[0]; var setHandle = _handle[1];
      var _handleEdit = useState(false); var handleEdit = _handleEdit[0]; var setHandleEdit = _handleEdit[1];
      var _handleTry = useState(''); var handleTry = _handleTry[0]; var setHandleTry = _handleTry[1];
      var _handleMsg = useState(''); var handleMsg = _handleMsg[0]; var setHandleMsg = _handleMsg[1];
      var _unread = useState(0); var unread = _unread[0]; var setUnread = _unread[1];
      var _replyTo = useState(null); var replyTo = _replyTo[0]; var setReplyTo = _replyTo[1];
      var _pickerFor = useState(null); var pickerFor = _pickerFor[0]; var setPickerFor = _pickerFor[1];
      var _pickerTab = useState(0); var pickerTab = _pickerTab[0]; var setPickerTab = _pickerTab[1];
      var _pickerQ = useState(''); var pickerQ = _pickerQ[0]; var setPickerQ = _pickerQ[1];
      var _fwdMsg = useState(null); var fwdMsg = _fwdMsg[0]; var setFwdMsg = _fwdMsg[1];
      var _delFor = useState(null); var delFor = _delFor[0]; var setDelFor = _delFor[1];
      var _stuck = useState(true); var stuck = _stuck[0]; var setStuck = _stuck[1];
      var _confirmAll = useState(false); var confirmAll = _confirmAll[0]; var setConfirmAll = _confirmAll[1];
      var _groups = useState([]); var groups = _groups[0]; var setGroups = _groups[1];
      var _policy = useState('friends'); var policy = _policy[0]; var setPolicy = _policy[1];
      var _blocked = useState([]); var blocked = _blocked[0]; var setBlocked = _blocked[1];
      var _showArchived = useState(false); var showArchived = _showArchived[0]; var setShowArchived = _showArchived[1];
      var _creatingGroup = useState(false); var creatingGroup = _creatingGroup[0]; var setCreatingGroup = _creatingGroup[1];
      var _groupName = useState(''); var groupName = _groupName[0]; var setGroupName = _groupName[1];
      var _groupPick = useState([]); var groupPick = _groupPick[0]; var setGroupPick = _groupPick[1];
      var _typingFrom = useState(null); var typingFrom = _typingFrom[0]; var setTypingFrom = _typingFrom[1];
      var logRef = useRef(null);
      var activeRef = useRef(null);
      var stuckRef = useRef(true);
      var typingTimer = useRef(null);
      var lastTyping = useRef(0);
      activeRef.current = activeHex;
      stuckRef.current = stuck;

      function toastOk(m) { try { toast(m); } catch (_) {} }
      function toastBad(m) { try { toast(m, 'bad'); } catch (_) {} }

      function paintBadge(n) {
        try {
          var b = document.getElementById('socialBadge');
          n = Number(n) || 0;
          if (!b) return;
          b.hidden = n <= 0;
          b.textContent = n > 99 ? '99+' : String(n);
        } catch (_) {}
      }

      function scrollBottom() {
        try {
          var el = logRef.current;
          if (el) el.scrollTop = el.scrollHeight;
        } catch (_) {}
        setStuck(true);
      }

      function onLogScroll() {
        try {
          var el = logRef.current;
          if (!el) return;
          setStuck(el.scrollHeight - el.scrollTop - el.clientHeight < 120);
        } catch (_) {}
      }

      async function refreshMe() {
        try {
          var r = await window.ws.social.me();
          if (r && r.ok) {
            setMe(r);
            setOnline(!!r.online);
            setUnread(r.unread || 0);
            paintBadge(r.unread || 0);
            var chip = document.getElementById('socialRelayChip');
            if (chip) {
              chip.classList.toggle('online', !!r.online);
              chip.classList.toggle('offline', !r.online);
              var t = document.getElementById('socialRelayText');
              if (t) t.textContent = r.online ? 'online' : 'offline';
            }
          }
        } catch (_) {}
      }

      function isGroupKey(s) { return /^g_/i.test(String(s || '')); }

      async function refreshFriends() {
        try {
          var r = await window.ws.social.friends();
          if (r && r.ok) {
            setFriends(r.friends || []);
            setUnread(r.unread || 0);
            paintBadge(r.unread || 0);
            loadHandle();
            var up = (r.relays || []).some(function (x) { return x && x.up; });
            if (up) {
              setOnline(true);
              var chip = document.getElementById('socialRelayChip');
              if (chip) {
                chip.classList.add('online');
                chip.classList.remove('offline');
                var t = document.getElementById('socialRelayText');
                if (t) t.textContent = 'online';
              }
            }
          }
        } catch (_) {}
        try {
          var gr = await window.ws.social.groups();
          if (gr && gr.ok) setGroups(gr.groups || []);
        } catch (_) {}
        try {
          var pol = await window.ws.social.policy();
          if (pol && pol.ok) {
            setPolicy(pol.dmPolicy || 'friends');
            setBlocked(pol.blocked || []);
          }
        } catch (_) {}
      }

      async function loadHistory(hex) {
        if (!hex) { setMsgs([]); return; }
        try {
          var r = await window.ws.social.history(hex, 100);
          if (r && r.ok) setMsgs(r.messages || []);
        } catch (_) {}
      }

      async function openChat(hex) {
        setActiveHex(hex);
        setReplyTo(null);
        setPickerFor(null);
        setFwdMsg(null);
        setDelFor(null);
        setStuck(true);
        await loadHistory(hex);
        scrollBottom();
        try {
          var rr = await window.ws.social.read(hex);
          if (rr && rr.ok) { setUnread(rr.unread || 0); paintBadge(rr.unread || 0); }
        } catch (_) {}
        refreshFriends();
      }

      async function sendMsg() {
        var hex = activeRef.current;
        var text = (msgInput || '').trim();
        if (!hex) { toastBad('Pick a friend first'); return; }
        if (!text) return;
        if (sending) return;
        setSending(true);
        if (replyTo) {
          var ex = String(replyTo.t || '').replace(/\n/g, ' ').trim().slice(0, 120);
          text = '> ' + ex + '\n' + text;
        }
        var tmp = { d: 'out', t: text, at: Date.now(), id: 'tmp-' + Date.now() };
        setMsgs(function (prev) { return (prev || []).concat([tmp]); });
        setMsgInput('');
        setReplyTo(null);
        setStuck(true);
        scrollBottom();
        try {
          var r = await window.ws.social.send(hex, text);
          if (r && r.ok) {
            await loadHistory(hex);
            scrollBottom();
          } else {
            setMsgs(function (prev) { return (prev || []).filter(function (m) { return m.id !== tmp.id; }); });
            setMsgInput(text);
            toastBad((r && r.error) || 'Could not send — check connection');
          }
        } catch (err) {
          setMsgs(function (prev) { return (prev || []).filter(function (m) { return m.id !== tmp.id; }); });
          setMsgInput(text);
          toastBad('Could not send — check connection');
        }
        setSending(false);
      }

      async function toggleReaction(msgId, emoji) {
        var hex = activeRef.current;
        if (!hex || !msgId) return;
        setPickerFor(null);
        var myHex = (me && me.hex) || 'me';
        setMsgs(function (prev) {
          return (prev || []).map(function (m) {
            if (!m || m.id !== msgId) return m;
            var rx = Object.assign({}, m.reactions || {});
            var list = (rx[emoji] || []).slice();
            var i = list.indexOf(myHex);
            if (i >= 0) list.splice(i, 1);
            else list.push(myHex);
            if (list.length) rx[emoji] = list;
            else delete rx[emoji];
            return Object.assign({}, m, { reactions: rx });
          });
        });
        try {
          var r = await window.ws.social.react(hex, msgId, emoji);
          if (r && r.ok) loadHistory(hex);
          else toastBad((r && r.error) || 'Could not react');
        } catch (_) {
          toastBad('Could not react');
        }
      }

      async function deleteMsg(msgId, everyone) {
        var hex = activeRef.current;
        if (!hex || !msgId) return;
        setDelFor(null);
        var prevMsgs = msgs;
        setMsgs(function (prev) { return (prev || []).filter(function (m) { return !m || m.id !== msgId; }); });
        try {
          var r = await window.ws.social.delMsg(hex, msgId, !!everyone);
          if (r && r.ok) {
            loadHistory(hex);
            toastOk(everyone ? 'Deleted for everyone' : 'Deleted for you');
          } else {
            setMsgs(prevMsgs);
            toastBad((r && r.error) || 'Could not delete');
          }
        } catch (_) {
          setMsgs(prevMsgs);
          toastBad('Could not delete');
        }
      }

      async function copyText(t) {
        try { await window.ws.app.copy(String(t || '')); toastOk('Copied'); }
        catch (_) { toastBad('Could not copy'); }
      }

      async function forwardTo(targetHex) {
        if (!fwdMsg || !targetHex) return;
        var hex = targetHex;
        setFwdMsg(null);
        try { await window.ws.social.send(hex, String(fwdMsg.t || '')); toastOk('Forwarded'); }
        catch (_) { toastBad('Could not forward'); }
        refreshFriends();
      }

      async function clearActive() {
        var hex = activeRef.current;
        if (!hex) return;
        try {
          var r = await window.ws.social.clear(hex);
          if (r && r.ok) {
            setMsgs([]);
            setUnread(r.unread || 0);
            paintBadge(r.unread || 0);
            toastOk('Chat cleared');
            refreshFriends();
          } else toastBad((r && r.error) || 'Could not clear');
        } catch (_) { toastBad('Could not clear'); }
      }

      async function deleteAll() {
        if (!confirmAll) {
          setConfirmAll(true);
          setTimeout(function () { try { setConfirmAll(false); } catch (_) {} }, 4000);
          return;
        }
        setConfirmAll(false);
        try {
          var r = await window.ws.social.clear('');
          if (r && r.ok) {
            setMsgs([]);
            setUnread(0);
            paintBadge(0);
            toastOk('All chats deleted');
            refreshFriends();
          } else toastBad((r && r.error) || 'Could not delete');
        } catch (_) { toastBad('Could not delete'); }
      }

      async function addFriend() {
        var v = (addInput || '').trim();
        if (!v) { toastBad('Paste a friend UID first'); return; }
        setHint('Adding…');
        try {
          var r = await window.ws.social.add(v);
          if (r && r.ok) {
            setAddInput('');
            setHint('Added ' + (((r.friend && r.friend.name)) || 'friend') + '.');
            toastOk('Friend added');
            await refreshFriends();
            if (r.friend && r.friend.hex) openChat(r.friend.hex);
          } else {
            setHint('');
            toastBad((r && r.error) || 'Could not add friend');
          }
        } catch (_) {
          setHint('');
          toastBad('Could not add friend');
        }
      }

      async function removeFriend(npub) {
        try {
          var r = await window.ws.social.remove(npub);
          if (r && r.ok) {
            toastOk('Friend removed');
            await refreshFriends();
          } else toastBad((r && r.error) || 'Could not remove');
        } catch (_) { toastBad('Could not remove'); }
      }

      async function setFriendsOnly(on) {
        try {
          var r = await window.ws.social.policySet(on ? 'friends' : 'all');
          if (r && r.ok) {
            setPolicy(r.dmPolicy);
            toastOk(on ? 'Only friends can message you' : 'Anyone with your UID can message you');
          } else toastBad((r && r.error) || 'Could not change this setting');
        } catch (_) { toastBad('Could not change this setting'); }
      }

      async function blockActive() {
        var f = null;
        for (var i = 0; i < (friends || []).length; i++) if (friends[i].hex === activeHex) { f = friends[i]; break; }
        if (!f) return;
        if (!await window.tcConfirm('Block ' + f.name + '? Their chat and messages will be removed.')) return;
        try {
          var r = await window.ws.social.block(f.npub);
          if (r && r.ok) {
            setActiveHex(null);
            setMsgs([]);
            toastOk('Blocked ' + f.name);
            await refreshFriends();
          } else toastBad((r && r.error) || 'Could not block');
        } catch (_) { toastBad('Could not block'); }
      }

      async function unblockUser(hex) {
        try {
          var r = await window.ws.social.unblock(hex);
          if (r && r.ok) { toastOk('Unblocked'); await refreshFriends(); }
          else toastBad((r && r.error) || 'Could not unblock');
        } catch (_) { toastBad('Could not unblock'); }
      }

      async function archiveActive() {
        var key = activeHex;
        if (!key) return;
        var g = null;
        for (var i = 0; i < (groups || []).length; i++) if (groups[i].id === key) { g = groups[i]; break; }
        var f = null;
        for (var j = 0; j < (friends || []).length; j++) if (friends[j].hex === key) { f = friends[j]; break; }
        var archived = g ? g.archived : (f ? f.archived : false);
        try {
          var r = await window.ws.social.archive(key, !archived);
          if (r && r.ok) {
            toastOk(archived ? 'Chat unarchived' : 'Chat archived');
            if (!archived) { setActiveHex(null); setMsgs([]); }
            await refreshFriends();
          } else toastBad((r && r.error) || 'Could not archive');
        } catch (_) { toastBad('Could not archive'); }
      }

      function toggleGroupPick(npub) {
        setGroupPick(function (prev) {
          var list = (prev || []).slice();
          var i = list.indexOf(npub);
          if (i >= 0) list.splice(i, 1); else list.push(npub);
          return list;
        });
      }

      async function createGroup() {
        var name = (groupName || '').trim();
        if (!name) { toastBad('Name the group first'); return; }
        if (!groupPick.length) { toastBad('Pick at least one friend'); return; }
        try {
          var r = await window.ws.social.groupCreate({ name: name, members: groupPick });
          if (r && r.ok) {
            setCreatingGroup(false);
            setGroupName('');
            setGroupPick([]);
            await refreshFriends();
            if (r.group) openChat(r.group.id);
            toastOk('Group created');
          } else toastBad((r && r.error) || 'Could not create the group');
        } catch (_) { toastBad('Could not create the group'); }
      }

      async function copyUid() {
        var v = (me && me.uid) || '';
        if (!v) { toastBad('Sign in to get your UID'); return; }
        try { await window.ws.app.copy(v); toastOk('UID copied — share it with friends'); }
        catch (_) { toastBad('Could not copy'); }
      }

      useEffect(function () {
        var dead = false;
        (async function () {
          for (var i = 0; i < 40 && !dead; i++) {
            try {
              if (window.ws && window.ws.auth) {
                var s = await window.ws.auth.session().catch(function () { return null; });
                if (s && s.uuid) break;
              }
            } catch (_) {}
            await new Promise(function (r) { setTimeout(r, 500); });
          }
          if (dead) return;
          await refreshMe();
          await refreshFriends();
          try {
            var bg = await window.ws.social.bgGet();
            var cb = document.getElementById('socialBgModeReact');
            if (cb) cb.checked = !bg || bg.on !== false;
          } catch (_) {}
        })();
        var poll = setInterval(function () {
          try {
            var pg = document.getElementById('page-social');
            if (!pg || !pg.classList.contains('is-active')) return;
            refreshFriends();
            if (activeRef.current) loadHistory(activeRef.current);
          } catch (_) {}
        }, 4000);
        try {
          window.ws.social.onDm(function (p) {
            if (!p || !p.from) return;
            (async function () {
              if (p.file) { await handleFilePacket(p); return; }
              if (p.typing) {
                var typingKey = p.group || p.from;
                if (activeRef.current === typingKey) {
                  setTypingFrom(typingKey);
                  if (typingTimer.current) clearTimeout(typingTimer.current);
                  typingTimer.current = setTimeout(function () { setTypingFrom(null); }, 4200);
                }
                return;
              }
              if (p.receipts) {
                if (activeRef.current) await loadHistory(activeRef.current);
                return;
              }
              await refreshFriends();
              var threadKey = p.group || p.from;
              if (activeRef.current === threadKey) {
                await loadHistory(threadKey);
                if (stuckRef.current) scrollBottom();
                try { await window.ws.social.read(threadKey); } catch (_) {}
              } else if (p.text && !p.react && !p.deleted && p.presence !== true && p.presence !== false) {
                try {
                  var nm = p.groupName || null;
                  if (!nm) {
                    var fr = null;
                    try { fr = await window.ws.social.friends(); } catch (_) {}
                    var list = (fr && fr.friends) || [];
                    for (var k = 0; k < list.length; k++) {
                      if (list[k].hex === p.from) { nm = list[k].name; break; }
                    }
                  }
                  toast(p.group ? ('New message in ' + (nm || 'group')) : ('New message from ' + (nm || shortUid(p.from))), 'ok', 5000);
                } catch (_) {}
              }
              try {
                var st = await window.ws.social.status().catch(function () { return null; });
                if (st && st.ok) paintBadge(st.unread || 0);
              } catch (_) {}
            })();
          });
        } catch (_) {}
        var unsubOpen = null;
        try {
          unsubOpen = window.ws.on('social:open', function (p) {
            try {
              if (typeof switchPage === 'function') switchPage('social');
              else if (window.switchPage) window.switchPage('social');
            } catch (_) {}
            if (p && p.from) openChat(p.from);
          });
        } catch (_) {}
        return function () {
          dead = true;
          try { clearInterval(poll); } catch (_) {}
          try { if (unsubOpen) unsubOpen(); } catch (_) {}
        };
      }, []);

      useEffect(function () {
        if (stuckRef.current) scrollBottom();
      }, [msgs, activeHex]);

      var active = null;
      for (var i = 0; i < (friends || []).length; i++) {
        if (friends[i].hex === activeHex) { active = friends[i]; break; }
      }
      var activeGroup = null;
      for (var gi = 0; gi < (groups || []).length; gi++) {
        if (groups[gi].id === activeHex) { activeGroup = groups[gi]; break; }
      }
      var friendNames = {};
      for (var fi = 0; fi < (friends || []).length; fi++) friendNames[friends[fi].hex] = friends[fi].name;
      var visibleFriends = (friends || []).filter(function (f) { return showArchived || !f.archived; });
      var visibleGroups = (groups || []).filter(function (g) { return showArchived || !g.archived; });
      var archivedCount = (friends || []).filter(function (f) { return f.archived; }).length +
        (groups || []).filter(function (g) { return g.archived; }).length;

      function lastSeen(at) {
        try {
          if (!at) return '';
          var d = new Date(Number(at));
          var now = Date.now();
          var diff = now - Number(at);
          if (diff < 60000) return 'Last seen just now';
          if (diff < 3600000) return 'Last seen ' + Math.floor(diff / 60000) + 'm ago';
          if (diff < 86400000) return 'Last seen ' + Math.floor(diff / 3600000) + 'h ago';
          return 'Last seen ' + d.toLocaleDateString();
        } catch (_) { return ''; }
      }

      var uid = (me && me.uid) || '';
      var myName = (me && me.username) || '';
      var activeName = active ? (active.name || '') : (activeGroup ? activeGroup.name : '');
      var activeArchived = activeGroup ? activeGroup.archived : (active ? active.archived : false);
      var activeTyping = !!(typingFrom && typingFrom === activeHex);
      var myHexNow = (me && me.hex) || '';

    
      /* ---------------- file transfer UI ---------------- */
      function loadFiles(peer) {
        if (!peer) { setFiles([]); return; }
        setFiles(fileStoreRead()[peer] || []);
      }

      useEffect(function () {
        setFileListener(function (peer, list) {
          if (activeRef.current === peer) setFiles((list || []).slice());
        });
        return function () { setFileListener(function () {}); };
      }, []);

      useEffect(function () { loadFiles(activeHex); }, [activeHex]);

      function previewFor(f) {
        if (!f || !f.name || !isImageMime(f.mime)) return null;
        return previews[f.name] || null;
      }
      function requestPreview(name) {
        if (!name || previews[name] !== undefined) return;
        setPreviews(function (p) { var n = Object.assign({}, p); n[name] = null; return n; });
        window.ws.social.fileStat({ name: name, wantData: true }).then(function (r) {
          setPreviews(function (p) { var n = Object.assign({}, p); n[name] = (r && r.ok && r.dataUrl) || ''; return n; });
        }).catch(function () {
          setPreviews(function (p) { var n = Object.assign({}, p); n[name] = ''; return n; });
        });
      }

      async function attachFile() {
        var r = null;
        try { r = await window.ws.social.filePick(); } catch (_) { return; }
        if (!r || !r.ok) { if (r && r.error) toast(r.error, 'bad'); return; }
        setPending(r.info);
      }

      async function sendPendingFile() {
        var info = pending;
        if (!info || !activeHex) return;
        setPending(null);
        updateTransfer(activeHex, { id: info.id, dir: 'out', name: info.name, size: info.size, mime: info.mime, state: 'offering' });
        loadFiles(activeHex);
        try {
          await window.ws.social.fileOffer({ peer: activeHex, id: info.id });
        } catch (err) {
          updateTransfer(activeHex, { id: info.id, state: 'failed', reason: (err && err.message) || 'relay rejected it' });
          loadFiles(activeHex);
          return;
        }
        if (info.mode === 'inline') {
          try {
            await window.ws.social.fileSendInline({ peer: activeHex, id: info.id });
            updateTransfer(activeHex, { id: info.id, state: 'sent' });
          } catch (err) {
            updateTransfer(activeHex, { id: info.id, state: 'failed', reason: (err && err.message) || 'send failed' });
          }
          loadFiles(activeHex);
        } else {
          // large file: wait for their Accept, which opens the direct link
          await queueP2PFile(activeHex, info);
          loadFiles(activeHex);
        }
      }

      async function acceptIncoming(f) {
        updateTransfer(f.from, { id: f.id, dir: 'in', name: f.name, size: f.size, mime: f.mime, state: 'accepting' });
        try { await window.ws.social.fileState({ peer: f.from, id: f.id, state: 'accept' }); } catch (_) {}
        try {
          var l = links[f.from] || linkFor(f.from);
          if (!l.wired) { wirePcEvents(f.from); l.wired = true; }
          await startOffer(f.from);
        } catch (err) {
          updateTransfer(f.from, { id: f.id, state: 'failed', reason: 'could not open a direct link' });
        }
      }

      async function declineIncoming(f) {
        updateTransfer(f.from, { id: f.id, dir: 'in', name: f.name, size: f.size, mime: f.mime, state: 'declined' });
        try { await window.ws.social.fileState({ peer: f.from, id: f.id, state: 'decline' }); } catch (_) {}
        try { await window.ws.social.fileDrop(f.id); } catch (_) {}
        loadFiles(f.from);
      }

      /* Everything that arrives from the relays about a file lands here. */
      async function handleFilePacket(p) {
        var fl = p.file || {};
        if (fl.signal) {
          var sig = fl.signal;
          await handleSignal(p.from, sig);
          if (sig.kind === 'done') {
            var l = links[p.from];
            if (l) { l.ready = false; }
          }
          return;
        }
        if (fl.saved) {
          updateTransfer(p.from, { id: fl.saved.id, dir: 'in', name: fl.saved.name, size: fl.saved.size, mime: fl.saved.mime, state: 'received', path: fl.saved.path });
          if (activeRef.current === p.from) loadFiles(p.from);
          return;
        }
        var m = fl.meta;
        if (!m) return;
        if (m.state === 'offer') {
          if (m.mode === 'inline') return; // the bytes follow in their own event
          updateTransfer(p.from, { id: m.id, dir: 'in', name: m.name, size: m.size, mime: m.mime, hash: m.hash, state: 'incoming' });
        } else if (m.state === 'accept') {
          var l2 = links[p.from];
          if (l2) { l2.ready = true; drainQueue(p.from); }
          updateTransfer(p.from, { id: m.id, state: 'accepted' });
        } else if (m.state === 'decline') {
          updateTransfer(p.from, { id: m.id, state: 'declined-by-peer' });
        } else if (m.state === 'failed') {
          updateTransfer(p.from, { id: m.id, state: 'failed', reason: m.reason || 'damaged in transit' });
        } else if (m.state === 'done') {
          updateTransfer(p.from, { id: m.id, state: 'sent' });
        }
        if (activeRef.current === p.from) loadFiles(p.from);
      }

      function fileBubble(f) {
        if (!f || !f.id) return null;
        var out = f.dir === 'out';
        var pv = previewFor(f);
        if (f.name && isImageMime(f.mime) && !previews[f.name]) requestPreview(f.name);
        var state = f.state || '';
        var pct = f.size ? Math.min(100, Math.round(((f.received || f.sent || 0) / f.size) * 100)) : 0;
        return e('div', { key: 'f-' + f.id, className: 'msg file-msg ' + (out ? 'out' : 'in') + (state === 'failed' || state === 'declined' ? ' bad' : '') },
          e('div', { className: 'file-card' },
            pv ? e('img', { className: 'file-preview', src: pv, alt: '', loading: 'lazy' }) : null,
            e('div', { className: 'file-main' },
              e('div', { className: 'file-name' }, e('span', { className: 'file-kind' }, pv ? '' : glyphFor(f.mime)), pv ? '' : e('span', null, esc(f.name || 'file'))),
              e('div', { className: 'file-sub' },
                fmtBytes(f.size) + (f.mime ? ' · ' + String(f.mime).split('/')[0] : ''),
                state === 'sending' || state === 'receiving' ? ' · ' + pct + '%' : '',
                state === 'failed' ? ' · ' + (f.reason || 'failed') : '',
                state === 'declined-by-peer' ? ' · they declined' : ''
              ),
              (state === 'sending' || state === 'receiving') ? e('div', { className: 'progress-track file-bar' }, e('div', { className: 'progress-bar', style: { width: pct + '%' } })) : null
            ),
            state === 'incoming' ? e('div', { className: 'file-acts' },
              e('button', { className: 'btn btn-filled btn-sm', onClick: function () { acceptIncoming(f); } }, 'Accept'),
              e('button', { className: 'btn btn-tonal btn-sm', onClick: function () { declineIncoming(f); } }, 'Decline')
            ) : null,
            state === 'received' ? e('div', { className: 'file-acts' },
              e('button', { className: 'btn btn-tonal btn-sm', onClick: function () { window.ws.social.fileOpen(f.path).catch(function () {}); } }, 'Open'),
              e('button', { className: 'btn btn-tonal btn-sm', onClick: function () { window.ws.social.fileShow(f.path).catch(function () {}); } }, 'Show')
            ) : null,
            state === 'waiting' ? e('div', { className: 'file-acts' }, e('span', { className: 'file-wait' }, 'waiting for them to accept…')) : null
          )
        );
      }

      function glyphFor(mime) {
        var k = String(mime || '').split('/')[0];
        if (k === 'image') return '🖼';
        if (k === 'video') return '🎬';
        if (k === 'audio') return '🎵';
        if (k === 'text') return '📄';
        return '📦';
      }

  function renderMsg(m, idx) {
        var when = m.at ? new Date(m.at) : null;
        var out = m.d === 'out';
        var parts = splitQuote(m.t);
        var rxns = m.reactions || {};
        var rxnKeys = Object.keys(rxns).filter(function (k) { return rxns[k] && rxns[k].length; });
        var sent = m.id && String(m.id).indexOf('tmp-') !== 0;
        var tickState = m.state || 'sent';
        var ticks = out ? e('span', {
          className: 'msg-ticks' + (tickState === 'read' ? ' read' : ''),
          title: tickState === 'read' ? 'Read' : (tickState === 'delivered' ? 'Delivered' : 'Sent'),
        }, (tickState === 'delivered' || tickState === 'read') ? '✓✓' : '✓') : null;
        var bubble = e('div', { className: 'chat-msg ' + (out ? 'out' : 'in') },
          parts.q ? e('div', { className: 'quote-block' }, esc(parts.q)) : null,
          e('div', { className: 'msg-body' }, esc(parts.body)),
          rxnKeys.length ? e('div', { className: 'rxn-chips' },
            rxnKeys.map(function (k) {
              var n = (rxns[k] || []).length;
              var mine = (myHexNow && (rxns[k] || []).indexOf(myHexNow) >= 0) || ((rxns[k] || []).indexOf('me') >= 0);
              return e('button', {
                key: k,
                className: 'rxn-chip' + (mine ? ' rxn-own' : ''),
                onClick: function () { if (sent) toggleReaction(m.id, k); },
                title: 'Tap to toggle',
              }, esc(k) + ' ' + n);
            })
          ) : null,
          ticks,
          e('span', { className: 'chat-time' }, when ? when.toLocaleString() : ''),
          e('span', { className: 'msg-actions' },
            e(IcoBtn, { icon: 'copy', tip: 'Copy message', onClick: function () { copyText(parts.body); } }),
            e(IcoBtn, {
              icon: 'reply', tip: 'Reply',
              onClick: function () { setReplyTo({ id: m.id, t: parts.body }); try { document.getElementById('treeMsgInput').focus(); } catch (_) {} },
            }),
            e(IcoBtn, {
              icon: 'smile', tip: 'React',
              onClick: function () { if (sent) { setPickerFor(pickerFor === m.id ? null : m.id); setPickerTab(0); setPickerQ(''); } },
            }),
            e(IcoBtn, { icon: 'forward', tip: 'Forward to a friend', onClick: function () { setFwdMsg(m); } }),
            sent ? e(IcoBtn, { icon: 'trash', tip: 'Delete message', onClick: function () { setDelFor(delFor === m.id ? null : m.id); } }) : null
          )
        );
        var senderName = activeGroup && m.from ? (friendNames[m.from] || shortUid(m.from)) : activeName;
        return e('div', { key: m.id || idx, className: 'msg-row ' + (out ? 'out' : 'in') },
          out ? bubble : e(HeadDot, { name: senderName }),
          out ? e(HeadDot, { name: myName }) : bubble
        );
      }

      var q = pickerQ.trim().toLowerCase();
      var pickerList = q
        ? RXN_CATS.reduce(function (acc, c) { return acc.concat(c.list); }, []).filter(function (mo, ix, arr) {
          return arr.indexOf(mo) === ix;
        })
        : (RXN_CATS[pickerTab] || RXN_CATS[0]).list;

      /* ---- short handle: the thing you actually tell people ---- */
      async function loadHandle() {
        try {
          var r = await window.ws.social.handleGet();
          if (r && r.ok && r.handle) setHandle(r.handle);
          else if (r && r.ok) setHandle('');
        } catch (_) {}
      }

      async function claimHandleName() {
        var want = String(handleTry || '').trim();
        if (!want) return;
        setHandleMsg('Claiming…');
        try {
          var r = await window.ws.social.handleClaim(want);
          if (!r || !r.ok) { setHandleMsg((r && r.error) || 'Could not claim that name'); return; }
          setHandle((r.handle && r.handle.name) || want);
          setHandleTry('');
          setHandleEdit(false);
          setHandleMsg('');
          toast('Your friends can now add you as @' + ((r.handle && r.handle.name) || want));
        } catch (err) {
          setHandleMsg('Could not reach the relays');
        }
      }

      function copyHandle() {
        try { window.ws.app.copy('@' + handle); toast('Copied @' + handle); } catch (_) {}
      }

      return e('div', { className: 'social-grid th-grid' },
        e('div', { className: 'card th-panel th-side' },
          e('h3', { className: 'card-title' }, 'Your UID'),
          e('p', { className: 'card-sub' }, 'A 63-character UID is impossible to remember, so claim a short name — friends can add you with @' + (handle || 'yourname') + ' instead. A name is yours once claimed: nobody can take it while it is active.'),
          handle && !handleEdit ? e('div', { className: 'handle-row' },
            e('button', { className: 'handle-pill', onClick: copyHandle, 'data-tip': 'Click to copy' },
              e('span', { className: 'handle-at' }, '@'),
              e('span', { className: 'handle-name' }, handle)
            ),
            e('button', {
              className: 'btn btn-tonal btn-sm',
              onClick: function () { setHandleEdit(true); setHandleTry(''); setHandleMsg(''); },
            }, 'Change')
          ) : null,
          (!handle || handleEdit) ? e('div', { className: 'field-row' },
            e('input', {
              className: 'input', value: handleTry,
              placeholder: handle ? 'new name' : 'pick a name: 3-20 letters, numbers, - or _',
              maxLength: 20,
              autoComplete: 'off', autoCorrect: 'off', autoCapitalize: 'off', spellCheck: false,
              onChange: function (ev) { setHandleTry(ev.target.value.replace(/\s/g, '')); },
              onKeyDown: function (ev) { if (ev.key === 'Enter') claimHandleName(); },
            }),
            e('button', {
              className: 'btn btn-filled btn-sm', onClick: claimHandleName,
              disabled: !handleTry || handleTry.length < 3,
              'data-tip': 'Claim this name on the chat relays',
            }, 'Claim'),
            handleEdit && handle ? e('button', {
              className: 'btn btn-tonal btn-sm', onClick: function () { setHandleEdit(false); setHandleMsg(''); },
            }, 'Cancel') : null
          ) : null,
          handleMsg ? e('div', { className: 'hint' }, handleMsg) : null,
          e('div', { className: 'uid-pill-row' },
            e('button', {
              className: 'uid-pill', title: uid || 'Sign in to get your UID',
              onClick: copyUid, 'data-tip': 'Click to copy your full UID',
            },
              e('span', { className: 'uid-dot' }),
              e('span', { className: 'uid-short' }, uid ? shortUid(uid) : 'Sign in to get your UID…'),
              e('span', { className: 'uid-copy' }, 'Copy')
            ),
            uid ? e('button', {
              className: 'btn btn-tonal btn-sm',
              onClick: function () { setShowFull(!showFull); },
            }, showFull ? 'Hide' : 'Show') : null
          ),
          (uid && showFull) ? e('div', { className: 'uid-full' },
            e('code', null, uid),
            e('button', { className: 'btn btn-tonal btn-sm', onClick: copyUid }, 'Copy full')
          ) : null,
          e('div', { className: 'th-div' }),
          e('h3', { className: 'card-title', style: { marginTop: 8 } }, 'Add friend'),
          e('p', { className: 'card-sub' }, "Type their @handle, or paste their npub / UID if they have no name yet."),
          e('div', { className: 'field-row' },
            e('input', {
              className: 'input', value: addInput,
              placeholder: '@handle or npub1…', maxLength: 128,
              autoComplete: 'off', autoCorrect: 'off', autoCapitalize: 'off', spellCheck: false,
              onChange: function (ev) { setAddInput(ev.target.value); },
              onKeyDown: function (ev) { if (ev.key === 'Enter') addFriend(); },
            }),
            e('button', { className: 'btn btn-filled btn-sm', onClick: addFriend, 'data-tip': 'Add this UID as a friend' }, 'Add')
          ),
          hint ? e('div', { className: 'hint' }, hint) : null,
          e('div', { className: 'th-div' }),
          e('div', { className: 'chat-head-row' },
            e('h3', { className: 'card-title', style: { marginTop: 8 } }, 'Friends'),
            e('div', { className: 'chat-head-actions' },
              e('button', {
                className: 'btn btn-tonal btn-sm',
                onClick: function () { setCreatingGroup(true); },
                'data-tip': 'Create a group with your friends',
              }, '+ Group'),
              e('button', {
                className: 'btn btn-tonal btn-sm' + (confirmAll ? ' danger-armed' : ''),
                onClick: deleteAll, 'data-tip': 'Delete every chat and message',
              }, confirmAll ? 'Sure?' : 'Delete all')
            )
          ),
          e('label', { className: 'switch-row friends-only-row' },
            e('span', { className: 'switch' },
              e('input', {
                type: 'checkbox', checked: policy === 'friends',
                onChange: function (ev) { setFriendsOnly(ev.target.checked); },
              }),
              e('span', { className: 'switch-track' }, e('span', { className: 'switch-thumb' }))
            ),
            e('span', { className: 'switch-label' }, 'Only accept messages from friends')
          ),
          e('div', { className: 'mp-results no-anim' },
            (!visibleFriends.length && !visibleGroups.length)
              ? e('div', { className: 'mp-empty' }, archivedCount ? 'No active chats — check archived.' : 'No friends yet — paste a UID above.')
              : visibleFriends.map(function (f) {
                return e('div', {
                  key: f.hex,
                  className: 'acct-item friend-item th-friend' + (activeHex === f.hex ? ' is-active' : ''),
                },
                  e('span', { className: 'presence-wrap' },
                    e(Avatar, { name: f.name }),
                    e('span', {
                      className: 'presence-dot' + (f.presence && f.presence.online ? ' on' : ''),
                      title: (f.presence && f.presence.online) ? 'Online' : 'Offline',
                    })
                  ),
                  e('span', {
                    className: 'acct-names',
                    onClick: function () { openChat(f.hex); },
                    style: { cursor: 'pointer' },
                  },
                    e('b', null, esc(f.name || shortUid(f.npub))),
                    e('i', null, esc(f.handle ? '@' + f.handle : shortUid(f.npub)) + (f.archived ? ' · archived' : ''))
                  ),
                  e('span', { className: 'acct-act' },
                    (f.unread > 0) ? e('span', { className: 'friend-unread' }, f.unread > 99 ? '99+' : String(f.unread)) : null,
                    e('button', {
                      className: 'acct-x', title: 'Remove', 'data-tip': 'Remove friend',
                      onClick: function (ev) { ev.stopPropagation(); removeFriend(f.npub); },
                    }, '×')
                  )
                );
              }).concat(visibleGroups.map(function (g) {
                return e('div', {
                  key: g.id,
                  className: 'acct-item friend-item th-friend' + (activeHex === g.id ? ' is-active' : ''),
                  onClick: function () { openChat(g.id); },
                },
                  e('span', { className: 'acct-avatar group-ava' }, '👥'),
                  e('span', { className: 'acct-names', style: { cursor: 'pointer' } },
                    e('b', null, esc(g.name)),
                    e('i', null, g.memberCount + ' members' + (g.archived ? ' · archived' : ''))
                  ),
                  e('span', { className: 'acct-act' },
                    (g.unread > 0) ? e('span', { className: 'friend-unread' }, g.unread > 99 ? '99+' : String(g.unread)) : null
                  )
                );
              }))
          ),
          archivedCount ? e('button', {
            className: 'archived-toggle',
            onClick: function () { setShowArchived(!showArchived); },
          }, (showArchived ? 'Hide archived' : 'Archived') + ' (' + archivedCount + ')') : null,
          blocked.length ? e('div', { className: 'blocked-block' },
            e('h3', { className: 'card-title' }, 'Blocked'),
            blocked.map(function (b) {
              return e('div', { key: b.hex, className: 'acct-item' },
                e('span', { className: 'acct-avatar' }, '🚫'),
                e('span', { className: 'acct-names' },
                  e('b', null, esc(b.name || shortUid(b.npub))),
                  e('i', null, shortUid(b.npub))
                ),
                e('span', { className: 'acct-act' },
                  e('button', {
                    className: 'btn btn-tonal btn-sm',
                    onClick: function () { unblockUser(b.hex); },
                  }, 'Unblock')
                )
              );
            })
          ) : null
        ),
        e('div', { className: 'card chat-card th-panel th-main' },
          e('div', { className: 'chat-head-row th-chat-head' },
            e('div', null,
              e('h3', { className: 'card-title' }, activeGroup ? ('Group · ' + activeGroup.name) : (active ? ('Chat · ' + (active.name || shortUid(active.npub))) : 'Chat')),
              e('p', { className: 'card-sub' }, activeGroup
                ? (activeGroup.memberCount + ' members' + (activeTyping ? ' · typing…' : ''))
                : (active
                  ? (((active.presence && active.presence.online)
                    ? '🟢 Online'
                    : ((active.presence && active.presence.at)
                      ? lastSeen(active.presence.at) + ' · ' + shortUid(active.npub)
                      : shortUid(active.npub))) + (activeTyping ? ' · typing…' : ''))
                  : 'Pick a friend or group.'))
            ),
            e('div', { className: 'chat-head-actions' },
              activeHex ? e('button', {
                className: 'btn btn-tonal btn-sm', onClick: archiveActive,
                'data-tip': activeArchived ? 'Move back to active chats' : 'Hide this chat in Archived',
              }, activeArchived ? 'Unarchive' : 'Archive') : null,
              active ? e('button', {
                className: 'btn btn-tonal btn-sm danger-ghost', onClick: blockActive,
                'data-tip': 'Block this sender and remove the chat',
              }, 'Block') : null,
              activeHex ? e('button', {
                className: 'btn btn-tonal btn-sm', onClick: clearActive, 'data-tip': 'Delete every message in this chat',
              }, 'Clear chat') : null
            )
          ),
          e('div', { className: 'chat-log-wrap' },
            e('div', { className: 'chat-log', ref: logRef, onScroll: onLogScroll },
              (!msgs || !msgs.length) && (!files || !files.length)
                ? e('div', { className: 'mp-empty' }, 'No conversation yet — say hi.')
                : (msgs || []).map(renderMsg),
              (files || []).filter(function (f) { return f && f.state !== 'offering'; }).map(fileBubble),
              activeTyping ? e('div', { className: 'typing-row' },
                e('span', { className: 'typing-dots' }, e('i'), e('i'), e('i')),
                e('span', null, 'typing…')
              ) : null
            ),
            (!stuck && msgs && msgs.length) ? e('button', {
              className: 'scroll-down', onClick: scrollBottom, 'data-tip': 'Jump to latest',
            }, '↓') : null,
            pickerFor ? e('div', { className: 'rxn-picker' },
              e('div', { className: 'rxn-tabs' },
                RXN_CATS.map(function (c, ci) {
                  return e('button', {
                    key: c.name, title: c.name,
                    className: 'rxn-tab' + (pickerTab === ci && !q ? ' is-active' : ''),
                    onClick: function () { setPickerTab(ci); },
                  }, c.icon);
                }),
                e('button', { className: 'rxn-close', onClick: function () { setPickerFor(null); setPickerQ(''); } }, '✕')
              ),
              e('input', {
                className: 'input rxn-search', value: pickerQ, placeholder: 'Search emoji…',
                autoComplete: 'off', spellCheck: false,
                onChange: function (ev) { setPickerQ(ev.target.value); },
              }),
              e('div', { className: 'rxn-grid' },
                pickerList.map(function (mo) {
                  return e('button', {
                    key: mo, className: 'rxn-pick',
                    onClick: function () { toggleReaction(pickerFor, mo); },
                  }, mo);
                })
              )
            ) : null,
            delFor ? e('div', { className: 'del-pop' },
              e('div', { className: 'fwd-title' }, 'Delete message?'),
              e('button', {
                className: 'btn btn-tonal btn-sm',
                onClick: function () { deleteMsg(delFor, false); },
              }, 'Delete for me'),
              (function () {
                var m = null;
                for (var k = 0; k < (msgs || []).length; k++) {
                  if (msgs[k] && msgs[k].id === delFor) { m = msgs[k]; break; }
                }
                return (m && m.d === 'out' && !activeGroup) ? e('button', {
                  className: 'btn btn-tonal btn-sm danger-armed',
                  onClick: function () { deleteMsg(delFor, true); },
                }, 'Delete for everyone') : null;
              })(),
              e('button', { className: 'btn btn-tonal btn-sm', onClick: function () { setDelFor(null); } }, 'Cancel')
            ) : null,
            fwdMsg ? e('div', { className: 'fwd-pop' },
              e('div', { className: 'fwd-title' }, 'Forward to…'),
              e('div', { className: 'fwd-list' },
                (friends || []).filter(function (f) { return f.hex !== activeHex; }).map(function (f) {
                  return e('button', {
                    key: f.hex, className: 'fwd-item',
                    onClick: function () { forwardTo(f.hex); },
                  },
                    e(HeadDot, { name: f.name }),
                    e('span', null, esc(f.name || shortUid(f.npub)))
                  );
                })
              ),
              e('button', { className: 'btn btn-tonal btn-sm', onClick: function () { setFwdMsg(null); } }, 'Cancel')
            ) : null
          ),
          replyTo ? e('div', { className: 'reply-bar' },
            e('div', { className: 'quote-block' }, esc(String(replyTo.t || '').replace(/\n/g, ' ').slice(0, 120))),
            e('button', { className: 'acct-x', onClick: function () { setReplyTo(null); } }, '×')
          ) : null,
          pending ? e('div', { className: 'reply-bar' },
            e('div', { className: 'quote-block' },
              e('span', { className: 'file-kind' }, glyphFor(pending.mime)),
              ' ' + esc(pending.name) + ' · ' + fmtBytes(pending.size) +
              (pending.mode === 'inline' ? ' (sent through the relays)' : ' (direct link)')
            ),
            e('button', { className: 'acct-x', onClick: function () { setPending(null); } }, '×')
          ) : null,
          e('div', { className: 'mp-search chat-composer th-composer' },
            e('button', {
              className: 'attach-btn', type: 'button', onClick: attachFile,
              disabled: !activeHex, 'data-tip': 'Attach any file',
              'aria-label': 'Attach a file',
            },
              e('svg', { viewBox: '0 0 24 24', 'aria-hidden': 'true' },
                e('path', {
                  d: 'M21.44 11.05l-9.19 9.19a6 6 0 01-8.49-8.49l9.19-9.19a4 4 0 015.66 5.66l-9.2 9.19a2 2 0 01-2.83-2.83l8.49-8.48',
                  fill: 'none', stroke: 'currentColor', strokeWidth: 1.7,
                  strokeLinecap: 'round', strokeLinejoin: 'round',
                })
              )
            ),
            e('input', {
              id: 'treeMsgInput',
              className: 'input', value: msgInput,
              placeholder: 'Message… (Enter to send)', maxLength: 2000,
              autoComplete: 'off', autoCorrect: 'off', autoCapitalize: 'off', spellCheck: false,
              onChange: function (ev) {
                var v = ev.target.value;
                setMsgInput(v);
                if (v.trim() && activeRef.current) {
                  var now = Date.now();
                  if (now - lastTyping.current > 3500) {
                    lastTyping.current = now;
                    try { window.ws.social.typing(activeRef.current).catch(function () {}); } catch (_) {}
                  }
                }
              },
              onKeyDown: function (ev) {
                if (ev.key === 'Enter' && !ev.shiftKey) { ev.preventDefault(); sendMsg(); }
              },
            }),
            e('button', {
              className: 'btn btn-filled btn-sm',
              onClick: function () { if (pending) sendPendingFile(); else sendMsg(); },
              disabled: sending || !activeHex,
              'data-tip': pending ? 'Send this file' : 'Send message',
            }, sending ? '…' : (pending ? 'Send file' : 'Send'))
          ),
          e('div', { className: 'hint' }, online ? '' : 'Connecting to chat relays… messages send when online.'),
          e('label', { className: 'switch-row th-foot' },
            e('span', { className: 'switch' },
              e('input', {
                type: 'checkbox', id: 'socialBgModeReact', defaultChecked: true,
                onChange: function (ev) {
                  (async function () {
                    try { await window.ws.social.bgSet(!!ev.target.checked); } catch (_) {}
                    try { toast(ev.target.checked ? 'Stays in tray for notifications' : 'Closing the window quits fully'); } catch (_) {}
                  })();
                },
              }),
              e('span', { className: 'switch-track' }, e('span', { className: 'switch-thumb' }))
            ),
            e('span', { className: 'switch-label' }, 'Run in background (tray) for message notifications')
          )
        ),
        creatingGroup ? e('div', {
          className: 'group-modal',
          onClick: function (ev) { if (ev.target === ev.currentTarget) setCreatingGroup(false); },
        },
          e('div', { className: 'group-card' },
            e('div', { className: 'chat-head-row' },
              e('h3', { className: 'card-title' }, 'New group'),
              e('button', { className: 'acct-x', onClick: function () { setCreatingGroup(false); } }, '×')
            ),
            e('label', { className: 'lab' }, 'Group name'),
            e('input', {
              className: 'input', value: groupName, maxLength: 48,
              placeholder: 'e.g. Survival squad',
              onChange: function (ev) { setGroupName(ev.target.value); },
            }),
            e('label', { className: 'lab' }, 'Members'),
            (!friends || !friends.length)
              ? e('div', { className: 'mp-empty' }, 'Add friends first.')
              : e('div', { className: 'group-pick-list' },
                friends.map(function (f) {
                  return e('label', { key: f.hex, className: 'group-pick' },
                    e('input', {
                      type: 'checkbox',
                      checked: groupPick.indexOf(f.npub) >= 0,
                      onChange: function () { toggleGroupPick(f.npub); },
                    }),
                    e('span', null, esc(f.name || shortUid(f.npub)))
                  );
                })
              ),
            e('div', { className: 'field-row', style: { justifyContent: 'flex-end' } },
              e('button', { className: 'btn btn-tonal btn-sm', onClick: function () { setCreatingGroup(false); } }, 'Cancel'),
              e('button', { className: 'btn btn-filled btn-sm', onClick: createGroup }, 'Create group')
            )
          )
        ) : null
      );
    }

    try {
      var root = window.ReactDOM.createRoot(rootEl);
      root.render(e(SocialApp));
      window.__socialReactMounted = true;
    } catch (err) {
      try {
        window.ReactDOM.render(e(SocialApp), rootEl);
        window.__socialReactMounted = true;
      } catch (_) {
        rootEl.innerHTML = '<div class="mp-empty">Chat could not start.</div>';
      }
    }
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', mount);
  } else {
    mount();
  }
})();
