import assert from 'node:assert/strict'
import test from 'node:test'

import { buildAPIKeyUsageLines } from '../integrations/apiKeyUsage.ts'

// The SystemAdmin overview consumes a flat item shape (no TenantAPIKey scope
// fields), but its limit/counter fields are identical to the tenant list. Both
// views must therefore render the same used/limit/remaining text.
test('system overview renders the same usage lines as the tenant list', () => {
  const fakeTranslate = (key: string, params?: Record<string, number>) =>
    `${key}:${params?.used}/${params?.limit}/${params?.remaining}`

  const lines = buildAPIKeyUsageLines({
    rate_limit_per_minute: 60,
    daily_quota: 500,
    usage: { minute_used: 2, daily_used: 31 },
  }, fakeTranslate)

  assert.deepEqual(lines, [
    { key: 'minute', text: 'integrations.api.apiKeyUsageMinute:2/60/58' },
    { key: 'daily', text: 'integrations.api.apiKeyUsageDaily:31/500/469' },
  ])
})

import {
  createRequestSeqGuard,
  createUsageOverviewController,
  loadUsageOverviewPage,
} from '../integrations/apiKeyUsage.ts'

type OverviewRow = { id: number }

type OverviewResponse = { success: boolean; rows?: OverviewRow[]; hasMore?: boolean; cursor?: number; message?: string }

function overviewHarness(pageSize: number, request: () => Promise<OverviewResponse>) {
  const guard = createRequestSeqGuard()
  const state = {
    guard,
    rows: [] as OverviewRow[],
    hasMore: false,
    cursor: 0,
    error: '',
    loading: false,
    requests: [] as Array<{ limit: number; after: number }>,
  }
  const deps = (more: boolean) => ({
    guard,
    pageSize,
    more,
    currentRows: () => state.rows,
    currentCursor: () => state.cursor,
    request: async (params: { limit: number; after: number }) => {
      state.requests.push(params)
      return request()
    },
    apply: ({ rows, hasMore, cursor }: { rows: OverviewRow[]; hasMore: boolean; cursor: number }) => {
      state.rows = rows
      state.hasMore = hasMore
      state.cursor = cursor
    },
    clearError: () => {
      state.error = ''
    },
    reportError: (message: string) => {
      state.error = message
    },
    setLoading: (loading: boolean) => {
      state.loading = loading
    },
    fallbackError: 'overview failed',
  })
  return { state, deps }
}

test('a refresh replaces the overview rows and a load-more appends to them', async () => {
  const { state, deps } = overviewHarness(2, async () => {
    if (state.requests.length === 1) {
      return { success: true, rows: [{ id: 5 }, { id: 4 }], hasMore: true, cursor: 4 }
    }
    return { success: true, rows: [{ id: 3 }], hasMore: false, cursor: 3 }
  })

  assert.equal(await loadUsageOverviewPage(deps(false)), true)
  assert.deepEqual(state.rows, [{ id: 5 }, { id: 4 }])
  assert.equal(state.hasMore, true)
  assert.equal(state.cursor, 4, 'the cursor of the page on screen is the server next_cursor')
  assert.deepEqual(state.requests, [{ limit: 2, after: 0 }], 'a refresh starts from the newest key')
  assert.equal(state.loading, false)

  assert.equal(await loadUsageOverviewPage(deps(true)), true)
  assert.deepEqual(state.rows, [{ id: 5 }, { id: 4 }, { id: 3 }], 'a continuation keeps the loaded rows')
  assert.equal(state.hasMore, false)
  assert.equal(state.cursor, 3)
  assert.deepEqual(state.requests, [{ limit: 2, after: 0 }, { limit: 2, after: 4 }],
    'a continuation resumes below the cursor returned by the previous page')
})

test('a failed load-more leaves the cursor untouched so the retry asks for the same page again', async () => {
  let calls = 0
  const { state, deps } = overviewHarness(2, async () => {
    calls += 1
    if (calls === 1) return { success: true, rows: [{ id: 5 }, { id: 4 }], hasMore: true, cursor: 4 }
    if (calls === 2) return { success: false, message: 'boom' }
    return { success: true, rows: [{ id: 3 }], hasMore: false, cursor: 3 }
  })

  await loadUsageOverviewPage(deps(false))
  assert.equal(state.cursor, 4)
  assert.equal(await loadUsageOverviewPage(deps(true)), false)
  assert.equal(state.cursor, 4, 'a failed continuation must not move the cursor')
  assert.deepEqual(state.rows, [{ id: 5 }, { id: 4 }])
  assert.equal(state.error, 'boom')

  assert.equal(await loadUsageOverviewPage(deps(true)), true)
  assert.deepEqual(state.requests.map((r) => r.after), [0, 4, 4], 'the retry resumes from the same cursor')
  assert.deepEqual(state.rows, [{ id: 5 }, { id: 4 }, { id: 3 }])
  assert.equal(state.error, '')
})

