import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { createServer, type ViteDevServer } from 'vite'
import { createPinia, setActivePinia } from 'pinia'

// 跨标签页登出的收尾：共享 marker 是唯一的跨标签页信号。别的标签页写入 ended:
// 之后，本标签页既不能继续显示登录态（路由守卫会放行一条服务端已撤销的会话），
// 也不能让一份迟到的 /auth/me 把 user/tenant 写回来。
//
// 这里跑真实的 Pinia store（Vite SSR 模块图），只把 @/api/auth 与两个只碰
// document 的主题/字体组合式函数换成桩件，其余逻辑与被测代码一致。

const VIRTUAL = (name: string) => `virtual:${name}`
const STUB_AUTH_API = VIRTUAL('stub-auth-api')
const MARKER_KEY = 'weknora_auth_session_marker'

type StorageEventLike = { key?: string | null, newValue?: string | null }

// The stubbed @/api/auth module reads the current /auth/me payload from the
// global scope; the test swaps it per case.
type AuthMePayload = {
  success: boolean
  data: { user: Record<string, unknown>, tenant?: Record<string, unknown> }
}

declare global {
  // eslint-disable-next-line no-var
  var __authMeResponse: () => AuthMePayload | Promise<AuthMePayload>
}

const browserStore: Record<string, string> = {}
const storageHandlers = new Set<(event: StorageEventLike) => void>()

function installBrowserGlobals() {
  // The component library touches `document` while it initialises; the store
  // never renders, so a minimal DOM shim is enough to load the module graph.
  const element = () => ({
    style: { setProperty: () => { }, removeProperty: () => { } },
    classList: { add: () => { }, remove: () => { }, contains: () => false },
    setAttribute: () => { },
    removeAttribute: () => { },
    getAttribute: () => null,
    appendChild: () => { },
    removeChild: () => { },
    addEventListener: () => { },
    removeEventListener: () => { },
  })
  Object.defineProperty(globalThis, 'document', {
    value: {
      documentElement: element(),
      head: element(),
      body: element(),
      createElement: element,
      createTextNode: () => ({}),
      createComment: () => ({}),
      addEventListener: () => { },
      removeEventListener: () => { },
      querySelector: () => null,
      querySelectorAll: () => [],
      getElementById: () => null,
      getElementsByTagName: () => [],
    },
    configurable: true,
    writable: true,
  })
  Object.defineProperty(globalThis, 'localStorage', {
    value: {
      getItem: (key: string) => (key in browserStore ? browserStore[key] : null),
      setItem: (key: string, value: string) => { browserStore[key] = String(value) },
      removeItem: (key: string) => { delete browserStore[key] },
      get length() {
        return Object.keys(browserStore).length
      },
      key: (index: number) => Object.keys(browserStore)[index] ?? null,
    },
    configurable: true,
    writable: true,
  })
  Object.defineProperty(globalThis, 'sessionStorage', {
    value: { removeItem: () => { }, setItem: () => { }, getItem: () => null },
    configurable: true,
    writable: true,
  })
  Object.defineProperty(globalThis, 'window', {
    value: {
      location: { pathname: '/platform/knowledge-bases', href: 'http://localhost/platform' },
      addEventListener: (type: string, handler: (event: StorageEventLike) => void) => {
        if (type === 'storage') storageHandlers.add(handler)
      },
      removeEventListener: (type: string, handler: (event: StorageEventLike) => void) => {
        if (type === 'storage') storageHandlers.delete(handler)
      },
    },
    configurable: true,
    writable: true,
  })
}

function dispatchStorage(key: string, newValue: string | null) {
  for (const handler of Array.from(storageHandlers)) handler({ key, newValue })
}

const userPayload = {
  id: 'user-1',
  username: 'ops',
  email: 'ops@example.com',
  tenant_id: '1',
  created_at: '2026-12-17T00:00:00Z',
  updated_at: '2026-12-17T00:00:00Z',
}

let server: ViteDevServer
type AuthStore = {
  isLoggedIn: boolean
  loggedOut: boolean
  user: { id: string } | null
  tenant: { id: string } | null
  setUser: (user: unknown) => void
  setTenant: (tenant: unknown) => void
  activateSession: () => void
  refreshFromAuthMe: () => Promise<boolean>
  logout: () => void
}
let loadAuthStore: () => AuthStore
let resetCoordination: () => void

