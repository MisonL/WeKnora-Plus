import assert from 'node:assert/strict'
import test from 'node:test'

import { registrationCodeCooldownSeconds } from './registrationCodeCooldown'

test('registration code countdown follows the deadline after delayed timer ticks', () => {
  const deadline = 60_000

  assert.equal(registrationCodeCooldownSeconds(deadline, 0), 60)
  assert.equal(registrationCodeCooldownSeconds(deadline, 1_001), 59)
  assert.equal(registrationCodeCooldownSeconds(deadline, 59_001), 1)
  assert.equal(registrationCodeCooldownSeconds(deadline, deadline), 0)
  assert.equal(registrationCodeCooldownSeconds(deadline, deadline + 30_000), 0)
})
