<template>
  <div class="storage-credentials">
    <header class="section-header">
      <div class="section-header__top">
        <div class="section-header__titlewrap">
          <h2>{{ t('storageCredentials.title') }}</h2>
        </div>
        <t-button
          size="small"
          variant="outline"
          class="header-action"
          :loading="loading"
          @click="reload"
        >
          <template #icon><t-icon name="refresh" /></template>
          {{ t('common.refresh') }}
        </t-button>
      </div>
      <p class="section-description">{{ t('storageCredentials.description') }}</p>
    </header>

    <div v-if="loading && !diagnostics" class="sc-state" aria-live="polite">
      <t-loading size="small" />
      <span>{{ t('common.loading') }}</span>
    </div>
    <div v-else-if="error && !diagnostics" class="sc-state sc-state--error" role="alert">
      <span>{{ error }}</span>
      <t-button size="small" variant="outline" @click="reload">{{ t('common.retry') }}</t-button>
    </div>
    <template v-else-if="diagnostics">
      <div v-if="error" class="sc-error-bar" role="alert">
        <span>{{ error }}</span>
        <t-button size="small" variant="text" @click="reload">{{ t('common.retry') }}</t-button>
      </div>
      <section class="sc-section" :aria-label="t('storageCredentials.summaryTitle')">
        <h3 class="sc-section__title">{{ t('storageCredentials.summaryTitle') }}</h3>
        <dl class="sc-grid">
          <div class="sc-item">
            <dt>{{ t('storageCredentials.fields.authType') }}</dt>
            <dd>{{ authTypeLabel }}</dd>
          </div>
          <div class="sc-item">
            <dt>{{ t('storageCredentials.fields.credentialMode') }}</dt>
            <dd>{{ credentialModeLabel }}</dd>
          </div>
          <div class="sc-item">
            <dt>{{ t('storageCredentials.fields.roleConfigured') }}</dt>
            <dd :class="diagnostics.configured ? 'sc-ok' : 'sc-muted'">
              {{ diagnostics.configured ? t('storageCredentials.configured') : t('storageCredentials.notConfigured') }}
            </dd>
          </div>
          <div class="sc-item">
            <dt>{{ t('storageCredentials.fields.credentialLifetime') }}</dt>
            <dd :class="{ 'sc-muted': expirationParts === null }">{{ lifetimeText }}</dd>
          </div>
          <div class="sc-item">
            <dt>{{ t('storageCredentials.fields.refreshSuccess') }}</dt>
            <dd>{{ diagnostics.refresh_success_total }}</dd>
          </div>
          <div class="sc-item">
            <dt>{{ t('storageCredentials.fields.refreshFailure') }}</dt>
            <dd :class="diagnostics.refresh_failure_total > 0 ? 'sc-danger' : ''">
              {{ diagnostics.refresh_failure_total }}
            </dd>
          </div>
          <div class="sc-item">
            <dt>{{ t('storageCredentials.fields.lastSuccess') }}</dt>
            <dd>
              <template v-if="diagnostics.last_success_age_s >= 0">
                {{ durationText(diagnostics.last_success_age_s) }}
                <span class="sc-sub">{{ formatUnix(diagnostics.last_success_unix) }}</span>
              </template>
              <span v-else class="sc-muted">{{ t('storageCredentials.never') }}</span>
            </dd>
          </div>
          <div class="sc-item">
            <dt>{{ t('storageCredentials.fields.lastFailure') }}</dt>
            <dd>
              <template v-if="diagnostics.last_failure_age_s >= 0">
                {{ durationText(diagnostics.last_failure_age_s) }}
                <span class="sc-sub">{{ formatUnix(diagnostics.last_failure_unix) }}</span>
              </template>
              <span v-else class="sc-muted">{{ t('storageCredentials.never') }}</span>
            </dd>
          </div>
          <div class="sc-item">
            <dt>{{ t('storageCredentials.fields.lastErrorCode') }}</dt>
            <dd :class="diagnostics.last_error_code ? 'sc-danger' : 'sc-muted'">
              {{ diagnostics.last_error_code || t('storageCredentials.none') }}
            </dd>
          </div>
          <div class="sc-item">
            <dt>{{ t('storageCredentials.fields.lastLatency') }}</dt>
            <dd :class="{ 'sc-muted': !hasRefreshes }">
              {{ hasRefreshes ? `${diagnostics.last_latency_ms} ms` : t('storageCredentials.none') }}
            </dd>
          </div>
          <div class="sc-item">
            <dt>{{ t('storageCredentials.fields.processStarted') }}</dt>
            <dd>{{ formatUnix(diagnostics.process_started_unix) }}</dd>
          </div>
        </dl>
      </section>
      <p class="sc-footnote">{{ t('storageCredentials.notConfiguredHint') }}</p>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'

