#!/usr/bin/env bash
# Install (or upgrade) the WeKnora-Plus CLI and bundled Agent Skills.
#
# Usage:
#   curl -fsSL https://github.com/MisonL/WeKnora-Plus/releases/latest/download/install.sh | bash
#   curl -fsSL .../install.sh | bash -s -- --upgrade
#
# Environment overrides:
#   WEKNORA_INSTALL_DIR   install directory (default $HOME/.local/bin)
#   WEKNORA_SKILLS_DIR    skills directory (default $HOME/.agents/skills)
#   WEKNORA_VERSION       exact release tag, e.g. weknora-plus-v0.9.1-r34
#   WEKNORA_RELEASES_URL  releases API override for mirrors/offline setups
#   GITHUB_TOKEN          optional; avoids anonymous GitHub API rate limits
set -euo pipefail

REPO="MisonL/WeKnora-Plus"
BINARY="weknora"
INSTALL_DIR="${WEKNORA_INSTALL_DIR:-$HOME/.local/bin}"
SKILLS_DIR="${WEKNORA_SKILLS_DIR:-$HOME/.agents/skills}"
RELEASES_URL="${WEKNORA_RELEASES_URL:-https://api.github.com/repos/${REPO}/releases}"
# Optional token; anonymous GitHub API calls are rate-limited per IP.
# Feed the header through curl's stdin config so the token never appears in
# argv, where any local user can read it from ps.
curl_auth() {
    if [ -n "${GITHUB_TOKEN:-}" ]; then
        printf 'header = "Authorization: Bearer %s"\n' "${GITHUB_TOKEN}"
    fi
}
UPGRADE=0

for arg in "$@"; do
    case "$arg" in
        --upgrade) UPGRADE=1 ;;
        *) echo "unknown argument: $arg" >&2; exit 1 ;;
    esac
done

fail() {
    echo "install: $*" >&2
    exit 1
}

need() {
    command -v "$1" >/dev/null 2>&1 || fail "$1 is required"
}

need curl
need tar
need uname

os="$(uname -s | tr '[:upper:]' '[:lower:]')"
arch="$(uname -m)"
case "${arch}" in
    x86_64|amd64) arch="amd64" ;;
    arm64|aarch64) arch="arm64" ;;
    *) fail "unsupported architecture: ${arch}" ;;
esac
case "${os}" in
    darwin|linux) ;;
    mingw*|msys*|cygwin*) fail "on Windows run scripts/install.ps1 in PowerShell instead" ;;
    *) fail "unsupported operating system: ${os}" ;;
esac

if [ -n "${WEKNORA_VERSION:-}" ]; then
    release_json="$(curl -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 10 --max-time 60 --config - "${RELEASES_URL}/tags/${WEKNORA_VERSION}" <<< "$(curl_auth)")" \
        || fail "cannot download release metadata for ${WEKNORA_VERSION}"
else
    release_json="$(curl -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 10 --max-time 60 --config - "${RELEASES_URL}/latest" <<< "$(curl_auth)")" \
        || fail "cannot download latest release metadata"
fi

tag="$(printf '%s\n' "${release_json}" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -1)"
[ -n "${tag}" ] || fail "release metadata has no tag_name"
case "${tag}" in
    weknora-plus-v*-r*) ;;
    *) fail "unexpected release tag: ${tag}" ;;
esac

# --upgrade: skip the binary download when the installed CLI already reports
# the release version. A missing install, unparsable output, or a different
# version falls through to the normal download path. Either way the bundled
# skills are refreshed, so a missing or stale skills tree is repaired. The
# release version is the tag without its "weknora-plus-v" prefix, e.g.
# weknora-plus-v0.9.1-r34 -> 0.9.1-r34.
if [ "${UPGRADE}" -eq 1 ]; then
    installed="${INSTALL_DIR}/${BINARY}"
    if [ -x "${installed}" ]; then
        installed_version="$("${installed}" version --format json 2>/dev/null \
            | sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -1)" \
            || installed_version=""
        if [ -n "${installed_version}" ] && [ "${installed_version}" = "${tag#weknora-plus-v}" ]; then
            echo "install: ${BINARY} ${installed_version} is already the latest release (${tag})"
            "${installed}" skills install --force --dir "${SKILLS_DIR}" \
                || fail "skill installation failed"
            echo "install: skills -> ${SKILLS_DIR}"
            exit 0
        fi
        if [ -n "${installed_version}" ]; then
            echo "install: upgrading ${BINARY} ${installed_version} -> ${tag#weknora-plus-v}"
        fi
    fi
