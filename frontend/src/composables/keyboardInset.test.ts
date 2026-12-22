import assert from 'node:assert/strict'
import test from 'node:test'
import { createRenderer } from 'vue'
import { keyboardInsetPx, useKeyboardInset } from './keyboardInset'

test('reports the keyboard height when the visual viewport shrinks', () => {
  assert.equal(keyboardInsetPx({ height: 500, scale: 1 }, 800), 300)
})

test('rounds fractional viewport heights', () => {
  assert.equal(keyboardInsetPx({ height: 487.5, scale: 1 }, 800), 313)
})

test('ignores pinch zoom, which shrinks the visual viewport the same way', () => {
  assert.equal(keyboardInsetPx({ height: 300, scale: 1.5 }, 800), 0)
})

test('ignores the small difference an address bar collapse produces', () => {
  assert.equal(keyboardInsetPx({ height: 700, scale: 1 }, 800), 0)
})

test('treats the minimum inset as inclusive', () => {
  assert.equal(keyboardInsetPx({ height: 680, scale: 1 }, 800), 120)
  assert.equal(keyboardInsetPx({ height: 681, scale: 1 }, 800), 0)
})

test('returns zero without a visual viewport or with unusable numbers', () => {
  assert.equal(keyboardInsetPx(null, 800), 0)
  assert.equal(keyboardInsetPx(undefined, 800), 0)
  assert.equal(keyboardInsetPx({ height: Number.NaN, scale: 1 }, 800), 0)
  assert.equal(keyboardInsetPx({ height: 500, scale: Number.NaN }, 800), 0)
  assert.equal(keyboardInsetPx({ height: 500, scale: 1 }, Number.NaN), 0)
})

test('divides the visual-pixel inset by the root zoom before handing it to CSS', () => {
  // The browser reports the keyboard in visual pixels; CSS lengths under a
  // zoomed root are multiplied by the zoom, so 300 visual px at zoom 2 is 150.
  assert.equal(keyboardInsetPx({ height: 500, scale: 1 }, 800, 120, 2), 150)
  assert.equal(keyboardInsetPx({ height: 500, scale: 1 }, 800, 120, 1), 300)
})

test('treats a non-positive or non-finite zoom as 1', () => {
  assert.equal(keyboardInsetPx({ height: 500, scale: 1 }, 800, 120, 0), 300)
  assert.equal(keyboardInsetPx({ height: 500, scale: 1 }, 800, 120, -2), 300)
  assert.equal(keyboardInsetPx({ height: 500, scale: 1 }, 800, 120, Number.NaN), 300)
})

type Handler = (event?: any) => void

function fakeWindow(options: { coarse?: boolean } = {}) {
  const viewportHandlers = new Map<string, Set<Handler>>()
  const windowHandlers = new Map<string, Set<Handler>>()
  const documentHandlers = new Map<string, Set<Handler>>()
  const register = (map: Map<string, Set<Handler>>) => ({
    addEventListener(type: string, handler: Handler) {
      if (!map.has(type)) map.set(type, new Set())
      map.get(type)!.add(handler)
    },
    removeEventListener(type: string, handler: Handler) {
      map.get(type)?.delete(handler)
    },
  })
  const emit = (map: Map<string, Set<Handler>>) => (type: string, event?: any) => {
    for (const handler of map.get(type) ?? []) handler(event)
  }
  const viewport = {
    height: 800,
    scale: 1,
    ...register(viewportHandlers),
  }
  const document = {
    activeElement: null as any,
    ...register(documentHandlers),
  }
  let pendingRaf: (() => void)[] = []
  const coarseQuery = { matches: Boolean(options.coarse) }
  const target = {
    innerHeight: 800,
    visualViewport: viewport,
    document,
    matchMedia: (query: string) => (query === '(pointer: coarse)' ? coarseQuery : { matches: false }),
    requestAnimationFrame: (cb: () => void) => {
      pendingRaf.push(cb)
      return pendingRaf.length
    },
    ...register(windowHandlers),
  }
  return {
    target,
    viewport,
    document,
    coarseQuery,
    emitViewport: emit(viewportHandlers),
    emitWindow: emit(windowHandlers),
    emitDocument: emit(documentHandlers),
    viewportListenerCount: () => [...viewportHandlers.values()].reduce((n, set) => n + set.size, 0),
    windowListenerCount: () => [...windowHandlers.values()].reduce((n, set) => n + set.size, 0),
    flushRaf: () => {
      const callbacks = pendingRaf
      pendingRaf = []
      for (const cb of callbacks) cb()
    },
  }
}

