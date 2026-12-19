import assert from 'node:assert/strict'
import test from 'node:test'

import {
  LICENSES_BUNDLE_URL,
  LICENSES_PROBE_URL,
  licensesBundleAvailable,
  type FetchLike,
} from './licensesBundle'

function response(ok: boolean, contentType: string | null): Awaited<ReturnType<FetchLike>> {
  return { ok, headers: { get: (name: string) => (name.toLowerCase() === 'content-type' ? contentType : null) } }
}

test('the bundle is served at /licenses/ and probed through a file inside it', () => {
  assert.equal(LICENSES_BUNDLE_URL, '/licenses/')
  assert.ok(LICENSES_PROBE_URL.startsWith(LICENSES_BUNDLE_URL))
})

test('the link is offered only when the license file really is served', async () => {
  const calls: Array<{ url: string; method?: string }> = []
  const available = await licensesBundleAvailable(async (url, init) => {
    calls.push({ url, method: init?.method })
    return response(true, 'text/markdown; charset=utf-8')
  })
  assert.equal(available, true)
  assert.deepEqual(calls, [{ url: LICENSES_PROBE_URL, method: 'HEAD' }])
})

test('an SPA fallback page or a 404 does not count as the bundle', async () => {
  assert.equal(await licensesBundleAvailable(async () => response(true, 'text/html')), false)
  assert.equal(await licensesBundleAvailable(async () => response(false, 'text/html')), false)
  assert.equal(await licensesBundleAvailable(async () => response(false, null)), false)
})

test('a failed request hides the link instead of breaking the page', async () => {
  assert.equal(
    await licensesBundleAvailable(async () => {
      throw new Error('offline')
    }),
    false,
  )
})
