import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import { createContext, runInContext } from 'node:vm'
import { compileScript, parse } from '@vue/compiler-sfc'
import ts from 'typescript'
import { createRenderer, defineComponent, h, nextTick, ref } from 'vue'

// Mounts the real System Info page and observes the license row: the page
// decides visibility from the /licenses/ probe, so a deployment without the
// bundle must not show the entry and a deployment that serves it must.
const require = createRequire(import.meta.url)
const filename = fileURLToPath(new URL('./SystemInfo.vue', import.meta.url))
const { descriptor } = parse(readFileSync(filename, 'utf8'), { filename })
const compiled = ts.transpileModule(
  compileScript(descriptor, { id: 'system-info-licenses', inlineTemplate: true }).content,
  { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 } },
).outputText

// The probe helper is evaluated in the same context as the page, so it sees
// the same global fetch the page would use in the browser.
const bundleCompiled = ts.transpileModule(
  readFileSync(new URL('./licensesBundle.ts', import.meta.url), 'utf8'),
  { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 } },
).outputText

interface Element {
  tag: string
  props: Record<string, unknown>
  children: Element[]
  text: string
  parent: Element | null
}

function element(tag: string): Element {
  return { tag, props: {}, children: [], text: '', parent: null }
}

type FetchStub = (url: string, init?: { method?: string }) => Promise<{
  ok: boolean
  headers: { get(name: string): string | null }
}>

async function mountSystemInfo(fetchImpl: FetchStub) {
  const exports: any = {}
  const calls: Array<{ url: string; method?: string }> = []
  const t = (key: string) => key
  const sandbox: Record<string, unknown> = {
    exports,
    __FRONTEND_VERSION__: '0.0.0-test',
    __FRONTEND_COMMIT__: 'testcommit',
    setInterval, clearInterval,
    fetch: (url: string, init?: { method?: string }) => {
      calls.push({ url, method: init?.method })
      return fetchImpl(url, init)
    },
    require(name: string) {
      if (name === 'vue') return require('vue')
      if (name === 'vue-i18n') return { useI18n: () => ({ t, te: () => false, locale: ref('en-US') }) }
      if (name === '@/stores/editorResources') {
        return {
          useEditorResourcesStore: () => ({
            systemInfo: { version: '0.0.0' },
            ensureSystemInfo: async () => {},
          }),
        }
      }
      if (name === '@/utils/docsUrl') return { docsUrl: () => 'https://docs.example.invalid/' }
      if (name === './licensesBundle') return bundleExports
      throw new Error(`Unexpected dependency: ${name}`)
    },
  }
  const context = createContext(sandbox)
  // The helper module keeps its own exports object: the component's module
  // scope must not shadow the constants it reads.
  sandbox.__bundle = {}
  runInContext(
    `var __bundle = {}; (function(exports){${bundleCompiled}\n})(__bundle);`,
    context,
  )
  const bundleExports: any = sandbox.__bundle
  runInContext(compiled, context)

  const root = element('root')
  const renderer = createRenderer<Element, Element>({
    createElement: (type) => element(String(type)),
    createText: (text) => {
      const node = element('#text')
      node.text = String(text)
      return node
    },
    createComment: () => element('#comment'),
    insert(child, parent, anchor) {
      const host = parent as Element
      child.parent = host
      const at = anchor ? host.children.indexOf(anchor) : -1
      if (at >= 0) host.children.splice(at, 0, child)
      else host.children.push(child)
    },
    remove(child) {
      const host = child.parent
      if (host) {
        const at = host.children.indexOf(child)
        if (at >= 0) host.children.splice(at, 1)
      }
      child.parent = null
    },
    setElementText(node, text) { node.text = String(text) },
    setText(node, text) { node.text = String(text) },
    patchProp(node, key, _prev, next) { node.props[key] = next },
    parentNode: (node) => node.parent ?? null,
    nextSibling: (node) => {
      const host = node.parent
      if (!host) return null
      const at = host.children.indexOf(node)
      return at >= 0 ? host.children[at + 1] ?? null : null
    },
  })
  const app = renderer.createApp(exports.default)
  app.config.globalProperties.$t = t
  // The page renders TDesign components; stub them so the tree keeps the
  // real element structure (and the link's href) without the warnings.
  app.component('t-link', defineComponent({
    inheritAttrs: false,
    setup: (_props, { attrs, slots }) => () => h('a', attrs, slots.default?.()),
  }))
  app.component('t-tag', defineComponent({
    setup: (_props, { slots }) => () => h('span', {}, slots.default?.()),
  }))
  app.component('t-alert', defineComponent({
    setup: (_props, { slots }) => () => h('div', {}, slots.default?.()),
  }))
  app.component('t-button', defineComponent({
    setup: (_props, { slots }) => () => h('button', {}, slots.default?.()),
  }))
  app.component('t-loading', defineComponent({ setup: () => () => h('span') }))
  app.mount(root as any)
  for (let i = 0; i < 4; i++) {
    await new Promise(resolve => setImmediate(resolve))
    await nextTick()
  }
  return { root, calls, close: () => app.unmount() }
}

function findLicenseLink(root: Element): Element | undefined {
  const stack: Element[] = [root]
  while (stack.length) {
    const node = stack.pop()!
    if (node.props.href === '/licenses/') return node
    stack.push(...node.children)
  }
  return undefined
}

function renderedText(root: Element): string {
  const parts: string[] = []
  const stack: Element[] = [root]
  while (stack.length) {
    const node = stack.pop()!
    if (node.text) parts.push(node.text)
    stack.push(...node.children)
  }
  return parts.join(' ')
}

function ok(contentType: string | null): FetchStub {
  return async () => ({ ok: true, headers: { get: () => contentType } })
}

test('the license link is rendered when the bundle is served', async () => {
  const f = await mountSystemInfo(ok('text/markdown'))
  try {
    assert.deepEqual(f.calls, [{ url: '/licenses/THIRD_PARTY_NOTICES.md', method: 'HEAD' }])
    const link = findLicenseLink(f.root)
    assert.ok(link, 'the license link must be rendered')
    assert.equal(link.props.target, '_blank')
    assert.equal(link.props.rel, 'noopener noreferrer')
    assert.match(renderedText(f.root), /system\.licensesLabel/)
    assert.match(renderedText(f.root), /system\.licensesLink/)
  } finally { f.close() }
})

test('the license link is hidden when the bundle is not served', async () => {
  for (const [label, impl] of [
    ['not found', async () => ({ ok: false, headers: { get: () => 'text/html' } })],
    ['SPA fallback', ok('text/html')],
    ['network error', async () => { throw new Error('offline') }],
  ] as Array<[string, FetchStub]>) {
    const f = await mountSystemInfo(impl)
    try {
      assert.equal(findLicenseLink(f.root), undefined, label)
      assert.doesNotMatch(renderedText(f.root), /system\.licensesLabel/, label)
    } finally { f.close() }
  }
})
