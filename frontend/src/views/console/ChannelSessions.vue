<template>
  <div class="cs-page">
    <div class="cs-toolbar">
      <div class="cs-toolbar__head">
        <h2 class="cs-title">{{ t('console.channelSessions.title') }}</h2>
        <p class="cs-desc">{{ t('console.channelSessions.description') }}</p>
      </div>
      <div class="cs-filters">
        <t-select
          v-model="agentFilter"
          class="cs-filter cs-filter--agent"
          :placeholder="t('console.channelSessions.agentAll')"
          clearable
          @change="reloadFromFirstPage"
        >
          <t-option
            v-for="agent in agentOptions"
            :key="agent.agent_id"
            :value="agent.agent_id"
            :label="agent.agent_name"
          />
        </t-select>
        <t-select
          v-model="chatKindFilter"
          class="cs-filter cs-filter--kind"
          @change="reloadFromFirstPage"
        >
          <t-option value="" :label="t('console.channelSessions.chatKindAll')" />
          <t-option value="direct" :label="t('console.channelSessions.directChat')" />
          <t-option value="group" :label="t('console.channelSessions.groupChat')" />
        </t-select>
        <t-select
          v-model="daysFilter"
          class="cs-filter cs-filter--kind"
          @change="reloadFromFirstPage"
        >
          <t-option value="" :label="t('console.channelSessions.daysAll')" />
          <t-option value="7" :label="t('console.channelSessions.days7')" />
          <t-option value="30" :label="t('console.channelSessions.days30')" />
          <t-option value="90" :label="t('console.channelSessions.days90')" />
        </t-select>
        <t-input
          v-model="keyword"
          class="cs-filter cs-filter--keyword"
          :placeholder="t('console.channelSessions.searchPlaceholder')"
          clearable
          @enter="reloadFromFirstPage"
          @clear="reloadFromFirstPage"
        />
        <t-input
          v-model="contentQuery"
          class="cs-filter cs-filter--keyword"
          :placeholder="t('console.channelSessions.contentSearchPlaceholder')"
          clearable
          @enter="runContentSearch"
          @clear="clearContentSearch"
        />
        <t-button
          variant="outline"
          :loading="contentSearching"
          :disabled="!contentQuery.trim()"
          @click="runContentSearch"
        >
          {{ t('console.channelSessions.contentSearchAction') }}
        </t-button>
        <t-checkbox
          v-model="unresolvedOnly"
          class="cs-filter"
          :title="t('console.channelSessions.unresolvedOnlyHint')"
        >
          {{ t('console.channelSessions.unresolvedOnly') }}
        </t-checkbox>
        <t-button
          variant="outline"
          :disabled="!visibleRows.length"
          @click="exportCSV"
        >
          {{ t('console.channelSessions.exportCsv') }}
        </t-button>
        <t-button variant="outline" :loading="loadingList" @click="reloadFromFirstPage">
          {{ t('console.channelSessions.refresh') }}
        </t-button>
      </div>
    </div>

    <div v-if="forbidden" class="cs-forbidden">
      {{ t('console.channelSessions.forbiddenHint') }}
    </div>

    <div v-else-if="contentSearchActive" class="cs-hits">
      <div class="cs-hits__head">
        <span>{{ t('console.channelSessions.contentSearchHits', { count: contentTotal }) }}</span>
        <t-button variant="text" size="small" @click="clearContentSearch">
          {{ t('console.channelSessions.contentSearchClear') }}
        </t-button>
      </div>
      <div v-if="!contentHits.length" class="cs-empty">
        {{ t('console.channelSessions.contentSearchEmpty') }}
      </div>
      <div v-else class="cs-hits__list">
        <div
          v-for="hit in contentHits"
          :key="hit.request_id || hit.session_id + hit.query_content"
          class="cs-hit"
          role="button"
          tabindex="0"
          @click="openHit(hit)"
          @keydown.enter.prevent="openHit(hit)"
          @keydown.space.prevent="openHit(hit)"
        >
          <div class="cs-hit__title">{{ hit.session_title || hit.session_id }}</div>
          <div class="cs-hit__snippet">{{ hit.query_content }}</div>
        </div>
      </div>
    </div>

    <div v-else class="cs-body" :class="{ 'cs-body--reading': !!selected }">
      <div class="cs-list">
        <t-loading :loading="loadingList" :show-overlay="rows.length > 0">
          <div class="cs-list__inner">
            <div v-if="!visibleRows.length && !loadingList" class="cs-empty">
              {{ listError || t('console.channelSessions.emptyList') }}
            </div>
            <div
              v-for="item in visibleRows"
              :key="item.id"
              class="cs-row"
              :class="{ 'cs-row--active': selected?.id === item.id }"
              role="button"
              tabindex="0"
              :aria-current="selected?.id === item.id ? 'page' : undefined"
              @click="openSession(item)"
              @keydown.enter.prevent="openSession(item)"
              @keydown.space.prevent="openSession(item)"
            >
              <div class="cs-row__top">
                <span class="cs-row__name" :title="identityOf(item).label">
                  {{ identityOf(item).label }}
                </span>
                <span v-if="identityOf(item).unresolved" class="cs-badge cs-badge--warn">
                  {{ t('console.channelSessions.badgeUnresolved') }}
                </span>
                <span class="cs-badge">{{ chatKindLabel(item) }}</span>
                <span class="cs-row__time">{{ shortTime(item.updated_at) }}</span>
              </div>
              <div class="cs-row__title" :title="item.title">{{ item.title || item.id }}</div>
              <div class="cs-row__meta">{{ agentLabel(item) }}</div>
            </div>
          </div>
        </t-loading>
        <t-pagination
          v-if="total > PAGE_SIZE"
          class="cs-pagination"
          size="small"
          :current="page"
          :total="total"
          :page-size="PAGE_SIZE"
          :show-page-size="false"
          :show-jumper="false"
          @change="onPageChange"
        />
      </div>

      <div class="cs-detail">
        <template v-if="selected">
          <div class="cs-detail__head">
            <t-button variant="text" @click="closeSession">
              {{ t('console.channelSessions.backToList') }}
            </t-button>
            <div class="cs-detail__who">
              <span class="cs-detail__name">
                {{ identityOf(selected).label }}
                <span v-if="identityOf(selected).manual" class="cs-badge">
                  {{ t('console.channelSessions.labelManualBadge') }}
                </span>
              </span>
              <span class="cs-detail__title" :title="selected.title">{{ selected.title }}</span>
            </div>
            <t-button variant="text" size="small" @click="openLabelDialog(selected)">
              {{
                identityOf(selected).manual
                  ? t('console.channelSessions.labelEdit')
                  : t('console.channelSessions.labelAction')
              }}
            </t-button>
            <t-button
              v-if="identityOf(selected).manual"
              variant="text"
              size="small"
              @click="clearLabel(selected)"
            >
              {{ t('console.channelSessions.labelClear') }}
            </t-button>
            <t-button
              variant="text"
              size="small"
              :disabled="!transcript.length"
              @click="exportTranscript('markdown')"
            >
              {{ t('console.channelSessions.exportMarkdown') }}
            </t-button>
            <t-button
              variant="text"
              size="small"
              :disabled="!transcript.length"
              @click="exportTranscript('json')"
            >
              {{ t('console.channelSessions.exportJson') }}
            </t-button>
            <t-button
              variant="text"
              size="small"
              @click="copySessionLink(selected)"
            >
              {{ t('console.channelSessions.copyLink') }}
            </t-button>
          </div>
          <div class="cs-detail__body" ref="detailBodyEl">
            <div v-if="selected && groupSiblings.length" class="cs-siblings">
              <span class="cs-siblings__label">
                {{ t('console.channelSessions.sameGroupAskOthers') }}
              </span>
              <button
                v-for="sibling in groupSiblings"
                :key="sibling.id"
                type="button"
                class="cs-sibling"
                @click="openSession(sibling)"
              >
                {{ identityOf(sibling).label }}
              </button>
            </div>
            <t-loading :loading="loadingMessages" :show-overlay="transcript.length > 0">
              <div class="cs-transcript">
                <div
                  v-for="message in transcript"
                  :key="message.id || message.created_at"
                  class="cs-msg"
                  :class="`cs-msg--${message.role === 'user' ? 'user' : 'assistant'}`"
                >
                  <div class="cs-msg__meta">
                    <span v-if="message.role === 'user'" class="cs-msg__who">
                      {{ identityOf(selected).label }}
                    </span>
                    <span class="cs-msg__time">{{ fullTime(message.created_at) }}</span>
                  </div>
                  <div
                    v-if="message.role === 'user'"
                    class="cs-msg__content cs-msg__content--user"
                  >{{ message.content }}</div>
                  <!-- eslint-disable-next-line vue/no-v-html -->
                  <div
                    v-else
                    class="cs-msg__content cs-msg__content--assistant markdown-body"
                    v-html="renderAssistant(message.content)"
                  />
                </div>
                <div v-if="!transcript.length && !loadingMessages" class="cs-empty">
                  {{ t('console.channelSessions.emptyTranscript') }}
                </div>
              </div>
            </t-loading>
            <div v-if="hasMoreMessages" class="cs-detail__more">
              <t-button
                variant="outline"
                size="small"
                :loading="loadingOlder"
                @click="loadOlderMessages"
              >
                {{ t('console.channelSessions.loadOlder') }}
              </t-button>
            </div>
          </div>
        </template>
        <div v-else class="cs-empty cs-empty--pane">
          {{ t('console.channelSessions.selectPrompt') }}
        </div>
      </div>
    </div>

    <t-dialog
      v-model:visible="labelDialogVisible"
      :header="t('console.channelSessions.labelDialogTitle')"
      :confirm-btn="{ content: t('common.confirm'), loading: labelSaving }"
      :cancel-btn="t('common.cancel')"
      @confirm="saveLabel"
    >
      <t-input
        v-model="labelDraft"
        :placeholder="t('console.channelSessions.labelPlaceholder')"
        :maxlength="64"
        :disabled="labelSaving"
      />
    </t-dialog>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { DialogPlugin, MessagePlugin } from 'tdesign-vue-next'

