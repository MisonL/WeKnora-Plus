/**
 * Shared access-token refresh used by both axios and the chat SSE client.
 *
 * Session credentials live in HttpOnly cookies for the web SPA (no token ever
 * reaches page script) and in module memory for the desktop Lite shell. The
 * refresh endpoint rotates the pair; concurrent 401s must queue behind one
 * in-flight /auth/refresh. The SSE handshake runs on raw fetch and cannot use
 * the axios interceptor; both planes call {@link refreshAccessTokenShared}.
 */

import { getApiBaseUrl } from './api-base'
import {
  clearSessionTokens,
  getAccessToken,
  getRefreshToken,
  isDesktopShell,
  setSessionTokens,
} from './authSession'

import {
  AuthSessionChangedError,
  AuthSessionCoordinationError,
  settleLocalLogout,
  readSessionMarker,
  resetSessionCoordinationForTests,
  withSessionMutation,
} from './authSessionCoordination'
export { AuthSessionChangedError } from './authSessionCoordination'

const AUTH_STORAGE_KEYS = [
  'weknora_token',
  'weknora_refresh_token',
  'weknora_user',
  'weknora_tenant',
  'weknora_knowledge_bases',
  'weknora_current_kb',
  'weknora_selected_tenant_id',
  'weknora_selected_tenant_name',
  'weknora_memberships',
] as const

const LEGACY_TOKEN_KEYS = ['weknora_token', 'weknora_refresh_token'] as const

type AuthSession = {
  generation: number
  accessToken: string | null
  refreshToken: string | null
  /** Shared across tabs: changes when another tab logs in/out or rotates. */
  marker: string
}

let sessionGeneration = 0
let activeRefresh: { session: AuthSession; promise: Promise<string> } | null = null

/** Detach pending refreshes when the local session is explicitly ended. */
export function invalidateAuthRefresh() {
  sessionGeneration += 1
  activeRefresh = null
}

function sameSession(a: AuthSession, b: AuthSession): boolean {
  return a.generation === b.generation
    && a.accessToken === b.accessToken
    && a.refreshToken === b.refreshToken
    && a.marker === b.marker
}

function currentSession(): AuthSession {
  return {
    generation: sessionGeneration,
    accessToken: getAccessToken() || null,
    refreshToken: getRefreshToken() || null,
    marker: readSessionMarker(),
  }
}

function assertCurrentSession(session: AuthSession) {
  if (activeRefresh?.session !== session || session.generation !== sessionGeneration) {
    throw new AuthSessionChangedError()
  }
  // Desktop keeps tokens in memory; another tab does not exist, but an
  // explicit logout clears them without waiting for the refresh.
  // Web sessions share cookies across tabs: a marker change means another
  // tab logged in, logged out, or rotated the pair, so this attempt is stale.
  const now = currentSession()
  if (
    now.accessToken !== session.accessToken
    || now.refreshToken !== session.refreshToken
    || now.marker !== session.marker
  ) {
    throw new AuthSessionChangedError()
  }
}

export type TokenRefreshResult = {
  success: boolean
  /** Empty strings mean the server rotated the HttpOnly cookies instead. */
  data?: { token: string; refreshToken: string }
  message?: string
  /** 429 and other transient failures must not be treated as a logout. */
  retryable?: boolean
  /** Server-provided Retry-After, in seconds, for a retryable failure. */
  retryAfterSeconds?: number
  /** HTTP status when the server answered; undefined on network failure. */
  status?: number
}

// A 429 whose Retry-After is short is retried once inline: the sliding-window
// budget usually frees a slot within a second or two, so the user never sees
// the failure. A longer wait is surfaced instead — blocking the request for
// most of a minute would look like a hang.
const MAX_INLINE_RETRY_AFTER_SECONDS = 10

export type RefreshAccessTokenOptions = {
  refresh?: (refreshToken: string) => Promise<TokenRefreshResult>
  messages?: {
    pleaseRelogin: string
    tokenRefreshFailed: string
  }
}

