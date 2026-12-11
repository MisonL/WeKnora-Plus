package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/Tencent/WeKnora/internal/logger"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/mod/semver"
)

type githubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type githubRelease struct {
	TagName string        `json:"tag_name"`
	HTMLURL string        `json:"html_url"`
	Assets  []githubAsset `json:"assets"`
}

// releaseVersion is the comparable part of a WeKnora-Plus release tag. The
// upstream X.Y.Z is compared first; for the same upstream base, a release with
// an rN suffix is newer than one without it, and larger rN wins.
type releaseVersion struct {
	major, minor, patch int
	sequence            int
	hasSequence         bool
}

func parseReleaseVersion(value string) (releaseVersion, bool) {
	value = strings.TrimPrefix(value, "weknora-plus-")
	value = strings.TrimPrefix(value, "v")
	if i := strings.IndexByte(value, '+'); i >= 0 {
		value = value[:i]
	}

	var parsed releaseVersion
	if i := strings.LastIndex(value, "-r"); i >= 0 {
		if sequence, err := strconv.Atoi(value[i+2:]); err == nil {
			parsed.sequence = sequence
			parsed.hasSequence = true
			value = value[:i]
		}
	}
	if i := strings.IndexByte(value, '-'); i >= 0 {
		value = value[:i]
	}
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return releaseVersion{}, false
	}
	numbers := make([]int, 3)
	for i, part := range parts {
		number, err := strconv.Atoi(part)
		if err != nil {
			return releaseVersion{}, false
		}
		numbers[i] = number
	}
	parsed.major, parsed.minor, parsed.patch = numbers[0], numbers[1], numbers[2]
	return parsed, true
}

// normalizeReleaseTag accepts both the historical "vX.Y.Z" tags and the
// fork's "weknora-plus-vX.Y.Z-rN" tags without double-prefixing the latter.
func normalizeReleaseTag(tag string) string {
	if strings.HasPrefix(tag, "v") || strings.HasPrefix(tag, "weknora-plus-v") {
		return tag
	}
	return "v" + tag
}

func compareReleaseVersions(a, b releaseVersion) int {
	if a.major != b.major {
		if a.major > b.major {
			return 1
		}
		return -1
	}
	if a.minor != b.minor {
		if a.minor > b.minor {
			return 1
		}
		return -1
	}
	if a.patch != b.patch {
		if a.patch > b.patch {
			return 1
		}
		return -1
	}
	if a.hasSequence != b.hasSequence {
		if a.hasSequence {
			return 1
		}
		return -1
	}
	if a.sequence > b.sequence {
		return 1
	}
	if a.sequence < b.sequence {
		return -1
	}
	return 0
}

func isNewerRelease(latest, current string) bool {
	latestVersion, latestOK := parseReleaseVersion(latest)
	currentVersion, currentOK := parseReleaseVersion(current)
	if latestOK && currentOK {
		return compareReleaseVersions(latestVersion, currentVersion) > 0
	}

	latestSemver := latest
	if !strings.HasPrefix(latestSemver, "v") {
		latestSemver = "v" + latestSemver
	}
	currentSemver := current
	if !strings.HasPrefix(currentSemver, "v") {
		currentSemver = "v" + currentSemver
	}
	return semver.IsValid(latestSemver) && semver.IsValid(currentSemver) &&
		semver.Compare(latestSemver, currentSemver) > 0
}

