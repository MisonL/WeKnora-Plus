<template>
  <div class="reset-layout">
    <div class="reset-card">
      <slot />
      <router-link class="reset-back" to="/login">{{ $t('auth.backToLogin') }}</router-link>
    </div>
  </div>
</template>

<script setup lang="ts">
// Shared shell for the self-service password pages: one gradient backdrop,
// one card, one back link — and one dark-mode override, so the two pages
// cannot drift apart.
</script>

<style scoped>
.reset-layout {
  display: flex;
  min-height: 100vh;
  min-height: 100dvh;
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

.reset-back {
  display: inline-flex;
  min-height: 44px;
  align-items: center;
  margin-top: 12px;
  font-size: var(--app-text-base);
  color: var(--td-brand-color);
  text-decoration: none;
}

.reset-back:hover {
  text-decoration: underline;
}
</style>

<style lang="less">
html[theme-mode="dark"] {
  .reset-layout {
    background: linear-gradient(225deg, #011a14 0%, #032e22 15%, #043a2c 25%, #05503d 38%, #046647 50%, #038a56 65%, #049b60 78%, #06a06a 90%, #07b074 100%);
  }
}
</style>
