import { del, get, post, put } from "@/utils/request";

// Read-only admin surface over IM channel sessions
// (docs/specs/2026-12-14-channel-session-console.md). The backend enforces
// Admin+ on every endpoint below and rejects API keys by default.

export interface ChannelSessionItem {
  id: string;
  kind: string;
  title: string;
  user_id?: string;
  created_at: string;
  updated_at: string;
  is_pinned?: boolean;
  im_platform?: string;
  im_chat_id?: string;
  im_thread_id?: string;
  im_user_id?: string;
  im_agent_id?: string;
  im_channel_id?: string;
}

export interface ChannelSessionListResponse {
  success: boolean;
  data: ChannelSessionItem[];
  total: number;
  page: number;
  page_size: number;
}

export interface ChannelIdentityView {
  display_name?: string;
  resolved?: boolean;
  reason?: string;
  /** "label" when the name is an operator-assigned remark. */
  source?: string;
}

export interface ChannelIdentityResponse {
  success: boolean;
  data: Record<string, ChannelIdentityView>;
}

export async function getChannelSessions(params: {
  page: number;
  page_size: number;
  source?: string;
  agent_id?: string;
  keyword?: string;
  /** Group/1:1 conversation id: lists the other askers of the same chat. */
  chat_id?: string;
  /** "direct" or "group" IM conversation kind. */
  chat_kind?: string;
  /** Only sessions active within the last N days (1-365). */
  days?: number;
}): Promise<ChannelSessionListResponse> {
  const search = new URLSearchParams({
    page: String(params.page),
    page_size: String(params.page_size),
  });
  if (params.source) search.set("source", params.source);
  if (params.agent_id) search.set("agent_id", params.agent_id);
  if (params.keyword) search.set("keyword", params.keyword);
  if (params.chat_id) search.set("chat_id", params.chat_id);
  if (params.chat_kind) search.set("chat_kind", params.chat_kind);
  if (params.days) search.set("days", String(params.days));
  return get(`/api/v1/sessions?${search.toString()}`);
}

// Load one channel session by id so a copied link opens even when the session
// is not on the current list page. Admin-only on the server.
export async function getChannelSession(
  sessionId: string,
): Promise<{ success: boolean; data: ChannelSessionItem }> {
  return get(`/api/v1/channel-sessions/${encodeURIComponent(sessionId)}`);
}

export async function resolveChannelIdentities(
  sessionIds: string[],
): Promise<ChannelIdentityResponse> {
  if (!sessionIds.length) {
    return { success: true, data: {} };
  }
  return get(
    `/api/v1/channel-sessions/identities?ids=${encodeURIComponent(sessionIds.join(","))}`,
  );
}

export async function listWecomChannels(): Promise<
  Array<{ agent_id: string; agent_name: string }>
> {
  // listAllIMChannels returns every configured channel; keep only WeCom rows
  // so the agent filter matches the sessions the page shows.
  const res = await get<{ data: Array<{ platform: string; agent_id: string; agent_name: string }> }>(
    "/api/v1/im-channels",
  );
  return (res?.data || [])
    .filter((channel) => channel.platform === "wecom")
    .map((channel) => ({ agent_id: channel.agent_id, agent_name: channel.agent_name }));
}


export interface ChannelSearchHit {
  request_id: string;
  session_id: string;
  session_title: string;
  query_content: string;
  answer_content?: string;
  score?: number;
  match_type?: string;
}

export interface ChannelSearchResponse {
  success: boolean;
  data?: { items: ChannelSearchHit[]; total: number };
}

// Admin-only body search over IM transcripts. The backend refuses
// scope=channel for non-admins and API keys, and only returns sessions that
// have an im_channel_sessions row.
export async function searchChannelMessages(
  query: string,
  limit = 20,
): Promise<ChannelSearchResponse> {
  return post("/api/v1/messages/search", { query, scope: "channel", limit });
}


// Operator remarks override the WeCom directory lookup (Administrator only).
export async function setChannelIdentityLabel(
  sessionId: string,
  displayName: string,
): Promise<{ success: boolean; data?: ChannelIdentityView }> {
  return put("/api/v1/channel-sessions/labels", {
    session_id: sessionId,
    display_name: displayName,
  });
}

export async function clearChannelIdentityLabel(
  sessionId: string,
): Promise<{ success: boolean; removed?: boolean }> {
  return del(`/api/v1/channel-sessions/labels/${encodeURIComponent(sessionId)}`);
}


// The export itself is generated in the browser; this reports the audit
// event (operator, session, row/message count) to the tenant audit feed.
export async function recordChannelExport(payload: {
  kind: "csv" | "markdown" | "json";
  session_id?: string;
  count: number;
}): Promise<{ success: boolean }> {
  return post("/api/v1/channel-sessions/exports", payload);
}
