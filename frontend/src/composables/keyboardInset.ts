import { onBeforeUnmount, onMounted, ref, type Ref } from 'vue'
import { getRootZoom } from '../utils/zoom'

export interface VisualViewportLike {
  height: number
  scale: number
}

export interface KeyboardInsetTarget {
  visualViewport?: VisualViewport | null
  innerHeight: number
  requestAnimationFrame?: (callback: () => void) => number
  matchMedia?: (query: string) => { matches: boolean }
  addEventListener(type: string, handler: (event?: any) => void): void
  removeEventListener(type: string, handler: (event?: any) => void): void
}

// A keyboard occupies a large share of every phone's viewport; smaller
// shrinkages come from the address bar collapsing or a pinch gesture.
const KEYBOARD_MIN_INSET = 120

export function isEditableTarget(element: EventTarget | null): boolean {
  if (!element || typeof element !== 'object') return false
  const el = element as { tagName?: unknown; isContentEditable?: unknown }
  const tag = typeof el.tagName === 'string' ? el.tagName.toUpperCase() : ''
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true
  return el.isContentEditable === true
}

// Shadow DOM retargets focusin to the custom-element host, so the inner
// editable has to be looked up through the composed path. Returns the
// editable element itself so scrollIntoView targets it, not the host.
function editableElement(event: Event): EventTarget | null {
  const composedPath = (event as { composedPath?: () => EventTarget[] }).composedPath
  if (typeof composedPath === 'function') {
    const path = composedPath.call(event)
    if (Array.isArray(path)) {
      const editable = path.find(isEditableTarget)
      if (editable) return editable
    }
  }
  return isEditableTarget(event.target) ? event.target : null
}

// document.activeElement stops at a shadow host, so descend into open
// shadow roots to find the element that actually holds focus.
function deepActiveElement(ownerDocument: Document): EventTarget | null {
  let active: Element | null = ownerDocument.activeElement
  while (active && active.shadowRoot?.activeElement) {
    active = active.shadowRoot.activeElement
  }
  return active
}

/**
 * Keyboard height in visual pixels, or 0 when the keyboard is not open.
 *
 * `zoom` is the root `<html>` zoom (user font-size preference): the
 * browser reports viewport sizes in visual pixels, but CSS lengths are
 * multiplied by the zoom, so the value handed to CSS must be divided.
 */
export function keyboardInsetPx(
  viewport: VisualViewportLike | null | undefined,
  innerHeight: number,
  minInset = KEYBOARD_MIN_INSET,
  zoom: number = getRootZoom(),
): number {
  if (!viewport) return 0
  const { height, scale } = viewport
  if (!Number.isFinite(height) || !Number.isFinite(scale) || !Number.isFinite(innerHeight)) return 0
  // Pinch zoom shrinks the visual viewport the same way the keyboard does.
  if (scale > 1) return 0
  if (!Number.isFinite(zoom) || zoom <= 0) zoom = 1
  const inset = innerHeight - height
  return inset >= minInset ? Math.round(inset) / zoom : 0
}

/**
 * Height the on-screen keyboard takes from bottom-anchored UI, in CSS pixels.
 *
 * iOS keeps the layout viewport at full height while the software keyboard
 * overlays it, so fixed and absolute bottom bars end up behind the keyboard;
 * the visual viewport is the one that shrinks. Android Chrome 108+ defaults to
 * resizes-visual (layout viewport unchanged, visual viewport shrinks), which
 * produces the same inset. Under resizes-content, both viewports shrink
 * together and the inset is 0, so no adjustment is needed.
 *
 * The inset is tracked only while an editable field has focus. The field is
 * scrolled into view on the focus frame (touch devices, where the keyboard may
 * never be reported) and again on every frame where the keyboard is first
 * detected, which is what actually moves the field on webviews that raise the
 * keyboard a few frames late.
 */
