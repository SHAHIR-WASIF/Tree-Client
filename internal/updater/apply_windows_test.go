//go:build windows

package updater

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"treeclient/internal/util"
)

// The swap is the only destructive step in the updater, so it is tested on real
// files: a staged "exe" that Windows refuses to start must put the previous
// build back, leave no .new behind, and say so in the log. Nothing is launched
// here — the fake binaries cannot execute, which is exactly the failure the
// rollback path exists for.
func TestApplyJobRollsBackWhenNewExeIsNotRunnable(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "TreeClient.exe")
	if err := os.WriteFile(exe, []byte("old build"), 0o644); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(dir, "staged.exe")
	if err := os.WriteFile(staged, []byte("new build, not a real image"), 0o644); err != nil {
		t.Fatal(err)
	}
	job := Job{
		ParentPID: 0, // already gone: the helper must not wait
		Exe:       exe,
		Staged:    staged,
		Backup:    exe + ".bak",
		Health:    filepath.Join(dir, "healthy"),
		Log:       filepath.Join(dir, "apply.log"),
		Version:   "9.9.9",
	}
	jobPath := filepath.Join(dir, "job.json")
	if err := util.WriteJSON(jobPath, job); err != nil {
		t.Fatal(err)
	}

	code := RunApplyJob(jobPath)
	if code == 0 {
		t.Fatalf("an unrunnable staged exe was reported as applied")
	}

	got, err := os.ReadFile(exe)
	if err != nil {
		t.Fatalf("the previous build is gone: %v", err)
	}
	if string(got) != "old build" {
		t.Fatalf("exe content = %q, want the previous build", got)
	}
	if _, err := os.Stat(job.Backup); err == nil {
		t.Fatalf("the backup was left behind after a rollback")
	}
	if _, err := os.Stat(exe + ".new"); err == nil {
		t.Fatalf("a .new file was left next to the exe")
	}
	logBytes, err := os.ReadFile(job.Log)
	if err != nil {
		t.Fatalf("no apply log was written: %v", err)
	}
	if !strings.Contains(strings.ToLower(string(logBytes)), "roll") {
		t.Fatalf("the log does not mention the rollback:\n%s", logBytes)
	}
}

// A job that names no target must not touch the filesystem at all.
func TestApplyJobRejectsIncompleteJob(t *testing.T) {
	dir := t.TempDir()
	jobPath := filepath.Join(dir, "job.json")
	if err := util.WriteJSON(jobPath, Job{Version: "9.9.9", Log: filepath.Join(dir, "apply.log")}); err != nil {
		t.Fatal(err)
	}
	if code := RunApplyJob(jobPath); code == 0 {
		t.Fatalf("an incomplete job was accepted")
	}
}
