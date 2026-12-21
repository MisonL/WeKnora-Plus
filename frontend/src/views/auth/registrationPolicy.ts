/** Whether the login page may offer password registration. */
export function canRegister(mode: string, hasValidInvitation: boolean): boolean {
  return mode === 'self_serve' || (mode === 'invite_register' && hasValidInvitation)
}

/**
 * Whether an address passes the operator's registration email-domain
 * allowlist (auth.allowed_email_domains). An empty list admits every address.
 * Matching is exact per entry — case-insensitive, a leading "@" tolerated —
 * the same way the server matches it, so subdomains must be listed explicitly.
 */
export function emailDomainAllowed(email: string, allowed: readonly string[] | undefined): boolean {
  const list = (allowed || [])
    .map((entry) => String(entry).trim().toLowerCase().replace(/^@/, ''))
    .filter((entry) => entry.length > 0)
  if (list.length === 0) return true
  const value = String(email || '').trim().toLowerCase()
  const at = value.lastIndexOf('@')
  if (at < 0 || at === value.length - 1) return false
  return list.includes(value.slice(at + 1))
}