function mountInset(target: any, getRootZoom: () => number = () => 1) {
  const renderer = createRenderer<any, any>({
    patchProp() {}, insert() {}, remove() {}, setText() {}, setElementText() {},
    createElement: () => ({}), createText: () => ({}), createComment: () => ({}),
    parentNode: () => null, nextSibling: () => null,
  })
  let inset: { value: number } = { value: -1 }
  const app = renderer.createApp({
    setup() {
      inset = useKeyboardInset(target, { document: target.document, getRootZoom }) as any
      return () => null
    },
  })
  app.mount({})
  return { app, get inset() { return inset.value } }
}

function withGlobalRaf(impl: ((cb: () => void) => number) | undefined) {
  const original = (globalThis as any).requestAnimationFrame
  if (impl === undefined) delete (globalThis as any).requestAnimationFrame
  else (globalThis as any).requestAnimationFrame = impl
  return () => {
    if (original === undefined) delete (globalThis as any).requestAnimationFrame
    else (globalThis as any).requestAnimationFrame = original
  }
}

test('registers listeners on mount, updates on resize, and removes them on unmount', () => {
  const fake = fakeWindow()
  const mounted = mountInset(fake.target)
  try {
    assert.equal(fake.viewportListenerCount(), 2, 'resize + scroll on the visual viewport')
    fake.viewport.height = 500
    fake.emitViewport('resize')
    assert.equal(mounted.inset, 0, 'no focused field, so no keyboard inset')

    const input = { tagName: 'INPUT', isContentEditable: false }
    fake.document.activeElement = input
    fake.emitWindow('focusin', { target: input })
    fake.emitViewport('resize')
    assert.equal(mounted.inset, 300)
  } finally {
    mounted.app.unmount()
  }
  assert.equal(fake.viewportListenerCount(), 0)
  assert.equal(fake.windowListenerCount(), 0)
})

test('reports the inset only while an editable field holds focus', () => {
  const fake = fakeWindow()
  const mounted = mountInset(fake.target)
  try {
    fake.viewport.height = 500
    fake.emitViewport('resize')
    assert.equal(mounted.inset, 0, 'no focused field, no keyboard')

    const input = { tagName: 'INPUT', isContentEditable: false }
    fake.document.activeElement = input
    fake.emitWindow('focusin', { target: input })
    fake.emitViewport('resize')
    assert.equal(mounted.inset, 300)

    // focusout fires while activeElement still points at the field;
    // the inset must clear without relying on a later resize event.
    fake.emitWindow('focusout', { target: input })
    assert.equal(mounted.inset, 0, 'focusout itself must clear the inset')
    fake.emitViewport('resize')
    assert.equal(mounted.inset, 0, 'later resize events must not resurrect the inset')
  } finally {
    mounted.app.unmount()
  }
})

test('keeps the inset when focus moves from one editable field to another', () => {
  const fake = fakeWindow()
  const mounted = mountInset(fake.target)
  try {
    fake.viewport.height = 500
    const input = { tagName: 'INPUT', isContentEditable: false }
    const textarea = { tagName: 'TEXTAREA', isContentEditable: false }
    fake.document.activeElement = input
    fake.emitWindow('focusin', { target: input })
    fake.emitWindow('focusout', { target: input })
    fake.document.activeElement = textarea
    fake.emitWindow('focusin', { target: textarea })
    assert.equal(mounted.inset, 300)
  } finally {
    mounted.app.unmount()
  }
})

