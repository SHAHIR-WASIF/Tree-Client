package modrinth

// extra.go is the raw-map half of modrinth.js: search, unfiltered version
// lists, hash identification, project briefs and the stable-first selection
// rules the content pages, the resolver and the modpack importer all share.
//
// Rows stay map[string]any on purpose: the renderer reads Modrinth's own field
// names (icon_url, version_number, game_versions, hashes) and a struct here
// would only add a translation layer that silently drops unknown keys.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// RequestTimeout is modrinth.js's REQUEST_TIMEOUT.
const RequestTimeout = 15 * time.Second

var rawClient = &http.Client{Timeout: 60 * time.Second}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func list(v any) []any {
	a, _ := v.([]any)
	return a
}

func obj(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func strList(v any) []string {
	out := []string{}
	for _, raw := range list(v) {
		if s := str(raw); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	}
	return 0, false
}

// getRaw performs one GET with the retry modrinth.js applies to transient
// drops: one retry after 400 ms.
func getRaw(ctx context.Context, rawURL string) (any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		c, cancel := context.WithTimeout(ctx, RequestTimeout)
		req, err := http.NewRequestWithContext(c, http.MethodGet, rawURL, nil)
		if err != nil {
			cancel()
			return nil, err
		}
		req.Header.Set("User-Agent", UserAgent)
		req.Header.Set("Accept", "application/json")
		res, err := rawClient.Do(req)
		if err == nil && res.StatusCode >= 200 && res.StatusCode <= 299 {
			var out any
			dec := json.NewDecoder(io.LimitReader(res.Body, 16<<20))
			dec.UseNumber()
			err = dec.Decode(&out)
			res.Body.Close()
			cancel()
			if err != nil {
				return nil, err
			}
			return out, nil
		}
		if err == nil {
			io.Copy(io.Discard, io.LimitReader(res.Body, 2048))
			res.Body.Close()
			err = fmt.Errorf("Modrinth %d for %s", res.StatusCode, rawURL)
		}
		cancel()
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		time.Sleep(400 * time.Millisecond)
	}
	return nil, lastErr
}

