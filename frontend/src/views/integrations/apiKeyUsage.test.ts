import assert from 'node:assert/strict'
import test from 'node:test'

import {
  buildAPIKeyUsageLines,
  createRequestSeqGuard,
  runGuardedListLoad,
  runUsageRefresh,
  runUsageReset,
  summarizeAPIKeyUsage,
  syncEditingKeyRow,
  usageResetNotice,
} from './apiKeyUsage.ts'

test('summarizes used, limit and remaining for both windows', () => {
  const summary = summarizeAPIKeyUsage({
    rate_limit_per_minute: 60,
    daily_quota: 1000,
    usage: { minute_used: 3, daily_used: 42 },
  })

  assert.deepEqual(summary.minute, { used: 3, limit: 60, remaining: 57 })
  assert.deepEqual(summary.daily, { used: 42, limit: 1000, remaining: 958 })
})

test('treats a missing usage object as zero used', () => {
  const summary = summarizeAPIKeyUsage({
    rate_limit_per_minute: 60,
    daily_quota: 1000,
  })

  assert.deepEqual(summary.minute, { used: 0, limit: 60, remaining: 60 })
  assert.deepEqual(summary.daily, { used: 0, limit: 1000, remaining: 1000 })
})

test('omits windows without a configured limit', () => {
  assert.deepEqual(summarizeAPIKeyUsage({}), {})
  assert.deepEqual(summarizeAPIKeyUsage(null), {})

  const minuteOnly = summarizeAPIKeyUsage({
    rate_limit_per_minute: 10,
    daily_quota: 0,
    usage: { minute_used: 1, daily_used: 5 },
  })
  assert.deepEqual(minuteOnly.minute, { used: 1, limit: 10, remaining: 9 })
  assert.equal(minuteOnly.daily, undefined)

  const dailyOnly = summarizeAPIKeyUsage({
    rate_limit_per_minute: 0,
    daily_quota: 20,
    usage: { minute_used: 5, daily_used: 7 },
  })
  assert.equal(dailyOnly.minute, undefined)
  assert.deepEqual(dailyOnly.daily, { used: 7, limit: 20, remaining: 13 })
})

test('clamps remaining at zero when usage exceeds a lowered limit', () => {
  const summary = summarizeAPIKeyUsage({
    rate_limit_per_minute: 5,
    daily_quota: 10,
    usage: { minute_used: 9, daily_used: 10 },
  })

  assert.deepEqual(summary.minute, { used: 9, limit: 5, remaining: 0 })
  assert.deepEqual(summary.daily, { used: 10, limit: 10, remaining: 0 })
})

test('sanitizes negative or non-finite counters to zero', () => {
  const summary = summarizeAPIKeyUsage({
    rate_limit_per_minute: 10,
    daily_quota: 10,
    usage: { minute_used: -4, daily_used: Number.NaN },
  })

  assert.deepEqual(summary.minute, { used: 0, limit: 10, remaining: 10 })
  assert.deepEqual(summary.daily, { used: 0, limit: 10, remaining: 10 })
})

test('builds one localized line per configured window', () => {
  const fakeTranslate = (key: string, params?: Record<string, number>) =>
    `${key}:${params?.used}/${params?.limit}/${params?.remaining}`

  const lines = buildAPIKeyUsageLines({
    rate_limit_per_minute: 60,
    daily_quota: 1000,
    usage: { minute_used: 3, daily_used: 42 },
  }, fakeTranslate)

  assert.deepEqual(lines, [
    { key: 'minute', text: 'integrations.api.apiKeyUsageMinute:3/60/57' },
    { key: 'daily', text: 'integrations.api.apiKeyUsageDaily:42/1000/958' },
  ])
})

test('builds no lines for an unlimited key', () => {
  const lines = buildAPIKeyUsageLines({ rate_limit_per_minute: 0, daily_quota: 0 }, () => 'unused')
  assert.deepEqual(lines, [])
})

test('the request sequence guard keeps only the latest response', () => {
  const guard = createRequestSeqGuard()
  const first = guard.begin()
  const second = guard.begin()
  assert.equal(guard.isCurrent(first), false)
  assert.equal(guard.isCurrent(second), true)

  const third = guard.begin()
  assert.equal(guard.isCurrent(second), false)
  assert.equal(guard.isCurrent(third), true)
})

test('a failed usage refresh after a reset is reported as refreshFailed, not success', () => {
  assert.equal(usageResetNotice('ok'), 'success')
  assert.equal(usageResetNotice('stale'), 'success')
  assert.equal(usageResetNotice('failed'), 'refreshFailed')
})

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

type ListRow = { id: number }

