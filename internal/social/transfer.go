package social

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// File transfer storage for Tree House. Two routes share one metadata shape:
// inline (the whole file rides inside an encrypted chat event, small files
// only, works while the peer is offline) and p2p (a direct link between two
// launchers, any size, both online).
//
// Every received byte lands in a .part file first and is only renamed into the
// inbox once the sha256 matches, so a half-received file can never be opened as
// if it were real.

// InlineMaxBytes is 96 KiB: base64 plus event overhead still fits under the
// payload cap the big public relays accept.
const InlineMaxBytes = 96 * 1024

// ChunkBytes is one slice on the sender side.
const ChunkBytes = 64 * 1024

const maxStoredFiles = 200

var mimeByExt = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".webp": "image/webp", ".bmp": "image/bmp", ".svg": "image/svg+xml",
	".txt": "text/plain", ".md": "text/markdown", ".json": "application/json",
	".log": "text/plain", ".csv": "text/csv",
	".mp3": "audio/mpeg", ".ogg": "audio/ogg", ".wav": "audio/wav", ".m4a": "audio/mp4",
	".mp4": "video/mp4", ".webm": "video/webm", ".mov": "video/quicktime",
	".zip": "application/zip", ".jar": "application/java-archive",
	".pdf": "application/pdf", ".mrpack": "application/x-modrinth-modpack+zip",
}

// Transfer is the inbox/parts store rooted at <root>/social/files.
type Transfer struct{ Root string }

// NewTransfer points the store at a directory.
func NewTransfer(root string) *Transfer { return &Transfer{Root: root} }

func (t *Transfer) root() string {
	if t != nil && t.Root != "" {
		return t.Root
	}
	return filepath.Join(os.TempDir(), "tree-house-files")
}

// InboxDir is where finished files live.
func (t *Transfer) InboxDir() string { return filepath.Join(t.root(), "inbox") }

func (t *Transfer) partDir() string { return filepath.Join(t.root(), "parts") }

var idUnsafe = regexp.MustCompile(`[^a-zA-Z0-9_-]`)
var strictIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{6,64}$`)
var nameUnsafe = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1f]`)
var dotsRun = regexp.MustCompile(`\.{2,}`)
var spaceRun = regexp.MustCompile(`\s+`)

func safeID(id string) string {
	s := idUnsafe.ReplaceAllString(id, "")
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

// SafeName turns anything a peer sends into a single flat filename.
func SafeName(name string) string {
	if strings.TrimSpace(name) == "" {
		return "file"
	}
	s := nameUnsafe.ReplaceAllString(name, " ")
	s = spaceRun.ReplaceAllString(s, " ")
	s = dotsRun.ReplaceAllString(s, " ")
	s = strings.TrimLeft(s, " .")
	s = strings.TrimSpace(s)
	if len(s) > 96 {
		s = s[:96]
	}
	if s == "" {
		return "file"
	}
	return s
}

// MimeFor picks a media type from the extension.
func MimeFor(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if m, ok := mimeByExt[ext]; ok {
		return m
	}
	return "application/octet-stream"
}

func sha256Hex(buf []byte) string {
	sum := sha256.Sum256(buf)
	return hex.EncodeToString(sum[:])
}

// HashFile streams the checksum so a multi-gigabyte attachment never has to be
// held in memory.
func HashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// resolveDest finds a free, human-recognisable name in the inbox.
func (t *Transfer) resolveDest(name string) (string, error) {
	dir := t.InboxDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	base := SafeName(name)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for i := 0; i < 1000; i++ {
		cand := base
		if i > 0 {
			cand = fmt.Sprintf("%s (%d)%s", stem, i+1, ext)
		}
		if _, err := os.Stat(filepath.Join(dir, cand)); err != nil {
			return cand, nil
		}
	}
	return fmt.Sprintf("%s-%s%s", stem, time.Now().Format("20060102150405"), ext), nil
}

/* ---------------------------- outgoing side ------------------------------ */

// OutInfo describes a file the user picked to send.
type OutInfo struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
	Mime  string `json:"mime"`
	Mode  string `json:"mode"`
	ID    string `json:"id,omitempty"`
	Hash  string `json:"hash,omitempty"`
	From  string `json:"from,omitempty"`
}