import { getSTSDiagnostics, type STSDiagnosticsData } from '@/api/system'
import {
  authTypeKey,
  credentialModeKey,
  durationParts,
  enumDisplayLabel,
  type DurationPart,
} from './storageCredentialDiagnostics'

const { t, te } = useI18n()

const loading = ref(false)
const error = ref('')
const diagnostics = ref<STSDiagnosticsData | null>(null)

const authTypeLabel = computed(() => {
  const raw = diagnostics.value?.auth_type
  const key = authTypeKey(raw)
  return enumDisplayLabel(raw, key, `storageCredentials.authTypes.${key}`, { te, t })
})

const credentialModeLabel = computed(() => {
  const raw = diagnostics.value?.credential_mode
  const key = credentialModeKey(raw)
  return enumDisplayLabel(raw, key, `storageCredentials.modes.${key}`, { te, t })
})

// Zero means no provider currently holds a credential, which is distinct from
// "expires in zero seconds" — the template renders it as its own message.
const expirationParts = computed<DurationPart[] | null>(() => {
  const seconds = diagnostics.value?.credential_expires_in_s ?? 0
  return seconds > 0 ? durationParts(seconds) : null
})

const lifetimeText = computed(() => (
  expirationParts.value ? durationText(expirationParts.value) : t('storageCredentials.noCachedCredential')
))

const hasRefreshes = computed(() => {
  const value = diagnostics.value
  if (!value) return false
  return value.refresh_success_total + value.refresh_failure_total > 0
})

function durationText(seconds: number | DurationPart[]): string {
  const parts = Array.isArray(seconds) ? seconds : durationParts(seconds)
  return parts
    .map((part) => t(`storageCredentials.units.${part.unit}`, { n: part.value }))
    .join(' ')
}

function formatUnix(unixSeconds: number): string {
  if (!Number.isFinite(unixSeconds) || unixSeconds <= 0) return t('storageCredentials.none')
  const date = new Date(unixSeconds * 1000)
  if (Number.isNaN(date.getTime())) return t('storageCredentials.none')
  const pad = (value: number) => String(value).padStart(2, '0')
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} `
    + `${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`
}

async function reload() {
  loading.value = true
  error.value = ''
  try {
    const response = await getSTSDiagnostics()
    if (!response?.data) {
      throw new Error(t('storageCredentials.loadFailed'))
    }
    diagnostics.value = response.data
  } catch (err: any) {
    error.value = err?.message || t('storageCredentials.loadFailed')
  } finally {
    loading.value = false
  }
}

onMounted(reload)
</script>

<style lang="less" scoped>
@import (reference) '@/components/css/settings-section.less';
@import (reference) '@/components/css/settings-table.less';

.storage-credentials {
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

.header-action.t-button {
  .settings-list-action();
}

.sc-state {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  min-height: 120px;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-md);
}

.sc-state--error {
  flex-direction: column;
  gap: 12px;
  color: var(--td-error-color);
}

.sc-error-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 12px;
  padding: 8px 12px;
  border: 1px solid var(--td-error-color);
  border-radius: var(--app-radius-s);
  color: var(--td-error-color);
  font-size: var(--app-text-sm);
}

.sc-section {
  .settings-data-table();
  margin: 4px 0 16px;
  padding: 20px 24px;
}

.sc-section__title {
  margin: 0 0 16px;
  color: var(--td-text-color-primary);
  font-size: var(--app-text-lg);
  font-weight: 600;
  line-height: 1.4;
}

.sc-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(260px, 1fr));
  gap: 16px 24px;
  margin: 0;
}

.sc-item {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;

  dt {
    color: var(--td-text-color-secondary);
    font-size: var(--app-text-sm);
    line-height: 1.4;
  }

  dd {
    margin: 0;
    color: var(--td-text-color-primary);
    font-size: var(--app-text-md);
    line-height: 1.5;
    word-break: break-word;
  }
}

.sc-sub {
  display: block;
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-sm);
}

.sc-muted {
  color: var(--td-text-color-placeholder) !important;
}

.sc-ok {
  color: var(--td-success-color) !important;
}

.sc-danger {
  color: var(--td-error-color) !important;
}

.sc-footnote {
  margin: 0 0 32px;
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-sm);
  line-height: 1.5;
}
</style>