func checkUpdate(ctx context.Context, currentVersion string, showUpToDate bool, autoDownload bool) {
	go func() {
		if currentVersion == "unknown" || currentVersion == "" {
			if showUpToDate {
				wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:          wailsruntime.InfoDialog,
					Title:         "Check for Updates",
					Message:       "Unable to determine the current version. Cannot check for updates.",
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}

		if !strings.HasPrefix(currentVersion, "v") {
			currentVersion = "v" + currentVersion
		}

		client := &http.Client{Timeout: 10 * time.Second}
		req, err := http.NewRequest("GET", "https://api.github.com/repos/MisonL/WeKnora-Plus/releases/latest", nil)
		if err != nil {
			logger.Warnf(context.Background(), "Check update failed: %v", err)
			return
		}

		// Add User-Agent header which is required/recommended by GitHub API
		req.Header.Set("User-Agent", "WeKnora-Plus-Lite-Desktop-App")

		// Add Authorization header if GITHUB_TOKEN is present to increase rate limit
		if token := os.Getenv("GITHUB_TOKEN"); token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}

		resp, err := client.Do(req)
		if err != nil {
			logger.Warnf(context.Background(), "Check update failed: %v", err)
			if showUpToDate {
				wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:          wailsruntime.ErrorDialog,
					Title:         "Check Update Failed",
					Message:       fmt.Sprintf("Failed to connect to GitHub to check for updates:\n%v", err),
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			logger.Warnf(context.Background(), "GitHub API returned status code: %d", resp.StatusCode)
			if showUpToDate {
				msg := fmt.Sprintf("GitHub API returned an unexpected status code: %d", resp.StatusCode)
				if resp.StatusCode == 403 {
					msg = "GitHub API rate limit exceeded. Please try again later."
				}
				wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:          wailsruntime.ErrorDialog,
					Title:         "Check Update Failed",
					Message:       msg,
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}

		var release githubRelease
		if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
			logger.Warnf(context.Background(), "Failed to parse release info: %v", err)
			return
		}

		// parseReleaseVersion strips the fork prefix itself; adding a
		// leading "v" here would produce "vweknora-plus-..." and make a
		// real r34 tag unparseable.
		latestVersion := normalizeReleaseTag(release.TagName)

		if isNewerRelease(latestVersion, currentVersion) {
			assetURL, assetName, checksumURL := findBestAsset(release.Assets, runtime.GOOS, runtime.GOARCH)

			if autoDownload && assetURL != "" {
				// Silent download in background
				downloadAndInstall(ctx, assetURL, assetName, checksumURL, latestVersion, true)
				return
			}

			msg := fmt.Sprintf(
				"A new version of WeKnora-Plus Lite is available!\n\n"+
					"Current version: %s\nLatest version: %s\n\n"+
					"Would you like to download it now?",
				currentVersion, latestVersion)
			choice, _ := wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
				Type:          wailsruntime.InfoDialog,
				Title:         "Update Available",
				Message:       msg,
				Buttons:       []string{"Download", "Cancel"},
				DefaultButton: "Download",
			})
			if choice == "Download" {
				if assetURL != "" {
					downloadAndInstall(ctx, assetURL, assetName, checksumURL, latestVersion, false)
				} else {
					// Fallback to opening the release page if no specific asset is found
					wailsruntime.BrowserOpenURL(ctx, release.HTMLURL)
				}
			}
			return
		}

		if showUpToDate {
			wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
				Type:  wailsruntime.InfoDialog,
				Title: "Up to Date",
				Message: fmt.Sprintf(
					"You are using the latest version of WeKnora-Plus Lite.\n\n"+
						"Current version: %s", currentVersion),
				Buttons:       []string{"OK"},
				DefaultButton: "OK",
			})
		}
	}()
}