import { getMessageList } from '@/api/chat/index'
import {
  getChannelSession,
  getChannelSessions,
  listWecomChannels,
  clearChannelIdentityLabel,
  recordChannelExport,
  resolveChannelIdentities,
  searchChannelMessages,
  setChannelIdentityLabel,
  type ChannelIdentityView,
  type ChannelSearchHit,
  type ChannelSessionItem,
} from '@/api/console/channelSessions'
import {
  buildSessionsCSV,
  buildTranscriptJSON,
  buildTranscriptMarkdown,
  groupKey,
  identityLabel,
  isDeepLinkAccessDenial,
  identityRequestIds,
  isGroupChat,
  tailIdentity,
} from './channelSessionsHelpers'
import {
  configureMarkedForChatMarkdown,
  createChatMarkdownRenderer,
  renderChatMarkdown,
} from '@/utils/chatMarkdownRenderer'
import { safeMarkdownToHTML, sanitizeMarkdownHTML } from '@/utils/security'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()

const PAGE_SIZE = 20
const MESSAGE_PAGE = 50

const page = ref(1)
const total = ref(0)
const rows = ref<ChannelSessionItem[]>([])
const identities = ref<Record<string, ChannelIdentityView>>({})
const loadingList = ref(false)
const listError = ref('')
const forbidden = ref(false)

