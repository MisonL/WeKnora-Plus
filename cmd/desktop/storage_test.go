//go:build !bindings

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDesktopWritableDataRootDarwinRequiresBundle(t *testing.T) {
	if _, _, ok := desktopWritableDataRoot("darwin", "/usr/local/bin/weknora", ""); ok {
		t.Fatal("non-bundle darwin executable must keep the existing relative data path")
	}
	execPath := "/Applications/WeKnora-Plus Lite.app/Contents/MacOS/WeKnora-Plus Lite"
	root, legacy, ok := desktopWritableDataRoot("darwin", execPath, "")
	if !ok {
		t.Fatal("expected a writable data root for a .app bundle")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	wantRoot := filepath.Join(home, "Library", "Application Support", "WeKnora-Plus Lite")
	if root != wantRoot {
		t.Fatalf("root = %q, want %q", root, wantRoot)
	}
	wantLegacy := filepath.Join("/Applications/WeKnora-Plus Lite.app", "Contents", "Resources")
	if legacy != wantLegacy {
		t.Fatalf("legacy = %q, want %q", legacy, wantLegacy)
	}
}

func TestDesktopWritableDataRootWindowsUsesLocalAppData(t *testing.T) {
	execPath := "C:/Program Files/WeKnora-Plus/WeKnora-Plus Lite/app.exe"
	localAppData := "C:/Users/me/AppData/Local"
	root, legacy, ok := desktopWritableDataRoot("windows", execPath, localAppData)
	if !ok {
		t.Fatal("windows must relocate data out of the install directory")
	}
	wantRoot := filepath.Join(localAppData, "WeKnora-Plus", "WeKnora-Plus Lite")
	if root != wantRoot {
		t.Fatalf("root = %q, want %q", root, wantRoot)
	}
	wantLegacy := filepath.Dir(execPath)
	if legacy != wantLegacy {
		t.Fatalf("legacy = %q, want %q", legacy, wantLegacy)
	}

	// Without LOCALAPPDATA the helper falls back to the user config dir.
	root2, _, ok2 := desktopWritableDataRoot("windows", execPath, "")
	if !ok2 || root2 == "" {
		t.Fatal("expected the user config dir fallback")
	}
}

func TestDesktopWritableDataRootKeepsDefaultsElsewhere(t *testing.T) {
	if _, _, ok := desktopWritableDataRoot("linux", "/usr/bin/weknora", ""); ok {
		t.Fatal("linux keeps the default relative data path")
	}
}

func TestDesktopLegacyFilesDirsWindowsUsesInstallDir(t *testing.T) {
	execPath := "C:/Program Files/WeKnora-Plus/WeKnora-Plus Lite/app.exe"
	dirs := desktopLegacyFilesDirs("windows", execPath, "./data/files")
	want := filepath.Join("C:/Program Files/WeKnora-Plus/WeKnora-Plus Lite", "data", "files")
	if len(dirs) != 1 || dirs[0] != want {
		t.Fatalf("dirs = %v, want [%q]", dirs, want)
	}

	// A custom relative value was resolved against the install dir too.
	dirs = desktopLegacyFilesDirs("windows", execPath, "myfiles")
	want = filepath.Join("C:/Program Files/WeKnora-Plus/WeKnora-Plus Lite", "myfiles")
	if len(dirs) != 1 || dirs[0] != want {
		t.Fatalf("dirs = %v, want [%q]", dirs, want)
	}
}

func TestDesktopLegacyFilesDirsDarwinUsesAppSupport(t *testing.T) {
	execPath := "/Applications/WeKnora-Plus Lite.app/Contents/MacOS/WeKnora-Plus Lite"
	dirs := desktopLegacyFilesDirs("darwin", execPath, "./data/files")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, "Library", "Application Support", "WeKnora-Plus Lite", "data", "files")
	if len(dirs) != 1 || dirs[0] != want {
		t.Fatalf("dirs = %v, want [%q]", dirs, want)
	}
}

func TestDesktopLegacyFilesDirsNonWindowsUsesAppSupport(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, "Library", "Application Support", "WeKnora-Plus Lite", "data", "files")
	for _, goos := range []string{"darwin", "linux"} {
		dirs := desktopLegacyFilesDirs(goos, "/usr/bin/weknora", "./data/files")
		if len(dirs) != 1 || dirs[0] != want {
			t.Fatalf("%s dirs = %v, want [%q]", goos, dirs, want)
		}
	}
}

func TestCopyMigrationTreeIsAtomic(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "legacy")
	dst := filepath.Join(root, "target")
	if err := os.MkdirAll(filepath.Join(src, "1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "1", "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := copyMigrationTree(src, dst); err != nil {
		t.Fatalf("copy failed: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(dst, "1", "a.txt")); err != nil || string(data) != "a" {
		t.Fatalf("destination incomplete: %q (err %v)", data, err)
	}
	if _, err := os.Stat(dst + ".partial"); err == nil {
		t.Fatal("partial staging directory was left behind")
	}
}

func TestCopyMigrationTreeCleansUpOnFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission-based failure needs a non-root user")
	}
	root := t.TempDir()
	src := filepath.Join(root, "legacy")
	dst := filepath.Join(root, "target")
	if err := os.MkdirAll(filepath.Join(src, "1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "1", "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(src, "1", "blocked.bin")
	if err := os.WriteFile(blocked, []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0o600) })

	if err := copyMigrationTree(src, dst); err == nil {
		t.Fatal("copy must fail when a source file is unreadable")
	}
	if _, err := os.Stat(dst); err == nil {
		t.Fatal("a failed copy must not leave a destination behind")
	}
	if _, err := os.Stat(dst + ".partial"); err == nil {
		t.Fatal("partial staging directory was not cleaned up")
	}
}
