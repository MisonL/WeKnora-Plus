import { isDesktopShell } from './authSession'

export const SESSION_MARKER_KEY = 'weknora_auth_session_marker'
const SESSION_LOCK = 'weknora-auth-session'
// Every marker write is mirrored into a per-tab claim key that only that tab
// ever writes. The canonical marker is last-writer-wins, so without Web Locks
// a concurrent writer's value can be overwritten before any reader sees it —
// its storage event then arrives against a marker that no longer matches and
// is dropped as stale. The claim survives the overwrite: a sign-in scans the
// other tabs' claims for an `ending:` written since it started and rejects
// conservatively, closing the lost-update window localStorage cannot
// compare-and-swap.
const CLAIM_PREFIX = `${SESSION_MARKER_KEY}:claim:`
const ownClaimKey = `${CLAIM_PREFIX}${randomId()}`
// The shared marker carries a phase plus a session generation:
//   `active:<gen>:<id>`     — a session was established at generation <gen>;
//   `ending:<ts>:<gen>:<id>` — a logout was dispatched (id identifies the
//                             logout operation) but has not settled; <gen>
//                             is the session it is ending. A legacy two-part
//                             `ending:<ts>:<id>` (no generation) is accepted
//                             for markers written before this format existed.
//   `ended:<gen>:<id>`      — the logout that ended generation <gen> settled.
// The generation lets a tab tell "my session was ended" from "an older
// session was ended after a newer one replaced it" — the two look identical
// without it and the newer session gets signed out by the older logout. The
// `ending:` phase carries it too, so a crash recovery (a sign-in that takes
// over a stale `ending:`) continues the generation sequence instead of
// resetting it to 1.
const ACTIVE_PREFIX = 'active:'
const ENDING_PREFIX = 'ending:'
const ENDED_PREFIX = 'ended:'
// A logout unsettled for longer than the client request timeout cannot still
// be awaiting its response from a live page: the page that wrote it is gone.
// This is evaluated once, when a sign-in starts — never re-evaluated against a
// later clock, so a clock jump mid-request cannot turn a fresh `ending:`
// into a settled one.
const LOGOUT_SETTLE_TIMEOUT_MS = 30_000
let endedInThisPage = false
// The value of the latest end-phase marker write witnessed through a storage
// event while it was still the current marker. A sign-in checks this around
// its request: an end-phase write observed between "request sent" and
// "commit" is evidence of a concurrent logout that the marker re-read may
// already have missed (localStorage has no atomic compare-and-swap, so the
// event stream is the only extra signal a tab gets). Events carrying the
// sign-in's own start state are accounted for and do not reject it.
let foreignEndSignal = ''
// This tab's current session generation. Established when this tab records a
// session (recordMutation) or claims/adopts one when activating a session
// (claimOrAdoptActiveSessionGen); `null` means this tab has not tied itself
// to a generation yet.
let myGen: number | null = null

type MarkerPhase = 'active' | 'ending' | 'ended'
type MarkerInfo = {
  phase: MarkerPhase
  gen: number | null
  /** For `ending:` — the wall-clock stamp written next to the op token. */
  stamp: number | null
  raw: string
}

/** A non-negative integer written in canonical decimal form, or null. */
function parseGenPart(part: string): number | null {
  if (!/^\d+$/.test(part)) return null
  const value = Number(part)
  return Number.isSafeInteger(value) ? value : null
}

