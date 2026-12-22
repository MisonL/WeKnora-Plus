# WeKnora-Plus upgrade and rollback gate

This gate applies when a release changes the database schema, the storage
layout, credential encryption, the upstream minor/major version, or any state
that an older image cannot read. A release with no migration diff is an
image-only rollback: revert the image tags and restart the app/UI containers.

## Mandatory before an upstream minor or major upgrade

1. **Freeze and record.** Record the current Git tag, image tags and digests,
   database migration version, and the exact upstream commit. Stop writes or
   put the deployment in maintenance mode.
2. **Back up every stateful component at the same point in time:**
   - PostgreSQL or SQLite database (full dump plus migration version).
   - Object storage prefix used by the deployment (documents, images, exports).
   - Vector store / retrieval index, if it is not rebuilt from the database.
   - Redis / Asynq queues and any in-flight task records.
   - `<deploy-root>/.env`, compose files, `config/`, prompt templates, and model
     configuration.
   - All encryption keys: `SYSTEM_AES_KEY`, tenant keys, JWT signing keys, and
     IM credential keys. Losing these makes encrypted rows unreadable even with
     a database dump.
3. **Rehearse on staging with a production-shaped, desensitized dump.**
   Run the upgrade, force a failure, restore the old images plus all state, and
   verify login, document retrieval, IM channels, embed sessions, and
   `/system/info` (version, commit, DB version, dirty flag).
4. **Replay fork patches.** Confirm the upstream merge did not drop the
   intentional fork points listed in `FORK.md` (OSS STS, storage gate, IM
   credential encryption, upload admission, tombstone settlement, SSRF guard,
   auth hardening).
5. **Run the compatibility matrix:** CLI/SDK, IM channels, embed visitor
   binding, MCP, OAuth/OIDC, OSS STS, FAQ import/export, and document parsing.
6. **Production cutover:** keep the previous images, apply the backup, run the
   migration with a hard timeout, switch image tags, and smoke-test
   `/system/info`, `/health`, login, and the two WeCom long connections.
7. **Rollback:** restore the previous images and the pre-upgrade database
   backup. Large upstream migrations are usually not downward compatible; do
   not assume the old image can run against the new schema.

## r43 (new-device sign-in verification, sign-up domain hint, phone and WeCom baseline) — additive migrations 000152/000153

r43 adds two tables for new-device sign-in verification — `trusted_login_devices`
and `login_verification_challenges` (versioned migration 000152, SQLite 000067) — and
a partial unique index that keeps one live challenge per account-and-device pair
(000153, SQLite 000068; SQLite expected version 68). Both migrations are additive:
no existing column is rewritten, no stored value changes meaning, and the r42 image
never reads the new tables.

- Upgrading from r42: back up `.env` and the database, swap
  `NORA_IMAGE_TAG`/`NORA_UI_IMAGE_TAG` to `weknora-plus-v0.9.1-r43` and recreate
  `app frontend`; migrations 000152/000153 run at boot. Verify `/system/info` reports
  DB 153. The new switch `auth.new_device_verification` defaults to off: until an
  administrator turns it on, sign-in behaves exactly as in r42.
- When the switch is on, the deployment needs the outbound mail channel
  (`mail.enabled`). While mail is unavailable, password sign-in from an untrusted
  device is refused (503 semantics) instead of skipping the check; trusted devices
  sign in as usual. Turning the switch on with mail unavailable therefore stops new
  devices from signing in — enable it only on a deployment whose mail channel works.
- The check applies to every password sign-in through `POST /auth/login`: the web
  portal, the desktop shell, and command-line or Go SDK clients. The desktop shell
  keeps no cookies; its login response carries a `device_token` that it echoes in
  `POST /auth/login/verify`. Command-line (`weknora auth login`) and SDK
  (`Client.Login`) clients have no device proof and cannot complete the mailed-code
  step, so keep the switch off where such clients must sign in.
- The switch starts with no trusted devices: every existing browser asks for a code
  once before that browser is remembered. The desktop shell keeps no durable device
  storage, so it asks for a code on every password sign-in while the switch is on
  (an established session continues through its refresh token).
- Rehearsal messages (password reset, invitations) are marked with a `[TEST]`
  subject prefix when the caller sends `X-WeKnora-Mail-Test: 1`. The header is
  accepted without authentication and only changes the subject, not the recipient,
  body or any rate limit; use it from a controlled rehearsal client only.
