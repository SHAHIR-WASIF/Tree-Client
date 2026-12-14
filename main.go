// Tree Client — Go + Wails 3 build.
//
// The renderer, its CSS and the whole window chrome are the Electron originals,
// byte-identical. What changed is underneath: the ipcMain handlers are one Wails
// service (internal/hub), the .NET engine is Go (internal/mc, internal/jre), and
// the page is served from the embedded frontend instead of a file:// origin.
package main

import (
	"embed"
	"net/http"
	"os"
	"path/filepath"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"treeclient/internal/hub"
	"treeclient/internal/inst"
	"treeclient/internal/theme"
	"treeclient/internal/updater"
	"treeclient/internal/util"
)

// wails uses Go's embed to carry the frontend into the exe.
//
//go:embed all:frontend/dist
var assets embed.FS

// trayIcon is the same 256px icon the Electron tray used.
//
//go:embed assets/icon.png
var trayIcon []byte

const appTitle = "Tree Client"

func main() {
	// Second stage of an update: this process exists only to swap the files and
	// restart the launcher. It answers before Wails, the single-instance lock
	// or any window exists, so it never flashes on screen.
	if apply, jobPath := updater.IsApplyInvocation(os.Args[1:]); apply {
		os.Exit(updater.RunApplyJob(jobPath))
	}

	userData := userDataDir()
	// A killed update leaves .part/.new files behind; clear them unless a swap
	// is still in flight.
	updater.CleanStale(filepath.Join(userData, "updates"))
	migrateLegacyData(userData)

	cfg := readConfig(userData)
	store := inst.New(dataRoot(cfg))
	h := hub.New(store, userData, assetsDir())

	var win *application.WebviewWindow

	r, g, b := theme.RGB(theme.CanvasColor(themeColour(cfg)))
	app := application.New(application.Options{
		Name:        appTitle,
		Description: "Minecraft launcher",
		Icon:        trayIcon,
		Services: []application.Service{
			application.NewService(h),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
			// Screenshots are served from the same origin the page already
			// trusts, on the path ws-bridge.js rewrites tcshot:// URLs to.
			Middleware: func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if h.ServeShot(w, req) {
						return
					}
					next.ServeHTTP(w, req)
				})
			},
		},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: "com.treeclient.launcher",
			OnSecondInstanceLaunch: func(application.SecondInstanceData) {
				if win != nil {
					h.ShowWindow()
				}
			},
		},
	})

	win = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            appTitle,
		Width:            1320,
		Height:           860,
		MinWidth:         860,
		MinHeight:        600,
		Frameless:        true,
		BackgroundColour: application.NewRGB(r, g, b),
		URL:              "/",
		// No browser chrome may leak through the window: the webview's own
		// right-click menu (and its DevTools) stay off, so the page is the
		// whole product. ws-bridge.js kills the JS-side menu too.
		DefaultContextMenuDisabled: true,
		DevToolsEnabled:            false,
	})
	h.Attach(app, win)

	// The custom titlebar listens for app:win-state; native maximize gestures
	// have to report through the same channel the buttons do.
	win.OnWindowEvent(events.Common.WindowMaximise, func(*application.WindowEvent) { h.WinState(true) })
	win.OnWindowEvent(events.Common.WindowUnMaximise, func(*application.WindowEvent) { h.WinState(false) })
	// Focus clears the taskbar flash the launch-complete handler set.
	win.OnWindowEvent(events.Common.WindowFocus, func(*application.WindowEvent) { win.Flash(false) })
	// Native close (Alt+F4, taskbar) follows the same rule as the X button:
	// with a tray icon and background mode on, hide instead of quitting.
	win.OnWindowEvent(events.Common.WindowClosing, func(e *application.WindowEvent) {
		if h.Quitting() {
			return
		}
		if h.HideOnClose() {
			win.Hide()
			e.Cancel()
		}
	})

	tray := app.SystemTray.New()
	tray.SetTooltip(appTitle)
	if len(trayIcon) > 0 {
		tray.SetIcon(trayIcon)
	}
	menu := application.NewMenu()
	menu.Add("Open Tree Client").OnClick(func(*application.Context) { h.ShowWindow() })
	menu.AddSeparator()
	menu.Add("Quit Tree Client").OnClick(func(*application.Context) { h.Quit() })
	tray.SetMenu(menu)
	tray.OnClick(func() { h.ShowWindow() })
	h.SetTrayReady(true)

	h.Startup()

	// Prove to a waiting update helper that this build got as far as a window.
	// With no update in flight this file is written and ignored.
	updater.WriteHealth(filepath.Join(userData, "updates"))

	if err := app.Run(); err != nil {
		os.Exit(1)
	}
}

/* ---------------------------------- paths ---------------------------------- */

// userDataDir is Electron's app.getPath('userData'): %APPDATA%\tree-client,
// which is where session.json, accounts.json, config.json and social/ live.
func userDataDir() string {
	if base := os.Getenv("APPDATA"); base != "" {
		return filepath.Join(base, "tree-client")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".tree-client")
}

// migrateLegacyData finishes the rename an older build did at first launch:
// an existing leafclient/wcclient profile becomes tree-client.
func migrateLegacyData(userData string) {
	if util.FileExists(userData) {
		return
	}
	base := filepath.Dir(userData)
	for _, old := range []string{"leafclient", "wcclient"} {
		src := filepath.Join(base, old)
		if !util.FileExists(src) {
			continue
		}
		_ = os.Rename(src, userData)
		return
	}
}

func readConfig(userData string) map[string]any {
	var cfg map[string]any
	if util.ReadJSON(filepath.Join(userData, "config.json"), &cfg) && cfg != nil {
		return cfg
	}
	return map[string]any{}
}

// dataRoot is the configured game-files folder when it is absolute, else the
// default Electron used: %APPDATA%\treeclient.
func dataRoot(cfg map[string]any) string {
	if v, ok := cfg["dataRoot"].(string); ok && v != "" && filepath.IsAbs(v) {
		return v
	}
	return filepath.Join(os.Getenv("APPDATA"), "treeclient")
}

func themeColour(cfg map[string]any) string {
	if v, ok := cfg["themeColor"].(string); ok {
		return v
	}
	return ""
}

// assetsDir is the folder shipped beside the exe (fonts, icon, Tree.Client.jar).
// A dev run from the repo root falls back to ./assets.
func assetsDir() string {
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Join(filepath.Dir(exe), "assets")
		if util.FileExists(filepath.Join(dir, "fonts")) || util.FileExists(filepath.Join(dir, "Tree.Client.jar")) {
			return dir
		}
	}
	if wd, err := os.Getwd(); err == nil {
		dir := filepath.Join(wd, "assets")
		if util.FileExists(dir) {
			return dir
		}
	}
	return ""
}