function parseMarker(raw: string): MarkerInfo | null {
  if (raw.startsWith(ACTIVE_PREFIX) || raw.startsWith(ENDED_PREFIX)) {
    const phase = raw.startsWith(ACTIVE_PREFIX) ? 'active' : 'ended'
    const rest = raw.slice(phase === 'active' ? ACTIVE_PREFIX.length : ENDED_PREFIX.length)
    const sep = rest.indexOf(':')
    const gen = sep > 0 ? parseGenPart(rest.slice(0, sep)) : null
    return { phase, gen, stamp: null, raw }
  }
  if (raw.startsWith(ENDING_PREFIX)) {
    const rest = raw.slice(ENDING_PREFIX.length)
    // Two shapes are accepted:
    //   `ending:<ts>:<id>`       — the legacy two-part form (no generation);
    //   `ending:<ts>:<gen>:<id>` — the v3 form, <gen> a safe integer.
    // A pre-v3 bundle wrote `ending:<ts>::<id>` (empty generation) when its
    // page had no generation to record; it is accepted as the same
    // no-generation ending so a tab still running a cached older bundle
    // stays visible during a mixed-version window — its fresh ending blocks
    // a sign-in and its stale ending authorizes the takeover, exactly like
    // the legacy form. Everything else is not a marker this module writes
    // (extra segments, a non-numeric generation, an empty operation id):
    // return null, and every consumer treats it as unknown — no takeover,
    // no settle, no block; an unknown foreign claim is dropped in passing.
    const parts = rest.split(':')
    const stamp = parseGenPart(parts[0])
    if (stamp === null) return null
    if (parts.length === 2) {
      if (parts[1] === '') return null
      return { phase: 'ending', gen: null, stamp, raw }
    }
    if (parts.length === 3) {
      if (parts[2] === '') return null
      if (parts[1] === '') {
        return { phase: 'ending', gen: null, stamp, raw }
      }
      const gen = parseGenPart(parts[1])
      if (gen === null) return null
      return { phase: 'ending', gen, stamp, raw }
    }
    return null
  }
  return null
}

function markerIsEnded(marker: string): boolean {
  const info = parseMarker(marker)
  return info !== null && info.phase !== 'active'
}

/**
 * Whether the logout behind this marker had already settled (or there was no
 * pending logout at all) at the moment this was evaluated. Callers must
 * evaluate this when their sign-in STARTS and keep the result: re-evaluating
 * at completion would let a later clock read a logout that was fresh at start
 * as if it had settled before it.
 */
function markerIsSettledEndAtStart(marker: string): boolean {
  if (marker === '') return true
  const info = parseMarker(marker)
  if (!info) return true
  if (info.phase === 'ended') return true
  if (info.phase === 'active') return false
  // `ending:` counts as settled only when it is already older than the client
  // request timeout at evaluation time: the page that wrote it cannot still be
  // awaiting a response.
  return info.stamp !== null && Date.now() - info.stamp >= LOGOUT_SETTLE_TIMEOUT_MS
}

export class AuthSessionChangedError extends Error {
  constructor(message = 'Authentication session changed during token refresh') {
    super(message)
    this.name = 'AuthSessionChangedError'
  }
}

export class AuthSessionCoordinationError extends Error {
  constructor() {
    super('Safe session refresh is unavailable; sign in again using a supported browser over HTTPS')
    this.name = 'AuthSessionCoordinationError'
  }
}

function randomId(): string {
  try {
    return crypto.randomUUID()
  } catch {
    // randomUUID only exists in secure contexts, and an on-premise HTTP
    // deployment is not one. The value is a change detector, not a secret.
    return `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`
  }
}

export function readSessionMarker(): string {
  if (isDesktopShell()) return ''
  try {
    return localStorage.getItem(SESSION_MARKER_KEY) || ''
  } catch {
    throw new AuthSessionCoordinationError()
  }
}

export function isSessionEnded(): boolean {
  if (isDesktopShell()) return false
  if (endedInThisPage) return true
  try {
    return markerIsEnded(readSessionMarker())
  } catch {
    throw new AuthSessionCoordinationError()
  }
}

/**
 * Ended check for read-only UI decisions (applying a response, rendering).
 *
 * Shared storage that cannot be read at all also cannot coordinate: the
 * mutation paths already fail closed in that case, so a render-time check
 * must not turn an unreadable marker into "signed out". Callers that ask this
 * fall back to what the server said about the request itself.
 */
export function sessionEndedBestEffort(): boolean {
  try {
    return isSessionEnded()
  } catch {
    return false
  }
}

