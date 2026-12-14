package social

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"treeclient/internal/nostr"
)

/* ------------------------------ publishing -------------------------------- */

// publishFast sends to every relay and returns on the first acceptance, with
// one short retry: a single relay hiccup must not swallow a message.
func (m *Manager) publishFast(ev *nostr.Event) error {
	p := m.ensurePool()
	if p == nil {
		return errors.New("Relay pool unavailable.")
	}
	// A cold pool is still dialing its sockets. Give them a bounded moment
	// to come up instead of failing the first write of a session.
	p.WaitConnected(6 * time.Second)
	err := p.Publish(ev, 6*time.Second)
	if err == nil {
		return nil
	}
	time.Sleep(800 * time.Millisecond)
	p.WaitConnected(3 * time.Second)
	return p.Publish(ev, 6*time.Second)
}

// publishSelfMeta advertises our Minecraft name as the kind-0 profile so friends
// see a name and a head instead of an npub. Throttled per name.
func (m *Manager) publishSelfMeta() {
	defer func() { _ = recover() }()
	cur := m.identity()
	if cur == nil || len(cur.SK) != 32 || cur.Hex == "" {
		return
	}
	name := strings.TrimSpace(clip(cur.DisplayName, 40))
	if name == "" {
		return
	}
	st := m.readStore(cur.UUID)
	if prev, ok := st.Meta["_selfPublished"].(string); ok && prev == name {
		return
	}
	body, _ := json.Marshal(map[string]any{
		"name":    name,
		"about":   "Tree Client friend chat",
		"website": "treeclient",
	})
	ev := &nostr.Event{
		Kind:      0,
		PubKey:    cur.Hex,
		CreatedAt: nostr.Now(),
		Tags:      [][]string{},
		Content:   string(body),
	}
	if err := nostr.Sign(ev, cur.SK); err != nil {
		return
	}
	if err := m.publishFast(ev); err != nil {
		return
	}
	m.mu.Lock()
	st = m.readStoreLocked(cur.UUID)
	st.Meta["_selfPublished"] = name
	m.writeStoreLocked(cur.UUID, st)
	m.mu.Unlock()
}

// fetchMeta resolves a peer's kind-0 display name (7-day disk cache).
func (m *Manager) fetchMeta(hexKey string) string {
	if !validHex(hexKey) {
		return ""
	}
	m.mu.Lock()
	cur := m.cur
	m.mu.Unlock()
	if cur == nil {
		return ""
	}
	st := m.readStore(cur.UUID)
	if raw, ok := st.Meta[hexKey].(map[string]any); ok {
		at, _ := raw["at"].(float64)
		name, _ := raw["name"].(string)
		if name != "" && nowMillis()-int64(at) < 7*24*3600*1000 {
			return name
		}
	}
	p := m.ensurePool()
	evs := p.Query([]nostr.Filter{{
		Kinds:   []int{0},
		Authors: []string{hexKey},
		Limit:   1,
	}}, 9*time.Second)
	if len(evs) == 0 {
		return ""
	}
	// newest kind-0 wins (it is a replaceable event)
	best := evs[0]
	for _, ev := range evs[1:] {
		if ev.CreatedAt > best.CreatedAt {
			best = ev
		}
	}
	var body map[string]any
	if json.Unmarshal([]byte(best.Content), &body) != nil {
		return ""
	}
	name := clip(strAny(body["name"], strAny(body["display_name"], strAny(body["username"], ""))), 40)
	if name == "" {
		return ""
	}
	m.mu.Lock()
	st = m.readStoreLocked(cur.UUID)
	st.Meta[hexKey] = map[string]any{"name": name, "at": nowMillis()}
	m.writeStoreLocked(cur.UUID, st)
	m.mu.Unlock()
	return name
}

// friendName uses the cache, else the wire, else the stored fallback.
func (m *Manager) friendName(uuid, hexKey, fallback string) string {
	if !validHex(hexKey) {
		return fallback
	}
	st := m.readStore(uuid)
	if raw, ok := st.Meta[hexKey].(map[string]any); ok {
		at, _ := raw["at"].(float64)
		name, _ := raw["name"].(string)
		if name != "" && nowMillis()-int64(at) < 7*24*3600*1000 {
			return name
		}
	}
	if name := m.fetchMeta(hexKey); name != "" {
		return name
	}
	return fallback
}