export function useKeyboardInset(
  target: KeyboardInsetTarget | undefined = typeof window === 'undefined' ? undefined : window,
  options: {
    document?: Document
    getRootZoom?: () => number
  } = {},
): Ref<number> {
  const inset = ref(0)
  const viewport = target?.visualViewport
  const ownerDocument = options.document ?? (typeof document !== 'undefined' ? document : undefined)
  const zoom = options.getRootZoom ?? getRootZoom
  if (!target || !viewport || !ownerDocument) return inset

  let editableHasFocus = false
  let focusedField: EventTarget | null = null
  let revealedInLastUpdate = false

  const revealSoon = target.requestAnimationFrame
    ? target.requestAnimationFrame.bind(target)
    : typeof requestAnimationFrame === 'function'
      ? (cb: () => void) => requestAnimationFrame(cb)
      : (cb: () => void) => { cb(); return 0 }

  // Cached once but read at focus time: a MediaQueryList is live, so a
  // pointer change (e.g. detaching a tablet keyboard) is picked up without
  // re-querying or subscribing to change events.
  const coarseQuery =
    typeof target.matchMedia === 'function' ? target.matchMedia('(pointer: coarse)') : undefined

  // Two triggers with different reachability: the focus frame is the only
  // chance on a webview that never reports a shrinking visual viewport, while
  // the frame where the keyboard is first detected is what actually moves the
  // field on webviews that raise the keyboard a few frames late. Each fresh
  // 0 -> positive transition reveals once, so a keyboard that is dismissed and
  // raised again within one focus episode is revealed again on purpose.
  const revealFocusedField = (field: EventTarget | null) => {
    if (!field) return
    const element = field as {
      isConnected?: boolean
      scrollIntoView?: (options: { block: 'nearest' }) => void
    }
    const scrollIntoView = element.scrollIntoView
    if (typeof scrollIntoView !== 'function') return
    revealSoon(() => {
      // By the time this frame runs the user may have left the field, moved on
      // to another one, or the webview may have dropped the node without
      // dispatching focusout. Only a still-focused field that is still in the
      // document gets scrolled, and a dropped node stops being referenced.
      if (!editableHasFocus || focusedField !== field) return
      if (element.isConnected === false) {
        focusedField = null
        return
      }
      scrollIntoView.call(element, { block: 'nearest' })
    })
  }

  const update = () => {
    if (!editableHasFocus) {
      inset.value = 0
      return
    }
    const previous = inset.value
    inset.value = keyboardInsetPx(viewport, target.innerHeight, KEYBOARD_MIN_INSET, zoom())
    // Software keyboards usually rise a few frames after focus, so the inset
    // is often first seen here rather than in the focus handler.
    if (inset.value > 0 && previous <= 0) {
      revealedInLastUpdate = true
      revealFocusedField(focusedField)
    }
  }

  const focusIn = (event: Event) => {
    const field = editableElement(event)
    if (!field) return
    editableHasFocus = true
    focusedField = field
    revealedInLastUpdate = false
    update()
    // A webview that pins the visual viewport keeps the inset at 0 even
    // with the keyboard open, so touch devices still need the scroll
    // fallback. Desktop focus must not touch page scroll: chat views
    // deliberately stay pinned only while the user is reading.
    if (inset.value <= 0 && !coarseQuery?.matches) return
    // The update above already revealed this field in the same frame.
    if (revealedInLastUpdate) return
    revealFocusedField(field)
  }

  const focusOut = (event?: Event) => {
    // activeElement is not guaranteed to have moved off the field yet when
    // focusout fires, so record the blur explicitly instead of re-reading it.
    const leaving = event ? editableElement(event) : null
    // Some webviews raise focusin on the next field before the previous one's
    // blur arrives; dropping that stale blur keeps the new field's inset and
    // its queued reveal alive instead of clearing them a frame later.
    if (leaving && focusedField && focusedField !== leaving) return
    editableHasFocus = false
    focusedField = null
    revealedInLastUpdate = false
    update()
  }

  onMounted(() => {
    const active = deepActiveElement(ownerDocument)
    editableHasFocus = isEditableTarget(active)
    focusedField = editableHasFocus ? active : null
    viewport.addEventListener('resize', update)
    viewport.addEventListener('scroll', update)
    target.addEventListener('focusin', focusIn)
    target.addEventListener('focusout', focusOut)
    update()
  })

  onBeforeUnmount(() => {
    viewport.removeEventListener('resize', update)
    viewport.removeEventListener('scroll', update)
    target.removeEventListener('focusin', focusIn)
    target.removeEventListener('focusout', focusOut)
    // A reveal queued for the next frame must not scroll after the owner is
    // gone; clearing the focus state makes the queued callback a no-op.
    editableHasFocus = false
    focusedField = null
    revealedInLastUpdate = false
  })

  return inset
}
