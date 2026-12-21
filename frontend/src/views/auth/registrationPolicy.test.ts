import assert from 'node:assert/strict'
import test from 'node:test'
import { canRegister, emailDomainAllowed } from './registrationPolicy'

for (const [mode, withoutInvite, withInvite] of [
  ['self_serve', true, true],
  ['invite_register', false, true],
  ['invite_only', false, false],
  ['', false, false],
  ['unknown', false, false],
] as const) {
  test(`registration entry for ${mode || 'unavailable configuration'}`, () => {
    assert.equal(canRegister(mode, false), withoutInvite)
    assert.equal(canRegister(mode, true), withInvite)
  })
}

test('registration allowlist admits only the configured email domains', () => {
  // An empty list means "no restriction".
  assert.equal(emailDomainAllowed('alice@example.com', []), true)
  assert.equal(emailDomainAllowed('alice@example.com', undefined), true)
  // Exact match, case-insensitive, and a leading "@" on the entry is tolerated.
  assert.equal(emailDomainAllowed('alice@EXAMPLE.com', ['example.com']), true)
  assert.equal(emailDomainAllowed('alice@example.com', ['@example.com']), true)
  // Subdomains are listed explicitly, not implied by the parent.
  assert.equal(emailDomainAllowed('alice@mail.example.com', ['example.com']), false)
  // Lookalike domains must not pass.
  assert.equal(emailDomainAllowed('alice@notexample.com', ['example.com']), false)
  assert.equal(emailDomainAllowed('alice@example.com.evil.example', ['example.com']), false)
  // Malformed addresses never pass a non-empty list.
  assert.equal(emailDomainAllowed('alice', ['example.com']), false)
  assert.equal(emailDomainAllowed('alice@', ['example.com']), false)
})