/**
 * Whether another tab has established a strictly newer session than the one
 * this tab is holding. A late response computed under the old session must not
 * be applied to it: the shared cookie jar already belongs to the new session.
 */
export function foreignNewerSessionActive(): boolean {
  if (isDesktopShell()) return false
  try {
    const info = parseMarker(readSessionMarker())
    return info !== null
      && info.phase === 'active'
      && info.gen !== null
      && myGen !== null
      && info.gen > myGen
  } catch {
    return false
  }
}

/**
 * Tie this tab to the shared session generation when it activates a session.
 *
 * A sign-in through withSessionMutation('replace') has already written
 * `active:<gen>`, so this tab only adopts that generation. A session that
 * arrived without a marker write — the legacy localStorage session upgraded in
 * place by migrateLegacySession, or a cookie that outlived the marker — has no
 * generation to adopt; the tab claims the next one and writes its own
 * `active:` marker, so a later sign-in in another tab moves the generation
 * past this tab's and the replaced notification reaches this tab too. An ended
 * or pending marker is left untouched (a late /auth/me must not resurrect a
 * session another tab ended), and an active marker written by another tab is
 * adopted, never rewritten.
 */
export function claimOrAdoptActiveSessionGen(): void {
  if (isDesktopShell()) return
  try {
    const raw = readSessionMarker()
    const info = parseMarker(raw)
    if (info !== null && info.phase === 'active' && info.gen !== null) {
      myGen = info.gen
      return
    }
    if (info !== null && info.phase !== 'active') return
    // Empty storage, or an active marker in the untagged legacy shape (no
    // generation yet): claim the next generation so this tab takes part in
    // later replaced notifications.
    myGen = (info !== null && info.gen !== null ? info.gen : (myGen ?? 0)) + 1
    localStorage.setItem(SESSION_MARKER_KEY, `active:${myGen}:${randomId()}`)
    endedInThisPage = false
  } catch {
    // Unreadable storage: nothing to adopt; mutation paths fail closed.
  }
}

/**
 * Snapshot the shared marker's session generation for comparing after an
 * await: if the marker moved to a strictly greater generation in between,
 * another tab replaced this tab's session and a response computed before the
 * replacement must not be applied. Returns null when the marker is not an
 * active phase (no generation to compare) — callers that also check
 * {@link sessionEndedBestEffort} treat that as "ended", not "replaced".
 */
export function snapshotSessionGen(): number | null {
  if (isDesktopShell()) return null
  try {
    const info = parseMarker(readSessionMarker())
    return info !== null && info.phase === 'active' ? info.gen : null
  } catch {
    return null
  }
}

/** Whether the marker's active generation moved past a snapshot. */
export function genSuperseded(snap: number | null): boolean {
  try {
    const info = parseMarker(readSessionMarker())
    if (info === null || info.phase !== 'active' || info.gen === null) return false
    if (snap === null) {
      // No generation was current when the snapshot was taken; any active
      // generation that exists now was established while we were waiting.
      return true
    }
    return info.gen > snap
  } catch {
    return false
  }
}

type SessionEndedListener = () => void
const endedListeners = new Set<SessionEndedListener>()
const replacedListeners = new Set<SessionEndedListener>()

type StorageEventLike = { key?: string | null, newValue?: string | null }
type StorageTarget = {
  addEventListener?: (type: 'storage', handler: (event: StorageEventLike) => void) => void
  removeEventListener?: (type: 'storage', handler: (event: StorageEventLike) => void) => void
}

function notify(listeners: Set<SessionEndedListener>) {
  for (const listener of Array.from(listeners)) {
    try {
      listener()
    } catch {
      // One broken listener must not stop the others.
    }
  }
}

