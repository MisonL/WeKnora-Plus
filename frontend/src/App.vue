<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, watch } from 'vue'
import { useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { MessagePlugin, NotifyPlugin } from 'tdesign-vue-next'
import ProtectedResourcePreview from '@/components/ProtectedResourcePreview.vue'
import ManualKnowledgeEditor from '@/components/manual-knowledge-editor.vue'
import UploadConfirmHost from '@/components/UploadConfirmHost.vue'
import { useAuthStore } from '@/stores/auth'
import { useSettingsStore } from '@/stores/settings'
import { exchangeOIDCHandoff } from '@/api/auth'
import { foreignNewerSessionActive, sessionEndedBestEffort } from '@/utils/authSessionCoordination'
import { consumePendingTenantSwitchToast } from '@/utils/tenantSwitch'
import { useRoleLabel } from '@/composables/useRoleLabel'
import { notifyLoginSuccess } from '@/utils/loginNotify'
import { renderWorkspaceNotifyContent } from '@/utils/workspaceNotifyContent'

// TDesign locale configs
import enUSConfig from 'tdesign-vue-next/esm/locale/en_US'
import zhCNConfig from 'tdesign-vue-next/esm/locale/zh_CN'
import koKRConfig from 'tdesign-vue-next/esm/locale/ko_KR'
import jaJPConfig from 'tdesign-vue-next/esm/locale/ja_JP'
import ruRUConfig from 'tdesign-vue-next/esm/locale/ru_RU'
import zhTWConfig from 'tdesign-vue-next/esm/locale/zh_TW'

const { locale, t, tm } = useI18n()
const { formatRole, roleIcon } = useRoleLabel()
const router = useRouter()
const authStore = useAuthStore()
const settingsStore = useSettingsStore()

const tdLocaleMap: Record<string, object> = {
  'en-US': enUSConfig,
  'zh-CN': zhCNConfig,
  'zh-TW': zhTWConfig,
  'ko-KR': koKRConfig,
  'ja-JP': jaJPConfig,
  'ru-RU': ruRUConfig,
}

const tdGlobalConfig = computed(() => tdLocaleMap[locale.value] || enUSConfig)

const decodeOIDCResult = (encoded: string) => {
  const normalized = encoded.replace(/-/g, '+').replace(/_/g, '/')
  const padded = normalized + '='.repeat((4 - normalized.length % 4) % 4)
  const binary = window.atob(padded)
  const bytes = Uint8Array.from(binary, char => char.charCodeAt(0))
  return JSON.parse(new TextDecoder().decode(bytes))
}

const clearOIDCCallbackState = (path = '/') => {
  window.history.replaceState(window.history.state, document.title, router.resolve(path).href)
}

const syncOIDCUserContext = async () => {
  // Route the post-sign-in identity through the store's sequenced /auth/me
  // path: applyAuthMeResponse re-checks the shared marker (an ended session,
  // or a newer session another tab established) before writing user/tenant.
  // A bare getCurrentUser()+setUser here would bypass those checks and let an
  // in-flight response re-establish a login state a concurrent logout
  // invalidated. The extra round trip is the cost of the controlled path;
  // Login.vue follows the same pattern after its own sign-in.
  const applied = await authStore.refreshFromAuthMe()
  if (!applied) {
    // The controlled path refuses for two very different reasons: the shared
    // marker says the session ended or was replaced (definitive — the cookie
    // jar no longer belongs to this sign-in), or the /auth/me request itself
    // failed transiently (network, 5xx — the session may be perfectly alive).
    // Only the first justifies tearing the session down. The logout endpoint
    // revokes EVERY session for the user, so a transient profile failure must
    // not trigger it: tell the user to retry instead.
    if (sessionEndedBestEffort() || foreignNewerSessionActive()) {
      throw new Error(t('error.oidcSessionEnded'))
    }
    throw new Error(t('error.oidcUserInfoFailed'))
  }
  // Same active-vs-home reconciliation as Login.vue: if the OIDC login landed
  // us in a non-home tenant (because the backend honoured a remembered
  // last-active-tenant preference) make sure X-Tenant-ID override is set;
  // otherwise drop any stale override. The snapshots come from the store the
  // controlled path just wrote.
  const user = authStore.user
  const tenant = authStore.tenant
  const activeIdNum = tenant?.id != null ? Number(tenant.id) : NaN
  const homeIdNum = user?.tenant_id != null ? Number(user.tenant_id) : NaN
  if (Number.isFinite(activeIdNum) && Number.isFinite(homeIdNum) && activeIdNum !== homeIdNum) {
    authStore.setSelectedTenant(activeIdNum, tenant?.name || null)
  } else {
    authStore.setSelectedTenant(null, null)
  }
}

const persistOIDCLoginResponse = async (response: any, state: { established: boolean }) => {
  if (response.success === false || !response.user) {
    throw new Error(response.message || 'OIDC login failed')
  }

  // The redirect callback only parks the session behind a single-use id; the
  // SPA redeems it here so the cookie write happens under the cross-tab lock.
  // The desktop shell receives the Bearer pair only in tests / legacy shape.
  if (response.handoff) {
    const exchanged = await exchangeOIDCHandoff(response.handoff)
    if (exchanged.success === false || !exchanged.user) {
      throw new Error(exchanged.message || 'OIDC login failed')
    }
    state.established = true
    response = exchanged
  }
  if (response.token) {
    authStore.setToken(response.token)
    state.established = true
  }
  if (response.refresh_token) {
    authStore.setRefreshToken(response.refresh_token)
  }

  await syncOIDCUserContext()
  // syncOIDCUserContext went through the store's controlled /auth/me path,
  // whose applyAuthMeResponse already activates the session (and refuses to
  // when the shared marker says the session ended meanwhile).

  // OIDC 跳转前暂存的邀请 token：拿到会话后兑换并进入对应空间。
  const pendingInviteToken = sessionStorage.getItem('weknora_pending_invite_token')
  if (pendingInviteToken) {
    sessionStorage.removeItem('weknora_pending_invite_token')
    const result = await authStore.acceptInvitationByTokenAndRefresh(pendingInviteToken)
    await nextTick()
    if (result.ok) MessagePlugin.success(t('inviteRegister.joined'))
    else MessagePlugin.warning(t('inviteRegister.invalidBody'))
    // 会话已有效，无论 token 是否兑换成功都进入应用。
    router.replace('/platform/knowledge-bases')
    return
  }

  await nextTick()
  router.replace(authStore.hasValidTenant ? '/platform/knowledge-bases' : '/onboarding/workspace')
}

const handleGlobalOIDCCallback = async () => {
  const hash = window.location.hash.startsWith('#') ? window.location.hash.slice(1) : ''
  if (!hash) return

  const params = new URLSearchParams(hash)
  const oidcError = params.get('oidc_error')
  const oidcErrorDescription = params.get('oidc_error_description')
  const oidcResult = params.get('oidc_result')

  if (!oidcError && !oidcResult) return

  if (oidcError) {
    clearOIDCCallbackState('/login')
    await router.replace('/login')
    MessagePlugin.error(oidcErrorDescription || 'OIDC login failed')
    return
  }

  const oidcSession: { established: boolean } = { established: false }
  try {
    if (!oidcResult) {
      clearOIDCCallbackState('/login')
      await router.replace('/login')
      MessagePlugin.error('OIDC login failed')
      return
    }

    const response = decodeOIDCResult(oidcResult)
    if (response.success) {
      clearOIDCCallbackState('/')
      await persistOIDCLoginResponse(response, oidcSession)
      notifyLoginSuccess(response, t, tm, formatRole, roleIcon)
      return
    }

    clearOIDCCallbackState('/login')
    await router.replace('/login')
    MessagePlugin.error(response.message || 'OIDC login failed')
  } catch (error: any) {
    console.error('Global OIDC callback handling failed:', error)
    // Only clean up when THIS flow established a session (handoff redeemed
    // or a desktop token received). A failed handoff redeem (expired id,
    // transient backend error) must not touch an existing browser session.
    if (oidcSession.established) {
      if (sessionEndedBestEffort() || foreignNewerSessionActive()) {
        // Another tab already ended or replaced the shared session; the
        // cookie jar no longer belongs to this sign-in. Local cleanup only:
        // the logout endpoint revokes every session of whoever owns the jar
        // now, which is exactly the wrong thing to do here.
        authStore.logout()
      }
      // Otherwise the profile enrichment failed transiently while this
      // flow's session is intact. Deliberately no server-side logout: that
      // endpoint revokes every session for the user, and one tab's failed
      // profile load must not sign the user out everywhere. The cookie
      // session survives; the next load hydrates it through the normal boot
      // path once the transient failure clears.
    }
    clearOIDCCallbackState('/login')
    await router.replace('/login')
    MessagePlugin.error(error.message || t('error.oidcLoginFailed'))
  }
}

let updateCheckTimer: ReturnType<typeof setInterval> | null = null

// Pending invitations poll: fires once on mount (logged-in case) and
// then every 2 minutes. Light enough to keep the avatar-row badge
// near-live without slamming the API, and avoids the cost of a
// dedicated SSE/WebSocket connection. Stopped on logout via the
// computed below.
let invitationPollTimer: ReturnType<typeof setInterval> | null = null
const INVITATION_POLL_INTERVAL_MS = 2 * 60 * 1000

const startInvitationPolling = () => {
  if (invitationPollTimer || !authStore.isLoggedIn) return
  // Immediate fetch so the badge is correct before the first tick.
  authStore.fetchPendingInvitationCount()
  invitationPollTimer = setInterval(() => {
    if (!authStore.isLoggedIn) return
    authStore.fetchPendingInvitationCount()
  }, INVITATION_POLL_INTERVAL_MS)
}

const stopInvitationPolling = () => {
  if (invitationPollTimer) {
    clearInterval(invitationPollTimer)
    invitationPollTimer = null
  }
}

// React to login/logout via the store's isLoggedIn computed. Watching
// here (rather than only on first mount) handles the OIDC callback
// flow where the user logs in well after App.vue has already mounted.
watch(
  () => authStore.isLoggedIn,
  (logged) => {
    if (logged) startInvitationPolling()
    else stopInvitationPolling()
  },
  { immediate: true },
)

// 切换空间后会 hard reload；切换前 stash 的 toast 这里 consume 并弹出，
// 这样 toast 显示在新页面上，duration 才真正生效。
const showPendingTenantSwitchToast = () => {
  const pending = consumePendingTenantSwitchToast()
  if (!pending) return
  const templateKey = pending.role
    ? 'tenant.switchSuccessContentWithRole'
    : 'tenant.switchSuccessContent'
  // Use tm() not t() — vue-i18n v11's `t()` replaces unspecified named
  // placeholders with empty strings, which would strip {name}/{role}
  // before the chip renderer can split on them. tm() returns the raw
  // message verbatim.
  const rawTemplate = tm(templateKey)
  const template = typeof rawTemplate === 'string' ? rawTemplate : ''
  NotifyPlugin.success({
    title: t('tenant.switchSuccessTitle'),
    content: renderWorkspaceNotifyContent({
      template,
      name: pending.name,
      roleLabel: pending.role,
      roleEnum: pending.roleEnum,
      roleIconName: pending.roleEnum ? roleIcon(pending.roleEnum) : undefined,
    }),
    duration: 6000,
    closeBtn: true,
  })
}

onMounted(() => {
  handleGlobalOIDCCallback()
  showPendingTenantSwitchToast()

  // Auto check for updates on startup
  setTimeout(() => {
    if (settingsStore.isAutoCheckUpdateEnabled) {
      // @ts-ignore
      if (window.go && window.go.main && window.go.main.App && window.go.main.App.AutoCheckForUpdates) {
        // @ts-ignore
        window.go.main.App.AutoCheckForUpdates()
      }
    }
  }, 2000)

  // Periodically check for updates (every 4 hours)
  updateCheckTimer = setInterval(() => {
    if (settingsStore.isAutoCheckUpdateEnabled) {
      // @ts-ignore
      if (window.go && window.go.main && window.go.main.App && window.go.main.App.AutoCheckForUpdates) {
        // @ts-ignore
        window.go.main.App.AutoCheckForUpdates()
      }
    }
  }, 4 * 60 * 60 * 1000)
})

onUnmounted(() => {
  if (updateCheckTimer) {
    clearInterval(updateCheckTimer)
  }
  stopInvitationPolling()
})

</script>
<template>
  <t-config-provider :globalConfig="tdGlobalConfig">
    <div id="app">
      <RouterView />
      <ManualKnowledgeEditor />
      <ProtectedResourcePreview />
      <UploadConfirmHost />
    </div>
  </t-config-provider>
</template>
<style>
html {
  /* 提示 UA 使用对应配色绘制滚动条等，减少主题切换时的额外重绘 */
  color-scheme: light dark;
}

body,
html,
#app {
  width: 100%;
  height: 100%;
  margin: 0;
  padding: 0;
  font-size: 14px;
  font-family: var(--app-font-family);
  -webkit-font-smoothing: antialiased;
  -moz-osx-font-smoothing: grayscale;
  background: var(--td-bg-color-page);
  color: var(--td-text-color-primary);
}

#app {
  /* 独立合成层，减轻 WebKit 全量重绘时整窗与内容的撕裂感（桌面 WebView 尤其明显） */
  isolation: isolate;
  transform: translateZ(0);
  backface-visibility: hidden;
}
</style>
