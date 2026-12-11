//go:build !bindings

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMacUpdaterScriptReplacesBundleInPlace(t *testing.T) {
	oldBundle := "/Applications/WeKnora-Plus Lite.app"
	newBundle := "/Volumes/WeKnora/WeKnora-Plus Lite.app"
	script := macUpdaterScript(oldBundle, newBundle, "/Volumes/WeKnora")

	for _, want := range []string{
		`OLD=` + shellSingleQuote(oldBundle),
		`NEW=` + shellSingleQuote(newBundle),
		`MOUNT=` + shellSingleQuote("/Volumes/WeKnora"),
		`STAGING="$OLD.new"`,
		`BACKUP="$OLD.bak"`,
		`SRC="$OLD"`,
		`swap() {`,
		`if [ -d "$BACKUP" ] && [ ! -d "$OLD" ]; then`,
		`mv "$STAGING" "$OLD"`,
		`cp "$SAVED" "$OLD/Contents/Resources/.env"`,
		`hdiutil detach "$MOUNT" -force`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("script is missing %q:\n%s", want, script)
		}
	}

	// A regression here once deleted the bundle's parent directory
	// (/Applications) instead of the bundle itself, and an rm-then-copy
	// swap left no app behind when the copy failed.
	if strings.Contains(script, `rm -rf "/Applications"`) {
		t.Fatal("script deletes the bundle's parent directory")
	}
	if strings.Contains(script, `rm -rf "$OLD"`) {
		t.Fatal("script deletes the live bundle instead of swapping by rename")
	}
	if strings.Contains(script, "DEST") {
		t.Fatal("script reintroduced the parent-directory DEST variable")
	}

	if bash, err := exec.LookPath("bash"); err == nil {
		cmd := exec.Command(bash, "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("generated script fails bash -n: %v\n%s", err, out)
		}
	}
}

// updaterFixture builds a temporary install layout and shims the macOS
// commands the updater script calls.
type updaterFixture struct {
	root, apps, mount, shimDir    string
	oldBundle, newBundle, sibling string
}