function handleMarkerEvent(event: StorageEventLike): void {
  if (event.key !== SESSION_MARKER_KEY) return
  const incoming = event.newValue || ''
  const info = parseMarker(incoming)
  if (!info) return
  // A storage event can be delivered late — after this tab has already
  // signed in again and written a newer marker. Acting on the stale value
  // would sign out the session that replaced it, so only act while the
  // stored marker still is exactly what this event carries.
  let current = ''
  try {
    current = localStorage.getItem(SESSION_MARKER_KEY) || ''
  } catch {
    // Storage is unreadable: the mutation paths already fail closed
    // without it, and the event cannot be checked against anything.
    return
  }
  if (current !== incoming) return
  if (info.phase !== 'active') foreignEndSignal = incoming
  if (info.phase === 'active') {
    // Another tab established a newer session: this tab's identity snapshot
    // belongs to a cookie jar that no longer exists. The generation
    // bookkeeping deliberately does NOT adopt the new gen here — this tab
    // still knows the session IT established (myGen), which is what lets its
    // own late local cleanup recognize "a newer session exists, stay away"
    // deterministically. Adoption happens only when this tab itself
    // establishes a session (recordMutation / claimOrAdoptActiveSessionGen).
    if (info.gen !== null && myGen !== null && info.gen > myGen) {
      notify(replacedListeners)
    }
    return
  }
  // End phases. A settled `ended:` for a generation strictly older than this
  // tab's session is an older session's logout, not this tab's.
  if (info.phase === 'ended' && info.gen !== null && myGen !== null && info.gen < myGen) {
    return
  }
  // `ending:` applies whenever it is still the current marker: no newer
  // session has replaced it, so every tab still holding the pre-logout
  // session must stop refreshing and drop logged-in state.
  endedInThisPage = true
  notify(endedListeners)
}

// One storage listener serves both watcher sets. Counting is per target
// window: an unsubscribe from one subscription must never remove the listener
// while another subscription (possibly created after a test reset) still
// relies on it.
const targetRefs = new WeakMap<StorageTarget, number>()

function attachMarkerListener(target: StorageTarget): void {
  const refs = (targetRefs.get(target) ?? 0) + 1
  targetRefs.set(target, refs)
  if (refs === 1 && typeof target.addEventListener === 'function') {
    target.addEventListener('storage', handleMarkerEvent)
  }
}

function detachMarkerListener(target: StorageTarget): void {
  const refs = (targetRefs.get(target) ?? 1) - 1
  if (refs > 0) {
    targetRefs.set(target, refs)
    return
  }
  targetRefs.delete(target)
  if (typeof target.removeEventListener === 'function') {
    target.removeEventListener('storage', handleMarkerEvent)
  }
}

/**
 * React to the shared session being ended, here or in another tab.
 *
 * The auth store uses this to drop a logged-in UI that a cross-tab logout
 * invalidated, otherwise the route guard keeps serving a session that the
 * server already revoked. Browsers fire `storage` only in the tabs that did
 * NOT write the marker, which is exactly the notification a logout needs; the
 * writing page is notified directly by the settle functions. Returns the
 * unsubscribe function.
 */
export function onSessionEnded(listener: SessionEndedListener): () => void {
  endedListeners.add(listener)
  const target = (globalThis.window ?? globalThis) as unknown as StorageTarget | undefined
  if (target) attachMarkerListener(target)
  return () => {
    endedListeners.delete(listener)
    if (target) detachMarkerListener(target)
  }
}

/**
 * React to another tab establishing a newer session than this tab holds.
 *
 * The shared cookie jar now belongs to the new session; a tab that keeps its
 * previous user/tenant snapshot would show an identity the next request no
 * longer acts as. The coordination module only fires the event; the store's
 * listener clears the local snapshot (and declines to re-hydrate, so the tab
 * does not silently switch identity mid-use). This tab's own generation
 * bookkeeping stays on the session it established, which keeps its late local
 * cleanup from ending the newer session.
 */
export function onSessionReplaced(listener: SessionEndedListener): () => void {
  replacedListeners.add(listener)
  const target = (globalThis.window ?? globalThis) as unknown as StorageTarget | undefined
  if (target) attachMarkerListener(target)
  return () => {
    replacedListeners.delete(listener)
    if (target) detachMarkerListener(target)
  }
}