function listHarness() {
  const guard = createRequestSeqGuard()
  const state = {
    guard,
    rows: [] as ListRow[],
    errors: [] as string[],
    loading: false,
    loadingStates: [] as boolean[],
  }
  const deps = (request: () => Promise<{ success: boolean; rows?: ListRow[]; message?: string }>) => ({
    guard,
    request,
    applyRows: (next: ListRow[]) => {
      state.rows = next
    },
    reportError: (message: string) => {
      state.errors.push(message)
    },
    setLoading: (loading: boolean) => {
      state.loading = loading
      state.loadingStates.push(loading)
    },
    fallbackError: 'load failed',
  })
  return { state, deps }
}

test('a stale list response cannot write rows, report, or clear loading', async () => {
  const { state, deps } = listHarness()
  const first = deferred<{ success: boolean; rows?: ListRow[] }>()
  const second = deferred<{ success: boolean; rows?: ListRow[] }>()

  const loadA = runGuardedListLoad(deps(() => first.promise))
  const loadB = runGuardedListLoad(deps(() => second.promise))
  assert.equal(state.loading, true)

  first.resolve({ success: true, rows: [{ id: 1 }] })
  assert.equal(await loadA, false)
  assert.deepEqual(state.rows, [], 'a superseded response must not overwrite rows')
  assert.equal(state.loading, true, 'a superseded finally must not hide the newest load spinner')

  second.resolve({ success: true, rows: [{ id: 2 }] })
  assert.equal(await loadB, true)
  assert.deepEqual(state.rows, [{ id: 2 }])
  assert.equal(state.loading, false)
  assert.deepEqual(state.errors, [])
})

test('a stale list failure is silent and the newest failure is reported', async () => {
  const { state, deps } = listHarness()
  const first = deferred<{ success: boolean; rows?: ListRow[]; message?: string }>()
  const second = deferred<{ success: boolean; rows?: ListRow[]; message?: string }>()

  const loadA = runGuardedListLoad(deps(() => first.promise))
  const loadB = runGuardedListLoad(deps(() => second.promise))

  first.resolve({ success: false, message: 'old failure' })
  assert.equal(await loadA, false)
  assert.deepEqual(state.errors, [], 'the superseded failure must not raise a toast')
  assert.equal(state.loading, true)

  second.resolve({ success: false })
  assert.equal(await loadB, false)
  assert.deepEqual(state.errors, ['load failed'], 'a failure without a message uses the fallback')
  assert.equal(state.loading, false)
})

test('a thrown list request reports the thrown message once', async () => {
  const { state, deps } = listHarness()
  const outcome = await runGuardedListLoad(deps(() => Promise.reject(new Error('network down'))))
  assert.equal(outcome, false)
  assert.deepEqual(state.errors, ['network down'])
  assert.equal(state.loading, false)
})

test('a superseded usage refresh reports stale instead of ok, and a failed one reports failed', async () => {
  const guard = createRequestSeqGuard()
  const slow = deferred<{ success: boolean; rows?: ListRow[] }>()
  const fast = deferred<{ success: boolean; rows?: ListRow[] }>()
  const applied: ListRow[][] = []
  const loadingStates: boolean[] = []
  const deps = (request: () => Promise<{ success: boolean; rows?: ListRow[] }>) => ({
    guard,
    request,
    applyRows: (rows: ListRow[]) => {
      applied.push(rows)
    },
    setLoading: (loading: boolean) => {
      loadingStates.push(loading)
    },
  })

  const first = runUsageRefresh(deps(() => slow.promise))
  const second = runUsageRefresh(deps(() => fast.promise))
  assert.deepEqual(loadingStates, [true, true], 'every refresh turns the loading flag on')
  slow.resolve({ success: true, rows: [{ id: 1 }] })
  assert.equal(await first, 'stale')
  assert.equal(applied.length, 0, 'a stale refresh must not write rows')
  assert.deepEqual(loadingStates, [true, true], 'a stale refresh must not clear the shared loading flag')
  fast.resolve({ success: true, rows: [{ id: 2 }] })
  assert.equal(await second, 'ok')
  assert.deepEqual(applied, [[{ id: 2 }]])
  assert.equal(loadingStates[loadingStates.length - 1], false)

  assert.equal(await runUsageRefresh(deps(async () => ({ success: false }))), 'failed')
  assert.equal(loadingStates[loadingStates.length - 1], false, 'a failed refresh still clears the loading flag')
  assert.equal(await runUsageRefresh(deps(async () => { throw new Error('boom') })), 'failed')
  assert.equal(loadingStates[loadingStates.length - 1], false, 'a thrown refresh still clears the loading flag')
  assert.equal(await runUsageRefresh(deps(async () => ({ success: true, rows: [] }))), 'ok')
})