test('keeps the inset when a field is already focused at mount', () => {
  const fake = fakeWindow()
  fake.viewport.height = 500
  fake.document.activeElement = { tagName: 'INPUT', isContentEditable: false }
  const mounted = mountInset(fake.target)
  try {
    assert.equal(mounted.inset, 300)
  } finally {
    mounted.app.unmount()
  }
})

test('ignores focus on a non-editable element', () => {
  const fake = fakeWindow()
  const mounted = mountInset(fake.target)
  try {
    fake.viewport.height = 500
    const button = { tagName: 'BUTTON', isContentEditable: false }
    fake.document.activeElement = button
    fake.emitWindow('focusin', { target: button })
    fake.emitViewport('resize')
    assert.equal(mounted.inset, 0)
  } finally {
    mounted.app.unmount()
  }
})

test('reveals the focused field when focus lands while the keyboard is already up', () => {
  const fake = fakeWindow()
  fake.viewport.height = 500
  const calls: any[] = []
  const input = { tagName: 'TEXTAREA', isContentEditable: false, scrollIntoView: (opts: any) => calls.push(opts) }
  const mounted = mountInset(fake.target)
  try {
    fake.document.activeElement = input
    fake.emitWindow('focusin', { target: input })
    assert.deepEqual(calls, [], 'scrollIntoView waits for the next frame')
    fake.flushRaf()
    assert.deepEqual(calls, [{ block: 'nearest' }])
    assert.equal(mounted.inset, 300)
  } finally {
    mounted.app.unmount()
  }
})

test('does not scroll the page when a desktop field gains focus', () => {
  const fake = fakeWindow()
  const calls: any[] = []
  const input = { tagName: 'TEXTAREA', isContentEditable: false, scrollIntoView: (opts: any) => calls.push(opts) }
  const mounted = mountInset(fake.target)
  try {
    fake.document.activeElement = input
    fake.emitWindow('focusin', { target: input })
    fake.flushRaf()
    assert.deepEqual(calls, [], 'desktop focus must not override the user scroll position')
  } finally {
    mounted.app.unmount()
  }
})

test('recognizes an editable target inside a shadow DOM composed path and reveals that element', () => {
  const fake = fakeWindow()
  fake.viewport.height = 500
  const calls: any[] = []
  const input = { tagName: 'INPUT', isContentEditable: false, scrollIntoView: (opts: any) => calls.push(opts) }
  const host = {
    tagName: 'CUSTOM-EDITOR',
    isContentEditable: false,
    scrollIntoView: (opts: any) => calls.push({ host: opts }),
  }
  const event = {
    target: host,
    composedPath: () => [input, host],
  }
  const mounted = mountInset(fake.target)
  try {
    fake.document.activeElement = host as any
    fake.emitWindow('focusin', event)
    fake.flushRaf()
    assert.deepEqual(calls, [{ block: 'nearest' }], 'the inner editable is scrolled, not the host')
    assert.equal(mounted.inset, 300)
  } finally {
    mounted.app.unmount()
  }
})

test('keeps the inset when a shadow host is already focused at mount', () => {
  const fake = fakeWindow()
  fake.viewport.height = 500
  const input = { tagName: 'INPUT', isContentEditable: false }
  fake.document.activeElement = { tagName: 'CUSTOM-EDITOR', shadowRoot: { activeElement: input } }
  const mounted = mountInset(fake.target)
  try {
    assert.equal(mounted.inset, 300)
  } finally {
    mounted.app.unmount()
  }
})

