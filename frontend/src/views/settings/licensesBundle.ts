/**
 * The UI image ships the license bundle (LICENSE, NOTICE,
 * THIRD_PARTY_NOTICES.md and the licenses/ tree) at /licenses/ — see the
 * nginx alias in frontend/nginx.conf. Local dev and the desktop app do not
 * serve that directory, so the System Info page probes the bundle before
 * offering the link instead of showing a dead one.
 */
export const LICENSES_BUNDLE_URL = '/licenses/'
export const LICENSES_PROBE_URL = '/licenses/THIRD_PARTY_NOTICES.md'

export interface FetchLikeResponse {
  ok: boolean
  headers?: { get(name: string): string | null }
}

export type FetchLike = (
  input: string,
  init?: { method?: string },
) => Promise<FetchLikeResponse>

export async function licensesBundleAvailable(
  fetchImpl: FetchLike = globalThis.fetch as unknown as FetchLike,
): Promise<boolean> {
  try {
    const res = await fetchImpl(LICENSES_PROBE_URL, { method: 'HEAD' })
    if (!res.ok) return false
    const contentType = res.headers?.get('content-type') ?? ''
    // An SPA fallback answers unknown paths with index.html (200 text/html);
    // that page is not the bundle.
    return !/text\/html/i.test(contentType)
  } catch {
    return false
  }
}
