package hub

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"time"
)

// manifestURLs is versioninstaller.js's MANIFEST_URLS order: the piston host
// first, the older launchermeta host as the fallback.
var manifestURLs = []string{
	"https://piston-meta.mojang.com/mc/game/version_manifest_v2.json",
	"https://launchermeta.mojang.com/mc/game/version_manifest_v2.json",
}

// manifestTTL is the same five-minute cache the Electron process kept.
const manifestTTL = 5 * time.Minute

// manifestDoc is the subset of the Mojang manifest the launcher reads.
type manifestDoc struct {
	Latest   map[string]any `json:"latest"`
	Versions []struct {
		ID          string `json:"id"`
		Type        string `json:"type"`
		ReleaseTime string `json:"releaseTime"`
		URL         string `json:"url"`
	} `json:"versions"`
}

func (h *Hub) addManifestRoutes() {
	h.routes["manifest:versions"] = func(args []any) any { return h.manifestVersions() }
}

// manifestVersions answers the version picker. A failed fetch returns
// {ok:false,error}, which renderer.js rejects on (`!data.versions`), so the page
// takes the same "Version list not loaded (offline?)" path it always did.
func (h *Hub) manifestVersions() any {
	h.manifestMu.Lock()
	if h.manifestData != nil && time.Since(time.UnixMilli(h.manifestAt)) < manifestTTL {
		cached := h.manifestData
		h.manifestMu.Unlock()
		return cached
	}
	h.manifestMu.Unlock()

	doc, err := fetchManifest()
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	out := formatManifest(doc)

	h.manifestMu.Lock()
	h.manifestData = out
	h.manifestAt = time.Now().UnixMilli()
	h.manifestMu.Unlock()
	return out
}

// fetchManifest walks the mirror list, keeping the last error so the message the
// player sees names a real cause.
func fetchManifest() (*manifestDoc, error) {
	client := &http.Client{Timeout: 20 * time.Second}
	var lastErr error
	for _, url := range manifestURLs {
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", "TreeClient/"+appVersion)
		res, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
		res.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if res.StatusCode != http.StatusOK {
			lastErr = errors.New(url + ": HTTP " + res.Status)
			continue
		}
		var doc manifestDoc
		if err := json.Unmarshal(body, &doc); err != nil {
			lastErr = err
			continue
		}
		if len(doc.Versions) == 0 {
			lastErr = errors.New(url + ": empty version list")
			continue
		}
		return &doc, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no version manifest source answered")
	}
	return nil, errors.New("Cannot reach the Mojang version manifest. Check your internet connection. (" + lastErr.Error() + ")")
}

// formatManifest is versioninstaller.formatManifest: four fields per version,
// newest release first by the ISO releaseTime string.
func formatManifest(doc *manifestDoc) map[string]any {
	latest := doc.Latest
	if latest == nil {
		latest = map[string]any{}
	}
	versions := make([]map[string]any, 0, len(doc.Versions))
	for _, v := range doc.Versions {
		versions = append(versions, map[string]any{
			"id":          v.ID,
			"type":        v.Type,
			"releaseTime": v.ReleaseTime,
			"url":         v.URL,
		})
	}
	sort.SliceStable(versions, func(i, j int) bool {
		return s(versions[i], "releaseTime") > s(versions[j], "releaseTime")
	})
	return map[string]any{"latest": latest, "versions": versions}
}