test('picks up a pointer change after mount when deciding whether to scroll', () => {
  const fake = fakeWindow()
  const calls: any[] = []
  const input = { tagName: 'INPUT', isContentEditable: false, scrollIntoView: (opts: any) => calls.push(opts) }
  const mounted = mountInset(fake.target)
  try {
    fake.document.activeElement = input
    fake.emitWindow('focusin', { target: input })
    fake.flushRaf()
    assert.deepEqual(calls, [], 'fine pointer, no inset: no scroll')

    fake.emitWindow('focusout', { target: input })
    fake.coarseQuery.matches = true
    fake.emitWindow('focusin', { target: input })
    fake.flushRaf()
    assert.deepEqual(calls, [{ block: 'nearest' }], 'touch pointer after mount enables the fallback')
  } finally {
    mounted.app.unmount()
  }
})

test('reveals the focused field with the global animation frame when the host has none', async () => {
  const restore = withGlobalRaf((cb) => setTimeout(cb, 0) as unknown as number)
  try {
    const fake = fakeWindow()
    fake.viewport.height = 500
    delete (fake.target as any).requestAnimationFrame
    const calls: any[] = []
    const input = { tagName: 'INPUT', isContentEditable: false, scrollIntoView: (opts: any) => calls.push(opts) }
    const mounted = mountInset(fake.target)
    try {
      fake.document.activeElement = input
      fake.emitWindow('focusin', { target: input })
      assert.deepEqual(calls, [], 'the global animation frame defers reveal')
      await new Promise((resolve) => setTimeout(resolve, 0))
      assert.deepEqual(calls, [{ block: 'nearest' }])
    } finally {
      mounted.app.unmount()
    }
  } finally {
    restore()
  }
})

test('reveals the focused field immediately when no animation frame is available', () => {
  const restore = withGlobalRaf(undefined)
  try {
    const fake = fakeWindow()
    fake.viewport.height = 500
    delete (fake.target as any).requestAnimationFrame
    const calls: any[] = []
    const input = { tagName: 'INPUT', isContentEditable: false, scrollIntoView: (opts: any) => calls.push(opts) }
    const mounted = mountInset(fake.target)
    try {
      fake.document.activeElement = input
      fake.emitWindow('focusin', { target: input })
      assert.deepEqual(calls, [{ block: 'nearest' }])
    } finally {
      mounted.app.unmount()
    }
  } finally {
    restore()
  }
})

test('reveals the focused field when the keyboard rises after the focus frame', () => {
  const fake = fakeWindow()
  const calls: any[] = []
  const input = { tagName: 'INPUT', isContentEditable: false, scrollIntoView: (opts: any) => calls.push(opts) }
  const mounted = mountInset(fake.target)
  try {
    fake.document.activeElement = input
    fake.emitWindow('focusin', { target: input })
    fake.flushRaf()
    assert.deepEqual(calls, [], 'no keyboard yet on a fine pointer: no scroll')

    fake.viewport.height = 500
    fake.emitViewport('resize')
    assert.deepEqual(calls, [], 'the reveal waits for the next frame')
    fake.flushRaf()
    assert.deepEqual(calls, [{ block: 'nearest' }], 'the field is revealed once the keyboard is detected')

    fake.viewport.height = 480
    fake.emitViewport('resize')
    fake.flushRaf()
    assert.equal(calls.length, 1, 'no new 0-to-positive transition, so no extra reveal')
    assert.equal(mounted.inset, 320)
  } finally {
    mounted.app.unmount()
  }
})

test('drops a reveal that was queued before focus left the field', () => {
  const fake = fakeWindow({ coarse: true })
  const calls: any[] = []
  const input = { tagName: 'INPUT', isContentEditable: false, scrollIntoView: (opts: any) => calls.push(opts) }
  const mounted = mountInset(fake.target)
  try {
    fake.document.activeElement = input
    fake.emitWindow('focusin', { target: input })
    fake.emitWindow('focusout', { target: input })
    fake.flushRaf()
    assert.deepEqual(calls, [], 'the user left the field before the frame ran')
  } finally {
    mounted.app.unmount()
  }
})