/* --------------------------------- sending -------------------------------- */

// wrapRumor gift-wraps one rumor for a peer and publishes it.
func (m *Manager) wrapRumor(me *current, peerHex string, kind int, content string, extra ...[]string) (*nostr.Event, error) {
	tags := [][]string{{"p", peerHex}}
	for _, t := range extra {
		tags = append(tags, t)
	}
	rumor := &nostr.Event{
		Kind:      kind,
		PubKey:    me.Hex,
		CreatedAt: nostr.Now(),
		Tags:      tags,
		Content:   content,
	}
	wrapped, err := nostr.WrapEvent(rumor, me.SK, peerHex)
	if err != nil {
		return nil, err
	}
	if err := m.publishFast(wrapped); err != nil {
		return wrapped, err
	}
	return wrapped, nil
}

func peerHexOf(peer string) string {
	s := strings.TrimSpace(peer)
	if validHexRe.MatchString(s) {
		return strings.ToLower(s)
	}
	return nostr.HexOfNpub(s)
}

// SendTo delivers a DM, or fans a group message out to every member.
func (m *Manager) SendTo(uuid, peer, text string) (any, error) {
	m.SetAccount(uuid)
	s := strings.TrimSpace(peer)
	if isGroupKey(s) {
		return m.SendGroup(uuid, s, text)
	}
	me, err := m.requireOnline()
	if err != nil {
		return nil, err
	}
	hexKey := peerHexOf(s)
	if hexKey == "" {
		return nil, errors.New("That UID is not valid.")
	}
	if hexKey == me.Hex {
		return nil, errors.New("That is your own UID.")
	}
	clean := clip(strings.TrimSpace(text), maxText)
	if clean == "" {
		return nil, errors.New("Write something first.")
	}
	wrapped, err := m.wrapRumor(me, hexKey, 14, clean)
	if err != nil && wrapped == nil {
		return nil, errors.New("No relay accepted the message — check connection.")
	}

	m.mu.Lock()
	st := m.readStoreLocked(me.UUID)
	isFriend := hasFriend(st, hexKey)
	if !isFriend && len(st.Friends) < maxFriends {
		npub := nostr.NpubEncode(hexKey)
		st.Friends = append([]Friend{{NPub: npub, Hex: hexKey, AddedAt: nowMillis()}}, st.Friends...)
	}
	arr := st.Messages[hexKey]
	id := "out-" + base36(nowMillis())
	if wrapped != nil && wrapped.ID != "" {
		id = wrapped.ID
	}
	msg := Message{D: "out", T: clean, At: nowMillis(), ID: id, State: "sent"}
	arr = append(arr, msg)
	if len(arr) > maxMsgs {
		arr = arr[len(arr)-maxMsgs:]
	}
	st.Messages[hexKey] = arr
	m.writeStoreLocked(me.UUID, st)
	m.mu.Unlock()

	if err != nil {
		return nil, errors.New("No relay accepted the message — check connection.")
	}
	return msg, nil
}

