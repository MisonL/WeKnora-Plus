import type { ChannelIdentityView, ChannelSessionItem } from "@/api/console/channelSessions";

// Reasons reported by GET /channel-sessions/identities (see the spec).
export type IdentityReason =
  | ""
  | "not_configured"
  | "unsupported_platform"
  | "lookup_failed"
  | "session_not_found"
  | "invalid_open_userid"
  | "not_in_visible_scope"
  | "empty_userid"
  | "empty_name";

const REASONS: Set<IdentityReason> = new Set([
  "",
  "not_configured",
  "unsupported_platform",
  "lookup_failed",
  "session_not_found",
  "invalid_open_userid",
  "not_in_visible_scope",
  "empty_userid",
  "empty_name",
]);

export function isIdentityReason(value: unknown): value is IdentityReason {
  return typeof value === "string" && REASONS.has(value as IdentityReason);
}

// tailIdentity renders the fallback "成员…061d2f" label the temp viewer used:
// enough of the opaque id to tell two unresolved members apart, nothing that
// could be mistaken for a real name.
export function tailIdentity(openUserID?: string): string {
  if (!openUserID) return "";
  return openUserID.slice(-6);
}

export interface IdentityLabel {
  label: string;
  resolved: boolean;
  unresolved: boolean;
}

// identityLabel picks the row's person label. Lookup infrastructure failures
// (not_configured / lookup_failed / session_not_found) are not "unresolved
// member" — they would turn every row red the moment config is missing, so
// they render the neutral tail without setting the unresolved flag. A real
// identity failure (out of visible scope, invalid id, empty name) does.
export function identityLabel(
  item: ChannelSessionItem,
  identities: Record<string, ChannelIdentityView> | undefined,
): IdentityLabel {
  const view = identities?.[item.id];
  const name = view?.display_name?.trim();
  if (name) {
    return { label: name, resolved: true, unresolved: false };
  }
  const tail = tailIdentity(item.im_user_id || item.user_id);
  const label = tail ? `成员…${tail}` : "成员";
  const reason = isIdentityReason(view?.reason) ? view?.reason : "";
  const unresolved = Boolean(
    view &&
      view.reason !== "not_configured" &&
      view.reason !== "lookup_failed" &&
      view.reason !== "session_not_found" &&
      view.reason !== "unsupported_platform" &&
      !view.resolved,
  );
  if (reason && view && !view.display_name) {
    return { label, resolved: false, unresolved };
  }
  return { label, resolved: false, unresolved };
}

// identityRequestIds is the batch for GET /channel-sessions/identities: one
// entry per session, deduped, preserving page order.
export function identityRequestIds(items: ChannelSessionItem[]): string[] {
  const out: string[] = [];
  const seen = new Set<string>();
  for (const item of items) {
    if (!item?.id || seen.has(item.id)) continue;
    seen.add(item.id);
    out.push(item.id);
  }
  return out;
}

// isGroupChat mirrors the backend: a thread mapping is always a group, and
// WeCom's user-mode groups carry the chat id with no thread id (1:1 chats
// have no chat id there).
export function isGroupChat(item: ChannelSessionItem): boolean {
  if (item.im_thread_id) return true;
  return item.im_platform === 'wecom' && Boolean(item.im_chat_id);
}

// groupKey identifies the WeCom conversation (group or 1:1 chat) a session
// belongs to, for the "同群其他提问人" link set.
export function groupKey(item: ChannelSessionItem): string {
  return item.im_chat_id || "";
}

// ---------------------------------------------------------------------------
// Exports (phase 2 of docs/specs/2026-12-14-channel-session-console.md).
// Builders are pure so node:test can check the escaping without a DOM; the
// page owns the Blob download.

const FORMULA_PREFIX = /^[=+\-@\t\r]/

// csvCell escapes one value for RFC 4180 and neutralizes spreadsheet formula
// injection: a leading =, +, -, @, tab or CR is prefixed with an apostrophe so
// Excel/Sheets treat the cell as text instead of executing it.
export function csvCell(value: unknown): string {
  const text = value === null || value === undefined ? ''
    : String(value)
  const safe = FORMULA_PREFIX.test(text) ? `'${text}` : text
  if (/[",\n\r]/.test(safe)) {
    return `"${safe.replace(/"/g, '""')}"`
  }
  return safe
}

// buildSessionsCSV emits a UTF-8 BOM + CRLF table, the combination Excel needs
// to open a Chinese CSV without mojibake.
export function buildSessionsCSV(headers: string[], rows: Array<Array<unknown>>): string {
  const lines = [headers.map(csvCell).join(',')]
  for (const row of rows) {
    lines.push(row.map(csvCell).join(','))
  }
  return `﻿${lines.join('\r\n')}\r\n`
}

export interface TranscriptExportOptions {
  title: string
  identity: string
  sessionId: string
  platform?: string
  agent?: string
  kind?: string
  messages: Array<{ id?: string; role: string; content: string; created_at: string }>
}

function exportMeta(opts: TranscriptExportOptions): Array<[string, string]> {
  return [
    ['identity', opts.identity],
    ['session_id', opts.sessionId],
    ['platform', opts.platform || ''],
    ['agent', opts.agent || ''],
    ['kind', opts.kind || ''],
  ].filter(([, value]) => value) as Array<[string, string]>
}

// isDeepLinkAccessDenial separates "this session is gone or not yours" from
// transient failures (network, 5xx): only 403/404 justify telling the operator
// the link itself is invalid.
export function isDeepLinkAccessDenial(status?: number): boolean {
  return status === 403 || status === 404
}

// markdownMeta keeps a metadata value on one line and stops it from being
// read as structure when the exported file is rendered (a title with a
// newline or a leading # must not become a second heading).
export function markdownMeta(value: string): string {
  return value
    .replace(/[\r\n]+/g, ' ')
    .replace(/([\\`*_{}\[\]<>#|])/g, '\\$1')
    .trim()
}

export function buildTranscriptMarkdown(opts: TranscriptExportOptions): string {
  const out: string[] = [`# ${markdownMeta(opts.title || opts.sessionId)}`, '']
  for (const [key, value] of exportMeta(opts)) {
    out.push(`- ${key}: ${markdownMeta(value)}`)
  }
  out.push('', '---', '')
  for (const message of opts.messages) {
    const who = message.role === 'user' ? 'user' : 'assistant'
    out.push(`## ${who} · ${message.created_at || ''}`, '', message.content || '', '')
  }
  return out.join('\n')
}

export function buildTranscriptJSON(opts: TranscriptExportOptions): string {
  return JSON.stringify({
    exported_at: new Date().toISOString(),
    title: opts.title,
    identity: opts.identity,
    session_id: opts.sessionId,
    platform: opts.platform,
    agent: opts.agent,
    kind: opts.kind,
    messages: opts.messages.map((message) => ({
      id: message.id,
      role: message.role,
      content: message.content,
      created_at: message.created_at,
    })),
  }, null, 2)
}
