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

test('the one-time code fields request a numeric keyboard from the inner input', () => {
  assert.doesNotMatch(source, /inputmode=/)
  assert.equal(source.match(/type="tel" autocomplete="one-time-code"/g)?.length, 2)
})

test('tablet and phone safe-area offsets keep a plain fallback for old webviews', () => {
  assert.match(tabletStyles, /padding-top:\s*64px;[\s\S]*?padding-top:\s*calc\(env\(safe-area-inset-top, 0px\) \+ 64px\);/)
  assert.match(tabletStyles, /\.header-logo\s*\{[\s\S]*?top:\s*22px;[\s\S]*?top:\s*calc\(env\(safe-area-inset-top, 0px\) \+ 22px\);/)
  assert.match(tabletStyles, /\.header-links\s*\{[\s\S]*?top:\s*18px;[\s\S]*?top:\s*calc\(env\(safe-area-inset-top, 0px\) \+ 18px\);/)
  assert.match(phoneStyles, /\.header-links\s*\{[\s\S]*?top:\s*14px;[\s\S]*?top:\s*calc\(env\(safe-area-inset-top, 0px\) \+ 14px\);/)
  assert.match(phoneStyles, /\.header-logo\s*\{[\s\S]*?top:\s*18px;[\s\S]*?top:\s*calc\(env\(safe-area-inset-top, 0px\) \+ 18px\);/)
})

test('the device panel offers registration and carries the bearer device proof', () => {
  assert.match(source, /class="device-verify__register"[\s\S]*?@click="toggleMode"/)
  assert.match(source, /v-if="registrationEnabled"[\s\S]*?class="device-verify__register"/)
  assert.match(source, /\.device-verify__register\s*\{[\s\S]*?min-height:\s*44px;/)
  assert.match(source, /deviceToken\.value = response\.device_token \|\| ''/)
  assert.match(source, /device_token: deviceToken\.value/)
  assert.match(source, /response\.code === 'email_not_verified'[\s\S]*?cancelDeviceVerification\(\)/)
})

test('throttled sign-in copy follows the server retry-after window', () => {
  assert.equal(source.match(/throttledMessageKey\(response\.retry_after\)/g)?.length, 2)
})
