import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const source = readFileSync(new URL('./Login.vue', import.meta.url), 'utf8')
const tabletStyles = source.slice(
  source.indexOf('@media (max-width: 768px)'),
  source.indexOf('@media (max-width: 480px)'),
)
const firstPhoneQuery = source.indexOf('@media (max-width: 480px)')
const nextQueryAfterPhone = source.indexOf('@media ', firstPhoneQuery + 1)
const phoneStyles = source.slice(firstPhoneQuery, nextQueryAfterPhone === -1 ? source.length : nextQueryAfterPhone)

test('phone login puts the form before the showcase and reserves room for the header', () => {
  assert.match(tabletStyles, /\.login-layout\s*\{[\s\S]*?flex-direction:\s*column;[\s\S]*?padding-top:\s*calc\(env\(safe-area-inset-top, 0px\) \+ 64px\);/)
  assert.match(tabletStyles, /\.form-section\s*\{[\s\S]*?order:\s*-1;/)
})

test('narrow login headers use icon-only links to avoid overlapping the logo', () => {
  assert.match(phoneStyles, /\.header-links\s*\{[\s\S]*?\.link-text\s*\{\s*display:\s*none;/)
})

test('the tablet layout reserves room for the iOS status bar', () => {
  assert.match(tabletStyles, /padding-top:\s*calc\(env\(safe-area-inset-top, 0px\) \+ 64px\);/)
  assert.match(tabletStyles, /padding-bottom:\s*env\(safe-area-inset-bottom, 0px\);/)
  assert.match(tabletStyles, /\.header-logo\s*\{[\s\S]*?top:\s*calc\(env\(safe-area-inset-top, 0px\) \+ 22px\);/)
  assert.match(tabletStyles, /\.header-links\s*\{[\s\S]*?top:\s*calc\(env\(safe-area-inset-top, 0px\) \+ 18px\);/)
})

test('phone header links keep a 44px touch target', () => {
  assert.match(phoneStyles, /\.header-link\s*\{[\s\S]*?box-sizing:\s*border-box;[\s\S]*?min-width:\s*44px;[\s\S]*?min-height:\s*44px;/)
})

test('the phone header links also stay below the status bar', () => {
  assert.match(phoneStyles, /\.header-links\s*\{[\s\S]*?top:\s*calc\(env\(safe-area-inset-top, 0px\) \+ 14px\);/)
})

test('the phone logo stays below the status bar', () => {
  assert.match(phoneStyles, /\.header-logo\s*\{[\s\S]*?top:\s*calc\(env\(safe-area-inset-top, 0px\) \+ 18px\);/)
})
