<template>
  <ResetLayout>
    <h2 class="reset-title">{{ $t('auth.resetTitle') }}</h2>
    <p class="reset-hint">{{ $t('auth.resetHint') }}</p>

    <t-alert v-if="!token" theme="error" :message="$t('auth.resetInvalidLink')" class="reset-alert" />

    <t-form v-else ref="formRef" :data="form" :rules="rules" label-align="top" layout="vertical"
      @submit="handleSubmit">
      <t-form-item :label="$t('auth.password')" name="password">
        <t-input v-model="form.password" type="password" autocomplete="new-password" size="large"
          :placeholder="$t('auth.passwordPlaceholder')" :disabled="loading" />
      </t-form-item>
      <t-form-item :label="$t('auth.confirmPassword')" name="confirmPassword">
        <t-input v-model="form.confirmPassword" type="password" autocomplete="new-password" size="large"
          :placeholder="$t('auth.confirmPasswordPlaceholder')" :disabled="loading" />
      </t-form-item>
      <t-alert v-if="error" theme="error" :message="error" class="reset-alert" />
      <t-button type="submit" theme="primary" size="large" block :loading="loading" class="reset-submit">
        {{ $t('auth.resetSubmit') }}
      </t-button>
    </t-form>
  </ResetLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { MessagePlugin } from 'tdesign-vue-next'
import { useI18n } from 'vue-i18n'
import { getAuthConfig, resetPassword } from '@/api/auth'
import { newPasswordRules } from '@/utils/passwordPolicy'
import ResetLayout from './ResetLayout.vue'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()

// The token is read once, then removed from the address bar so it does not
// linger in browser history or get copied out of a shared screen. The
// nginx location for this route also sends `Referrer-Policy: no-referrer`.
const token = ref(typeof route.query.token === 'string' ? route.query.token : '')

const formRef = ref()
const form = reactive({ password: '', confirmPassword: '' })
const loading = ref(false)
const error = ref('')
const complexPasswordEnabled = ref(false)

onMounted(async () => {
  if (route.query.token) {
    void router.replace({ path: route.path, query: {} })
  }
  // Client-side rules should match the server's current policy; a stale
  // default would either over-restrict or bounce on submit.
  try {
    const config = await getAuthConfig()
    complexPasswordEnabled.value = Boolean((config as any)?.complex_password_enabled)
  } catch {
    complexPasswordEnabled.value = false
  }
})

const rules = computed(() => ({
  password: newPasswordRules(t, complexPasswordEnabled.value),
  confirmPassword: [
    { required: true, message: t('auth.confirmPasswordRequired'), type: 'error' },
    {
      validator: (val: string) => val === form.password,
      message: t('auth.passwordMismatch'),
      type: 'error',
    },
  ],
}))

// TDesign's form emits @submit after validation but runs the handler even
// when validation failed (validate() resolves with the error map), so the
// result must be checked here — same pattern as Login.vue.
const handleSubmit = async () => {
  if (loading.value || !token.value) return
  const valid = await formRef.value?.validate()
  if (valid !== true) return
  loading.value = true
  error.value = ''
  try {
    const result = await resetPassword(token.value, form.password)
    if (!result.success) {
      // Server messages are English; map the known error classes before
      // falling back to the server text for genuinely unexpected cases.
      error.value =
        result.details === 'password_policy'
          ? t('auth.passwordPolicyError')
          : result.status === 429
            ? t('auth.tooManyRequests')
            : result.status === 400
              ? t('auth.resetInvalidLink')
              : result.message || t('auth.resetFailed')
      return
    }
    MessagePlugin.success(t('auth.resetSuccess'))
    router.replace('/login')
  } finally {
    loading.value = false
  }
}
</script>

<style scoped>
.reset-title {
  margin: 0 0 8px;
  font-size: var(--app-text-4xl);
  font-weight: 600;
  color: var(--td-text-color-primary);
}

.reset-hint {
  margin: 0 0 24px;
  font-size: var(--app-text-base);
  line-height: 1.6;
  color: var(--td-text-color-secondary);
}

.reset-submit {
  margin-top: 8px;
}

.reset-alert {
  margin-bottom: 16px;
}
</style>
