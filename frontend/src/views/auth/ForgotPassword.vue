<template>
  <div class="reset-layout">
    <div class="reset-card">
      <h2 class="reset-title">{{ $t('auth.forgotTitle') }}</h2>
      <p class="reset-hint">{{ $t('auth.forgotHint') }}</p>

      <t-form v-if="!submitted" :data="form" :rules="rules" label-align="top" layout="vertical"
        @submit="handleSubmit">
        <t-form-item :label="$t('auth.email')" name="email">
          <t-input v-model="form.email" type="text" autocomplete="email" size="large"
            :placeholder="$t('auth.emailPlaceholder')" :disabled="loading" />
        </t-form-item>
        <t-button type="submit" theme="primary" size="large" block :loading="loading" class="reset-submit">
          {{ $t('auth.sendResetLink') }}
        </t-button>
      </t-form>

      <t-alert v-else theme="success" :message="$t('auth.forgotSent')" class="reset-alert" />

      <router-link class="reset-back" to="/login">{{ $t('auth.backToLogin') }}</router-link>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { requestPasswordReset } from '@/api/auth'

const { t } = useI18n()

const form = reactive({ email: '' })
const loading = ref(false)
const submitted = ref(false)

const rules = computed(() => ({
  email: [
    { required: true, message: t('auth.emailRequired'), type: 'error' },
    { email: true, message: t('auth.emailInvalid'), type: 'error' },
  ],
}))

// The response is the same whether or not the address exists; the panel
// switches to the confirmation state unconditionally.
const handleSubmit = async () => {
  if (loading.value) return
  loading.value = true
  try {
    await requestPasswordReset(form.email.trim())
  } finally {
    loading.value = false
    submitted.value = true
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