// DescribeOutgoing stats one file and decides its route.
func (t *Transfer) DescribeOutgoing(path string) (*OutInfo, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("No file selected.")
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, errors.New("That file could not be read.")
	}
	if st.IsDir() {
		return nil, errors.New("That is not a file.")
	}
	name := filepath.Base(path)
	mode := "inline"
	if st.Size() > InlineMaxBytes {
		mode = "p2p"
	}
	return &OutInfo{
		Path:  path,
		Name:  name,
		Size:  st.Size(),
		Mtime: st.ModTime().UnixMilli(),
		Mime:  MimeFor(name),
		Mode:  mode,
	}, nil
}

// Chunk is one slice of an outgoing file.
type Chunk struct {
	Done   bool   `json:"done"`
	Base64 string `json:"base64"`
	Offset int64  `json:"offset"`
}

// ReadChunk reads one bounded slice; the offset is clamped so a bad peer cannot
// walk the sender outside the announced file.
func (t *Transfer) ReadChunk(info *OutInfo, offset, length int64) (*Chunk, error) {
	if info == nil {
		return nil, errors.New("Unknown transfer.")
	}
	size := info.Size
	start := offset
	if start < 0 {
		start = 0
	}
	if start > size {
		start = size
	}
	want := length
	if want <= 0 || want > ChunkBytes {
		want = ChunkBytes
	}
	n := size - start
	if n > want {
		n = want
	}
	if n <= 0 {
		return &Chunk{Done: true, Offset: start}, nil
	}
	f, err := os.Open(info.Path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, start); err != nil && err != io.EOF {
		return nil, err
	}
	return &Chunk{
		Done:   false,
		Base64: base64.StdEncoding.EncodeToString(buf),
		Offset: start + n,
	}, nil
}

/* ---------------------------- incoming side ------------------------------ */

// InState is the on-disk bookkeeping for a partial download.
type InState struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Hash      string `json:"hash"`
	Mime      string `json:"mime"`
	From      string `json:"from"`
	Received  int64  `json:"received"`
	StartedAt int64  `json:"startedAt"`
}

// Saved is what the renderer shows once a file is real.
type Saved struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	Mime string `json:"mime"`
	Hash string `json:"hash"`
}

func (t *Transfer) partPath(id string) string {
	return filepath.Join(t.partDir(), safeID(id)+".part")
}

func (t *Transfer) statePath(id string) string {
	return filepath.Join(t.partDir(), safeID(id)+".json")
}

func (t *Transfer) readState(id string) *InState {
	raw, err := os.ReadFile(t.statePath(id))
	if err != nil {
		return nil
	}
	var st InState
	if json.Unmarshal(raw, &st) != nil {
		return nil
	}
	return &st
}

func (t *Transfer) writeState(st *InState) error {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(t.statePath(st.ID), raw, 0o644)
}