func getArray(ctx context.Context, rawURL string) ([]any, error) {
	v, err := getRaw(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	if a, ok := v.([]any); ok {
		return a, nil
	}
	return nil, errors.New("unexpected response shape from " + rawURL)
}

func getObject(ctx context.Context, rawURL string) (map[string]any, error) {
	v, err := getRaw(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	if m, ok := v.(map[string]any); ok {
		return m, nil
	}
	return nil, errors.New("unexpected response shape from " + rawURL)
}

// ---------------------------------------------------------------- searching

// SearchOptions is content:search.
type SearchOptions struct {
	Query       string
	Type        string
	GameVersion string
	Loader      string
	Offset      int
	Limit       int
}

// apiTypeOf maps a UI tab key onto a Modrinth project_type facet.
func apiTypeOf(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "mods", "mod":
		return "mod"
	case "texture", "resourcepack":
		return "resourcepack"
	case "shader":
		return "shader"
	case "datapack":
		return "datapack"
	case "modpack":
		return "modpack"
	case "plugin":
		return "plugin"
	}
	return "mod"
}

// SearchProjects returns one page of search hits in the renderer's row shape.
func SearchProjects(ctx context.Context, o SearchOptions) ([]map[string]any, error) {
	apiType := apiTypeOf(o.Type)
	facets := [][]string{{"project_type:" + apiType}}
	if o.GameVersion != "" {
		facets = append(facets, []string{"versions:" + o.GameVersion})
	}
	if apiType == "mod" && o.Loader != "" && o.Loader != "vanilla" {
		facets = append(facets, []string{"categories:" + o.Loader})
	}
	limit := o.Limit
	if limit <= 0 {
		limit = 24
	}
	q := url.Values{}
	q.Set("query", o.Query)
	q.Set("limit", strconv.Itoa(limit))
	q.Set("offset", strconv.Itoa(o.Offset))
	facetJSON, _ := json.Marshal(facets)
	q.Set("facets", string(facetJSON))

	doc, err := getObject(ctx, Base+"/search?"+q.Encode())
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, raw := range list(doc["hits"]) {
		h := obj(raw)
		if h == nil {
			continue
		}
		row := map[string]any{
			"id":          str(h["project_id"]),
			"slug":        str(h["slug"]),
			"title":       str(h["title"]),
			"description": str(h["description"]),
			"icon":        str(h["icon_url"]),
			"downloads":   h["downloads"],
			"follows":     h["followers"],
			"type":        str(h["project_type"]),
			"author":      str(h["author"]),
			"categories":  strList(h["categories"]),
			"versions":    strList(h["versions"]),
		}
		out = append(out, row)
	}
	return out, nil
}

// ---------------------------------------------------------------- versions

// RawVersions lists versions filtered by game version and loader. An empty
// loader omits the param entirely: an empty loaders array matches nothing.
func RawVersions(ctx context.Context, projectID, gameVersion, loader string) ([]map[string]any, error) {
	q := url.Values{}
	if gameVersion != "" {
		gv, _ := json.Marshal([]string{gameVersion})
		q.Set("game_versions", string(gv))
	}
	if loader != "" && loader != "vanilla" {
		ld, _ := json.Marshal([]string{loader})
		q.Set("loaders", string(ld))
	}
	u := Base + "/project/" + url.PathEscape(projectID) + "/version"
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	rows, err := getArray(ctx, u)
	if err != nil {
		return nil, err
	}
	return maps(rows), nil
}

// AllVersions lists every published version of a project, unfiltered.
func AllVersions(ctx context.Context, projectID string) ([]map[string]any, error) {
	rows, err := getArray(ctx, Base+"/project/"+url.PathEscape(projectID)+"/version")
	if err != nil {
		return nil, err
	}
	return maps(rows), nil
}

// FetchVersionRaw is one version by its own id.
func FetchVersionRaw(ctx context.Context, versionID string) (map[string]any, error) {
	return getObject(ctx, Base+"/version/"+url.PathEscape(versionID))
}

func maps(rows []any) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, raw := range rows {
		if m := obj(raw); m != nil {
			out = append(out, m)
		}
	}
	return out
}

// PrimaryFileRaw is primaryFile: the flagged file, else the first one.
func PrimaryFileRaw(v map[string]any) map[string]any {
	files := list(v["files"])
	if len(files) == 0 {
		return nil
	}
	for _, raw := range files {
		f := obj(raw)
		if f != nil && f["primary"] == true {
			if str(f["url"]) != "" {
				return f
			}
		}
	}
	for _, raw := range files {
		if f := obj(raw); f != nil && str(f["url"]) != "" {
			return f
		}
	}
	return nil
}

// OrderCandidates puts newest stable releases first (featured first), then
// pre-releases as a last resort.
func OrderCandidates(versions []map[string]any) []map[string]any {
	stable := []map[string]any{}
	pre := []map[string]any{}
	for _, v := range versions {
		if strings.EqualFold(str(v["version_type"]), "release") {
			stable = append(stable, v)
		} else {
			pre = append(pre, v)
		}
	}
	featThenRest := func(arr []map[string]any) []map[string]any {
		out := []map[string]any{}
		for _, v := range arr {
			if v["featured"] == true {
				out = append(out, v)
			}
		}
		for _, v := range arr {
			if v["featured"] != true {
				out = append(out, v)
			}
		}
		return out
	}
	return append(featThenRest(stable), featThenRest(pre)...)
}

// PickStable is pickStable: the first candidate in stable-first order.
func PickStable(versions []map[string]any) map[string]any {
	ordered := OrderCandidates(versions)
	if len(ordered) == 0 {
		return nil
	}
	return ordered[0]
}

// MinJava is the lowest Java a build asks for, or 0 when it does not say.
func MinJava(v map[string]any) int {
	min := 0
	re := regexp.MustCompile(`(\d+)`)
	for _, raw := range list(v["java_versions"]) {
		m := re.FindStringSubmatch(str(raw))
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		if min == 0 || n < min {
			min = n
		}
	}
	return min
}

