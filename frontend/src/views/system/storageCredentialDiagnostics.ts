/**
 * Presentation helpers for the SystemAdmin storage credential diagnostics
 * page. The backend reports raw enum values and integer seconds; the page
 * turns them into localized labels and compact durations so the templates
 * stay free of display logic.
 */

export type CredentialModeKey =
  | 'staticAccessKey'
  | 'assumeRole'
  | 'ecsInstanceRole'
  | 'ecsInstanceRoleAssumeRole'
  | 'unknown'

export type AuthTypeKey = 'accessKey' | 'ramRoleArn' | 'ecsRamRole' | 'unknown'

/** Map the backend `credential_mode` enum onto a locale label key. */
export function credentialModeKey(mode: string | null | undefined): CredentialModeKey {
  switch ((mode ?? '').trim().toLowerCase()) {
    case 'static_access_key':
      return 'staticAccessKey'
    case 'assume_role':
      return 'assumeRole'
    case 'ecs_instance_role':
      return 'ecsInstanceRole'
    case 'ecs_instance_role_assume_role':
      return 'ecsInstanceRoleAssumeRole'
    default:
      return 'unknown'
  }
}

/** Map the backend `auth_type` enum onto a locale label key. */
export function authTypeKey(authType: string | null | undefined): AuthTypeKey {
  switch ((authType ?? '').trim().toLowerCase()) {
    case 'access_key':
      return 'accessKey'
    case 'ram_role_arn':
      return 'ramRoleArn'
    case 'ecs_ram_role':
      return 'ecsRamRole'
    default:
      return 'unknown'
  }
}

export interface DurationPart {
  unit: 'day' | 'hour' | 'minute' | 'second'
  value: number
}

/**
 * Minimal i18n surface the label resolution needs, so callers can pass the
 * component's `t` / `te` directly.
 */
export interface EnumLabelI18n {
  te: (path: string) => boolean
  t: (path: string) => string
}

/**
 * Resolve the text shown for a backend enum value.
 *
 * A value this build does not know (a mode added by a newer service) keeps
 * the raw text the service reported — an operator has to be able to tell
 * what the backend said. Only an empty value falls back to the localized
 * "unknown" copy. A known value whose translation is missing also falls
 * back to the raw text.
 */
export function enumDisplayLabel(
  raw: string | null | undefined,
  key: string,
  labelPath: string,
  i18n: EnumLabelI18n,
): string {
  const value = (raw ?? '').trim()
  if (value && key === 'unknown') return value
  if (i18n.te(labelPath)) return i18n.t(labelPath)
  return value
}

/**
 * Split a number of seconds into at most two display units, largest first.
 * Negative or non-finite input collapses to zero seconds so an unexpectedly
 * missing value renders as "0 seconds" rather than NaN.
 */
export function durationParts(totalSeconds: number | null | undefined): DurationPart[] {
  const total = typeof totalSeconds === 'number' && Number.isFinite(totalSeconds) && totalSeconds > 0
    ? Math.floor(totalSeconds)
    : 0
  if (total === 0) return [{ unit: 'second', value: 0 }]
  const days = Math.floor(total / 86400)
  const hours = Math.floor((total % 86400) / 3600)
  const minutes = Math.floor((total % 3600) / 60)
  const seconds = total % 60
  if (days > 0) {
    return hours > 0
      ? [{ unit: 'day', value: days }, { unit: 'hour', value: hours }]
      : [{ unit: 'day', value: days }]
  }
  if (hours > 0) {
    return minutes > 0
      ? [{ unit: 'hour', value: hours }, { unit: 'minute', value: minutes }]
      : [{ unit: 'hour', value: hours }]
  }
  if (minutes > 0) {
    return seconds > 0
      ? [{ unit: 'minute', value: minutes }, { unit: 'second', value: seconds }]
      : [{ unit: 'minute', value: minutes }]
  }
  return [{ unit: 'second', value: seconds }]
}
