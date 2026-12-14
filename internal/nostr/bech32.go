// Package nostr is the minimum Nostr the Tree House needs: bech32 keys,
// signing, NIP-04 legacy decrypt, NIP-44 v2 encryption, NIP-59 gift wrapping,
// and a small relay pool.
//
// It is deliberately narrow. Everything here is what social.js used through the
// vendored nostr-tools bundle — nothing more, so the wire format is the only
// thing that has to be right.
package nostr

import (
	"errors"
	"strings"
)

// Bech32 (BIP-173) with the original constant. npub/nsec use this, not bech32m.
const charset = "qpzry9x8gf2tvdw0s3jn54khce6mua7l"

var charsetRev [128]int8

func init() {
	for i := range charsetRev {
		charsetRev[i] = -1
	}
	for i, c := range charset {
		charsetRev[c] = int8(i)
	}
}

func polymod(values []byte) uint32 {
	gen := []uint32{0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3}
	chk := uint32(1)
	for _, v := range values {
		top := chk >> 25
		chk = (chk&0x1ffffff)<<5 ^ uint32(v)
		for i := 0; i < 5; i++ {
			if (top>>uint(i))&1 == 1 {
				chk ^= gen[i]
			}
		}
	}
	return chk
}

func hrpExpand(hrp string) []byte {
	out := make([]byte, 0, len(hrp)*2+1)
	for _, c := range hrp {
		out = append(out, byte(c)>>5)
	}
	out = append(out, 0)
	for _, c := range hrp {
		out = append(out, byte(c)&31)
	}
	return out
}

// convertBits regroups 8-bit bytes into 5-bit groups (pad=true) or back.
func convertBits(data []byte, from, to uint, pad bool) ([]byte, error) {
	var acc uint32
	var bits uint
	maxv := uint32(1)<<to - 1
	out := make([]byte, 0, len(data)*8/int(to)+1)
	for _, v := range data {
		if v>>from != 0 {
			return nil, errors.New("bech32: invalid data range")
		}
		acc = acc<<from | uint32(v)
		bits += from
		for bits >= to {
			bits -= to
			out = append(out, byte(acc>>bits&maxv))
		}
	}
	if pad {
		if bits > 0 {
			out = append(out, byte(acc<<(to-bits)&maxv))
		}
	} else if bits >= from || acc<<(to-bits)&maxv != 0 {
		return nil, errors.New("bech32: invalid padding")
	}
	return out, nil
}

// Bech32Encode encodes 8-bit data under an hrp.
func Bech32Encode(hrp string, data []byte) (string, error) {
	five, err := convertBits(data, 8, 5, true)
	if err != nil {
		return "", err
	}
	values := append(hrpExpand(hrp), five...)
	values = append(values, 0, 0, 0, 0, 0, 0)
	mod := polymod(values) ^ 1
	var b strings.Builder
	b.WriteString(hrp)
	b.WriteByte('1')
	for _, v := range five {
		b.WriteByte(charset[v])
	}
	for i := 0; i < 6; i++ {
		b.WriteByte(charset[(mod>>uint(5*(5-i)))&31])
	}
	return b.String(), nil
}

// Bech32Decode returns the hrp and the 8-bit payload.
func Bech32Decode(s string) (string, []byte, error) {
	if len(s) < 8 || len(s) > 90*4 {
		return "", nil, errors.New("bech32: bad length")
	}
	lower := strings.ToLower(s)
	upper := strings.ToUpper(s)
	if s != lower && s != upper {
		return "", nil, errors.New("bech32: mixed case")
	}
	s = lower
	pos := strings.LastIndexByte(s, '1')
	if pos < 1 || pos+7 > len(s) {
		return "", nil, errors.New("bech32: no separator")
	}
	hrp := s[:pos]
	body := s[pos+1:]
	data := make([]byte, 0, len(body))
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c >= 128 || charsetRev[c] < 0 {
			return "", nil, errors.New("bech32: bad character")
		}
		data = append(data, byte(charsetRev[c]))
	}
	if polymod(append(hrpExpand(hrp), data...)) != 1 {
		return "", nil, errors.New("bech32: bad checksum")
	}
	payload, err := convertBits(data[:len(data)-6], 5, 8, false)
	if err != nil {
		return "", nil, err
	}
	return hrp, payload, nil
}

var (
	// ErrNotNpub is a bech32 string that is not an npub.
	ErrNotNpub = errors.New("not an npub")
	// ErrNotNsec is a bech32 string that is not an nsec.
	ErrNotNsec = errors.New("not an nsec")
)

// NpubEncode turns a 32-byte x-only public key into npub1…
func NpubEncode(pubHexOrBytes any) string {
	raw := toBytes(pubHexOrBytes)
	if len(raw) != 32 {
		return ""
	}
	out, err := Bech32Encode("npub", raw)
	if err != nil {
		return ""
	}
	return out
}

// NsecEncode turns a 32-byte secret key into nsec1…
func NsecEncode(secret []byte) string {
	if len(secret) != 32 {
		return ""
	}
	out, err := Bech32Encode("nsec", secret)
	if err != nil {
		return ""
	}
	return out
}

// HexOfNpub decodes an npub to its 64-char hex form, or "" when unusable.
func HexOfNpub(npub string) string {
	s := strings.TrimSpace(npub)
	if s == "" {
		return ""
	}
	hrp, payload, err := Bech32Decode(s)
	if err != nil || hrp != "npub" || len(payload) != 32 {
		return ""
	}
	return hexEncode(payload)
}

// SecretOfNsec decodes an nsec to its 32-byte secret, or nil.
func SecretOfNsec(nsec string) []byte {
	s := strings.TrimSpace(nsec)
	if s == "" {
		return nil
	}
	hrp, payload, err := Bech32Decode(s)
	if err != nil || hrp != "nsec" || len(payload) != 32 {
		return nil
	}
	return payload
}