// SendGroup fans one payload out as a DM per member (never to ourselves).
func (m *Manager) SendGroup(uuid, gid, text string) (any, error) {
	m.SetAccount(uuid)
	me, err := m.requireOnline()
	if err != nil {
		return nil, err
	}
	clean := clip(strings.TrimSpace(text), maxText)
	if clean == "" {
		return nil, errors.New("Write something first.")
	}
	st := m.readStore(me.UUID)
	var g *Group
	for i := range st.Groups {
		if st.Groups[i].ID == gid {
			g = &st.Groups[i]
			break
		}
	}
	if g == nil {
		return nil, errors.New("Group not found.")
	}
	payload, _ := json.Marshal(map[string]any{
		"v": 1, "gid": g.ID, "name": g.Name, "members": g.Members, "text": clean,
	})
	sent := 0
	ids := []string{}
	for _, hexKey := range g.Members {
		if !validHex(hexKey) || hexKey == me.Hex {
			continue
		}
		wrapped, err := m.wrapRumor(me, hexKey, groupKind, string(payload))
		if err != nil {
			continue
		}
		if wrapped != nil && wrapped.ID != "" {
			ids = append(ids, wrapped.ID)
		}
		sent++
	}
	if sent == 0 {
		return nil, errors.New("No group member could be reached — check your connection.")
	}
	msg := Message{
		D: "out", T: clean, At: nowMillis(),
		ID: "gout-" + base36(nowMillis()) + nostr.RandHex(1),
		IDs: ids, State: "sent", GID: g.ID,
	}
	m.mu.Lock()
	st = m.readStoreLocked(me.UUID)
	arr := st.Messages[g.ID]
	arr = append(arr, msg)
	if len(arr) > maxMsgs {
		arr = arr[len(arr)-maxMsgs:]
	}
	st.Messages[g.ID] = arr
	m.writeStoreLocked(me.UUID, st)
	m.mu.Unlock()
	return msg, nil
}

// SendReaction publishes a kind-7 reaction and applies it locally at once.
func (m *Manager) SendReaction(uuid, peer, msgID, emoji string) (map[string]any, error) {
	m.SetAccount(uuid)
	me, err := m.requireOnline()
	if err != nil {
		return nil, err
	}
	s := strings.TrimSpace(peer)
	em := clip(strings.TrimSpace(emoji), 8)
	if isGroupKey(s) {
		id := strings.TrimSpace(msgID)
		if id == "" || em == "" {
			return map[string]any{"ok": false}, nil
		}
		m.mu.Lock()
		st := m.readStoreLocked(me.UUID)
		ok := toggleReaction(st, s, id, em, me.Hex)
		if ok {
			m.writeStoreLocked(me.UUID, st)
		}
		m.mu.Unlock()
		return map[string]any{"ok": ok}, nil
	}
	hexKey := peerHexOf(s)
	if hexKey == "" {
		return nil, errors.New("That UID is not valid.")
	}
	id := strings.TrimSpace(msgID)
	if id == "" {
		return nil, errors.New("Unknown message.")
	}
	if em == "" {
		return nil, errors.New("Pick a reaction.")
	}
	_, err = m.wrapRumor(me, hexKey, 7, em, []string{"e", id})
	if err != nil {
		return nil, errors.New("No relay accepted the reaction — check connection.")
	}
	m.mu.Lock()
	st := m.readStoreLocked(me.UUID)
	if toggleReaction(st, hexKey, id, em, me.Hex) {
		m.writeStoreLocked(me.UUID, st)
	}
	m.mu.Unlock()
	return map[string]any{"ok": true}, nil
}

// SendDelete removes one message locally, and tells the peer when everyone.
func (m *Manager) SendDelete(uuid, peer, msgID string, everyone bool) error {
	m.SetAccount(uuid)
	me, err := m.requireOnline()
	if err != nil {
		return err
	}
	id := strings.TrimSpace(msgID)
	if id == "" || strings.HasPrefix(id, "tmp-") {
		return errors.New("Message is still sending.")
	}
	m.mu.Lock()
	st := m.readStoreLocked(me.UUID)
	key, hexKey, _ := resolveThread(st, peer)
	if key == "" {
		m.mu.Unlock()
		return errors.New("Unknown chat.")
	}
	arr := st.Messages[key]
	found := -1
	for i := range arr {
		if arr[i].ID == id {
			found = i
			break
		}
	}
	if found < 0 {
		m.mu.Unlock()
		return errors.New("Message not found.")
	}
	arr = append(arr[:found], arr[found+1:]...)
	st.Messages[key] = arr
	rememberTomb(st, id)
	m.writeStoreLocked(me.UUID, st)
	m.mu.Unlock()

	if everyone && hexKey != "" {
		if _, err := m.wrapRumor(me, hexKey, 5, id, []string{"e", id}); err != nil {
			return errors.New("Deleted for you, but the other side could not be reached.")
		}
	}
	return nil
}

