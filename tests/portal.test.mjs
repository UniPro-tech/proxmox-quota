import assert from 'node:assert/strict'
import { randomUUID } from 'node:crypto'
import { test } from 'node:test'
import { chromium } from '../web/node_modules/playwright/index.mjs'
import pg from '../auth/node_modules/pg/esm/index.mjs'
import { oidcFixture, pveFixture, pveToken } from './fixtures.mjs'
import { runtime, waitFor } from './runtime.mjs'

const GiB = 1024 ** 3
const policyEntries = [
  ...['pve-a', 'pve-b'].flatMap(node => [
    { node, kind: 'node', id: node },
    { node, kind: 'storage', id: 'local' },
    { node, kind: 'storage', id: 'data' },
    { node, kind: 'storage', id: 'shared' },
    { node, kind: 'network', id: 'vmbr0' },
    { node, kind: 'iso', id: 'local:iso/linux.iso' },
    { node, kind: 'iso', id: 'local:iso/ubuntu-cloudinit.iso' },
  ]),
  { node: 'pve-a', kind: 'template', id: '900' },
]
const standard = { vms: 1, vcpu: 2, memoryMiB: 2048, diskBytes: 4 * GiB }
const loginButton = 'UniQUE でログイン'

async function login(page, origin, name) {
  await page.goto(origin)
  await page.getByRole('button', { name: loginButton }).click()
  await page.getByRole('link', { name, exact: true }).click()
}

async function read(page, origin, path) {
  const response = await page.request.get(origin + path)
  const body = await response.json().catch(() => null)
  return { status: response.status(), body }
}

function write(page, origin, path, data, method = 'POST', key = randomUUID()) {
  return page.request.fetch(origin + path, { method, data, headers: { Origin: origin, 'Idempotency-Key': key } })
}

async function expectStatus(response, code, tag) {
  const body = await response.json().catch(() => null)
  assert.equal(response.status(), code, JSON.stringify(body))
  if (tag) assert.equal(body?.code, tag)
  return body
}

function create(name, extra = {}) {
  return {
    action: 'create', name, node: 'pve-a', storage: 'data', network: 'vmbr0',
    iso: 'local:iso/linux.iso', vcpu: 1, memoryMiB: 512, diskGiB: 2, ...extra
  }
}

async function task(page, origin, id, state = 'succeeded', vm) {
  let last
  const found = await waitFor(async () => {
    const history = await read(page, origin, '/api/operations' + (vm ? '?vmId=' + vm : ''))
    last = history.body?.find?.(item => item.id === id)
    return ['succeeded', 'failed'].includes(last?.state) && last
  }, 'operation ' + id + ' did not finish').catch(err => {
    throw new Error(err.message + ' ' + JSON.stringify(last))
  })
  assert.equal(found.state, state, JSON.stringify(found))
  return found
}

function mutateVM(page, origin, id, input) {
  return write(page, origin, '/api/vms/' + id + '/operations', input)
}

async function submitDialog(page, title) {
  const dialog = page.getByRole('dialog', { name: title })
  await dialog.getByRole('button', { name: '実行', exact: true }).click()
  await dialog.waitFor({ state: 'hidden' })
}

