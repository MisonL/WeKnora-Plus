<template>
  <div class="kb-access-panel">
    <div class="kb-access-header">
      <h2 class="kb-access-title">{{ t('knowledgeEditor.access.title') }}</h2>
      <p class="kb-access-desc">{{ t('knowledgeEditor.access.description') }}</p>
    </div>

    <t-loading :loading="loading" size="small">
      <div class="kb-access-mode">
        <div class="kb-access-mode__label">{{ t('knowledgeEditor.access.modeLabel') }}</div>
        <t-radio-group
          :model-value="accessMode"
          variant="default-filled"
          @change="onModeChange"
        >
          <t-radio-button value="workspace">
            {{ t('knowledgeEditor.access.modeWorkspace') }}
          </t-radio-button>
          <t-radio-button value="restricted">
            {{ t('knowledgeEditor.access.modeRestricted') }}
          </t-radio-button>
        </t-radio-group>
        <p class="kb-access-hint">
          {{
            accessMode === 'restricted'
              ? t('knowledgeEditor.access.modeRestrictedHint')
              : t('knowledgeEditor.access.modeWorkspaceHint')
          }}
        </p>
      </div>

      <div v-if="accessMode === 'restricted'" class="kb-access-grants">
        <div class="kb-access-grants__head">
          <span class="kb-access-grants__title">{{ t('knowledgeEditor.access.grantListTitle') }}</span>
          <span class="kb-access-count">{{ grants.length }}</span>
        </div>

        <div class="kb-access-add">
          <t-select
            v-model="selectedUserId"
            class="kb-access-add__member"
            filterable
            remote
            clearable
            :loading="memberLoading"
            :options="memberOptions"
            :placeholder="t('knowledgeEditor.access.searchPlaceholder')"
            @search="onMemberSearch"
          />
          <t-select v-model="selectedPermission" class="kb-access-add__permission">
            <t-option value="viewer" :label="t('knowledgeEditor.access.permissionViewer')" />
            <t-option value="editor" :label="t('knowledgeEditor.access.permissionEditor')" />
          </t-select>
          <t-button
            theme="primary"
            variant="outline"
            :disabled="!selectedUserId"
            :loading="adding"
            @click="addGrant"
          >
            {{ t('knowledgeEditor.access.addMember') }}
          </t-button>
        </div>

        <div v-if="grants.length === 0" class="kb-access-empty">
          {{ t('knowledgeEditor.access.emptyGrants') }}
        </div>
        <div v-else class="kb-access-list">
          <div v-for="grant in grants" :key="grant.user_id" class="kb-access-row">
            <div class="kb-access-row__who">
              <span class="kb-access-row__name">{{ grantLabel(grant) }}</span>
              <span v-if="grant.user_id === creatorId" class="kb-access-badge">
                {{ t('knowledgeEditor.access.creatorBadge') }}
              </span>
            </div>
            <t-select
              :model-value="grant.permission"
              class="kb-access-row__permission"
              :disabled="grant.user_id === creatorId"
              @change="(value: unknown) => changePermission(grant, value as KBGrantPermission)"
            >
              <t-option value="viewer" :label="t('knowledgeEditor.access.permissionViewer')" />
              <t-option value="editor" :label="t('knowledgeEditor.access.permissionEditor')" />
            </t-select>
            <t-button
              variant="text"
              theme="danger"
              :disabled="grant.user_id === creatorId"
              @click="removeGrant(grant)"
            >
              {{ t('common.remove') }}
            </t-button>
          </div>
        </div>
      </div>
    </t-loading>
  </div>
</template>

