import assert from 'node:assert/strict'
import test from 'node:test'
import { bytes, formNumber, formText, GiB, MiB } from '../src/format.ts'

test('displays byte-based allocations in binary units', () => {
  assert.equal(bytes(0), '0 B')
  assert.equal(bytes(512 * MiB), '512 MiB')
  assert.equal(bytes(1.5 * GiB), '1.5 GiB')
  assert.equal(bytes(1024 * GiB), '1 TiB')
})

test('normalizes numeric operation fields with browser FormData', () => {
  const fields = new FormData()
  fields.set('vmName', ' test-vm ')
  fields.set('diskGiB', '16')
  assert.equal(formText(fields, 'vmName'), 'test-vm')
  assert.equal(formNumber(fields, 'diskGiB'), 16)
  assert.equal(formNumber(fields, 'omitted'), 0)
})