test('a failing overview load keeps the rows on screen, sets an error and clears it on retry', async () => {
  const { state, deps } = overviewHarness(2, async () => {
    if (state.requests.length === 2) {
      return { success: false, message: 'overview down' }
    }
    return { success: true, rows: [{ id: 1 }], hasMore: false, cursor: 1 }
  })

  assert.equal(await loadUsageOverviewPage(deps(false)), true)
  assert.equal(state.error, '')
  assert.deepEqual(state.rows, [{ id: 1 }])
  assert.equal(state.cursor, 1)

  assert.equal(await loadUsageOverviewPage(deps(false)), false)
  assert.equal(state.error, 'overview down', 'a failed load surfaces an error instead of an empty table')
  assert.deepEqual(state.rows, [{ id: 1 }], 'a failed refresh must not drop the rows already on screen')
  assert.equal(state.cursor, 1)
  assert.equal(state.loading, false)

  assert.equal(await loadUsageOverviewPage(deps(false)), true)
  assert.equal(state.error, '', 'a retry clears the error before the request runs')
  assert.deepEqual(state.rows, [{ id: 1 }])
})

test('a refresh with a missing cursor in the response resets it to the top', async () => {
  const { state, deps } = overviewHarness(2, async () => (
    { success: true, rows: [{ id: 1 }], hasMore: false }
  ))
  state.cursor = 99
  assert.equal(await loadUsageOverviewPage(deps(false)), true)
  assert.deepEqual(state.requests, [{ limit: 2, after: 0 }])
  assert.equal(state.cursor, 0)
})

test('a superseded overview load neither writes rows, reports an error, nor clears the loading flag', async () => {
  const guard = createRequestSeqGuard()
  const first = deferred<OverviewResponse>()
  const second = deferred<OverviewResponse>()
  const queue = [first.promise, second.promise]
  const state = {
    rows: [] as OverviewRow[],
    hasMore: false,
    cursor: 0,
    error: '',
    loading: false,
  }
  const deps = {
    guard,
    pageSize: 2,
    more: false,
    currentRows: () => state.rows,
    currentCursor: () => state.cursor,
    request: () => queue.shift()!,
    apply: ({ rows, hasMore, cursor }: { rows: OverviewRow[]; hasMore: boolean; cursor: number }) => {
      state.rows = rows
      state.hasMore = hasMore
      state.cursor = cursor
    },
    clearError: () => {
      state.error = ''
    },
    reportError: (message: string) => {
      state.error = message
    },
    setLoading: (loading: boolean) => {
      state.loading = loading
    },
    fallbackError: 'overview failed',
  }

  const loadA = loadUsageOverviewPage(deps)
  const loadB = loadUsageOverviewPage(deps)
  assert.equal(state.loading, true)

  first.resolve({ success: true, rows: [{ id: 9 }], hasMore: false })
  assert.equal(await loadA, false)
  assert.equal(state.rows.length, 0, 'a superseded page must not overwrite the rows')
  assert.equal(state.loading, true, 'a superseded finally must not hide the newest spinner')

  second.resolve({ success: true, rows: [{ id: 1 }], hasMore: true, cursor: 1 })
  assert.equal(await loadB, true)
  assert.deepEqual(state.rows, [{ id: 1 }])
  assert.equal(state.hasMore, true)
  assert.equal(state.cursor, 1)
  assert.equal(state.loading, false)
  assert.equal(state.error, '')
})