// CoreVersion strips the "+build" decoration Modrinth adds.
func CoreVersion(v string) string {
	return strings.TrimSpace(strings.SplitN(v, "+", 2)[0])
}

// VersionDeclares reports whether a published string carries the installed
// version as a component, with boundary tests so "1.0" cannot match "11.0.0".
func VersionDeclares(published, installed string) bool {
	full := published
	core := CoreVersion(installed)
	if full == "" || core == "" {
		return false
	}
	if CoreVersion(full) == core {
		return true
	}
	esc := regexp.QuoteMeta(core)
	re, err := regexp.Compile(`(^|[^0-9.])` + esc + `($|[^0-9.])`)
	if err != nil {
		return false
	}
	return re.MatchString(full)
}

// FitOptions is the instance context a build is tested against.
type FitOptions struct {
	GameVersion      string
	Loader           string
	JavaMajor        int
	InstalledID      string
	InstalledVersion string
	InstalledFile    string
}

// BuildFits is buildFits: game version, loader and Java ceiling.
func BuildFits(v map[string]any, o FitOptions) bool {
	if o.GameVersion != "" {
		gv := strList(v["game_versions"])
		if len(gv) > 0 && !contains(gv, o.GameVersion) {
			return false
		}
	}
	if o.Loader != "" && o.Loader != "vanilla" {
		ld := strList(v["loaders"])
		if len(ld) > 0 && !contains(ld, o.Loader) {
			return false
		}
	}
	if need := MinJava(v); need > 0 && o.JavaMajor > 0 && need > o.JavaMajor {
		return false
	}
	return true
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// InstallableList is THE update rule: only builds listed ahead of the one on
// disk count as an update, so a pack on the newest build is never nagged.
func InstallableList(versions []map[string]any, o FitOptions) []map[string]any {
	ordered := OrderCandidates(versions)
	isInstalled := func(v map[string]any) bool {
		if v == nil {
			return false
		}
		if o.InstalledID != "" && str(v["id"]) == o.InstalledID {
			return true
		}
		if o.InstalledVersion != "" && str(v["version_number"]) == o.InstalledVersion {
			return true
		}
		if o.InstalledVersion != "" && VersionDeclares(str(v["version_number"]), o.InstalledVersion) {
			return true
		}
		if o.InstalledFile != "" {
			if f := PrimaryFileRaw(v); f != nil && str(f["filename"]) == o.InstalledFile {
				return true
			}
		}
		return false
	}
	installedAt := -1
	for i, v := range ordered {
		if isInstalled(v) {
			installedAt = i
			break
		}
	}
	out := []map[string]any{}
	for i, v := range ordered {
		if installedAt >= 0 && i >= installedAt {
			continue
		}
		if !BuildFits(v, o) {
			continue
		}
		out = append(out, v)
	}
	return out
}

// Installable is the first build InstallableList would offer.
func Installable(versions []map[string]any, o FitOptions) map[string]any {
	l := InstallableList(versions, o)
	if len(l) == 0 {
		return nil
	}
	return l[0]
}

// VersionFitsQuery reports whether a version matches a game version + loader.
func VersionFitsQuery(v map[string]any, gameVersion, loader string) bool {
	if v == nil {
		return false
	}
	if gameVersion != "" && !contains(strList(v["game_versions"]), gameVersion) {
		return false
	}
	if loader != "" && loader != "vanilla" && !contains(strList(v["loaders"]), loader) {
		return false
	}
	return true
}

// RequiredDeps lists a build's required dependency rows.
func RequiredDeps(v map[string]any) []map[string]any {
	out := []map[string]any{}
	for _, raw := range list(v["dependencies"]) {
		d := obj(raw)
		if d == nil || str(d["dependency_type"]) != "required" || str(d["project_id"]) == "" {
			continue
		}
		out = append(out, map[string]any{
			"project_id": str(d["project_id"]),
			"version_id": str(d["version_id"]),
		})
	}
	return out
}

// RequiredDepIDs is just the project ids of RequiredDeps.
func RequiredDepIDs(v map[string]any) []string {
	out := []string{}
	for _, d := range RequiredDeps(v) {
		out = append(out, str(d["project_id"]))
	}
	return out
}

// ------------------------------------------------------------------ briefs

// ProjectBrief is the small project row a dependency line needs.
func ProjectBrief(ctx context.Context, projectID string) map[string]any {
	p, err := getObject(ctx, Base+"/project/"+url.PathEscape(projectID))
	if err != nil || p == nil {
		return map[string]any{"id": projectID, "title": "dependency", "slug": projectID, "icon": ""}
	}
	return map[string]any{
		"id":    str(p["id"]),
		"title": str(p["title"]),
		"slug":  str(p["slug"]),
		"icon":  str(p["icon_url"]),
	}
}

// IdentifyFiles matches local jars back to their Modrinth projects by sha512.
func IdentifyFiles(ctx context.Context, entries []map[string]any) (map[string]map[string]any, error) {
	out := map[string]map[string]any{}
	hashes := []string{}
	byHash := map[string]string{}
	for _, e := range entries {
		h := str(e["hash"])
		if h == "" {
			continue
		}
		byHash[h] = str(e["filename"])
		hashes = append(hashes, h)
	}
	if len(hashes) > 200 {
		hashes = hashes[:200]
	}
	if len(hashes) == 0 {
		return out, nil
	}
	body, _ := json.Marshal(map[string]any{"hashes": hashes, "algorithm": "sha512"})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, Base+"/version_files", bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", UserAgent)
	res, err := rawClient.Do(req)
	if err != nil {
		return out, nil
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return out, nil
	}
	var versions map[string]any
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&versions); err != nil {
		return out, nil
	}

	projectIDs := []string{}
	found := map[string]map[string]any{}
	seen := map[string]bool{}
	for h, raw := range versions {
		v := obj(raw)
		if v == nil || str(v["project_id"]) == "" {
			continue
		}
		found[h] = v
		pid := str(v["project_id"])
		if !seen[pid] {
			seen[pid] = true
			projectIDs = append(projectIDs, pid)
		}
	}
	idToProject := map[string]map[string]any{}
	if len(projectIDs) > 0 {
		ids, _ := json.Marshal(projectIDs)
		if rows, err := getArray(ctx, Base+"/projects?ids="+url.QueryEscape(string(ids))); err == nil {
			for _, raw := range rows {
				if p := obj(raw); p != nil {
					idToProject[str(p["id"])] = p
				}
			}
		}
	}
	for h, v := range found {
		p := idToProject[str(v["project_id"])]
		out[byHash[h]] = map[string]any{
			"project_id":     str(v["project_id"]),
			"slug":           str(p["slug"]),
			"title":          str(p["title"]),
			"version_number": str(v["version_number"]),
			"version_id":     str(v["id"]),
			"game_versions":  strList(v["game_versions"]),
			"loaders":        strList(v["loaders"]),
		}
	}
	return out, nil
}