func findBestAsset(assets []githubAsset, goos, goarch string) (string, string, string) {
	// Only the desktop installer family is installable here. Sidecar checksum
	// assets carry the same OS/arch keywords, and the Lite server archives
	// (WeKnora-lite_*) and CLI archives (weknora-cli_*) match the keywords too;
	// neither is an installable update for this app.
	packages := make([]githubAsset, 0, len(assets))
	for _, asset := range assets {
		lower := strings.ToLower(asset.Name)
		if strings.HasSuffix(lower, ".sha256") || !strings.HasPrefix(lower, "weknora-lite-app_") {
			continue
		}
		packages = append(packages, asset)
	}
	pick := func(asset githubAsset) (string, string, string) {
		return asset.BrowserDownloadURL, asset.Name, checksumURLFor(assets, asset.Name)
	}

	osKeyword := ""
	switch goos {
	case "darwin":
		osKeyword = "mac"
	case "windows":
		osKeyword = "win"
	case "linux":
		osKeyword = "linux"
	}

	archKeyword := ""
	switch goarch {
	case "amd64":
		archKeyword = "amd64"
	case "arm64":
		archKeyword = "arm64"
	}

	// 1. Try to match both OS and Arch
	for _, asset := range packages {
		name := strings.ToLower(asset.Name)
		if strings.Contains(name, osKeyword) && (strings.Contains(name, archKeyword) || strings.Contains(name, "universal") || strings.Contains(name, "aarch64")) {
			return pick(asset)
		}
	}

	// 2. Try to match OS only (e.g. universal binaries without arch in name)
	for _, asset := range packages {
		name := strings.ToLower(asset.Name)
		if strings.Contains(name, osKeyword) {
			return pick(asset)
		}
	}

	// 3. MacOS specific fallback (e.g. .dmg)
	if goos == "darwin" {
		for _, asset := range packages {
			if strings.HasSuffix(strings.ToLower(asset.Name), ".dmg") {
				return pick(asset)
			}
		}
	}

	// 4. Windows specific fallback (e.g. .exe)
	if goos == "windows" {
		for _, asset := range packages {
			if strings.HasSuffix(strings.ToLower(asset.Name), ".exe") {
				return pick(asset)
			}
		}
	}

	return "", "", ""
}

// checksumURLFor returns the download URL of the .sha256 sidecar published
// next to assetName, or "" when the release carries none.
func checksumURLFor(assets []githubAsset, assetName string) string {
	for _, asset := range assets {
		if asset.Name == assetName+".sha256" {
			return asset.BrowserDownloadURL
		}
	}
	return ""
}

// parseChecksumLine extracts the hash from a .sha256 sidecar ("<hash>
// <filename>", as written by sha256sum/shasum). A bare hash is accepted too.
func parseChecksumLine(content string) (string, error) {
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		hash := strings.ToLower(fields[0])
		if len(hash) != sha256.Size*2 {
			return "", fmt.Errorf("malformed checksum line %q", line)
		}
		if _, err := hex.DecodeString(hash); err != nil {
			return "", fmt.Errorf("malformed checksum line %q", line)
		}
		return hash, nil
	}
	return "", fmt.Errorf("checksum file is empty")
}

// verifyFileSHA256 checks a downloaded update against the checksum published
// with its release, so a truncated, corrupted or substituted download is
// refused before the installer is offered or applied.
func verifyFileSHA256(path string, checksumURL string) error {
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(checksumURL)
	if err != nil {
		return fmt.Errorf("fetch checksum: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch checksum: server returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return fmt.Errorf("read checksum: %w", err)
	}
	expected, err := parseChecksumLine(string(body))
	if err != nil {
		return err
	}

	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open downloaded file: %w", err)
	}
	defer func() { _ = file.Close() }()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return fmt.Errorf("hash downloaded file: %w", err)
	}
	actual := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(actual, expected) {
		return fmt.Errorf("checksum mismatch: expected %s, got %s", expected, actual)
	}
	return nil
}

