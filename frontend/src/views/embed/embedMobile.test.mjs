import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const read = (path) => readFileSync(new URL(path, import.meta.url), 'utf8')

const page = read('./EmbedPage.vue')
const core = read('./EmbedChatCore.vue')
const inputField = read('../../components/EmbedInputField.vue')
const embedMain = read('../../embed-main.ts')

test('the embed shell tracks the dynamic viewport and the keyboard inset', () => {
  assert.match(page, /height: 100vh;\s*\n\s*height: calc\(100vh - var\(--app-keyboard-inset, 0px\)\);\s*\n\s*height: calc\(100dvh - var\(--app-keyboard-inset, 0px\)\);/)
  assert.match(page, /padding-top: env\(safe-area-inset-top, 0px\);/)
  assert.match(page, /'--app-keyboard-inset': `\$\{keyboardInset\.value\}px`/)
})

test('the embed entry loads the mobile baseline, so the H5 surface gets iOS text fixes', () => {
  assert.match(embedMain, /import ["']@\/assets\/theme\/mobile\.less["'];?/)
})

test('the embed composer keeps clear of the home indicator without double-counting the keyboard', () => {
  assert.match(core, /padding: 8px 16px max\(16px, calc\(env\(safe-area-inset-bottom, 0px\) - var\(--app-keyboard-inset, 0px\)\)\);/)
})

test('the embed composer input is 16px so iOS does not zoom on focus', () => {
  assert.match(inputField, /&__textarea\s*\{[\s\S]*?font-size:\s*var\(--app-text-xl\);/)
})

test('the embed page keeps clear of the left and right unsafe areas', () => {
  assert.match(page, /padding-left: env\(safe-area-inset-left, 0px\);/)
  assert.match(page, /padding-right: env\(safe-area-inset-right, 0px\);/)
})
