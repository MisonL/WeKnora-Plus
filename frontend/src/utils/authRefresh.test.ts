import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

import {
  AuthRefreshRateLimitedError,
  StreamAuthError,
  clearAuthStorage,
  forceReloginRedirect,
  isStreamAuthError,
  migrateLegacySession,
  refreshAccessTokenShared,
  resetAuthRefreshStateForTests,
  runStreamWithAuthRetry,
  type TokenRefreshResult,
} from './authRefresh.ts'
import {
  getAccessToken,
  getRefreshToken,
  resetDesktopShellDetectionForTests,
  setSessionTokens,
} from './authSession.ts'

type Store = Record<string, string>
type StorageEventStub = { key?: string | null, newValue?: string | null }

function installBrowser(pathname = '/chat', opts: { desktop?: boolean } = {}) {
  const store: Store = {}
  Object.defineProperty(globalThis, 'localStorage', {
    value: {
      getItem: (key: string) => (key in store ? store[key] : null),
      setItem: (key: string, value: string) => {
        store[key] = String(value)
      },
      removeItem: (key: string) => {
        delete store[key]
      },
      get length() {
        return Object.keys(store).length
      },
      key: (index: number) => Object.keys(store)[index] ?? null,
    },
    configurable: true,
    writable: true,
  })
  const location = { pathname, href: `http://localhost${pathname}` }
  const storageHandlers = new Set<(event: StorageEventStub) => void>()
  const win: Record<string, unknown> = {
    location,
    // Another tab's write reaches this page as a `storage` event.
    addEventListener: (type: string, handler: (event: StorageEventStub) => void) => {
      if (type === 'storage') storageHandlers.add(handler)
    },
    removeEventListener: (type: string, handler: (event: StorageEventStub) => void) => {
      if (type === 'storage') storageHandlers.delete(handler)
    },
  }
  if (opts.desktop) {
    win.go = { main: { App: { GetAutoSetupToken: () => Promise.resolve('native-token') } } }
  }
  Object.defineProperty(globalThis, 'window', {
    value: win,
    configurable: true,
    writable: true,
  })
  // isDesktopShell snapshots the Wails bridge at module load; re-evaluate
  // against this test's window stub.
  resetDesktopShellDetectionForTests()
  // Same-tab serialization like the browser's exclusive Web Lock. Cross-tab
  // ordering is covered in authSessionCoordination.test.ts.
  let tail: Promise<unknown> = Promise.resolve()
  const locks = {
    request: (_name: string, _options: unknown, run: () => Promise<unknown>) => {
      const result = tail.then(run)
      tail = result.catch(() => undefined)
      return result
    },
  }
  Object.defineProperty(globalThis, 'navigator', {
    value: { locks },
    configurable: true,
    writable: true,
  })
  return {
    store,
    location,
    dispatchStorage: (key: string, newValue: string | null) => {
      for (const handler of Array.from(storageHandlers)) handler({ key, newValue })
    },
  }
}

test.afterEach(() => {
  resetAuthRefreshStateForTests()
})

test('isStreamAuthError matches the class and name-only wrappers', () => {
  assert.equal(isStreamAuthError(new StreamAuthError(401)), true)
  assert.equal(isStreamAuthError({ name: 'StreamAuthError', message: 'HTTP 401' }), true)
  assert.equal(isStreamAuthError(new Error('HTTP 401')), false)
  assert.equal(isStreamAuthError('HTTP 401'), false)
})

test('web cookie refresh sends no token, shares one call, and never writes localStorage', async () => {
  const { store } = installBrowser()
  store.weknora_selected_tenant_id = '9'
  let calls = 0
  let seenToken: string | null = null
  let release!: (value: TokenRefreshResult) => void
  const pending = new Promise<TokenRefreshResult>((resolve) => {
    release = resolve
  })
  const refresh = async (refreshToken: string) => {
    calls += 1
    seenToken = refreshToken
    return pending
  }

  const first = refreshAccessTokenShared({ refresh })
  // The request now runs inside the session lock, so give its holder one turn.
  await new Promise((resolve) => setImmediate(resolve))
  const second = refreshAccessTokenShared({ refresh })
  assert.equal(calls, 1)

  release({ success: true, data: { token: '', refreshToken: '' } })
  assert.deepEqual(await Promise.all([first, second]), ['', ''])
  assert.equal(calls, 1)
  assert.equal(seenToken, '')
  assert.equal(store.weknora_token, undefined)
  assert.equal(store.weknora_refresh_token, undefined)
  assert.equal(store.weknora_selected_tenant_id, '9')
})

test('web sessions never hand a token back even if the response carries one', async () => {
  installBrowser()
  const token = await refreshAccessTokenShared({
    refresh: async () => ({ success: true, data: { token: 'leak', refreshToken: 'leak-r' } }),
  })
  assert.equal(token, '')
  assert.equal(getAccessToken(), '')
  assert.equal(getRefreshToken(), '')
})

test('desktop refresh posts its in-memory refresh token and keeps the new pair in memory', async () => {
  const { store } = installBrowser('/chat', { desktop: true })
  setSessionTokens({ accessToken: 'access-1', refreshToken: 'rt-1' })
  let calls = 0
  let seenToken = ''
  let release!: (value: TokenRefreshResult) => void
  const pending = new Promise<TokenRefreshResult>((resolve) => {
    release = resolve
  })
  const refresh = async (refreshToken: string) => {
    calls += 1
    seenToken = refreshToken
    return pending
  }

  const first = refreshAccessTokenShared({ refresh })
  // The request now runs inside the session lock, so give its holder one turn.
  await new Promise((resolve) => setImmediate(resolve))
  const second = refreshAccessTokenShared({ refresh })
  assert.equal(calls, 1)

  release({ success: true, data: { token: 'access-2', refreshToken: 'rt-2' } })
  assert.deepEqual(await Promise.all([first, second]), ['access-2', 'access-2'])
  assert.equal(seenToken, 'rt-1')
  assert.equal(getAccessToken(), 'access-2')
  assert.equal(getRefreshToken(), 'rt-2')
  assert.equal(store.weknora_token, undefined)
  assert.equal(store.weknora_refresh_token, undefined)
})

test('desktop refresh without an in-memory refresh token clears state and redirects', async () => {
  const { store, location } = installBrowser('/chat', { desktop: true })
  store.weknora_user = '{}'
  store.weknora_selected_tenant_id = '9'

  await assert.rejects(
    () => refreshAccessTokenShared({
      refresh: async () => {
        throw new Error('should not refresh')
      },
      messages: { pleaseRelogin: 'please-relogin', tokenRefreshFailed: 'refresh-failed' },
    }),
    (err: unknown) => err instanceof Error && err.message === 'please-relogin',
  )
  assert.equal(store.weknora_user, undefined)
  assert.equal(store.weknora_selected_tenant_id, undefined)
  assert.equal(location.href, '/login')
})

