// Package social is Tree House: internet friend chat over public Nostr relays,
// with no Tree server in the middle. Every account owns a Nostr keypair and the
// npub is the UID you share. DMs travel gift-wrapped (NIP-59) with legacy kind-4
// messages accepted inbound, and friends, history and unread counts persist per
// account as local JSON.
//
// It is a straight port of social.js: same on-disk store, same relay set, same
// event kinds, so an existing data folder and existing friends keep working.
package social

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"treeclient/internal/nostr"
)

/* --------------------------------- limits --------------------------------- */

const (
	maxFriends = 200
	maxMsgs    = 200
	maxText    = 2000
	maxTombs   = 500
	maxGroups  = 60
	maxBlocked = 500

	presenceKind = 30078
	presenceTTL  = 3 * 60 * 1000

	groupKind   = 20040
	receiptKind = 20041
	typingKind  = 20042
	fileKind    = 20043
	signalKind  = 20044
	dataKind    = 20045

	maxSignalChars = 32000

	handleKind = 30078
	handleD    = "h:"
	handleTTL  = 4 * 24 * 3600 * 1000
)

/* ---------------------------------- store --------------------------------- */

// Friend is one row in the friends list. Name is a cached kind-0 display name;
// Handle is the @name the peer resolved from.
type Friend struct {
	NPub    string `json:"npub"`
	Hex     string `json:"hex"`
	Name    string `json:"name"`
	Handle  string `json:"handle,omitempty"`
	AddedAt int64  `json:"addedAt"`
}

// Message is one chat line, incoming or outgoing, DM or group.
type Message struct {
	D         string              `json:"d"`
	T         string              `json:"t"`
	At        int64               `json:"at"`
	ID        string              `json:"id"`
	From      string              `json:"from,omitempty"`
	State     string              `json:"state,omitempty"`
	GID       string              `json:"gid,omitempty"`
	IDs       []string            `json:"ids,omitempty"`
	Reactions map[string][]string `json:"reactions,omitempty"`
}

// Group is a fan-out DM group: one row per member, no server.
type Group struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Members   []string `json:"members"`
	CreatedAt int64    `json:"createdAt"`
}

// Presence is the last heartbeat seen from a peer.
type Presence struct {
	Online bool  `json:"online"`
	At     int64 `json:"at"`
}

// Settings holds the DM policy.
type Settings struct {
	DMPolicy string `json:"dmPolicy"`
}

// Store is one account's social state, written as social-<uuid>.json.
//
// Meta is map[string]any on purpose: the renderer's peer-name cache lives at
// meta[hex] while meta._selfPublished holds a bare string, and both have to
// survive a rewrite.
type Store struct {
	Friends    []Friend            `json:"friends"`
	Messages   map[string][]Message `json:"messages"`
	Unread     map[string]int      `json:"unread"`
	Meta       map[string]any      `json:"meta"`
	SelfHex    string              `json:"selfHex"`
	Tombstones []string            `json:"tombstones"`
	Presence   map[string]Presence `json:"presence"`
	Settings   Settings            `json:"settings"`
	Blocked    []string            `json:"blocked"`
	Groups     []Group             `json:"groups"`
	Archived   []string            `json:"archived"`
	Handle     string              `json:"handle"`
	HandleAt   int64               `json:"handleAt"`
}

func blankStore() *Store {
	return &Store{
		Friends:    []Friend{},
		Messages:   map[string][]Message{},
		Unread:     map[string]int{},
		Meta:       map[string]any{},
		Tombstones: []string{},
		Presence:   map[string]Presence{},
		Settings:   Settings{DMPolicy: "friends"},
		Blocked:    []string{},
		Groups:     []Group{},
		Archived:   []string{},
	}
}

/* --------------------------------- manager -------------------------------- */

// Manager owns the identity, the relay pool and every account store.
type Manager struct {
	mu   sync.Mutex
	root string
	emit func(map[string]any)

	cur      *current
	subClose func()

	netMu sync.Mutex
	pool  *nostr.Pool

	seenMu    sync.Mutex
	seen      map[string]struct{}
	seenOrder []string

	transfer *Transfer
}

type current struct {
	UUID        string
	Hex         string
	SK          []byte
	NPub        string
	DisplayName string
}

// New builds a manager rooted at dir (the app's user-data folder).
func New(root string) *Manager {
	m := &Manager{seen: map[string]struct{}{}}
	m.SetRoot(root)
	return m
}

// SetRoot points the store at a user-data folder; called again whenever the
// data folder moves.
func (m *Manager) SetRoot(dir string) {
	m.mu.Lock()
	m.root = strings.TrimSpace(dir)
	root := m.root
	m.mu.Unlock()
	if m.transfer == nil {
		m.transfer = NewTransfer(filepath.Join(root, "social", "files"))
	} else {
		m.transfer.Root = filepath.Join(root, "social", "files")
	}
}

// SetEmitter installs the callback that forwards chat activity to the window.
func (m *Manager) SetEmitter(fn func(map[string]any)) { m.emit = fn }

func (m *Manager) emitEvent(v map[string]any) {
	if m.emit == nil || v == nil {
		return
	}
	defer func() { _ = recover() }()
	m.emit(v)
}

// Transfer exposes the file store for the hub's file channels.
func (m *Manager) Transfer() *Transfer {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.transfer == nil {
		m.transfer = NewTransfer(filepath.Join(m.root, "social", "files"))
	}
	return m.transfer
}

func (m *Manager) socialDir() string {
	d := filepath.Join(m.root, "social")
	_ = os.MkdirAll(d, 0o755)
	return d
}

func safeUUID(u string) string {
	var b strings.Builder
	for _, r := range u {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
		if b.Len() >= 64 {
			break
		}
	}
	if b.Len() == 0 {
		return "default"
	}
	return b.String()
}

func (m *Manager) storeFile(uuid string) string {
	return filepath.Join(m.socialDir(), "social-"+safeUUID(uuid)+".json")
}

var (
	validHexRe   = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	groupKeyRe   = regexp.MustCompile(`^g_[a-z0-9]+$`)
	handleOKRe   = regexp.MustCompile(`^[a-z0-9_-]+$`)
	spaceRe      = regexp.MustCompile(`\s`)
)

func validHex(s string) bool { return validHexRe.MatchString(s) }

func isGroupKey(s string) bool { return groupKeyRe.MatchString(s) }

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

/* ------------------------------ store access ------------------------------ */

