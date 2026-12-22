import type { TenantAPIKey } from '@/api/tenant'

export interface APIKeyWindowUsage {
  used: number
  limit: number
  remaining: number
}

export interface APIKeyUsageSummary {
  minute?: APIKeyWindowUsage
  daily?: APIKeyWindowUsage
}

type UsageKey = Pick<TenantAPIKey, 'rate_limit_per_minute' | 'daily_quota' | 'usage'>

function safeUsed(value: unknown): number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? Math.floor(value) : 0
}

function windowUsage(used: unknown, limit: number | undefined): APIKeyWindowUsage | undefined {
  const configured = typeof limit === 'number' && Number.isFinite(limit) ? Math.floor(limit) : 0
  if (configured <= 0) return undefined
  const count = safeUsed(used)
  return { used: count, limit: configured, remaining: Math.max(0, configured - count) }
}

/**
 * Turn an API key's raw limits and counters into the per-window figures the
 * management UI renders. Missing counters are the normal cold-start state (no
 * Redis, a restart, or a key that has not been called yet), so they show as 0
 * used rather than being hidden.
 */
export function summarizeAPIKeyUsage(key: UsageKey | null | undefined): APIKeyUsageSummary {
  const usage = key?.usage
  const summary: APIKeyUsageSummary = {}
  const minute = windowUsage(usage?.minute_used, key?.rate_limit_per_minute)
  if (minute) summary.minute = minute
  const daily = windowUsage(usage?.daily_used, key?.daily_quota)
  if (daily) summary.daily = daily
  return summary
}

export interface APIKeyUsageLine {
  key: 'minute' | 'daily'
  text: string
}

type TranslateUsage = (key: string, params: Record<string, number>) => string

/**
 * Render one display line per limited window (used / limit / remaining).
 * Windows without a configured limit are omitted because the throttle never
 * counts them.
 */
export function buildAPIKeyUsageLines(
  key: UsageKey | null | undefined,
  t: TranslateUsage,
): APIKeyUsageLine[] {
  const summary = summarizeAPIKeyUsage(key)
  const lines: APIKeyUsageLine[] = []
  if (summary.minute) {
    lines.push({
      key: 'minute',
      text: t('integrations.api.apiKeyUsageMinute', {
        used: summary.minute.used,
        limit: summary.minute.limit,
        remaining: summary.minute.remaining,
      }),
    })
  }
  if (summary.daily) {
    lines.push({
      key: 'daily',
      text: t('integrations.api.apiKeyUsageDaily', {
        used: summary.daily.used,
        limit: summary.daily.limit,
        remaining: summary.daily.remaining,
      }),
    })
  }
  return lines
}

/**
 * Keep the drawer's row in step with the newest full-list response. Every
 * successful list fetch carries the whole key list, so the key being edited
 * right now can be re-pointed at its fresh row even when the response was
 * triggered for a different key (for example a reset of A that finishes after
 * the operator already switched the drawer to B). A row missing from the
 * response is left as it was rather than closing the drawer.
 */
export function syncEditingKeyRow<T extends { id: number }>(editing: T | null, rows: T[]): T | null {
  if (!editing) return null
  const fresh = rows.find((row) => row.id === editing.id)
  return fresh ?? editing
}

/**
 * Orders overlapping list requests for an API key view. Every request takes a
 * fresh sequence number; a response may only be applied while its number is
 * still the latest, so a slow list load that started before a reset cannot
 * overwrite the usage figures the reset's refresh returned.
 */
export interface RequestSeqGuard {
  begin(): number
  isCurrent(seq: number): boolean
}

export function createRequestSeqGuard(): RequestSeqGuard {
  let latest = 0
  return {
    begin: () => {
      latest += 1
      return latest
    },
    isCurrent: (seq: number) => seq === latest,
  }
}

export type UsageRefreshOutcome = 'ok' | 'failed' | 'stale'

/**
 * A reset is reported as a clean success only when the follow-up refresh
 * actually landed; a failed refresh must surface instead of pretending the
 * drawer shows fresh numbers. A stale outcome means a newer request is already
 * in flight and will update the view itself.
 */
export function usageResetNotice(outcome: UsageRefreshOutcome): 'success' | 'refreshFailed' {
  return outcome === 'failed' ? 'refreshFailed' : 'success'
}

