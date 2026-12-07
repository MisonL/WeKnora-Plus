package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsNewerRelease(t *testing.T) {
	cases := []struct {
		latest  string
		current string
		want    bool
	}{
		{"weknora-plus-v0.9.1-r34", "0.9.1", true},
		{"weknora-plus-v0.9.1-r34", "0.9.1-r33", true},
		{"weknora-plus-v0.9.1-r33", "0.9.1-r34", false},
		{"weknora-plus-v0.9.1-r34", "weknora-plus-v0.9.1-r34", false},
		{"v0.9.2", "0.9.1-r34", true},
		{"v0.9.1", "0.9.1-r34", false},
		{"v0.9.1", "v0.9.1", false},
	}
	for _, tc := range cases {
		if got := isNewerRelease(tc.latest, tc.current); got != tc.want {
			t.Errorf("isNewerRelease(%q, %q) = %v, want %v", tc.latest, tc.current, got, tc.want)
		}
	}
}

func TestNormalizeReleaseTagKeepsForkPrefix(t *testing.T) {
	cases := map[string]string{
		"weknora-plus-v0.9.1-r34": "weknora-plus-v0.9.1-r34",
		"v0.9.1":                  "v0.9.1",
		"0.9.1-r34":               "v0.9.1-r34",
	}
	for input, want := range cases {
		if got := normalizeReleaseTag(input); got != want {
			t.Errorf("normalizeReleaseTag(%q) = %q, want %q", input, got, want)
		}
	}
	full := normalizeReleaseTag("weknora-plus-v0.9.1-r34")
	if !isNewerRelease(full, "0.9.1") {
		t.Errorf("API-style fork tag %q should be newer than 0.9.1", full)
	}
}

// Release assets carry .sha256 sidecars whose names also contain the OS and
// arch keywords, and the Lite server / CLI archives match them too; asset
// selection must pick the desktop installer and never any of those.
func TestFindBestAssetSkipsChecksumSidecars(t *testing.T) {
	assets := []githubAsset{
		{
			Name:               "WeKnora-Lite-App_0.9.1-r34_windows_amd64_setup.exe.sha256",
			BrowserDownloadURL: "https://example.invalid/sum",
		},
		{
			Name:               "WeKnora-Lite-App_0.9.1-r34_windows_amd64_setup.exe",
			BrowserDownloadURL: "https://example.invalid/exe",
		},
		{Name: "weknora-cli_0.9.1-r34_windows_amd64.zip", BrowserDownloadURL: "https://example.invalid/cli"},
		{Name: "WeKnora-lite_0.9.1-r34_windows_amd64.tar.gz", BrowserDownloadURL: "https://example.invalid/server"},
	}
	url, name, checksumURL := findBestAsset(assets, "windows", "amd64")
	if name != "WeKnora-Lite-App_0.9.1-r34_windows_amd64_setup.exe" {
		t.Fatalf("picked %q, want the desktop installer asset", name)
	}
	if url != "https://example.invalid/exe" {
		t.Fatalf("installer URL = %q", url)
	}
	if checksumURL != "https://example.invalid/sum" {
		t.Fatalf("checksum URL = %q, want the sidecar", checksumURL)
	}

	noSumURL, _, noSum := findBestAsset(
		[]githubAsset{{
			Name:               "WeKnora-Lite-App_0.9.1-r34_linux_amd64.tar.gz",
			BrowserDownloadURL: "https://example.invalid/tgz",
		}},
		"linux", "amd64",
	)
	if noSumURL == "" || noSum != "" {
		t.Fatalf("missing sidecar must report an empty checksum URL, got %q / %q", noSumURL, noSum)
	}

	// A release with only CLI/server archives offers nothing installable here.
	url, name, checksumURL = findBestAsset([]githubAsset{
		{Name: "weknora-cli_0.9.1-r34_linux_amd64.tar.gz", BrowserDownloadURL: "https://example.invalid/cli"},
		{Name: "WeKnora-lite_0.9.1-r34_linux_amd64.tar.gz", BrowserDownloadURL: "https://example.invalid/server"},
	}, "linux", "amd64")
	if url != "" || name != "" || checksumURL != "" {
		t.Fatalf("non-installer archives must not be picked: %q %q %q", url, name, checksumURL)
	}
}

func TestParseChecksumLine(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	for _, content := range []string{
		hash + "  file.exe\n",
		hash + "\n",
		"\n\n" + hash + " *file.exe\n",
	} {
		got, err := parseChecksumLine(content)
		if err != nil || got != hash {
			t.Fatalf("parseChecksumLine(%q) = %q, %v", content, got, err)
		}
	}
	for _, content := range []string{"", "\n", "not-a-hash file.exe\n", strings.Repeat("zz", 32)} {
		if _, err := parseChecksumLine(content); err == nil {
			t.Fatalf("parseChecksumLine(%q) should fail", content)
		}
	}
}

// The updater installs whatever it downloaded, so the checksum published with
// the release must be enforced before the file is offered or applied.
func TestVerifyFileSHA256(t *testing.T) {
	payload := []byte("update payload")
	sum := sha256.Sum256(payload)
	good := hex.EncodeToString(sum[:])
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/good":
			_, _ = fmt.Fprintf(w, "%s  file.exe\n", good)
		case "/bad":
			_, _ = fmt.Fprintf(w, "%s  file.exe\n", strings.Repeat("0", 64))
		case "/garbage":
			_, _ = fmt.Fprint(w, "not-a-hash")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	path := filepath.Join(t.TempDir(), "file.exe")
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyFileSHA256(path, server.URL+"/good"); err != nil {
		t.Fatalf("matching checksum rejected: %v", err)
	}
	if err := verifyFileSHA256(path, server.URL+"/bad"); err == nil {
		t.Fatal("mismatched checksum must be rejected")
	}
	if err := verifyFileSHA256(path, server.URL+"/garbage"); err == nil {
		t.Fatal("malformed checksum must be rejected")
	}
	if err := verifyFileSHA256(path, server.URL+"/missing"); err == nil {
		t.Fatal("missing checksum must be rejected")
	}
}

// A release asset name is used as a plain file name under the temp
// directory; separators or control characters must be refused before the
// download starts.
func TestSafeAssetName(t *testing.T) {
	for _, name := range []string{
		"WeKnora-Lite-App_0.9.1-r34_linux_amd64.tar.gz",
		"WeKnora-Lite-App_0.9.1-r34_windows_amd64_setup.exe",
	} {
		if !safeAssetName(name) {
			t.Fatalf("safeAssetName(%q) = false, want true", name)
		}
	}
	for _, name := range []string{
		"",
		".",
		"..",
		"../evil",
		"a/b",
		`a\b`,
		"bad\x01name",
		"bad\x7fname",
	} {
		if safeAssetName(name) {
			t.Fatalf("safeAssetName(%q) = true, want false", name)
		}
	}
}