fi

asset_prefix="weknora-cli_${tag}_${os}_${arch}"
asset_name="${asset_prefix}.tar.gz"
checksum_name="${asset_prefix}.sha256"
asset_url="$(printf '%s\n' "${release_json}" | sed -n 's/.*"browser_download_url"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | grep -F "/${asset_name}" | head -1)"
checksum_url="$(printf '%s\n' "${release_json}" | sed -n 's/.*"browser_download_url"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | grep -F "/${checksum_name}" | head -1)"
[ -n "${asset_url}" ] && [ -n "${checksum_url}" ] || fail "release ${tag} has no ${asset_name} / ${checksum_name} assets"

tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"' EXIT
curl -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 10 --max-time 300 -o "${tmp}/${asset_name}" "${asset_url}" || fail "download failed: ${asset_name}"
curl -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 10 --max-time 60 -o "${tmp}/${checksum_name}" "${checksum_url}" || fail "download failed: ${checksum_name}"

expected="$(awk -v name="${asset_name}" '{ f=$2; sub(/^\*/,"",f); sub(/^.*\//,"",f); if (f == name) { print $1; exit } }' "${tmp}/${checksum_name}")"
[ -n "${expected}" ] || fail "checksum file has no entry for ${asset_name}"
if command -v sha256sum >/dev/null 2>&1; then
    actual="$(sha256sum "${tmp}/${asset_name}" | awk '{print $1}')"
elif command -v shasum >/dev/null 2>&1; then
    actual="$(shasum -a 256 "${tmp}/${asset_name}" | awk '{print $1}')"
else
    fail "sha256sum or shasum is required to verify the download"
fi
[ "${actual}" = "${expected}" ] || fail "checksum mismatch for ${asset_name}"

mkdir -p "${tmp}/unpack" "${INSTALL_DIR}"
tar -xzf "${tmp}/${asset_name}" -C "${tmp}/unpack"
binary="$(find "${tmp}/unpack" -type f -name "${BINARY}" -o -type f -name "${BINARY}.exe" | head -1)"
[ -n "${binary}" ] || fail "archive has no ${BINARY} binary"
chmod +x "${binary}"
cp "${binary}" "${INSTALL_DIR}/${BINARY}"
echo "install: ${BINARY} ${tag} -> ${INSTALL_DIR}/${BINARY}"

ensure_path() {
    case ":${PATH}:" in
        *":${INSTALL_DIR}:"*) return 0 ;;
    esac

    shell_name="${SHELL:-}"
    case "${shell_name}" in
        */zsh) profile="$HOME/.zshrc" ;;
        */bash) profile="$HOME/.bashrc" ;;
        */fish)
            fish_dir="$HOME/.config/fish/conf.d"
            mkdir -p "${fish_dir}"
            profile="${fish_dir}/weknora-path.fish"
            if [ -f "${profile}" ] && grep -Fq "${INSTALL_DIR}" "${profile}"; then
                export PATH="${INSTALL_DIR}:${PATH}"
                return 0
            fi
            printf 'fish_add_path %s\n' "${INSTALL_DIR}" >> "${profile}"
            echo "install: added ${INSTALL_DIR} to PATH in ${profile}"
            export PATH="${INSTALL_DIR}:${PATH}"
            return 0
            ;;
        *) profile="$HOME/.profile" ;;
    esac

    if [ -f "${profile}" ] && grep -Fq "${INSTALL_DIR}" "${profile}"; then
        export PATH="${INSTALL_DIR}:${PATH}"
        return 0
    fi

    if printf 'export PATH="%s:$PATH"\n' "${INSTALL_DIR}" >> "${profile}" 2>/dev/null; then
        echo "install: added ${INSTALL_DIR} to PATH in ${profile}"
        export PATH="${INSTALL_DIR}:${PATH}"
    else
        echo "install: could not write ${profile}; add this line to your shell profile:" >&2
        echo "  export PATH=\"${INSTALL_DIR}:\$PATH\"" >&2
    fi
}
ensure_path

"${INSTALL_DIR}/${BINARY}" skills install --force --dir "${SKILLS_DIR}" \
    || fail "skill installation failed"
echo "install: skills -> ${SKILLS_DIR}"
echo "install: version: $("${INSTALL_DIR}/${BINARY}" version --format text 2>&1 | head -1)"
echo "install: installed skills:"
"${INSTALL_DIR}/${BINARY}" skills list --format text 2>/dev/null || true
echo "install: done. Open a new terminal or run 'source ${HOME}/.zshrc' if ${BINARY} is not found."
