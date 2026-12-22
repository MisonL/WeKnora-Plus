import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'

// The tab layout lives inside the SFC (it decides which rows each tab
// renders), so the constant is read out of the source instead of mounting
// the panel — same approach as settingsNavigation.test.ts.
const source = readFileSync(new URL('./SystemSettings.vue', import.meta.url), 'utf8')
const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)![1]!
const ast = ts.createSourceFile('SystemSettings.ts', script, ts.ScriptTarget.Latest, true)
const declaration = ast.statements.find((statement) =>
  ts.isVariableStatement(statement) && statement.declarationList.declarations.some(
    (declaration) => ts.isIdentifier(declaration.name) && declaration.name.text === 'SETTINGS_SECTION_KEYS',
  ),
)
assert.ok(declaration, 'SystemSettings must define SETTINGS_SECTION_KEYS')
const compiled = ts.transpileModule(declaration.getText(ast), {
  compilerOptions: { target: ts.ScriptTarget.ES2022 },
}).outputText

const sectionKeys = runInNewContext(
  `${compiled}\nSETTINGS_SECTION_KEYS`,
  {},
) as Record<string, readonly string[]>

test('the registration tab owns the email-domain allowlist and the verification switch', () => {
  assert.ok(sectionKeys.access.includes('auth.allowed_email_domains'))
  assert.ok(sectionKeys.access.includes('auth.require_email_verification'))
  assert.ok(sectionKeys.access.includes('auth.new_device_verification'))
})

test('a setting key belongs to exactly one system settings tab', () => {
  const owner = new Map<string, string>()
  const duplicates: string[] = []
  for (const [section, keys] of Object.entries(sectionKeys)) {
    for (const key of keys) {
      const previous = owner.get(key)
      if (previous) duplicates.push(`${key} in ${previous} and ${section}`)
      else owner.set(key, section)
    }
  }
  assert.deepEqual(duplicates, [])
})
