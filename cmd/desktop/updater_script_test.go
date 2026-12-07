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
		`OLD="` + oldBundle + `"`,
		`NEW="` + newBundle + `"`,
		`rm -rf "$OLD" && cp -a "$NEW" "$OLD"`,
		`cp "$SAVED" "$OLD/Contents/Resources/.env"`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("script is missing %q:\n%s", want, script)
		}
	}

	// A regression here once deleted the bundle's parent directory
	// (/Applications) instead of the bundle itself.
	if strings.Contains(script, `rm -rf "/Applications"`) {
		t.Fatal("script deletes the bundle's parent directory")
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

// TestMacUpdaterScriptSwapPreservesEnvAndSiblings executes the generated
// script against a temporary fixture tree (with hdiutil/open/osascript
// shimmed out) and asserts the swap replaces only the app bundle.
func TestMacUpdaterScriptSwapPreservesEnvAndSiblings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the updater script only runs on macOS")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}

	root := t.TempDir()
	apps := filepath.Join(root, "Applications")
	mount := filepath.Join(root, "WeKnoraUpdateMount")
	oldBundle := filepath.Join(apps, "WeKnora-Plus Lite.app")
	newBundle := filepath.Join(mount, "WeKnora-Plus Lite.app")
	sibling := filepath.Join(apps, "Neighbour.app")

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
	writeFile(filepath.Join(newBundle, "Contents", "Resources", ".env"), "SYSTEM_AES_KEY=\n")
	writeFile(filepath.Join(newBundle, "Contents", "MacOS", "new-marker"), "")
	writeFile(filepath.Join(sibling, "keep"), "sibling\n")

	// Shims so the script never touches real disks or apps.
	shimDir := filepath.Join(root, "bin")
	for _, name := range []string{"hdiutil", "open", "osascript"} {
		writeFile(filepath.Join(shimDir, name), "#!/bin/bash\nexit 0\n")
		if err := os.Chmod(filepath.Join(shimDir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	scriptPath := filepath.Join(root, "weknora_update.sh")
	if err := os.WriteFile(scriptPath, []byte(macUpdaterScript(oldBundle, newBundle, mount)), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, scriptPath)
	cmd.Env = append(os.Environ(), "PATH="+shimDir+":"+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("updater script failed: %v\n%s", err, out)
	}

	env, err := os.ReadFile(filepath.Join(oldBundle, "Contents", "Resources", ".env"))
	if err != nil {
		t.Fatalf("updated bundle missing .env: %v", err)
	}
	if string(env) != "SYSTEM_AES_KEY=custom\n" {
		t.Fatalf(".env was not preserved, got %q", env)
	}
	if _, err := os.Stat(filepath.Join(oldBundle, "Contents", "MacOS", "new-marker")); err != nil {
		t.Fatalf("bundle was not replaced with the new version: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sibling, "keep")); err != nil {
		t.Fatalf("sibling in the parent directory was deleted: %v", err)
	}
}