before(async () => {
  installBrowserGlobals()
  server = await createServer({
    configFile: false,
    logLevel: 'silent',
    plugins: [{
      name: 'auth-crostab-store-test',
      enforce: 'pre',
      resolveId(id) {
        if (id === '@/api/auth' || id.endsWith('/api/auth')) return STUB_AUTH_API
        if (id === '@/composables/useFont' || id.endsWith('/composables/useFont')) return VIRTUAL('noop')
        if (id === '@/composables/useTheme' || id.endsWith('/composables/useTheme')) return VIRTUAL('noop')
        // i18n preloads every locale bundle, the request layer drags in the
        // whole component library, and tdesign touches `document` while it
        // initialises. None of it is part of what this test exercises.
        if (id === '@/i18n' || id.endsWith('/i18n')) return VIRTUAL('i18n')
        if (id === '@/utils/request' || id.endsWith('/utils/request')) return VIRTUAL('request')
        if (id === '@/api/agent' || id.endsWith('/api/agent')) return VIRTUAL('agent')
        // The resource stores only matter for cache eviction on logout.
        if (id === '@/stores/chatResources' || id.endsWith('/stores/chatResources')) return VIRTUAL('chat-resources')
        if (id === '@/stores/editorResources' || id.endsWith('/stores/editorResources')) return VIRTUAL('editor-resources')
        if (id === '@/stores/organization' || id.endsWith('/stores/organization')) return VIRTUAL('organization')
        if (id === '@/utils/security' || id.endsWith('/utils/security')) return VIRTUAL('security')
        if (id === 'tdesign-vue-next' || id === 'tdesign-icons-vue-next') return VIRTUAL('tdesign')
      },
      load(id) {
        if (id === VIRTUAL('chat-resources')) {
          return 'export function useChatResourcesStore() { return { invalidate: () => {} }; }'
        }
        if (id === VIRTUAL('editor-resources')) {
          return 'export function useEditorResourcesStore() { return { invalidate: () => {} }; }'
        }
        if (id === VIRTUAL('organization')) {
          return 'export function useOrganizationStore() { return { clearState: () => {} }; }'
        }
        if (id === VIRTUAL('security')) {
          return 'export function clearProtectedFileCache() {}'
        }
        if (id === VIRTUAL('request')) {
          return [
            'const fail = () => { throw new Error("Unexpected network request"); };',
            'export const request = fail;',
            'export const get = fail;',
            'export const post = fail;',
            'export const put = fail;',
            'export const del = fail;',
            'export const downloadFile = fail;',
            'export const uploadFile = fail;',
            'export const getCurrentLanguage = () => "zh-CN";',
            'export default { get: fail, post: fail, put: fail, del: fail };',
          ].join('\n')
        }
        if (id === VIRTUAL('agent')) {
          return 'export const BUILTIN_QUICK_ANSWER_ID = "builtin-quick-answer";'
        }
        if (id === VIRTUAL('i18n')) {
          return 'const i18n = { global: { t: (key) => key, locale: { value: "zh-CN" } } };export default i18n;'
        }
        if (id === VIRTUAL('noop')) {
          return 'export function reloadFontFromStorage() {};export function reloadThemeFromStorage() {};export default {};'
        }
        if (id === VIRTUAL('tdesign')) {
          return [
            'const noop = () => {};',
            'const plugin = Object.assign(noop, { success: noop, error: noop, warning: noop, info: noop, loading: noop, close: noop });',
            'export const MessagePlugin = plugin;',
            'export const DialogPlugin = plugin;',
            'export const NotifyPlugin = plugin;',
            'export const Icon = noop;',
            'export const Tag = noop;',
            'export const Tooltip = noop;',
            'export default plugin;',
          ].join('\n')
        }
        if (id !== STUB_AUTH_API) return
        return [
          'export const BUILTIN_QUICK_ANSWER_ID = "builtin-quick-answer";',
          'export function userInfoFromApi(u, fallbackTenantId) {',
          '  return {',
          '    id: (u && u.id) || "",',
          '    username: (u && u.username) || "",',
          '    email: (u && u.email) || "",',
          '    tenant_id: (u && u.tenant_id) || String(fallbackTenantId || ""),',
          '    is_system_admin: !!(u && u.is_system_admin),',
          '    created_at: (u && u.created_at) || "",',
          '    updated_at: (u && u.updated_at) || "",',
          '  };',
          '}',
          'export async function getCurrentUser() { return globalThis.__authMeResponse(); }',
          'export async function getSessionStatus() {',
          '  return { success: true, authenticated: true, refreshable: false };',
          '}',
        ].join('\n')
      },
    }],
    optimizeDeps: { noDiscovery: true, entries: [] },
    resolve: { alias: { '@': fileURLToPath(new URL('../', import.meta.url)) } },
    server: { middlewareMode: true, hmr: false },
    appType: 'custom',
  })
  setActivePinia(createPinia())
  const module = await server.ssrLoadModule('/src/stores/auth.ts')
  const useAuthStore = module.useAuthStore
  loadAuthStore = () => useAuthStore()
  const coordination = await server.ssrLoadModule('/src/utils/authSessionCoordination.ts')
  resetCoordination = coordination.resetSessionCoordinationForTests
})

after(async () => {
  await server?.close()
})

