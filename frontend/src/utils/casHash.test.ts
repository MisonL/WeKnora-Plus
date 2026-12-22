import { test } from 'node:test'
import assert from 'node:assert/strict'
import { extractCASJWTFromHash, stripHash } from './casHash.ts'

test('extracts the ticket from the fragment', () => {
  assert.equal(extractCASJWTFromHash('#cas_jwt=eyJhbGci.eyJzdWIi.c2lnbg'), 'eyJhbGci.eyJzdWIi.c2lnbg')
})

test('tolerates a fragment without the leading #', () => {
  assert.equal(extractCASJWTFromHash('cas_jwt=abc.def.ghi'), 'abc.def.ghi')
})

test('ignores unrelated fragments', () => {
  assert.equal(extractCASJWTFromHash('#section-2'), '')
  assert.equal(extractCASJWTFromHash('#cas_jwt='), '')
  assert.equal(extractCASJWTFromHash(''), '')
})

test('picks the ticket out of a multi-parameter fragment', () => {
  assert.equal(extractCASJWTFromHash('#from=oa&cas_jwt=tok.en.value&x=1'), 'tok.en.value')
})

test('stripHash keeps only path and query', () => {
  assert.equal(stripHash('/login', '?lang=zh'), '/login?lang=zh')
})