const agentFilter = ref('')
const chatKindFilter = ref('')
const daysFilter = ref('')
const keyword = ref('')
const unresolvedOnly = ref(false)
const contentQuery = ref('')
const contentSearching = ref(false)
const contentSearchActive = ref(false)
const contentHits = ref<ChannelSearchHit[]>([])
const contentTotal = ref(0)
const labelDialogVisible = ref(false)
const labelDraft = ref('')
const labelSaving = ref(false)
const labelTargetId = ref('')
const groupSiblings = ref<ChannelSessionItem[]>([])
const agentOptions = ref<Array<{ agent_id: string; agent_name: string }>>([])

const selected = ref<ChannelSessionItem | null>(null)
const transcript = ref<Array<{ id?: string; role: string; content: string; created_at: string }>>([])
const loadingMessages = ref(false)
const loadingOlder = ref(false)
const hasMoreMessages = ref(false)
const detailBodyEl = ref<HTMLElement | null>(null)

configureMarkedForChatMarkdown()
const markdownRenderer = createChatMarkdownRenderer()

const visibleRows = computed(() =>
  rows.value.filter((item) => !unresolvedOnly.value || identityOf(item).unresolved),
)

function identityOf(item: ChannelSessionItem) {
  const view = identityLabel(item, identities.value)
  const label = view.resolved
    ? view.label
    : t('console.channelSessions.memberLabel', { tail: tailIdentity(item.im_user_id || item.user_id) })
  const manual = identities.value[item.id]?.source === 'label'
  return { label, unresolved: view.unresolved, manual }
}