func newUpdaterFixture(t *testing.T) *updaterFixture {
	t.Helper()
	f := &updaterFixture{
		root:  t.TempDir(),
		apps:  "",
		mount: "",
	}
	f.apps = filepath.Join(f.root, "Applications")
	f.mount = filepath.Join(f.root, "WeKnoraUpdateMount")
	f.shimDir = filepath.Join(f.root, "bin")
	f.oldBundle = filepath.Join(f.apps, "WeKnora-Plus Lite.app")
	f.newBundle = filepath.Join(f.mount, "WeKnora-Plus Lite.app")
	f.sibling = filepath.Join(f.apps, "Neighbour.app")

	writeFile := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(filepath.Join(f.oldBundle, "Contents", "Resources", ".env"), "SYSTEM_AES_KEY=custom\n")
	writeFile(filepath.Join(f.oldBundle, "Contents", "MacOS", "old-marker"), "")
	writeFile(filepath.Join(f.newBundle, "Contents", "Resources", ".env"), "SYSTEM_AES_KEY=\n")
	writeFile(filepath.Join(f.newBundle, "Contents", "MacOS", "new-marker"), "")
	writeFile(filepath.Join(f.sibling, "keep"), "sibling\n")

	for _, name := range []string{"hdiutil", "open", "osascript"} {
		writeFile(filepath.Join(f.shimDir, name), "#!/bin/bash\nexit 0\n")
		if err := os.Chmod(filepath.Join(f.shimDir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *updaterFixture) run(t *testing.T, newBundle string) error {
	t.Helper()
	scriptPath := filepath.Join(f.root, "weknora_update.sh")
	if err := os.WriteFile(scriptPath, []byte(macUpdaterScript(f.oldBundle, newBundle, f.mount)), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", scriptPath)
	cmd.Env = append(os.Environ(), "PATH="+f.shimDir+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Logf("updater script exited with %v:\n%s", err, out)
	}
	return err
}

// TestMacUpdaterScriptSwapPreservesEnvAndSiblings executes the generated
// script against a temporary fixture tree and asserts the swap replaces only
// the app bundle.
func TestMacUpdaterScriptSwapPreservesEnvAndSiblings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the updater script only runs on macOS")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}

	f := newUpdaterFixture(t)
	if err := f.run(t, f.newBundle); err != nil {
		t.Fatalf("updater script failed on the success path: %v", err)
	}

	env, err := os.ReadFile(filepath.Join(f.oldBundle, "Contents", "Resources", ".env"))
	if err != nil {
		t.Fatalf("updated bundle missing .env: %v", err)
	}
	if string(env) != "SYSTEM_AES_KEY=custom\n" {
		t.Fatalf(".env was not preserved, got %q", env)
	}
	if _, err := os.Stat(filepath.Join(f.oldBundle, "Contents", "MacOS", "new-marker")); err != nil {
		t.Fatalf("bundle was not replaced with the new version: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.sibling, "keep")); err != nil {
		t.Fatalf("sibling in the parent directory was deleted: %v", err)
	}
}

// TestMacUpdaterScriptResumesInterruptedSwap covers a retry after an earlier
// attempt moved the old bundle aside but could not finish: the resume must
// finish the swap without deleting the backup that holds the only old app.
func TestMacUpdaterScriptResumesInterruptedSwap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the updater script only runs on macOS")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}

	f := newUpdaterFixture(t)
	backup := f.oldBundle + ".bak"
	if err := os.Rename(f.oldBundle, backup); err != nil {
		t.Fatal(err)
	}

	if err := f.run(t, f.newBundle); err != nil {
		t.Fatalf("resume run failed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(f.oldBundle, "Contents", "MacOS", "new-marker")); err != nil {
		t.Fatalf("resume did not complete the swap: %v", err)
	}
	if _, err := os.Stat(backup); err == nil {
		t.Fatal("backup should be cleaned up after a successful swap")
	}
	env, err := os.ReadFile(filepath.Join(f.oldBundle, "Contents", "Resources", ".env"))
	if err != nil || string(env) != "SYSTEM_AES_KEY=custom\n" {
		t.Fatalf(".env must be carried over from the backed-up bundle, got %q (err %v)", env, err)
	}
	if _, err := os.Stat(filepath.Join(f.sibling, "keep")); err != nil {
		t.Fatalf("sibling in the parent directory was deleted: %v", err)
	}
}

// TestMacUpdaterScriptKeepsOldBundleWhenStagingFails covers the failure
// window: when the new bundle cannot be staged (unreadable mount, disk
// full), the old app must stay in place instead of being deleted first.
func TestMacUpdaterScriptKeepsOldBundleWhenStagingFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the updater script only runs on macOS")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}

	f := newUpdaterFixture(t)
	missing := filepath.Join(f.root, "missing-mount", "WeKnora-Plus Lite.app")
	if err := f.run(t, missing); err == nil {
		t.Fatal("script must report failure when the new bundle cannot be staged")
	}

	if _, err := os.Stat(filepath.Join(f.oldBundle, "Contents", "MacOS", "old-marker")); err != nil {
		t.Fatalf("old bundle was removed by a failed update: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.oldBundle, "Contents", "MacOS", "new-marker")); err == nil {
		t.Fatal("failed update still replaced the bundle")
	}
	env, err := os.ReadFile(filepath.Join(f.oldBundle, "Contents", "Resources", ".env"))
	if err != nil || string(env) != "SYSTEM_AES_KEY=custom\n" {
		t.Fatalf("old .env must survive a failed update, got %q (err %v)", env, err)
	}
	if _, err := os.Stat(filepath.Join(f.sibling, "keep")); err != nil {
		t.Fatalf("sibling in the parent directory was deleted: %v", err)
	}
}

// TestMacUpdaterScriptQuotesHostilePaths runs the update against paths with
// shell metacharacters and asserts they stay literal: no command substitution
// runs, the swap still completes and the user .env survives.
func TestMacUpdaterScriptQuotesHostilePaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the updater script only runs on macOS")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}

	root := t.TempDir()
	apps := filepath.Join(root, "Applications")
	mount := filepath.Join(root, "mnt $HOME `id`")
	oldBundle := filepath.Join(apps, "We'ird $(touch PWNED) `touch PWNED2` \"q\".app")
	newBundle := filepath.Join(mount, "We'ird $(touch PWNED) `touch PWNED2` \"q\".app")
	decoy := filepath.Join(root, "decoy")

	writeFile := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(filepath.Join(oldBundle, "Contents", "Resources", ".env"), "SYSTEM_AES_KEY=custom\n")
	writeFile(filepath.Join(oldBundle, "Contents", "MacOS", "old-marker"), "")
	writeFile(filepath.Join(newBundle, "Contents", "MacOS", "new-marker"), "")
	writeFile(filepath.Join(decoy, "keep"), "")

	shimDir := filepath.Join(root, "bin")
	for _, name := range []string{"hdiutil", "open", "osascript"} {
		writeFile(filepath.Join(shimDir, name), "#!/bin/bash\nexit 0\n")
		if err := os.Chmod(filepath.Join(shimDir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	script := macUpdaterScript(oldBundle, newBundle, mount)
	if bash, err := exec.LookPath("bash"); err == nil {
		cmd := exec.Command(bash, "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hostile-path script fails bash -n: %v\n%s", err, out)
		}
	}
	scriptPath := filepath.Join(root, "weknora_update.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", scriptPath)
	cmd.Dir = decoy
	cmd.Env = append(os.Environ(), "PATH="+shimDir+":"+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("hostile-path update failed: %v\n%s", err, out)
	}

	if _, err := os.Stat(filepath.Join(oldBundle, "Contents", "MacOS", "new-marker")); err != nil {
		t.Fatalf("swap did not complete with hostile paths: %v", err)
	}
	env, err := os.ReadFile(filepath.Join(oldBundle, "Contents", "Resources", ".env"))
	if err != nil || string(env) != "SYSTEM_AES_KEY=custom\n" {
		t.Fatalf(".env must survive hostile paths, got %q (err %v)", env, err)
	}
	for _, injected := range []string{"PWNED", "PWNED2"} {
		if _, err := os.Stat(filepath.Join(decoy, injected)); err == nil {
			t.Fatalf("shell metacharacters in the path executed a command (%s)", injected)
		}
	}
}
