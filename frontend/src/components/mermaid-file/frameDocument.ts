// Only packaged application scripts enter the frame. They load as same-origin
// <script src> URLs because a srcdoc document inherits the SPA's CSP, whose
// script-src 'self' blocks inline scripts; the frame's own policy still pins
// them with a one-time nonce. Diagram text itself arrives later over
// MessagePort, never as markup.
export function frameDocument(rendererURL: string, bootstrapURL: string): string {
  const nonce = Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) =>
    byte.toString(16).padStart(2, '0'),
  ).join('')
  const policy = `default-src 'none'; script-src 'nonce-${nonce}'; style-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'`
  const script = (src: string) =>
    `<script nonce="${nonce}" src="${escapeAttribute(src)}"></script>`
  return `<!doctype html><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="${policy}"><meta name="referrer" content="no-referrer"><meta http-equiv="x-dns-prefetch-control" content="off"><body inert>${script(rendererURL)}${script(bootstrapURL)}`
}

function escapeAttribute(value: string): string {
  return value
    .replace(/&/g, '&amp;')
    .replace(/"/g, '&quot;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
}