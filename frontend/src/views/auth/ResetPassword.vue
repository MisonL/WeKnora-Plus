<template>
  <div class="reset-layout">
    <div class="reset-card">
      <h2 class="reset-title">{{ $t('auth.resetTitle') }}</h2>
      <p class="reset-hint">{{ $t('auth.resetHint') }}</p>

      <t-alert v-if="!token" theme="error" :message="$t('auth.resetInvalidLink')" class="reset-alert" />

      <t-form v-else :data="form" :rules="rules" label-align="top" layout="vertical" @submit="handleSubmit">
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

      <router-link class="reset-back" to="/login">{{ $t('auth.backToLogin') }}</router-link>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { MessagePlugin } from 'tdesign-vue-next'
import { useI18n } from 'vue-i18n'
import { getAuthConfig, resetPassword } from '@/api/auth'
import { newPasswordRules } from '@/utils/passwordPolicy'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()

const token = computed(() => {
  const raw = route.query.token
  return typeof raw === 'string' ? raw : ''
})

const form = reactive({ password: '', confirmPassword: '' })
const loading = ref(false)
const error = ref('')
const complexPasswordEnabled = ref(false)

onMounted(async () => {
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

const handleSubmit = async () => {
  if (loading.value || !token.value) return
  loading.value = true
  error.value = ''
  try {
    const result = await resetPassword(token.value, form.password)
    if (!result.success) {
      // Server messages are user-safe (invalid link / policy detail).
      error.value = result.message || t('auth.resetFailed')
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
.reset-layout {
  display: flex;
  min-height: 100vh;
  align-items: center;
  justify-content: center;
  padding: 24px;
  background: linear-gradient(225deg, #022c22 0%, #064e3b 15%, #065f46 25%, #047857 38%, #059669 50%, #07c05f 65%, #10b981 78%, #34d399 90%, #6ee7b7 100%);
}

.reset-card {
  width: 100%;
  max-width: 420px;
  padding: 36px 32px 28px;
  border-radius: var(--app-radius-xl);
  background: var(--td-bg-color-container);
  box-shadow: 0 24px 60px rgb(2 44 34 / 35%);
}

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

.reset-back {
  display: inline-block;
  margin-top: 20px;
  font-size: var(--app-text-base);
  color: var(--td-brand-color);
  text-decoration: none;
}

.reset-back:hover {
  text-decoration: underline;
}
</style>
