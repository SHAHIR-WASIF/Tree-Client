package nostr

import "testing"

// NIP-44/NIP-04 round trips between two identities. parseXOnly used to feed
// a 32-byte x-only key to a parser expecting 33-byte compressed keys, so
// every conversation-key derivation failed and no DM could encrypt.
func TestNIP44RoundTrip(t *testing.T) {
	skA := make([]byte, 32)
	skB := make([]byte, 32)
	for i := range skA {
		skA[i] = byte(i + 3)
		skB[i] = byte(200 - i)
	}
	pubA, err := PublicKeyHex(skA)
	if err != nil {
		t.Fatal(err)
	}
	pubB, err := PublicKeyHex(skB)
	if err != nil {
		t.Fatal(err)
	}
	msg := "hello tree house — symmetric check 123"
	payload, err := NIP44Encrypt(msg, skA, pubB)
	if err != nil {
		t.Fatal(err)
	}
	back, err := NIP44Decrypt(payload, skB, pubA)
	if err != nil {
		t.Fatal(err)
	}
	if back != msg {
		t.Fatalf("round trip = %q, want %q", back, msg)
	}
	// A third party must not decrypt.
	skC := make([]byte, 32)
	for i := range skC {
		skC[i] = byte(55 + i)
	}
	if _, err := NIP44Decrypt(payload, skC, pubA); err == nil {
		t.Fatal("third-party decrypt unexpectedly succeeded")
	}
}

func TestNIP04RoundTrip(t *testing.T) {
	skA := make([]byte, 32)
	skB := make([]byte, 32)
	for i := range skA {
		skA[i] = byte(i + 7)
		skB[i] = byte(90 + i)
	}
	pubA, err := PublicKeyHex(skA)
	if err != nil {
		t.Fatal(err)
	}
	pubB, err := PublicKeyHex(skB)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := NIP04Encrypt("legacy hello", skA, pubB)
	if err != nil {
		t.Fatal(err)
	}
	back, err := NIP04Decrypt(payload, skB, pubA)
	if err != nil {
		t.Fatal(err)
	}
	if back != "legacy hello" {
		t.Fatalf("round trip = %q", back)
	}
}
