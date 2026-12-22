import assert from 'node:assert/strict'
import test, { type TestContext } from 'node:test'

import { fixture, flush } from '../../test-utils/vueFixture.ts'

// The deep-link path in the component reads the rejection envelope built by
// utils/request.ts: HTTP failures carry `status`, network failures only carry
// `message`. The envelopes below are constructed to that contract; request.ts
// itself is mocked out, so a change there still needs its own coverage. What
// these tests pin is the component branch: which statuses become the
// missing-link message and which fall through to the generic failure.
function setup(t: TestContext, rejection: Record<string, unknown>) {
  const errors: string[] = []
  const f = fixture(t)
  const page = f.component(new URL('./ChannelSessions.vue', import.meta.url), {
    'vue-router': {
      useRoute: () => ({ query: { s: 'missing-session' } }),
      useRouter: () => ({ replace: async () => {} }),
    },
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': {
      MessagePlugin: {
        error: (message: string) => errors.push(message),
        success() {},
        warning() {},
      },
      DialogPlugin: { confirm: () => ({ hide() {} }) },
    },
    '@/api/chat/index': { getMessageList: async () => ({ data: [] }) },
    '@/api/console/channelSessions': {
      getChannelSessions: async () => ({ data: [], total: 0 }),
      getChannelSession: async () => { throw rejection },
      listWecomChannels: async () => [],
      resolveChannelIdentities: async () => ({ data: {} }),
      searchChannelMessages: async () => ({ data: { items: [], total: 0 } }),
      recordChannelExport: async () => ({}),
      setChannelIdentityLabel: async () => ({}),
      clearChannelIdentityLabel: async () => ({}),
    },
    '@/utils/chatMarkdownRenderer': {
      configureMarkedForChatMarkdown() {},
      createChatMarkdownRenderer: () => ({}),
      renderChatMarkdown: () => '',
    },
    '@/utils/security': {
      safeMarkdownToHTML: (value: string) => value,
      sanitizeMarkdownHTML: (value: string) => value,
    },
  })
  return { errors, page }
}

async function settle() {
  for (let i = 0; i < 6; i++) {
    await flush()
  }
}

test('a dead deep link is reported as missing', async t => {
  const { errors } = setup(t, { status: 404, message: 'not found' })
  await settle()
  assert.deepEqual(errors, ['console.channelSessions.deepLinkMissing'])
})

test('a forbidden deep link is reported as missing', async t => {
  const { errors } = setup(t, { status: 403, message: 'forbidden' })
  await settle()
  assert.deepEqual(errors, ['console.channelSessions.deepLinkMissing'])
})

test('a server failure keeps the retry message', async t => {
  const { errors } = setup(t, { status: 502, message: 'bad gateway' })
  await settle()
  assert.deepEqual(errors, ['console.channelSessions.loadFailed'])
})

test('a network failure keeps the retry message', async t => {
  const { errors } = setup(t, { message: 'Network Error' })
  await settle()
  assert.deepEqual(errors, ['console.channelSessions.loadFailed'])
})