# WeKnora-Plus release ledger

Append-only. Every production release gets one row. Tag and image names are
identical: `weknora-plus-v<upstream>-r<N>`. `rN` is global and monotonic; it is
never reused, including after a failed candidate.

| rN | Git tag | Date | Commit | Upstream | Upstream commit | App image digest | UI image digest | Docreader digest | DB version | Rollback | Notes |
|---|---|---|---|---|---|---|---|---|---|---|---|
| r36 | `weknora-plus-v0.9.1-r36` | 2026-12-08 | pending until the tag is cut | 0.9.1 | `2936e4404` | pending | pending | not rebuilt (Nora stays on v0.9.0; the r35 docreader image carries the license bundle for the pending switch) | 142 | r35 | Ten review-round fixes on top of r35: X-Forwarded-Proto trusted only from loopback/private peers (all backend consumers plus the nginx fc00::/7 allowlist), http(s)-only web citation URLs with render-time and popover/float/activation re-checks, escaped attachment failure text, Windows desktop data moved to LOCALAPPDATA with atomic .partial migration, macOS updater staging and state-aware swap that resumes interrupted moves (P0: never deletes the bundle's parent), shell-quoted updater paths, single-instance lock, EMBED_BASE_URL runtime injection, Lite static security headers, release-pipeline hardening (GOMODCACHE normalization, NSIS license page, universal darwin build in one job, add-missing-assets uploads, https-only installer downloads). No migrations (142 unchanged); image-only rollback from r35. |
| r30 | `v0.9.1-oss-sts-r30` | 2026-12-01 | `81290d217` | 0.9.1 | not recorded | not recorded | not recorded | `v0.9.0` | 140 | r29 | Pre-Plus naming; four review rounds and upload admission. |
| r31 | `v0.9.1-oss-sts-r31` | 2026-12-02 | `392043ba5` | 0.9.1 | not recorded | not recorded | not recorded | `v0.9.0` | 140 | r30 | Tombstone retry, reparse snapshot, log redaction, FAQ editor fixes. |
| r32 | `v0.9.1-oss-sts-r32` | 2026-12-02 | `6bad2d38e` | 0.9.1 | not recorded | not recorded | not recorded | `v0.9.0` | 140 | r31 | COS presign redaction, tombstone vectors, embedding dimension purge. |
| r33 | `v0.9.1-oss-sts-r33` | 2026-12-03 | `785916e03` | 0.9.1 | `2936e4404` | `17dc8ff66b5e7204b57ded5822339ac5f906387cdb64d89b115b6342efb25eeb` (binary) | not recorded | `v0.9.0` | 142 | r32 | Embed visitor HMAC binding; upstream sync 2936e4404; migration 142. |
| r34 | `weknora-plus-v0.9.1-r34` | 2026-12-04 | `a2321a359` | 0.9.1 | `2936e4404` | `sha256:6de0d014e8cd07bbc1a484ddf7bdce146680a7b07a7e358f1924a72d91322133` (local image id) | `sha256:76850869c801539dda5567079aa84447f74327ca9bc3737c2465d7054a01f761` (local image id) | `sha256:70bc66bcf208f75670215619a773f272fb192efe1a6f11813929f11979d78674` (local image id; Nora stays on v0.9.0) | 142 | r33 | WeKnora-Plus rename, release identity, OCI labels, license bundle, CI/Helm/desktop links; staging (nora-stg) verified commit_id injection; GitHub Release published with CLI assets for six platforms (asset revision 2: repacked with fixed installers and canonical checksums; binaries unchanged); desktop/Lite assets pending CI builder fixes; rc and final image tags on the build host point to the same three image IDs with version=final tag and revision a232; no migrations. Post-tag branch commits are release-tooling fixes for the next rN. |
| r35 | `weknora-plus-v0.9.1-r35` | 2026-12-07 | `719e717c8` | 0.9.1 | `2936e4404` | `sha256:3c864fca7f75c9ecc5459cf6155ff451f22eeacf24db7eafd600c56167a9b7f6` (local image id) | `sha256:bd7b086c6e4155e36f0a54210665cde4bc537b789eb0e8e7075e0577f08e56a7` (local image id) | `sha256:d7eb35edab4dbccfa10a09417cf6ab2161d710887f8631056c7e427428e24e71` (local image id, rebuilt at r35 for labels; source unchanged since r34; Nora stays on v0.9.0) | 142 | r34 | Eight review rounds of post-r34 fixes: IM in-flight state consistency, generated-question metadata CAS (409), creation-failure compensation, asynq probe error propagation, desktop updater asset/sha256 verification, installer `--upgrade` version check with skills refresh, release-lite per-release-tag serialization, docker-image publish gate for credential-less forks, promote/rollback gates hardened, route-count log fix, SPA CSP, pinned migrate/rustc/PyYAML. No migrations (142 unchanged); image-only rollback from r34. GitHub Release published with 25 assets (six CLI platforms, Lite linux_amd64/arm64, desktop linux/Windows, license texts; sidecars verified); the macOS Lite tarballs and universal DMG remain pending macOS CI runner capacity and are backfilled on the same tag. Post-tag commits repair the release-lite pipeline (Windows CRLF manifests, NSIS discovery, macOS frontend-build OOM, staging-directory uploads, Homebrew gating) and make re-runs add only missing assets while refreshing notes and title. |

## Recording a release

1. Build the app, UI, and (when rebuilt) docreader images from the tagged commit.
2. Build locally with `scripts/validate-release.sh --images <final-tag>` and
   `APP_IMAGE`/`UI_IMAGE`/`DOCREADER_IMAGE` set; promote only after
   `validate-release.sh --promote <rc-tag>` passes with `PROMOTE_IMAGES` set to
   the three repositories, so rc and final tags are proven to be the same
   image. Record the registry manifest digest when images live in a registry;
   for local-only Nora images record the local image ID and say so.
3. Add the row before pushing the tag; `scripts/validate-release.sh --tag` reads
   this file.
4. Candidates use `weknora-plus-v<upstream>-r<N>-rc.<M>` and share the final
   release identity; record the rc digest in the notes when it is promoted
   without a rebuild.
