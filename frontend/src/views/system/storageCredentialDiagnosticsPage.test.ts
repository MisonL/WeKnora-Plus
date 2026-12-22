import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import { runInNewContext } from 'node:vm'
import { compileScript, parse } from '@vue/compiler-sfc'
import ts from 'typescript'
import { createRenderer, nextTick } from 'vue'

// Mounts the page's setup with the diagnostics endpoint and vue-i18n
// stubbed, so the test asserts the label the template actually renders for
// the auth type and credential mode cells.
const require = createRequire(import.meta.url)
const filename = fileURLToPath(new URL('./StorageCredentialDiagnostics.vue', import.meta.url))
const { descriptor } = parse(readFileSync(filename, 'utf8'), { filename })
const script = compileScript(descriptor, { id: 'storage-credentials-test' }).content
  .replace('__expose();', '')
  .replace('return __returned__', '__expose(__returned__); return __returned__')
const compiled = ts.transpileModule(script, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
}).outputText

type Diagnostics = Record<string, unknown>

function payload(overrides: Diagnostics = {}): Diagnostics {
  return {
    now_unix: 1_700_000_000,
    process_started_unix: 1_699_999_000,
    auth_type: 'ecs_ram_role',
    credential_mode: 'ecs_instance_role',
    configured: true,
    last_success_unix: 0,
    last_success_age_s: -1,
    last_failure_unix: 0,
    last_failure_age_s: -1,
    refresh_success_total: 0,
    refresh_failure_total: 0,
    credential_expires_in_s: 0,
    last_error_code: '',
    last_latency_ms: 0,
    ...overrides,
  }
}

// The keys a real locale defines for these two enums; the bag is what
// vue-i18n's te()/t() would answer.
const LOCALE: Record<string, string> = {
  'storageCredentials.authTypes.unknown': 'Unknown',
  'storageCredentials.authTypes.ecsRamRole': 'ECS instance role',
  'storageCredentials.modes.unknown': 'Unknown',
  'storageCredentials.modes.ecsInstanceRole': 'ECS instance role',
}

async function mountPage(data: Diagnostics) {
  const exports: any = {}
  runInNewContext(compiled, {
    exports,
    require(name: string) {
      if (name === 'vue') return require('vue')
      if (name === 'vue-i18n') {
        return {
          useI18n: () => ({
            t: (path: string, params?: Record<string, unknown>) =>
              (LOCALE[path] ?? path).replace(/\{(\w+)\}/g, (_, key: string) => String(params?.[key] ?? '')),
            te: (path: string) => path in LOCALE,
          }),
        }
      }
      if (name === '@/api/system') {
        return { getSTSDiagnostics: async () => ({ code: 0, data }) }
      }
      if (name === './storageCredentialDiagnostics') return require('./storageCredentialDiagnostics.ts')
      throw new Error(`Unexpected dependency: ${name}`)
    },
  })
  exports.default.render = () => null
  const renderer = createRenderer<any, any>({
    createElement: () => ({}), createText: () => ({}), createComment: () => ({}),
    insert() {}, remove() {}, setElementText() {}, setText() {}, patchProp() {},
    parentNode: () => null, nextSibling: () => null,
  })
  const app = renderer.createApp(exports.default)
  const vm: any = app.mount({})
  await new Promise(resolve => setImmediate(resolve))
  await nextTick()
  return { vm, close: () => app.unmount() }
}

test('an unrecognized auth type or credential mode shows the raw backend value', async () => {
  const f = await mountPage(payload({
    auth_type: 'future_auth_type',
    credential_mode: 'future_mode',
  }))
  try {
    assert.equal(f.vm.authTypeLabel, 'future_auth_type')
    assert.equal(f.vm.credentialModeLabel, 'future_mode')
  } finally { f.close() }
})

test('an empty value shows the localized unknown label and a known one its translation', async () => {
  const f = await mountPage(payload({
    auth_type: '',
    credential_mode: 'ecs_instance_role',
  }))
  try {
    assert.equal(f.vm.authTypeLabel, 'Unknown')
    assert.equal(f.vm.credentialModeLabel, 'ECS instance role')
  } finally { f.close() }
})

test('a missing translation falls back to the raw enum value', async () => {
  const f = await mountPage(payload({
    auth_type: 'ram_role_arn',
    credential_mode: 'static_access_key',
  }))
  try {
    assert.equal(f.vm.authTypeLabel, 'ram_role_arn')
    assert.equal(f.vm.credentialModeLabel, 'static_access_key')
  } finally { f.close() }
})
