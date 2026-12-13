<template>
  <ResetLayout>
    <h2 class="reset-title">{{ $t('auth.emailVerificationTitle') }}</h2>

    <t-alert v-if="!token" theme="error" :message="$t('auth.emailVerificationMissing')" class="reset-alert" />

    <template v-else>
      <p v-if="verifying" class="reset-hint">{{ $t('auth.emailVerificationChecking') }}</p>
      <t-alert v-else-if="error" theme="error" :message="error" class="reset-alert" />
      <template v-else>
        <p class="reset-hint">{{ $t('auth.emailVerificationSuccess') }}</p>
        <t-button theme="primary" size="large" block class="reset-submit" @click="router.replace('/login')">
          {{ $t('auth.backToLogin') }}
        </t-button>
      </template>
    </template>
  </ResetLayout>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { verifyEmail } from '@/api/auth'
import ResetLayout from './ResetLayout.vue'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()

// The token is read once, then removed from the address bar so it does not
// linger in browser history or get copied out of a shared screen.
const token = ref(typeof route.query.token === 'string' ? route.query.token : '')
const verifying = ref(true)
const error = ref('')

onMounted(async () => {
  if (route.query.token) {
    void router.replace({ path: route.path, query: {} })
  }
  if (!token.value) {
    verifying.value = false
    return
  }
  const result = await verifyEmail(token.value)
  if (!result.success) {
    error.value =
      result.status === 400
        ? t('auth.emailVerificationInvalid')
        : result.message || t('auth.emailVerificationFailed')
  }
  verifying.value = false
})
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
