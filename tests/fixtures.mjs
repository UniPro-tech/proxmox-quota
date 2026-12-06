import { createCipheriv, createHash, randomBytes, randomUUID } from 'node:crypto'
import { createServer } from 'node:http'
import { generateKeyPair, exportJWK, SignJWT } from '../auth/node_modules/jose/dist/webapi/index.js'
import { WebSocketServer } from '../web/node_modules/ws/wrapper.mjs'

const GiB = 1024 ** 3
export const oidcClient = 'portal-test-client'
export const oidcSecret = 'portal-test-oidc-secret'

export function json(res, data, status = 200) {
  res.writeHead(status, { 'Content-Type': 'application/json' })
  res.end(JSON.stringify(data))
}

async function listen(handler) {
  const server = createServer(handler)
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  return {
    server, origin: 'http://127.0.0.1:' + server.address().port,
    close: () => new Promise(resolve => server.close(resolve))
  }
}

async function body(req) {
  const chunks = []
  for await (const chunk of req) chunks.push(chunk)
  return new URLSearchParams(Buffer.concat(chunks).toString())
}

export async function oidcFixture() {
  const { privateKey, publicKey } = await generateKeyPair('RS256', { extractable: true })
  const jwk = { ...await exportJWK(publicKey), kid: 'portal-fixture', alg: 'RS256', use: 'sig' }
  const roles = new Map([
    ['Administrator', [{ custom_id: 'member' }, { custom_id: 'administrator' }]],
    ['Alice', ['member']],
    ['Bob', [{ custom_id: 'member' }]],
    ['NoRole', []],
    ['WrongSubject', [{ custom_id: 'administrator' }]],
  ])
  const codes = new Map()
  const access = new Map()
  const refresh = new Map()
  const behavior = { discoveryAvailable: true, stallRefresh: false, refreshes: 0, canceledRefreshes: 0 }
  let origin
  const server = await listen(async (req, res) => {
    const url = new URL(req.url, origin)
    const q = url.searchParams
    switch (url.pathname) {
      case '/.well-known/openid-configuration':
        if (!behavior.discoveryAvailable) return json(res, {}, 503)
        return json(res, {
          issuer: origin, authorization_endpoint: origin + '/authorize', token_endpoint: origin + '/token',
          userinfo_endpoint: origin + '/userinfo', jwks_uri: origin + '/jwks',
          response_types_supported: ['code'], subject_types_supported: ['public'],
          id_token_signing_alg_values_supported: ['RS256'], code_challenge_methods_supported: ['S256'],
          token_endpoint_auth_methods_supported: ['client_secret_basic'],
        })
      case '/jwks':
        return json(res, { keys: [jwk] })
      case '/authorize': {
        if (q.get('client_id') !== oidcClient || !q.get('state') || !q.get('nonce') ||
          q.get('code_challenge_method') !== 'S256' || !q.get('code_challenge')) return json(res, {}, 400)
        const code = randomUUID()
        codes.set(code, Object.fromEntries(q))
        res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
        return res.end('<!doctype html><html lang="ja"><title>UniQUE テスト</title><h1>テストアカウント</h1>' +
          [...roles.keys()].map(name => '<a href="/choose?code=' + code + '&name=' + name + '">' + name + '</a><br>').join('') +
          '</html>')
      }
      case '/choose': {
        const flow = codes.get(q.get('code'))
        const name = q.get('name')
        if (!flow || !roles.has(name)) return json(res, {}, 400)
        flow.name = name
        const redirect = new URL(flow.redirect_uri)
        redirect.searchParams.set('state', flow.state)
        redirect.searchParams.set('code', q.get('code'))
        redirect.searchParams.set('iss', origin)
        res.writeHead(302, { Location: redirect.href })
        return res.end()
      }
      case '/token': {
        const form = await body(req)
        const client = Buffer.from(oidcClient + ':' + oidcSecret).toString('base64')
        if (req.headers.authorization !== 'Basic ' + client) return json(res, { error: 'invalid_client' }, 401)
        if (form.get('grant_type') === 'refresh_token') {
          const name = refresh.get(form.get('refresh_token'))
          if (!name) return json(res, { error: 'invalid_grant' }, 400)
          behavior.refreshes++
          if (behavior.stallRefresh) {
            res.on('close', () => { if (!res.writableEnded) behavior.canceledRefreshes++ })
            res.writeHead(200, { 'Content-Type': 'application/json' })
            res.write('{"access_token":')
            return
          }
          const token = randomUUID()
          access.set(token, name)
          return json(res, { token_type: 'Bearer', access_token: token, expires_in: 600 })
        }
        const flow = codes.get(form.get('code'))
        codes.delete(form.get('code'))
        if (!flow?.name || form.get('redirect_uri') !== flow.redirect_uri ||
          createHash('sha256').update(form.get('code_verifier') ?? '').digest('base64url') !== flow.code_challenge) {
          return json(res, { error: 'invalid_grant' }, 400)
        }
        const token = randomUUID()
        access.set(token, flow.name)
        const refresh_token = randomUUID()
        refresh.set(refresh_token, flow.name)
        const id_token = await new SignJWT({ nonce: flow.nonce })
          .setProtectedHeader({ alg: 'RS256', kid: 'portal-fixture' }).setIssuer(origin)
          .setAudience(oidcClient).setSubject(flow.name).setIssuedAt().setExpirationTime('10m').sign(privateKey)
        return json(res, { token_type: 'Bearer', access_token: token, refresh_token, id_token, expires_in: 600 })
      }
      case '/userinfo': {
        const name = access.get(req.headers.authorization?.replace(/^Bearer /, ''))
        if (!name) return json(res, {}, 401)
        return json(res, { sub: name === 'WrongSubject' ? 'different' : name, name, roles: roles.get(name) })
      }
      default:
        return json(res, {}, 404)
    }
  })
  origin = server.origin
  return { ...server, roles, behavior }
}