/** Resolve a thrown value to a message, falling back when there is none. */
function resolveErrorMessage(err: unknown, fallback: string): string {
  const message = (err as { message?: unknown } | null)?.message
  return typeof message === 'string' && message.trim() ? message : fallback
}

/**
 * Response of the list-shaped endpoints used by the two API-key views.
 * `success` mirrors the API envelope; `rows` is present only on success.
 */
export interface ListFetchResult<T> {
  success: boolean
  rows?: T[]
  message?: string
}

export interface GuardedListDeps<T> {
  guard: RequestSeqGuard
  request: () => Promise<ListFetchResult<T>>
  /** Writes the rows of the newest request only. */
  applyRows: (rows: T[]) => void
  /** Reports a failed (or superseded) load. Only the newest request reports. */
  reportError: (message: string) => void
  setLoading: (loading: boolean) => void
  fallbackError: string
}

/**
 * Load a key/usage list with the sequence guard applied to the whole life of a
 * request: only the newest request may write rows, report an error, or clear
 * the loading flag, so an overlapping refresh cannot hide the spinner early or
 * drop the newest data. Returns true when this response was still current.
 */
export async function runGuardedListLoad<T>(deps: GuardedListDeps<T>): Promise<boolean> {
  const seq = deps.guard.begin()
  deps.setLoading(true)
  try {
    const result = await deps.request()
    if (!deps.guard.isCurrent(seq)) return false
    if (!result.success || !result.rows) {
      deps.reportError(result.message || deps.fallbackError)
      return false
    }
    deps.applyRows(result.rows)
    return true
  } catch (err) {
    if (deps.guard.isCurrent(seq)) {
      deps.reportError(resolveErrorMessage(err, deps.fallbackError))
    }
    return false
  } finally {
    if (deps.guard.isCurrent(seq)) {
      deps.setLoading(false)
    }
  }
}

export interface UsageRefreshDeps<T> {
  guard: RequestSeqGuard
  request: () => Promise<ListFetchResult<T>>
  applyRows: (rows: T[]) => void
  /**
   * The loading flag shared with the list load. The refresh turns it on when
   * it starts; only the newest request on the guard (list load or refresh)
   * turns it off, so a refresh that supersedes an in-flight list load cannot
   * leave the list spinner stuck.
   */
  setLoading: (loading: boolean) => void
}

/**
 * Refresh one row after a reset (or when its drawer is opened). Like a list
 * load, only the newest request may write rows or clear the loading flag, and
 * the outcome tells the caller whether the view is guaranteed fresh ('ok'),
 * failed ('failed'), or left to a newer request already in flight ('stale').
 */
export async function runUsageRefresh<T>(
  deps: UsageRefreshDeps<T>,
): Promise<UsageRefreshOutcome> {
  const seq = deps.guard.begin()
  deps.setLoading(true)
  try {
    const result = await deps.request()
    if (!deps.guard.isCurrent(seq)) return 'stale'
    if (!result.success || !result.rows) return 'failed'
    deps.applyRows(result.rows)
    return 'ok'
  } catch {
    return deps.guard.isCurrent(seq) ? 'failed' : 'stale'
  } finally {
    if (deps.guard.isCurrent(seq)) {
      deps.setLoading(false)
    }
  }
}

export interface UsageResetDeps {
  /** Calls the reset endpoint; resolves `success=false` with a message on error. */
  reset: () => Promise<ListFetchResult<null>>
  /** Runs the refresh that follows a successful reset. */
  refresh: () => Promise<UsageRefreshOutcome>
  /** Message used when the reset fails without a server message. */
  fallbackError: string
  /** Shown when the reset itself failed. */
  reportResetError: (message: string) => void
  /** Shown when the reset succeeded (possibly with a failed refresh). */
  reportDone: (notice: 'success' | 'refreshFailed') => void
}

/**
 * Reset one key's counters, then refresh so the drawer shows the cleared
 * numbers. The success notice depends on the refresh outcome, so a failed
 * refresh is reported instead of being swallowed.
 */
export async function runUsageReset(deps: UsageResetDeps): Promise<'failed' | 'done'> {
  const reset = await deps.reset()
  if (!reset.success) {
    deps.reportResetError(reset.message || deps.fallbackError)
    return 'failed'
  }
  deps.reportDone(usageResetNotice(await deps.refresh()))
  return 'done'
}

export interface OverviewPageResult<T> {
  success: boolean
  rows?: T[]
  hasMore?: boolean
  /** Keyset cursor for the next page (the server's next_cursor). */
  cursor?: number
  message?: string
}