// BulkBrief resolves many projects (and their owner) in two requests.
func BulkBrief(ctx context.Context, slugs []string) map[string]map[string]any {
	out := map[string]map[string]any{}
	ids := []string{}
	for _, s := range slugs {
		if s != "" && len(ids) < 100 {
			ids = append(ids, s)
		}
	}
	if len(ids) == 0 {
		return out
	}
	encoded, _ := json.Marshal(ids)
	projects, err := getArray(ctx, Base+"/projects?ids="+url.QueryEscape(string(encoded)))
	if err != nil {
		return out
	}
	teamOf := map[string]string{}
	teamIDs := []string{}
	for _, raw := range projects {
		p := obj(raw)
		if p == nil {
			continue
		}
		slug := str(p["slug"])
		out[slug] = map[string]any{
			"id": str(p["id"]), "title": str(p["title"]), "slug": slug,
			"icon": str(p["icon_url"]), "author": "",
		}
		if team := str(p["team"]); team != "" {
			teamOf[slug] = team
			teamIDs = append(teamIDs, team)
		}
	}
	if len(teamIDs) == 0 {
		return out
	}
	encodedTeams, _ := json.Marshal(teamIDs)
	teams, err := getArray(ctx, Base+"/teams?ids="+url.QueryEscape(string(encodedTeams)))
	if err != nil {
		return out
	}
	byTeam := map[string][]map[string]any{}
	for _, raw := range teams {
		for _, memberRaw := range list(raw) {
			m := obj(memberRaw)
			if m == nil || str(m["team_id"]) == "" || obj(m["user"]) == nil {
				continue
			}
			byTeam[str(m["team_id"])] = append(byTeam[str(m["team_id"])], m)
		}
	}
	rank := func(role string) int {
		r := strings.ToLower(role)
		switch {
		case strings.Contains(r, "owner"):
			return 0
		case strings.Contains(r, "lead"), strings.Contains(r, "maintainer"), strings.Contains(r, "developer"):
			return 1
		}
		return 2
	}
	for slug, row := range out {
		members := append([]map[string]any{}, byTeam[teamOf[slug]]...)
		sort.SliceStable(members, func(i, j int) bool {
			return rank(str(members[i]["role"])) < rank(str(members[j]["role"]))
		})
		if len(members) > 0 {
			if user := obj(members[0]["user"]); user != nil {
				row["author"] = str(user["username"])
			}
		}
	}
	return out
}