test('portal browser, OIDC, PostgreSQL, quotas and Proxmox API', { timeout: 240_000 }, async t => {
  const oidc = await oidcFixture()
  t.after(() => oidc.close())
  const pve = await pveFixture()
  t.after(() => pve.close())
  const app = await runtime(oidc, { origin: pve.origin, token: pveToken })
  t.after(() => app.close())
  const { origin } = app
  const browser = await chromium.launch({ headless: true })
  t.after(() => browser.close())
  const admin = await browser.newPage({ viewport: { width: 1440, height: 960 } })
  const alice = await (await browser.newContext({ viewport: { width: 1440, height: 960 } })).newPage()
  const bob = await browser.newPage()
  const denied = await browser.newPage()
  for (const page of [admin, alice, bob, denied]) page.setDefaultTimeout(12_000)
  const clientErrors = []
  for (const page of [admin, alice, bob]) page.on('pageerror', e => clientErrors.push(e.message))
  let aliceID, vmID

  await t.test('verified UniQUE login, role refusal and admin quota editor', async () => {
    await login(denied, origin, 'NoRole')
    await denied.getByRole('alert').waitFor()
    assert.equal((await read(denied, origin, '/api/me')).status, 401)
    await login(denied, origin, 'WrongSubject')
    await denied.getByRole('alert').waitFor()
    assert.equal((await read(denied, origin, '/api/me')).status, 401)
    await login(admin, origin, 'Administrator')
    await admin.getByRole('link', { name: '管理', exact: true }).waitFor()
    assert.equal((await read(admin, origin, '/api/me')).body.role, 'admin')
    await login(alice, origin, 'Alice')
    await alice.getByRole('link', { name: 'VM を作成' }).waitFor()
    const account = (await read(alice, origin, '/api/me')).body
    assert.equal(account.role, 'user')
    aliceID = account.id
    await login(bob, origin, 'Bob')
    await bob.getByRole('link', { name: 'VM を作成' }).waitFor()

    await admin.getByRole('link', { name: '管理', exact: true }).click()
    const user = admin.getByRole('row').filter({ hasText: 'Alice' })
    await user.getByRole('button', { name: '上限を設定' }).click()
    const dialog = admin.getByRole('dialog', { name: 'Alice の上限' })
    for (const [label, value] of [['VM 台数', '1'], ['合計 vCPU', '2'], ['合計メモリ (MiB)', '2048'], ['合計ディスク (GiB)', '4']]) {
      await dialog.getByLabel(label, { exact: true }).fill(value)
    }
    await dialog.getByRole('button', { name: '上限を保存' }).click()
    await dialog.waitFor({ state: 'hidden' })
    assert.deepEqual((await read(alice, origin, '/api/me')).body.quota.limit, standard)

    await admin.getByRole('tab', { name: '公開リソース' }).click()
    await admin.getByRole('checkbox', { name: /pve-a.*ノードを公開/ }).check()
    await admin.getByRole('button', { name: '公開範囲を保存' }).click()
    const policy = await waitFor(async () => {
      const result = await read(admin, origin, '/api/admin/policy')
      return result.body?.entries?.length === 1 && result.body
    }, 'policy changed through browser')
    await expectStatus(await write(admin, origin, '/api/admin/policy', { ...policy, entries: policyEntries }, 'PUT'), 200)
    const catalog = (await read(alice, origin, '/api/catalog')).body
    assert(catalog.nodes.every(node => !node.ISOs && !node.isos.includes('local:iso/private.iso') && !node.networks.includes('private')))
    assert(catalog.nodes.every(node => node.storage.every(storage => !storage.content.includes('backup'))))
    assert.equal(catalog.nodes.find(node => node.id === 'pve-a').kvmUnavailable, true)
    assert(!catalog.nodes.find(node => node.id === 'pve-b').kvmUnavailable)
    assert.equal((await read(alice, origin, '/api/admin/users')).status, 403)
    assert.equal((await read(alice, origin, '/internal/session')).status, 404)
  })

  await t.test('existing sessions recover discovery and can retry a canceled token refresh', async () => {
    await bob.goto('about:blank')
    const db = new pg.Pool({ connectionString: app.database })
    try {
      oidc.behavior.discoveryAvailable = false
      await app.restartAuth()
      assert.equal((await read(bob, origin, '/api/me')).status, 503)
      oidc.behavior.discoveryAvailable = true
      await waitFor(async () => (await read(bob, origin, '/api/me')).status === 200, 'OIDC discovery recovery')

      const { rowCount } = await db.query(`UPDATE portal_auth_account SET "accessTokenExpiresAt"=now()
        WHERE "providerId"='unique' AND "accountId"=$1`, [JSON.stringify([oidc.origin, 'Bob'])])
      assert.equal(rowCount, 1)
      oidc.behavior.stallRefresh = true
      const results = await Promise.all([read(bob, origin, '/api/me'), read(bob, origin, '/api/me')])
      assert.deepEqual(results.map(result => result.status), [503, 503])
      assert.equal(oidc.behavior.refreshes, 1)
      await waitFor(() => oidc.behavior.canceledRefreshes === 1, 'stalled token response canceled')
      oidc.behavior.stallRefresh = false
      assert.equal((await read(bob, origin, '/api/me')).status, 200)
      assert.equal(oidc.behavior.refreshes, 2)
    } finally {
      oidc.behavior.discoveryAvailable = true
      oidc.behavior.stallRefresh = false
      await db.end()
      await bob.goto(origin)
    }
  })

  await t.test('VM admission distinguishes inventory failure and applies a revocation before dispatch', async () => {
    pve.unavailableStorage.add('pve-a')
    try {
      await expectStatus(await write(alice, origin, '/api/vms', create('storage-unavailable')), 502, 'proxmox')
    } finally {
      pve.unavailableStorage.delete('pve-a')
    }
    const pause = pve.pauseCreateBaseline()
    try {
      const op = await expectStatus(await write(alice, origin, '/api/vms', create('storage-revoked')), 202)
      await waitFor(() => pause.reached, 'creation reached its task baseline')
      const { body: policy } = await read(admin, origin, '/api/admin/policy')
      await expectStatus(await write(admin, origin, '/api/admin/policy', {
        revision: policy.revision,
        entries: policy.entries.filter(entry => !(entry.node === 'pve-a' && entry.kind === 'storage' && entry.id === 'data')),
      }, 'PUT'), 200)
      pause.release.resolve()
      const failed = await task(alice, origin, op.id, 'failed')
      assert.equal(failed.upid, undefined)
      assert(!pve.guests.has(op.vmId))
      assert.equal((await read(alice, origin, '/api/me')).body.quota.remaining.vms, 1)
    } finally {
      pause.release.resolve()
      const { body: policy } = await read(admin, origin, '/api/admin/policy')
      await expectStatus(await write(admin, origin, '/api/admin/policy', { ...policy, entries: policyEntries }, 'PUT'), 200)
    }
  })

  await t.test('VM creation and power/configuration from the browser', async () => {
    await alice.getByRole('link', { name: 'VM を作成' }).click()
    await alice.getByLabel('VM 名', { exact: true }).fill('alice-guest')
    await alice.getByLabel('ストレージ', { exact: true }).selectOption('data')
    await alice.getByLabel('ネットワーク', { exact: true }).selectOption('vmbr0')
    await alice.getByLabel('vCPU', { exact: true }).fill('1')
    await alice.getByLabel('メモリ (MiB)', { exact: true }).fill('512')
    await alice.getByLabel('ディスク (GiB)', { exact: true }).fill('2')
    assert(await alice.getByLabel('KVM を使わずソフトウェアで実行する').isChecked())
    const name = alice.getByLabel('VM 名', { exact: true })
    await name.fill('alice guest')
    assert.equal(await name.evaluate(input => input.validity.patternMismatch), true)
    await name.fill('alice-guest')
    assert.equal(await name.evaluate(input => input.validity.patternMismatch), false)
    const keys = []
    const dropReply = async route => {
      if (route.request().method() !== 'POST') return route.continue()
      keys.push(route.request().headers()['idempotency-key'])
      if (keys.length > 2) return route.continue()
      assert.equal((await route.fetch()).status(), 202)
      await route.abort()
    }
    await alice.route(origin + '/api/vms', dropReply)
    await alice.getByRole('button', { name: '作成する' }).click()
    await waitFor(async () => keys.length === 2 && await alice.getByRole('button', { name: '作成する' }).isEnabled(), 'lost admission responses')
    await alice.getByRole('button', { name: '作成する' }).click()
    await alice.getByRole('heading', { name: 'alice-guest', exact: true }).waitFor()
    await alice.unroute(origin + '/api/vms', dropReply)
    assert.equal(keys.length, 3)
    assert.equal(new Set(keys).size, 1)
    vmID = Number(new URL(alice.url()).pathname.split('/').at(-1))
    await alice.getByRole('button', { name: '起動', exact: true }).click()
    await submitDialog(alice, '起動')
    await alice.getByRole('link', { name: 'コンソール', exact: true }).waitFor()

    await alice.getByRole('tab', { name: 'ハードウェア' }).click()
    await alice.getByText('ソフトウェアエミュレーション', { exact: true }).waitFor()
    await alice.getByRole('button', { name: '構成を変更' }).click()
    await alice.getByRole('dialog').getByLabel('vCPU', { exact: true }).fill('2')
    await submitDialog(alice, 'vCPU・メモリを変更')
    await waitFor(async () => {
      const vm = (await read(alice, origin, '/api/vms/' + vmID)).body
      return vm?.allocation.vcpu === 2 && !vm.busy
    }, 'vCPU change')
    await alice.getByRole('tab', { name: '操作履歴' }).click()
    await alice.getByText('成功', { exact: true }).first().waitFor()
    await alice.locator('code.upid').first().waitFor()
    assert.equal(pve.guests.get(vmID).power, 'running')
    assert.equal(pve.guests.get(vmID).config.kvm, '0')
  })

  if (!vmID) return

  await t.test('session switch hides the previous VM list before the new response', async () => {
    const context = await browser.newContext()
    const release = Promise.withResolvers()
    try {
      await context.addCookies(await alice.context().cookies(origin))
      const page = await context.newPage()
      await page.goto(origin)
      const previousVM = page.getByRole('link', { name: 'alice-guest の詳細', exact: true })
      await previousVM.waitFor()
      const requested = Promise.withResolvers()
      await page.route(origin + '/api/vms', async route => {
        requested.resolve()
        await release.promise
        await route.continue().catch(() => { })
      })
      await context.clearCookies()
      await context.addCookies(await bob.context().cookies(origin))
      await page.locator('.account-text').getByText('Bob', { exact: true }).waitFor()
      await requested.promise
      assert.equal(await previousVM.count(), 0)
    } finally {
      release.resolve()
      await context.close()
    }
  })

  await t.test('noVNC renders framebuffer and relays keyboard and pointer', async () => {
    await alice.getByRole('link', { name: 'コンソール', exact: true }).click()
    await alice.getByText('接続済み', { exact: true }).waitFor()
    const canvas = alice.locator('.rfb-target canvas')
    await canvas.waitFor()
    const color = await waitFor(async () => {
      const pixel = await canvas.evaluate(el => [...el.getContext('2d').getImageData(4, 4, 1, 1).data])
      return pixel[0] === 36 && pixel
    }, 'guest framebuffer')
    assert.deepEqual(color, [36, 110, 210, 255])
    await canvas.click()
    await alice.keyboard.press('a')
    await waitFor(() => pve.input.keys.some(key => key.key === 97 && key.down) && pve.input.mouse.some(mouse => mouse.button === 1), 'remote input')
    assert.equal(pve.input.passwordHandshakes, 0)
    await alice.getByRole('link', { name: 'VM 詳細', exact: true }).click()
  })

  await t.test('noVNC authenticates with the password returned by console preparation', async () => {
    const vm = pve.guests.get(vmID)
    vm.requireConsolePassword = true
    try {
      await alice.getByRole('link', { name: 'コンソール', exact: true }).click()
      await alice.getByText('接続済み', { exact: true }).waitFor()
      assert.equal(pve.input.passwordHandshakes, 1)
      await alice.getByRole('link', { name: 'VM 詳細', exact: true }).click()
    } finally {
      vm.requireConsolePassword = false
    }
  })

  await t.test('owned resources only and quota on create, expansion and clone', async () => {
    assert.equal((await read(bob, origin, '/api/vms/' + vmID)).status, 404)
    assert.equal((await read(admin, origin, '/api/vms/' + vmID)).body.ownerId, aliceID)
    await expectStatus(await write(bob, origin, '/api/vms/' + vmID + '/console', {}), 404)
    const grant = await expectStatus(await write(alice, origin, '/api/vms/' + vmID + '/console', {}), 200)
    assert.equal(await bob.evaluate(path => new Promise(resolve => {
      const socket = new WebSocket('ws://' + window.location.host + path, ['binary'])
      socket.onopen = () => { socket.close(); resolve(true) }
      socket.onerror = () => resolve(false)
    }), grant.path), false)
    await expectStatus(await mutateVM(bob, origin, vmID, { action: 'clone', name: 'stolen', node: 'pve-a', storage: 'data' }), 404)
    await expectStatus(await write(alice, origin, '/api/vms', create('external-iso', { iso: 'local:iso/private.iso' })), 403, 'resource_forbidden')
    await expectStatus(await write(alice, origin, '/api/vms', create('over-limit')), 409, 'quota')
    await expectStatus(await mutateVM(alice, origin, vmID, { action: 'disk-add', storage: 'data', diskGiB: 3 }), 409, 'quota')
    await expectStatus(await mutateVM(alice, origin, vmID, { action: 'disk-grow', slot: 'scsi0', diskGiB: 8 }), 409, 'quota')
    await expectStatus(await mutateVM(alice, origin, vmID, { action: 'clone', name: 'clone', node: 'pve-a', storage: 'data' }), 409, 'quota')
    await expectStatus(await mutateVM(alice, origin, vmID, { action: 'stop' }), 400, 'invalid')
    await expectStatus(await mutateVM(alice, origin, vmID, { action: 'virtualization', softwareEmulation: true }), 400, 'invalid')
  })

  await t.test('snapshot, backup and restore actions are retired', async () => {
    assert.equal((await read(alice, origin, '/api/backups')).status, 404)
    assert.equal(await alice.getByRole('link', { name: 'バックアップ', exact: true }).count(), 0)
    await alice.getByRole('tab', { name: 'クローンと移動' }).click()
    assert.equal(await alice.getByRole('heading', { name: 'スナップショット', exact: true }).count(), 0)
    for (const action of ['snapshot-create', 'snapshot-revert', 'snapshot-delete', 'backup']) {
      await expectStatus(await mutateVM(alice, origin, vmID, { action, confirm: true }), 404, 'not_found')
    }
    await expectStatus(await write(alice, origin, '/api/vms', { action: 'restore', confirm: true }), 404, 'not_found')
  })

  await t.test('role removal, logout and expired session close open consoles', async () => {
    async function closedBy(page, change, status) {
      const socket = page.waitForEvent('websocket', ws => ws.url().includes('/ws/vms/'))
      await page.goto(origin + '/vms/' + vmID + '/console')
      const active = await socket
      await page.getByText('接続済み', { exact: true }).waitFor()
      const close = active.waitForEvent('close', { timeout: 10_000 })
      await change()
      await close
      assert.equal((await read(page, origin, '/api/me')).status, status)
    }
    await closedBy(alice, () => oidc.roles.set('Alice', []), 403)
    await expectStatus(await mutateVM(alice, origin, vmID, { action: 'stop', confirm: true }), 403)
    oidc.roles.set('Alice', [{ custom_id: 'member' }])
    await closedBy(alice, async () => {
      const other = await alice.context().newPage()
      try {
        await other.goto(origin)
        await other.getByRole('button', { name: 'ログアウト' }).click()
        await other.getByRole('button', { name: loginButton }).waitFor()
      } finally {
        await other.close()
      }
    }, 401)
    await login(alice, origin, 'Alice')
    await alice.getByRole('link', { name: 'VM を作成' }).waitFor()
    const db = new pg.Pool({ connectionString: app.database })
    try {
      await closedBy(alice, () => db.query(`UPDATE portal_auth_session s SET "expiresAt"=now()-interval '1 second'
        FROM portal_auth_user u WHERE s."userId"=u.id AND u.name='Alice'`), 401)
    } finally {
      await db.end()
    }
    await login(alice, origin, 'Alice')
    await alice.getByRole('link', { name: 'VM を作成' }).waitFor()
  })

  await t.test('shutdown, detached disk accounting, lower limits and delete', async () => {
    await alice.goto(origin + '/vms/' + vmID)
    await alice.getByRole('button', { name: 'シャットダウン', exact: true }).click()
    await submitDialog(alice, 'シャットダウン')
    await alice.getByRole('button', { name: '起動', exact: true }).waitFor()
    await waitFor(async () => {
      const { body } = await read(alice, origin, '/api/vms/' + vmID)
      return body?.power === 'stopped' && !body.busy
    }, 'shutdown reconciliation')
    await expectStatus(await mutateVM(alice, origin, vmID, { action: 'virtualization', softwareEmulation: false }), 400, 'invalid')
    assert.equal((await read(alice, origin, '/api/me')).body.quota.used.vms, 1)
    const live = pve.guests.get(vmID)
    live.failConfigApply = true
    try {
      const op = await expectStatus(await mutateVM(alice, origin, vmID,
        { action: 'compute', vcpu: 2, memoryMiB: 2048 }), 202)
      await task(alice, origin, op.id, 'failed')
      const { body: { quota } } = await read(alice, origin, '/api/me')
      assert.equal(quota.used.memoryMiB, 2048)
      assert.equal(quota.reserved.memoryMiB, 0)
      await expectStatus(await write(admin, origin, '/api/admin/users/' + aliceID + '/quota',
        { ...standard, vms: 2, vcpu: 3 }, 'PUT'), 200)
      pve.guests.delete(vmID)
      await expectStatus(await write(alice, origin, '/api/vms', create('missing-vm-is-still-charged')), 409, 'quota')
    } finally {
      pve.guests.set(vmID, live)
      delete live.failConfigApply
      delete live.pending
    }
    await expectStatus(await write(admin, origin, '/api/admin/users/' + aliceID + '/quota', { ...standard, vcpu: 1 }, 'PUT'), 200)
    await expectStatus(await mutateVM(alice, origin, vmID, { action: 'compute', vcpu: 3, memoryMiB: 512 }), 409, 'quota')
    for (const action of [
      { action: 'disk-add', storage: 'data', diskGiB: 1 },
      { action: 'disk-detach', slot: 'scsi1', confirm: true },
    ]) {
      const op = await expectStatus(await mutateVM(alice, origin, vmID, action), 202)
      await task(alice, origin, op.id)
    }
    assert.equal((await read(alice, origin, '/api/me')).body.quota.used.diskBytes, 3 * GiB)
    const remove = await expectStatus(await mutateVM(alice, origin, vmID, { action: 'disk-remove', slot: 'unused0', confirm: true }), 202)
    await task(alice, origin, remove.id)
    assert.equal((await read(alice, origin, '/api/me')).body.quota.used.diskBytes, 2 * GiB)

    await alice.getByRole('button', { name: 'VM を削除', exact: true }).click()
    await submitDialog(alice, 'VM を削除')
    await waitFor(async () => (await read(alice, origin, '/api/vms/' + vmID)).status === 404, 'deleted VM')
    assert.equal((await read(alice, origin, '/api/me')).body.quota.used.vms, 0)
  })

  await t.test('concurrent reservations, idempotency, task failure and lost response recovery', async () => {
    await expectStatus(await write(admin, origin, '/api/admin/users/' + aliceID + '/quota', standard, 'PUT'), 200)
    const concurrent = await Promise.all([
      write(alice, origin, '/api/vms', create('fail-create')),
      write(alice, origin, '/api/vms', create('fail-create')),
    ])
    const status = concurrent.map(response => response.status()).sort()
    assert.deepEqual(status, [202, 409])
    const failed = await concurrent.find(response => response.status() === 202).json()
    const retryKey = randomUUID()
    const inProgress = await read(alice, origin, '/api/me')
    assert.equal(inProgress.body.quota.remaining.vms, 0)
    pve.releaseFailedCreate()
    assert((await task(alice, origin, failed.id, 'failed')).upid)
    assert.equal((await read(alice, origin, '/api/me')).body.quota.remaining.vms, 1)
    const missing = await expectStatus(await write(alice, origin, '/api/vms', create('undispatched')), 202)
    const resolvePath = '/api/admin/operations/' + missing.id + '/resolve'
    await waitFor(async () => (await read(alice, origin, '/api/operations')).body
      ?.some(op => op.id === missing.id && op.state === 'uncertain' && !op.upid), 'unconfirmed dispatch')
    await expectStatus(await write(alice, origin, resolvePath, { confirm: true, note: 'checked' }), 403)
    await expectStatus(await write(admin, origin, resolvePath, { confirm: false, note: 'checked' }), 400)
    assert.equal((await read(alice, origin, '/api/me')).body.quota.remaining.vms, 0)
    await waitFor(async () => (await write(admin, origin, resolvePath, { confirm: true, note: 'checked in fixture' })).status() === 200, 'admin resolution')
    assert.equal((await task(alice, origin, missing.id, 'failed')).upid, undefined)
    assert.equal((await read(alice, origin, '/api/me')).body.quota.remaining.vms, 1)
    const first = await expectStatus(await write(alice, origin, '/api/vms', create('lost-reply'), 'POST', retryKey), 202)
    const retried = await expectStatus(await write(alice, origin, '/api/vms', create('lost-reply'), 'POST', retryKey), 202)
    assert.equal(retried.id, first.id)
    await expectStatus(await write(alice, origin, '/api/vms', create('different'), 'POST', retryKey), 409, 'request_conflict')
    assert((await task(alice, origin, first.id)).upid)
    assert.equal((await read(alice, origin, '/api/me')).body.quota.used.vms, 1)
    assert.equal(pve.guests.get(first.vmId).config.kvm, '0')
  })

  await t.test('authorized template, clone, migration and configuration', async () => {
    await expectStatus(await write(admin, origin, '/api/admin/users/' + aliceID + '/quota',
      { vms: 5, vcpu: 12, memoryMiB: 8192, diskBytes: 12 * GiB }, 'PUT'), 200)
    const source = (await read(alice, origin, '/api/vms')).body.find(vm => vm.name === 'lost-reply')
    const live = pve.guests.get(source.id)
    live.config.net0 = 'virtio=02:00:00:00:00:01,bridge=vmbr-old,firewall=0'
    live.pending = { net0: live.config.net0.replace('vmbr-old', 'vmbr0') }
    assert.deepEqual((await read(alice, origin, '/api/vms/' + source.id)).body.capabilities.migration, [])
    await expectStatus(await mutateVM(alice, origin, source.id,
      { action: 'clone', name: 'blocked-clone', node: 'pve-a', storage: 'shared' }), 403, 'resource_forbidden')
    live.config.net0 = live.pending.net0
    delete live.pending
    live.config.memory = 'current=512'
    live.config.ide2 = 'local:iso/ubuntu-cloudinit.iso,media=cdrom'
    live.config.ipconfig0 = 'ip6=auto'
    for (const action of [
      { action: 'disk-add', storage: 'data', diskGiB: 1 },
      { action: 'disk-detach', slot: 'scsi1', confirm: true },
    ]) {
      const op = await expectStatus(await mutateVM(alice, origin, source.id, action), 202)
      await task(alice, origin, op.id)
    }
    live.config.unused255 = live.config.unused0
    delete live.config.unused0
    live.pending = { scsi0: live.config.unused255, memory: 'current=2048' }
    live.pendingSettings = [{ key: 'ide2', delete: 2 }]
    const pending = (await read(alice, origin, '/api/vms/' + source.id)).body
    assert.equal(pending.pending, true)
    assert.equal(pending.allocation.memoryMiB, 2048)
    assert.equal(pending.allocation.diskBytes, 3 * GiB)
    assert(pending.disks.some(disk => disk.slot === 'unused255'))
    assert.equal(pending.disks.find(disk => disk.slot === 'ide2').kind, 'iso')
    assert.equal(pending.disks.find(disk => disk.slot === 'scsi0').movable, false)
    assert.equal(pending.disks.find(disk => disk.slot === 'unused255').movable, true)
    await expectStatus(await mutateVM(alice, origin, source.id,
      { action: 'disk-grow', slot: 'scsi0', diskGiB: 3 }), 400, 'invalid')
    await expectStatus(await mutateVM(alice, origin, source.id,
      { action: 'move-disk', slot: 'scsi0', storage: 'shared', confirm: true }), 400, 'invalid')
    await expectStatus(await write(admin, origin, '/api/admin/users/' + aliceID + '/quota',
      { vms: 5, vcpu: 12, memoryMiB: 3072, diskBytes: 7 * GiB }, 'PUT'), 200)
    let previousDigest
    for (const [path, action] of [
      ['/api/vms', { action: 'template', name: 'from-template', sourceNode: 'pve-a', templateId: 900, node: 'pve-a', storage: 'shared' }],
      ['/api/vms/' + source.id + '/operations', { action: 'clone', name: 'copied', node: 'pve-a', storage: 'shared' }],
    ]) {
      const op = await expectStatus(await write(alice, origin, path, action), 202)
      await task(alice, origin, op.id)
      const result = (await read(alice, origin, '/api/vms/' + op.vmId)).body
      assert.equal(result.ownerId, aliceID)
      assert.equal(result.state, 'active')
    }
    assert.equal((await read(alice, origin, '/api/me')).body.quota.used.diskBytes, 7 * GiB)
    delete live.pending
    delete live.pendingSettings
    await expectStatus(await write(admin, origin, '/api/admin/users/' + aliceID + '/quota',
      { vms: 5, vcpu: 12, memoryMiB: 8192, diskBytes: 12 * GiB }, 'PUT'), 200)
    live.ha = true
    for (const action of [
      { action: 'nic-set', network: 'vmbr0', model: 'e1000', enabled: true },
      { action: 'nic-remove', slot: 'net1' },
      { action: 'iso-set', slot: 'ide2', iso: '' },
      { action: 'boot', boot: ['scsi0'] },
      { action: 'cloud-init', username: 'cloud', ip: 'dhcp', storage: 'data' },
      { action: 'firmware', bios: 'ovmf', storage: 'data', confirm: true },
      { action: 'firewall-options', enabled: true, policyIn: 'DROP', policyOut: 'ACCEPT', confirm: true },
      { action: 'firewall-rule-add', direction: 'in', ruleAction: 'ACCEPT', protocol: 'tcp', port: 22, enabled: true },
      { action: 'firewall-rule-edit', position: 0, direction: 'in', ruleAction: 'ACCEPT', protocol: 'tcp', port: 2222, enabled: true },
      { action: 'firewall-rule-delete', position: 0, confirm: true },
      { action: 'move-disk', slot: 'scsi0', storage: 'shared', confirm: true },
      { action: 'move-node', node: 'pve-b', confirm: true },
      { action: 'virtualization', softwareEmulation: false },
      { action: 'start' },
      { action: 'suspend', confirm: true },
      { action: 'resume' },
      { action: 'reboot', confirm: true },
      { action: 'stop', confirm: true },
    ]) {
      if (['firewall-rule-edit', 'firewall-rule-delete'].includes(action.action)) {
        const detail = (await read(alice, origin, '/api/vms/' + source.id)).body
        action.digest = detail.firewall.rules[0].digest
        if (previousDigest) await expectStatus(await mutateVM(alice, origin, source.id,
          { ...action, digest: previousDigest }), 409, 'stale_firewall_rules')
        previousDigest = action.digest
      }
      const op = await expectStatus(await mutateVM(alice, origin, source.id, action), 202)
      const result = await task(alice, origin, op.id)
      if (action.action === 'move-node') {
        assert.match(result.upid, /:hamigrate:/)
        assert.equal(live.node, 'pve-b')
      }
    }
    const vm = (await read(alice, origin, '/api/vms/' + source.id)).body
    assert.equal(vm.node, 'pve-b')
    assert.equal(vm.bios, 'ovmf')
    assert.equal(vm.cloud.username, 'cloud')
    assert.equal(vm.power, 'stopped')
    assert.equal(vm.softwareEmulation, false)
    assert.match(live.config.ipconfig0, /(?:^|,)ip6=auto(?:,|$)/)
    assert(vm.disks.some(disk => disk.slot === 'scsi0' && disk.storage === 'shared'))

    const cleared = await expectStatus(await mutateVM(alice, origin, source.id,
      { action: 'cloud-init', username: 'cloud', ip: '' }), 202)
    await task(alice, origin, cleared.id)
    assert.equal(live.config.ipconfig0, 'ip6=auto')
    const clearedUser = await expectStatus(await mutateVM(alice, origin, source.id, { action: 'cloud-init' }), 202)
    assert((await task(alice, origin, clearedUser.id)).upid)
    const unchanged = await expectStatus(await mutateVM(alice, origin, source.id, { action: 'cloud-init' }), 202)
    assert.equal((await task(alice, origin, unchanged.id)).upid, undefined)
    assert.equal(live.config.ipconfig0, 'ip6=auto')
    for (const restriction of [
      { proto: 'icmp' }, { proto: 'tcp', dport: '22,80' }, { source: '192.0.2.1', dest: '192.0.2.2' },
    ]) {
      live.rules = [{ type: 'in', action: 'DROP', enable: 1, ...restriction }]
      const detail = (await read(alice, origin, '/api/vms/' + source.id)).body
      const rule = detail.firewall.rules[0]
      assert.equal(rule.editable, false)
      await expectStatus(await mutateVM(alice, origin, source.id, {
        action: 'firewall-rule-edit', position: 0,
        digest: rule.digest, direction: 'in', ruleAction: 'DROP', enabled: false
      }), 400, 'invalid')
      assert.deepEqual(live.rules[0], { type: 'in', action: 'DROP', enable: 1, ...restriction })
    }
    live.stopsOnStart = true
    const started = await expectStatus(await mutateVM(alice, origin, source.id, { action: 'start' }), 202)
    await task(alice, origin, started.id)
    assert.equal((await read(alice, origin, '/api/vms/' + source.id)).body.power, 'stopped')

    await alice.goto(origin + '/vms/' + vm.id)
    await alice.getByRole('tab', { name: 'ハードウェア' }).click()
    await alice.getByRole('button', { name: '実行方式を変更' }).click()
    await alice.getByRole('dialog').getByLabel('実行方式', { exact: true }).selectOption('software')
    await submitDialog(alice, '実行方式を変更')
    await alice.getByText('ソフトウェアエミュレーション', { exact: true }).waitFor()
    assert.equal(pve.guests.get(vm.id).config.kvm, '0')
    await waitFor(async () => !(await read(alice, origin, '/api/vms/' + vm.id)).body?.busy, 'virtualization reconciliation')
    live.config.net0 += ',tag=123'
    const nic = await expectStatus(await mutateVM(alice, origin, vm.id,
      { action: 'nic-set', slot: 'net0', network: 'vmbr0', model: 'e1000', enabled: true }), 202)
    await task(alice, origin, nic.id)
    assert.match(live.config.net0, /^e1000=02:00:00:00:00:01,bridge=vmbr0,firewall=1,tag=123$/)
  })

  await t.test('a full uncertain batch does not starve an unrelated queued job', async () => {
    const db = new pg.Pool({ connectionString: app.database })
    try {
      const { rows: [batch] } = await db.query(`WITH vms AS (
          SELECT id FROM portal_vms WHERE owner_id=$1 AND state='active' ORDER BY id LIMIT 2
        ), backlog AS (
          INSERT INTO portal_operations (actor_id,owner_id,vm_id,action,state,plan,updated_at)
          SELECT $1,$1,(SELECT min(id) FROM vms),'start','uncertain','{}',now()-interval '1 day'
          FROM generate_series(1,40) RETURNING id
        ), later AS (
          INSERT INTO portal_operations (actor_id,owner_id,vm_id,action,state,plan)
          VALUES ($1,$1,(SELECT max(id) FROM vms),'backup','queued','{}') RETURNING id
        ) SELECT (SELECT id FROM later) AS later,(SELECT array_agg(id) FROM backlog) AS backlog`, [aliceID])
      await task(alice, origin, Number(batch.later), 'failed')
      const { rows: [stillUncertain] } = await db.query(`SELECT count(*)::int AS count FROM portal_operations
        WHERE id=ANY($1::bigint[]) AND state='uncertain' AND updated_at>now()-interval '1 hour'`, [batch.backlog])
      assert.equal(stillUncertain.count, 40)
      await db.query('DELETE FROM portal_operations WHERE id=ANY($1::bigint[]) OR id=$2', [batch.backlog, batch.later])
    } finally {
      await db.end()
    }
  })

  await t.test('lost template clone responses are reconciled before the next clone is sent', async () => {
    const pause = pve.pauseClone()
    const template = { action: 'template', sourceNode: 'pve-a', templateId: 900, node: 'pve-a', storage: 'shared' }
    try {
      const first = await expectStatus(await write(alice, origin, '/api/vms', { ...template, name: 'lost-template-reply' }), 202)
      await waitFor(() => pause.reached, 'first clone reached Proxmox')
      const second = await expectStatus(await write(alice, origin, '/api/vms', { ...template, name: 'next-template-clone' }), 202)
      await waitFor(async () => (await read(alice, origin, '/api/operations')).body?.some(
        op => op.id === second.id && op.state === 'queued' && op.message.includes('クローン元')), 'second clone waits for the first')
      pause.release.resolve()
      const [completedFirst, completedSecond] = await Promise.all([task(alice, origin, first.id), task(alice, origin, second.id)])
      assert.notEqual(completedFirst.upid, completedSecond.upid)
      assert.equal(pve.guests.get(first.vmId).config.name, 'lost-template-reply')
      assert.equal(pve.guests.get(second.vmId).config.name, 'next-template-clone')
    } finally {
      pause.release.resolve()
    }
  })

  assert.deepEqual(clientErrors, [], app.logs())
})