// sendReceipt is the two-tick / blue-tick upgrade. Best effort by design.
func (m *Manager) sendReceipt(uuid, peerHex string, ids []string, state string) {
	defer func() { _ = recover() }()
	if !validHex(peerHex) || len(ids) == 0 {
		return
	}
	me, err := m.requireOnline()
	if err != nil {
		return
	}
	clean := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" && len(clean) < 200 {
			clean = append(clean, id)
		}
	}
	if len(clean) == 0 {
		return
	}
	want := "delivered"
	if state == "read" {
		want = "read"
	}
	body, _ := json.Marshal(map[string]any{"ids": clean, "state": want})
	_, _ = m.wrapRumor(me, peerHex, receiptKind, string(body))
}

// SendTyping publishes a typing flag; it is never stored and never notified.
func (m *Manager) SendTyping(uuid, peer string) map[string]any {
	m.SetAccount(uuid)
	me, err := m.requireOnline()
	if err != nil {
		return map[string]any{"ok": false}
	}
	raw := strings.TrimSpace(peer)
	if isGroupKey(raw) {
		st := m.readStore(me.UUID)
		var g *Group
		for i := range st.Groups {
			if st.Groups[i].ID == raw {
				g = &st.Groups[i]
				break
			}
		}
		if g == nil {
			return map[string]any{"ok": false}
		}
		body, _ := json.Marshal(map[string]any{"typing": true, "gid": g.ID})
		okAny := false
		for _, hexKey := range g.Members {
			if !validHex(hexKey) || hexKey == me.Hex {
				continue
			}
			if _, err := m.wrapRumor(me, hexKey, typingKind, string(body)); err == nil {
				okAny = true
			}
		}
		return map[string]any{"ok": okAny}
	}
	hexKey := peerHexOf(raw)
	if !validHex(hexKey) || hexKey == me.Hex {
		return map[string]any{"ok": false}
	}
	body, _ := json.Marshal(map[string]any{"typing": true})
	if _, err := m.wrapRumor(me, hexKey, typingKind, string(body)); err != nil {
		return map[string]any{"ok": false}
	}
	return map[string]any{"ok": true}
}

// PublishPresence flips our own dot instantly and heartbeats every friend.
// Fire-and-forget: it never throws and never blocks shutdown.
func (m *Manager) PublishPresence(uuid, nsec string, online bool) {
	defer func() { _ = recover() }()
	m.SetAccount(uuid)
	sk := nostr.SecretOfNsec(nsec)
	if len(sk) != 32 {
		return
	}
	hexKey, err := nostr.PublicKeyHex(sk)
	if err != nil || !validHex(hexKey) {
		return
	}
	m.mu.Lock()
	st := m.readStoreLocked(uuid)
	targets := make([]string, 0, len(st.Friends))
	for _, f := range st.Friends {
		if validHex(f.Hex) && len(targets) < maxFriends {
			targets = append(targets, f.Hex)
		}
	}
	if st.Presence == nil {
		st.Presence = map[string]Presence{}
	}
	st.Presence[hexKey] = Presence{Online: online, At: nowMillis()}
	m.writeStoreLocked(uuid, st)
	m.mu.Unlock()
	if len(targets) == 0 {
		return
	}
	p := m.ensurePool()
	if p == nil {
		return
	}
	body, _ := json.Marshal(map[string]any{"v": 1, "online": online, "ts": nowMillis()})
	for _, to := range targets {
		rumor := &nostr.Event{
			Kind:      presenceKind,
			PubKey:    hexKey,
			CreatedAt: nostr.Now(),
			Tags:      [][]string{{"p", to}},
			Content:   string(body),
		}
		wrapped, err := nostr.WrapEvent(rumor, sk, to)
		if err != nil {
			continue
		}
		_ = p.Publish(wrapped, 5*time.Second)
	}
}

/* ------------------------------ file sending ------------------------------ */