/**
 * Record that a logout request is on its way to the server.
 *
 * Returns the operation token and the session generation the logout ends; the
 * same caller must later settle it with {@link settleSessionEnded}. The write
 * happens before the request leaves so no tab in this browser can start a
 * refresh with the pair the logout is about to revoke. The generation rides
 * in the marker so a crash recovery (a sign-in that takes over the stale
 * phase) continues the sequence instead of resetting it.
 */
export function markSessionEnding(): { token: string, gen: number | null } {
  const token = randomId()
  if (isDesktopShell()) return { token, gen: myGen }
  endedInThisPage = true
  let gen: number | null = myGen
  let written = ''
  try {
    const info = parseMarker(readSessionMarker())
    if (info !== null && info.gen !== null) gen = info.gen
  } catch {
    // Unreadable storage: the marker write below fails too; this page still
    // stays signed out via endedInThisPage.
  }
  try {
    written = gen === null
      // No generation to record: write the legacy two-part form so the
      // marker always matches one of the two shapes parseMarker accepts.
      ? `${ENDING_PREFIX}${Date.now()}:${token}`
      : `${ENDING_PREFIX}${Date.now()}:${gen}:${token}`
    localStorage.setItem(SESSION_MARKER_KEY, written)
  } catch {
    // Storage can be blocked; this page must still stay signed out.
    written = ''
  }
  if (written !== '') mirrorClaim(written)
  notify(endedListeners)
  return { token, gen }
}

function writeEnded(gen: number | null): void {
  endedInThisPage = true
  const value = `ended:${gen === null ? '' : gen}:${randomId()}`
  let written = false
  try {
    localStorage.setItem(SESSION_MARKER_KEY, value)
    written = true
  } catch {
    // Storage can be blocked; this page must still stay signed out.
  }
  if (written) mirrorClaim(value)
  notify(endedListeners)
}

/** Mirror a marker value this tab just wrote into its per-tab claim key. */
function mirrorClaim(value: string): void {
  try {
    localStorage.setItem(ownClaimKey, value)
  } catch {
    // Claim mirroring is a race detector, not required state.
  }
}

function storageKeys(): string[] {
  const out: string[] = []
  try {
    const storage = globalThis.localStorage
    const length = storage.length
    if (typeof storage.key !== 'function') return out
    for (let i = 0; i < length; i += 1) {
      const key = storage.key(i)
      if (key) out.push(key)
    }
  } catch {
    // Enumeration unavailable; callers fall back to the canonical checks.
  }
  return out
}

/**
 * An `ending:` marker another tab dispatched during [since, now], if any.
 *
 * The canonical marker is last-writer-wins: without Web Locks a sign-in's
 * `active:` write can overwrite a concurrent logout's `ending:` before any
 * reader (or its queued storage event) ever sees it. The ending survives in
 * the logout tab's claim key, which no other tab writes, so the sign-in scans
 * the foreign claims after committing and rejects conservatively (restoring
 * the ending) when one was written inside its window. Settled/ended and
 * stale claims are removed in passing so claims do not accumulate per page
 * load.
 */
function foreignEndingClaimSince(since: number): string | null {
  let conflict: string | null = null
  for (const key of storageKeys()) {
    if (!key.startsWith(CLAIM_PREFIX) || key === ownClaimKey) continue
    let raw = ''
    try {
      raw = globalThis.localStorage.getItem(key) || ''
    } catch {
      continue
    }
    const info = parseMarker(raw)
    if (info === null || info.phase === 'ended') {
      // Unparsable or already-settled claims are not a live conflict signal;
      // they are removed in passing so claims do not accumulate per page
      // load. An unparsable value is dropped, not honored — no takeover and
      // no rejection can be derived from it either way.
      try { globalThis.localStorage.removeItem(key) } catch { /* ignore */ }
      continue
    }
    if (info.phase !== 'ending' || info.stamp === null) continue
    if (info.stamp >= since) {
      if (conflict === null || (parseMarker(conflict)?.stamp ?? 0) < info.stamp) {
        conflict = raw
      }
      continue
    }
    // Staleness is measured against the sign-in's own start clock (the same
    // wall clock that stamped the claim), never a second read: a clock jump
    // during the scan cannot reclassify a claim. Claims older than the
    // timeout by the start clock belong to crashed tabs that can no longer
    // settle; the canonical marker's own timeout governs those.
    if (since - info.stamp >= LOGOUT_SETTLE_TIMEOUT_MS) {
      try { globalThis.localStorage.removeItem(key) } catch { /* ignore */ }
    }
  }
  return conflict
}

