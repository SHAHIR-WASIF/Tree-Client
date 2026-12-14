package nostr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Filter is a NIP-01 subscription filter. Tag filters are carried in Tags and
// serialized as the "#<letter>" keys the protocol expects.
type Filter struct {
	Kinds   []int
	Authors []string
	IDs     []string
	Since   int64
	Until   int64
	Limit   int
	Tags    map[string][]string
}

// MarshalJSON emits only the fields that were set, so a filter never asks a
// relay for something broader than intended.
func (f Filter) MarshalJSON() ([]byte, error) {
	m := map[string]any{}
	if len(f.Kinds) > 0 {
		m["kinds"] = f.Kinds
	}
	if len(f.Authors) > 0 {
		m["authors"] = f.Authors
	}
	if len(f.IDs) > 0 {
		m["ids"] = f.IDs
	}
	if f.Since > 0 {
		m["since"] = f.Since
	}
	if f.Until > 0 {
		m["until"] = f.Until
	}
	if f.Limit > 0 {
		m["limit"] = f.Limit
	}
	for k, v := range f.Tags {
		if len(v) == 0 {
			continue
		}
		m["#"+k] = v
	}
	return json.Marshal(m)
}

type pubResult struct {
	ok  bool
	msg string
}

type subscription struct {
	id      string
	filters []Filter
	onEvent func(*Event)
	onEOSE  func()
	once    sync.Once
}

// relayConn is one websocket with a reconnect loop and a live subscription
// table. A relay that drops is re-dialled and every subscription is re-sent, so
// a chat does not silently go deaf.
type relayConn struct {
	url  string
	auth func(*Event) error

	mu sync.Mutex
	ws *websocket.Conn
	up bool

	subMu sync.Mutex
	subs  map[string]*subscription

	pendMu sync.Mutex
	pend   map[string]chan pubResult

	done      chan struct{}
	closeOnce sync.Once
}

func newRelayConn(url string) *relayConn {
	c := &relayConn{
		url:  url,
		subs: map[string]*subscription{},
		pend: map[string]chan pubResult{},
		done: make(chan struct{}),
	}
	go c.loop()
	return c
}

func (c *relayConn) isUp() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.up
}