func (m *Manager) readStoreLocked(uuid string) *Store {
	st := blankStore()
	raw, err := os.ReadFile(m.storeFile(uuid))
	if err != nil {
		return st
	}
	var s Store
	if json.Unmarshal(raw, &s) != nil {
		return st
	}
	if s.Friends == nil {
		s.Friends = []Friend{}
	}
	if len(s.Friends) > maxFriends {
		s.Friends = s.Friends[:maxFriends]
	}
	if s.Messages == nil {
		s.Messages = map[string][]Message{}
	}
	for k, arr := range s.Messages {
		if len(arr) > maxMsgs {
			s.Messages[k] = arr[len(arr)-maxMsgs:]
		}
	}
	if s.Unread == nil {
		s.Unread = map[string]int{}
	}
	if s.Meta == nil {
		s.Meta = map[string]any{}
	}
	if s.Presence == nil {
		s.Presence = map[string]Presence{}
	}
	if s.Settings.DMPolicy != "all" {
		s.Settings.DMPolicy = "friends"
	}
	if s.Blocked == nil {
		s.Blocked = []string{}
	}
	kept := make([]string, 0, len(s.Blocked))
	for _, h := range s.Blocked {
		if validHex(h) {
			kept = append(kept, strings.ToLower(h))
		}
	}
	if len(kept) > maxBlocked {
		kept = kept[:maxBlocked]
	}
	s.Blocked = kept
	if s.Tombstones == nil {
		s.Tombstones = []string{}
	}
	if len(s.Tombstones) > maxTombs {
		s.Tombstones = s.Tombstones[:maxTombs]
	}
	if s.Groups == nil {
		s.Groups = []Group{}
	}
	groups := make([]Group, 0, len(s.Groups))
	for _, g := range s.Groups {
		if !isGroupKey(g.ID) || g.Name == "" {
			continue
		}
		clean := Group{ID: g.ID, Name: clip(g.Name, 48), CreatedAt: g.CreatedAt}
		for _, mem := range g.Members {
			if validHex(mem) && len(clean.Members) < maxFriends {
				clean.Members = append(clean.Members, strings.ToLower(mem))
			}
		}
		if clean.Members == nil {
			clean.Members = []string{}
		}
		groups = append(groups, clean)
	}
	if len(groups) > maxGroups {
		groups = groups[len(groups)-maxGroups:]
	}
	s.Groups = groups
	if s.Archived == nil {
		s.Archived = []string{}
	}
	if len(s.Archived) > 500 {
		s.Archived = s.Archived[:500]
	}
	if s.Handle != "" {
		s.Handle = normalizeHandle(s.Handle)
	}
	return &s
}

func (m *Manager) writeStoreLocked(uuid string, st *Store) {
	if st == nil {
		st = blankStore()
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return
	}
	_ = os.WriteFile(m.storeFile(uuid), raw, 0o644)
}

// readStore is the unlocked entry point for hub handlers.
func (m *Manager) readStore(uuid string) *Store {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.readStoreLocked(uuid)
}

func (m *Manager) writeStore(uuid string, st *Store) {
	m.mu.Lock()
	m.writeStoreLocked(uuid, st)
	m.mu.Unlock()
}

/* ------------------------------- identity -------------------------------- */

func (m *Manager) identity() *current {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cur
}

// SetAccount switches the active account, tearing down the old subscription.
func (m *Manager) SetAccount(uuid string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cur == nil || m.cur.UUID != uuid {
		if m.subClose != nil {
			m.subClose()
		}
		m.subClose = nil
		m.cur = &current{UUID: uuid}
		m.seenMu.Lock()
		m.seen = map[string]struct{}{}
		m.seenOrder = nil
		m.seenMu.Unlock()
	}
	return m.cur.UUID
}

func (m *Manager) requireOnline() (*current, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cur == nil || len(m.cur.SK) == 0 || m.cur.Hex == "" {
		return nil, errors.New("Chat is offline — open the Social tab once while signed in.")
	}
	return m.cur, nil
}

// Account is the uuid the manager is currently acting for.
func (m *Manager) Account() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cur == nil {
		return ""
	}
	return m.cur.UUID
}

/* ---------------------------------- pool ---------------------------------- */

// Relays is the relay set, matching social.js.
func Relays() []string { return append([]string{}, nostr.RelayURLs...) }

func (m *Manager) ensurePool() *nostr.Pool {
	m.netMu.Lock()
	defer m.netMu.Unlock()
	if m.pool != nil {
		return m.pool
	}
	p := nostr.NewPool(nostr.RelayURLs)
	p.SetAuth(func(ev *nostr.Event) error {
		cur := m.identity()
		if cur == nil || len(cur.SK) != 32 {
			return errors.New("no chat identity")
		}
		ev.PubKey = cur.Hex
		ev.CreatedAt = nostr.Now()
		return nostr.Sign(ev, cur.SK)
	})
	m.pool = p
	return p
}

// RelayStatus reports one row per relay for the settings panel.
func (m *Manager) RelayStatus() []map[string]any {
	urls := Relays()
	out := make([]map[string]any, 0, len(urls))
	m.netMu.Lock()
	p := m.pool
	m.netMu.Unlock()
	var status map[string]bool
	if p != nil {
		status = p.Status()
	}
	for _, u := range urls {
		out = append(out, map[string]any{"url": u, "up": status[u]})
	}
	return out
}

// EnsureOnline subscribes the current identity so DMs arrive. Idempotent.
func (m *Manager) EnsureOnline(nsec, displayName string) (map[string]any, error) {
	sk := nostr.SecretOfNsec(nsec)
	if len(sk) != 32 {
		return nil, errors.New("Chat identity is missing — sign in again.")
	}
	hexKey, err := nostr.PublicKeyHex(sk)
	if err != nil || !validHex(hexKey) {
		return nil, errors.New("Chat identity is corrupt — sign in again.")
	}
	npub := nostr.NpubEncode(hexKey)

	m.mu.Lock()
	if m.cur != nil && m.cur.Hex == hexKey && m.subClose != nil {
		if displayName != "" {
			m.cur.DisplayName = clip(displayName, 40)
		}
		uuid := m.cur.UUID
		m.mu.Unlock()
		go m.publishSelfMeta()
		return map[string]any{"npub": npub, "hex": hexKey, "uuid": uuid}, nil
	}
	if m.subClose != nil {
		m.subClose()
	}
	m.subClose = nil
	uuid := ""
	if m.cur != nil {
		uuid = m.cur.UUID
	}
	m.cur = &current{
		UUID:        uuid,
		Hex:         hexKey,
		SK:          sk,
		NPub:        npub,
		DisplayName: clip(displayName, 40),
	}
	storeUUID := uuid
	m.mu.Unlock()

	if storeUUID != "" {
		st := m.readStore(storeUUID)
		st.SelfHex = hexKey
		m.writeStore(storeUUID, st)
	}

	p := m.ensurePool()
	closeSub := p.Subscribe(
		[]nostr.Filter{{Kinds: []int{4, 1059}, Tags: map[string][]string{"p": {hexKey}}}},
		func(ev *nostr.Event) {
			defer func() { _ = recover() }()
			m.HandleEvent(ev, false)
		},
	)

	m.mu.Lock()
	if m.cur != nil && m.cur.Hex == hexKey {
		m.subClose = closeSub
	}
	m.mu.Unlock()

	go m.catchUp()
	go m.publishSelfMeta()
	return map[string]any{"npub": npub, "hex": hexKey, "uuid": storeUUID}, nil
}