function agentLabel(item: ChannelSessionItem): string {
  const agent = agentOptions.value.find((option) => option.agent_id === item.im_agent_id)
  return agent?.agent_name || item.im_agent_id || ''
}

function chatKindLabel(item: ChannelSessionItem): string {
  return isGroupChat(item)
    ? t('console.channelSessions.groupChat')
    : t('console.channelSessions.directChat')
}

function shortTime(value: string): string {
  if (!value) return ''
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ''
  return date.toLocaleString(undefined, {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  })
}

function fullTime(value: string): string {
  if (!value) return ''
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  return date.toLocaleString()
}

function renderAssistant(content: string): string {
  if (!content) return ''
  try {
    return renderChatMarkdown(content, {
      renderer: markdownRenderer,
      escapeMarkdown: safeMarkdownToHTML,
      sanitizeHtml: sanitizeMarkdownHTML,
    })
  } catch {
    return ''
  }
}

let listRequestSeq = 0
let sessionOpenSeq = 0
let contentSearchSeq = 0

async function loadPage(nextPage: number) {
  const seq = ++listRequestSeq
  loadingList.value = true
  listError.value = ''
  try {
    const res = await getChannelSessions({
      page: nextPage,
      page_size: PAGE_SIZE,
      source: 'wecom',
      agent_id: agentFilter.value || undefined,
      chat_kind: chatKindFilter.value || undefined,
      days: daysFilter.value ? Number(daysFilter.value) : undefined,
      keyword: keyword.value.trim() || undefined,
    })
    if (seq !== listRequestSeq) return
    page.value = nextPage
    total.value = res?.total ?? res?.data?.length ?? 0
    rows.value = res?.data ?? []
    forbidden.value = false
    // Identity names are display sugar; resolving them must not hold the list
    // (the directory lookup can take up to its 10s timeout).
    void loadIdentities(rows.value)
  } catch (error: any) {
    if (seq !== listRequestSeq) return
    rows.value = []
    total.value = 0
    if (error?.status === 403) {
      forbidden.value = true
    } else {
      listError.value = t('console.channelSessions.loadFailed')
      MessagePlugin.error(listError.value)
    }
  } finally {
    if (seq === listRequestSeq) loadingList.value = false
  }
}

async function loadIdentities(items: ChannelSessionItem[]) {
  const ids = identityRequestIds(items)
  if (!ids.length) return
  try {
    const res = await resolveChannelIdentities(ids)
    identities.value = { ...identities.value, ...(res?.data ?? {}) }
  } catch {
    // Identity names are display sugar: keep the tails instead of failing
    // the whole page when the resolver errors.
  }
}

// Remarks are stored per sender, not per session, so every loaded thread from
// the same sender needs a fresh identity lookup after a label change.
function sameSenderItems(sessionId: string): ChannelSessionItem[] {
  const all = [...rows.value, ...groupSiblings.value]
  if (selected.value) all.push(selected.value)
  const target = all.find((item) => item.id === sessionId)
  const senderId = target?.im_user_id
  if (!senderId) return []
  const seen = new Set<string>()
  return all.filter((item) => {
    if (item.id === sessionId || item.im_user_id !== senderId || seen.has(item.id)) return false
    seen.add(item.id)
    return true
  })
}

function reloadFromFirstPage() {
  void loadPage(1)
}

function onPageChange(next: number) {
  void loadPage(next)
}