test('a rate-limited refresh keeps the session instead of logging the user out', async () => {
  const { store, location } = installBrowser()
  store.weknora_user = '{}'
  store.weknora_selected_tenant_id = '9'

  const rateLimited = { $httpStatus: 429 }
  await assert.rejects(
    () => refreshAccessTokenShared({
      refresh: async () => ({ success: false, message: 'too many requests', ...rateLimited } as any),
    }),
    /too many requests/,
  )
  assert.equal(store.weknora_user, '{}')
  assert.equal(store.weknora_selected_tenant_id, '9')
  assert.equal(location.href, 'http://localhost/chat', 'a retryable 429 must not navigate to /login')
})

test('a failed refresh clears local session state and redirects', async () => {
  const { store, location } = installBrowser()
  store.weknora_user = '{}'
  store.weknora_selected_tenant_id = '9'

  await assert.rejects(
    () => refreshAccessTokenShared({
      refresh: async () => ({ success: false, message: 'revoked' }),
    }),
    /revoked/,
  )
  assert.equal(store.weknora_user, undefined)
  assert.equal(store.weknora_selected_tenant_id, undefined)
  assert.equal(location.href, '/login')
})

async function settleRefreshes(promises: Promise<string>[]) {
  let timer: ReturnType<typeof setTimeout> | undefined
  try {
    return await Promise.race([
      Promise.allSettled(promises),
      new Promise<never>((_, reject) => {
        timer = setTimeout(() => reject(new Error('refresh callers did not settle')), 1000)
      }),
    ])
  } finally {
    clearTimeout(timer)
  }
}