function signedInStore(): AuthStore {
  const authStore = loadAuthStore()
  authStore.setUser({ ...userPayload })
  authStore.setTenant({ id: '1', name: 'IT', owner_id: 'user-1' })
  authStore.activateSession()
  return authStore
}

test('a logout in another tab signs this tab out', () => {
  resetCoordination()
  setActivePinia(createPinia())
  const authStore = signedInStore()
  assert.equal(authStore.isLoggedIn, true)

  // Another tab completed a logout and recorded it in the shared marker.
  browserStore[MARKER_KEY] = 'ended:other-tab'
  dispatchStorage(MARKER_KEY, 'ended:other-tab')

  assert.equal(authStore.isLoggedIn, false)
  assert.equal(authStore.loggedOut, true)
  assert.equal(authStore.user, null)
  assert.equal(authStore.tenant, null)
  assert.equal(browserStore.weknora_user, undefined)
})

test('a late /auth/me cannot re-establish the session after a cross-tab logout', async () => {
  resetCoordination()
  setActivePinia(createPinia())
  const authStore = signedInStore()
  browserStore[MARKER_KEY] = 'ended:other-tab'
  dispatchStorage(MARKER_KEY, 'ended:other-tab')
  assert.equal(authStore.isLoggedIn, false)

  // The /auth/me that was issued before the logout lands afterwards.
  globalThis.__authMeResponse = () => ({
    success: true,
    data: { user: { ...userPayload }, tenant: { id: '1', name: 'IT', owner_id: 'user-1' } },
  })
  assert.equal(await authStore.refreshFromAuthMe(), false)
  assert.equal(authStore.isLoggedIn, false)
  assert.equal(authStore.user, null)
})

test('an /auth/me still establishes the session while it is active', async () => {
  resetCoordination()
  setActivePinia(createPinia())
  const fresh = loadAuthStore()
  browserStore[MARKER_KEY] = 'active:now'
  globalThis.__authMeResponse = () => ({
    success: true,
    data: { user: { ...userPayload }, tenant: { id: '1', name: 'IT', owner_id: 'user-1' } },
  })
  assert.equal(await fresh.refreshFromAuthMe(), true)
  assert.equal(fresh.isLoggedIn, true)
  assert.equal(fresh.user?.id, 'user-1')
})

// 第五轮 P1-3/P1-4 探针（修复后口径）：另一个标签页建立更新的会话时，本页的
// 身份快照失效、回到登录态；而本页迟到的本地登出收尾（settleLocalLogout）认得
// 「这不是我会话」，不会把新会话的 marker 写成 ended。
test('a newer sign-in in another tab invalidates this tab, and a stale local logout cannot end it', async () => {
  resetCoordination()
  setActivePinia(createPinia())
  const authStore = signedInStore()
  // 本页的会话建立在代 1 上。
  browserStore[MARKER_KEY] = 'active:1:mine'
  authStore.activateSession()
  assert.equal(authStore.isLoggedIn, true)

  // 另一个标签页登录，建立代 2 的新会话。
  browserStore[MARKER_KEY] = 'active:2:other-tab'
  dispatchStorage(MARKER_KEY, 'active:2:other-tab')
  assert.equal(authStore.isLoggedIn, false, 'the old snapshot must not survive a newer session')
  assert.equal(authStore.loggedOut, true)
  assert.equal(authStore.user, null)
  assert.equal(authStore.tenant, null)

  // 本页迟到的 logout() 收尾：本页知道自己持有的是代 1，代 2 不是它的会话，
  // 只做本地清理，不写 ended。
  authStore.logout()
  assert.equal(browserStore[MARKER_KEY], 'active:2:other-tab')
})

// 第六轮 P1-C 探针（修复后口径）：首屏 myGen=null 时发出的 /auth/me，请求在途
// 期间另一标签页登录建立了代会话 2——迟到响应计算于旧会话，不得把旧用户快照
// 落库，更不能随后把新代采纳成自己的。
test('a first-load /auth/me computed under an older generation cannot land after another tab signs in', async () => {
  resetCoordination()
  setActivePinia(createPinia())
  const fresh = loadAuthStore()
  browserStore[MARKER_KEY] = 'active:1:old-session'
  let releaseMe!: () => void
  const meGate = new Promise<void>((resolve) => { releaseMe = resolve })
  globalThis.__authMeResponse = () => meGate.then(() => ({
    success: true,
    data: { user: { ...userPayload }, tenant: { id: '1', name: 'IT', owner_id: 'user-1' } },
  }))
  const pending = fresh.refreshFromAuthMe()
  // 请求在途时另一个标签页登录。
  browserStore[MARKER_KEY] = 'active:2:other-tab'
  dispatchStorage(MARKER_KEY, 'active:2:other-tab')
  releaseMe()
  assert.equal(await pending, false)
  assert.equal(fresh.isLoggedIn, false, 'the stale snapshot must not be applied')
  assert.equal(fresh.user, null)
  assert.equal(fresh.loggedOut, true)
})