/**
 * Settle a logout this tab dispatched: `ending:<token>` -> `ended:<gen>`.
 *
 * The write only happens when the marker still carries this operation's
 * `ending:` — a login that landed in between (another tab, or a newer session)
 * must not be clobbered by an older logout's bookkeeping. When the outcome is
 * unknown (network failure, timeout) the caller must NOT settle: the logout
 * may still be processed by the server, and claiming it settled would let a
 * sign-in that overlaps it proceed.
 */
export function settleSessionEnded(token: string, gen: number | null): boolean {
  if (isDesktopShell()) return false
  let current = ''
  try {
    current = readSessionMarker()
  } catch {
    return false
  }
  // Only this operation's own `ending:<ts>:<token>` may transition to ended;
  // anything else (another logout's ending, a newer login's active) governs.
  if (!current.startsWith(ENDING_PREFIX) || !current.endsWith(`:${token}`)) return false
  // The generation this logout ends is the one current when the logout was
  // dispatched, captured by the caller at markSessionEnding() time.
  writeEnded(gen)
  return true
}

/**
 * Settle "this tab's session ended" without an in-flight logout to match.
 *
 * Used by local cleanup paths (store logout after the API call, refresh
 * failure). The write is skipped when another tab has already established a
 * newer session: an older page's cleanup must never sign that newer session
 * out of the shared marker.
 */
export function settleLocalLogout(): void {
  if (isDesktopShell()) {
    endedInThisPage = true
    return
  }
  let info: MarkerInfo | null = null
  try {
    info = parseMarker(readSessionMarker())
  } catch {
    endedInThisPage = true
    return
  }
  if (info === null) {
    endedInThisPage = true
    return
  }
  if (info.phase === 'active') {
    // Only a session this tab can claim (generation at or below the one it
    // established, or a legacy marker without a generation) may be ended by
    // local cleanup. Anything newer belongs to another tab's sign-in.
    if (info.gen !== null && (myGen === null || info.gen > myGen)) {
      endedInThisPage = true
      return
    }
    writeEnded(info.gen)
    return
  }
  // `ending:` — an API logout is (or was) in flight; its own settle path owns
  // the transition. `ended:` — already settled. Either way only the local
  // signal is set.
  endedInThisPage = true
}

export function markSessionEnded(): void {
  if (isDesktopShell()) return
  writeEnded(myGen)
}

function recordMutation(): string {
  if (isDesktopShell()) return ''
  const info = (() => {
    try {
      return parseMarker(readSessionMarker())
    } catch {
      return null
    }
  })()
  // A new session always sits on a strictly higher generation than whatever
  // the marker last described — an ended session, a pending logout (whose
  // `ending:` carries the generation it was ending: taking over a crashed
  // logout must continue the sequence, not reset it), or a concurrent login's
  // session (the last writer holds the shared cookie jar).
  myGen = (info !== null && info.gen !== null ? info.gen : (myGen ?? 0)) + 1
  const marker = `active:${myGen}:${randomId()}`
  try {
    localStorage.setItem(SESSION_MARKER_KEY, marker)
    endedInThisPage = false
  } catch {
    throw new AuthSessionCoordinationError()
  }
  return marker
}

/** Reset in-page state between unit tests. */
export function resetSessionCoordinationForTests(): void {
  endedInThisPage = false
  foreignEndSignal = ''
  myGen = null
  // targetRefs is intentionally NOT reset: it is keyed by the target window,
  // and a fresh target per test gets its own count. Zeroing a shared global
  // here let a pre-reset subscription's unsubscribe remove the listener a
  // post-reset subscription still depended on.
}