func (c *relayConn) loop() {
	backoff := time.Second
	for {
		select {
		case <-c.done:
			return
		default:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		ws, _, err := websocket.Dial(ctx, c.url, nil)
		cancel()
		if err != nil {
			select {
			case <-c.done:
				return
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
		c.mu.Lock()
		c.ws = ws
		c.up = true
		c.mu.Unlock()
		c.resubscribe()
		c.readLoop(ws)
		c.mu.Lock()
		c.ws = nil
		c.up = false
		c.mu.Unlock()
		select {
		case <-c.done:
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func (c *relayConn) readLoop(ws *websocket.Conn) {
	for {
		_, data, err := ws.Read(context.Background())
		if err != nil {
			return
		}
		var msg []json.RawMessage
		if json.Unmarshal(data, &msg) != nil || len(msg) < 2 {
			continue
		}
		var kind string
		if json.Unmarshal(msg[0], &kind) != nil {
			continue
		}
		switch kind {
		case "EVENT":
			var subID string
			_ = json.Unmarshal(msg[1], &subID)
			if len(msg) < 3 {
				continue
			}
			var ev Event
			if json.Unmarshal(msg[2], &ev) != nil {
				continue
			}
			c.dispatch(subID, &ev)
		case "OK":
			var id string
			_ = json.Unmarshal(msg[1], &id)
			ok := false
			text := ""
			if len(msg) > 2 {
				_ = json.Unmarshal(msg[2], &ok)
			}
			if len(msg) > 3 {
				_ = json.Unmarshal(msg[3], &text)
			}
			c.resolve(id, ok, text)
		case "EOSE":
			var subID string
			_ = json.Unmarshal(msg[1], &subID)
			c.eose(subID)
		case "CLOSED":
			var subID string
			_ = json.Unmarshal(msg[1], &subID)
			c.eose(subID)
		case "AUTH":
			var challenge string
			if len(msg) > 1 {
				_ = json.Unmarshal(msg[1], &challenge)
			}
			c.authNow(challenge)
		}
	}
}

// authNow answers a NIP-42 challenge for relays that require it before writes.
// A missing identity simply leaves the challenge unanswered: reads still work.
func (c *relayConn) authNow(challenge string) {
	if c.auth == nil || challenge == "" {
		return
	}
	ev := &Event{
		Kind:      22242,
		CreatedAt: Now(),
		Tags:      [][]string{{"relay", c.url}, {"challenge", challenge}},
		Content:   "",
	}
	if err := c.auth(ev); err != nil {
		return
	}
	_ = c.send([]any{"AUTH", ev})
}

func (c *relayConn) send(v any) error {
	c.mu.Lock()
	ws := c.ws
	c.mu.Unlock()
	if ws == nil {
		return errors.New("relay not connected")
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return ws.Write(ctx, websocket.MessageText, b)
}

func (c *relayConn) dispatch(subID string, ev *Event) {
	c.subMu.Lock()
	sub := c.subs[subID]
	c.subMu.Unlock()
	if sub == nil || sub.onEvent == nil {
		return
	}
	// A relay is untrusted input: drop anything whose id or signature does not
	// verify before it can reach a chat.
	if !Verify(ev) {
		return
	}
	sub.onEvent(ev)
}

func (c *relayConn) eose(subID string) {
	c.subMu.Lock()
	sub := c.subs[subID]
	c.subMu.Unlock()
	if sub == nil || sub.onEOSE == nil {
		return
	}
	sub.once.Do(sub.onEOSE)
}

func (c *relayConn) resolve(id string, ok bool, text string) {
	c.pendMu.Lock()
	ch, exists := c.pend[id]
	c.pendMu.Unlock()
	if !exists {
		return
	}
	select {
	case ch <- pubResult{ok: ok, msg: text}:
	default:
	}
}

func (c *relayConn) addSub(id string, filters []Filter, onEvent func(*Event), onEOSE func()) {
	sub := &subscription{id: id, filters: filters, onEvent: onEvent, onEOSE: onEOSE}
	c.subMu.Lock()
	c.subs[id] = sub
	c.subMu.Unlock()
	c.sendSub(sub)
}

func (c *relayConn) sendSub(sub *subscription) {
	c.mu.Lock()
	ws := c.ws
	c.mu.Unlock()
	if ws == nil {
		return
	}
	msg := make([]any, 0, len(sub.filters)+2)
	msg = append(msg, "REQ", sub.id)
	for _, f := range sub.filters {
		msg = append(msg, f)
	}
	_ = c.send(msg)
}

func (c *relayConn) removeSub(id string) {
	c.subMu.Lock()
	_, ok := c.subs[id]
	delete(c.subs, id)
	c.subMu.Unlock()
	if ok {
		_ = c.send([]any{"CLOSE", id})
	}
}

func (c *relayConn) resubscribe() {
	c.subMu.Lock()
	list := make([]*subscription, 0, len(c.subs))
	for _, s := range c.subs {
		list = append(list, s)
	}
	c.subMu.Unlock()
	for _, s := range list {
		c.sendSub(s)
	}
}

func (c *relayConn) publish(ctx context.Context, ev *Event) error {
	ch := make(chan pubResult, 1)
	c.pendMu.Lock()
	c.pend[ev.ID] = ch
	c.pendMu.Unlock()
	defer func() {
		c.pendMu.Lock()
		delete(c.pend, ev.ID)
		c.pendMu.Unlock()
	}()
	if err := c.send([]any{"EVENT", ev}); err != nil {
		return err
	}
	select {
	case r := <-ch:
		if !r.ok {
			if r.msg == "" {
				r.msg = "rejected"
			}
			return fmt.Errorf("%s: %s", c.url, r.msg)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *relayConn) close() {
	c.closeOnce.Do(func() {
		close(c.done)
		c.mu.Lock()
		ws := c.ws
		c.mu.Unlock()
		if ws != nil {
			_ = ws.Close(websocket.StatusNormalClosure, "")
		}
	})
}

/* ---------------------------------- pool ---------------------------------- */

// Pool fans the same calls across every configured relay. Publishes resolve on
// the first relay that accepts (one slow relay must not stall a message), and
// queries gather until every relay reports end-of-stored-events or the window
// closes.
type Pool struct {
	conns []*relayConn
	mu    sync.Mutex
	auth  func(*Event) error
}

// NewPool dials every URL immediately and keeps them alive.
func NewPool(urls []string) *Pool {
	p := &Pool{}
	for _, u := range urls {
		if u == "" {
			continue
		}
		p.conns = append(p.conns, newRelayConn(u))
	}
	return p
}

// SetAuth installs the NIP-42 signer used when a relay demands authentication.
func (p *Pool) SetAuth(fn func(*Event) error) {
	p.mu.Lock()
	p.auth = fn
	p.mu.Unlock()
}

func (p *Pool) signer() func(*Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.auth
}

// URLs lists the relays this pool owns, in configuration order.
func (p *Pool) URLs() []string {
	out := make([]string, 0, len(p.conns))
	for _, c := range p.conns {
		out = append(out, c.url)
	}
	return out
}

// Status reports connectivity per relay for the settings page.
func (p *Pool) Status() map[string]bool {
	out := make(map[string]bool, len(p.conns))
	for _, c := range p.conns {
		out[c.url] = c.isUp()
	}
	return out
}

// Connected counts the relays currently up.
func (p *Pool) Connected() int {
	n := 0
	for _, c := range p.conns {
		if c.isUp() {
			n++
		}
	}
	return n
}

// WaitConnected blocks until at least one relay socket is up or the budget
// runs out. A freshly created pool dials in the background: without this,
// the first publish of a session raced the dial and failed with
// "relay not connected" even though the sockets came up a second later.
func (p *Pool) WaitConnected(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if p.Connected() > 0 {
			return true
		}
		if time.Now().After(deadline) {
			return p.Connected() > 0
		}
		time.Sleep(120 * time.Millisecond)
	}
}

func isNotConnectedErr(err error) bool {
	return err != nil && err.Error() == "relay not connected"
}

// betterErr keeps the most informative publish failure: a real rejection or
// timeout from a live relay beats a dead socket's "relay not connected".
func betterErr(cur, next error) error {
	if cur == nil {
		return next
	}
	if isNotConnectedErr(cur) && next != nil && !isNotConnectedErr(next) {
		return next
	}
	return cur
}

// Publish sends to every relay in parallel and returns as soon as one accepts.
func (p *Pool) Publish(ev *Event, maxWait time.Duration) error {
	if ev == nil {
		return errors.New("nothing to publish")
	}
	if maxWait <= 0 {
		maxWait = 9 * time.Second
	}
	// Wire the auth signer into each connection lazily so a reconnect after a
	// sign-in picks it up.
	if fn := p.signer(); fn != nil {
		for _, c := range p.conns {
			c.auth = fn
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), maxWait+3*time.Second)
	defer cancel()

	// Sockets that are down cannot accept anything; don't spend a goroutine
	// (or the error slot) on them. publishFast's WaitConnected + retry
	// covers a socket that comes up moments later.
	targets := make([]*relayConn, 0, len(p.conns))
	for _, c := range p.conns {
		if c.isUp() {
			targets = append(targets, c)
		}
	}
	if len(targets) == 0 {
		return errors.New("No relay is connected right now — check your connection and try again.")
	}

	type res struct{ err error }
	results := make(chan res, len(targets))
	for _, conn := range targets {
		go func(conn *relayConn) {
			e := conn.publish(ctx, ev)
			select {
			case results <- res{err: e}:
			default:
			}
		}(conn)
	}
	var first error
	var got int
	for i := 0; i < len(targets); i++ {
		select {
		case r := <-results:
			got++
			if r.err == nil {
				return nil
			}
			first = betterErr(first, r.err)
		case <-ctx.Done():
			if first == nil {
				first = errors.New("relays timed out")
			}
			return first
		}
	}
	if got == 0 {
		return errors.New("no relays configured")
	}
	if first == nil {
		first = errors.New("no relay accepted the event")
	}
	if isNotConnectedErr(first) {
		return errors.New("No relay is connected right now — check your connection and try again.")
	}
	return first
}

// Query runs a one-shot subscription and returns every verified event it saw.
func (p *Pool) Query(filters []Filter, maxWait time.Duration) []*Event {
	if maxWait <= 0 {
		maxWait = 12 * time.Second
	}
	id := "q" + RandHex(8)
	var mu sync.Mutex
	seen := map[string]bool{}
	out := []*Event{}
	done := make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(done) }) }

	onEvent := func(ev *Event) {
		mu.Lock()
		if !seen[ev.ID] {
			seen[ev.ID] = true
			out = append(out, ev)
		}
		mu.Unlock()
	}

	// Only relays that are UP when the query starts can ever answer EOSE.
	// Requiring every configured relay made each query burn its full window
	// whenever one relay was down — with five relays, a single dead socket
	// doubled every lookup (handle claims paid it twice). A relay that
	// connects mid-query still counts when its EOSE lands.
	expect := 0
	for _, c := range p.conns {
		if c.isUp() {
			expect++
		}
	}
	if expect == 0 {
		return out
	}
	var eoseMu sync.Mutex
	closed := 0
	onEOSE := func() {
		eoseMu.Lock()
		closed++
		all := closed >= expect
		eoseMu.Unlock()
		if all {
			finish()
		}
	}

	for _, c := range p.conns {
		c.addSub(id, filters, onEvent, onEOSE)
	}
	select {
	case <-done:
	case <-time.After(maxWait):
	}
	for _, c := range p.conns {
		c.removeSub(id)
	}
	mu.Lock()
	defer mu.Unlock()
	return out
}

// Subscribe keeps a live subscription open across reconnects. The returned
// function closes it.
func (p *Pool) Subscribe(filters []Filter, onEvent func(*Event)) func() {
	id := "s" + RandHex(8)
	for _, c := range p.conns {
		c.addSub(id, filters, onEvent, nil)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			for _, c := range p.conns {
				c.removeSub(id)
			}
		})
	}
}

// Close tears down every relay connection.
func (p *Pool) Close() {
	for _, c := range p.conns {
		c.close()
	}
}

// RelayURLs is the default relay set, matching social.js so an existing
// account keeps finding its friends.
var RelayURLs = []string{
	"wss://relay.damus.io",
	"wss://nos.lol",
	"wss://relay.primal.net",
	"wss://relay.nostr.band",
	"wss://relay.snort.social",
}