function vncResponse(password, challenge) {
  // VNC reverses the bits of each password byte before using it as a DES key.
  const key = Buffer.from(password, 'ascii').map(byte => {
    let reversed = 0
    for (let i = 0; i < 8; i++) reversed |= (byte >> i & 1) << (7 - i)
    return reversed
  })
  const cipher = createCipheriv('des-ede3-ecb', Buffer.concat([key, key, key]), null)
  cipher.setAutoPadding(false)
  return Buffer.concat([cipher.update(challenge), cipher.final()])
}

function runRFB(socket, input, password) {
  const securityType = password ? 2 : 1
  const challenge = password ? randomBytes(16) : null
  const width = 96, height = 64
  const name = Buffer.from('VNC test guest')
  const init = Buffer.alloc(24 + name.length)
  init.writeUInt16BE(width, 0)
  init.writeUInt16BE(height, 2)
  init[4] = 32
  init[5] = 24
  init[7] = 1
  init.writeUInt16BE(255, 8)
  init.writeUInt16BE(255, 10)
  init.writeUInt16BE(255, 12)
  init[14] = 16
  init[15] = 8
  init.writeUInt32BE(name.length, 20)
  name.copy(init, 24)

  let stage = 0
  let buffer = Buffer.alloc(0)
  let first = true
  function draw() {
    const frame = Buffer.alloc(16 + width * height * 4)
    frame.writeUInt16BE(1, 2)
    frame.writeUInt16BE(width, 8)
    frame.writeUInt16BE(height, 10)
    for (let i = 16; i < frame.length; i += 4) {
      frame[i] = 36
      frame[i + 1] = 110
      frame[i + 2] = 210
    }
    socket.send(frame)
  }
  socket.send(Buffer.from('RFB 003.008\n'))
  socket.on('message', data => {
    buffer = Buffer.concat([buffer, data])
    while (buffer.length) {
      if (stage === 0) {
        if (buffer.length < 12) return
        buffer = buffer.subarray(12)
        stage++
        socket.send(Buffer.from([1, securityType]))
      } else if (stage === 1) {
        if (buffer[0] !== securityType) return socket.close(1002)
        buffer = buffer.subarray(1)
        stage = challenge ? 2 : 3
        socket.send(challenge ?? Buffer.alloc(4))
      } else if (stage === 2) {
        if (buffer.length < 16) return
        if (!buffer.subarray(0, 16).equals(vncResponse(password, challenge))) return socket.close(1008)
        input.passwordHandshakes++
        buffer = buffer.subarray(16)
        stage++
        socket.send(Buffer.alloc(4))
      } else if (stage === 3) {
        buffer = buffer.subarray(1)
        stage++
        socket.send(init)
      } else {
        const type = buffer[0]
        const size = { 0: 20, 3: 10, 4: 8, 5: 6 }[type] ?? (
          type === 2 ? buffer.length < 4 ? Infinity : 4 + 4 * buffer.readUInt16BE(2) :
            type === 6 ? buffer.length < 8 ? Infinity : 8 + Math.abs(buffer.readInt32BE(4)) : 0)
        if (!size) return socket.close(1002)
        if (buffer.length < size) return
        if (type === 3 && first) {
          first = false
          draw()
        }
        if (type === 4) input.keys.push({ down: buffer[1], key: buffer.readUInt32BE(4) })
        if (type === 5) input.mouse.push({ button: buffer[1], x: buffer.readUInt16BE(2), y: buffer.readUInt16BE(4) })
        buffer = buffer.subarray(size)
      }
    }
  })
}

