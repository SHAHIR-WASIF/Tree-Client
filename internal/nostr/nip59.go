package nostr

import (
	"encoding/json"
	"errors"
	"fmt"
)

// SealKind and WrapKind are the two NIP-59 envelope kinds.
const (
	SealKind = 13
	WrapKind = 1059
)

// maxRandomOffset is the two-day window NIP-59 asks for: every envelope gets a
// created_at somewhere in the recent past so relays cannot correlate traffic by
// timestamp.
const maxRandomOffset = 2 * 24 * 3600

func randomNow() int64 {
	return Now() - RandInt(maxRandomOffset)
}

// WrapEvent hides a rumor inside a seal inside a gift wrap addressed to one
// peer. The rumor itself is never signed and never leaves this process.
func WrapEvent(rumor *Event, secret []byte, recipientHex string) (*Event, error) {
	if rumor == nil {
		return nil, errors.New("nip59: nil rumor")
	}
	if !ValidHex(recipientHex) {
		return nil, errors.New("nip59: invalid recipient")
	}
	senderHex, err := PublicKeyHex(secret)
	if err != nil {
		return nil, err
	}
	rumor.PubKey = senderHex
	if rumor.Tags == nil {
		rumor.Tags = [][]string{}
	}
	if rumor.ID == "" {
		id, err := EventID(rumor.PubKey, rumor.CreatedAt, rumor.Kind, rumor.Tags, rumor.Content)
		if err != nil {
			return nil, err
		}
		rumor.ID = id
	}

	// Seal: the sender's own signature proves who the message came from even
	// though the wrap hides it from the relay.
	rumorJSON, err := json.Marshal(rumor)
	if err != nil {
		return nil, err
	}
	sealBody, err := NIP44Encrypt(string(rumorJSON), secret, recipientHex)
	if err != nil {
		return nil, err
	}
	seal := &Event{
		Kind:      SealKind,
		PubKey:    senderHex,
		CreatedAt: randomNow(),
		Tags:      [][]string{},
		Content:   sealBody,
	}
	if err := Sign(seal, secret); err != nil {
		return nil, err
	}
	sealJSON, err := json.Marshal(seal)
	if err != nil {
		return nil, err
	}

	// Wrap: a throwaway key so the relay sees neither party.
	ephSecret, err := GenerateSecretKey()
	if err != nil {
		return nil, err
	}
	ephHex, err := PublicKeyHex(ephSecret)
	if err != nil {
		return nil, err
	}
	wrapBody, err := NIP44Encrypt(string(sealJSON), ephSecret, recipientHex)
	if err != nil {
		return nil, err
	}
	wrap := &Event{
		Kind:      WrapKind,
		PubKey:    ephHex,
		CreatedAt: randomNow(),
		Tags:      [][]string{{"p", recipientHex}},
		Content:   wrapBody,
	}
	if err := Sign(wrap, ephSecret); err != nil {
		return nil, err
	}
	return wrap, nil
}

// UnwrapEvent peels a gift wrap with our secret and returns the inner rumor.
// Every layer is authenticated: the seal's signature is checked, and the rumor
// author must match the seal author, so a sender cannot be impersonated.
func UnwrapEvent(ev *Event, secret []byte) (*Event, error) {
	if ev == nil || ev.Kind != WrapKind {
		return nil, errors.New("nip59: not a gift wrap")
	}
	sealJSON, err := NIP44Decrypt(ev.Content, secret, ev.PubKey)
	if err != nil {
		return nil, err
	}
	var seal Event
	if err := json.Unmarshal([]byte(sealJSON), &seal); err != nil {
		return nil, errors.New("nip59: seal is not json")
	}
	if seal.Kind != SealKind {
		return nil, errors.New("nip59: inner event is not a seal")
	}
	if !ValidHex(seal.PubKey) {
		return nil, errors.New("nip59: seal has an invalid author")
	}
	if !Verify(&seal) {
		return nil, errors.New("nip59: seal signature is invalid")
	}
	rumorJSON, err := NIP44Decrypt(seal.Content, secret, seal.PubKey)
	if err != nil {
		return nil, err
	}
	var rumor Event
	if err := json.Unmarshal([]byte(rumorJSON), &rumor); err != nil {
		return nil, errors.New("nip59: rumor is not json")
	}
	if rumor.PubKey != seal.PubKey {
		return nil, errors.New("nip59: rumor author does not match seal")
	}
	if rumor.Tags == nil {
		rumor.Tags = [][]string{}
	}
	if rumor.ID == "" {
		id, idErr := EventID(rumor.PubKey, rumor.CreatedAt, rumor.Kind, rumor.Tags, rumor.Content)
		if idErr == nil {
			rumor.ID = id
		}
	}
	return &rumor, nil
}

var _ = fmt.Sprint
