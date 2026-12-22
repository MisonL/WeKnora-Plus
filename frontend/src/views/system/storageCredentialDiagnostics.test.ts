import assert from 'node:assert/strict'
import test from 'node:test'

import {
  authTypeKey,
  credentialModeKey,
  durationParts,
  enumDisplayLabel,
} from './storageCredentialDiagnostics.ts'

// The six locales all define the `unknown` label, so a resolution rule that
// only asks te() can never reach the raw value. This bag stands for them.
const messages: Record<string, string> = {
  'storageCredentials.authTypes.unknown': 'Unknown',
  'storageCredentials.modes.unknown': 'Unknown',
  'storageCredentials.modes.ecsInstanceRole': 'ECS instance role',
}
const i18n = { te: (path: string) => path in messages, t: (path: string) => messages[path] ?? path }

test('a credential mode this build does not know keeps the text the service sent', () => {
  assert.equal(
    enumDisplayLabel('quantum_role', credentialModeKey('quantum_role'), 'storageCredentials.modes.unknown', i18n),
    'quantum_role',
  )
})

test('an empty value falls back to the localized unknown label', () => {
  assert.equal(
    enumDisplayLabel('', credentialModeKey(''), 'storageCredentials.modes.unknown', i18n),
    'Unknown',
  )
  assert.equal(
    enumDisplayLabel(undefined, authTypeKey(undefined), 'storageCredentials.authTypes.unknown', i18n),
    'Unknown',
  )
})

test('a known value uses its translation, and a missing translation falls back to the raw value', () => {
  assert.equal(
    enumDisplayLabel('ecs_instance_role', credentialModeKey('ecs_instance_role'),
      'storageCredentials.modes.ecsInstanceRole', i18n),
    'ECS instance role',
  )
  assert.equal(
    enumDisplayLabel('static_access_key', credentialModeKey('static_access_key'),
      'storageCredentials.modes.staticAccessKey', i18n),
    'static_access_key',
  )
})

test('credential modes map to locale keys and fall back to unknown', () => {
  assert.equal(credentialModeKey('static_access_key'), 'staticAccessKey')
  assert.equal(credentialModeKey('assume_role'), 'assumeRole')
  assert.equal(credentialModeKey('ecs_instance_role'), 'ecsInstanceRole')
  assert.equal(credentialModeKey('ecs_instance_role_assume_role'), 'ecsInstanceRoleAssumeRole')
  assert.equal(credentialModeKey('  ECS_INSTANCE_ROLE '), 'ecsInstanceRole')
  assert.equal(credentialModeKey('something_new'), 'unknown')
  assert.equal(credentialModeKey(''), 'unknown')
  assert.equal(credentialModeKey(null), 'unknown')
  assert.equal(credentialModeKey(undefined), 'unknown')
})

test('auth types map to locale keys and fall back to unknown', () => {
  assert.equal(authTypeKey('access_key'), 'accessKey')
  assert.equal(authTypeKey('ram_role_arn'), 'ramRoleArn')
  assert.equal(authTypeKey('ecs_ram_role'), 'ecsRamRole')
  assert.equal(authTypeKey('other'), 'unknown')
  assert.equal(authTypeKey(undefined), 'unknown')
})

test('durations split into at most two units, largest first', () => {
  assert.deepEqual(durationParts(0), [{ unit: 'second', value: 0 }])
  assert.deepEqual(durationParts(-5), [{ unit: 'second', value: 0 }])
  assert.deepEqual(durationParts(Number.NaN), [{ unit: 'second', value: 0 }])
  assert.deepEqual(durationParts(45), [{ unit: 'second', value: 45 }])
  assert.deepEqual(durationParts(60), [{ unit: 'minute', value: 1 }])
  assert.deepEqual(durationParts(61), [{ unit: 'minute', value: 1 }, { unit: 'second', value: 1 }])
  assert.deepEqual(durationParts(3600), [{ unit: 'hour', value: 1 }])
  assert.deepEqual(durationParts(3720), [{ unit: 'hour', value: 1 }, { unit: 'minute', value: 2 }])
  assert.deepEqual(durationParts(90061), [{ unit: 'day', value: 1 }, { unit: 'hour', value: 1 }])
  assert.deepEqual(durationParts(86400), [{ unit: 'day', value: 1 }])
})