// Keep the address bar pointed at the open session so a manual copy (or a
// bookmark) carries the same deep link the copy button hands out.
function syncDeepLink(sessionId: string | null) {
  const current = typeof route.query.s === 'string' ? route.query.s : ''
  if (current === (sessionId || '')) return
  const query = { ...route.query }
  if (sessionId) query.s = sessionId
  else delete query.s
  void router.replace({ query })
}

async function openSession(item: ChannelSessionItem) {
  const seq = ++sessionOpenSeq
  selected.value = item
  syncDeepLink(item.id)
  transcript.value = []
  groupSiblings.value = []
  hasMoreMessages.value = false
  loadingMessages.value = true
  const openId = item.id
  try {
    const res = await getMessageList({ session_id: item.id, limit: MESSAGE_PAGE, created_at: '' })
    if (seq !== sessionOpenSeq || selected.value?.id !== openId) return
    transcript.value = [...(res?.data ?? [])].reverse()
    hasMoreMessages.value = (res?.data?.length ?? 0) >= MESSAGE_PAGE
  } catch {
    if (seq !== sessionOpenSeq || selected.value?.id !== openId) return
    MessagePlugin.error(t('console.channelSessions.loadFailed'))
  } finally {
    if (seq === sessionOpenSeq) loadingMessages.value = false
  }
  if (seq === sessionOpenSeq && isGroupChat(item) && groupKey(item)) {
    void loadGroupSiblings(item)
  }
}

// loadGroupSiblings lists the other askers of the same group conversation so
// the console can jump between people asking in one group.
async function loadGroupSiblings(item: ChannelSessionItem) {
  try {
    const res = await getChannelSessions({
      page: 1,
      page_size: 30,
      source: 'wecom',
      chat_id: groupKey(item),
    })
    if (selected.value?.id !== item.id) return
    const siblings = (res?.data ?? []).filter(
      (row) => row.id !== item.id && row.im_user_id !== item.im_user_id,
    )
    groupSiblings.value = siblings.slice(0, 20)
    await loadIdentities(groupSiblings.value)
  } catch {
    groupSiblings.value = []
  }
}

function closeSession() {
  selected.value = null
  syncDeepLink(null)
  transcript.value = []
  groupSiblings.value = []
}

async function loadOlderMessages() {
  if (!selected.value || !transcript.value.length) return
  const targetId = selected.value.id
  loadingOlder.value = true
  try {
    const oldest = transcript.value[0]?.created_at || ''
    const res = await getMessageList({
      session_id: targetId,
      limit: MESSAGE_PAGE,
      created_at: oldest,
    })
    if (!selected.value || selected.value.id !== targetId) return
    const older = [...(res?.data ?? [])].reverse()
    transcript.value = [...older, ...transcript.value]
    hasMoreMessages.value = (res?.data?.length ?? 0) >= MESSAGE_PAGE
  } catch {
    MessagePlugin.error(t('console.channelSessions.loadFailed'))
  } finally {
    loadingOlder.value = false
  }
}

async function copySessionLink(item: ChannelSessionItem) {
  const url = new URL(window.location.href)
  url.searchParams.set('s', item.id)
  const link = url.toString()
  try {
    await navigator.clipboard.writeText(link)
    MessagePlugin.success(t('console.channelSessions.copied'))
  } catch {
    MessagePlugin.warning(t('console.channelSessions.copyFailed'))
  }
}

async function runContentSearch() {
  const query = contentQuery.value.trim()
  if (!query || contentSearching.value) return
  const seq = ++contentSearchSeq
  contentSearching.value = true
  try {
    const res = await searchChannelMessages(query)
    if (seq !== contentSearchSeq) return
    contentHits.value = res?.data?.items ?? []
    contentTotal.value = res?.data?.total ?? contentHits.value.length
    contentSearchActive.value = true
  } catch (error: any) {
    if (seq !== contentSearchSeq) return
    MessagePlugin.error(
      error?.status === 403
        ? t('console.channelSessions.forbiddenHint')
        : t('console.channelSessions.contentSearchFailed'),
    )
  } finally {
    if (seq === contentSearchSeq) contentSearching.value = false
  }
}