// SendFileInfo announces a file: small ones inline, bigger ones over a direct
// link.
func (m *Manager) SendFileInfo(uuid, peer string, info *OutInfo) (map[string]any, error) {
	m.SetAccount(uuid)
	me, err := m.requireOnline()
	if err != nil {
		return nil, err
	}
	hexKey := peerHexOf(peer)
	if hexKey == "" {
		return nil, errors.New("That UID is not valid.")
	}
	if hexKey == me.Hex {
		return nil, errors.New("That is your own UID.")
	}
	if info == nil {
		return nil, errors.New("Unknown transfer.")
	}
	mode := fileMode(info.Mode)
	payload, _ := json.Marshal(map[string]any{
		"id":    info.ID,
		"state": "offer",
		"name":  SafeName(info.Name),
		"size":  maxInt64(0, info.Size),
		"mime":  clip(info.Mime, 100),
		"hash":  strings.ToLower(info.Hash),
		"mode":  mode,
	})
	wrapped, err := m.wrapRumor(me, hexKey, fileKind, string(payload))
	if err != nil {
		return nil, errors.New("No relay accepted the offer — check connection.")
	}
	id := "local-" + base36(nowMillis())
	if wrapped != nil && wrapped.ID != "" {
		id = wrapped.ID
	}
	return map[string]any{"id": id, "hex": hexKey}, nil
}

// SendFileState accepts, declines or cancels an offer.
func (m *Manager) SendFileState(uuid, peer, id, state, reason string) error {
	m.SetAccount(uuid)
	me, err := m.requireOnline()
	if err != nil {
		return err
	}
	hexKey := peerHexOf(peer)
	if hexKey == "" {
		return errors.New("That UID is not valid.")
	}
	payload, _ := json.Marshal(map[string]any{
		"id":     id,
		"state":  strAny(state, "accept"),
		"reason": clip(reason, 160),
	})
	_, err = m.wrapRumor(me, hexKey, fileKind, string(payload))
	return err
}

// SendFileSignal carries one WebRTC offer/answer/ICE candidate.
func (m *Manager) SendFileSignal(uuid, peer, id, kind, sdp string, candidate any) error {
	m.SetAccount(uuid)
	me, err := m.requireOnline()
	if err != nil {
		return err
	}
	hexKey := peerHexOf(peer)
	if hexKey == "" {
		return errors.New("That UID is not valid.")
	}
	payload, _ := json.Marshal(map[string]any{
		"id":        id,
		"kind":      kind,
		"sdp":       clip(sdp, maxSignalChars),
		"candidate": candidate,
	})
	_, err = m.wrapRumor(me, hexKey, signalKind, string(payload))
	return err
}

// SendFileInline puts the whole (small) file inside one encrypted event.
func (m *Manager) SendFileInline(uuid, peer string, info *OutInfo, b64 string) error {
	m.SetAccount(uuid)
	me, err := m.requireOnline()
	if err != nil {
		return err
	}
	hexKey := peerHexOf(peer)
	if hexKey == "" {
		return errors.New("That UID is not valid.")
	}
	if info == nil {
		return errors.New("Unknown transfer.")
	}
	payload, _ := json.Marshal(map[string]any{
		"id":   info.ID,
		"name": SafeName(info.Name),
		"size": maxInt64(0, info.Size),
		"mime": clip(info.Mime, 100),
		"hash": strings.ToLower(info.Hash),
		"b64":  b64,
	})
	_, err = m.wrapRumor(me, hexKey, dataKind, string(payload))
	return err
}

/* --------------------------------- helpers -------------------------------- */

const base36Alphabet = "0123456789abcdefghijklmnopqrstuvwxyz"

// base36 renders a millisecond stamp the way Date.now().toString(36) did, so
// locally generated ids keep the same rough shape.
func base36(n int64) string {
	if n <= 0 {
		return "0"
	}
	buf := make([]byte, 0, 12)
	for n > 0 {
		buf = append(buf, base36Alphabet[n%36])
		n /= 36
	}
	for i, j := 0, len(buf)-1; i < j; i, j = i+1, j-1 {
		buf[i], buf[j] = buf[j], buf[i]
	}
	return string(buf)
}

var _ = fmt.Sprint
