// Package fsx is the pure-Go replacement for the TreeClient.Backend sidecar.
// Every call the launcher used to make over stdio JSON lines now lands here
// directly: no child process, no handshake, no 17 MB .NET runtime on disk.
//
// The output shapes are field-for-field identical to the C# engine because the
// renderer and the install pipeline were written against them.
package fsx

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"hash"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"
)

// DirEntry mirrors FileOps.DirEntry.
type DirEntry struct {
	Name    string  `json:"name"`
	IsFile  bool    `json:"isFile"`
	Size    int64   `json:"size"`
	MtimeMs float64 `json:"mtimeMs"`
}

// StatResult mirrors FileOps.StatResult.
type StatResult struct {
	Path        string  `json:"path"`
	Exists      bool    `json:"exists"`
	IsDirectory bool    `json:"isDirectory"`
	Size        int64   `json:"size"`
	MtimeMs     float64 `json:"mtimeMs"`
}

// ReplaceResult mirrors FileOps.ReplaceResult.
type ReplaceResult struct {
	OK       bool   `json:"ok"`
	Backup   string `json:"backup,omitempty"`
	Attempts int    `json:"attempts"`
	Message  string `json:"message,omitempty"`
}

// HashItem mirrors FileOps.HashItem.
type HashItem struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Hash string `json:"hash"`
}

// HashFailure mirrors FileOps.HashFailure.
type HashFailure struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// MeasureResult mirrors the {files, bytes} pair the UI shows on instance cards.
type MeasureResult struct {
	Files int64 `json:"files"`
	Bytes int64 `json:"bytes"`
}

func mtimeMs(t time.Time) float64 {
	return float64(t.UnixNano()) / 1e6
}

func dop(limit int) int {
	n := runtime.NumCPU()
	if n < 2 {
		n = 2
	}
	if n > limit {
		n = limit
	}
	return n
}

// ListDir returns the folder contents or nil when the folder is missing — the
// caller treats nil as "empty", exactly like the old `if (!res.exists) return null`.
func ListDir(dir string) []DirEntry {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := make([]DirEntry, 0, len(entries))
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		d := DirEntry{Name: e.Name(), IsFile: !e.IsDir(), MtimeMs: mtimeMs(info.ModTime())}
		if d.IsFile {
			d.Size = info.Size()
		}
		out = append(out, d)
	}
	return out
}

// StatMany stats every path in parallel. Unreadable paths report exists=false,
// never an error: a big mod list must not fail because one file is locked.
func StatMany(paths []string) []StatResult {
	results := make([]StatResult, len(paths))
	workers := dop(16)
	var wg sync.WaitGroup
	var next int64
	var mu sync.Mutex
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				i := int(next)
				next++
				mu.Unlock()
				if i >= len(paths) {
					return
				}
				results[i] = statOne(paths[i])
			}
		}()
	}
	wg.Wait()
	return results
}

func statOne(path string) StatResult {
	r := StatResult{Path: path}
	info, err := os.Stat(path)
	if err != nil {
		return r
	}
	r.Exists = true
	r.IsDirectory = info.IsDir()
	r.MtimeMs = mtimeMs(info.ModTime())
	if !info.IsDir() {
		r.Size = info.Size()
	}
	return r
}

func hasherFor(algo string) func() hash.Hash {
	switch algo {
	case "sha1":
		return sha1.New
	case "sha512":
		return sha512.New
	case "md5":
		return md5.New
	default:
		return sha256.New
	}
}

// HashKnown reports whether algo is one of the four the launcher asks for.
func HashKnown(algo string) bool {
	switch algo {
	case "sha1", "sha256", "sha512", "md5":
		return true
	}
	return false
}

// HashMany hashes every path in parallel and returns per-path failures instead
// of aborting the batch.
func HashMany(paths []string, algo string) ([]HashItem, []HashFailure) {
	results := make([]HashItem, 0, len(paths))
	failures := make([]HashFailure, 0)
	var mu sync.Mutex
	workers := dop(8)
	var wg sync.WaitGroup
	var next int64

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				i := int(next)
				next++
				mu.Unlock()
				if i >= len(paths) {
					return
				}
				path := paths[i]
				// FileShare.ReadWrite|Delete: a jar the game still holds open
				// must still hash, or verify reports a phantom mismatch.
				f, err := os.Open(path)
				if err != nil {
					mu.Lock()
					failures = append(failures, HashFailure{Path: path, Message: err.Error()})
					mu.Unlock()
					continue
				}
				h := hasherFor(algo)()
				buf := make([]byte, 1<<20)
				var total int64
				var readErr error
				for {
					n, err := f.Read(buf)
					if n > 0 {
						h.Write(buf[:n])
						total += int64(n)
					}
					if err == io.EOF {
						break
					}
					if err != nil {
						readErr = err
						break
					}
				}
				f.Close()
				if readErr != nil {
					mu.Lock()
					failures = append(failures, HashFailure{Path: path, Message: readErr.Error()})
					mu.Unlock()
					continue
				}
				mu.Lock()
				results = append(results, HashItem{Path: path, Size: total, Hash: hex.EncodeToString(h.Sum(nil))})
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return results, failures
}

// Replace swaps source into dest with Windows sharing-violation retries. AV and
// the game's own handles hold a jar for a few hundred ms; without the backoff a
// mod update lands half-applied.
func Replace(source, dest string, keepBackup bool) ReplaceResult {
	res := ReplaceResult{}
	delay := 40 * time.Millisecond
	for i := 0; i < 8; i++ {
		res.Attempts = i + 1
		err := replaceOnce(source, dest, keepBackup, &res)
		if err == nil {
			res.OK = true
			return res
		}
		res.Message = err.Error()
		if i == 7 {
			break
		}
		time.Sleep(delay)
		delay *= 2
		if delay > 400*time.Millisecond {
			delay = 400 * time.Millisecond
		}
	}
	return res
}

func replaceOnce(source, dest string, keepBackup bool, res *ReplaceResult) error {
	if _, err := os.Stat(dest); err == nil {
		if keepBackup {
			backup := dest + "." + time.Now().UTC().Format("060102150405") + ".bak"
			if err := os.Rename(dest, backup); err != nil {
				return err
			}
			if err := os.Rename(source, dest); err != nil {
				// put the original back so the caller keeps a working file
				_ = os.Rename(backup, dest)
				return err
			}
			res.Backup = backup
			return nil
		}
		if err := os.Remove(dest); err != nil {
			return err
		}
	}
	return os.Rename(source, dest)
}

// Measure walks dir and totals file count and bytes, skipping reparse points so
// a junction never recurses forever.
func Measure(dir string) MeasureResult {
	var out MeasureResult
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		out.Files++
		out.Bytes += info.Size()
		return nil
	})
	return out
}

// AtoiDefault is the tolerant integer parse the dispatcher uses on JSON args,
// which arrive as float64 and sometimes as strings.
func AtoiDefault(v any, def int) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case int64:
		return int(t)
	case string:
		if n, err := strconv.Atoi(t); err == nil {
			return n
		}
	}
	return def
}