test('a superseded overview failure is not reported and a thrown newest failure uses its message', async () => {
  // Two overlapping loads: the first failure is superseded by the second load.
  const guard = createRequestSeqGuard()
  const errs: string[] = []
  const first = deferred<{ success: boolean; message?: string }>()
  const second = deferred<{ success: boolean; message?: string }>()
  const queue = [first.promise, second.promise]
  const shared = {
    guard,
    pageSize: 2,
    more: false,
    currentRows: () => [] as OverviewRow[],
    currentCursor: () => 0,
    request: () => queue.shift()!,
    apply: () => {},
    clearError: () => {},
    reportError: (message: string) => errs.push(message),
    setLoading: () => {},
    fallbackError: 'overview failed',
  }
  const loadA = loadUsageOverviewPage(shared)
  const loadB = loadUsageOverviewPage(shared)
  first.resolve({ success: false, message: 'old failure' })
  await loadA
  assert.equal(errs.length, 0, 'the superseded failure must not surface')
  second.resolve({ success: false })
  await loadB
  assert.deepEqual(errs, ['overview failed'], 'a failure without a message uses the fallback')

  // A thrown error from the newest load is reported with the thrown message.
  const { state: thrownState, deps: thrownDeps } = overviewHarness(2, async () => {
    throw new Error('aborted')
  })
  await loadUsageOverviewPage(thrownDeps(false))
  assert.equal(thrownState.error, 'aborted')
  assert.equal(thrownState.loading, false)
})

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((res) => {
    resolve = res
  })
  return { promise, resolve }
}

// The overview table renders one retry button for every failure, so the retry has
// to re-run whichever load failed: a failed continuation must resume from the
// cursor that failed (and append), while a failed refresh restarts from the top.
function controllerHarness(responses: OverviewResponse[]) {
  const rows: OverviewRow[] = []
  let cursor = 0
  let hasMore = false
  let error = ''
  let loading = false
  const requests: Array<{ limit: number; after: number }> = []
  const controller = createUsageOverviewController<OverviewRow>({
    guard: createRequestSeqGuard(),
    pageSize: 2,
    currentRows: () => rows,
    currentCursor: () => cursor,
    request: async ({ limit, after }) => {
      requests.push({ limit, after })
      const next = responses[Math.min(requests.length - 1, responses.length - 1)]
      if (!next) throw new Error('no canned response')
      return next
    },
    apply: (state) => {
      rows.length = 0
      rows.push(...state.rows)
      cursor = state.cursor
      hasMore = state.hasMore
    },
    setError: (message) => {
      error = message
    },
    setLoading: (value) => {
      loading = value
    },
    fallbackError: 'overview failed',
  })
  return { controller, requests, rows, state: () => ({ cursor, hasMore, error, loading }) }
}

test('retry after a failed load-more re-asks for the same cursor and appends', async () => {
  const harness = controllerHarness([
    { success: true, rows: [{ id: 5 }, { id: 4 }], hasMore: true, cursor: 4 },
    { success: false, message: 'page three failed' },
    { success: true, rows: [{ id: 3 }], hasMore: true, cursor: 3 },
  ])

  assert.equal(await harness.controller.refresh(), true)
  assert.equal(await harness.controller.loadMore(), false)
  assert.equal(harness.state().error, 'page three failed')
  assert.deepEqual(harness.rows, [{ id: 5 }, { id: 4 }], 'the failed page keeps what was on screen')

  assert.equal(await harness.controller.retry(), true)
  assert.deepEqual(harness.requests, [
    { limit: 2, after: 0 },
    { limit: 2, after: 4 },
    { limit: 2, after: 4 },
  ], 'the retry replays the failed continuation instead of restarting at the top')
  assert.deepEqual(harness.rows, [{ id: 5 }, { id: 4 }, { id: 3 }])
  assert.equal(harness.state().error, '')
  assert.equal(harness.state().loading, false)
})

test('retry after a failed refresh reloads from the top', async () => {
  const harness = controllerHarness([
    { success: false, message: 'refresh failed' },
    { success: true, rows: [{ id: 9 }], hasMore: false, cursor: 9 },
  ])

  assert.equal(await harness.controller.refresh(), false)
  assert.equal(await harness.controller.retry(), true)
  assert.deepEqual(harness.requests, [{ limit: 2, after: 0 }, { limit: 2, after: 0 }])
  assert.deepEqual(harness.rows, [{ id: 9 }])
  assert.equal(harness.state().error, '')
})

test('a retry with no failed load in the history starts from the top', async () => {
  const harness = controllerHarness([
    { success: true, rows: [{ id: 7 }], hasMore: false, cursor: 7 },
    { success: true, rows: [{ id: 7 }], hasMore: false, cursor: 7 },
  ])
  assert.equal(await harness.controller.refresh(), true)
  assert.equal(await harness.controller.retry(), true)
  assert.deepEqual(harness.requests, [{ limit: 2, after: 0 }, { limit: 2, after: 0 }])
})