/** Facts a sign-in request must carry into its HTTP call. */
export type SessionMutationFacts = {
  /**
   * True only for a 'replace' that is taking over a stale `ending:` — a
   * logout dispatched earlier whose outcome was never observed. The server
   * advances the session generation for such a sign-in so the old logout,
   * fenced on its own generation, cannot revoke the new session when it
   * lands late.
   */
  takeover: boolean
}

/**
 * Run one operation that sets or clears the session cookies.
 *
 * The lock has to cover the response: browsers apply Set-Cookie before the
 * promise resolves, so checking a marker afterwards cannot undo a cookie a
 * stale request already wrote. Refresh, login and logout therefore share one
 * exclusive Web Lock; with the lock held, the whole read-decide-commit for a
 * sign-in is atomic against other tabs.
 *
 * A sign-in that races a logout is resolved conservatively by marker phase,
 * not by asking the server: a probe answer of "authenticated" cannot prove
 * that a logout dispatched but not yet processed will not revoke the new
 * session right after it. The sign-in decides ONLY from facts established
 * when it started (settledAtStart) and from the marker being unchanged at
 * completion; an `ending:` that was fresh at start never counts as settled,
 * no matter what the clock says later. Without Web Locks the read-decide-
 * commit is not atomic across tabs, so a concurrent logout's storage event
 * (foreignEndSignal) is checked as a second, asynchronous witness before the
 * commit; the server's session-generation fencing remains the final backstop.
 */