// Warmup is EnsureOnline under the name main.js used for background boot.
func (m *Manager) Warmup(nsec, displayName string) (map[string]any, error) {
	return m.EnsureOnline(nsec, displayName)
}

// catchUp pulls the last seven days addressed to us: offline messages and any
// publish that raced ahead of the live subscription. Silent by design.
func (m *Manager) catchUp() {
	cur := m.identity()
	if cur == nil || cur.Hex == "" {
		return
	}
	p := m.ensurePool()
	evs := p.Query([]nostr.Filter{{
		Kinds: []int{1059, 4},
		Tags:  map[string][]string{"p": {cur.Hex}},
		Since: nostr.Now() - 7*24*3600,
	}}, 12*time.Second)
	for _, ev := range evs {
		func() {
			defer func() { _ = recover() }()
			m.HandleEvent(ev, true)
		}()
	}
}

/* ------------------------------ seen dedupe ------------------------------- */

func (m *Manager) markSeen(id string) bool {
	if id == "" {
		return false
	}
	m.seenMu.Lock()
	defer m.seenMu.Unlock()
	if _, ok := m.seen[id]; ok {
		return false
	}
	m.seen[id] = struct{}{}
	m.seenOrder = append(m.seenOrder, id)
	if len(m.seenOrder) > 2000 {
		for _, old := range m.seenOrder[:500] {
			delete(m.seen, old)
		}
		m.seenOrder = m.seenOrder[500:]
	}
	return true
}

/* ------------------------------ event intake ------------------------------ */

type receiptJob struct {
	peer  string
	ids   []string
	state string
}

