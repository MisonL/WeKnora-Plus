// Browser-side entry for the CAS JWT exchange.
//
// The integrating portal redirects to `/login#cas_jwt=<ticket>`. Everything
// after `#` stays in the browser — it is not sent with the navigation, so the
// ticket never reaches server access logs — and the login view strips the
// fragment before exchanging it. The ticket is a bearer credential for a few
// minutes; treat the hash as sensitive and never log it.
export function extractCASJWTFromHash(hash: string): string {
  const raw = hash.startsWith('#') ? hash.slice(1) : hash
  if (!raw) return ''
  const params = new URLSearchParams(raw)
  const jwt = params.get('cas_jwt')
  return jwt ? jwt.trim() : ''
}

/** The URL to leave in the address bar after the ticket has been consumed. */
export function stripHash(pathname: string, search: string): string {
  return `${pathname}${search}`
}