export async function withSessionMutation<T extends { success?: boolean; device_verification_required?: boolean }>(
  kind: 'refresh' | 'replace' | 'logout',
  send: (facts: SessionMutationFacts) => Promise<T>,
  expectedMarker?: string,
): Promise<T> {
  if (isDesktopShell()) return send({ takeover: false })
  const run = async (): Promise<T> => {
    if (expectedMarker !== undefined && readSessionMarker() !== expectedMarker) {
      throw new AuthSessionChangedError()
    }
    if (kind === 'refresh') {
      // A logout (this tab or another, via the shared marker) must never be
      // undone by a refresh triggered from a lingering 401.
      if (isSessionEnded()) throw new AuthSessionChangedError()
      // Prove shared storage is writable before sending a rotating request:
      // the lock only serializes tabs that use the same storage.
      try { localStorage.setItem(SESSION_MARKER_KEY, readSessionMarker()) } catch {
        throw new AuthSessionCoordinationError()
      }
    }
    // Facts established when the sign-in STARTS; never re-derived later.
    const markerBefore = kind === 'replace' ? readSessionMarker() : ''
    const settledAtStart = kind === 'replace' ? markerIsSettledEndAtStart(markerBefore) : false
    const startedAtMs = kind === 'replace' ? Date.now() : 0
    let takeover = false
    if (kind === 'replace') {
      // A logout dispatched moments ago (fresh `ending:`) may still be on its
      // way to the server; signing in on top of it would mint a session that
      // the in-flight revoke can tear down. Reject before sending anything —
      // the server would otherwise see a sign-in it has to revoke. Only an
      // already-settled end (`ended:`, or an `ending:` older than the request
      // timeout) is a deliberate re-login.
      if (markerIsEnded(markerBefore) && !settledAtStart) {
        throw new AuthSessionChangedError(
          'A previous sign-out is still settling; try again shortly')
      }
      // Taking over a stale `ending:` is a crash recovery: the logout's
      // outcome is unknown and its request may still be in flight. The
      // server fences it out by advancing the session generation, which the
      // send callback signals through {@link SessionMutationFacts.takeover}.
      // A settled `ended:` needs no fence — its logout already completed.
      takeover = parseMarker(markerBefore)?.phase === 'ending'
      foreignEndSignal = ''
    }
    let logoutToken: string | null = null
    let logoutGen: number | null = null
    if (kind === 'logout') {
      const ending = markSessionEnding()
      logoutToken = ending.token
      logoutGen = ending.gen
    }
    let result: T
    try {
      result = await send({ takeover })
    } catch (error) {
      // The outcome is unknown (the request may or may not have reached the
      // server and may still be processed there). Leave `ending:` unsettled:
      // claiming a settled end would let a sign-in that overlaps the unknown
      // logout proceed. A later sign-in may take over only once the marker is
      // older than the request timeout (evaluated at that sign-in's start).
      throw error
    }
    if (kind === 'logout' && logoutToken !== null) {
      settleSessionEnded(logoutToken, logoutGen)
    }
    if (kind === 'replace' && result.success === true) {
      if (result.device_verification_required === true) {
        // The password was accepted but the session waits for a mailed code;
        // no session was minted, so claiming the shared marker here would
        // make other tabs believe their session was replaced.
        foreignEndSignal = ''
        return result
      }
      // A logout observed at any point of the sign-in window — through the
      // marker, or through its storage event while it was current — rejects
      // the sign-in, with one exception: a logout that was already settled
      // when the sign-in started AND whose marker has not moved since is a
      // deliberate re-login the user asked for. A concurrent login (another
      // active marker, or an empty marker) is not an end and does not reject;
      // the last writer holds the shared cookie jar.
      const markerAfter = readSessionMarker()
      const witnessedEnd = foreignEndSignal !== '' && foreignEndSignal !== markerBefore
      const endObserved = markerIsEnded(markerAfter)
      foreignEndSignal = ''
      if (witnessedEnd || (endObserved && !(settledAtStart && markerAfter === markerBefore))) {
        throw new AuthSessionChangedError(
          'The session was ended by another request while signing in')
      }
      // localStorage has no compare-and-swap; another tab's write can land
      // between the validation above and our commit. Re-read as late as
      // possible and refuse to clobber an end phase that just appeared —
      // overwriting it would hide a concurrent logout behind a fresh active
      // marker (its storage event is still queued and would arrive too late).
      // Under Web Locks this re-read always equals markerAfter.
      const justBefore = readSessionMarker()
      if (justBefore !== markerAfter && markerIsEnded(justBefore)) {
        endedInThisPage = true
        throw new AuthSessionChangedError(
          'The session was ended by another request while signing in')
      }
      const own = recordMutation()
      // The read above and this write are not atomic on localStorage without
      // Web Locks: another tab's end-phase write can land in between and lose
      // the race. Its storage event is the surviving witness — checked above
      // via foreignEndSignal; the re-read here closes the same window for
      // writes that happened before the event dispatch.
      const current = readSessionMarker()
      if (current === own) {
        // Under Web Locks no other tab can have written during this window;
        // the claim scan is a no-op there and only costs a key enumeration.
        if (foreignEndingClaimSince(startedAtMs) !== null) {
          // A concurrent logout was overwritten by our active marker before
          // anyone saw it. Our write hides it from every reader and its
          // storage event is stale on arrival, so restore the ending phase
          // and reject: the retry runs after that logout settles. If another
          // write landed since ours, the marker no longer describes this
          // sign-in and restoring would clobber it — leave it alone.
          const now = readSessionMarker()
          if (now === own) {
            const ending = foreignEndingClaimSince(startedAtMs)
            if (ending !== null) {
              try { localStorage.setItem(SESSION_MARKER_KEY, ending) } catch { /* best effort */ }
            }
          }
          endedInThisPage = true
          throw new AuthSessionChangedError(
            'The session was ended by another request while signing in')
        }
        return result
      }
      if (markerIsEnded(current)) {
        endedInThisPage = true
        throw new AuthSessionChangedError(
          'The session was ended by another request while signing in')
      }
      // A different active marker means another tab signed in concurrently;
      // that is not an end, and the last writer holds the shared cookie jar.
    }
    return result
  }
  const locks = globalThis.navigator?.locks
  if (!locks) {
    if (kind === 'refresh') throw new AuthSessionCoordinationError()
    return run()
  }
  return locks.request(SESSION_LOCK, { mode: 'exclusive' }, run)
}
