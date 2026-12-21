import assert from 'node:assert/strict'
import test from 'node:test'

import { isDeviceVerificationCode, maskEmailForHint } from './deviceVerification'

test('accepts exactly six digits', () => {
  assert.equal(isDeviceVerificationCode('123456'), true)
  assert.equal(isDeviceVerificationCode(' 123456 '), true)
  assert.equal(isDeviceVerificationCode('12345'), false)
  assert.equal(isDeviceVerificationCode('1234567'), false)
  assert.equal(isDeviceVerificationCode('12 456'), false)
  assert.equal(isDeviceVerificationCode('12345a'), false)
  assert.equal(isDeviceVerificationCode(''), false)
  assert.equal(isDeviceVerificationCode(null), false)
  assert.equal(isDeviceVerificationCode(123456), false)
})

test('masks the local part but keeps the domain', () => {
  assert.equal(maskEmailForHint('alice@example.com'), 'a***@example.com')
  assert.equal(maskEmailForHint('  bob@example.com '), 'b***@example.com')
  // A non-address is returned trimmed rather than mangled.
  assert.equal(maskEmailForHint('not-an-email'), 'not-an-email')
  assert.equal(maskEmailForHint(''), '')
  assert.equal(maskEmailForHint(undefined as unknown as string), '')
})