function clearContentSearch() {
  contentSearchSeq++
  contentSearching.value = false
  contentQuery.value = ''
  contentHits.value = []
  contentTotal.value = 0
  contentSearchActive.value = false
}

async function openHit(hit: ChannelSearchHit) {
  const known = rows.value.find((row) => row.id === hit.session_id)
  const item: ChannelSessionItem = known || {
    id: hit.session_id,
    kind: '',
    title: hit.session_title || hit.session_id,
    created_at: '',
    updated_at: '',
    im_platform: 'wecom',
  }
  // Leave the hits panel so the transcript pane can render for this session.
  contentSearchActive.value = false
  await openSession(item)
  await loadIdentities([item])
}

function openLabelDialog(item: ChannelSessionItem) {
  const current = identities.value[item.id]?.source === 'label'
    ? identities.value[item.id]?.display_name || ''
    : ''
  labelTargetId.value = item.id
  labelDraft.value = current
  labelDialogVisible.value = true
}

async function saveLabel() {
  const name = labelDraft.value.trim()
  const target = labelTargetId.value
  if (!target || !name || labelSaving.value) return
  labelSaving.value = true
  try {
    const res = await setChannelIdentityLabel(target, name)
    if (!res?.success) throw new Error('label failed')
    identities.value = {
      ...identities.value,
      [target]: res.data || { display_name: name, resolved: true, source: 'label' },
    }
    await loadIdentities(sameSenderItems(target))
    MessagePlugin.success(t('console.channelSessions.labelSaved'))
    labelDialogVisible.value = false
  } catch {
    MessagePlugin.error(t('console.channelSessions.labelFailed'))
  } finally {
    labelSaving.value = false
  }
}

function clearLabel(item: ChannelSessionItem) {
  const dialog = DialogPlugin.confirm({
    header: t('console.channelSessions.labelClear'),
    body: t('console.channelSessions.labelClearConfirm', { name: identityOf(item).label }),
    theme: 'warning',
    confirmBtn: t('common.confirm'),
    cancelBtn: t('common.cancel'),
    onConfirm: async () => {
      dialog.hide()
      try {
        const res = await clearChannelIdentityLabel(item.id)
        if (!res?.success) throw new Error('label clear failed')
        MessagePlugin.success(t('console.channelSessions.labelCleared'))
        const next = { ...identities.value }
        delete next[item.id]
        identities.value = next
        await loadIdentities([item, ...sameSenderItems(item.id)])
      } catch {
        MessagePlugin.error(t('console.channelSessions.labelFailed'))
      }
    },
    onCancel: () => dialog.hide(),
  })
}

function exportStamp(): string {
  const now = new Date()
  const pad = (value: number) => String(value).padStart(2, '0')
  return `${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}-${pad(now.getHours())}${pad(now.getMinutes())}`
}

function downloadText(filename: string, content: string, mime: string) {
  const blob = new Blob([content], { type: `${mime};charset=utf-8` })
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = filename
  document.body.appendChild(anchor)
  anchor.click()
  anchor.remove()
  // Revoking synchronously can cancel the download in browsers that start it
  // asynchronously; the blob is small and the delay costs nothing.
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}

function exportCSV() {
  if (!visibleRows.value.length) {
    MessagePlugin.warning(t('console.channelSessions.exportEmpty'))
    return
  }
  try {
    const headers = [
      t('console.channelSessions.colIdentity'),
      t('console.channelSessions.colKind'),
      t('console.channelSessions.colTitle'),
      t('console.channelSessions.colAgent'),
      t('console.channelSessions.colPlatform'),
      t('console.channelSessions.colUpdated'),
      t('console.channelSessions.colSessionId'),
    ]
    const rows = visibleRows.value.map((item) => [
      identityOf(item).label,
      chatKindLabel(item),
      item.title || '',
      agentLabel(item),
      item.im_platform || 'wecom',
      item.updated_at || '',
      item.id,
    ])
    downloadText(
      `channel-sessions-${exportStamp()}.csv`,
      buildSessionsCSV(headers, rows),
      'text/csv',
    )
    void recordChannelExport({ kind: 'csv', count: rows.length }).catch(() => {})
    MessagePlugin.success(t('console.channelSessions.exportDone'))
  } catch {
    MessagePlugin.error(t('console.channelSessions.exportFailed'))
  }
}