export const pveToken = 'test@pve!portal=fixture'

export async function pveFixture() {
  const nodes = ['pve-a', 'pve-b']
  const guests = new Map()
  const volumes = new Map()
  const tasks = new Map()
  const tickets = new Map()
  const unavailableStorage = new Set()
  const input = { keys: [], mouse: [], passwordHandshakes: 0 }
  const failure = Promise.withResolvers()
  let createBaselinePause, clonePause
  let pid = 500
  let lastVolume = 0
  let nextPort = 0

  const defaultConfig = { cores: 1, sockets: 1, memory: 512, boot: 'order=ide2;scsi0', bios: 'seabios' }
  function setDisk(id, storage, size, suffix) {
    const volid = storage + ':vm-' + id + (suffix ? '-' + suffix : '-disk-' + lastVolume++)
    volumes.set(volid, { volid, vmid: id, size, vtype: 'vm-vol' })
    return volid + ',size=' + size
  }
  const digest = config => createHash('sha1').update(JSON.stringify(config)).digest('hex')
  const configDigest = vm => digest({ config: vm.config, pending: vm.pending })
  function guest(id, node, config, template = false) {
    const vm = { id, node, power: 'stopped', config, template, firewall: {}, rules: [] }
    guests.set(id, vm)
    return vm
  }
  guest(900, 'pve-a', { ...defaultConfig, name: 'template-linux', scsi0: setDisk(900, 'shared', 2 * GiB) }, true)

  function startTask(res, node, type, id, fn, { fail = false, drop = false, skew = 0, finishAfter } = {}) {
    const starttime = Math.floor(Date.now() / 1000) - skew
    const upid = ['UPID', node, (++pid).toString(16), '00000000', starttime.toString(16), type, id, 'test@pve!portal', ''].join(':')
    const task = { upid, node, type, id: String(id), user: 'test@pve', tokenid: 'portal', starttime, status: 'running' }
    tasks.set(upid, task)
    const finish = () => {
      if (!fail) fn()
      task.status = 'stopped'
      task.exitstatus = fail ? 'fixture failure' : 'OK'
    }
    if (finishAfter) void finishAfter.then(finish)
    else setTimeout(finish, 250)
    if (drop) return res.destroy()
    return json(res, { data: upid })
  }

  function fromDisk(id, value) {
    const parts = value.split(',')
    if (parts[0].endsWith(':cloudinit')) {
      const storage = parts[0].split(':')[0]
      return setDisk(id, storage, 4 * 1024 ** 2, 'cloudinit') + ',media=cdrom'
    }
    const match = parts[0].match(/^([a-z-]+):(\d+)$/)
    if (!match) return value
    const disk = setDisk(id, match[1], Number(match[2]) * GiB || 4 * 1024 ** 2)
    return [disk, ...parts.slice(1).filter(part => !part.startsWith('format='))].join(',')
  }

  function setConfig(vm, params) {
    for (const key of params.get('delete')?.split(',') ?? []) {
      const stored = vm.config[key]
      if (!stored) continue
      const volid = stored.split(',')[0]
      if (key.startsWith('unused')) volumes.delete(volid)
      else if (volumes.has(volid)) {
        let index = 0
        while (vm.config['unused' + index]) index++
        vm.config['unused' + index] = stored.split(',')[0]
      }
      delete vm.config[key]
    }
    for (const [key, value] of params) {
      if (['digest', 'delete', 'pool', 'storage', 'vmid'].includes(key)) continue
      vm.config[key] = /^(?:ide|scsi|sata|virtio|efidisk|tpmstate)\d+$/.test(key) ? fromDisk(vm.id, value) : value
    }
  }

  function copyConfig(config, target, storage) {
    const result = {}
    for (const [key, value] of Object.entries(config)) {
      const source = String(value).split(',')[0]
      const vol = volumes.get(source)
      if (vol?.vtype === 'vm-vol') {
        if (!key.startsWith('unused')) result[key] = setDisk(target, storage, vol.size)
      } else {
        result[key] = value
      }
    }
    delete result.digest
    delete result.template
    return result
  }

  const http = await listen(async (req, res) => {
    const url = new URL(req.url, 'http://localhost')
    if (req.headers.authorization !== 'PVEAPIToken=' + pveToken) return json(res, {}, 403)
    const method = req.method
    const params = ['GET', 'DELETE'].includes(method) ? url.searchParams : await body(req)
    const parts = url.pathname.split('/').slice(3).map(decodeURIComponent)
    const [group, node, service, rawId, ...tail] = parts
    const [action, arg, sub] = tail
    const vmID = Number(rawId)
    const vm = guests.get(vmID)
    const reply = data => json(res, { data })
    const fail = (status = 404) => json(res, {}, status)
    if (group === 'version') return reply({ version: '9.3.1' })
    if (group === 'cluster' && node === 'nextid') return guests.has(Number(params.get('vmid'))) ? fail(500) : reply(Number(params.get('vmid')))
    if (group === 'cluster' && node === 'resources') {
      return reply([...guests.values()].map(v => ({
        vmid: v.id, type: 'qemu', node: v.node, name: v.config.name,
        status: v.power === 'paused' ? 'running' : v.power, template: Number(v.template)
      })))
    }
    if (group !== 'nodes') return fail()
    if (!node) return reply(nodes.map(n => ({ node: n, status: 'online' })))
    if (service === 'status') return reply({ cpuinfo: { hvm: node === 'pve-a' ? '' : '1' } })
    if (service === 'storage' && !rawId) return unavailableStorage.has(node) ? fail(503) : reply([
      { storage: 'local', type: 'dir', content: 'iso,backup', active: 1, shared: 0 },
      { storage: 'shared', type: 'nfs', content: 'images', active: 1, shared: 1 },
      { storage: 'data', type: 'dir', content: 'images', active: 1, shared: 0 },
    ])
    if (service === 'network') return reply([{ iface: 'vmbr0' }, { iface: 'private' }])
    if (service === 'storage' && action === 'content') {
      const content = params.get('content')
      if (content === 'iso') return reply(['linux.iso', 'ubuntu-cloudinit.iso', 'private.iso'].map(name => ({ volid: 'local:iso/' + name })))
      if (content && content !== 'images') return reply([])
      return reply([...volumes.values()].filter(v => v.volid.startsWith(rawId + ':') &&
        (!params.get('vmid') || v.vmid === Number(params.get('vmid')))))
    }
    if (service === 'tasks') {
      if (rawId && action === 'status') return tasks.has(rawId) ? reply(tasks.get(rawId)) : fail()
      if (params.get('typefilter') === 'qmcreate' && !params.has('since')) {
        if (createBaselinePause) {
          const pause = createBaselinePause
          createBaselinePause = undefined
          pause.reached = true
          await pause.release.promise
        }
        const id = params.get('vmid')
        const starttime = Math.floor(Date.now() / 1000) - 90
        const upid = ['UPID', node, '00000001', '00000000', starttime.toString(16), 'qmcreate', id, 'test@pve!portal', ''].join(':')
        tasks.set(upid, { upid, node, type: 'qmcreate', id, user: 'test@pve', tokenid: 'portal', starttime, status: 'stopped', exitstatus: 'OK' })
      }
      return reply([...tasks.values()].filter(task => task.node === node &&
        task.id === params.get('vmid') && task.type === params.get('typefilter') &&
        task.starttime >= Number(params.get('since'))))
    }
    if (service !== 'qemu') return fail()
    if (!rawId && method === 'POST') {
      const id = Number(params.get('vmid'))
      if (guests.has(id)) return fail(409)
      if (params.get('name') === 'undispatched') return res.destroy()
      const shouldFail = params.get('name') === 'fail-create'
      return startTask(res, node, 'qmcreate', id, () => {
        setConfig(guest(id, node, { ...defaultConfig }), params)
      }, { fail: shouldFail, drop: params.get('name') === 'lost-reply', skew: 90, finishAfter: shouldFail ? failure.promise : undefined })
    }
    if (!vm || vm.node !== node) return fail()
    if (!action && method === 'DELETE') {
      return startTask(res, node, 'qmdestroy', vmID, () => {
        guests.delete(vmID)
        for (const [key, volume] of volumes) if (volume.vmid === vmID && volume.vtype === 'vm-vol') volumes.delete(key)
      })
    }
    if (action === 'config' && method === 'GET') return reply({
      ...vm.config, ...(params.get('current') === '1' ? {} : vm.pending),
      description: vm.config.description ? vm.config.description + '\n' : undefined,
      digest: configDigest(vm), template: Number(vm.template),
    })
    if (action === 'config') {
      if (params.get('digest') !== configDigest(vm)) return fail(409)
      if (vm.failConfigApply) {
        vm.pending = { memory: params.get('memory') }
        return startTask(res, node, 'qmconfig', vmID, () => {}, { fail: true })
      }
      return startTask(res, node, 'qmconfig', vmID, () => setConfig(vm, params))
    }
    if (action === 'pending') return reply(vm.pendingSettings ?? [])
    if (action === 'feature') return reply({ hasFeature: 1, nodes })
    if (action === 'rrddata') return reply([{ time: Math.floor(Date.now() / 1000), cpu: 0.15, mem: 32 * 1024 ** 2 }])
    if (action === 'status') {
      if (arg === 'current') return reply({
        status: vm.power === 'stopped' ? 'stopped' : 'running', qmpstatus: vm.power,
        cpu: 0.15, mem: 32 * 1024 ** 2, uptime: 31, diskread: 51, netin: 42, ha: { managed: Number(!!vm.ha) }
      })
      const worker = { start: 'qmstart', resume: 'qmresume', suspend: 'qmpause', shutdown: 'qmshutdown', stop: 'qmstop', reboot: 'qmreboot' }[arg]
      if (!worker) return fail()
      return startTask(res, node, worker, vmID, () => {
        vm.power = arg === 'suspend' ? 'paused'
          : ['stop', 'shutdown'].includes(arg) || (arg === 'start' && vm.stopsOnStart) ? 'stopped' : 'running'
      })
    }
    if (action === 'vncproxy') {
      if (vm.power !== 'running') return fail(409)
      const ticket = randomUUID()
      const password = vm.requireConsolePassword ? randomBytes(4).toString('hex') : null
      const port = String(5900 + nextPort++ % 100)
      tickets.set(ticket, { vmID, node, password, port })
      return reply({ ticket, password: password ?? 'guest', port })
    }
    if (action === 'resize') {
      const disk = params.get('disk')
      const id = vm.config[disk].split(',')[0]
      const size = parseInt(params.get('size'), 10) * GiB
      return startTask(res, node, 'resize', vmID, () => {
        volumes.get(id).size = size
        vm.config[disk] = id + ',size=' + size
      })
    }
    if (action === 'clone') {
      const target = Number(params.get('newid'))
      if (guests.has(target)) return fail(409)
      const pause = clonePause
      clonePause = undefined
      if (pause) pause.reached = true
      return startTask(res, node, 'qmclone', vmID, () => {
        guest(target, params.get('target') ?? node, {
          ...copyConfig(vm.config, target, params.get('storage')), name: params.get('name'), description: params.get('description'),
        })
      }, { drop: !!pause, finishAfter: pause?.release.promise })
    }
    if (action === 'migrate' && method === 'GET') return reply({ allowed_nodes: nodes.filter(n => n !== node), local_resources: [] })
    if (action === 'migrate') {
      const move = () => { vm.node = params.get('target') }
      return vm.ha
        ? startTask(res, node, 'hamigrate', vmID, () => { setTimeout(move, 2000) })
        : startTask(res, node, 'qmigrate', vmID, move)
    }
    if (action === 'move_disk') {
      const disk = params.get('disk')
      const source = vm.config[disk].split(',')[0]
      return startTask(res, node, 'qmmove', vmID, () => {
        vm.config[disk] = setDisk(vmID, params.get('storage'), volumes.get(source).size)
        volumes.delete(source)
      })
    }
    if (action === 'firewall' && arg === 'options') {
      if (method === 'GET') return reply(vm.firewall)
      vm.firewall = Object.fromEntries(params)
      return reply(null)
    }
    if (action === 'firewall' && arg === 'rules') {
      const current = digest(vm.rules)
      if (method === 'GET') return reply(vm.rules.map((rule, pos) => ({ ...rule, pos, digest: current })))
      if (method !== 'POST' && params.get('digest') !== current) return fail(409)
      if (method === 'DELETE') vm.rules.splice(Number(sub), 1)
      else {
        const rule = Object.fromEntries([...params].filter(([key]) => key !== 'digest'))
        if (method === 'PUT') vm.rules[Number(sub)] = rule
        else vm.rules.push(rule)
      }
      return reply(null)
    }
    return fail()
  })
  const ws = new WebSocketServer({ noServer: true })
  http.server.on('upgrade', (req, socket, head) => {
    const url = new URL(req.url, http.origin)
    const match = url.pathname.match(/^\/api2\/json\/nodes\/([^/]+)\/qemu\/(\d+)\/vncwebsocket$/)
    const ticket = tickets.get(url.searchParams.get('vncticket'))
    if (!match || req.headers.authorization !== 'PVEAPIToken=' + pveToken ||
      ticket?.node !== match[1] || ticket?.vmID !== Number(match[2]) || url.searchParams.get('port') !== ticket.port) {
      return socket.end('HTTP/1.1 403 Forbidden\r\n\r\n')
    }
    tickets.delete(url.searchParams.get('vncticket'))
    ws.handleUpgrade(req, socket, head, browser => runRFB(browser, input, ticket.password))
  })
  return {
    ...http, guests, input, unavailableStorage, releaseFailedCreate: failure.resolve,
    pauseCreateBaseline: () => (createBaselinePause = { reached: false, release: Promise.withResolvers() }),
    pauseClone: () => (clonePause = { reached: false, release: Promise.withResolvers() }),
    close: () => {
      for (const client of ws.clients) client.terminate()
      return http.close()
    }
  }
}
