/**
 * True only for absolute http(s) URLs.
 *
 * Citation markdown writes the URL into both `href` and `data-url`.
 * DOMPurify checks URI schemes only for a known attribute list; `data-*`
 * values are deliberately unchecked, and Vue binds the value read back from
 * `data-url` into `href` after sanitization. Every consumer of an external
 * URL therefore has to check the scheme itself.
 */
export function isHttpUrl(raw: string | null | undefined): boolean {
  const value = (raw || '').trim()
  if (!value) return false
  try {
    const url = new URL(value)
    return url.protocol === 'http:' || url.protocol === 'https:'
  } catch {
    return false
  }
}