function exportTranscript(format: 'markdown' | 'json') {
  if (!selected.value || !transcript.value.length) {
    MessagePlugin.warning(t('console.channelSessions.exportEmpty'))
    return
  }
  const options = {
    title: selected.value.title || selected.value.id,
    identity: identityOf(selected.value).label,
    sessionId: selected.value.id,
    platform: selected.value.im_platform || 'wecom',
    agent: agentLabel(selected.value),
    kind: chatKindLabel(selected.value),
    messages: transcript.value,
  }
  try {
    const base = `channel-session-${selected.value.id.slice(0, 8)}-${exportStamp()}`
    if (format === 'markdown') {
      downloadText(`${base}.md`, buildTranscriptMarkdown(options), 'text/markdown')
    } else {
      downloadText(`${base}.json`, buildTranscriptJSON(options), 'application/json')
    }
    void recordChannelExport({
      kind: format,
      session_id: selected.value.id,
      count: transcript.value.length,
    }).catch(() => {})
    MessagePlugin.success(t('console.channelSessions.exportDone'))
  } catch {
    MessagePlugin.error(t('console.channelSessions.exportFailed'))
  }
}

onMounted(async () => {
  await loadPage(1)
  try {
    agentOptions.value = await listWecomChannels()
  } catch {
    agentOptions.value = []
  }
  // Deep link: /platform/channel-sessions?s=<session id> (复制链接生成)。
  const sid = typeof route.query.s === 'string' ? route.query.s : ''
  if (sid) {
    const target = rows.value.find((row) => row.id === sid)
    if (target) {
      void openSession(target)
    } else {
      // The link may point at a session outside the current page (or outside
      // the active filters); fetch it directly instead of silently doing
      // nothing. Access errors fall back to the list with its own message.
      try {
        const res = await getChannelSession(sid)
        if (res?.data) {
          void openSession(res.data)
          void loadIdentities([res.data])
        }
      } catch (error: any) {
        MessagePlugin.error(
          isDeepLinkAccessDenial(error?.status)
            ? t('console.channelSessions.deepLinkMissing')
            : t('console.channelSessions.loadFailed'),
        )
      }
    }
  }
})

</script>

<style scoped lang="less">
@import '../../components/css/chat-markdown.less';

