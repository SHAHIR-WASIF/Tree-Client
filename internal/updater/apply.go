package updater

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"treeclient/internal/util"
)

// Job is the hand-off between the running launcher and the copy of itself that
// performs the swap. It is written as JSON because every path in it can contain
// spaces, and an argv line would be one quoting bug away from replacing the
// wrong file.
type Job struct {
	ParentPID int    `json:"parentPid"`
	Exe       string `json:"exe"`
	Staged    string `json:"staged"`
	Backup    string `json:"backup"`
	Health    string `json:"health"`
	Log       string `json:"log"`
	Version   string `json:"version"`
	// Bundle is an optional zip holding the new contents of the assets folder.
	// AssetsDir is where it gets unpacked (the install folder's assets\).
	Bundle    string `json:"bundle,omitempty"`
	AssetsDir string `json:"assetsDir,omitempty"`
}

// healthWindow is how long the new build has to prove it started. It is generous
// on purpose: a cold start on a slow disk still has to read the frontend out of
// the exe and open the window.
const healthWindow = 60 * time.Second

// IsApplyInvocation reports whether this process exists only to perform a swap.
// main answers it before Wails, the single-instance lock or any window is
// created, so the helper is invisible: no splash, no taskbar entry.
func IsApplyInvocation(args []string) (bool, string) {
	for i, a := range args {
		if a == "--apply-update" && i+1 < len(args) {
			return true, args[i+1]
		}
	}
	return false, ""
}

// WriteHealth is the "I booted" marker the helper waits for. It is written by
// the launcher itself as soon as its window and services exist, which is the
// first moment the new binary can be called working.
func WriteHealth(dir string) {
	if dir == "" {
		return
	}
	_ = util.WriteFileAtomic(filepath.Join(dir, "healthy"), []byte(time.Now().UTC().Format(time.RFC3339)))
}

