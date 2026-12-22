import assert from 'node:assert/strict'
import test from 'node:test'

import type { ChannelSessionItem } from '@/api/console/channelSessions'
import {
  buildSessionsCSV,
  buildTranscriptJSON,
  buildTranscriptMarkdown,
  csvCell,
  groupKey,
  identityLabel,
  identityRequestIds,
  isDeepLinkAccessDenial,
  isGroupChat,
  tailIdentity,
} from './channelSessionsHelpers'

function session(overrides: Partial<ChannelSessionItem> = {}): ChannelSessionItem {
  return {
    id: 's1',
    kind: '',
    title: '怎么报销',
    created_at: '2026-12-14T10:00:00Z',
    updated_at: '2026-12-14T10:05:00Z',
    im_user_id: 'woBgIYEAAASjJAdg-KW1lOrar1wg6LsA',
    ...overrides,
  }
}

test('tailIdentity keeps only the trailing six characters', () => {
  assert.equal(tailIdentity('woBgIYEAAASjJAdg-KW1lOrar1wg6LsA'), 'wg6LsA')
  assert.equal(tailIdentity(undefined), '')
  assert.equal(tailIdentity(''), '')
})

test('identityLabel uses the resolved display name', () => {
  const label = identityLabel(session(), { s1: { display_name: '罗港', resolved: true } })
  assert.deepEqual(label, { label: '罗港', resolved: true, unresolved: false })
})

test('identityLabel falls back to the id tail and flags out-of-scope members', () => {
  const label = identityLabel(session(), { s1: { reason: 'not_in_visible_scope' } })
  assert.deepEqual(label, { label: '成员…wg6LsA', resolved: false, unresolved: true })
})

test('identityLabel does not flag infrastructure failures as unresolved', () => {
  for (const reason of [
    'not_configured',
    'lookup_failed',
    'session_not_found',
    'unsupported_platform',
  ]) {
    const label = identityLabel(session(), { s1: { reason } })
    assert.equal(label.unresolved, false, reason)
  }
})

test('identityLabel marks empty names and invalid ids unresolved', () => {
  for (const reason of ['empty_name', 'invalid_open_userid', 'empty_userid']) {
    const label = identityLabel(session(), { s1: { reason } })
    assert.equal(label.unresolved, true, reason)
  }
})

test('identityLabel falls back to user_id when im_user_id is absent', () => {
  const label = identityLabel(
    session({ im_user_id: undefined, user_id: 'plain-user-abcdef' }),
    { s1: { reason: 'empty_name' } },
  )
  assert.equal(label.label, '成员…abcdef')
})

test('identityRequestIds dedupes while preserving order and skipping blanks', () => {
  const items = [session({ id: 'b' }), session({ id: 'a' }), session({ id: 'b' })]
  assert.deepEqual(identityRequestIds(items), ['b', 'a'])
  assert.deepEqual(identityRequestIds([]), [])
})

test('isGroupChat treats thread sessions as group chats', () => {
  assert.equal(isGroupChat(session({ im_thread_id: 'wrkekQAA' })), true)
  assert.equal(isGroupChat(session({ im_thread_id: '' })), false)
})

test('isGroupChat treats WeCom chat ids as groups without a thread', () => {
  // WeCom user-mode groups carry only the chat id; 1:1 chats have neither.
  assert.equal(isGroupChat(session({ im_platform: 'wecom', im_chat_id: 'chat-1' })), true)
  assert.equal(isGroupChat(session({ im_platform: 'wecom', im_chat_id: '' })), false)
})

test('groupKey prefers the chat id', () => {
  assert.equal(groupKey(session({ im_chat_id: 'chat-1', im_thread_id: 'wrkekQAA' })), 'chat-1')
  assert.equal(groupKey(session({ im_chat_id: '' })), '')
})


test('csvCell escapes quotes and neutralizes formula prefixes', () => {
  assert.equal(csvCell('plain'), 'plain')
  assert.equal(csvCell('a,b'), '"a,b"')
  assert.equal(csvCell('say "hi"\nthere'), '"say ""hi""\nthere"')
  assert.equal(csvCell('=1+1'), "'=1+1")
  assert.equal(csvCell('+86'), "'+86")
  assert.equal(csvCell('@user'), "'@user")
  assert.equal(csvCell('-5'), "'-5")
  assert.equal(csvCell(null), '')
})

test('buildSessionsCSV emits a BOM and CRLF rows', () => {
  const csv = buildSessionsCSV(['身份', '标题'], [['张三', '=HYPERLINK("x")'], ['李四', 'a,b']])
  assert.ok(csv.startsWith('\ufeff身份,标题\r\n'))
  assert.ok(csv.endsWith('\r\n'))
  assert.ok(csv.includes("'=HYPERLINK("))
  assert.ok(csv.includes('"a,b"'))
})

test('buildTranscriptMarkdown keeps identity, metadata and turns', () => {
  const md = buildTranscriptMarkdown({
    title: '怎么报销',
    identity: '张三',
    sessionId: 's1',
    platform: 'wecom',
    agent: '小科',
    kind: '单聊',
    messages: [
      { role: 'user', content: '怎么报销', created_at: '2026-12-14T10:00:00Z' },
      { role: 'assistant', content: '**先填单**', created_at: '2026-12-14T10:00:05Z' },
    ],
  })
  assert.ok(md.startsWith('# 怎么报销'))
  assert.ok(md.includes('- identity: 张三'))
  assert.ok(md.includes('- agent: 小科'))
  assert.ok(md.includes('## user · 2026-12-14T10:00:00Z'))
  assert.ok(md.includes('**先填单**'))
})

test('buildTranscriptJSON is parseable and drops undefined ids', () => {
  const parsed = JSON.parse(buildTranscriptJSON({
    title: 't',
    identity: '张三',
    sessionId: 's1',
    messages: [{ role: 'user', content: 'hi', created_at: '2026-12-14T10:00:00Z' }],
  }))
  assert.equal(parsed.session_id, 's1')
  assert.equal(parsed.messages.length, 1)
  assert.equal(parsed.messages[0].content, 'hi')
  assert.ok(parsed.exported_at)
})

test('buildTranscriptMarkdown escapes metadata that would break structure', () => {
  const md = buildTranscriptMarkdown({
    title: 'a\n# b',
    identity: '张三 <x>',
    sessionId: 's1',
    messages: [],
  })
  assert.ok(md.startsWith('# a \\# b'))
  assert.ok(md.includes('- identity: 张三 \\<x\\>'))
  assert.ok(!md.includes('\n# b'))
})

test('isDeepLinkAccessDenial only treats 403/404 as a bad link', () => {
  assert.equal(isDeepLinkAccessDenial(403), true)
  assert.equal(isDeepLinkAccessDenial(404), true)
  assert.equal(isDeepLinkAccessDenial(500), false)
  assert.equal(isDeepLinkAccessDenial(502), false)
  assert.equal(isDeepLinkAccessDenial(undefined), false)
})
