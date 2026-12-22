// Pure helpers for the new-device verification panel. Kept out of the SFC so
// the node:test suite can exercise them without mounting the component.

/** True when the value is exactly six digits (surrounding space tolerated). */
export function isDeviceVerificationCode(value: unknown): boolean {
  return typeof value === 'string' && /^\d{6}$/.test(value.trim())
}

/**
 * Masks the local part of an address for on-screen hints: the first character
 * stays visible so the user can recognise the mailbox without exposing it to
 * anyone looking at the screen.
 */
export function maskEmailForHint(email: string): string {
  const trimmed = String(email ?? '').trim()
  const at = trimmed.indexOf('@')
  if (at <= 0) return trimmed
  return `${trimmed.slice(0, 1)}***${trimmed.slice(at)}`
}

/**
 * Copy for a 429 from the sign-in endpoints. The per-IP bucket is a minute
 * bucket, while the account-wide new-device budget answers with Retry-After
 * set to the whole rolling hour; telling that user to wait a minute would
 * send them straight back into a refusal.
 */
export function throttledMessageKey(retryAfterSeconds?: number): string {
  return typeof retryAfterSeconds === 'number' && retryAfterSeconds > 60
    ? 'auth.tooManyRequestsLater'
    : 'auth.tooManyRequests'
}
