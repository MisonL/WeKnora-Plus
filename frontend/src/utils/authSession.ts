// In-memory credential holder for the desktop (Wails) shell.
//
// The web SPA never stores session tokens in JavaScript: the browser holds
// them in HttpOnly cookies. The desktop shell runs on a custom scheme
// (wails:// on macOS/Linux) whose webview does not persist cookies, so it
// keeps its Bearer pair in module memory only and re-acquires it through the
// native auto-setup capability on every page load. Nothing here is ever
// written to localStorage.

let accessToken = ''
let refreshToken = ''

// The desktop-shell detection is snapshotted ONCE, when this module first
// loads. The Wails bridge object exists before page script runs and never
// changes afterwards; reading it again per call would let a compromised page
// (or a stray browser extension) define `window.go` after the fact and make
// the app believe it runs in the desktop shell. That confusion matters: a
// "desktop" web page stops sending the cookie-transport header, and the
// server then hands raw tokens back into browser page script — undoing the
// HttpOnly transport this code exists to provide. A browser that never had
// the bridge cannot gain it; a shell cannot lose it mid-session, so the
// snapshot is faithful in both directions. (The server double-checks with
// ShouldWithholdTokens: any request that carried session cookies never gets
// body tokens, whatever the client claims to be.)
function detectDesktopBridge(): boolean {
  try {
    if (typeof window === 'undefined') return false
    const app = (window as unknown as { go?: { main?: { App?: { GetAutoSetupToken?: unknown } } } })
      .go?.main?.App
    return typeof app?.GetAutoSetupToken === 'function'
  } catch {
    return false
  }
}

let desktopBridge = detectDesktopBridge()

/** True inside the Wails desktop shell (Lite edition). */
export function isDesktopShell(): boolean {
  return desktopBridge
}

/** Re-evaluate the snapshot between unit tests that swap the window stub. */
export function resetDesktopShellDetectionForTests(): void {
  desktopBridge = detectDesktopBridge()
}

export function getAccessToken(): string {
  return isDesktopShell() ? accessToken : ''
}

export function getRefreshToken(): string {
  return isDesktopShell() ? refreshToken : ''
}

export function setSessionTokens(tokens: { accessToken?: string; refreshToken?: string }): void {
  if (!isDesktopShell()) return
  if (tokens.accessToken !== undefined) accessToken = tokens.accessToken
  if (tokens.refreshToken !== undefined) refreshToken = tokens.refreshToken
}

export function clearSessionTokens(): void {
  accessToken = ''
  refreshToken = ''
}
