package nostr

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/btcsuite/btcd/btcec/v2"
	schnorr "github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/decred/dcrd/dcrec/secp256k1/v4"
)

// Event is one Nostr event on the wire. Field order and JSON tags match the
// relay protocol, so marshalling this struct is already the wire shape.
type Event struct {
	ID        string     `json:"id"`
	PubKey    string     `json:"pubkey"`
	CreatedAt int64      `json:"created_at"`
	Kind      int        `json:"kind"`
	Tags      [][]string `json:"tags"`
	Content   string     `json:"content"`
	Sig       string     `json:"sig"`
}

// ValidHex reports whether s is a 64-char lowercase-or-upper hex key.
func ValidHex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			continue
		}
		return false
	}
	return true
}

// GenerateSecretKey is a fresh random 32-byte secret.
func GenerateSecretKey() ([]byte, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	// Reject the negligible out-of-range case rather than normalising silently.
	if _, err := secp256k1.PrivKeyFromBytes(buf), error(nil); err != nil {
		return nil, err
	}
	return buf, nil
}

// PublicKeyHex is the x-only public key for a secret, as 64-char hex.
func PublicKeyHex(secret []byte) (string, error) {
	if len(secret) != 32 {
		return "", errors.New("secret key must be 32 bytes")
	}
	priv := secp256k1.PrivKeyFromBytes(secret)
	return hexEncode(priv.PubKey().SerializeCompressed()[1:]), nil
}

// EventID is sha256 of the canonical serialization
// [0, pubkey, created_at, kind, tags, content].
func EventID(pubHex string, createdAt int64, kind int, tags [][]string, content string) (string, error) {
	if tags == nil {
		tags = [][]string{}
	}
	// encoding/json escapes <, > and & by default; the wire hash must not.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	arr := []any{0, pubHex, createdAt, kind, tags, content}
	if err := enc.Encode(arr); err != nil {
		return "", err
	}
	raw := bytes.TrimRight(buf.Bytes(), "\n")
	sum := sha256.Sum256(raw)
	return hexEncode(sum[:]), nil
}

// Sign fills PubKey, ID and Sig on an event using the given secret.
func Sign(ev *Event, secret []byte) error {
	if len(secret) != 32 {
		return errors.New("secret key must be 32 bytes")
	}
	priv := secp256k1.PrivKeyFromBytes(secret)
	if ev.PubKey == "" {
		ev.PubKey = hexEncode(priv.PubKey().SerializeCompressed()[1:])
	}
	if ev.Tags == nil {
		ev.Tags = [][]string{}
	}
	idHex, err := EventID(ev.PubKey, ev.CreatedAt, ev.Kind, ev.Tags, ev.Content)
	if err != nil {
		return err
	}
	ev.ID = idHex
	idBytes, err := hex.DecodeString(idHex)
	if err != nil {
		return err
	}
	// BIP-340 via btcd's schnorr. (Decred's schnorr package is the legacy
	// DCRv0 scheme — different challenge hash, invalid to every Nostr relay.)
	bpriv, _ := btcec.PrivKeyFromBytes(secret)
	sig, err := schnorr.Sign(bpriv, idBytes)
	if err != nil {
		return err
	}
	ev.Sig = hexEncode(sig.Serialize())
	return nil
}

// Verify checks the id and the schnorr signature.
func Verify(ev *Event) bool {
	idHex, err := EventID(ev.PubKey, ev.CreatedAt, ev.Kind, ev.Tags, ev.Content)
	if err != nil || idHex != ev.ID {
		return false
	}
	if !ValidHex(ev.PubKey) || len(ev.Sig) != 128 {
		return false
	}
	pubBytes, err := hex.DecodeString(ev.PubKey)
	if err != nil || len(pubBytes) != 32 {
		return false
	}
	pub, err := schnorr.ParsePubKey(pubBytes)
	if err != nil {
		return false
	}
	sigBytes, err := hex.DecodeString(ev.Sig)
	if err != nil {
		return false
	}
	sig, err := schnorr.ParseSignature(sigBytes)
	if err != nil {
		return false
	}
	idBytes, err := hex.DecodeString(ev.ID)
	if err != nil {
		return false
	}
	return sig.Verify(idBytes, pub)
}

// Now is the current unix second, the unit every event timestamp uses.
func Now() int64 { return nowUnix() }

// RandInt returns a uniform int in [0, n).
func RandInt(n int64) int64 {
	if n <= 0 {
		return 0
	}
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return 0
	}
	v := int64(0)
	for _, b := range buf {
		v = v<<8 | int64(b)
	}
	if v < 0 {
		v = -v
	}
	return v % n
}

// RandHex returns n random bytes as hex.
func RandHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return ""
	}
	return hexEncode(buf)
}

/* --------------------------------- helpers --------------------------------- */

func hexEncode(b []byte) string { return hex.EncodeToString(b) }

func toBytes(v any) []byte {
	switch t := v.(type) {
	case []byte:
		return t
	case string:
		out, err := hex.DecodeString(t)
		if err != nil {
			return nil
		}
		return out
	}
	return nil
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

var _ = fmt.Sprint
var _ = itoa