// HandleEvent folds one relay event into the store. It is the single entry
// point for everything a peer can send us, so the trust checks live here.
func (m *Manager) HandleEvent(ev *nostr.Event, silent bool) {
	if ev == nil {
		return
	}
	cur := m.identity()
	if cur == nil || cur.Hex == "" || len(cur.SK) != 32 {
		return
	}
	if !m.markSeen(ev.ID) {
		return
	}

	var text, from string
	var rumorKind int
	var reactTo, reactEmoji string

	switch ev.Kind {
	case 1059:
		rumor, err := nostr.UnwrapEvent(ev, cur.SK)
		if err != nil {
			return
		}
		switch rumor.Kind {
		case 14, 4, 7, 5, presenceKind, groupKind, receiptKind, typingKind, fileKind, signalKind, dataKind:
		default:
			return
		}
		rumorKind = rumor.Kind
		from = rumor.PubKey
		text = rumor.Content
		if rumorKind == 7 || rumorKind == 5 {
			for _, tg := range rumor.Tags {
				if len(tg) >= 2 && tg[0] == "e" {
					reactTo = tg[1]
				}
			}
			reactEmoji = clip(strings.TrimSpace(text), 8)
		}
	case 4:
		from = ev.PubKey
		plain, err := nostr.NIP04Decrypt(ev.Content, cur.SK, from)
		if err != nil {
			return
		}
		text = plain
	default:
		return
	}

	if !validHex(from) || strings.EqualFold(from, cur.Hex) {
		return
	}
	from = strings.ToLower(from)

	var out []map[string]any
	var jobs []receiptJob

	m.mu.Lock()
	st := m.readStoreLocked(cur.UUID)
	if containsStr(st.Blocked, from) {
		m.mu.Unlock()
		return
	}

	switch {
	case rumorKind == receiptKind:
		// delivery/read receipts upgrade ticks on our outgoing messages only
		var payload struct {
			IDs   []string `json:"ids"`
			State string   `json:"state"`
		}
		if json.Unmarshal([]byte(orEmptyJSON(text)), &payload) == nil {
			ids := make([]string, 0, len(payload.IDs))
			for _, id := range payload.IDs {
				if id != "" && len(ids) < 200 {
					ids = append(ids, id)
				}
			}
			state := "delivered"
			if payload.State == "read" {
				state = "read"
			}
			changed := false
			for key, arr := range st.Messages {
				for i := range arr {
					msg := &arr[i]
					if msg.D != "out" {
						continue
					}
					matched := false
					if msg.ID != "" && containsStr(ids, msg.ID) {
						matched = true
					}
					if !matched {
						for _, id := range msg.IDs {
							if containsStr(ids, id) {
								matched = true
								break
							}
						}
					}
					if !matched {
						continue
					}
					curState := msg.State
					if curState == "" {
						curState = "sent"
					}
					if state == "read" || (state == "delivered" && curState == "sent") {
						msg.State = state
						changed = true
					}
				}
				st.Messages[key] = arr
			}
			if changed {
				m.writeStoreLocked(cur.UUID, st)
				if !silent {
					out = append(out, map[string]any{
						"type": "social-dm", "from": from, "receipts": true, "at": nowMillis(),
					})
				}
			}
		}

	case rumorKind == typingKind:
		var payload struct {
			GID string `json:"gid"`
		}
		_ = json.Unmarshal([]byte(orEmptyJSON(text)), &payload)
		if isGroupKey(payload.GID) {
			if !silent {
				out = append(out, map[string]any{
					"type": "social-dm", "from": from, "group": payload.GID, "typing": true, "at": nowMillis(),
				})
			}
			break
		}
		isFriend := hasFriend(st, from)
		if isFriend || st.Settings.DMPolicy == "all" {
			if !silent {
				out = append(out, map[string]any{
					"type": "social-dm", "from": from, "typing": true, "at": nowMillis(),
				})
			}
		}

	case rumorKind == fileKind || rumorKind == signalKind || rumorKind == dataKind:
		// files obey the same friends-only rule as messages
		if !hasFriend(st, from) && st.Settings.DMPolicy != "all" {
			break
		}
		var payload map[string]any
		if json.Unmarshal([]byte(orEmptyJSON(text)), &payload) != nil {
			break
		}
		id, _ := payload["id"].(string)
		if id == "" {
			break
		}
		if rumorKind == signalKind {
			kind, _ := payload["kind"].(string)
			switch kind {
			case "offer", "answer", "ice", "done", "cancel":
			default:
				break
			}
			sdp, _ := payload["sdp"].(string)
			out = append(out, map[string]any{
				"type": "social-dm", "from": from,
				"file": map[string]any{"signal": map[string]any{
					"id": id, "kind": kind, "sdp": clip(sdp, maxSignalChars), "candidate": payload["candidate"],
				}},
				"at": nowMillis(),
			})
			break
		}
		if rumorKind == fileKind {
			out = append(out, map[string]any{
				"type": "social-dm", "from": from,
				"file": map[string]any{"meta": map[string]any{
					"id":     id,
					"from":   from,
					"state":  strAny(payload["state"], "offer"),
					"name":   SafeName(strAny(payload["name"], "")),
					"size":   maxInt64(0, intAny(payload["size"])),
					"mime":   clip(strAny(payload["mime"], "application/octet-stream"), 100),
					"hash":   strings.ToLower(strAny(payload["hash"], "")),
					"mode":   fileMode(strAny(payload["mode"], "")),
					"reason": clip(strAny(payload["reason"], ""), 160),
				}},
				"at": nowMillis(),
			})
			break
		}
		// inline bytes: verify + store, then tell the chat where it landed
		inlineInfo := &OutInfo{
			ID:   id,
			Name: strAny(payload["name"], ""),
			Size: intAny(payload["size"]),
			Mime: strAny(payload["mime"], ""),
			Hash: strAny(payload["hash"], ""),
			From: from,
		}
		b64 := strAny(payload["b64"], "")
		tf := m.Transfer()
		go func() {
			saved, err := tf.WriteInline(inlineInfo, b64)
			if err != nil {
				m.emitEvent(map[string]any{
					"type": "social-dm", "from": from,
					"file": map[string]any{"meta": map[string]any{
						"id": id, "from": from, "state": "failed",
						"name": SafeName(inlineInfo.Name), "size": 0, "mime": "",
						"hash": "", "mode": "inline", "reason": err.Error(),
					}},
					"at": nowMillis(),
				})
				return
			}
			m.emitEvent(map[string]any{
				"type": "social-dm", "from": from,
				"file":   map[string]any{"saved": saved, "id": id},
				"at":     nowMillis(),
				"notify": true,
				"text":   "You received a file",
			})
		}()

	case rumorKind == groupKind:
		var payload struct {
			GID     string   `json:"gid"`
			Name    string   `json:"name"`
			Members []string `json:"members"`
			Text    string   `json:"text"`
		}
		if json.Unmarshal([]byte(orEmptyJSON(text)), &payload) != nil || !isGroupKey(payload.GID) {
			break
		}
		clean := clip(payload.Text, maxText)
		if strings.TrimSpace(clean) == "" {
			break
		}
		if containsStr(st.Tombstones, ev.ID) {
			break
		}
		idx := -1
		for i := range st.Groups {
			if st.Groups[i].ID == payload.GID {
				idx = i
				break
			}
		}
		if idx < 0 {
			members := make([]string, 0, len(payload.Members)+1)
			for _, h := range payload.Members {
				if validHex(h) && !containsStr(members, strings.ToLower(h)) && len(members) < maxFriends {
					members = append(members, strings.ToLower(h))
				}
			}
			if len(members) == 0 {
				members = []string{from}
			}
			name := clip(strAny(payload.Name, "Group"), 48)
			if name == "" {
				name = "Group"
			}
			st.Groups = append(st.Groups, Group{
				ID: payload.GID, Name: name, Members: members, CreatedAt: nowMillis(),
			})
			if len(st.Groups) > maxGroups {
				st.Groups = st.Groups[len(st.Groups)-maxGroups:]
			}
			idx = len(st.Groups) - 1
		} else {
			for _, h := range payload.Members {
				if validHex(h) {
					lh := strings.ToLower(h)
					if !containsStr(st.Groups[idx].Members, lh) && len(st.Groups[idx].Members) < maxFriends {
						st.Groups[idx].Members = append(st.Groups[idx].Members, lh)
					}
				}
			}
		}
		arr := st.Messages[payload.GID]
		for _, mm := range arr {
			if mm.ID == ev.ID {
				m.mu.Unlock()
				return
			}
		}
		at := nowMillis()
		if ev.CreatedAt > 0 {
			at = ev.CreatedAt * 1000
		}
		arr = append(arr, Message{D: "in", T: clean, At: at, ID: ev.ID, From: from})
		if len(arr) > maxMsgs {
			arr = arr[len(arr)-maxMsgs:]
		}
		st.Messages[payload.GID] = arr
		st.Unread[payload.GID]++
		m.writeStoreLocked(cur.UUID, st)
		jobs = append(jobs, receiptJob{peer: from, ids: []string{ev.ID}, state: "delivered"})
		if !silent {
			out = append(out, map[string]any{
				"type": "social-dm", "from": from, "group": payload.GID,
				"groupName": st.Groups[idx].Name, "text": clip(clean, 160), "at": nowMillis(),
			})
		}

	case rumorKind == presenceKind:
		var payload struct {
			Online bool `json:"online"`
		}
		_ = json.Unmarshal([]byte(orEmptyJSON(text)), &payload)
		st.Presence[from] = Presence{Online: payload.Online, At: nowMillis()}
		m.writeStoreLocked(cur.UUID, st)
		if !silent {
			out = append(out, map[string]any{
				"type": "social-dm", "from": from, "presence": payload.Online, "at": nowMillis(),
			})
		}

	case rumorKind == 5:
		// deletion: drop it, and tombstone the id so the relay replaying the
		// original later cannot resurrect it
		if reactTo == "" {
			break
		}
		rememberTomb(st, reactTo)
		if arr, ok := st.Messages[from]; ok {
			kept := arr[:0]
			for _, mm := range arr {
				if mm.ID != reactTo {
					kept = append(kept, mm)
				}
			}
			st.Messages[from] = kept
		}
		m.writeStoreLocked(cur.UUID, st)
		if !silent {
			out = append(out, map[string]any{
				"type": "social-dm", "from": from, "deleted": reactTo, "at": nowMillis(),
			})
		}

	case rumorKind == 7:
		if reactTo == "" || reactEmoji == "" {
			break
		}
		if toggleReaction(st, from, reactTo, reactEmoji, from) {
			m.writeStoreLocked(cur.UUID, st)
			if !silent {
				out = append(out, map[string]any{
					"type": "social-dm", "from": from, "react": reactEmoji, "msgId": reactTo, "at": nowMillis(),
				})
			}
		}

	default:
		// ordinary DM
		text = clip(text, maxText)
		if strings.TrimSpace(text) == "" {
			m.mu.Unlock()
			return
		}
		if containsStr(st.Tombstones, ev.ID) {
			break
		}
		isFriend := hasFriend(st, from)
		if !isFriend && st.Settings.DMPolicy != "all" {
			break
		}
		arr := st.Messages[from]
		dup := false
		for _, mm := range arr {
			if mm.ID == ev.ID {
				dup = true
				break
			}
		}
		if dup {
			break
		}
		at := nowMillis()
		if ev.CreatedAt > 0 {
			at = ev.CreatedAt * 1000
		}
		arr = append(arr, Message{D: "in", T: text, At: at, ID: ev.ID})
		if len(arr) > maxMsgs {
			arr = arr[len(arr)-maxMsgs:]
		}
		st.Messages[from] = arr
		st.Unread[from]++
		// "all messages" auto-adds the sender, or the DM is stored with no
		// friend row and looks exactly like chat not working
		if !isFriend && st.Settings.DMPolicy == "all" && len(st.Friends) < maxFriends {
			st.Friends = append([]Friend{{
				NPub: nostr.NpubEncode(from), Hex: from, AddedAt: nowMillis(),
			}}, st.Friends...)
		}
		m.writeStoreLocked(cur.UUID, st)
		jobs = append(jobs, receiptJob{peer: from, ids: []string{ev.ID}, state: "delivered"})
		go m.fetchMeta(from)
		if !silent {
			out = append(out, map[string]any{
				"type": "social-dm", "from": from, "text": clip(text, 160), "at": nowMillis(),
			})
		}
	}
	m.mu.Unlock()

	for _, j := range jobs {
		j := j
		go m.sendReceipt(cur.UUID, j.peer, j.ids, j.state)
	}
	for _, v := range out {
		m.emitEvent(v)
	}
}

