package nostr

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
)

// NIP-04 is the legacy DM format: AES-256-CBC under the raw ECDH x-coordinate
// with a random 16-byte IV appended as "?iv=". It is only kept because the
// older clients still send kind-4 events; everything new goes out gift-wrapped.
func NIP04Encrypt(plaintext string, secret []byte, peerHex string) (string, error) {
	if len(secret) != 32 {
		return "", errors.New("secret key must be 32 bytes")
	}
	pub, err := parseXOnly(peerHex)
	if err != nil {
		return "", err
	}
	key := secp256k1.GenerateSharedSecret(secp256k1.PrivKeyFromBytes(secret), pub)
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	body := pkcs7Pad([]byte(plaintext), aes.BlockSize)
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		return "", err
	}
	ct := make([]byte, len(body))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, body)
	return base64.StdEncoding.EncodeToString(ct) + "?iv=" + base64.StdEncoding.EncodeToString(iv), nil
}

// NIP04Decrypt parses "<b64 ct>?iv=<b64 iv>" and returns the plaintext.
func NIP04Decrypt(payload string, secret []byte, peerHex string) (string, error) {
	parts := strings.SplitN(strings.TrimSpace(payload), "?iv=", 2)
	if len(parts) != 2 {
		return "", errors.New("nip04: payload has no iv")
	}
	ct, err := base64.StdEncoding.DecodeString(parts[0])
	if err != nil {
		return "", errors.New("nip04: ciphertext is not base64")
	}
	iv, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil || len(iv) != aes.BlockSize {
		return "", errors.New("nip04: invalid iv")
	}
	if len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return "", errors.New("nip04: ciphertext has a bad length")
	}
	if len(secret) != 32 {
		return "", errors.New("secret key must be 32 bytes")
	}
	pub, err := parseXOnly(peerHex)
	if err != nil {
		return "", err
	}
	key := secp256k1.GenerateSharedSecret(secp256k1.PrivKeyFromBytes(secret), pub)
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	body := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(body, ct)
	out, err := pkcs7Unpad(body, aes.BlockSize)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func pkcs7Pad(in []byte, size int) []byte {
	n := size - len(in)%size
	out := make([]byte, len(in)+n)
	copy(out, in)
	for i := len(in); i < len(out); i++ {
		out[i] = byte(n)
	}
	return out
}

func pkcs7Unpad(in []byte, size int) ([]byte, error) {
	if len(in) == 0 || len(in)%size != 0 {
		return nil, errors.New("nip04: bad block length")
	}
	n := int(in[len(in)-1])
	if n == 0 || n > size || n > len(in) {
		return nil, errors.New("nip04: bad padding")
	}
	for _, b := range in[len(in)-n:] {
		if int(b) != n {
			return nil, errors.New("nip04: bad padding")
		}
	}
	return in[:len(in)-n], nil
}

var _ = fmt.Sprint
