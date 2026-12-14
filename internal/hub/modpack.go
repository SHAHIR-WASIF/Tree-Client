package hub

import (
	"context"

	"treeclient/internal/modrinth"
)

/* ------------------------------- modpack routes ----------------------------- */

// addModpackRoutes wires the modpack browser the create sheet uses: search the
// Modrinth catalog, read one project's versions, and open a local .mrpack.
func (h *Hub) addModpackRoutes() {
	r := h.routes

	r["modpack:search"] = func(args []any) any { return h.modpackSearch(argMap(args, 0)) }
	r["modpack:versions"] = func(args []any) any { return h.modpackVersions(argMap(args, 0)) }
	r["modpack:choose"] = func(args []any) any { return h.modpackChoose() }
}

// modpackSearch answers {ok, items} from the Modrinth catalog (the only
// source in this build).
func (h *Hub) modpackSearch(o map[string]any) any {
	limit := int(f(o, "limit"))
	if limit <= 0 {
		limit = 24
	}
	items, err := modrinth.SearchProjects(context.Background(), modrinth.SearchOptions{
		Query:       s(o, "query"),
		Type:        "modpack",
		GameVersion: s(o, "gameVersion"),
		Offset:      int(f(o, "offset")),
		Limit:       limit,
	})
	if err != nil {
		return map[string]any{"ok": false, "items": []any{}, "error": err.Error()}
	}
	return map[string]any{"ok": true, "items": items, "needsKey": false}
}

// modpackVersions returns one project's builds in the single shape both tabs
// consume: {id, version_number, name, game_versions, loaders, date, files}.
func (h *Hub) modpackVersions(o map[string]any) any {
	ref := s(o, "ref")
	if ref == "" {
		ref = s(o, "slug")
	}
	if ref == "" {
		return map[string]any{"ok": false, "error": "No modpack selected."}
	}
	list, err := modrinth.AllVersions(context.Background(), ref)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	out := make([]map[string]any, 0, len(list))
	for _, v := range list {
		files := []map[string]any{}
		if raw, ok := v["files"].([]any); ok {
			for _, f := range raw {
				fm, _ := f.(map[string]any)
				if fm == nil {
					continue
				}
				files = append(files, map[string]any{
					"filename": toString(fm["filename"]),
					"url":      toString(fm["url"]),
					"primary":  b(fm, "primary"),
					"size":     fm["size"],
				})
			}
		}
		out = append(out, map[string]any{
			"id":             toString(v["id"]),
			"version_number": toString(v["version_number"]),
			"name":           toString(v["name"]),
			"game_versions":  v["game_versions"],
			"loaders":        v["loaders"],
			"date":           toString(v["date_published"]),
			"files":          files,
		})
	}
	return map[string]any{"ok": true, "items": out}
}

// modpackChoose opens the native picker filtered to .mrpack/.zip. A missing
// window (headless) answers canceled so the sheet never hangs.
func (h *Hub) modpackChoose() any {
	if h.app == nil {
		return map[string]any{"canceled": true}
	}
	d := h.app.Dialog.OpenFile()
	d.SetTitle("Select a modpack (.mrpack)")
	d.AddFilter("Modrinth modpack", "*.mrpack;*.zip")
	d.CanChooseDirectories(false)
	d.CanChooseFiles(true)
	if h.win != nil {
		d.AttachToWindow(h.win)
	}
	picked, err := d.PromptForSingleSelection()
	if err != nil || picked == "" {
		return map[string]any{"canceled": true}
	}
	return map[string]any{"canceled": false, "path": picked}
}