// BeginIncoming opens a fresh partial file for an announced transfer.
func (t *Transfer) BeginIncoming(info *OutInfo) (*InState, error) {
	if err := os.MkdirAll(t.partDir(), 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(t.InboxDir(), 0o755); err != nil {
		return nil, err
	}
	if info == nil || !strictIDRe.MatchString(info.ID) {
		return nil, errors.New("Malformed transfer id.")
	}
	size := info.Size
	if size < 0 {
		size = 0
	}
	if size > 2*1024*1024*1024 {
		size = 2 * 1024 * 1024 * 1024
	}
	mime := info.Mime
	if mime == "" {
		mime = "application/octet-stream"
	}
	if len(mime) > 100 {
		mime = mime[:100]
	}
	st := &InState{
		ID:        info.ID,
		Name:      SafeName(info.Name),
		Size:      size,
		Hash:      strings.ToLower(info.Hash),
		Mime:      mime,
		From:      strings.ToLower(info.From),
		Received:  0,
		StartedAt: time.Now().UnixMilli(),
	}
	part := t.partPath(st.ID)
	_ = os.Remove(part)
	if err := os.WriteFile(part, nil, 0o644); err != nil {
		return nil, err
	}
	if err := t.writeState(st); err != nil {
		return nil, err
	}
	return st, nil
}

// AppendChunk appends one decoded slice and refuses to overshoot the declared
// size.
func (t *Transfer) AppendChunk(id, b64 string) (*InState, error) {
	sid := safeID(id)
	st := t.readState(sid)
	if st == nil {
		return nil, errors.New("Unknown transfer.")
	}
	buf, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, errors.New("Chunk is not valid base64.")
	}
	if len(buf) == 0 {
		return st, nil
	}
	if st.Size > 0 && st.Received+int64(len(buf)) > st.Size {
		return nil, errors.New("Transfer overshot its declared size.")
	}
	f, err := os.OpenFile(t.partPath(sid), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(buf); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	st.Received += int64(len(buf))
	if err := t.writeState(st); err != nil {
		return nil, err
	}
	return st, nil
}

// Finalize verifies size and checksum, then moves the file into the inbox.
func (t *Transfer) Finalize(id string) (*Saved, error) {
	st := t.readState(id)
	if st == nil {
		return nil, errors.New("Unknown transfer.")
	}
	part := t.partPath(st.ID)
	raw, err := os.ReadFile(part)
	if err != nil {
		return nil, errors.New("The transfer data is missing.")
	}
	if st.Size > 0 && int64(len(raw)) != st.Size {
		return nil, fmt.Errorf("Incomplete file (%d of %d bytes).", len(raw), st.Size)
	}
	sum := sha256Hex(raw)
	if st.Hash != "" && sum != st.Hash {
		return nil, errors.New("Checksum mismatch — the file arrived damaged.")
	}
	name, err := t.resolveDest(st.Name)
	if err != nil {
		return nil, err
	}
	dest := filepath.Join(t.InboxDir(), name)
	if err := os.Rename(part, dest); err != nil {
		return nil, err
	}
	_ = os.Remove(t.statePath(st.ID))
	t.pruneOld()
	return &Saved{ID: st.ID, Name: name, Path: dest, Size: int64(len(raw)), Mime: st.Mime, Hash: sum}, nil
}

// WriteInline stores a small attachment in one shot.
func (t *Transfer) WriteInline(info *OutInfo, b64 string) (*Saved, error) {
	buf, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, errors.New("Attachment is not valid base64.")
	}
	if len(buf) == 0 {
		return nil, errors.New("Empty attachment.")
	}
	if len(buf) > InlineMaxBytes {
		return nil, errors.New("Attachment is too large for direct delivery.")
	}
	sum := sha256Hex(buf)
	if info != nil && info.Hash != "" && sum != strings.ToLower(info.Hash) {
		return nil, errors.New("Checksum mismatch — the attachment arrived damaged.")
	}
	if err := os.MkdirAll(t.InboxDir(), 0o755); err != nil {
		return nil, err
	}
	name := "file"
	id := ""
	mime := ""
	if info != nil {
		name = SafeName(info.Name)
		id = info.ID
		mime = info.Mime
	}
	name, err = t.resolveDest(name)
	if err != nil {
		return nil, err
	}
	dest := filepath.Join(t.InboxDir(), name)
	if err := os.WriteFile(dest, buf, 0o644); err != nil {
		return nil, err
	}
	t.pruneOld()
	if mime == "" {
		mime = MimeFor(name)
	}
	return &Saved{ID: id, Name: name, Path: dest, Size: int64(len(buf)), Mime: mime, Hash: sum}, nil
}

// pruneOld keeps the inbox bounded so it cannot grow without limit.
func (t *Transfer) pruneOld() {
	dir := t.InboxDir()
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type row struct {
		path string
		at   int64
	}
	rows := make([]row, 0, len(ents))
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		rows = append(rows, row{path: filepath.Join(dir, e.Name()), at: info.ModTime().UnixMilli()})
	}
	if len(rows) <= maxStoredFiles {
		return
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].at > rows[j].at })
	for _, r := range rows[maxStoredFiles:] {
		_ = os.Remove(r.path)
	}
}

// RemovePart deletes a partial transfer's data and bookkeeping.
func (t *Transfer) RemovePart(id string) {
	sid := safeID(id)
	_ = os.Remove(t.partPath(sid))
	_ = os.Remove(t.statePath(sid))
}

// StatPath returns inbox metadata for a name that already passed SafeName, or
// nil when the file is not there. It never accepts a path, only a name.
func (t *Transfer) StatPath(name string) (string, int64, string, bool) {
	p := filepath.Join(t.InboxDir(), SafeName(name))
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return "", 0, "", false
	}
	return p, st.Size(), MimeFor(p), true
}

// InsideInbox guards the open/reveal handlers: the renderer may only name a
// file that actually lives in the inbox.
func (t *Transfer) InsideInbox(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	full, err := filepath.Abs(p)
	if err != nil {
		return false
	}
	dir, err := filepath.Abs(t.InboxDir())
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(dir, full)
	if err != nil {
		return false
	}
	if strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return false
	}
	st, err := os.Stat(full)
	return err == nil && !st.IsDir()
}
