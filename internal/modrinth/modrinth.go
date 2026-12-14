// Package modrinth talks to the Modrinth v2 API: version lookup and a
// single-project install that names exactly what landed on disk.
//
// The renderer's mods pages and the skin apply path both use this, so the
// shapes here mirror modrinth.js: a version carries the file it picked, and an
// install summary carries one row per file written.
package modrinth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// UserAgent identifies the launcher to Modrinth.
const UserAgent = "TreeClient/1.0"

// Base is the v2 API root, overridable for tests.
var Base = "https://api.modrinth.com/v2"

var client = &http.Client{Timeout: 30 * time.Second}

// File is the download chosen for a version.
type File struct {
	URL      string `json:"url"`
	Filename string `json:"filename"`
	Primary  bool   `json:"primary"`
	Size     int64  `json:"size"`
}

// Version is one Modrinth version row, reduced to what the installer needs.
type Version struct {
	ID            string   `json:"id"`
	ProjectID     string   `json:"project_id"`
	Name          string   `json:"name"`
	VersionNumber string   `json:"version_number"`
	VersionType   string   `json:"version_type"`
	GameVersions  []string `json:"game_versions"`
	Loaders       []string `json:"loaders"`
	Featured      bool     `json:"featured"`
	DatePublished string   `json:"date_published"`
	Files         []File   `json:"files"`
}

// PrimaryFile is the file flagged primary, else the first one.
func (v Version) PrimaryFile() (File, bool) {
	for _, f := range v.Files {
		if f.Primary && f.URL != "" {
			return f, true
		}
	}
	for _, f := range v.Files {
		if f.URL != "" {
			return f, true
		}
	}
	return File{}, false
}

func getJSON(ctx context.Context, rawURL string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		msg := strings.TrimSpace(string(body))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return fmt.Errorf("Modrinth HTTP %d: %s", res.StatusCode, msg)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(dst)
}

// Versions lists versions for one project filtered by game version and loader.
// Both filters are optional: an empty value means "any".
func Versions(ctx context.Context, slug, gameVersion, loader string) ([]Version, error) {
	q := url.Values{}
	if gameVersion != "" {
		gv, _ := json.Marshal([]string{gameVersion})
		q.Set("game_versions", string(gv))
	}
	if loader != "" {
		ld, _ := json.Marshal([]string{loader})
		q.Set("loaders", string(ld))
	}
	u := Base + "/project/" + url.PathEscape(slug) + "/version"
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var out []Version
	if err := getJSON(ctx, u, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// LatestFile picks the newest release (falling back to any version) for a
// project on one game version + loader. A nil result means "no build for that
// combination" — callers surface it instead of guessing.
func LatestFile(ctx context.Context, slug, gameVersion, loader string) (*Version, error) {
	list, err := Versions(ctx, slug, gameVersion, loader)
	if err != nil {
		return nil, err
	}
	pick := -1
	for i, v := range list {
		if strings.EqualFold(v.VersionType, "release") {
			pick = i
			break
		}
	}
	if pick < 0 && len(list) > 0 {
		pick = 0
	}
	if pick < 0 {
		return nil, nil
	}
	v := list[pick]
	for _, cand := range list {
		if strings.EqualFold(cand.VersionType, "release") && cand.Featured {
			v = cand
			break
		}
	}
	if _, ok := v.PrimaryFile(); !ok {
		return nil, nil
	}
	return &v, nil
}

// Project is the minimum a summary row needs about the project itself.
type Project struct {
	ID    string
	Slug  string
	Title string
}

// SummaryFile is one row of an install summary, matching modrinth.js.
type SummaryFile struct {
	Slug          string `json:"slug"`
	Title         string `json:"title"`
	Name          string `json:"name"`
	VersionNumber string `json:"version_number"`
	VersionID     string `json:"version_id"`
}

// Summary is what InstallProject returns.
type Summary struct {
	Files []SummaryFile `json:"files"`
	Dir   string        `json:"dir"`
}

// Options steers one install.
type Options struct {
	Type        string // "mod", "plugin", "shader", "resourcepack"
	DestDir     string
	GameVersion string
	Loader      string
	OnProgress  func(current, total int64, file string)
	OnLog       func(line, kind string)
}

// InstallProject resolves the latest matching version and writes its primary
// file into DestDir. An existing file with the same name is left alone (that is
// the idempotent path the skin sync relies on) but is still reported.
func InstallProject(ctx context.Context, project Project, o Options) (*Summary, error) {
	if o.DestDir == "" {
		return nil, errors.New("No destination folder.")
	}
	slug := project.Slug
	if slug == "" {
		slug = project.ID
	}
	if slug == "" {
		return nil, errors.New("No project to install.")
	}
	if o.OnLog != nil {
		title := project.Title
		if title == "" {
			title = slug
		}
		o.OnLog("Looking up "+title+" for "+o.GameVersion+" ("+o.Loader+")…", "sys")
	}
	ver, err := LatestFile(ctx, slug, o.GameVersion, o.Loader)
	if err != nil {
		return nil, err
	}
	if ver == nil {
		return nil, fmt.Errorf("No %s build for %s on %s.", slug, o.GameVersion, o.Loader)
	}
	file, ok := ver.PrimaryFile()
	if !ok {
		return nil, fmt.Errorf("%s %s has no downloadable file.", slug, ver.VersionNumber)
	}
	if err := os.MkdirAll(o.DestDir, 0o755); err != nil {
		return nil, err
	}
	name := filepath.Base(file.Filename)
	if name == "" || name == "." || name == ".." {
		return nil, errors.New("Modrinth returned an unusable filename.")
	}
	dest := filepath.Join(o.DestDir, name)
	if st, statErr := os.Stat(dest); statErr == nil && st.Size() > 0 {
		if o.OnLog != nil {
			o.OnLog(name+" is already installed.", "sys")
		}
	} else {
		if o.OnProgress != nil {
			o.OnProgress(0, file.Size, name)
		}
		if err := download(ctx, file.URL, dest, file.Size, name, o.OnProgress); err != nil {
			return nil, err
		}
		if o.OnLog != nil {
			o.OnLog("Installed "+name+" ("+slug+" "+ver.VersionNumber+").", "sys")
		}
	}
	title := project.Title
	if title == "" {
		title = slug
	}
	return &Summary{
		Files: []SummaryFile{{
			Slug:          slug,
			Title:         title,
			Name:          name,
			VersionNumber: ver.VersionNumber,
			VersionID:     ver.ID,
		}},
		Dir: o.DestDir,
	}, nil
}

// download streams one file to dest via a .part file, so an interrupted run
// never leaves a half jar that later looks installed.
func download(ctx context.Context, rawURL, dest string, size int64, name string, onProgress func(current, total int64, file string)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", UserAgent)
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fmt.Errorf("Download failed (HTTP %d) for %s.", res.StatusCode, name)
	}
	if size <= 0 {
		size = res.ContentLength
	}
	part := dest + ".part"
	f, err := os.Create(part)
	if err != nil {
		return err
	}
	buf := make([]byte, 128*1024)
	var done int64
	for {
		n, rerr := res.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				os.Remove(part)
				return werr
			}
			done += int64(n)
			if onProgress != nil {
				onProgress(done, size, name)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			os.Remove(part)
			return rerr
		}
	}
	if err := f.Close(); err != nil {
		os.Remove(part)
		return err
	}
	if err := os.Rename(part, dest); err != nil {
		os.Remove(part)
		return err
	}
	return nil
}
