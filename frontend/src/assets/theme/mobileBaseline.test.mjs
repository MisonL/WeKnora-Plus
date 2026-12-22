import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const read = (path) => readFileSync(new URL(path, import.meta.url), 'utf8')

const indexHtml = read('../../../index.html')
const embedHtml = read('../../../embed.html')
const mobileLess = read('./mobile.less')
const themeCss = read('./theme.css')
const mainTs = read('../../main.ts')
const embedMainTs = read('../../embed-main.ts')
const platformShell = read('../../views/platform/index.vue')
const uploadPanel = read('../../components/upload-tasks/UploadTasksPanel.vue')
const settingsShell = read('../../components/SettingsModalShell.vue')
const onboarding = read('../../views/auth/WorkspaceOnboarding.vue')
const assistantPanel = read('../../components/assistant/AssistantPanel.vue')
const chatView = read('../../views/chat/index.vue')

test('the embed entry draws edge to edge so safe-area insets apply', () => {
  assert.match(embedHtml, /name="viewport" content="[^"]*viewport-fit=cover/)
})

test('the platform shell stays inside the browser safe area until stage 2 reworks its overlays', () => {
  // Enabling cover before the shell overlays (settings modal, dialogs,
  // drawers) pad for every inset lets them slide under the notch and home
  // indicator. The embed H5 entry is the surface that opts in.
  const viewportMeta = indexHtml.match(/<meta name="viewport" content="([^"]*)"/)
  assert.ok(viewportMeta, 'the platform entry keeps its viewport meta')
  assert.doesNotMatch(viewportMeta[1], /viewport-fit=cover/)
})

test('the mobile baseline opts out of iOS text inflation', () => {
  assert.match(mobileLess, /-webkit-text-size-adjust:\s*100%;/)
  assert.match(mobileLess, /text-size-adjust:\s*100%;/)
})

test('phone and touch form controls are pinned to 16px so iOS does not zoom on focus', () => {
  assert.match(mobileLess, /@media \(max-width: 640px\),\s*\(pointer: coarse\)/)
  const rule = mobileLess.match(/@media[^{]*\{([\s\S]*?font-size:\s*var\(--app-text-xl\) !important;)/)?.[1] ?? ''
  for (const selector of [
    ':where(input:not([type=\'checkbox\']):not([type=\'radio\']):not([type=\'range\']):not([type=\'color\']):not([type=\'file\']))',
    ':where(textarea)',
    ':where(select)',
    ':where(.t-input__inner)',
    ':where(.t-textarea__inner)',
  ]) {
    assert.ok(rule.includes(selector), `missing low-specificity selector: ${selector}`)
  }
  // The wiki title editor opts out: it is a display-sized field, not a form control.
  assert.match(mobileLess, /\.wiki-edit-field--title\s+\.t-input__inner\s*\{[^}]*font-size:\s*var\(--app-text-4xl\)\s*!important;/)
})

test('the 16px threshold the baseline relies on is what the token actually resolves to', () => {
  // The rules above pin text controls to var(--app-text-xl) because iOS
  // zooms the page when a focused control is smaller than 16px. That only
  // holds while the token is at least 16px, so bind the guarantee to it.
  const px = (name) => Number(themeCss.match(new RegExp(`${name}:\\s*(\\d+(?:\\.\\d+)?)px`))?.[1] ?? 0)
  assert.ok(px('--app-text-xl') >= 16, `--app-text-xl must stay >= 16px, got ${px('--app-text-xl')}px`)
  assert.ok(px('--app-text-4xl') >= 16, `the display-size exception must stay above 16px, got ${px('--app-text-4xl')}px`)
})

test('both entries load the mobile baseline after the base theme so it wins the cascade', () => {
  assert.match(mainTs, /import ["']@\/assets\/theme\/mobile\.less["'];?/)
  assert.match(embedMainTs, /import ["']@\/assets\/theme\/mobile\.less["'];?/)
  const mainMobile = mainTs.indexOf('@/assets/theme/mobile.less')
  const mainOverrides = mainTs.indexOf('@/assets/theme/tdesign-overrides.less')
  assert.ok(mainOverrides !== -1 && mainMobile > mainOverrides, 'mobile.less must follow tdesign-overrides.less')
  const embedMobile = embedMainTs.indexOf('@/assets/theme/mobile.less')
  const embedTheme = embedMainTs.indexOf('@/assets/theme/theme.css')
  assert.ok(embedTheme !== -1 && embedMobile > embedTheme, 'mobile.less must follow theme.css')
})

test('the platform shell gives up the keyboard height and keeps safe areas without double-counting', () => {
  assert.match(platformShell, /'--app-keyboard-inset':\s*`\$\{keyboardInset\}px`/)
  assert.match(platformShell, /height:\s*calc\(100% - var\(--app-keyboard-inset, 0px\)\);/)
  assert.match(platformShell, /padding-top:\s*env\(safe-area-inset-top, 0px\);/)
  assert.match(platformShell, /padding-right:\s*env\(safe-area-inset-right, 0px\);/)
  assert.match(platformShell, /padding-left:\s*env\(safe-area-inset-left, 0px\);/)
  assert.match(platformShell, /padding-bottom:\s*max\(0px,\s*calc\(env\(safe-area-inset-bottom, 0px\) - var\(--app-keyboard-inset, 0px\)\)\);/)
})

test('full-height overlays fall back from vh to dvh so the address bar cannot clip them', () => {
  assert.match(settingsShell, /max-height:\s*calc\(100vh - 40px\);[\s\S]{0,120}?max-height:\s*calc\(100dvh - 40px\);/)
  assert.match(onboarding, /min-height:\s*100vh;[\s\S]{0,120}?min-height:\s*100dvh;/)
})

test('the floating assistant panel keeps its bottom safe area and subtracts it from the height', () => {
  assert.match(assistantPanel, /bottom:\s*max\(12px,\s*env\(safe-area-inset-bottom, 0px\)\);/)
  assert.match(assistantPanel, /height:\s*min\(720px,\s*calc\(100% - 24px - env\(safe-area-inset-bottom, 0px\)\)\);/)
})

test('the shell chat composer subtracts the keyboard inset instead of stacking the safe area', () => {
  assert.match(
    chatView,
    /padding:\s*16px 0 max\(8px,\s*calc\(env\(safe-area-inset-bottom, 0px\) - var\(--app-keyboard-inset, 0px\)\)\);/,
  )
})

test('the upload task panel keeps its bottom safe area at the phone breakpoint', () => {
  assert.match(uploadPanel, /@media \(max-width: 640px\)\s*\{[\s\S]*?bottom:\s*max\(var\(--app-space-4\), env\(safe-area-inset-bottom, 0px\)\);/)
  assert.match(uploadPanel, /max-height:\s*calc\(100vh - var\(--app-space-10\) \* 2\);\s*\n\s*max-height:\s*calc\(100dvh - var\(--app-space-10\) \* 2\);/)
})