// RunApplyJob performs the swap and returns a process exit code.
//
// Order matters. The new exe is copied next to the target first, so the window
// in which the install folder has no working TreeClient.exe is two renames long
// instead of a full file copy.
func RunApplyJob(jobPath string) (code int) {
	var job Job
	if !util.ReadJSON(jobPath, &job) {
		return 2
	}
	log := &jobLog{path: job.Log}
	defer log.close()
	// Whatever happens below, the user must never be left staring at a closed
	// launcher with nothing running: on any failure that did not already
	// relaunch the previous build, put the on-disk build back under its real
	// name and start it. (The parent has already exited by design.)
	relaunched := false
	defer func() {
		if code == 0 || relaunched {
			return
		}
		ensureExeInPlace(job, log)
		relaunchExe(job, log)
	}()
	if job.Exe == "" || job.Staged == "" || job.Backup == "" {
		log.f("job is incomplete — refusing to touch anything")
		return 3
	}
	log.f("applying %s", job.Version)
	log.f("waiting for pid %d to exit", job.ParentPID)
	waitForProcess(job.ParentPID, 180*time.Second)
	if job.ParentPID > 0 && processAlive(job.ParentPID) {
		// The old build never quit (tray mode, a stuck shutdown). Touching
		// the install folder now would race a live launcher - stand down
		// and let the next launch try again.
		log.f("pid %d is still running - leaving everything untouched", job.ParentPID)
		return 17
	}

	if !util.FileExists(job.Staged) {
		log.f("staged file is gone: %s", job.Staged)
		return 4
	}
	if Sum(job.Staged) == "" {
		log.f("staged file cannot be read: %s", job.Staged)
		return 5
	}

	// The assets bundle is unpacked beside the exe first. Doing it before the
	// swap means a bad archive stops the update while both the old launcher and
	// the old assets folder are still exactly where they were.
	assetsNew := ""
	if job.Bundle != "" && job.AssetsDir != "" {
		if !util.FileExists(job.Bundle) {
			log.f("bundled assets are missing: %s", job.Bundle)
			return 12
		}
		assetsNew = job.AssetsDir + ".new"
		_ = os.RemoveAll(assetsNew)
		if err := os.MkdirAll(assetsNew, 0o755); err != nil {
			log.f("cannot prepare %s: %v", assetsNew, err)
			return 13
		}
		if err := extractZip(job.Bundle, assetsNew); err != nil {
			log.f("bundled assets did not unpack: %v", err)
			_ = os.RemoveAll(assetsNew)
			return 14
		}
		log.f("assets bundle unpacked")
	}

	newPath := job.Exe + ".new"
	_ = os.Remove(newPath)
	if err := copyFile(job.Staged, newPath); err != nil {
		log.f("cannot stage the new exe beside the old one: %v", err)
		_ = os.Remove(newPath)
		return 6
	}
	if err := os.Remove(job.Backup); err != nil && !os.IsNotExist(err) {
		log.f("old backup could not be cleared (%v) — continuing", err)
	}
	if err := renameRetry(job.Exe, job.Backup, 25); err != nil {
		log.f("cannot move the running exe aside: %v", err)
		_ = os.Remove(newPath)
		return 7
	}
	if err := renameRetry(newPath, job.Exe, 25); err != nil {
		log.f("cannot place the new exe: %v", err)
		_ = renameRetry(job.Backup, job.Exe, 25)
		_ = os.Remove(newPath)
		return 8
	}

	_ = os.Remove(job.Health)

	// Folder swap: the new assets take the old folder's name, and the old folder
	// is kept as .bak until the new build proves it boots.
	assetsBak := job.AssetsDir + ".bak"
	if assetsNew != "" {
		_ = os.RemoveAll(assetsBak)
		if util.FileExists(job.AssetsDir) {
			if err := renameRetry(job.AssetsDir, assetsBak, 25); err != nil {
				log.f("cannot move the old assets aside: %v", err)
				restoreExe(job, log)
				_ = os.RemoveAll(assetsNew)
				return 15
			}
		}
		if err := renameRetry(assetsNew, job.AssetsDir, 25); err != nil {
			log.f("cannot place the new assets: %v", err)
			if util.FileExists(assetsBak) {
				_ = os.Rename(assetsBak, job.AssetsDir)
			}
			restoreExe(job, log)
			_ = os.RemoveAll(assetsNew)
			return 16
		}
		log.f("assets folder replaced")
	}

	cmd, err := detachedCommand(job.Exe)
	if err != nil {
		log.f("cannot build the restart command: %v", err)
		relaunched = rollback(job, log)
		return 9
	}
	cmd.Dir = filepath.Dir(job.Exe)
	if err := cmd.Start(); err != nil {
		log.f("the new build will not start: %v", err)
		relaunched = rollback(job, log)
		return 10
	}

	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()

	deadline := time.Now().Add(healthWindow)
	for {
		if util.FileExists(job.Health) {
			log.f("%s reported healthy", job.Version)
			finish(job, log, true)
			return 0
		}
		select {
		case <-exited:
			log.f("the new build exited before it was healthy — rolling back")
			relaunched = rollback(job, log)
			return 11
		case <-time.After(250 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			// Still running but slow: leave the backup in place so a manual
			// recovery is one rename away, and stop holding the folder open.
			log.f("no health marker after %s, but the process is alive — keeping %s as a fallback", healthWindow, job.Backup)
			_ = os.Remove(job.Staged)
			removeStagedRecord(job)
			removeJobFiles(job)
			return 0
		}
	}
}

// renameRetry retries a rename while an antivirus scanner or a just-exited
// process still holds the file. Right after the old launcher exits its
// handles drain over a second or two; treating the first ACCESS_DENIED as
// fatal is how updates used to strand users with nothing running.
func renameRetry(src, dst string, tries int) error {
	var err error
	for i := 0; i < tries; i++ {
		if err = os.Rename(src, dst); err == nil {
			return nil
		}
		time.Sleep(400 * time.Millisecond)
	}
	return err
}

// ensureExeInPlace puts the on-disk build back under its real name when a
// failed swap left the folder without one (or with the new file only
// half-placed). No-op when TreeClient.exe already exists.
func ensureExeInPlace(job Job, log *jobLog) {
	if job.Exe == "" || util.FileExists(job.Exe) {
		return
	}
	if util.FileExists(job.Backup) {
		if err := renameRetry(job.Backup, job.Exe, 25); err != nil {
			log.f("could not restore the previous build: %v - it is still at %s", err, job.Backup)
		}
	}
}

// relaunchExe starts whatever build is currently on disk at job.Exe. It
// refuses while the parent is still alive: a second copy would only bounce
// off the single-instance lock and confuse the health watch.
func relaunchExe(job Job, log *jobLog) bool {
	if job.Exe == "" || !util.FileExists(job.Exe) {
		return false
	}
	if job.ParentPID > 0 && processAlive(job.ParentPID) {
		return false
	}
	cmd, err := detachedCommand(job.Exe)
	if err != nil {
		log.f("cannot build the restart command: %v", err)
		return false
	}
	cmd.Dir = filepath.Dir(job.Exe)
	if err := cmd.Start(); err != nil {
		log.f("could not restart the launcher: %v", err)
		return false
	}
	_ = cmd.Process.Release()
	return true
}

// removeStagedRecord clears staged.json and the now-empty version folder, so
// a finished (or rolled-back) update leaves nothing behind to re-apply.
func removeStagedRecord(job Job) {
	_ = os.Remove(filepath.Join(filepath.Dir(job.Log), "staged.json"))
	if job.Staged != "" {
		_ = os.Remove(filepath.Dir(job.Staged))
	}
}

// rollback puts the previous exe and the previous assets folder back, then
// restarts the old build.
func rollback(job Job, log *jobLog) bool {
	restoreExe(job, log)
	if job.AssetsDir != "" {
		bak := job.AssetsDir + ".bak"
		_ = os.RemoveAll(job.AssetsDir + ".new")
		if util.FileExists(bak) {
			_ = os.RemoveAll(job.AssetsDir)
			if err := renameRetry(bak, job.AssetsDir, 25); err != nil {
				log.f("assets rollback failed: %v - %s still holds them", err, bak)
			} else {
				log.f("previous assets folder restored")
			}
		}
	}
	log.f("rolled back to the previous build")
	launched := relaunchExe(job, log)
	_ = os.Remove(job.Staged)
	if job.Bundle != "" {
		_ = os.Remove(job.Bundle)
	}
	removeStagedRecord(job)
	removeJobFiles(job)
	return launched
}

// restoreExe undoes the exe swap without restarting anything. The assets step
// needs exactly this: if the folder swap fails, the old launcher has to be back
// in place before this process exits.
func restoreExe(job Job, log *jobLog) {
	_ = os.Remove(job.Exe)
	if err := renameRetry(job.Backup, job.Exe, 25); err != nil {
		log.f("ROLLBACK FAILED: %v - %s still holds the old build", err, job.Backup)
	}
}

// finish clears everything an applied update leaves behind.
func finish(job Job, log *jobLog, dropBackup bool) {
	if dropBackup {
		_ = os.Remove(job.Backup)
		if job.AssetsDir != "" {
			_ = os.RemoveAll(job.AssetsDir + ".bak")
			_ = os.RemoveAll(job.AssetsDir + ".new")
		}
	}
	_ = os.Remove(job.Staged)
	if job.Bundle != "" {
		_ = os.Remove(job.Bundle)
	}
	removeStagedRecord(job)
	removeJobFiles(job)
	log.f("done")
}

func removeJobFiles(job Job) {
	_ = os.Remove(job.Health)
	_ = os.Remove(filepath.Join(filepath.Dir(job.Log), "job.json"))
}

/* --------------------------------- helpers --------------------------------- */

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// extractZip unpacks a verified assets zip into dir, confining every entry to
// dir. Names that would climb out of the folder are refused rather than
// followed, so a malformed archive can never write elsewhere on the machine.
func extractZip(zipPath, dir string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer r.Close()
	root := filepath.Clean(dir)
	for _, entry := range r.File {
		name := filepath.Clean(filepath.FromSlash(entry.Name))
		if name == "." || name == string(filepath.Separator) {
			continue
		}
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			return fmt.Errorf("archive entry %q escapes the assets folder", entry.Name)
		}
		target := filepath.Join(root, name)
		if target != root && !strings.HasPrefix(target, root+string(filepath.Separator)) {
			return fmt.Errorf("archive entry %q escapes the assets folder", entry.Name)
		}
		if entry.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		in, err := entry.Open()
		if err != nil {
			return err
		}
		out, err := os.Create(target)
		if err != nil {
			in.Close()
			return err
		}
		_, cerr := io.Copy(out, in)
		if cerr == nil {
			cerr = out.Sync()
		}
		out.Close()
		in.Close()
		if cerr != nil {
			return cerr
		}
	}
	return nil
}

// jobLog appends to the update log. Every branch that can fail logs here, so a
// failed update is diagnosable from disk instead of from a missing window.
type jobLog struct{ path string }

func (l *jobLog) f(format string, args ...any) {
	if l.path == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(l.path), 0o755)
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "%s  %s\n", time.Now().UTC().Format(time.RFC3339), fmt.Sprintf(format, args...))
}

func (l *jobLog) close() {}