- Rolling back to r42 is not an image-only swap. The database is at 153 and the
  migration runner in the r42 image only knows up to 151, so the r42 process refuses
  to start against that schema. Either restore the pre-upgrade dump (database back to
  151) and then run the r42 images, or, for an emergency image swap, keep the 153
  schema, start the r42 images with `AUTO_MIGRATE=false`, and leave the two new tables
  in place (r42 never reads them). Re-upgrading with `AUTO_MIGRATE=true` picks the
  schema up unchanged. `scripts/validate-release.sh --rollback weknora-plus-v0.9.1-r42`
  reports the migration difference and stops; the image-only default does not apply.
- No new environment variable is required. Browser devices are remembered through a
  long-lived HttpOnly cookie; the desktop shell holds its device proof in memory only
  for the pending challenge and is not remembered between sign-ins. Clearing site data
  (or restarting the desktop shell before completing a challenge) makes that device a
  new device again.

## r42 (session cookies + CSP, API-key usage display, registration email code, OSS instance-role credentials) — additive migration 000151

r42 adds one table, `registration_email_otps` (versioned migration 000151,
SQLite mirror 000066). It is additive: no existing column is rewritten, no
stored value changes meaning, and the r41 image never reads the table.

- Upgrading from r41: back up `.env` and the database, swap
  `NORA_IMAGE_TAG`/`NORA_UI_IMAGE_TAG` to `weknora-plus-v0.9.1-r42` and
  recreate `app frontend`; migration 000151 runs at boot. Verify
  `/system/info` reports DB 151, and that the web portal signs in with the
  session cookie and serves its Content-Security-Policy header.
- Rolling back to r41 is not an image-only swap. The database is at 151 and
  the migration runner in the r41 image only knows up to 150, so the r41
  process refuses to start against that schema. Either restore the
  pre-upgrade dump (database back to 150) and then run the r41 images, or, for
  an emergency image swap, keep the 151 schema, start the r41 images with
  `AUTO_MIGRATE=false`, and leave `registration_email_otps` in place (r41
  never reads it). Re-upgrading with `AUTO_MIGRATE=true` picks the schema up
  unchanged. `scripts/validate-release.sh --rollback weknora-plus-v0.9.1-r41`
  reports the migration difference and stops; the image-only default does not
  apply here.
- No new environment variable is required. `OSS_AUTH_TYPE=ecs_ram_role`
  with the `OSS_ECS_ROLE_NAME`/`OSS_ROLE_ARN`/`OSS_IMDS_*`/`OSS_STS_*`
  variables is optional; deployments without them keep their current
  storage credentials.