const defaultMessages = {
  pleaseRelogin: 'Please log in again',
  tokenRefreshFailed: 'Token refresh failed',
}

export class AuthRefreshRateLimitedError extends Error {
  constructor(message: string) {
    super(message)
    this.name = 'AuthRefreshRateLimitedError'
  }
}

// The API layer sets `retryable` on a 429; callers that pass through a raw
// request error still carry the non-enumerable `$httpStatus` marker.
function isRetryableRefreshFailure(response: TokenRefreshResult): boolean {
  const status = (response as TokenRefreshResult & { $httpStatus?: number }).$httpStatus
  return response.retryable === true || status === 429
}

export class StreamAuthError extends Error {
  constructor(readonly status: number) {
    super(`HTTP ${status}`)
    this.name = 'StreamAuthError'
  }
}

export function isStreamAuthError(err: unknown): boolean {
  if (!err || typeof err !== 'object') return false
  if (err instanceof StreamAuthError) return true
  return (err as { name?: string }).name === 'StreamAuthError'
}

export function isEmbedPage(): boolean {
  if (typeof window === 'undefined') return false
  return window.location.pathname.startsWith(`${getApiBaseUrl()}/embed/`)
}

export function redirectToLogin() {
  if (typeof window === 'undefined') return
  const loginPath = `${getApiBaseUrl()}/login`
  if (window.location.pathname === loginPath) return
  if (isEmbedPage()) return
  window.location.href = loginPath
}

export function clearAuthStorage() {
  invalidateAuthRefresh()
  clearSessionTokens()
  // settleLocalLogout (not a blind ended-write): when another tab has already
  // established a newer session on the shared marker, this page's failure
  // cleanup is local-only and must not sign that newer session out.
  settleLocalLogout()
  for (const key of AUTH_STORAGE_KEYS) {
    try {
      localStorage.removeItem(key)
    } catch {
      // Storage may be unavailable. Still attempt the remaining keys and
      // allow callers to reject waiting requests and redirect to login.
    }
  }
}

/** Clear this page's session without touching shared storage or its marker. */
function clearPageSessionState() {
  invalidateAuthRefresh()
  clearSessionTokens()
  for (const key of AUTH_STORAGE_KEYS) {
    try {
      localStorage.removeItem(key)
    } catch {
      // Storage may be unavailable.
    }
  }
}

/** Remove the pre-cookie localStorage token keys (upgrade cleanup). */
export function clearLegacyTokenStorage() {
  for (const key of LEGACY_TOKEN_KEYS) {
    try {
      localStorage.removeItem(key)
    } catch {
      // ignore storage errors
    }
  }
}

/**
 * Upgrade a pre-cookie localStorage session into the HttpOnly cookie session.
 *
 * Older builds kept `weknora_refresh_token` in localStorage. On first load
 * after the upgrade, exchange it once through /auth/refresh: the web SPA
 * sends it with the cookie-transport header, so the server rotates the pair
 * and writes the new tokens into cookies only; the desktop shell keeps the
 * returned pair in memory. Either way the legacy keys are removed.
 *
 * The legacy key is retired on every outcome the server may already have
 * processed, including network errors and 5xx: the rotation can succeed
 * server-side while its response is lost, and retrying the old token on a
 * later load would reach the replay detector and revoke every session for the
 * user. Only a 429 — the server rejected the request before processing it —
 * keeps the key for a genuine retry. Losing an unreadable response costs one
 * login; replaying it costs the user all of their sessions.
 */