test('a refresh that supersedes a list load ends the shared loading state', async () => {
  const { state, deps } = listHarness()
  const listReq = deferred<{ success: boolean; rows?: ListRow[]; message?: string }>()
  const refreshReq = deferred<{ success: boolean; rows?: ListRow[] }>()

  const load = runGuardedListLoad(deps(() => listReq.promise))
  assert.equal(state.loading, true)
  const refresh = runUsageRefresh({
    guard: state.guard,
    request: () => refreshReq.promise,
    applyRows: (rows) => {
      state.rows = rows
    },
    setLoading: (loading) => {
      state.loading = loading
      state.loadingStates.push(loading)
    },
  })
  assert.equal(state.loading, true)

  refreshReq.resolve({ success: true, rows: [{ id: 2 }] })
  assert.equal(await refresh, 'ok')
  assert.deepEqual(state.rows, [{ id: 2 }])
  assert.equal(state.loading, false, 'the newest request owns the shared loading flag')

  listReq.resolve({ success: true, rows: [{ id: 1 }] })
  assert.equal(await load, false)
  assert.deepEqual(state.rows, [{ id: 2 }], 'the superseded list response must not overwrite the refresh')
  assert.equal(state.loading, false)
  assert.deepEqual(state.loadingStates, [true, true, false])
  assert.deepEqual(state.errors, [])
})

test('a list load that supersedes a refresh keeps the loading flag until the list lands', async () => {
  const { state, deps } = listHarness()
  const refreshReq = deferred<{ success: boolean; rows?: ListRow[] }>()
  const listReq = deferred<{ success: boolean; rows?: ListRow[]; message?: string }>()

  const refresh = runUsageRefresh({
    guard: state.guard,
    request: () => refreshReq.promise,
    applyRows: (rows) => {
      state.rows = rows
    },
    setLoading: (loading) => {
      state.loading = loading
      state.loadingStates.push(loading)
    },
  })
  const load = runGuardedListLoad(deps(() => listReq.promise))
  assert.equal(state.loading, true)

  refreshReq.resolve({ success: true, rows: [{ id: 2 }] })
  assert.equal(await refresh, 'stale')
  assert.deepEqual(state.rows, [], 'a stale refresh must not write rows after a newer list load began')
  assert.equal(state.loading, true, 'a stale refresh finally must not clear the list spinner')

  listReq.resolve({ success: true, rows: [{ id: 3 }] })
  assert.equal(await load, true)
  assert.deepEqual(state.rows, [{ id: 3 }])
  assert.equal(state.loading, false)
  assert.deepEqual(state.loadingStates, [true, true, false])
})

test('a reset whose follow-up refresh fails reports refreshFailed instead of success', async () => {
  const notices: string[] = []
  const resetErrors: string[] = []
  const outcome = await runUsageReset({
    reset: async () => ({ success: true }),
    refresh: async () => 'failed',
    fallbackError: 'reset failed',
    reportResetError: (message) => resetErrors.push(message),
    reportDone: (notice) => notices.push(notice),
  })
  assert.equal(outcome, 'done')
  assert.deepEqual(notices, ['refreshFailed'])
  assert.equal(resetErrors.length, 0)

  notices.length = 0
  await runUsageReset({
    reset: async () => ({ success: true }),
    refresh: async () => 'ok',
    fallbackError: 'reset failed',
    reportResetError: (message) => resetErrors.push(message),
    reportDone: (notice) => notices.push(notice),
  })
  assert.deepEqual(notices, ['success'])
})

test('a failed reset reports its error and skips the refresh and the done notice', async () => {
  let refreshed = false
  const notices: string[] = []
  const resetErrors: string[] = []
  const outcome = await runUsageReset({
    reset: async () => ({ success: false, message: 'permission denied' }),
    refresh: async () => {
      refreshed = true
      return 'ok'
    },
    fallbackError: 'reset failed',
    reportResetError: (message) => resetErrors.push(message),
    reportDone: (notice) => notices.push(notice),
  })
  assert.equal(outcome, 'failed')
  assert.equal(refreshed, false)
  assert.deepEqual(resetErrors, ['permission denied'])
  assert.equal(notices.length, 0)

  await runUsageReset({
    reset: async () => ({ success: false }),
    refresh: async () => 'ok',
    fallbackError: 'reset failed',
    reportResetError: (message) => resetErrors.push(message),
    reportDone: (notice) => notices.push(notice),
  })
  assert.deepEqual(resetErrors, ['permission denied', 'reset failed'])
})

type DrawerRow = { id: number; used: number }

test('every newest full-list response re-points the open drawer at its own row', () => {
  const drawerB: DrawerRow = { id: 2, used: 10 }

  // The response landed for a different key (a reset of A finished after the
  // operator switched the drawer to B), yet it carries the whole list, so B's
  // fresh row must reach the drawer.
  assert.deepEqual(syncEditingKeyRow(drawerB, [{ id: 1, used: 0 }, { id: 2, used: 20 }]),
    { id: 2, used: 20 }, 'the drawer follows the newest row for the key being edited')

  assert.equal(syncEditingKeyRow(null, [{ id: 2, used: 20 }]), null, 'no drawer, nothing to sync')

  const gone: DrawerRow = { id: 3, used: 5 }
  assert.equal(syncEditingKeyRow(gone, [{ id: 1, used: 0 }]), gone,
    'a row missing from the response stays as it was rather than clearing the drawer')
})
