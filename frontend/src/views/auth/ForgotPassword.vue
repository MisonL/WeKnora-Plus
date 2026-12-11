<template>
  <ResetLayout>
    <h2 class="reset-title">{{ $t('auth.forgotTitle') }}</h2>
    <p class="reset-hint">{{ $t('auth.forgotHint') }}</p>

    <t-alert v-if="!submitted && !mailEnabled" theme="warning" :message="$t('auth.forgotMailDisabled')"
      class="reset-alert" />

    <t-form v-if="!submitted" ref="formRef" :data="form" :rules="rules" label-align="top" layout="vertical"
      @submit="handleSubmit">
      <t-form-item :label="$t('auth.email')" name="email">
        <t-input v-model="form.email" type="email" autocomplete="email" size="large"
          :placeholder="$t('auth.emailPlaceholder')" :disabled="loading" />
      </t-form-item>
      <t-alert v-if="error" theme="error" :message="error" class="reset-alert" />
      <t-button type="submit" theme="primary" size="large" block :loading="loading" class="reset-submit">
        {{ $t('auth.sendResetLink') }}
      </t-button>
    </t-form>

    <template v-else>
      <t-alert v-if="mailEnabled" theme="success" :message="$t('auth.forgotSent')" class="reset-alert" />
      <t-alert v-else theme="warning" :message="$t('auth.forgotMailDisabled')" class="reset-alert" />
      <p class="reset-hint">{{ $t('auth.forgotSentHint') }}</p>
      <t-button variant="text" class="reset-resend" @click="restart">{{ $t('auth.forgotResend') }}</t-button>
    </template>
  </ResetLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { getAuthConfig, requestPasswordReset } from '@/api/auth'
import ResetLayout from './ResetLayout.vue'

const { t } = useI18n()

const formRef = ref()
const form = reactive({ email: '' })
const loading = ref(false)
const submitted = ref(false)
const error = ref('')
// Optimistic default: an unreadable config must not turn a working
// deployment into a warning banner.
const mailEnabled = ref(true)

onMounted(async () => {
  const config = await getAuthConfig()
  mailEnabled.value = config.mail_enabled !== false
})

const rules = computed(() => ({
  email: [
    { required: true, message: t('auth.emailRequired'), type: 'error' },
    { email: true, message: t('auth.emailInvalid'), type: 'error' },
  ],
}))

// TDesign's form emits @submit after validation but runs the handler even
// when validation failed (validate() resolves with the error map), so the
// result must be checked here — same pattern as Login.vue.
const handleSubmit = async () => {
  if (loading.value) return
  const valid = await formRef.value?.validate()
  if (valid !== true) return
  loading.value = true
  error.value = ''
  try {
    await requestPasswordReset(form.email.trim())
    submitted.value = true
  } catch (e: any) {
    error.value = e?.status === 429 ? t('auth.tooManyRequests') : e?.message || t('auth.resetFailed')
  } finally {
    loading.value = false
  }
}

const restart = () => {
  submitted.value = false
  error.value = ''
  form.email = ''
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

.reset-resend {
  margin-top: 4px;
}
</style>