export async function migrateLegacySession(
  options: { refresh?: (refreshToken: string) => Promise<TokenRefreshResult> } = {},
): Promise<void> {
  try {
    if (!localStorage.getItem('weknora_refresh_token') && !localStorage.getItem('weknora_token')) {
      return
    }
  } catch {
    return
  }
  let sendAttempted = false
  try {
    // The rotation must run under the same cross-tab lock as any other
    // refresh, and the legacy key has to be read *inside* that lock. Two tabs
    // that both saw the key before the lock was free would otherwise present
    // the same refresh token twice: the server treats the second one as a
    // replay and answers by revoking every session for the user.
    await withSessionMutation('refresh', async () => {
      const legacyRefresh = localStorage.getItem('weknora_refresh_token')
      const legacyAccess = localStorage.getItem('weknora_token')
      if (!legacyRefresh) {
        // Another tab upgraded the session while this one waited for the lock.
        if (legacyAccess) clearLegacyTokenStorage()
        return { success: true }
      }
      sendAttempted = true
      const response = options.refresh
        ? await options.refresh(legacyRefresh)
        : await (await import('../api/auth/index')).refreshToken(legacyRefresh)
      if (response.success && isDesktopShell() && response.data?.token) {
        setSessionTokens({
          accessToken: response.data.token,
          refreshToken: response.data.refreshToken || undefined,
        })
      }
      const rateLimited = response.retryable === true
        || response.status === 429
        || (response as TokenRefreshResult & { $httpStatus?: number }).$httpStatus === 429
      // Retire the legacy key before the lock is released: whoever takes the
      // lock next must not find a token that was already rotated. A 429 is
      // the only outcome known to be pre-processing.
      if (!rateLimited) clearLegacyTokenStorage()
      return response
    }, readSessionMarker())
  } catch {
    // The lock itself failed (no request was sent) keeps the keys; a thrown
    // send leaves the outcome unknown, which is the lost-response case — drop
    // the key rather than risk a replay revoke on the next load.
    if (sendAttempted) clearLegacyTokenStorage()
  }
}

export function forceReloginRedirect() {
  clearAuthStorage()
  redirectToLogin()
}

async function defaultRefresh(refreshToken: string): Promise<TokenRefreshResult> {
  const { refreshToken: refreshTokenAPI } = await import('../api/auth/index')
  return refreshTokenAPI(refreshToken || undefined)
}

/**
 * Refresh the access token, de-duplicated within the current session.
 *
 * Only a still-current session can persist tokens or clear credentials on
 * failure. Superseded callers reject without changing the replacement session.
 *
 * The resolved string is the new Bearer token for the desktop shell, or an
 * empty string for cookie sessions (the browser already received the rotated
 * HttpOnly cookies, and callers simply replay without an Authorization header).
 */
