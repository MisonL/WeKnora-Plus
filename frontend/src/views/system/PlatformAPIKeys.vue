<template>
  <div class="platform-api-keys">
    <header class="section-header">
      <div class="section-header__top">
        <div class="section-header__titlewrap">
          <h2>{{ t('platformApiKeys.title') }}</h2>
          <t-popup placement="bottom-left" trigger="hover" show-arrow>
            <button type="button" class="hint-trigger" :aria-label="t('platformApiKeys.title')">
              <t-icon name="help-circle" size="16px" />
            </button>
            <template #content>
              <div class="security-hint" role="note">{{ t('platformApiKeys.securityNotice') }}</div>
            </template>
          </t-popup>
        </div>
        <t-button size="small" variant="outline" class="header-action" @click="openCreate">
          <template #icon><t-icon name="add" /></template>
          {{ t('platformApiKeys.create') }}
        </t-button>
      </div>
      <p class="section-description">{{ t('platformApiKeys.description') }}</p>
    </header>

    <section class="keys-section">
      <div v-if="loading" class="keys-state">
        <t-loading size="small" />
        <span>{{ t('platformApiKeys.loading') }}</span>
      </div>
      <div v-else-if="keys.length === 0" class="keys-state keys-state--empty">
        <span>{{ t('platformApiKeys.empty') }}</span>
        <t-button size="small" variant="outline" @click="openCreate">
          <template #icon><t-icon name="add" /></template>
          {{ t('platformApiKeys.create') }}
        </t-button>
      </div>
      <div v-else class="api-key-table-wrap">
        <table class="api-key-table">
          <thead>
            <tr>
              <th>{{ t('platformApiKeys.name') }}</th>
              <th>{{ t('platformApiKeys.key') }}</th>
              <th>{{ t('platformApiKeys.capability') }}</th>
              <th>{{ t('platformApiKeys.lastUsed') }}</th>
              <th>{{ t('platformApiKeys.createdAt') }}</th>
              <th class="api-key-table__actions-heading">{{ t('platformApiKeys.actions') }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="key in keys" :key="key.id">
              <td>
                <span class="api-key-name">{{ key.name }}</span>
              </td>
              <td>
                <code class="api-key-fingerprint">{{ key.api_key }}</code>
              </td>
              <td class="api-key-table__capability-cell">
                <div class="api-key-capability-inline">
                  <span
                    v-for="chip in visibleCapabilityChips(key)"
                    :key="chip.id"
                    class="api-key-capability-chip"
                  >
                    {{ chip.label }}
                  </span>
                  <t-popup
                    v-if="hiddenCapabilityCount(key) > 0"
                    trigger="click"
                    placement="bottom-left"
                    destroy-on-close
                    overlay-class-name="platform-api-key-capability-popup-overlay"
                  >
                    <button
                      type="button"
                      class="api-key-capability-chip api-key-capability-chip--more"
                      :aria-label="t('platformApiKeys.viewAllCapabilities')"
                    >
                      {{ t('platformApiKeys.capabilityMore', { count: hiddenCapabilityCount(key) }) }}
                    </button>
                    <template #content>
                      <div class="api-key-capability-popup">
                        <div class="api-key-capability-popup__title">{{ t('platformApiKeys.capability') }}</div>
                        <div
                          v-for="group in capabilityGroupsForKey(key)"
                          :key="group.key"
                          class="api-key-capability-block"
                        >
                          <div class="api-key-capability-block__title">{{ group.label }}</div>
                          <div class="api-key-capability-block__chips">
                            <span
                              v-for="label in group.labels"
                              :key="label"
                              class="api-key-capability-chip"
                            >
                              {{ label }}
                            </span>
                          </div>
                        </div>
                      </div>
                    </template>
                  </t-popup>
                </div>
              </td>
              <td>
                <span class="api-key-meta">{{ formatDate(key.last_used_at) }}</span>
              </td>
              <td>
                <time class="api-key-date" :datetime="key.created_at">{{ formatDate(key.created_at) }}</time>
              </td>
              <td>
                <div class="api-key-table__actions">
                  <t-popconfirm
                    :content="t('platformApiKeys.deleteConfirm', { name: key.name })"
                    :confirm-btn="{ content: t('common.delete'), theme: 'danger' }"
                    :cancel-btn="{ content: t('common.cancel') }"
                    placement="bottom-right"
                    @confirm="deleteKey(key)"
                  >
                    <t-button
                      shape="square"
                      variant="text"
                      theme="danger"
                      :title="t('common.delete')"
                      @click.stop
                    >
                      <t-icon name="delete" />
                    </t-button>
                  </t-popconfirm>
                </div>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>

    <section class="usage-section">
      <header class="section-header usage-section__header">
        <div class="section-header__top">
          <div class="section-header__titlewrap">
            <h2>{{ t('platformApiKeys.usageOverviewTitle') }}</h2>
          </div>
          <t-button size="small" variant="outline" class="header-action" :loading="usageLoading" @click="usageOverview.refresh()">
            <template #icon><t-icon name="refresh" /></template>
            {{ t('common.refresh') }}
          </t-button>
        </div>
        <p class="section-description">{{ t('platformApiKeys.usageOverviewDescription') }}</p>
      </header>

      <div v-if="usageError && usageItems.length === 0" class="keys-state keys-state--error" role="alert">
        <span>{{ usageError }}</span>
        <t-button size="small" variant="outline" @click="usageOverview.retry()">{{ t('common.retry') }}</t-button>
      </div>
      <div v-else-if="usageLoading && usageItems.length === 0" class="keys-state">
        <t-loading size="small" />
        <span>{{ t('platformApiKeys.loading') }}</span>
      </div>
      <div v-else-if="usageItems.length === 0" class="keys-state keys-state--empty">
        <span>{{ t('platformApiKeys.usageOverviewEmpty') }}</span>
      </div>
      <div v-else class="api-key-table-wrap">
        <div v-if="usageError" class="usage-error" role="alert">
          <span>{{ usageError }}</span>
          <t-button size="small" variant="text" @click="usageOverview.retry()">{{ t('common.retry') }}</t-button>
        </div>
        <table class="api-key-table usage-table">
          <thead>
            <tr>
              <th>{{ t('platformApiKeys.usageWorkspace') }}</th>
              <th>{{ t('platformApiKeys.name') }}</th>
              <th>{{ t('platformApiKeys.usageColumn') }}</th>
              <th>{{ t('platformApiKeys.lastUsed') }}</th>
              <th>{{ t('platformApiKeys.createdAt') }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="item in usageItems" :key="`${item.tenant_id}-${item.id}`">
              <td>
                <span class="api-key-name">{{ item.tenant_name || `#${item.tenant_id}` }}</span>
              </td>
              <td>
                <span class="api-key-name">{{ item.name }}</span>
              </td>
              <td>
                <div v-if="usageLines(item).length" class="api-key-usage-cell">
                  <span
                    v-for="line in usageLines(item)"
                    :key="line.key"
                    class="api-key-usage-line"
                  >
                    {{ line.text }}
                  </span>
                </div>
                <span v-else class="api-key-usage-unlimited">
                  {{ t('integrations.api.apiKeyUsageUnlimited') }}
                </span>
              </td>
              <td>
                <span class="api-key-meta">{{ formatDate(item.last_used_at) }}</span>
              </td>
              <td>
                <time class="api-key-date" :datetime="item.created_at">{{ formatDate(item.created_at) }}</time>
              </td>
            </tr>
          </tbody>
        </table>
        <div v-if="usageHasMore" class="usage-more">
          <t-button size="small" variant="outline" :loading="usageLoading" @click="usageOverview.loadMore()">
            {{ t('common.loadMore') }}
          </t-button>
        </div>
      </div>
    </section>

    <SettingDrawer
      :visible="drawerVisible"
      class="api-key-create-drawer"
      :title="t('platformApiKeys.create')"
      :description="t('platformApiKeys.createDescription')"
      icon="secured"
      width="560px"
      :min-width="480"
      :max-width="920"
      storage-key="setting-drawer:width:platform-api-key-create"
      :close-on-overlay-click="false"
      :confirm-text="t('platformApiKeys.create')"
      :confirm-loading="creating"
      @update:visible="drawerVisible = $event"
      @confirm="createKey"
    >
      <div class="api-key-dialog">
        <div class="api-key-dialog-row">
          <div class="api-key-dialog-row__label">
            <label>{{ t('platformApiKeys.name') }}</label>
          </div>
          <t-input v-model="form.name" :placeholder="t('platformApiKeys.namePlaceholder')" />
        </div>

        <div class="api-key-dialog-row">
          <div class="api-key-dialog-row__label">
            <label>{{ t('platformApiKeys.capability') }}</label>
          </div>
          <p class="scope-hint">{{ t('platformApiKeys.capabilityHint') }}</p>
          <div class="api-key-capability-list">
            <div
              v-for="group in PLATFORM_API_KEY_CAPABILITY_GROUPS"
              :key="group.key"
              class="api-key-capability-group"
            >
              <div class="api-key-capability-group__header">
                <span>{{ t(group.labelKey) }}</span>
                <t-button
                  size="small"
                  variant="text"
                  @click="toggleGroup(group.capabilities.map(item => item.value))"
                >
                  {{
                    groupSelected(group.capabilities.map(item => item.value))
                      ? t('integrations.api.apiKeyCapabilityClearGroup')
                      : t('integrations.api.apiKeyCapabilitySelectGroup')
                  }}
                </t-button>
              </div>
              <div class="api-key-capability-group__items">
                <div
                  v-for="item in group.capabilities"
                  :key="item.value"
                  class="api-key-capability-item"
                >
                  <t-checkbox v-model="selected[item.value]">{{ t(item.labelKey) }}</t-checkbox>
                  <p class="scope-hint">{{ t(item.hintKey) }}</p>
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>
    </SettingDrawer>

    <t-dialog
      v-model:visible="tokenVisible"
      :header="t('platformApiKeys.createdTitle')"
      :confirm-btn="{ content: t('platformApiKeys.copy'), theme: 'primary' }"
      :cancel-btn="null"
      :close-on-overlay-click="false"
      @confirm="copyToken"
    >
      <p>{{ t('platformApiKeys.createdDescription') }}</p>
      <t-textarea :value="createdToken" readonly autosize />
    </t-dialog>
  </div>
</template>

<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { MessagePlugin } from 'tdesign-vue-next'
import { useI18n } from 'vue-i18n'
import { copyWithToast } from '@/utils/clipboard'
import SettingDrawer from '@/components/settings/SettingDrawer.vue'
import type { TenantAPIKey, TenantAPIKeyCapability } from '@/api/tenant'
import {
  createPlatformAPIKey,
  deletePlatformAPIKey,
  listPlatformAPIKeys,
  listTenantAPIKeyUsage,
  type TenantAPIKeyUsageOverviewItem,
} from '@/api/system'
import {
  PLATFORM_API_KEY_CAPABILITY_GROUPS,
  SYSTEM_API_KEY_CAPABILITIES,
  TENANT_API_KEY_CAPABILITIES,
} from '@/config/apiKeyCapabilities'
import {
  buildAPIKeyUsageLines,
  createRequestSeqGuard,
  createUsageOverviewController,
  type APIKeyUsageLine,
} from '@/views/integrations/apiKeyUsage'

const { t } = useI18n()
const allCapabilities = [...SYSTEM_API_KEY_CAPABILITIES, ...TENANT_API_KEY_CAPABILITIES]
const keys = ref<TenantAPIKey[]>([])
const loading = ref(false)
const usageItems = ref<TenantAPIKeyUsageOverviewItem[]>([])
const usageLoading = ref(false)
const usageError = ref('')
const usageHasMore = ref(false)
const usageCursor = ref(0)
const creating = ref(false)
const drawerVisible = ref(false)
const tokenVisible = ref(false)
const createdToken = ref('')
const form = reactive({ name: '' })
const selected = reactive<Record<TenantAPIKeyCapability, boolean>>(
  allCapabilities.reduce((result, capability) => {
    result[capability] = false
    return result
  }, {} as Record<TenantAPIKeyCapability, boolean>),
)

const VISIBLE_CAPABILITY_CHIP_COUNT = 4
// One overview page holds at most this many rows; more are fetched on demand.
const USAGE_OVERVIEW_PAGE_SIZE = 200

type CapabilityChipView = {
  id: TenantAPIKeyCapability
  label: string
}

function capabilityChipsForKey(key: TenantAPIKey): CapabilityChipView[] {
  const chips: CapabilityChipView[] = []
  for (const group of PLATFORM_API_KEY_CAPABILITY_GROUPS) {
    for (const item of group.capabilities) {
      if (key.capabilities?.includes(item.value)) {
        chips.push({ id: item.value, label: t(item.labelKey) })
      }
    }
  }
  return chips
}

function visibleCapabilityChips(key: TenantAPIKey) {
  return capabilityChipsForKey(key).slice(0, VISIBLE_CAPABILITY_CHIP_COUNT)
}

function hiddenCapabilityCount(key: TenantAPIKey) {
  const total = capabilityChipsForKey(key).length
  return Math.max(0, total - VISIBLE_CAPABILITY_CHIP_COUNT)
}

function capabilityGroupsForKey(key: TenantAPIKey) {
  return PLATFORM_API_KEY_CAPABILITY_GROUPS
    .map(group => {
      const labels = group.capabilities
        .filter(item => key.capabilities?.includes(item.value))
        .map(item => t(item.labelKey))
      if (labels.length === 0) return null
      return { key: group.key, label: t(group.labelKey), labels }
    })
    .filter((group): group is { key: string; label: string; labels: string[] } => group !== null)
}

function formatDate(value?: string) {
  if (!value) return t('platformApiKeys.never')
  const date = new Date(value)
  const pad = (part: number) => String(part).padStart(2, '0')
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}`
}

function resetForm() {
  form.name = ''
  allCapabilities.forEach(capability => { selected[capability] = false })
}

function openCreate() {
  resetForm()
  drawerVisible.value = true
}

function groupSelected(capabilities: TenantAPIKeyCapability[]) {
  return capabilities.every(capability => selected[capability])
}

function toggleGroup(capabilities: TenantAPIKeyCapability[]) {
  const next = !groupSelected(capabilities)
  capabilities.forEach(capability => { selected[capability] = next })
}

async function reload() {
  loading.value = true
  try {
    const response = await listPlatformAPIKeys()
    keys.value = response.data ?? []
  } catch (error: any) {
    MessagePlugin.error(error?.message || t('platformApiKeys.loadFailed'))
  } finally {
    loading.value = false
  }
}

async function createKey() {
  const capabilities = allCapabilities.filter(capability => selected[capability])
  if (!form.name.trim()) {
    MessagePlugin.warning(t('platformApiKeys.nameRequired'))
    return
  }
  if (capabilities.length === 0) {
    MessagePlugin.warning(t('platformApiKeys.capabilityRequired'))
    return
  }
  creating.value = true
  try {
    const response = await createPlatformAPIKey({ name: form.name.trim(), capabilities })
    createdToken.value = response.data?.token ?? ''
    drawerVisible.value = false
    tokenVisible.value = true
    await reload()
  } catch (error: any) {
    MessagePlugin.error(error?.message || t('platformApiKeys.createFailed'))
  } finally {
    creating.value = false
  }
}

async function deleteKey(key: TenantAPIKey) {
  try {
    await deletePlatformAPIKey(key.id)
    MessagePlugin.success(t('platformApiKeys.deleteSuccess'))
    await reload()
  } catch (error: any) {
    MessagePlugin.error(error?.message || t('platformApiKeys.deleteFailed'))
  }
}

async function copyToken() {
  const ok = await copyWithToast(createdToken.value, 'platformApiKeys.copySuccess')
  if (ok) tokenVisible.value = false
}

function usageLines(item: TenantAPIKeyUsageOverviewItem): APIKeyUsageLine[] {
  return buildAPIKeyUsageLines(item, (messageKey, params) => t(messageKey, params))
}

// The overview is paged server-side by keyset cursor (newest id first, each
// continuation resumes below the previous page's next_cursor) because it walks
// every workspace. The controller owns the three table actions so a retry
// re-runs the load that failed: a failed continuation asks for the same cursor
// again instead of collapsing the table back to its first page. The sequence
// guard makes overlapping refreshes safe (only the newest response may write),
// and a failure always leaves a visible error state with a retry instead of an
// empty table that looks like "no keys".
const usageOverview = createUsageOverviewController<TenantAPIKeyUsageOverviewItem>({
  guard: createRequestSeqGuard(),
  pageSize: USAGE_OVERVIEW_PAGE_SIZE,
  currentRows: () => usageItems.value,
  currentCursor: () => usageCursor.value,
  request: async ({ limit, after }) => {
    const response = await listTenantAPIKeyUsage({ limit, after })
    if (response?.success === false) {
      return { success: false, message: response.message }
    }
    return {
      success: true,
      rows: response.data ?? [],
      hasMore: Boolean(response.has_more),
      cursor: response.next_cursor ?? 0,
    }
  },
  apply: ({ rows, hasMore, cursor }) => {
    usageItems.value = rows
    usageHasMore.value = hasMore
    usageCursor.value = cursor
  },
  setError: (message) => {
    usageError.value = message
  },
  setLoading: (loading) => {
    usageLoading.value = loading
  },
  fallbackError: t('platformApiKeys.usageOverviewLoadFailed'),
})

onMounted(() => {
  reload()
  void usageOverview.refresh()
})
</script>

<style lang="less" scoped>
@import (reference) '@/components/css/settings-section.less';
@import (reference) '@/components/css/settings-table.less';

.platform-api-keys {
  .settings-list-page();
}

.section-header {
  .settings-section-header();
  flex-shrink: 0;
  margin-bottom: 12px;
  padding-right: 32px;
}

.section-header__top {
  flex-wrap: wrap;
  margin-bottom: 8px;
}

.section-header__titlewrap {
  display: flex;
  align-items: center;
  gap: 6px;

  h2 { margin: 0; }
}

.hint-trigger {
  .settings-title-help();
}

.security-hint {
  max-width: min(320px, calc(100vw - 64px));
  padding: 4px;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
  line-height: 20px;
}

.header-action.t-button {
  .settings-list-action();
}

.keys-section {
  .settings-data-table();
  min-height: 0;
  overflow: auto;
  margin: 4px 0 32px;
}

.usage-section {
  .settings-data-table();
  min-height: 0;
  overflow: auto;
  margin: 4px 0 32px;
}

.usage-section__header {
  margin-bottom: 12px;
}

.keys-state {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  min-height: 120px;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-md);
}

.keys-state--empty {
  flex-direction: column;
  gap: 12px;
}

.keys-state--error {
  flex-direction: column;
  gap: 12px;
  color: var(--td-error-color);
}

.usage-error {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 8px 0;
  color: var(--td-error-color);
  font-size: var(--app-text-sm);
}

.usage-more {
  display: flex;
  justify-content: center;
  padding: 12px 0;
}

.api-key-table-wrap {
  width: 100%;
}

.api-key-table {
  width: 100%;
  min-width: 760px;
  border-collapse: collapse;
  table-layout: fixed;
}

.api-key-table th,
.api-key-table td {
  padding: 12px 24px;
  border-bottom: 1px solid var(--td-component-stroke);
  text-align: left;
  vertical-align: middle;
}

.api-key-table th {
  background: var(--td-bg-color-secondarycontainer);
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-md);
  font-weight: 500;
  line-height: 22px;
}

.api-key-table td {
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-md);
  line-height: 1.45;
}

.api-key-table th:nth-child(1),
.api-key-table td:nth-child(1) {
  width: 11%;
}

.api-key-table th:nth-child(2),
.api-key-table td:nth-child(2) {
  width: 17%;
}

.api-key-table th:nth-child(3),
.api-key-table td:nth-child(3) {
  width: auto;
}

.api-key-table th:nth-child(4),
.api-key-table td:nth-child(4) {
  width: 80px;
}

.api-key-table th:nth-child(5),
.api-key-table td:nth-child(5) {
  width: 128px;
}

.api-key-table th:nth-child(6),
.api-key-table td:nth-child(6) {
  width: 52px;
}

.usage-table th:nth-child(1),
.usage-table td:nth-child(1) {
  width: 16%;
}

.usage-table th:nth-child(2),
.usage-table td:nth-child(2) {
  width: 18%;
}

.usage-table th:nth-child(3),
.usage-table td:nth-child(3) {
  width: auto;
}

.usage-table th:nth-child(4),
.usage-table td:nth-child(4) {
  width: 100px;
}

.usage-table th:nth-child(5),
.usage-table td:nth-child(5) {
  width: 140px;
}

.api-key-usage-cell {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.api-key-usage-line {
  display: block;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
  line-height: 1.4;
}

.api-key-usage-unlimited {
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-sm);
}

.api-key-table__capability-cell {
  vertical-align: middle;
}

.api-key-capability-inline {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 5px;
}

.api-key-capability-chip--more {
  border: 1px dashed color-mix(in srgb, var(--td-success-color) 35%, transparent);
  background: transparent;
  cursor: pointer;
}

.api-key-capability-popup {
  width: 320px;
  max-width: min(360px, 88vw);
  max-height: 360px;
  overflow: auto;
  padding: 12px 14px;
}

.api-key-capability-popup__title {
  margin-bottom: 10px;
  color: var(--td-text-color-primary);
  font-size: var(--app-text-md);
  font-weight: 600;
  line-height: 1.4;
}

.api-key-table tbody tr:hover {
  background: var(--td-bg-color-container-hover);
}

.api-key-table tbody tr:last-child td {
  border-bottom: none;
}

.api-key-table__actions-heading {
  text-align: right !important;
}

.api-key-table__actions {
  display: flex;
  align-items: center;
  justify-content: flex-end;
}

.api-key-capability-block + .api-key-capability-block {
  margin-top: 10px;
  padding-top: 10px;
  border-top: 1px dashed var(--td-component-stroke);
}

.api-key-capability-block__title {
  margin-bottom: 6px;
  color: var(--td-text-color-primary);
  font-size: var(--app-text-sm);
  font-weight: 600;
  line-height: 1.4;
}

.api-key-capability-block__chips {
  display: flex;
  flex-wrap: wrap;
  gap: 5px;
}

.api-key-capability-chip {
  display: inline-flex;
  align-items: center;
  height: 22px;
  padding: 0 8px;
  border-radius: var(--app-radius-sm);
  background: color-mix(in srgb, var(--td-success-color) 10%, var(--td-bg-color-container));
  color: var(--td-success-color);
  font-size: var(--app-text-sm);
  font-weight: 500;
  line-height: 20px;
  white-space: nowrap;
}

.api-key-name {
  display: block;
  min-width: 0;
  color: var(--td-text-color-primary);
  font-size: var(--app-text-md);
  font-weight: 600;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.api-key-fingerprint {
  display: inline-block;
  max-width: 100%;
  color: var(--td-text-color-secondary);
  font-family: var(--app-font-family-mono);
  font-size: var(--app-text-sm);
  line-height: 1.5;
  overflow: hidden;
  text-overflow: ellipsis;
  vertical-align: top;
  white-space: nowrap;
}

.api-key-meta {
  display: block;
  min-width: 0;
  font-size: var(--app-text-sm);
  line-height: 1.4;
  white-space: nowrap;
}

.api-key-date {
  display: block;
  font-family: var(--app-font-family-mono);
  font-size: var(--app-text-sm);
  line-height: 1.4;
  white-space: nowrap;
  color: var(--td-text-color-secondary);
}

.api-key-dialog {
  display: flex;
  flex-direction: column;
  gap: 0;
  padding: 0;
  border-bottom: 1px solid var(--td-component-stroke);
}

.api-key-dialog-row {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 14px 0 16px;
  border-bottom: 1px solid var(--td-component-stroke);
}

.api-key-dialog-row:first-child {
  padding-top: 0;
}

.api-key-dialog-row:last-child {
  border-bottom: none;
}

.api-key-dialog-row__label label {
  display: flex;
  align-items: center;
  gap: 8px;
  color: var(--td-text-color-primary);
  font-size: var(--app-text-base);
  font-weight: 600;
  line-height: 1.45;
}

.api-key-dialog-row__label label::before {
  content: '';
  flex-shrink: 0;
  width: 3px;
  height: 14px;
  border-radius: 2px;
  background: var(--td-brand-color);
}

.api-key-dialog-row :deep(.t-input) {
  border-radius: var(--app-radius-xs);
  background-color: var(--td-bg-color-secondarycontainer);
  border-color: transparent;
  box-shadow: none !important;
}

.api-key-dialog-row :deep(.t-input:hover),
.api-key-dialog-row :deep(.t-input.t-is-focused) {
  border-color: var(--td-component-border);
  background-color: var(--td-bg-color-container);
}

.scope-hint {
  margin: 0;
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-sm);
  line-height: 18px;
}

.api-key-capability-list {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.api-key-capability-group {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px 0 2px;
}

.api-key-capability-group + .api-key-capability-group {
  border-top: 1px solid var(--td-component-stroke);
}

.api-key-capability-group__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  min-height: 24px;
  color: var(--td-text-color-primary);
  font-size: var(--app-text-md);
  font-weight: 600;
}

.api-key-capability-group__items {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.api-key-capability-item .scope-hint {
  margin: 2px 0 0 24px;
}
</style>
