package updater

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
)

// PublicKeyHex is the Ed25519 public key every Tree Client build trusts.
//
// It is a public value by design: it can only verify, never sign. The matching
// private key lives in the GitHub Actions secret UPDATE_SIGNING_KEY and never
// enters this repository, the binary, or the launcher's config.
//
// Generated with:
//
//	go run ./cmd/sign keygen -out .keys
//
// Replace the string below with the printed public key, or override it at build
// time (the release workflow does this):
//
//	-ldflags "-X treeclient/internal/updater.PublicKeyHex=<hex>"
var PublicKeyHex = "65669e4dbe0ee5f84fba436d2eb6935a26b1f0346057292f544749117982d948"

// errNoKey is what an unsigned dev build answers with, so `go run .` still
// works but never accepts an update.
var errNoKey = errors.New("this build has no update signing key — updates are disabled")

// PublicKey decodes PublicKeyHex into a usable verifier.
func PublicKey() (ed25519.PublicKey, error) {
	raw := strings.TrimSpace(PublicKeyHex)
	if raw == "" || strings.Trim(raw, "0") == "" {
		return nil, errNoKey
	}
	b, err := hex.DecodeString(raw)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("the update public key in this build is malformed")
	}
	return ed25519.PublicKey(b), nil
}

// VerifySignature checks the detached signature against the manifest bytes.
// The signature file may be hex or base64 — both are accepted so the release
// workflow can write whichever is convenient, but a wrong length is a hard
// failure rather than something to guess at.
func VerifySignature(manifest, sig []byte) error {
	pub, err := PublicKey()
	if err != nil {
		return err
	}
	raw := decodeSig(sig)
	if len(raw) != ed25519.SignatureSize {
		return errors.New("update signature is malformed")
	}
	if !ed25519.Verify(pub, manifest, raw) {
		return errors.New("update signature does not match this launcher")
	}
	return nil
}

func decodeSig(sig []byte) []byte {
	s := strings.TrimSpace(string(sig))
	if b, err := hex.DecodeString(s); err == nil {
		return b
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return b
	}
	return nil
}

// Sign exists so tests and the signing tool share one implementation.
func Sign(priv ed25519.PrivateKey, manifest []byte) []byte {
	return ed25519.Sign(priv, manifest)
}