export async function refreshAccessTokenShared(
  options: RefreshAccessTokenOptions = {},
): Promise<string> {
  const messages = { ...defaultMessages, ...options.messages }
  const refresh = options.refresh ?? defaultRefresh

  let session: AuthSession
  try {
    session = currentSession()
  } catch (error) {
    forceReloginRedirect()
    throw error
  }

  if (activeRefresh && sameSession(activeRefresh.session, session)) {
    return activeRefresh.promise
  }

  const promise = (async () => {
    // Install the attempt before running code that can fail synchronously.
    await Promise.resolve()
    let committing = false
    try {
      assertCurrentSession(session)
      // The desktop shell must present its refresh token in the body; the web
      // SPA relies on the HttpOnly refresh cookie and sends no token at all.
      if (!session.refreshToken && isDesktopShell()) throw new Error(messages.pleaseRelogin)
      // The cross-tab lock wraps the request itself, so no other tab can log
      // in, log out, or rotate the cookies while this response is applied.
      let result = await withSessionMutation(
        'refresh',
        () => refresh(session.refreshToken ?? ''),
        session.marker,
      )
      // The session may have been replaced while the request was in flight
      // (desktop memory tokens) or right after the lock was released (another
      // tab). A stale response must never be committed to the new session.
      assertCurrentSession(session)
      if (isRetryableRefreshFailure(result)) {
        const waitSeconds = result.retryAfterSeconds
        if (waitSeconds !== undefined && waitSeconds > 0 && waitSeconds <= MAX_INLINE_RETRY_AFTER_SECONDS) {
          await new Promise((resolve) => setTimeout(resolve, waitSeconds * 1000))
          assertCurrentSession(session)
          result = await withSessionMutation(
            'refresh',
            () => refresh(session.refreshToken ?? ''),
            session.marker,
          )
          assertCurrentSession(session)
        }
        if (isRetryableRefreshFailure(result)) {
          throw new AuthRefreshRateLimitedError(result.message || messages.tokenRefreshFailed)
        }
      }
      if (!result.success) throw new Error(result.message || messages.tokenRefreshFailed)
      committing = true
      const newAccess = result.data?.token ?? ''
      const newRefreshToken = result.data?.refreshToken ?? ''
      if (newAccess) setSessionTokens({ accessToken: newAccess })
      if (newRefreshToken) setSessionTokens({ refreshToken: newRefreshToken })
      // Web cookie sessions never hand a token back to page script.
      return isDesktopShell() ? newAccess : ''
    } catch (error) {
      if (error instanceof AuthSessionChangedError) throw error
      if (activeRefresh?.session !== session || session.generation !== sessionGeneration) {
        throw new AuthSessionChangedError()
      }
      // A 429 says "come back shortly", not "your session is over". Clearing
      // it signs out everyone behind that shared address, so leave the
      // session intact and let the caller retry or surface the message. A
      // missing coordination capability is the same class: the server session
      // may well be alive, so do not end the shared marker for it.
      if (error instanceof AuthRefreshRateLimitedError) {
        throw new AuthRefreshRateLimitedError(
          (error as Error).message || messages.tokenRefreshFailed)
      }
      if (error instanceof AuthSessionCoordinationError) {
        clearPageSessionState()
        redirectToLogin()
        throw error
      }
      if (!committing) {
        try {
          assertCurrentSession(session)
        } catch (sessionError) {
          if (sessionError instanceof AuthSessionChangedError) throw sessionError
          // Inaccessible storage keeps the existing fail-closed cleanup policy.
        }
      }
      clearAuthStorage()
      redirectToLogin()
      throw error
    } finally {
      // An old attempt must never release a replacement session's refresh lock.
      if (activeRefresh?.session === session) activeRefresh = null
    }
  })()
  activeRefresh = { session, promise }
  return promise
}

/**
 * Replay an SSE handshake once after a 401. Refresh failure already
 * redirected; a second 401 after a successful refresh is surfaced to the
 * caller without wiping the newly minted session (axios does the same).
 *
 * Returns undefined when a newer send or an abort superseded the replay.
 */
export async function runStreamWithAuthRetry<T>(options: {
  run: (token: string) => Promise<T>
  initialToken: string
  isEmbed: boolean
  isCurrent: () => boolean
  refreshAccessToken: () => Promise<string>
  reloginMessage: string
}): Promise<T | undefined> {
  try {
    return await options.run(options.initialToken)
  } catch (err) {
    if (!isStreamAuthError(err) || options.isEmbed) throw err

    let refreshedToken: string
    try {
      refreshedToken = await options.refreshAccessToken()
    } catch (refreshErr) {
      // A 429 did not end the session: telling the user to log in again would
      // send them through a flow that works and hides the real cause.
      if (refreshErr instanceof AuthRefreshRateLimitedError) throw refreshErr
      throw new Error(options.reloginMessage)
    }

    if (!options.isCurrent()) return undefined

    try {
      return await options.run(refreshedToken)
    } catch (retryErr) {
      if (isStreamAuthError(retryErr)) {
        throw new Error(options.reloginMessage)
      }
      throw retryErr
    }
  }
}

/** Reset module locks between unit tests. */
export function resetAuthRefreshStateForTests() {
  invalidateAuthRefresh()
  clearSessionTokens()
  resetSessionCoordinationForTests()
}
