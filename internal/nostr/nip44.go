package nostr

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"golang.org/x/crypto/chacha20"
	"golang.org/x/crypto/hkdf"
)

// nowUnix is the one place a wall-clock second comes from, so every signed
// event in this package agrees on the unit.
func nowUnix() int64 { return time.Now().Unix() }

// convKey is NIP-44's conversation key: HKDF-Extract of the ECDH x-coordinate
// under the fixed salt "nip44-v2". Two parties derive the same value because
// secp256k1 ECDH is symmetric in x.
func convKey(secret []byte, peerHex string) ([]byte, error) {
	if len(secret) != 32 {
		return nil, errors.New("secret key must be 32 bytes")
	}
	pub, err := parseXOnly(peerHex)
	if err != nil {
		return nil, err
	}
	priv := secp256k1.PrivKeyFromBytes(secret)
	shared := secp256k1.GenerateSharedSecret(priv, pub)
	if len(shared) != 32 {
		return nil, errors.New("ecdh produced a short secret")
	}
	return hkdf.Extract(sha256.New, shared, []byte("nip44-v2")), nil
}

func parseXOnly(hexKey string) (*secp256k1.PublicKey, error) {
	raw := strings32(hexKey)
	if len(raw) != 32 {
		return nil, errors.New("invalid public key")
	}
	// Lift x-only to the even-Y compressed point. The ECDH shared secret is
	// the x-coordinate, which is parity-independent, so the even lift gives
	// the same secret NIP-44/04 peers derive from the x-only key.
	buf := make([]byte, 0, 33)
	buf = append(buf, 0x02)
	buf = append(buf, raw...)
	return secp256k1.ParsePubKey(buf)
}

/* ------------------------------- padding --------------------------------- */

// paddedLen reproduces NIP-44's calc_padded_len: 32 bytes minimum, then the
// next chunk boundary where the chunk is 32 B below 256 and nextPow/8 above.
func paddedLen(n int) int {
	if n <= 32 {
		return 32
	}
	nextPow := 1 << bits.Len(uint(n-1))
	chunk := 32
	if nextPow > 256 {
		chunk = nextPow / 8
	}
	return chunk * ((n-1)/chunk + 1)
}

// padPrefixes a plaintext with its 2-byte big-endian length and zero padding.
func padPlain(text []byte) ([]byte, error) {
	if len(text) < 1 || len(text) > 65535 {
		return nil, errors.New("nip44: plaintext must be 1..65535 bytes")
	}
	target := paddedLen(len(text))
	out := make([]byte, 2+target)
	binary.BigEndian.PutUint16(out[:2], uint16(len(text)))
	copy(out[2:], text)
	return out, nil
}

// unpadPlain strips the prefix and validates the length claim and the zeros.
func unpadPlain(buf []byte) ([]byte, error) {
	if len(buf) < 34 {
		return nil, errors.New("nip44: payload too short")
	}
	n := int(binary.BigEndian.Uint16(buf[:2]))
	if n < 1 || n > len(buf)-2 || n > 65535 {
		return nil, errors.New("nip44: bad plaintext length")
	}
	// Padding is zero-filled; a non-zero tail means the payload was altered or
	// was produced by a different scheme.
	for _, b := range buf[2+n:] {
		if b != 0 {
			return nil, errors.New("nip44: bad padding")
		}
	}
	return buf[2 : 2+n], nil
}

/* ------------------------------- nip44 v2 -------------------------------- */

// NIP44Encrypt produces the base64 payload NIP-44 v2 defines:
// version || nonce || ciphertext || mac.
func NIP44Encrypt(plaintext string, secret []byte, peerHex string) (string, error) {
	key, err := convKey(secret, peerHex)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	body, err := padPlain([]byte(plaintext))
	if err != nil {
		return "", err
	}
	// 76 bytes: chacha key (32) | chacha nonce (12) | hmac key (32)
	keys := make([]byte, 76)
	exp := hkdf.Expand(sha256.New, key, nonce)
	if _, err := io.ReadFull(exp, keys); err != nil {
		return "", err
	}
	stream, err := chacha20.NewUnauthenticatedCipher(keys[:32], keys[32:44])
	if err != nil {
		return "", err
	}
	ct := make([]byte, len(body))
	stream.XORKeyStream(ct, body)

	mac := hmac.New(sha256.New, keys[44:76])
	mac.Write(nonce)
	mac.Write(ct)
	sum := mac.Sum(nil)

	out := make([]byte, 0, 1+32+len(ct)+32)
	out = append(out, 2)
	out = append(out, nonce...)
	out = append(out, ct...)
	out = append(out, sum...)
	return base64.StdEncoding.EncodeToString(out), nil
}

// NIP44Decrypt reverses NIP44Encrypt and rejects anything that does not
// authenticate — a wrong key, a truncated payload or a flipped bit.
func NIP44Decrypt(payload string, secret []byte, peerHex string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return "", errors.New("nip44: payload is not base64")
	}
	if len(raw) < 1+32+32+34 {
		return "", errors.New("nip44: payload too short")
	}
	if raw[0] != 2 {
		return "", fmt.Errorf("nip44: unsupported version %d", raw[0])
	}
	nonce := raw[1:33]
	ct := raw[33 : len(raw)-32]
	macWant := raw[len(raw)-32:]

	key, err := convKey(secret, peerHex)
	if err != nil {
		return "", err
	}
	keys := make([]byte, 76)
	exp := hkdf.Expand(sha256.New, key, nonce)
	if _, err := io.ReadFull(exp, keys); err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, keys[44:76])
	mac.Write(nonce)
	mac.Write(ct)
	if !hmac.Equal(mac.Sum(nil), macWant) {
		return "", errors.New("nip44: invalid mac")
	}
	stream, err := chacha20.NewUnauthenticatedCipher(keys[:32], keys[32:44])
	if err != nil {
		return "", err
	}
	body := make([]byte, len(ct))
	stream.XORKeyStream(body, ct)
	plain, err := unpadPlain(body)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func strings32(hexKey string) []byte {
	if len(hexKey) != 64 {
		return nil
	}
	out := make([]byte, 32)
	for i := 0; i < 32; i++ {
		hi := hexNib(hexKey[2*i])
		lo := hexNib(hexKey[2*i+1])
		if hi < 0 || lo < 0 {
			return nil
		}
		out[i] = byte(hi<<4 | lo)
	}
	return out
}

func hexNib(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}