/* ------------------------------ store helpers ----------------------------- */

func rememberTomb(st *Store, id string) {
	if id == "" {
		return
	}
	if containsStr(st.Tombstones, id) {
		return
	}
	st.Tombstones = append([]string{id}, st.Tombstones...)
	if len(st.Tombstones) > maxTombs {
		st.Tombstones = st.Tombstones[:maxTombs]
	}
}

func toggleReaction(st *Store, threadKey, msgID, emoji, byHex string) bool {
	arr, ok := st.Messages[threadKey]
	if !ok {
		return false
	}
	for i := range arr {
		if arr[i].ID != msgID {
			continue
		}
		if arr[i].Reactions == nil {
			arr[i].Reactions = map[string][]string{}
		}
		list := arr[i].Reactions[emoji]
		at := -1
		for j, h := range list {
			if h == byHex {
				at = j
				break
			}
		}
		if at >= 0 {
			list = append(list[:at], list[at+1:]...)
		} else {
			list = append(list, byHex)
		}
		if len(list) > 0 {
			arr[i].Reactions[emoji] = list
		} else {
			delete(arr[i].Reactions, emoji)
		}
		if len(arr[i].Reactions) == 0 {
			arr[i].Reactions = nil
		}
		st.Messages[threadKey] = arr
		return true
	}
	return false
}

func hasFriend(st *Store, hexKey string) bool {
	for _, f := range st.Friends {
		if strings.EqualFold(f.Hex, hexKey) {
			return true
		}
	}
	return false
}

