import assert from 'node:assert/strict'
import { test } from 'node:test'
import { hasRole, maxSessionSeconds, sessionDeadline } from '../src/lib/policy.ts'

test('only the configured, exact provider role is accepted', () => {
  const claim = '/authorization/role~1ids'
  const data = { authorization: { 'role/ids': ['viewer', 'admin-role'] } }
  assert.equal(hasRole(data, claim, 'admin-role'), true)
  assert.equal(hasRole(data, claim, 'admin'), false)
  assert.equal(hasRole(data, '/roles', 'admin-role'), false)
  assert.equal(hasRole({ roles: ['admin-role', {}] }, '/roles', 'admin-role'), false)
  assert.equal(hasRole({ roles: 'admin-role' }, '/roles', 'admin-role'), true)
  assert.equal(hasRole({ roles: {} }, '/roles', 'admin-role'), false)
})

test('session lifetime is capped from login even if another expiry is later', () => {
  const createdAt = new Date('2026-01-01T00:00:00Z')
  const last = createdAt.getTime() + maxSessionSeconds * 1000
  assert.equal(sessionDeadline(createdAt, new Date(last + 60000), last - 1), last)
  assert.equal(sessionDeadline(createdAt, new Date(last + 60000), last), null)
  assert.equal(sessionDeadline(createdAt, new Date(last - 1), last - 1), null)
})