<script setup lang="ts">
import { onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { DialogPlugin, MessagePlugin } from 'tdesign-vue-next'

import {
  getKnowledgeBaseAccess,
  removeKnowledgeBaseGrant,
  setKnowledgeBaseAccessMode,
  upsertKnowledgeBaseGrant,
  type KBAccessGrant,
  type KBAccessMode,
  type KBGrantPermission,
} from '@/api/knowledge-base'
import { listMembers } from '@/api/tenant/members'
import { useAuthStore } from '@/stores/auth'

const props = defineProps<{ kbId: string }>()

const { t } = useI18n()
const authStore = useAuthStore()

const loading = ref(false)
const savingMode = ref(false)
const accessMode = ref<KBAccessMode>('workspace')
const creatorId = ref('')
const grants = ref<KBAccessGrant[]>([])

const memberOptions = ref<{ label: string; value: string }[]>([])
const memberLoading = ref(false)
const selectedUserId = ref('')
const selectedPermission = ref<KBGrantPermission>('viewer')
const adding = ref(false)

function grantLabel(grant: KBAccessGrant): string {
  if (grant.username && grant.email) return `${grant.username} (${grant.email})`
  return grant.username || grant.email || grant.user_id
}

async function loadAccess() {
  if (!props.kbId) return
  loading.value = true
  try {
    const resp = await getKnowledgeBaseAccess(props.kbId)
    if (!resp.success || !resp.data) {
      throw new Error(resp.message || t('knowledgeEditor.access.loadFailed'))
    }
    accessMode.value = resp.data.access_mode
    creatorId.value = resp.data.creator_id || ''
    grants.value = resp.data.grants || []
    if (accessMode.value === 'restricted' && memberOptions.value.length === 0) {
      void searchMembers('')
    }
  } catch (err: any) {
    MessagePlugin.error(err?.message || t('knowledgeEditor.access.loadFailed'))
  } finally {
    loading.value = false
  }
}

async function applyMode(mode: KBAccessMode) {
  if (savingMode.value || mode === accessMode.value) return
  savingMode.value = true
  try {
    const resp = await setKnowledgeBaseAccessMode(props.kbId, mode)
    if (!resp.success) {
      throw new Error(resp.message || t('knowledgeEditor.access.modeFailed'))
    }
    accessMode.value = mode
    MessagePlugin.success(t('knowledgeEditor.access.modeUpdated'))
    if (mode === 'restricted') {
      await loadAccess()
    }
  } catch (err: any) {
    MessagePlugin.error(err?.message || t('knowledgeEditor.access.modeFailed'))
  } finally {
    savingMode.value = false
  }
}

function onModeChange(value: unknown) {
  const next = value as KBAccessMode
  if (next === accessMode.value) return
  if (next === 'workspace') {
    void applyMode(next)
    return
  }
  const dialog = DialogPlugin.confirm({
    header: t('knowledgeEditor.access.restrictConfirmTitle'),
    body: t('knowledgeEditor.access.restrictConfirmBody'),
    confirmBtn: t('common.confirm'),
    cancelBtn: t('common.cancel'),
    onConfirm: () => {
      dialog.hide()
      void applyMode(next)
    },
    onCancel: () => dialog.hide(),
  })
}

let memberSearchSeq = 0
let memberSearchTimer: ReturnType<typeof setTimeout> | undefined

// Typing re-queries the directory on every keystroke otherwise; debounce keeps
// it to one request per pause. Programmatic reloads call searchMembers directly.
function onMemberSearch(keyword: string) {
  if (memberSearchTimer) clearTimeout(memberSearchTimer)
  memberSearchTimer = setTimeout(() => {
    memberSearchTimer = undefined
    void searchMembers(keyword)
  }, 250)
}

onBeforeUnmount(() => {
  if (memberSearchTimer) clearTimeout(memberSearchTimer)
})

async function searchMembers(keyword: string) {
  const tenantId = authStore.effectiveTenantId
  if (!tenantId) return
  const seq = ++memberSearchSeq
  memberLoading.value = true
  try {
    const resp = await listMembers(tenantId, { q: keyword?.trim() || undefined, page_size: 20 })
    if (seq !== memberSearchSeq) return
    const granted = new Set(grants.value.map((grant) => grant.user_id))
    memberOptions.value = (resp.data?.members || [])
      .filter((member) => !granted.has(member.user_id))
      .map((member) => ({
        value: member.user_id,
        label:
          member.username && member.email
            ? `${member.username} (${member.email})`
            : member.username || member.email || member.user_id,
      }))
  } catch {
    if (seq === memberSearchSeq) memberOptions.value = []
  } finally {
    if (seq === memberSearchSeq) memberLoading.value = false
  }
}

async function addGrant() {
  if (!selectedUserId.value || adding.value) return
  adding.value = true
  try {
    const resp = await upsertKnowledgeBaseGrant(
      props.kbId,
      selectedUserId.value,
      selectedPermission.value,
    )
    if (!resp.success) {
      throw new Error(resp.message || t('knowledgeEditor.access.grantFailed'))
    }
    MessagePlugin.success(t('knowledgeEditor.access.grantAdded'))
    selectedUserId.value = ''
    await loadAccess()
    await searchMembers('')
  } catch (err: any) {
    MessagePlugin.error(err?.message || t('knowledgeEditor.access.grantFailed'))
  } finally {
    adding.value = false
  }
}

async function changePermission(grant: KBAccessGrant, permission: KBGrantPermission) {
  if (!permission || permission === grant.permission) return
  try {
    const resp = await upsertKnowledgeBaseGrant(props.kbId, grant.user_id, permission)
    if (!resp.success) {
      throw new Error(resp.message || t('knowledgeEditor.access.grantFailed'))
    }
    grant.permission = permission
    MessagePlugin.success(t('knowledgeEditor.access.grantUpdated'))
  } catch (err: any) {
    MessagePlugin.error(err?.message || t('knowledgeEditor.access.grantFailed'))
  }
}

function removeGrant(grant: KBAccessGrant) {
  const dialog = DialogPlugin.confirm({
    header: t('knowledgeEditor.access.removeConfirmTitle'),
    body: t('knowledgeEditor.access.removeConfirmBody', { name: grantLabel(grant) }),
    theme: 'warning',
    confirmBtn: t('common.confirm'),
    cancelBtn: t('common.cancel'),
    onConfirm: async () => {
      dialog.hide()
      try {
        const resp = await removeKnowledgeBaseGrant(props.kbId, grant.user_id)
        if (!resp.success) {
          throw new Error(resp.message || t('knowledgeEditor.access.grantRemoveFailed'))
        }
        MessagePlugin.success(t('knowledgeEditor.access.grantRemoved'))
        await loadAccess()
        await searchMembers('')
      } catch (err: any) {
        MessagePlugin.error(err?.message || t('knowledgeEditor.access.grantRemoveFailed'))
      }
    },
    onCancel: () => dialog.hide(),
  })
}

watch(() => props.kbId, loadAccess, { immediate: true })
</script>

<style scoped>
.kb-access-panel {
  display: flex;
  flex-direction: column;
  gap: 20px;
}

.kb-access-header {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.kb-access-title {
  margin: 0;
  font-size: var(--app-text-lg);
  font-weight: 600;
  color: var(--td-text-color-primary);
}

.kb-access-desc,
.kb-access-hint {
  margin: 0;
  font-size: var(--app-text-sm);
  line-height: 20px;
  color: var(--td-text-color-secondary);
}

.kb-access-mode {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.kb-access-mode__label {
  font-size: var(--app-text-sm);
  font-weight: 500;
  color: var(--td-text-color-secondary);
}

.kb-access-grants {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.kb-access-grants__head {
  display: flex;
  align-items: center;
  gap: 8px;
}

.kb-access-grants__title {
  font-size: var(--app-text-sm);
  font-weight: 500;
  color: var(--td-text-color-secondary);
}

.kb-access-count {
  min-width: 20px;
  padding: 0 6px;
  border-radius: var(--app-radius-sm);
  background: var(--td-bg-color-component);
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-xs);
  line-height: 18px;
  text-align: center;
}

.kb-access-add {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.kb-access-add__member {
  flex: 1;
  min-width: 220px;
}

.kb-access-add__permission {
  width: 140px;
}

.kb-access-empty {
  padding: 20px 0;
  text-align: center;
  font-size: var(--app-text-sm);
  color: var(--td-text-color-secondary);
}

.kb-access-list {
  display: flex;
  flex-direction: column;
  border: 1px solid var(--td-component-stroke);
  border-radius: var(--app-radius-md);
  overflow: hidden;
}

.kb-access-row {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 10px 12px;
  border-bottom: 1px solid var(--td-component-stroke);
}

.kb-access-row:last-child {
  border-bottom: none;
}

.kb-access-row__who {
  display: flex;
  flex: 1;
  min-width: 0;
  align-items: center;
  gap: 8px;
}

.kb-access-row__name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: var(--app-text-sm);
  color: var(--td-text-color-primary);
}

.kb-access-badge {
  flex-shrink: 0;
  padding: 0 6px;
  border-radius: var(--app-radius-sm);
  background: var(--td-brand-color-light);
  color: var(--td-brand-color);
  font-size: var(--app-text-xs);
  line-height: 18px;
}

.kb-access-row__permission {
  width: 120px;
  flex-shrink: 0;
}
</style>