func containsStr(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func nowMillis() int64 { return time.Now().UnixMilli() }

func orEmptyJSON(s string) string {
	if strings.TrimSpace(s) == "" {
		return "{}"
	}
	return s
}

func strAny(v any, fallback string) string {
	if v == nil {
		return fallback
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func intAny(v any) int64 {
	switch t := v.(type) {
	case float64:
		return int64(t)
	case int64:
		return t
	case int:
		return int64(t)
	case json.Number:
		n, _ := t.Int64()
		return n
	}
	return 0
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func fileMode(s string) string {
	if s == "p2p" {
		return "p2p"
	}
	return "inline"
}

/* --------------------------------- policy --------------------------------- */

// ListFriends returns the friend rows sorted by most recent activity.
func (m *Manager) ListFriends(uuid string) []map[string]any {
	m.SetAccount(uuid)
	st := m.readStore(uuid)
	out := make([]map[string]any, 0, len(st.Friends))
	for _, f := range st.Friends {
		name := m.friendName(uuid, f.Hex, f.Name)
		pr, ok := st.Presence[f.Hex]
		presence := map[string]any{"online": false, "at": int64(0)}
		if ok {
			fresh := pr.Online && (nowMillis()-pr.At) < presenceTTL
			presence = map[string]any{"online": fresh, "at": pr.At}
		}
		var last any
		if arr := st.Messages[f.Hex]; len(arr) > 0 {
			last = arr[len(arr)-1]
		}
		handle := f.Handle
		nameOut := name
		if nameOut == "" {
			nameOut = f.Name
		}
		if nameOut == "" {
			nameOut = ShortUID(f.NPub)
		}
		out = append(out, map[string]any{
			"npub":     f.NPub,
			"hex":      f.Hex,
			"handle":   handle,
			"name":     nameOut,
			"addedAt":  f.AddedAt,
			"unread":   st.Unread[f.Hex],
			"last":     last,
			"archived": containsStr(st.Archived, f.Hex),
			"presence": presence,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return lastAt(out[i]) > lastAt(out[j])
	})
	return out
}

func lastAt(row map[string]any) int64 {
	if v, ok := row["last"].(Message); ok {
		return v.At
	}
	return 0
}

// AddFriend resolves an npub, hex key or @handle and stores it.
func (m *Manager) AddFriend(uuid, peer string) (map[string]any, error) {
	m.SetAccount(uuid)
	resolved, err := m.ResolvePeer(peer)
	if err != nil {
		return nil, err
	}
	hexKey := resolved.Hex
	cur := m.identity()

	m.mu.Lock()
	st := m.readStoreLocked(uuid)
	if (cur != nil && cur.Hex == hexKey) || (st.SelfHex != "" && st.SelfHex == hexKey) {
		m.mu.Unlock()
		return nil, errors.New("That is your own UID.")
	}
	if len(st.Friends) >= maxFriends {
		m.mu.Unlock()
		return nil, errors.New("Friend list is full.")
	}
	for i := range st.Friends {
		if st.Friends[i].Hex == hexKey {
			st.Friends[i].NPub = resolved.NPub
			if resolved.Name != "" {
				st.Friends[i].Handle = resolved.Name
			}
			m.writeStoreLocked(uuid, st)
			row := st.Friends[i]
			m.mu.Unlock()
			return map[string]any{
				"npub": resolved.NPub, "hex": hexKey, "name": row.Name,
				"handle": row.Handle, "existed": true,
			}, nil
		}
	}
	m.writeStoreLocked(uuid, st)
	m.mu.Unlock()

	m.fetchMeta(hexKey)

	m.mu.Lock()
	st = m.readStoreLocked(uuid)
	name := ""
	if raw, ok := st.Meta[hexKey].(map[string]any); ok {
		name, _ = raw["name"].(string)
	}
	st.Friends = append([]Friend{{
		NPub: resolved.NPub, Hex: hexKey, Name: name,
		Handle: resolved.Name, AddedAt: nowMillis(),
	}}, st.Friends...)
	filtered := st.Blocked[:0]
	for _, h := range st.Blocked {
		if h != hexKey {
			filtered = append(filtered, h)
		}
	}
	st.Blocked = filtered
	m.writeStoreLocked(uuid, st)
	m.mu.Unlock()

	return map[string]any{
		"npub": resolved.NPub, "hex": hexKey, "name": name,
		"handle": resolved.Name, "existed": false,
	}, nil
}

// RemoveFriend drops the row, wipes the history and tombstones every id so the
// relay replay cannot bring it back.
func (m *Manager) RemoveFriend(uuid, peer string) map[string]any {
	m.SetAccount(uuid)
	s := strings.TrimSpace(peer)
	hexKey := ""
	if validHexRe.MatchString(s) {
		hexKey = strings.ToLower(s)
	} else {
		hexKey = nostr.HexOfNpub(s)
	}
	m.mu.Lock()
	st := m.readStoreLocked(uuid)
	before := len(st.Friends)
	kept := st.Friends[:0]
	for _, f := range st.Friends {
		if f.Hex != hexKey && f.NPub != s {
			kept = append(kept, f)
		}
	}
	st.Friends = kept
	if hexKey != "" {
		for _, mm := range st.Messages[hexKey] {
			if mm.ID != "" {
				rememberTomb(st, mm.ID)
			}
		}
		delete(st.Messages, hexKey)
		delete(st.Unread, hexKey)
		arch := st.Archived[:0]
		for _, x := range st.Archived {
			if x != hexKey {
				arch = append(arch, x)
			}
		}
		st.Archived = arch
	}
	m.writeStoreLocked(uuid, st)
	m.mu.Unlock()
	return map[string]any{"removed": before != len(kept)}
}

// ListGroups returns the group rows sorted by recent activity.
func (m *Manager) ListGroups(uuid string) []map[string]any {
	m.SetAccount(uuid)
	st := m.readStore(uuid)
	out := make([]map[string]any, 0, len(st.Groups))
	for _, g := range st.Groups {
		var last any
		var lastTime int64
		if arr := st.Messages[g.ID]; len(arr) > 0 {
			last = arr[len(arr)-1]
			lastTime = arr[len(arr)-1].At
		}
		if lastTime == 0 {
			lastTime = g.CreatedAt
		}
		out = append(out, map[string]any{
			"id":          g.ID,
			"name":        g.Name,
			"members":     g.Members,
			"memberCount": len(g.Members),
			"createdAt":   g.CreatedAt,
			"unread":      st.Unread[g.ID],
			"last":        last,
			"archived":    containsStr(st.Archived, g.ID),
			"_sort":       lastTime,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i]["_sort"].(int64) > out[j]["_sort"].(int64)
	})
	for _, row := range out {
		delete(row, "_sort")
	}
	return out
}

// CreateGroup makes a local group row; sending fans out one DM per member.
func (m *Manager) CreateGroup(uuid, name string, npubs []string) (map[string]any, error) {
	m.SetAccount(uuid)
	cleanName := clip(strings.TrimSpace(name), 48)
	if cleanName == "" {
		return nil, errors.New("Give the group a name.")
	}
	members := []string{}
	for _, n := range npubs {
		h := nostr.HexOfNpub(n)
		if h != "" && !containsStr(members, h) {
			members = append(members, h)
		}
	}
	cur := m.identity()
	m.mu.Lock()
	st := m.readStoreLocked(uuid)
	self := ""
	if cur != nil {
		self = cur.Hex
	}
	if self == "" {
		self = st.SelfHex
	}
	if validHex(self) && !containsStr(members, strings.ToLower(self)) {
		members = append([]string{strings.ToLower(self)}, members...)
	}
	if len(members) < 2 {
		m.mu.Unlock()
		return nil, errors.New("Pick at least one friend for the group.")
	}
	if len(members) > maxFriends {
		members = members[:maxFriends]
	}
	g := Group{
		ID:        "g_" + base36(nowMillis()) + nostr.RandHex(2),
		Name:      cleanName,
		Members:   members,
		CreatedAt: nowMillis(),
	}
	st.Groups = append(st.Groups, g)
	if len(st.Groups) > maxGroups {
		st.Groups = st.Groups[len(st.Groups)-maxGroups:]
	}
	m.writeStoreLocked(uuid, st)
	m.mu.Unlock()
	return map[string]any{
		"id": g.ID, "name": g.Name, "members": g.Members, "createdAt": g.CreatedAt,
	}, nil
}

// DMPolicy returns the policy plus the blocked rows for the settings panel.
func (m *Manager) DMPolicy(uuid string) map[string]any {
	m.SetAccount(uuid)
	st := m.readStore(uuid)
	blocked := make([]map[string]any, 0, len(st.Blocked))
	for _, h := range st.Blocked {
		name := ""
		if raw, ok := st.Meta[h].(map[string]any); ok {
			name, _ = raw["name"].(string)
		}
		blocked = append(blocked, map[string]any{
			"hex": h, "npub": nostr.NpubEncode(h), "name": nullable(name),
		})
	}
	return map[string]any{"dmPolicy": st.Settings.DMPolicy, "blocked": blocked}
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// SetDMPolicy flips friends-only / all messages.
func (m *Manager) SetDMPolicy(uuid, policy string) map[string]any {
	m.SetAccount(uuid)
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.readStoreLocked(uuid)
	if policy == "all" {
		st.Settings.DMPolicy = "all"
	} else {
		st.Settings.DMPolicy = "friends"
	}
	m.writeStoreLocked(uuid, st)
	return map[string]any{"dmPolicy": st.Settings.DMPolicy}
}

// Block drops the peer, wipes the thread and refuses anything further.
func (m *Manager) Block(uuid, peer string) (map[string]any, error) {
	m.SetAccount(uuid)
	s := strings.TrimSpace(peer)
	hexKey := ""
	if validHexRe.MatchString(s) {
		hexKey = strings.ToLower(s)
	} else {
		hexKey = nostr.HexOfNpub(s)
	}
	if !validHex(hexKey) {
		return nil, errors.New("That UID is not valid.")
	}
	m.mu.Lock()
	st := m.readStoreLocked(uuid)
	if !containsStr(st.Blocked, hexKey) {
		st.Blocked = append([]string{hexKey}, st.Blocked...)
	}
	if len(st.Blocked) > maxBlocked {
		st.Blocked = st.Blocked[:maxBlocked]
	}
	kept := st.Friends[:0]
	for _, f := range st.Friends {
		if f.Hex != hexKey {
			kept = append(kept, f)
		}
	}
	st.Friends = kept
	for _, mm := range st.Messages[hexKey] {
		if mm.ID != "" {
			rememberTomb(st, mm.ID)
		}
	}
	delete(st.Messages, hexKey)
	delete(st.Unread, hexKey)
	arch := st.Archived[:0]
	for _, x := range st.Archived {
		if x != hexKey {
			arch = append(arch, x)
		}
	}
	st.Archived = arch
	m.writeStoreLocked(uuid, st)
	m.mu.Unlock()
	return map[string]any{"ok": true, "hex": hexKey}, nil
}

// Unblock removes the peer from the block list.
func (m *Manager) Unblock(uuid, hexKey string) map[string]any {
	m.SetAccount(uuid)
	target := strings.ToLower(strings.TrimSpace(hexKey))
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.readStoreLocked(uuid)
	kept := st.Blocked[:0]
	for _, h := range st.Blocked {
		if h != target {
			kept = append(kept, h)
		}
	}
	st.Blocked = kept
	m.writeStoreLocked(uuid, st)
	return map[string]any{"ok": true}
}

func resolveThread(st *Store, input string) (key string, hexKey string, group *Group) {
	s := strings.TrimSpace(input)
	for i := range st.Groups {
		if st.Groups[i].ID == s {
			return st.Groups[i].ID, "", &st.Groups[i]
		}
	}
	h := ""
	if validHexRe.MatchString(s) {
		h = strings.ToLower(s)
	} else {
		h = nostr.HexOfNpub(s)
	}
	return h, h, nil
}

// SetArchived files a chat away or brings it back.
func (m *Manager) SetArchived(uuid, peer string, on bool) (map[string]any, error) {
	m.SetAccount(uuid)
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.readStoreLocked(uuid)
	key, _, _ := resolveThread(st, peer)
	if key == "" {
		return nil, errors.New("Unknown chat.")
	}
	set := map[string]bool{}
	for _, x := range st.Archived {
		set[x] = true
	}
	if on {
		set[key] = true
	} else {
		delete(set, key)
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	if len(out) > 500 {
		out = out[:500]
	}
	st.Archived = out
	m.writeStoreLocked(uuid, st)
	return map[string]any{"ok": true, "archived": on && containsStr(st.Archived, key)}, nil
}

// History returns the tail of one conversation.
func (m *Manager) History(uuid, peer string, limit int) ([]Message, error) {
	m.SetAccount(uuid)
	st := m.readStore(uuid)
	key, _, _ := resolveThread(st, peer)
	if key == "" {
		return nil, errors.New("Unknown chat.")
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 200 {
		limit = 200
	}
	arr := st.Messages[key]
	if len(arr) > limit {
		arr = arr[len(arr)-limit:]
	}
	if arr == nil {
		arr = []Message{}
	}
	return arr, nil
}

// MarkRead clears the badge and fires read receipts back.
func (m *Manager) MarkRead(uuid, peer string) map[string]any {
	m.SetAccount(uuid)
	var jobs []receiptJob
	m.mu.Lock()
	st := m.readStoreLocked(uuid)
	key, hexKey, group := resolveThread(st, peer)
	if key == "" {
		m.mu.Unlock()
		return map[string]any{"ok": false}
	}
	changed := false
	if _, ok := st.Unread[key]; ok {
		delete(st.Unread, key)
		changed = true
	}
	if changed {
		m.writeStoreLocked(uuid, st)
	}
	if hexKey != "" {
		ids := []string{}
		for _, mm := range st.Messages[hexKey] {
			if mm.D == "in" && mm.ID != "" {
				ids = append(ids, mm.ID)
			}
		}
		if len(ids) > 100 {
			ids = ids[len(ids)-100:]
		}
		if len(ids) > 0 {
			jobs = append(jobs, receiptJob{peer: hexKey, ids: ids, state: "read"})
		}
	} else if group != nil {
		bySender := map[string][]string{}
		for _, mm := range st.Messages[key] {
			if mm.D != "in" || !validHex(mm.From) || mm.ID == "" {
				continue
			}
			bySender[mm.From] = append(bySender[mm.From], mm.ID)
		}
		for sender, ids := range bySender {
			if len(ids) > 100 {
				ids = ids[len(ids)-100:]
			}
			jobs = append(jobs, receiptJob{peer: sender, ids: ids, state: "read"})
		}
	}
	m.mu.Unlock()
	for _, j := range jobs {
		j := j
		go m.sendReceipt(uuid, j.peer, j.ids, j.state)
	}
	return map[string]any{"ok": true}
}

// TotalUnread is the badge count across every thread.
func (m *Manager) TotalUnread(uuid string) int {
	st := m.readStore(uuid)
	total := 0
	for _, v := range st.Unread {
		total += v
	}
	return total
}

// ClearChat wipes one thread, or all of them when peer is empty. Every wiped id
// is tombstoned so a relaunch cannot resurrect it.
func (m *Manager) ClearChat(uuid, peer string) (string, error) {
	m.SetAccount(uuid)
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.readStoreLocked(uuid)
	s := strings.TrimSpace(peer)
	if s == "" {
		for key, arr := range st.Messages {
			_ = key
			for _, mm := range arr {
				if mm.ID != "" {
					rememberTomb(st, mm.ID)
				}
			}
		}
		st.Messages = map[string][]Message{}
		st.Unread = map[string]int{}
		m.writeStoreLocked(uuid, st)
		return "all", nil
	}
	key, _, _ := resolveThread(st, s)
	if key == "" {
		return "", errors.New("Unknown chat.")
	}
	for _, mm := range st.Messages[key] {
		if mm.ID != "" {
			rememberTomb(st, mm.ID)
		}
	}
	delete(st.Messages, key)
	delete(st.Unread, key)
	m.writeStoreLocked(uuid, st)
	return key, nil
}

/* --------------------------------- handles -------------------------------- */

// NormalizeHandle is the JS rule: 3-20 chars, lowercase, no spaces.
func normalizeHandle(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = strings.TrimLeft(s, "@")
	if len(s) < 3 || len(s) > 20 {
		return ""
	}
	if spaceRe.MatchString(s) {
		return ""
	}
	if !handleOKRe.MatchString(s) {
		return ""
	}
	return s
}

// ShortUID abbreviates an npub for display.
func ShortUID(npub string) string {
	if len(npub) > 16 {
		return npub[:8] + "…" + npub[len(npub)-4:]
	}
	return npub
}

// Peer is a resolved conversation target.
type Peer struct {
	Hex  string `json:"hex"`
	NPub string `json:"npub"`
	Name string `json:"name"`
}

// ResolvePeer accepts @name, name, npub… or raw hex.
func (m *Manager) ResolvePeer(input string) (*Peer, error) {
	s := strings.TrimSpace(input)
	if s == "" {
		return nil, nil
	}
	if validHexRe.MatchString(s) {
		h := strings.ToLower(s)
		return &Peer{Hex: h, NPub: nostr.NpubEncode(h)}, nil
	}
	if h := normalizeHandle(s); h != "" {
		if found := m.lookupHandle(h); found != nil {
			return found, nil
		}
	}
	if strings.HasPrefix(strings.ToLower(s), "npub") {
		h := nostr.HexOfNpub(s)
		if h == "" {
			return nil, nil
		}
		return &Peer{Hex: h, NPub: nostr.NpubEncode(h)}, nil
	}
	return nil, nil
}

// lookupHandle queries the relays for the earliest claim on a name.
func (m *Manager) lookupHandle(name string) *Peer {
	h := normalizeHandle(name)
	if h == "" {
		return nil
	}
	p := m.ensurePool()
	if p == nil {
		return nil
	}
	evs := p.Query([]nostr.Filter{{
		Kinds: []int{handleKind},
		Tags:  map[string][]string{"d": {handleD + h}},
	}}, 6*time.Second)
	return pickEarliestClaim(evs, h)
}

// LookupHandle is the strict public form used by the lookup channel.
func (m *Manager) LookupHandle(name string) (*Peer, error) {
	h := normalizeHandle(name)
	if h == "" {
		return nil, errors.New("Use 3-20 letters, numbers, - or _. No spaces.")
	}
	p := m.ensurePool()
	evs := p.Query([]nostr.Filter{{
		Kinds: []int{handleKind},
		Tags:  map[string][]string{"d": {handleD + h}},
	}}, 6*time.Second)
	if len(evs) == 0 {
		// An empty result is a real answer: nobody claimed it.
		return nil, nil
	}
	return pickEarliestClaim(evs, h), nil
}

// pickEarliestClaim: of every event claiming this name, the earliest one owns
// it, so a later claim can never steal a name.
func pickEarliestClaim(evs []*nostr.Event, h string) *Peer {
	var best *nostr.Event
	for _, ev := range evs {
		if ev == nil || ev.Sig == "" || ev.PubKey == "" {
			continue
		}
		var body map[string]any
		if json.Unmarshal([]byte(ev.Content), &body) != nil {
			continue
		}
		if strAny(body["name"], "") != h {
			continue
		}
		if best == nil || ev.CreatedAt < best.CreatedAt {
			best = ev
		}
	}
	if best == nil {
		return nil
	}
	hexKey := strings.ToLower(best.PubKey)
	if !validHex(hexKey) {
		return nil
	}
	return &Peer{Hex: hexKey, NPub: nostr.NpubEncode(hexKey), Name: h}
}

// ClaimHandle signs and publishes a name, then reads it back before reporting
// success: a name that only exists locally would be handed to the next person.
func (m *Manager) ClaimHandle(uuid, name string) (map[string]any, error) {
	m.SetAccount(uuid)
	me, err := m.requireOnline()
	if err != nil {
		return nil, err
	}
	h := normalizeHandle(name)
	if h == "" {
		return nil, errors.New("Use 3-20 letters, numbers, - or _. No spaces.")
	}
	if taken, lookErr := m.LookupHandle(h); lookErr == nil && taken != nil && taken.Hex != me.Hex {
		return nil, fmt.Errorf("@%s is already taken by %s. A claimed name cannot be taken twice.", h, ShortUID(taken.NPub))
	}
	body, _ := json.Marshal(map[string]any{
		"v": 1, "name": h, "npub": me.NPub, "at": nowMillis(),
	})
	ev := &nostr.Event{
		Kind:      handleKind,
		PubKey:    me.Hex,
		CreatedAt: nostr.Now(),
		Tags:      [][]string{{"d", handleD + h}},
		Content:   string(body),
	}
	if err := nostr.Sign(ev, me.SK); err != nil {
		return nil, err
	}
	if err := m.publishFast(ev); err != nil {
		return nil, err
	}
	back, lookErr := m.LookupHandle(h)
	if lookErr != nil || back == nil || back.Hex != me.Hex {
		if back != nil && back.Hex != me.Hex {
			return nil, fmt.Errorf("The relays did not record your claim for @%s — it belongs to %s.", h, ShortUID(back.NPub))
		}
		return nil, fmt.Errorf("The relays did not record your claim for @%s — try again in a moment.", h)
	}
	m.mu.Lock()
	st := m.readStoreLocked(me.UUID)
	st.Handle = h
	st.HandleAt = nowMillis()
	m.writeStoreLocked(me.UUID, st)
	m.mu.Unlock()
	return map[string]any{"name": h, "npub": me.NPub, "hex": me.Hex}, nil
}

// GetHandle reports the claimed name for the settings row.
func (m *Manager) GetHandle(uuid string) map[string]any {
	m.SetAccount(uuid)
	st := m.readStore(uuid)
	npub := ""
	if cur := m.identity(); cur != nil && cur.UUID == uuid {
		npub = cur.NPub
	}
	return map[string]any{"ok": true, "handle": st.Handle, "at": st.HandleAt, "npub": npub}
}

// RefreshHandle re-publishes a claim that is about to be pruned.
func (m *Manager) RefreshHandle(uuid string) map[string]any {
	m.SetAccount(uuid)
	st := m.readStore(uuid)
	if st.Handle == "" {
		return map[string]any{"ok": true, "claimed": false}
	}
	if nowMillis()-st.HandleAt < handleTTL {
		return map[string]any{"ok": true, "claimed": true, "fresh": true}
	}
	if _, err := m.ClaimHandle(uuid, st.Handle); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "claimed": true}
}