// safeAssetName reports whether a release asset name may be used as a plain
// file name inside the temp directory. Release metadata is normally
// trustworthy, but a name with path separators or control characters would
// let the download escape the temp directory or corrupt later shell steps.
func safeAssetName(name string) bool {
	if name == "" || name == "." || name == ".." ||
		name != filepath.Base(name) || strings.ContainsAny(name, `/\`) {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func downloadAndInstall(
	ctx context.Context, url string, filename string, checksumURL string,
	latestVersion string, silent bool,
) {
	tempDir := os.TempDir()
	savePath := filepath.Join(tempDir, filename)

	go func() {
		if !safeAssetName(filename) {
			logger.Warnf(context.Background(), "Refusing to download asset with unsafe name %q", filename)
			if !silent {
				_, _ = wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:  wailsruntime.ErrorDialog,
					Title: "Update Failed",
					Message: "The update asset name is not a plain file name;\n\n" +
						"Download the update manually from the release page.",
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}
		logger.Infof(context.Background(), "Starting download from %s to %s", url, savePath)
		// A whole installer may take minutes on a slow link; the timeout only
		// bounds a stalled transfer so a hung connection cannot block forever.
		downloadClient := &http.Client{Timeout: 10 * time.Minute}
		resp, err := downloadClient.Get(url)
		if err != nil {
			logger.Warnf(context.Background(), "Download failed: %v", err)
			if !silent {
				wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:          wailsruntime.ErrorDialog,
					Title:         "Download Failed",
					Message:       fmt.Sprintf("Failed to download the update:\n%v", err),
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			logger.Warnf(context.Background(), "Download failed, server returned status: %d", resp.StatusCode)
			if !silent {
				wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:          wailsruntime.ErrorDialog,
					Title:         "Download Failed",
					Message:       fmt.Sprintf("Server returned status: %d", resp.StatusCode),
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}

		out, err := os.Create(savePath)
		if err != nil {
			logger.Warnf(context.Background(), "Failed to create file for download: %v", err)
			if !silent {
				wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:          wailsruntime.ErrorDialog,
					Title:         "Save Failed",
					Message:       fmt.Sprintf("Failed to save the update file:\n%v", err),
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}
		defer out.Close()

		_, err = io.Copy(out, resp.Body)
		if err != nil {
			logger.Warnf(context.Background(), "Error occurred during download copying: %v", err)
			_ = out.Close()
			_ = os.Remove(savePath)
			if !silent {
				wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:          wailsruntime.ErrorDialog,
					Title:         "Download Error",
					Message:       fmt.Sprintf("An error occurred while downloading:\n%v", err),
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}
		if err := out.Close(); err != nil {
			logger.Warnf(context.Background(), "Failed to finish writing the update file: %v", err)
			_ = os.Remove(savePath)
			if !silent {
				_, _ = wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:          wailsruntime.ErrorDialog,
					Title:         "Save Failed",
					Message:       fmt.Sprintf("Failed to save the update file:\n%v", err),
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}

		// The updater installs whatever it downloaded, so the checksum
		// published with the release must match before the file is offered.
		// A release without a sidecar is treated as unverifiable and refused.
		if checksumURL == "" {
			logger.Warnf(context.Background(), "Release publishes no checksum for %s; refusing the update", filename)
			_ = os.Remove(savePath)
			if !silent {
				_, _ = wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:  wailsruntime.ErrorDialog,
					Title: "Update Not Verified",
					Message: fmt.Sprintf(
						"The release does not publish a checksum for %s, so the download cannot be verified.\n\n"+
							"Download the update manually from the release page.", filename),
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}
		if err := verifyFileSHA256(savePath, checksumURL); err != nil {
			logger.Warnf(context.Background(), "Update verification failed: %v", err)
			_ = os.Remove(savePath)
			if !silent {
				_, _ = wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:  wailsruntime.ErrorDialog,
					Title: "Update Not Verified",
					Message: fmt.Sprintf(
						"The downloaded update failed verification:\n%v\n\n"+
							"Download the update manually from the release page.", err),
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}

		logger.Infof(context.Background(), "Download completed successfully: %s", savePath)

		// Prompt user to restart
		choice, _ := wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
			Type:  wailsruntime.InfoDialog,
			Title: "Update Ready",
			Message: fmt.Sprintf(
				"WeKnora-Plus Lite %s has been downloaded successfully.\n\n"+
					"Would you like to restart and install the new version now?",
				latestVersion),
			Buttons:       []string{"Restart Now", "Later"},
			DefaultButton: "Restart Now",
		})

		if choice == "Restart Now" {
			applyUpdateAndRestart(ctx, savePath)
		}
	}()
}

// desktopAboutVersion 优先使用构建脚本注入的 handler.Version，否则尝试读取仓库根目录 VERSION（本地 wails dev 等未带 ldflags 时）。
func desktopAboutVersion() string {
	if v := strings.TrimSpace(handler.Version); v != "" && v != "unknown" {
		return v
	}
	for _, p := range []string{
		"VERSION",
		filepath.Join("..", "..", "VERSION"),
		filepath.Join("..", "..", "..", "VERSION"),
	} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if v := strings.TrimSpace(string(b)); v != "" {
			return v
		}
	}
	return "unknown"
}

// applyUpdateAndRestart applies the downloaded update and restarts the application
func applyUpdateAndRestart(ctx context.Context, savePath string) {
	if runtime.GOOS == "windows" {
		scriptPath := filepath.Join(os.TempDir(), "weknora_update.bat")
		execPath, err := os.Executable()
		if err != nil {
			logger.Warnf(context.Background(), "Failed to get executable path: %v", err)
			return
		}
		scriptContent := fmt.Sprintf(`@echo off
timeout /t 2 /nobreak
start /wait "" "%s" /S
start "" "%s"
del "%%~f0"
`, savePath, execPath)
		os.WriteFile(scriptPath, []byte(scriptContent), 0755)

		cmd := exec.Command("cmd.exe", "/C", "start", "/b", scriptPath)
		cmd.Start()
		wailsruntime.Quit(ctx)

	} else if runtime.GOOS == "darwin" {
		if strings.HasSuffix(strings.ToLower(savePath), ".dmg") {
			go func() {
				execPath, err := os.Executable()
				if err != nil {
					logger.Warnf(context.Background(), "Failed to get executable path: %v", err)
					exec.Command("open", savePath).Start()
					wailsruntime.Quit(ctx)
					return
				}

				appBundlePath := filepath.Dir(filepath.Dir(filepath.Dir(execPath)))
				if !strings.HasSuffix(appBundlePath, ".app") {
					exec.Command("open", savePath).Start()
					wailsruntime.Quit(ctx)
					return
				}

				mountPoint := filepath.Join(os.TempDir(), "WeKnoraUpdateMount")
				os.MkdirAll(mountPoint, 0755)

				cmdMount := exec.Command("hdiutil", "attach", savePath, "-mountpoint", mountPoint, "-nobrowse", "-quiet")
				if err := cmdMount.Run(); err != nil {
					logger.Warnf(context.Background(), "Failed to mount dmg: %v", err)
					exec.Command("open", savePath).Start()
					wailsruntime.Quit(ctx)
					return
				}

				entries, err := os.ReadDir(mountPoint)
				if err != nil {
					exec.Command("hdiutil", "detach", mountPoint, "-force").Run()
					exec.Command("open", savePath).Start()
					wailsruntime.Quit(ctx)
					return
				}

				var newAppPath string
				for _, entry := range entries {
					if strings.HasSuffix(entry.Name(), ".app") {
						newAppPath = filepath.Join(mountPoint, entry.Name())
						break
					}
				}

				if newAppPath == "" {
					exec.Command("hdiutil", "detach", mountPoint, "-force").Run()
					exec.Command("open", savePath).Start()
					wailsruntime.Quit(ctx)
					return
				}

				scriptPath := filepath.Join(os.TempDir(), "weknora_update.sh")
				scriptContent := macUpdaterScript(appBundlePath, newAppPath, mountPoint)

				os.WriteFile(scriptPath, []byte(scriptContent), 0755)

				exec.Command("bash", scriptPath).Start()
				wailsruntime.Quit(ctx)
			}()
		} else {
			exec.Command("open", savePath).Start()
			wailsruntime.Quit(ctx)
		}
	} else {
		exec.Command("xdg-open", savePath).Start()
		wailsruntime.Quit(ctx)
	}
}

// macUpdaterScript renders the detached update script. The new bundle is
// staged beside the old one and swapped in by rename; every step is
// state-aware so a retry (direct or administrator) resumes an interrupted
// swap instead of deleting the only copy of the old app. The user's .env is
// carried across the swap; the new bundle would otherwise ship .env from
// .env.lite.example and reset SYSTEM_AES_KEY, JWT_SECRET and model
// endpoints.
func macUpdaterScript(oldBundle, newBundle, mountPoint string) string {
	return fmt.Sprintf(`#!/bin/bash
sleep 2
OLD=%s
NEW=%s
MOUNT=%s
STAGING="$OLD.new"
BACKUP="$OLD.bak"
SAVED="$(mktemp /tmp/weknora-env.XXXXXX)"
SRC="$OLD"
[ -d "$SRC" ] || SRC="$BACKUP"
if [ -f "$SRC/Contents/Resources/.env" ]; then
    cp "$SRC/Contents/Resources/.env" "$SAVED" || rm -f "$SAVED"
else
    rm -f "$SAVED"
fi
swap() {
    if [ -d "$BACKUP" ] && [ ! -d "$OLD" ]; then
        # An earlier attempt already moved the old bundle aside; finish the
        # swap without touching the backup.
        mv "$STAGING" "$OLD"
        return $?
    fi
    rm -rf "$BACKUP" && mv "$OLD" "$BACKUP" && mv "$STAGING" "$OLD"
}
if ! (rm -rf "$STAGING" && cp -a "$NEW" "$STAGING"); then
    ADMIN_CMD="rm -rf \\\"$STAGING\\\" && cp -a \\\"$NEW\\\" \\\"$STAGING\\\""
    osascript -e "do shell script \"$ADMIN_CMD\" with administrator privileges"
fi
if [ ! -d "$STAGING" ]; then
    rm -f "$SAVED"
    hdiutil detach "$MOUNT" -force
    [ -d "$OLD" ] && open "$OLD"
    rm "$0"
    exit 1
fi
if ! swap; then
    ADMIN_CMD="if [ -d \\\"$BACKUP\\\" ] && [ ! -d \\\"$OLD\\\" ]; then mv \\\"$STAGING\\\" \\\"$OLD\\\"; "
    ADMIN_CMD="${ADMIN_CMD}else rm -rf \\\"$BACKUP\\\" && mv \\\"$OLD\\\" \\\"$BACKUP\\\"; "
    ADMIN_CMD="${ADMIN_CMD}mv \\\"$STAGING\\\" \\\"$OLD\\\"; fi"
    osascript -e "do shell script \"$ADMIN_CMD\" with administrator privileges"
fi
if [ -d "$BACKUP" ] && [ ! -d "$OLD" ] && [ ! -d "$STAGING" ]; then
    mv "$BACKUP" "$OLD" 2>/dev/null
fi
if [ -d "$OLD" ] && [ -f "$SAVED" ]; then
    mkdir -p "$OLD/Contents/Resources"
    cp "$SAVED" "$OLD/Contents/Resources/.env" || true
fi
rm -f "$SAVED"
hdiutil detach "$MOUNT" -force
if [ -d "$OLD" ]; then
    rm -rf "$BACKUP"
    open "$OLD"
else
    open "$STAGING"
fi
rm "$0"
`, shellSingleQuote(oldBundle), shellSingleQuote(newBundle), shellSingleQuote(mountPoint))
}

// shellSingleQuote renders a value for safe interpolation into the generated
// bash script: paths can contain spaces, quotes, $ or backticks (a DMG entry
// name is attacker-influenced up to the checksum gate), and single quoting
// keeps them literal.
func shellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