test('does not reveal a field that was removed without a focusout event', () => {
  const fake = fakeWindow()
  const calls: any[] = []
  const input = {
    tagName: 'INPUT',
    isContentEditable: false,
    isConnected: true,
    scrollIntoView: (opts: any) => calls.push(opts),
  }
  const mounted = mountInset(fake.target)
  try {
    fake.document.activeElement = input
    fake.emitWindow('focusin', { target: input })
    fake.flushRaf()
    assert.deepEqual(calls, [], 'fine pointer without a keyboard: nothing queued')

    input.isConnected = false
    fake.viewport.height = 500
    fake.emitViewport('resize')
    fake.flushRaf()
    assert.deepEqual(calls, [], 'a detached field must not be scrolled')
    assert.equal(mounted.inset, 300, 'the inset itself is still reported while focused')
  } finally {
    mounted.app.unmount()
  }
})

test('reveals a focused field on a touch webview that never reports a keyboard', () => {
  const fake = fakeWindow({ coarse: true })
  const calls: any[] = []
  const input = { tagName: 'INPUT', isContentEditable: false, scrollIntoView: (opts: any) => calls.push(opts) }
  const mounted = mountInset(fake.target)
  try {
    fake.document.activeElement = input
    fake.emitWindow('focusin', { target: input })
    fake.flushRaf()
    assert.deepEqual(calls, [{ block: 'nearest' }], 'the focus frame is the only chance on a pinned webview')
    assert.equal(mounted.inset, 0)
  } finally {
    mounted.app.unmount()
  }
})

test('reveals again when a touch webview reports the keyboard after the focus frame', () => {
  const fake = fakeWindow({ coarse: true })
  const calls: any[] = []
  const input = { tagName: 'INPUT', isContentEditable: false, scrollIntoView: (opts: any) => calls.push(opts) }
  const mounted = mountInset(fake.target)
  try {
    fake.document.activeElement = input
    fake.emitWindow('focusin', { target: input })
    fake.flushRaf()
    assert.equal(calls.length, 1, 'the focus frame ran before the keyboard was up')

    fake.viewport.height = 500
    fake.emitViewport('resize')
    fake.flushRaf()
    assert.equal(calls.length, 2, 'the moment the keyboard is detected the field must be revealed again')
    assert.equal(mounted.inset, 300)
  } finally {
    mounted.app.unmount()
  }
})

test('does not scroll a field the user switched away from before the frame ran', () => {
  const fake = fakeWindow()
  fake.viewport.height = 500
  const first: any[] = []
  const second: any[] = []
  const inputA = { tagName: 'INPUT', isContentEditable: false, scrollIntoView: (opts: any) => first.push(opts) }
  const inputB = { tagName: 'INPUT', isContentEditable: false, scrollIntoView: (opts: any) => second.push(opts) }
  const mounted = mountInset(fake.target)
  try {
    fake.document.activeElement = inputA
    fake.emitWindow('focusin', { target: inputA })
    fake.document.activeElement = inputB
    fake.emitWindow('focusin', { target: inputB })
    fake.flushRaf()
    assert.deepEqual(first, [], 'the abandoned field must not be scrolled')
    assert.deepEqual(second, [{ block: 'nearest' }])
  } finally {
    mounted.app.unmount()
  }
})

test('reveals again when the keyboard is dismissed and raised in the same focus episode', () => {
  const fake = fakeWindow()
  fake.viewport.height = 500
  const calls: any[] = []
  const input = { tagName: 'INPUT', isContentEditable: false, scrollIntoView: (opts: any) => calls.push(opts) }
  const mounted = mountInset(fake.target)
  try {
    fake.document.activeElement = input
    fake.emitWindow('focusin', { target: input })
    fake.flushRaf()
    assert.equal(calls.length, 1)

    fake.viewport.height = 800
    fake.emitViewport('resize')
    fake.flushRaf()
    assert.equal(calls.length, 1, 'the keyboard went away: nothing to reveal')
    assert.equal(mounted.inset, 0)

    fake.viewport.height = 500
    fake.emitViewport('resize')
    fake.flushRaf()
    assert.equal(calls.length, 2, 'a keyboard raised again must reveal the field again')
  } finally {
    mounted.app.unmount()
  }
})