export interface OverviewPageState<T> {
  rows: T[]
  hasMore: boolean
  /** Cursor the next continuation resumes below. */
  cursor: number
}

export interface OverviewLoadDeps<T> {
  guard: RequestSeqGuard
  pageSize: number
  /** True for the "load more" continuation, false for a refresh from the top. */
  more: boolean
  currentRows: () => T[]
  /** Cursor of the page currently on screen; a continuation resumes below it. */
  currentCursor: () => number
  request: (params: { limit: number; after: number }) => Promise<OverviewPageResult<T>>
  /** Apply one page: a refresh replaces the list, a continuation appends. */
  apply: (state: OverviewPageState<T>) => void
  /** Cleared at the start of a load and set when the newest load fails. */
  clearError: () => void
  /** Reports the newest failure; `failed.more` says which action failed. */
  reportError: (message: string, failed: { more: boolean }) => void
  setLoading: (loading: boolean) => void
  fallbackError: string
}

/**
 * Load one page of the cross-workspace usage overview. Pages are walked by a
 * keyset cursor (id descending): a refresh starts from 0, a continuation asks
 * for keys below the cursor the previous page returned, so keys created or
 * revoked between two requests neither duplicate nor skip an entry. A failed
 * continuation leaves the cursor untouched. The error state is reset for the
 * newest request only, and the loading flag follows the newest request for
 * the same reason as a list load.
 */
export async function loadUsageOverviewPage<T>(
  deps: OverviewLoadDeps<T>,
): Promise<boolean> {
  const seq = deps.guard.begin()
  deps.setLoading(true)
  if (deps.guard.isCurrent(seq)) {
    deps.clearError()
  }
  const after = deps.more ? deps.currentCursor() : 0
  try {
    const result = await deps.request({
      limit: deps.pageSize,
      after,
    })
    if (!deps.guard.isCurrent(seq)) return false
    if (!result.success || !result.rows) {
      deps.reportError(result.message || deps.fallbackError, { more: deps.more })
      return false
    }
    deps.apply({
      rows: deps.more ? [...deps.currentRows(), ...result.rows] : result.rows,
      hasMore: Boolean(result.hasMore),
      cursor: result.cursor ?? after,
    })
    return true
  } catch (err) {
    if (deps.guard.isCurrent(seq)) {
      deps.reportError(resolveErrorMessage(err, deps.fallbackError), { more: deps.more })
    }
    return false
  } finally {
    if (deps.guard.isCurrent(seq)) {
      deps.setLoading(false)
    }
  }
}

export interface UsageOverviewController<T> {
  /** Reload from the newest key (the top of the list). */
  refresh: () => Promise<boolean>
  /** Append the next page below the cursor of the page on screen. */
  loadMore: () => Promise<boolean>
  /** Re-run whichever load failed last; starts from the top when nothing failed. */
  retry: () => Promise<boolean>
}

export interface UsageOverviewDeps<T> {
  guard: RequestSeqGuard
  pageSize: number
  currentRows: () => T[]
  currentCursor: () => number
  request: (params: { limit: number; after: number }) => Promise<OverviewPageResult<T>>
  apply: (state: OverviewPageState<T>) => void
  setError: (message: string) => void
  setLoading: (loading: boolean) => void
  fallbackError: string
}

/**
 * Wire the overview state machine to the three buttons the table shows:
 * refresh (from the top), load more (continue below the cursor on screen) and
 * retry. Retry replays the action that failed, so a failed continuation keeps
 * the rows already on screen and asks for the same cursor instead of
 * collapsing the table back to its first page.
 */
export function createUsageOverviewController<T>(deps: UsageOverviewDeps<T>): UsageOverviewController<T> {
  let lastFailedMore = false
  const run = (more: boolean) => loadUsageOverviewPage<T>({
    guard: deps.guard,
    pageSize: deps.pageSize,
    more,
    currentRows: deps.currentRows,
    currentCursor: deps.currentCursor,
    request: deps.request,
    apply: deps.apply,
    clearError: () => deps.setError(''),
    reportError: (message, failed) => {
      lastFailedMore = failed.more
      deps.setError(message)
    },
    setLoading: deps.setLoading,
    fallbackError: deps.fallbackError,
  })
  return {
    refresh: () => run(false),
    loadMore: () => run(true),
    retry: () => run(lastFailedMore),
  }
}