- `WEKNORA_TRUSTED_PROXIES` (comma-separated CIDRs or IPs) now also decides
  whether `X-Forwarded-Proto: https` is trusted, which drives the `Secure`
  cookie flag and the same-origin check for cookie sessions; setting it
  replaces the default loopback/private ranges. If a deployment already sets
  it, confirm the list contains the source addresses the proxy connects from
  (for the bundled compose stack, the frontend container's address on the
  compose network — normally inside `172.16.0.0/12` — or `127.0.0.1` when the
  proxy shares the app's network namespace) — otherwise cookie-authenticated
  writes answer 403 after the upgrade. The portal image's nginx keeps its own trusted-proxy map limited
  to loopback/private ranges, so a TLS terminator outside them additionally
  needs a custom front nginx configuration to pass the original scheme
  through.
- Browser sessions coordinate token refreshes through the Web Locks API,
  which exists only in secure contexts: serve the web portal over HTTPS (or
  from `localhost`). On a plain-HTTP deployment the portal still signs in,
  but when the access cookie expires (24 hours) or a request returns 401 the
  browser sends the user back to the sign-in page instead of refreshing
  silently — r41 renewed from the stored refresh token in that setup. Give
  such deployments an HTTPS entry point if users must stay signed in across
  days.

## r41 (post-r40 review fixes) — image-only rollback

r41 contains only the review fixes for the r40 features (rate-limit
degradation, embed read-only enforcement, deep-link errors, i18n) and no
migrations: PostgreSQL stays at 150 and SQLite at 065.

- Upgrading from r40: swap `NORA_IMAGE_TAG`/`NORA_UI_IMAGE_TAG` to
  `weknora-plus-v0.9.1-r41` and recreate `app frontend`; no database action.
- Upgrading from r39 (a production host that skipped r40): identical to the
  r40 path above — migrations 000147–000150 run at boot; back up `.env` and
  the database first, and verify `/system/info` reports DB 150.
- Rollback to r40 is image-only (same schema). Rollback past r40 to r39
  follows the r40 section (state restore, or emergency image swap with
  `AUTO_MIGRATE=false`).

## r40 (channel console, API-key limits, per-KB permissions) — additive migrations

r40 adds four additive migrations: 000147 (API-key agent binding column),
000148 (API-key per-minute/daily limits), 000149 (the `kb_grants` table for
member access to restricted libraries) and 000150 (the `im_contact_labels`
table for operator remarks on channel senders). SQLite mirrors are 062–065.
No existing column is rewritten and no stored value changes meaning.

- Before deploy: back up `<deploy-root>/.env`, the PostgreSQL database, and record
  the current r39 image tags/digests and DB version 146/061.
- Upgrade: change `NORA_IMAGE_TAG`/`NORA_UI_IMAGE_TAG`, then
  `bin/nora-up.sh up -d --no-deps app frontend`. Migrations run at boot.
  Verify `/system/info` reports `0.9.1-r40` with DB 150, and check the two
  WeCom long connections and the channel console pages.
- Preferred rollback: restore the pre-r40 database dump and the r39 images, as
  in the full state-restore procedure above.
- Emergency image swap: because the four migrations are additive, an r39 image
  can run against the r40 schema with `AUTO_MIGRATE=false`. Stop the app, set
  `AUTO_MIGRATE=false`, restore the r39 image tags, and restart. Channel
  remarks, member grants and API-key limits written by r40 are simply not read
  by r39; re-upgrading replays the same additive migrations and keeps them.
  Do not use this path if any later release adds a destructive migration.
- Gate check: `scripts/validate-release.sh --rollback weknora-plus-v0.9.1-r39`
  reports a migration diff, so the image-only default does not apply; use
  either rollback path above deliberately.

## r34 (WeKnora-Plus rename) — image-only rollback

r34 changes branding, release identity, CI, Helm overlays, license packaging,
and deployment defaults. It does not add migrations or change database write
semantics.

- Before deploy: back up `<deploy-root>/.env` and record the current r33 image
  tags/digests.
- Upgrade: change `NORA_IMAGE_TAG` and `NORA_UI_IMAGE_TAG`, then
  `bin/nora-up.sh up -d --no-deps app frontend`. `DOCREADER_IMAGE` stays
  pinned unless a separate docreader rebuild is authorized.
- Rollback: restore the two tag variables, run the same command, and verify
  `/system/info` reports r33 and the DB version is still 142.
- Gate check: `scripts/validate-release.sh --rollback v0.9.1-oss-sts-r33`
  must report no migration diff. If it reports a diff, stop and use the full
  state-restore procedure above.

## r35 (post-r34 review fixes) — image-only rollback

r35 carries the eight review rounds of fixes on top of r34 (IM in-flight
state, generated-question metadata CAS, creation-failure compensation, queue
probe propagation, desktop updater verification, installer and release-pipeline
hardening). It does not add migrations or change database write semantics; the
schema stays at 142.

- Before deploy: back up `<deploy-root>/.env` and record the current r34 image
  tags/digests.
- Upgrade: change `NORA_IMAGE_TAG` and `NORA_UI_IMAGE_TAG`, then
  `bin/nora-up.sh up -d --no-deps app frontend`. `DOCREADER_IMAGE` stays
  pinned unless a separate docreader rebuild is authorized.
- Rollback: restore the two tag variables, run the same command, and verify
  `/system/info` reports r34 and the DB version is still 142.
- Gate check: `scripts/validate-release.sh --rollback weknora-plus-v0.9.1-r34`
  must report no migration diff. If it reports a diff, stop and use the full
  state-restore procedure above.

## r36 (round-ten review fixes) — image-only rollback

r36 carries the post-r35 review fixes (X-Forwarded-Proto trust restricted to
loopback/private proxy peers, http(s)-only web citation URLs, escaped
attachment failure text, desktop data/path/updater hardening, release-pipeline
fixes). It does not add migrations or change database write semantics; the
schema stays at 142.

- Before deploy: back up `<deploy-root>/.env` and record the current r35 image
  tags/digests.
- Upgrade: change `NORA_IMAGE_TAG` and `NORA_UI_IMAGE_TAG`, then
  `bin/nora-up.sh up -d --no-deps app frontend`. `DOCREADER_IMAGE` stays
  pinned unless a separate docreader rebuild is authorized.
- Rollback: restore the two tag variables, run the same command, and verify
  `/system/info` reports r35 and the DB version is still 142.
- Gate check: `scripts/validate-release.sh --rollback weknora-plus-v0.9.1-r35`
  must report no migration diff. If it reports a diff, stop and use the full
  state-restore procedure above.

## r37 (self-service password reset) — additive migrations; image-only rollback

r37 adds migrations 000143 (`password_reset_tokens`) and 000144
(`session_generation`). Both are additive: a new table and a new column with a
default. The r36 image never references either, so it runs unchanged on the
migrated schema.

- Before deploy: back up `<deploy-root>/.env`, record the current r36 image
  tags/digests, and take a database dump (the app applies migrations on start;
  the dump is the cheap insurance for the first r37 boot).
- Upgrade: change `NORA_IMAGE_TAG` and `NORA_UI_IMAGE_TAG`, then
  `bin/nora-up.sh up -d --no-deps app frontend`. Watch the app log for
  migrations 143/144 to apply; `/system/info` must report r37 and DB 144.
- Rollback: restore the two tag variables, run the same command, and verify
  `/system/info` reports r36. The old image ignores the new table and column,
  so no database restore is needed; the down migrations exist but are not part
  of the rollback path.
- Gate check: `scripts/validate-release.sh --rollback weknora-plus-v0.9.1-r36`
  reports the migration diff; this release deliberately allows it because both
  migrations are additive. If a future migration in the same window is not
  backward-compatible, stop and use the full state-restore procedure above.

## r39 (planned, not yet released) — additive migrations; rollback needs state restore

r39 bundles the pending work on the working tree: email verification,
registration domain allowlist, idempotent upload retries, CAS JWT exchange,
per-tenant/IP upload admission, chunk status writes, STS presign clamping,
startup storage backfill, and web-search credential encryption. It adds
additive migrations 000145 (`knowledges.operation_id` plus a tenant partial
unique index), 000146 (`users.email_verified_at` backfilled for existing users,
and `email_verification_tokens`), and the SQLite counterparts 000060/000061.
No existing column is dropped or rewritten, but two rollback caveats make a
plain image swap unsafe: the r38 binary runs golang-migrate on startup, and
the migration runner refuses a database whose recorded version it does not
know (`no migration found for version 146` / SQLite 61) and aborts startup;
and r39 encrypts the legacy web-search API key / proxy URL, which r38 reads
as plaintext. A rollback therefore needs the steps below.

- **Before deploy:** back up `<deploy-root>/.env`, record the current r38 image
  tags/digests, and take a database dump (the app applies migrations on start).
- **Upgrade:** change `NORA_IMAGE_TAG` and `NORA_UI_IMAGE_TAG`, then
  `bin/nora-up.sh up -d --no-deps app frontend`. Watch the app log for
  migrations 145/146 (SQLite 060/061) to apply; `/system/info` must report
  r39 and DB 146 (SQLite 061), not dirty. Verify a verified-domain
  registration, an idempotent CLI upload retry, and (if CAS is enabled) one
  ticket exchange.
- **Rollback (emergency, image swap with schema kept):** restore the r38 tags
  **and set `AUTO_MIGRATE=false`** for the rolled-back app — with the default
  `true`, startup fails before serving because the r38 migration source tops
  out at 144 while the database records 146. The r38 schema statements ignore
  the new columns and tables. After rolling back, re-enter (or restore from
  the pre-deploy dump) any legacy `web-search-config` values that r39 saved:
  r38 has no decryptor and would use the AES ciphertext as the API key /
  proxy URL. Re-enable `AUTO_MIGRATE` when upgrading again.
- **Preferred rollback:** because of those two edges, the release gate treats
  r39 as a state-restore rollback: restore the pre-deploy database dump along
  with the r38 images, then delete the snapshot only after the stack is
  healthy. Do not delete the migration tooling's `schema_migrations` rows.
- **Gate check:** `scripts/validate-release.sh --rollback weknora-plus-v0.9.1-r38`
  reports the migration diff; since r39 adds migrations, that path requires
  the full state-restore procedure above. The emergency image-swap variant
  (with `AUTO_MIGRATE=false`) is documented for availability incidents where
  restoring the dump is not immediately possible.
- **Drill (staging, 2026-12-14):** both paths were rehearsed against the
  staging database, not just reasoned about.
  - Image swap with `AUTO_MIGRATE=false`: the r38 binary started on the
    146 schema, reported `/health` 200, then completed register, login and a
    knowledge-base read. `AUTO_MIGRATE=true` on the same database exited with
    the documented `no migration found for version 146` error, so the flag is
    not optional.
  - State restore: a `pg_dump -Fc` of the 146 database and the pre-r39
    plain-SQL dump were both restored into fresh databases; r38 ran the same
    smoke checks against the restored 144 database, and
    `schema_migrations` stayed at 144 / `dirty=false`.
  - Restore gotcha: create the target database with `TEMPLATE template0`.
    A database cloned from `template1` already contains the `paradedb`,
    `tiger` and `topology` schemas that the ParadeDB image installs, so the
    dump's `CREATE SCHEMA` statements fail with "already exists". Those three
    errors are the only ones produced by such a restore and are harmless, but
    `psql -v ON_ERROR_STOP=1` aborts on the first one and leaves the database
    empty.
