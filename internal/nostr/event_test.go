package nostr

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	btcec "github.com/btcsuite/btcd/btcec/v2"
	schnorr "github.com/btcsuite/btcd/btcec/v2/schnorr"
)

// escNostr is the NIP-01 minimal string escaping, built by hand.
func escNostr(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString("\\\"")
		case '\\':
			b.WriteString("\\\\")
		case '\n':
			b.WriteString("\\n")
		case '\r':
			b.WriteString("\\r")
		case '\t':
			b.WriteString("\\t")
		case '\b':
			b.WriteString("\\b")
		case '\f':
			b.WriteString("\\f")
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, "\\u%04x", r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

func canonicalID(t *testing.T, pub string, created int64, kind int, tags [][]string, content string) string {
	tagsJSON := "[]"
	if len(tags) > 0 {
		parts := make([]string, len(tags))
		for i, tg := range tags {
			inner := make([]string, len(tg))
			for j, v := range tg {
				inner[j] = "\"" + escNostr(v) + "\""
			}
			parts[i] = "[" + strings.Join(inner, ",") + "]"
		}
		tagsJSON = "[" + strings.Join(parts, ",") + "]"
	}
	ser := fmt.Sprintf("[0,\"%s\",%d,%d,%s,\"%s\"]", pub, created, kind, tagsJSON, escNostr(content))
	sum := sha256.Sum256([]byte(ser))
	return hex.EncodeToString(sum[:])
}

func TestSignVerifyClaimEventBIP340(t *testing.T) {
	sk := make([]byte, 32)
	for i := range sk {
		sk[i] = byte(i + 1)
	}
	pub, err := PublicKeyHex(sk)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"v": 1, "name": "fisaw14", "npub": "npub1test", "at": int64(1797049375621)})
	ev := &Event{
		Kind:      30078,
		PubKey:    pub,
		CreatedAt: 1797049400,
		Tags:      [][]string{{"d", "h:fisaw14"}},
		Content:   string(body),
	}
	if err := Sign(ev, sk); err != nil {
		t.Fatal(err)
	}
	want := canonicalID(t, pub, ev.CreatedAt, ev.Kind, ev.Tags, ev.Content)
	t.Logf("our ID:      %s\ncanonical ID: %s", ev.ID, want)
	if ev.ID != want {
		t.Fatalf("ID MISMATCH: sign=%s canonical=%s", ev.ID, want)
	}
	// Primitive-level check: sign a raw hash, verify it back.
	priv2, _ := btcec.PrivKeyFromBytes(sk)
	xonly := priv2.PubKey().SerializeCompressed()[1:]
	if hex.EncodeToString(xonly) != ev.PubKey {
		t.Fatalf("pubkey derivation mismatch: %s != %s", hex.EncodeToString(xonly), ev.PubKey)
	}
	msg := sha256.Sum256([]byte("probe"))
	s2, err := schnorr.Sign(priv2, msg[:])
	if err != nil {
		t.Fatal(err)
	}
	pk2, err := schnorr.ParsePubKey(xonly)
	if err != nil {
		t.Fatal(err)
	}
	if !s2.Verify(msg[:], pk2) {
		t.Fatal("primitive BIP-340 sign/verify failed")
	}
	if !Verify(ev) {
		t.Fatal("our own Verify rejects our own signature")
	}
	// Relay-side check: unmarshal the wire form, recompute, schnorr-verify.
	wire, _ := json.Marshal([]any{"EVENT", ev})
	var decoded []json.RawMessage
	if err := json.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	var relay Event
	if err := json.Unmarshal(decoded[1], &relay); err != nil {
		t.Fatal(err)
	}
	rid := canonicalID(t, relay.PubKey, relay.CreatedAt, relay.Kind, relay.Tags, relay.Content)
	if rid != relay.ID {
		t.Fatalf("relay-side ID mismatch: recomputed %s != event id %s", rid, relay.ID)
	}
	pubBytes, _ := hex.DecodeString(relay.PubKey)
	pk, err := schnorr.ParsePubKey(pubBytes)
	if err != nil {
		t.Fatal(err)
	}
	sigBytes, _ := hex.DecodeString(relay.Sig)
	sig, err := schnorr.ParseSignature(sigBytes)
	if err != nil {
		t.Fatal(err)
	}
	idBytes, _ := hex.DecodeString(rid)
	if !sig.Verify(idBytes, pk) {
		t.Fatal("relay-side schnorr verify FAILED")
	}
	t.Log("relay-side verify passes")
}