function deferredRefresh() {
  let resolve!: (result: TokenRefreshResult) => void
  let reject!: (error: Error) => void
  const promise = new Promise<TokenRefreshResult>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function assertSessionChanged(result: PromiseSettledResult<string>) {
  assert.equal(result.status, 'rejected')
  if (result.status === 'rejected') {
    assert.equal(result.reason.name, 'AuthSessionChangedError')
  }
}

for (const outcome of ['success', 'failure'] as const) {
  test(`stale refresh ${outcome} leaves a replacement session intact`, async () => {
    const { location } = installBrowser('/chat', { desktop: true })
    setSessionTokens({ accessToken: 'A-expired', refreshToken: 'A-refresh' })
    const old = deferredRefresh()
    const settled = settleRefreshes([
      refreshAccessTokenShared({ refresh: () => old.promise }),
      refreshAccessTokenShared({ refresh: () => old.promise }),
    ])
    await new Promise((resolve) => setImmediate(resolve))

    // A new login replaces the in-memory pair while the old refresh is in flight.
    setSessionTokens({ accessToken: 'B-access', refreshToken: 'B-refresh' })
    if (outcome === 'success') {
      old.resolve({ success: true, data: { token: 'A-new', refreshToken: 'A-new-refresh' } })
    } else {
      old.reject(new Error('old session revoked'))
    }

    for (const result of await settled) assertSessionChanged(result)
    assert.equal(getAccessToken(), 'B-access')
    assert.equal(getRefreshToken(), 'B-refresh')
    assert.equal(location.href, 'http://localhost/chat')
  })
}

test('replacement-session callers share their own refresh even after the old one finishes', async () => {
  installBrowser('/chat', { desktop: true })
  setSessionTokens({ accessToken: 'A-expired', refreshToken: 'A-refresh' })
  const old = deferredRefresh()
  const oldSettled = settleRefreshes([
    refreshAccessTokenShared({ refresh: () => old.promise }),
    refreshAccessTokenShared({ refresh: () => old.promise }),
  ])
  await new Promise((resolve) => setImmediate(resolve))

  setSessionTokens({ accessToken: 'B-expired', refreshToken: 'B-refresh' })
  const current = deferredRefresh()
  let calls = 0
  const refresh = async (refreshToken: string) => {
    assert.equal(refreshToken, 'B-refresh')
    calls += 1
    return current.promise
  }
  const first = refreshAccessTokenShared({ refresh })
  const second = refreshAccessTokenShared({ refresh })
  await new Promise((resolve) => setImmediate(resolve))
  old.resolve({ success: true, data: { token: 'A-new', refreshToken: 'A-new-refresh' } })
  for (const result of await oldSettled) assertSessionChanged(result)

  const third = refreshAccessTokenShared({ refresh })
  current.resolve({ success: true, data: { token: 'B-new', refreshToken: 'B-new-refresh' } })
  assert.deepEqual(await Promise.all([first, second, third]), ['B-new', 'B-new', 'B-new'])
  assert.equal(calls, 1)
  assert.equal(getAccessToken(), 'B-new')
  assert.equal(getRefreshToken(), 'B-new-refresh')
})

test('an old failure cannot clear a newer completed refresh', async () => {
  const { location } = installBrowser('/chat', { desktop: true })
  setSessionTokens({ accessToken: 'A', refreshToken: 'A-refresh' })
  const old = deferredRefresh()
  const oldSettled = settleRefreshes([refreshAccessTokenShared({ refresh: () => old.promise })])
  await new Promise((resolve) => setImmediate(resolve))
  setSessionTokens({ accessToken: 'B', refreshToken: 'B-refresh' })
  assert.equal(await refreshAccessTokenShared({
    refresh: async () => ({ success: true, data: { token: 'B-new', refreshToken: 'B-new-refresh' } }),
  }), 'B-new')
  old.reject(new Error('A failed late'))
  assertSessionChanged((await oldSettled)[0])
  assert.equal(getAccessToken(), 'B-new')
  assert.equal(getRefreshToken(), 'B-new-refresh')
  assert.equal(location.href, 'http://localhost/chat')
})

test('logout invalidates a refresh even if the same credentials are restored', async () => {
  const { location } = installBrowser('/chat', { desktop: true })
  setSessionTokens({ accessToken: 'access', refreshToken: 'refresh' })
  const old = deferredRefresh()
  const settled = settleRefreshes([refreshAccessTokenShared({ refresh: () => old.promise })])
  await new Promise((resolve) => setImmediate(resolve))
  clearAuthStorage()
  setSessionTokens({ accessToken: 'access', refreshToken: 'refresh' })
  old.resolve({ success: true, data: { token: 'old-result', refreshToken: 'old-result-refresh' } })
  assertSessionChanged((await settled)[0])
  assert.equal(getAccessToken(), 'access')
  assert.equal(location.href, 'http://localhost/chat')
})

test('a refresh cannot restore credentials after logout', async () => {
  installBrowser('/chat', { desktop: true })
  setSessionTokens({ accessToken: '', refreshToken: 'refresh' })
  const old = deferredRefresh()
  const settled = settleRefreshes([refreshAccessTokenShared({ refresh: () => old.promise })])
  await new Promise((resolve) => setImmediate(resolve))
  clearAuthStorage()
  old.resolve({ success: true, data: { token: 'old-result', refreshToken: 'old-result-refresh' } })
  assertSessionChanged((await settled)[0])
  assert.equal(getAccessToken(), '')
  assert.equal(getRefreshToken(), '')
})

test('changing only the access token also supersedes a pending refresh', async () => {
  installBrowser('/chat', { desktop: true })
  setSessionTokens({ accessToken: 'access', refreshToken: 'refresh' })
  const old = deferredRefresh()
  const settled = settleRefreshes([refreshAccessTokenShared({ refresh: () => old.promise })])
  await new Promise((resolve) => setImmediate(resolve))
  setSessionTokens({ accessToken: 'replacement-access' })
  old.resolve({ success: true, data: { token: 'old-result', refreshToken: 'old-result-refresh' } })
  assertSessionChanged((await settled)[0])
  assert.equal(getAccessToken(), 'replacement-access')
})

test('cleanup failure still rejects every queued caller and attempts the other keys', async () => {
  const { store, location } = installBrowser()
  store.weknora_user = '{}'
  store.weknora_selected_tenant_id = '9'
  const removeItem = localStorage.removeItem
  localStorage.removeItem = (key: string) => {
    if (key === 'weknora_token') throw new DOMException('Storage access denied', 'SecurityError')
    removeItem(key)
  }
  let fail!: (error: Error) => void
  const pending = new Promise<never>((_, reject) => { fail = reject })
  const refreshError = new Error('refresh provider failed')
  const first = refreshAccessTokenShared({ refresh: () => pending })
  const second = refreshAccessTokenShared({ refresh: () => pending })
  const settled = settleRefreshes([first, second])
  fail(refreshError)

  for (const result of await settled) {
    assert.deepEqual(result, { status: 'rejected', reason: refreshError })
  }
  assert.equal(store.weknora_selected_tenant_id, undefined)
  assert.equal(location.href, '/login')

  localStorage.removeItem = removeItem
  store.weknora_user = '{}'
  // A failed refresh ends the shared session; only a fresh login (which
  // records a new active marker) may refresh again.
  const [ended] = await settleRefreshes([refreshAccessTokenShared({
    refresh: async () => ({ success: true, data: { token: '', refreshToken: '' } }),
  })])
  assertSessionChanged(ended)
  // Only a real sign-in (the replace path the login API uses) may re-open the
  // shared session for refreshing.
  const { withSessionMutation } = await import('./authSessionCoordination.ts')
  await withSessionMutation('replace', async () => ({ success: true }))
  const [retry] = await settleRefreshes([refreshAccessTokenShared({
    refresh: async () => ({ success: true, data: { token: '', refreshToken: '' } }),
  })])
  assert.deepEqual(retry, { status: 'fulfilled', value: '' })
})

test('runStreamWithAuthRetry refreshes once and replays with the new token', async () => {
  installBrowser()
  const tokens: string[] = []
  const result = await runStreamWithAuthRetry({
    initialToken: 'expired',
    isEmbed: false,
    isCurrent: () => true,
    refreshAccessToken: async () => 'fresh',
    reloginMessage: 'please-relogin',
    run: async (token) => {
      tokens.push(token)
      if (token === 'expired') throw new StreamAuthError(401)
      return `ok:${token}`
    },
  })
  assert.deepEqual(tokens, ['expired', 'fresh'])
  assert.equal(result, 'ok:fresh')
})

test('embed visitors are not refreshed or redirected', async () => {
  let refreshed = 0
  await assert.rejects(
    () => runStreamWithAuthRetry({
      initialToken: 'embed-token',
      isEmbed: true,
      isCurrent: () => true,
      refreshAccessToken: async () => {
        refreshed += 1
        return 'nope'
      },
      reloginMessage: 'please-relogin',
      run: async () => {
        throw new StreamAuthError(401)
      },
    }),
    (err: unknown) => err instanceof StreamAuthError,
  )
  assert.equal(refreshed, 0)
})

test('a second handshake 401 after a successful refresh does not wipe the session', async () => {
  const { store, location } = installBrowser()
  store.weknora_user = '{}'
  location.href = 'http://localhost/chat'

  await assert.rejects(
    () => runStreamWithAuthRetry({
      initialToken: '',
      isEmbed: false,
      isCurrent: () => true,
      refreshAccessToken: async () => {
        const token = await refreshAccessTokenShared({
          refresh: async () => ({
            success: true,
            data: { token: '', refreshToken: '' },
          }),
        })
        return token
      },
      reloginMessage: 'please-relogin',
      run: async () => {
        throw new StreamAuthError(401)
      },
    }),
    (err: unknown) => err instanceof Error && err.message === 'please-relogin',
  )
  assert.equal(store.weknora_user, '{}')
  assert.equal(location.href, 'http://localhost/chat')
})

test('a superseded send skips the replay', async () => {
  let runs = 0
  const result = await runStreamWithAuthRetry({
    initialToken: 'expired',
    isEmbed: false,
    isCurrent: () => false,
    refreshAccessToken: async () => 'fresh',
    reloginMessage: 'please-relogin',
    run: async () => {
      runs += 1
      throw new StreamAuthError(401)
    },
  })
  assert.equal(runs, 1)
  assert.equal(result, undefined)
})

test('forceReloginRedirect does not bounce embed visitors to /login', () => {
  const { store, location } = installBrowser('/embed/ch-1')
  store.weknora_token = 'legacy'
  store.weknora_user = '{}'
  forceReloginRedirect()
  assert.equal(store.weknora_token, undefined)
  assert.equal(store.weknora_user, undefined)
  assert.equal(location.href, 'http://localhost/embed/ch-1')
})

test('chat stream wires the shared retry and keeps the abort controller', () => {
  const source = readFileSync(new URL('../api/chat/streame.ts', import.meta.url), 'utf8')
  assert.match(source, /runStreamWithAuthRetry/)
  assert.match(source, /isStreamAuthError/)
  assert.match(source, /streamAbort/)
  assert.doesNotMatch(source, /forceReloginRedirect/)
})

// A 429 during an SSE refresh keeps the session (refreshAccessTokenShared
// already left storage intact) and must not surface the relogin wording.
test('a rate-limited refresh during an SSE send surfaces the real reason', async () => {
  installBrowser()
  await assert.rejects(
    () => runStreamWithAuthRetry({
      initialToken: '',
      isEmbed: false,
      isCurrent: () => true,
      refreshAccessToken: async () => {
        throw new AuthRefreshRateLimitedError('too many requests')
      },
      reloginMessage: 'please-relogin',
      run: async () => { throw new StreamAuthError(401) },
    }),
    (err: Error) => {
      assert.equal(err.message, 'too many requests')
      assert.equal(err.name, 'AuthRefreshRateLimitedError')
      return true
    },
  )
})

test('a short Retry-After is honored with one delayed retry that succeeds', async () => {
  const { store } = installBrowser()
  store.weknora_user = '{}'
  let calls = 0
  const refresh = async () => {
    calls += 1
    if (calls === 1) {
      return { success: false, message: 'too many requests', retryable: true, retryAfterSeconds: 0.01 }
    }
    return { success: true, data: { token: '', refreshToken: '' } }
  }
  const token = await refreshAccessTokenShared({ refresh })
  assert.equal(token, '')
  assert.equal(calls, 2)
  assert.equal(store.weknora_user, '{}')
  assert.equal(store.weknora_token, undefined)
})

test('a long Retry-After fails fast without retrying, keeping the session', async () => {
  const { store, location } = installBrowser()
  store.weknora_user = '{}'
  let calls = 0
  const refresh = async () => {
    calls += 1
    return { success: false, message: 'too many requests', retryable: true, retryAfterSeconds: 60 }
  }
  await assert.rejects(() => refreshAccessTokenShared({ refresh }), /too many requests/)
  assert.equal(calls, 1, 'a minute-long wait must not block the request inline')
  assert.equal(store.weknora_user, '{}')
  assert.equal(location.href, 'http://localhost/chat')
})

test('a retry that is still rate-limited surfaces the rate-limit error', async () => {
  const { store } = installBrowser()
  store.weknora_user = '{}'
  let calls = 0
  const refresh = async () => {
    calls += 1
    return { success: false, message: 'too many requests', retryable: true, retryAfterSeconds: 0.01 }
  }
  await assert.rejects(
    () => refreshAccessTokenShared({ refresh }),
    (err: Error) => err.name === 'AuthRefreshRateLimitedError',
  )
  assert.equal(calls, 2, 'exactly one inline retry')
  assert.equal(store.weknora_user, '{}')
})

test('migrateLegacySession upgrades a web localStorage session and removes legacy keys', async () => {
  const { store } = installBrowser()
  store.weknora_refresh_token = 'legacy-rt'
  store.weknora_token = 'legacy-at'
  store.weknora_user = '{}'
  let seen = ''
  await migrateLegacySession({
    refresh: async (token) => {
      seen = token
      return { success: true, data: { token: '', refreshToken: '' }, status: 200 }
    },
  })
  assert.equal(seen, 'legacy-rt')
  assert.equal(store.weknora_refresh_token, undefined)
  assert.equal(store.weknora_token, undefined)
  assert.equal(store.weknora_user, '{}')
})

test('migrateLegacySession keeps the desktop pair in memory', async () => {
  const { store } = installBrowser('/chat', { desktop: true })
  store.weknora_refresh_token = 'legacy-rt'
  store.weknora_token = 'legacy-at'
  await migrateLegacySession({
    refresh: async () => ({ success: true, data: { token: 'new-a', refreshToken: 'new-r' }, status: 200 }),
  })
  assert.equal(getAccessToken(), 'new-a')
  assert.equal(getRefreshToken(), 'new-r')
  assert.equal(store.weknora_refresh_token, undefined)
  assert.equal(store.weknora_token, undefined)
})

test('migrateLegacySession drops definitively dead sessions but keeps rate-limited ones', async () => {
  const { store } = installBrowser()
  store.weknora_refresh_token = 'dead'
  await migrateLegacySession({
    refresh: async () => ({ success: false, message: 'revoked', status: 401 }),
  })
  assert.equal(store.weknora_refresh_token, undefined)

  store.weknora_refresh_token = 'slow-down'
  await migrateLegacySession({
    refresh: async () => ({ success: false, message: 'too many', status: 429, retryable: true }),
  })
  assert.equal(store.weknora_refresh_token, 'slow-down')
})

// A network failure leaves the server-side outcome unknown: the rotation may
// have succeeded while its response was lost. Retrying the same legacy token
// on the next load would hit the replay detector and revoke every session for
// the user, so the key is retired even though this load looks like a failure.
test('migrateLegacySession retires the legacy key when the response is lost', async () => {
  const { store } = installBrowser()
  store.weknora_refresh_token = 'offline'
  await migrateLegacySession({
    refresh: async () => ({ success: false, message: 'network' }),
  })
  assert.equal(store.weknora_refresh_token, undefined)

  // A thrown send is the same lost-response case.
  store.weknora_refresh_token = 'thrown'
  await migrateLegacySession({
    refresh: async () => {
      throw new Error('connection reset')
    },
  })
  assert.equal(store.weknora_refresh_token, undefined)
})

// The lock failing before any request is sent (no Web Locks available) is a
// pre-processing failure: the token was never presented, so a later load may
// still migrate it.
test('migrateLegacySession keeps the legacy key when no request was sent', async () => {
  const { store } = installBrowser()
  Object.defineProperty(globalThis, 'navigator', {
    value: {},
    configurable: true,
    writable: true,
  })
  store.weknora_refresh_token = 'never-sent'
  await migrateLegacySession({
    refresh: async () => ({ success: true }),
  })
  assert.equal(store.weknora_refresh_token, 'never-sent')
})

test('migrateLegacySession removes a stray legacy access token without a refresh token', async () => {
  const { store } = installBrowser()
  store.weknora_token = 'stray'
  let calls = 0
  await migrateLegacySession({
    refresh: async () => {
      calls += 1
      return { success: true }
    },
  })
  assert.equal(calls, 0)
  assert.equal(store.weknora_token, undefined)
})

test('a cross-tab login marker change makes a queued refresh bail before sending', async () => {
  const { store } = installBrowser()
  const { withSessionMutation } = await import('./authSessionCoordination.ts')
  const release = (() => { let go!: () => void; const promise = new Promise<void>(r => { go = r }); return { promise, go } })()
  // Another tab logs in and applies its cookies under the lock while this tab
  // already captured the old marker.
  const login = withSessionMutation('replace', async () => {
    await release.promise
    return { success: true }
  })
  let sent = 0
  const refresh = refreshAccessTokenShared({
    refresh: async () => {
      sent += 1
      return { success: true, data: { token: '', refreshToken: '' } }
    },
  })
  const rejection = assert.rejects(refresh, { name: 'AuthSessionChangedError' })
  await new Promise(r => setImmediate(r))
  release.go()
  await login
  await rejection
  assert.equal(sent, 0, 'the stale refresh must not hit the rotating endpoint')
  assert.equal(store.weknora_token, undefined)
})

test('a logout marker stops a refresh from resurrecting the session', async () => {
  const { location } = installBrowser()
  const { markSessionEnded, resetSessionCoordinationForTests } = await import('./authSessionCoordination.ts')
  markSessionEnded()
  let sent = 0
  await assert.rejects(
    () => refreshAccessTokenShared({
      refresh: async () => {
        sent += 1
        return { success: true, data: { token: '', refreshToken: '' } }
      },
    }),
    { name: 'AuthSessionChangedError' },
  )
  assert.equal(sent, 0, 'an ended session must not hit the rotating endpoint')
  assert.equal(location.href, 'http://localhost/chat')
  resetSessionCoordinationForTests()
})

test('a web refresh without Web Locks fails closed and does not send', async () => {
  const { store, location } = installBrowser()
  Object.defineProperty(globalThis, 'navigator', { value: {}, configurable: true, writable: true })
  store.weknora_user = '{}'
  let sent = 0
  await assert.rejects(
    () => refreshAccessTokenShared({
      refresh: async () => {
        sent += 1
        return { success: true, data: { token: '', refreshToken: '' } }
      },
    }),
    { name: 'AuthSessionCoordinationError' },
  )
  assert.equal(sent, 0)
  assert.equal(location.href, '/login')
})

test('explicit login and logout still run without Web Locks', async () => {
  installBrowser()
  Object.defineProperty(globalThis, 'navigator', { value: {}, configurable: true, writable: true })
  const { withSessionMutation, isSessionEnded, resetSessionCoordinationForTests } = await import('./authSessionCoordination.ts')
  let calls = 0
  const login = await withSessionMutation('replace', async () => {
    calls += 1
    return { success: true }
  })
  assert.equal(login.success, true)
  assert.equal(calls, 1)
  await withSessionMutation('logout', async () => {
    calls += 1
    return { success: true }
  })
  assert.equal(calls, 2)
  assert.equal(isSessionEnded(), true)
  resetSessionCoordinationForTests()
})

test('legacy migration does not rotate without Web Locks', async () => {
  const { store } = installBrowser()
  Object.defineProperty(globalThis, 'navigator', { value: {}, configurable: true, writable: true })
  store.weknora_refresh_token = 'legacy-rt'
  let calls = 0
  await migrateLegacySession({
    refresh: async () => {
      calls += 1
      return { success: true, data: { token: '', refreshToken: '' } }
    },
  })
  assert.equal(calls, 0, 'must not rotate the legacy token without coordination')
  assert.equal(store.weknora_refresh_token, 'legacy-rt', 'keys stay for a later attempt')
})

test('legacy migration skips a token when another tab logged in while waiting', async () => {
  const { store } = installBrowser()
  const { withSessionMutation } = await import('./authSessionCoordination.ts')
  store.weknora_refresh_token = 'legacy-rt'
  let release!: () => void
  const gate = new Promise<void>(r => { release = r })
  const login = withSessionMutation('replace', async () => { await gate; return { success: true } })
  let calls = 0
  const migration = migrateLegacySession({
    refresh: async () => {
      calls += 1
      return { success: true, data: { token: '', refreshToken: '' } }
    },
  })
  await new Promise(r => setImmediate(r))
  release()
  await login
  await migration
  assert.equal(calls, 0)
  assert.equal(store.weknora_refresh_token, 'legacy-rt')
})

test('two tabs migrating at once present the legacy refresh token only once', async () => {
  const { store } = installBrowser()
  store.weknora_refresh_token = 'legacy-rt'
  const seen: string[] = []
  let release!: () => void
  const gate = new Promise<void>(r => { release = r })
  const refresh = async (token: string) => {
    seen.push(token)
    await gate
    return { success: true, data: { token: '', refreshToken: '' }, status: 200 }
  }
  // Both tabs read the legacy key before either takes the lock: the token has
  // to be read inside the lock, or the second rotation looks like a replay and
  // the server revokes every session for the user.
  const first = migrateLegacySession({ refresh })
  const second = migrateLegacySession({ refresh })
  await new Promise(r => setImmediate(r))
  release()
  await Promise.all([first, second])
  assert.deepEqual(seen, ['legacy-rt'], 'the legacy token must not be submitted twice')
  assert.equal(store.weknora_refresh_token, undefined)
})

test('a sign-in that loses the race to a logout keeps the ended marker', async () => {
  installBrowser()
  Object.defineProperty(globalThis, 'navigator', { value: {}, configurable: true, writable: true })
  const { withSessionMutation, readSessionMarker } = await import('./authSessionCoordination.ts')
  let release!: () => void
  const gate = new Promise<void>(r => { release = r })
  // A logout settles while the sign-in is still waiting: the sign-in overlaps
  // the logout, so it must not claim a session.
  const login = withSessionMutation(
    'replace',
    async () => { await gate; return { success: true } },
  )
  await withSessionMutation('logout', async () => ({ success: true }))
  release()
  await assert.rejects(login, { name: 'AuthSessionChangedError' })
  assert.ok(
    readSessionMarker().startsWith('ended:'),
    'the ended marker must survive a sign-in that lost the race',
  )
})

test('a sign-in overlapping a logout in flight is rejected without asking the server', async () => {
  installBrowser()
  // No Web Locks: the two requests cannot be ordered locally at all.
  Object.defineProperty(globalThis, 'navigator', { value: {}, configurable: true, writable: true })
  const { withSessionMutation, readSessionMarker } = await import('./authSessionCoordination.ts')
  let release!: () => void
  const gate = new Promise<void>(r => { release = r })
  // The logout is dispatched (ending:) but its response has not arrived when
  // the sign-in completes. No server probe could rule out the logout landing
  // after the sign-in, so the sign-in is rejected and the marker stays ended.
  const login = withSessionMutation(
    'replace',
    async () => { await gate; return { success: true } },
  )
  await new Promise(r => setImmediate(r))
  const logout = withSessionMutation('logout', async () => { await gate; return { success: true } })
  await new Promise(r => setImmediate(r))
  release()
  await assert.rejects(login, { name: 'AuthSessionChangedError' })
  await logout
  assert.ok(readSessionMarker().startsWith('ended:'))
})

test('a sign-in that starts after a settled logout is a deliberate re-login', async () => {
  installBrowser()
  Object.defineProperty(globalThis, 'navigator', { value: {}, configurable: true, writable: true })
  const { withSessionMutation, readSessionMarker } = await import('./authSessionCoordination.ts')
  // The previous logout completed before the sign-in started; the unchanged
  // settled marker is what makes the re-login legitimate.
  await withSessionMutation('logout', async () => ({ success: true }))
  const result = await withSessionMutation(
    'replace',
    async () => ({ success: true }),
  )
  assert.equal(result.success, true)
  assert.ok(readSessionMarker().startsWith('active:'))
})

test('a second tab signing in over an already-active session is allowed', async () => {
  installBrowser()
  const { withSessionMutation, readSessionMarker } = await import('./authSessionCoordination.ts')
  // Tab A signed in already: the marker is an active session.
  await withSessionMutation('replace', async () => ({ success: true }))
  const before = readSessionMarker()
  // Tab B signs in too. An active marker is not an end; the last writer
  // holds the shared cookie jar, and the sign-in must not be rejected.
  const result = await withSessionMutation('replace', async () => ({ success: true }))
  assert.equal(result.success, true)
  assert.notEqual(readSessionMarker(), before)
  assert.ok(readSessionMarker().startsWith('active:'))
})

test('a stale ending marker cannot block sign-in forever', async () => {
  installBrowser()
  Object.defineProperty(globalThis, 'navigator', { value: {}, configurable: true, writable: true })
  const { SESSION_MARKER_KEY, readSessionMarker, withSessionMutation } =
    await import('./authSessionCoordination.ts')
  // A tab crashed after dispatching a logout: the pending phase degrades to
  // settled after the request timeout, so the browser is not locked out.
  localStorage.setItem(SESSION_MARKER_KEY, `ending:${Date.now() - 31_000}:crashed-tab`)
  const result = await withSessionMutation(
    'replace',
    async () => ({ success: true }),
  )
  assert.equal(result.success, true)
  assert.ok(readSessionMarker().startsWith('active:'))
})

// Round-6 P1-A: taking over a crashed logout must continue the generation
// sequence, not reset it — otherwise an old page holding a high generation
// can neither see the replacement (no replaced event) nor settle its own
// cleanup safely.
test('a crash recovery continues the generation recorded in the ending phase', async () => {
  installBrowser()
  Object.defineProperty(globalThis, 'navigator', { value: {}, configurable: true, writable: true })
  const { SESSION_MARKER_KEY, readSessionMarker, withSessionMutation } =
    await import('./authSessionCoordination.ts')
  // The crashed logout was ending generation 10.
  localStorage.setItem(
    SESSION_MARKER_KEY,
    `ending:${Date.now() - 31_000}:10:crashed-tab`)
  const result = await withSessionMutation(
    'replace',
    async () => ({ success: true }),
  )
  assert.equal(result.success, true)
  assert.ok(
    readSessionMarker().startsWith('active:11:'),
    `the takeover must continue from generation 10, got ${readSessionMarker()}`,
  )
})

// Round-6 P1-B: a legacy two-part ending (no generation) still recovers.
test('a legacy ending marker without a generation can still be taken over', async () => {
  installBrowser()
  Object.defineProperty(globalThis, 'navigator', { value: {}, configurable: true, writable: true })
  const { SESSION_MARKER_KEY, readSessionMarker, withSessionMutation, settleLocalLogout } =
    await import('./authSessionCoordination.ts')
  localStorage.setItem(
    SESSION_MARKER_KEY,
    `ending:${Date.now() - 31_000}:legacy-crash`)
  const result = await withSessionMutation(
    'replace',
    async () => ({ success: true }),
  )
  assert.equal(result.success, true)
  const marker = readSessionMarker()
  assert.ok(marker.startsWith('active:1:'), `legacy ending has no generation, got ${marker}`)
  // The no-generation session can still be claimed by local cleanup.
  settleLocalLogout()
  assert.ok(readSessionMarker().startsWith('ended:'))
})

// Round-8 P2 + round-9 P2: a malformed `ending:` is not a marker this module
// writes. Four segments, a non-numeric generation, or an empty operation id
// would otherwise look like a pending logout worth taking over — a server
// generation bump plus an `active:1` reset.
test('a malformed ending marker never authorizes a takeover', async () => {
  installBrowser()
  Object.defineProperty(globalThis, 'navigator', { value: {}, configurable: true, writable: true })
  const { SESSION_MARKER_KEY, readSessionMarker, withSessionMutation } =
    await import('./authSessionCoordination.ts')
  const stale = Date.now() - 31_000
  const malformed = [
    `ending:${stale}:9:crashed-tab:extra`,
    `ending:${stale}:nope:crashed-tab`,
    `ending:${stale}:`,
    `ending:${stale}:4:`,
  ]
  for (const marker of malformed) {
    localStorage.setItem(SESSION_MARKER_KEY, marker)
    const factsSeen: Array<{ takeover: boolean }> = []
    const result = await withSessionMutation('replace', async (f) => {
      factsSeen.push(f)
      return { success: true }
    })
    assert.equal(result.success, true, `sign-in must proceed over ${marker}`)
    assert.equal(factsSeen.length, 1)
    assert.equal(factsSeen[0]?.takeover, false, `${marker} must not request a takeover`)
    assert.ok(readSessionMarker().startsWith('active:'), 'the sign-in still records its session')
  }

  // A fresh malformed marker is likewise not a pending logout to wait on.
  localStorage.setItem(SESSION_MARKER_KEY, `ending:${Date.now()}:4:`)
  const ok = await withSessionMutation('replace', async () => ({ success: true }))
  assert.equal(ok.success, true)
})

// Round-9 P1: a pre-v3 bundle wrote `ending:<ts>::<id>` (empty generation)
// when its page had no generation to record. During a mixed-version window
// that shape must stay visible: fresh blocks the sign-in, stale authorizes
// the takeover — exactly like the legacy two-part form. Treating it as
// unknown would let a late old logout revoke a new sign-in.
test('a pre-v3 empty-generation ending stays visible', async () => {
  installBrowser()
  Object.defineProperty(globalThis, 'navigator', { value: {}, configurable: true, writable: true })
  const { SESSION_MARKER_KEY, readSessionMarker, withSessionMutation } =
    await import('./authSessionCoordination.ts')

  localStorage.setItem(SESSION_MARKER_KEY, `ending:${Date.now()}::old-op`)
  let sentWhileFresh = 0
  await assert.rejects(
    withSessionMutation('replace', async () => {
      sentWhileFresh += 1
      return { success: true }
    }),
    /still settling/,
  )
  assert.equal(sentWhileFresh, 0, 'a fresh pre-v3 ending must block before sending')

  localStorage.setItem(SESSION_MARKER_KEY, `ending:${Date.now() - 31_000}::old-op`)
  const factsSeen: Array<{ takeover: boolean }> = []
  const result = await withSessionMutation('replace', async (f) => {
    factsSeen.push(f)
    return { success: true }
  })
  assert.equal(result.success, true)
  assert.equal(factsSeen[0]?.takeover, true, 'a stale pre-v3 ending must request the takeover')
  assert.ok(
    readSessionMarker().startsWith('active:1:'),
    `no generation was recorded, got ${readSessionMarker()}`,
  )
})

// Without a known generation, the logout marker is written in the legacy
// two-part form — never the `ending:<ts>::<id>` shape that only a pre-v3
// bundle writes.
test('a logout without a generation writes the legacy ending form', async () => {
  installBrowser()
  Object.defineProperty(globalThis, 'navigator', { value: {}, configurable: true, writable: true })
  const { markSessionEnding, readSessionMarker, resetSessionCoordinationForTests, settleSessionEnded } =
    await import('./authSessionCoordination.ts')
  resetSessionCoordinationForTests()
  const { token, gen } = markSessionEnding()
  assert.equal(gen, null)
  const marker = readSessionMarker()
  assert.match(marker, /^ending:\d+:[^:]+$/, `expected the legacy two-part ending, got ${marker}`)
  assert.ok(marker.endsWith(`:${token}`))
  assert.equal(settleSessionEnded(token, gen), true)
  assert.ok(readSessionMarker().startsWith('ended:'))
})

// Round-6 P2: an unsubscribe from a pre-reset subscription must not remove
// the listener a post-reset subscription depends on.
test('listener reference counting survives a test reset', async () => {
  const { store, dispatchStorage } = installBrowser()
  const coord = await import('./authSessionCoordination.ts')
  const { onSessionEnded, SESSION_MARKER_KEY, resetSessionCoordinationForTests } = coord
  const oldStop = onSessionEnded(() => {})
  // Reset does NOT clear per-target listener counts: a new subscription after
  // the reset shares the same window object.
  resetSessionCoordinationForTests()
  let notified = 0
  const newStop = onSessionEnded(() => { notified += 1 })
  oldStop()
  store[SESSION_MARKER_KEY] = 'ended:after-reset'
  dispatchStorage(SESSION_MARKER_KEY, 'ended:after-reset')
  assert.equal(notified, 1, 'the new subscription must still receive events')
  newStop()
  store[SESSION_MARKER_KEY] = 'ended:later'
  dispatchStorage(SESSION_MARKER_KEY, 'ended:later')
  assert.equal(notified, 1, 'no leak after both subscriptions are gone')
})

// Round-6 P1-D: without Web Locks, a logout's `ending:` write lands between
// the sign-in's marker read and its `active:` write. The write hides the
// ending from every reader and its storage event is stale on arrival — the
// per-tab claim is the surviving witness.
test('a logout overwritten between the read and the commit is still detected', async () => {
  const { store } = installBrowser()
  Object.defineProperty(globalThis, 'navigator', { value: {}, configurable: true, writable: true })
  const { SESSION_MARKER_KEY, markSessionEnding, readSessionMarker, settleSessionEnded, withSessionMutation } =
    await import('./authSessionCoordination.ts')
  // Another tab dispatched a logout just before our commit; its canonical
  // write and claim both exist when our active write overwrites the marker.
  const other = markSessionEnding()
  const otherRaw = readSessionMarker()
  const otherClaim = `${SESSION_MARKER_KEY}:claim:other-tab`
  store[otherClaim] = otherRaw
  const pending = withSessionMutation('replace', async () => {
    // The commit happens inside send (marker state is untouched here); the
    // overwrite is exact: at scan time only the claim remembers the ending.
    return { success: true }
  })
  await assert.rejects(pending, { name: 'AuthSessionChangedError' })
  assert.equal(
    readSessionMarker(),
    otherRaw,
    'the overwritten ending phase must be restored so the other tab can settle it',
  )
  // The other tab's settle still works on the restored marker.
  assert.equal(settleSessionEnded(other.token, other.gen), true)
})
// Round-6 P1-C: an /auth/me computed under generation N must not be applied
// after another tab established generation N+1 — including on first load,
// where the tab has no adopted generation yet.
test('a first-load /auth/me is rejected when another tab signs in while it is in flight', async () => {
  installBrowser()
  const coord = await import('./authSessionCoordination.ts')
  const { snapshotSessionGen, genSuperseded, SESSION_MARKER_KEY } = coord
  // First load: no active marker yet — the snapshot is null.
  const snap = snapshotSessionGen()
  assert.equal(snap, null)
  // Another tab signs in while the request is in flight.
  localStorage.setItem(SESSION_MARKER_KEY, 'active:1:other-tab')
  assert.equal(
    genSuperseded(snap),
    true,
    'any active generation established after a null snapshot supersedes the request',
  )
  // A request that saw generation 3 is only superseded by 4+.
  assert.equal(genSuperseded(3), false)
  localStorage.setItem(SESSION_MARKER_KEY, 'active:4:other-tab')
  assert.equal(genSuperseded(3), true)
  // End phases are not "superseded" — they are "ended", covered elsewhere.
  localStorage.setItem(SESSION_MARKER_KEY, 'ended:4:other-tab')
  assert.equal(genSuperseded(3), false)
})

test('another tab ending the session notifies this page', async () => {
  const { store, dispatchStorage } = installBrowser()
  const { onSessionEnded, isSessionEnded, SESSION_MARKER_KEY } =
    await import('./authSessionCoordination.ts')
  let notified = 0
  const stop = onSessionEnded(() => { notified += 1 })
  // Another tab's write is in shared storage when the event is delivered.
  store[SESSION_MARKER_KEY] = 'ended:from-another-tab'
  dispatchStorage(SESSION_MARKER_KEY, 'ended:from-another-tab')
  assert.equal(notified, 1)
  assert.equal(isSessionEnded(), true)
  stop()
  store[SESSION_MARKER_KEY] = 'ended:later'
  dispatchStorage(SESSION_MARKER_KEY, 'ended:later')
  assert.equal(notified, 1, 'an unsubscribed watcher must not fire')
})

test('a stale storage event cannot sign out a newer session', async () => {
  const { store, dispatchStorage } = installBrowser()
  const { onSessionEnded, isSessionEnded, SESSION_MARKER_KEY, withSessionMutation } =
    await import('./authSessionCoordination.ts')
  let notified = 0
  const stop = onSessionEnded(() => { notified += 1 })
  // A logout landed, then this tab signed in again and wrote a newer marker.
  // The logout's storage event is delivered late — after the new sign-in.
  store[SESSION_MARKER_KEY] = 'ended:old-logout'
  dispatchStorage(SESSION_MARKER_KEY, 'ended:old-logout')
  assert.equal(notified, 1)
  // Signing in again replaces the marker with an active one.
  await withSessionMutation('replace', async () => ({ success: true }))
  assert.equal(isSessionEnded(), false)
  // The delayed delivery of the *old* event must not sign the page out again.
  dispatchStorage(SESSION_MARKER_KEY, 'ended:old-logout')
  assert.equal(notified, 1, 'a stale ended event must be ignored')
  assert.equal(isSessionEnded(), false)
  stop()
})

// Round-5 P1-2: the settled judgement must be made when the sign-in STARTS.
// A clock jump between start and completion must not turn an `ending:` that
// was fresh at start into a settled one.
test('a clock jump during the sign-in cannot settle a logout that was fresh at start', async () => {
  installBrowser()
  const { SESSION_MARKER_KEY, readSessionMarker, withSessionMutation } =
    await import('./authSessionCoordination.ts')
  const realNow = Date.now
  let skewMs = 0
  Date.now = () => realNow() + skewMs
  try {
    // The logout is dispatched 1s before the sign-in starts: unsettled.
    localStorage.setItem(SESSION_MARKER_KEY, `ending:${realNow() - 1_000}:slow-logout`)
    const login = withSessionMutation('replace', async () => {
      // The clock jumps past the settle timeout while the request is in
      // flight; the marker string itself is unchanged.
      skewMs = 30_000
      return { success: true }
    })
    await assert.rejects(login, { name: 'AuthSessionChangedError' })
    assert.ok(
      readSessionMarker().startsWith('ending:'),
      'the sign-in must not overwrite the unsettled logout marker',
    )
  } finally {
    Date.now = realNow
  }
})

// Round-5 P1-3: an older logout's bookkeeping must not clobber a newer state.
test('a stale logout settle cannot end a newer login or another pending logout', async () => {
  installBrowser()
  const { markSessionEnding, settleSessionEnded, readSessionMarker } =
    await import('./authSessionCoordination.ts')
  // Two logouts dispatch in parallel; the second overwrites the first's
  // ending phase.
  const first = markSessionEnding()
  const second = markSessionEnding()
  // The first logout's response arrives: its settle must not touch the
  // second logout's in-flight ending.
  assert.equal(settleSessionEnded(first.token, first.gen), false)
  assert.ok(readSessionMarker().startsWith('ending:'), 'the second logout is still in flight')
  // The second settles and only then the phase becomes ended.
  assert.equal(settleSessionEnded(second.token, second.gen), true)
  assert.ok(readSessionMarker().startsWith('ended:'))
})

test('a late local logout cleanup cannot sign out a newer session', async () => {
  installBrowser()
  const { settleLocalLogout, readSessionMarker, SESSION_MARKER_KEY } =
    await import('./authSessionCoordination.ts')
  // This tab established generation 1; another tab signed in generation 2.
  localStorage.setItem(SESSION_MARKER_KEY, 'active:1:mine')
  localStorage.setItem(SESSION_MARKER_KEY, 'active:2:other-tab')
  settleLocalLogout()
  assert.ok(
    readSessionMarker().startsWith('active:'),
    'an older page’s cleanup must not write ended over a newer session',
  )
})

// Round-5 P1-2: an unknown logout outcome (network failure) must stay
// unknown — the logout may still be processed by the server later.
test('a failed logout leaves the ending phase unsettled and blocks the overlapping sign-in', async () => {
  installBrowser()
  const { readSessionMarker, withSessionMutation } =
    await import('./authSessionCoordination.ts')
  await assert.rejects(
    () => withSessionMutation('logout', async () => {
      throw new Error('network unreachable')
    }),
    /network unreachable/,
  )
  assert.ok(
    readSessionMarker().startsWith('ending:'),
    'an unknown outcome must not claim a settled end',
  )
  // A sign-in while the outcome is still unknown is rejected...
  await assert.rejects(
    () => withSessionMutation('replace', async () => ({ success: true })),
    { name: 'AuthSessionChangedError' },
  )
  // ...and the same sign-in after the ending aged past the request timeout
  // (the crashed-tab recovery) goes through, rewriting the phase.
  const { SESSION_MARKER_KEY } = await import('./authSessionCoordination.ts')
  localStorage.setItem(SESSION_MARKER_KEY, `ending:${Date.now() - 31_000}:network-dead`)
  const result = await withSessionMutation('replace', async () => ({ success: true }))
  assert.equal(result.success, true)
  assert.ok(readSessionMarker().startsWith('active:'))
})

// Round-5 P1-4: end events carry the generation they ended. A settled end for
// an older generation must not sign out the session that replaced it, and a
// newer active marker must notify replaced-watchers instead.
test('generation-tagged end and replace events distinguish old sessions from this tab’s', async () => {
  const { store, dispatchStorage } = installBrowser()
  const {
    onSessionEnded,
    onSessionReplaced,
    SESSION_MARKER_KEY,
    withSessionMutation,
  } = await import('./authSessionCoordination.ts')
  let endedCount = 0
  let replacedCount = 0
  const stopEnded = onSessionEnded(() => { endedCount += 1 })
  const stopReplaced = onSessionReplaced(() => { replacedCount += 1 })
  // This tab signs in (generation 1 is recorded by the replace path).
  await withSessionMutation('replace', async () => ({ success: true }))
  assert.ok(store[SESSION_MARKER_KEY].startsWith('active:1:'))
  // An older generation's settled logout is delivered with the marker still
  // matching: it targets a session this tab replaced, so no sign-out.
  store[SESSION_MARKER_KEY] = 'ended:0:ancient'
  dispatchStorage(SESSION_MARKER_KEY, 'ended:0:ancient')
  assert.equal(endedCount, 0, 'an older generation’s logout does not apply here')
  // Another tab establishes a newer session: replaced-watchers fire.
  store[SESSION_MARKER_KEY] = 'active:5:newer-tab'
  dispatchStorage(SESSION_MARKER_KEY, 'active:5:newer-tab')
  assert.equal(replacedCount, 1)
  assert.equal(endedCount, 0)
  // A settled end for THIS tab's own generation still signs it out.
  store[SESSION_MARKER_KEY] = 'ended:5:zap'
  dispatchStorage(SESSION_MARKER_KEY, 'ended:5:zap')
  assert.equal(endedCount, 1)
  stopEnded()
  stopReplaced()
})

// r42 final-review A P2-1: a session that arrives without a marker write —
// the legacy localStorage session migrated in place by migrateLegacySession —
// must still take part in the generation protocol, or a later sign-in in
// another tab leaves it showing the old user while the cookie jar already
// belongs to the new one.
test('activating a marker-less session claims a generation so later sign-ins notify it', async () => {
  const { store, dispatchStorage } = installBrowser()
  const {
    claimOrAdoptActiveSessionGen,
    onSessionReplaced,
    SESSION_MARKER_KEY,
  } = await import('./authSessionCoordination.ts')
  let replaced = 0
  const stopReplaced = onSessionReplaced(() => { replaced += 1 })
  // /auth/me confirmed the cookie session; the migration wrote no marker.
  claimOrAdoptActiveSessionGen()
  assert.ok(store[SESSION_MARKER_KEY].startsWith('active:1:'), 'the tab claims generation 1')
  // Another tab signs in and the shared cookie jar moves to it.
  store[SESSION_MARKER_KEY] = 'active:2:other-tab'
  dispatchStorage(SESSION_MARKER_KEY, 'active:2:other-tab')
  assert.equal(replaced, 1, 'the replaced notification reaches the migrated tab')
  stopReplaced()
})

test('claiming a generation never rewrites an active marker or resurrects an ended one', async () => {
  const { store } = installBrowser()
  const {
    claimOrAdoptActiveSessionGen,
    SESSION_MARKER_KEY,
  } = await import('./authSessionCoordination.ts')
  store[SESSION_MARKER_KEY] = 'active:7:other-tab'
  claimOrAdoptActiveSessionGen()
  assert.equal(store[SESSION_MARKER_KEY], 'active:7:other-tab', 'another tab’s session is adopted, not rewritten')
  store[SESSION_MARKER_KEY] = 'ended:3:past-logout'
  claimOrAdoptActiveSessionGen()
  assert.equal(store[SESSION_MARKER_KEY], 'ended:3:past-logout', 'an ended marker is never resurrected')
  store[SESSION_MARKER_KEY] = 'ending:1700000000000:3:logout-op'
  claimOrAdoptActiveSessionGen()
  assert.equal(store[SESSION_MARKER_KEY], 'ending:1700000000000:3:logout-op', 'a pending logout marker is left untouched')
})

test('a device-verification challenge is not recorded as a session replacement', async () => {
  installBrowser()
  Object.defineProperty(globalThis, 'navigator', { value: {}, configurable: true, writable: true })
  const { readSessionMarker, resetSessionCoordinationForTests, withSessionMutation } =
    await import('./authSessionCoordination.ts')
  resetSessionCoordinationForTests()
  const before = readSessionMarker()
  const result = await withSessionMutation('replace', async () => ({
    success: true,
    device_verification_required: true,
    challenge_id: 'challenge-1',
  }))
  assert.equal(result.success, true)
  assert.equal(
    readSessionMarker(),
    before,
    'no session was minted, so the shared marker must not advance for other tabs',
  )
})