test('ignores a stale blur that arrives after focus moved to the next field', () => {
  const fake = fakeWindow()
  fake.viewport.height = 500
  const callsA: any[] = []
  const callsB: any[] = []
  // Both fields are the same control type on purpose: the guard has to compare
  // element identity, and an implementation that degrades to comparing tagName
  // must fail here.
  const inputA = { tagName: 'INPUT', isContentEditable: false, scrollIntoView: (opts: any) => callsA.push(opts) }
  const inputB = { tagName: 'INPUT', isContentEditable: false, scrollIntoView: (opts: any) => callsB.push(opts) }
  const mounted = mountInset(fake.target)
  try {
    // Focus state is driven by the events only; activeElement is read once at
    // mount, so it is deliberately not assigned here.
    fake.emitWindow('focusin', { target: inputA })
    fake.flushRaf()
    assert.deepEqual(callsA, [{ block: 'nearest' }])

    // Some webviews raise focusin on the new field before the blur of the old
    // one arrives; that late blur must not wipe the new field's state.
    fake.emitWindow('focusin', { target: inputB })
    fake.emitWindow('focusout', { target: inputA })
    assert.equal(mounted.inset, 300, 'the keyboard is still up on the new field')
    fake.flushRaf()
    assert.deepEqual(callsB, [{ block: 'nearest' }], 'the new field still gets revealed')

    // A blur of the field that actually holds focus still clears everything.
    fake.emitWindow('focusout', { target: inputB })
    assert.equal(mounted.inset, 0)
  } finally {
    mounted.app.unmount()
  }
})

test('drops a queued reveal for a field removed before the frame ran', () => {
  const fake = fakeWindow()
  fake.viewport.height = 500
  const calls: any[] = []
  const input = {
    tagName: 'INPUT',
    isContentEditable: false,
    isConnected: true,
    scrollIntoView: (opts: any) => calls.push(opts),
  }
  const mounted = mountInset(fake.target)
  try {
    fake.emitWindow('focusin', { target: input })
    input.isConnected = false
    fake.flushRaf()
    assert.deepEqual(calls, [], 'the node left the document before the frame')

    input.isConnected = true
    fake.viewport.height = 800
    fake.emitViewport('resize')
    fake.viewport.height = 500
    fake.emitViewport('resize')
    fake.flushRaf()
    assert.deepEqual(calls, [], 'the dropped reference must not come back as a reveal target')
  } finally {
    mounted.app.unmount()
  }
})

test('registers nothing when visualViewport is unavailable', () => {
  const fake = fakeWindow()
  delete (fake.target as any).visualViewport
  fake.target.document = fake.document
  const mounted = mountInset(fake.target)
  try {
    assert.equal(fake.viewportListenerCount(), 0)
    assert.equal(fake.windowListenerCount(), 0)
  } finally {
    mounted.app.unmount()
  }
})

test('unmounting drops a queued reveal instead of scrolling after the page is gone', () => {
  const fake = fakeWindow({ coarse: true })
  const calls: any[] = []
  const input = { tagName: 'INPUT', isContentEditable: false, scrollIntoView: (opts: any) => calls.push(opts) }
  const mounted = mountInset(fake.target)
  fake.document.activeElement = input
  fake.emitWindow('focusin', { target: input })
  mounted.app.unmount()
  fake.flushRaf()
  assert.deepEqual(calls, [], 'the owner is gone; the queued frame must not scroll')
})