.cs-page {
  display: flex;
  flex-direction: column;
  gap: 12px;
  height: 100%;
  padding: 16px;
  box-sizing: border-box;
}
.cs-toolbar {
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.cs-title {
  margin: 0;
  font-size: var(--app-text-2xl);
}
.cs-desc {
  margin: 4px 0 0;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
}
.cs-filters {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  align-items: center;
}
.cs-filter--agent {
  width: 200px;
}
.cs-filter--keyword {
  width: 240px;
}
.cs-filter--kind {
  width: 140px;
}
.cs-forbidden {
  padding: 32px;
  text-align: center;
  color: var(--td-text-color-secondary);
}
.cs-body {
  display: grid;
  grid-template-columns: minmax(300px, 380px) minmax(0, 1fr);
  gap: 12px;
  flex: 1;
  min-height: 0;
}
.cs-list {
  border: 1px solid var(--td-component-border);
  border-radius: var(--app-radius-md);
  display: flex;
  flex-direction: column;
  min-height: 0;
  overflow: hidden;
}
.cs-list__inner {
  flex: 1;
  overflow-y: auto;
  min-height: 120px;
}
.cs-row {
  padding: 10px 12px;
  border-bottom: 1px solid var(--td-component-border);
  cursor: pointer;
}
.cs-row:hover,
.cs-row--active {
  background: var(--td-bg-color-container-hover);
}
.cs-row__top {
  display: flex;
  align-items: center;
  gap: 6px;
}
.cs-row__name {
  font-weight: 600;
  max-width: 140px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.cs-badge {
  font-size: var(--app-text-xs);
  padding: 1px 6px;
  border-radius: var(--app-radius-md);
  background: var(--td-bg-color-secondarycontainer);
  color: var(--td-text-color-secondary);
}
.cs-badge--warn {
  background: var(--td-warning-color-1);
  color: var(--td-warning-color);
}
.cs-row__time {
  margin-left: auto;
  font-size: var(--app-text-xs);
  color: var(--td-text-color-secondary);
}
.cs-row__title {
  margin-top: 4px;
  font-size: var(--app-text-md);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.cs-row__meta {
  margin-top: 2px;
  font-size: var(--app-text-xs);
  color: var(--td-text-color-secondary);
}
.cs-pagination {
  padding: 8px;
  border-top: 1px solid var(--td-component-border);
}
.cs-detail {
  border: 1px solid var(--td-component-border);
  border-radius: var(--app-radius-md);
  display: flex;
  flex-direction: column;
  min-height: 0;
  overflow: hidden;
}
.cs-detail__head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  padding: 8px 12px;
  border-bottom: 1px solid var(--td-component-border);
}
.cs-detail__who {
  display: flex;
  flex-direction: column;
  min-width: 0;
  flex: 1;
}
.cs-detail__name {
  font-weight: 600;
}
.cs-detail__title {
  font-size: var(--app-text-sm);
  color: var(--td-text-color-secondary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.cs-detail__body {
  flex: 1;
  overflow-y: auto;
  min-height: 0;
  padding: 12px;
}
.cs-transcript {
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.cs-msg__meta {
  display: flex;
  gap: 8px;
  font-size: var(--app-text-xs);
  color: var(--td-text-color-secondary);
  margin-bottom: 4px;
}
.cs-msg--user {
  align-items: flex-end;
  display: flex;
  flex-direction: column;
}
.cs-msg__content {
  max-width: 78%;
  padding: 8px 12px;
  border-radius: var(--app-radius-lg);
  font-size: var(--app-text-md);
  line-height: 1.6;
  word-break: break-word;
}
.cs-msg__content--user {
  background: var(--td-brand-color-light);
  white-space: pre-wrap;
}
.cs-msg__content--assistant {
  background: var(--td-bg-color-secondarycontainer);
  max-width: 92%;
  .chat-markdown-typography();
  .chat-markdown-images();
}
.cs-detail__more {
  display: flex;
  justify-content: center;
  padding: 10px 0 2px;
}
.cs-empty {
  padding: 24px;
  text-align: center;
  color: var(--td-text-color-secondary);
}
.cs-empty--pane {
  margin: auto;
}

.cs-hits {
  border: 1px solid var(--td-component-border);
  border-radius: var(--app-radius-md);
  padding: 8px 12px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  max-height: 40vh;
  overflow-y: auto;
}
.cs-hits__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: var(--app-text-sm);
  color: var(--td-text-color-secondary);
}
.cs-hits__list {
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.cs-hit {
  padding: 6px 8px;
  border-radius: var(--app-radius-md);
  cursor: pointer;
}
.cs-hit:hover {
  background: var(--td-bg-color-container-hover);
}
.cs-hit__title {
  font-weight: 600;
  font-size: var(--app-text-md);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.cs-hit__snippet {
  font-size: var(--app-text-sm);
  color: var(--td-text-color-secondary);
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
}

.cs-siblings {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-bottom: 10px;
}
.cs-siblings__label {
  font-size: var(--app-text-xs);
  color: var(--td-text-color-placeholder);
}
.cs-sibling {
  padding: 2px 10px;
  border: 1px solid var(--td-component-border);
  border-radius: var(--app-radius-md);
  background: var(--td-bg-color-container);
  color: var(--td-text-color-primary);
  font-size: var(--app-text-xs);
  line-height: 20px;
  cursor: pointer;
}
.cs-sibling:hover,
.cs-sibling:focus-visible {
  background: var(--td-bg-color-container-hover);
}

@media (max-width: 860px) {
  .cs-body {
    grid-template-columns: 1fr;
  }
  .cs-body--reading .cs-list {
    display: none;
  }
  .cs-body:not(.cs-body--reading) .cs-detail {
    display: none;
  }
}
</style>