// ---------------------------------------------------------------- downloads

// Hashes is the {sha512, sha1} pair a version file carries.
type Hashes struct {
	SHA512 string
	SHA256 string
	SHA1   string
}

// HashesOf reads a version file row's hashes.
func HashesOf(file map[string]any) Hashes {
	h := obj(file["hashes"])
	return Hashes{
		SHA512: str(h["sha512"]),
		SHA256: str(h["sha256"]),
		SHA1:   str(h["sha1"]),
	}
}

// DownloadURL fetches one URL to dest, verifying sha512/sha256 when given, and
// retrying 5xx/429 up to three times. A checksum mismatch is never retried.
func DownloadURL(ctx context.Context, rawURL, dest string, expect Hashes, onProgress func(done, total int64)) (int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return 0, err
		}
		req.Header.Set("User-Agent", UserAgent)
		res, err := rawClient.Do(req)
		if err == nil && (res.StatusCode < 200 || res.StatusCode > 299) {
			res.Body.Close()
			status := res.StatusCode
			err = fmt.Errorf("Download failed (%d)", status)
			if status < 500 && status != 429 {
				return 0, err
			}
		}
		if err == nil {
			data, rerr := io.ReadAll(res.Body)
			res.Body.Close()
			if rerr != nil {
				err = rerr
			} else {
				if onProgress != nil {
					onProgress(int64(len(data)), int64(len(data)))
				}
				if expect.SHA512 != "" {
					sum := sha512.Sum512(data)
					if !strings.EqualFold(hex.EncodeToString(sum[:]), expect.SHA512) {
						return 0, fmt.Errorf("%w (sha512)", ErrHashMismatch)
					}
				} else if expect.SHA256 != "" {
					sum := sha256.Sum256(data)
					if !strings.EqualFold(hex.EncodeToString(sum[:]), expect.SHA256) {
						return 0, fmt.Errorf("%w (sha256)", ErrHashMismatch)
					}
				}
				if dir := filepath.Dir(dest); dir != "" {
					_ = ensureDir(dir)
				}
				if werr := writeFile(dest, data); werr != nil {
					return 0, werr
				}
				return int64(len(data)), nil
			}
		}
		lastErr = err
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		time.Sleep(time.Duration(900*(attempt+1)) * time.Millisecond)
	}
	if lastErr == nil {
		lastErr = errors.New("download failed")
	}
	return 0, lastErr
}

func ensureDir(p string) error { return os.MkdirAll(p, 0o755) }

func writeFile(p string, data []byte) error { return os.WriteFile(p, data, 0o644) }
