// Package util holds the small primitives every other package in Tree Client
// leans on: JSON that tolerates a missing file, an atomic write so a crash
// never leaves a half-written instance.json, and the numeric version compare
// the loader/version pickers use.
package util

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ReadJSON decodes path into dst. A missing or malformed file is not an error:
// it reports false so callers keep their zero value (instances.js behaves the
// same way — a corrupt instance.json hides the card instead of crashing boot).
func ReadJSON(path string, dst any) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	if err := json.Unmarshal(b, dst); err != nil {
		return false
	}
	return true
}

// WriteJSON serialises v with two-space indentation, matching the Node writer
// byte-for-byte so files stay diff-stable across the migration.
func WriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, b)
}

// WriteFileAtomic writes to a sibling temp file then renames. Rename over an
// existing file is atomic on NTFS; a killed process leaves either the old file
// or the new one, never a truncated mix.
func WriteFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tc-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// FileExists reports whether path resolves to an existing file or directory.
func FileExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

// CompareDotted compares two dotted numeric versions: -1, 0 or 1. Non-numeric
// segments count as 0, same as the JS parseInt fallback.
func CompareDotted(a, b string) int {
	pa := strings.Split(a, ".")
	pb := strings.Split(b, ".")
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		x := seg(pa, i)
		y := seg(pb, i)
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	return 0
}

func seg(parts []string, i int) int {
	if i >= len(parts) {
		return 0
	}
	digits := ""
	for _, r := range parts[i] {
		if r >= '0' && r <= '9' {
			digits += string(r)
		} else {
			break
		}
	}
	if digits == "" {
		return 0
	}
	v, err := strconv.Atoi(digits)
	if err != nil {
		return 0
	}
	return v
}

// ErrCancelled is returned by anything that honours a user cancel, so callers
// can distinguish "the operator stopped it" from "it broke".
var ErrCancelled = errors.New("cancelled")

// AsMap re-decodes a decoded JSON value as a string-keyed map. Used by the
// dispatcher, which receives args as generic JSON.
func AsMap(v any) map[string]any {
	if v == nil {
		return nil
	}
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}
