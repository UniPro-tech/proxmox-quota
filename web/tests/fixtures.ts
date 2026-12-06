// Loopback fixtures for tests. None of these endpoints describe the UniQUE deployment.
import assert from 'node:assert/strict'
import { once } from 'node:events'
import { createHash, randomUUID } from 'node:crypto'
import { createServer } from 'node:http'
import type { IncomingMessage, Server, ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { exportJWK, generateKeyPair, SignJWT } from 'jose'

export async function bind(server: Server) {
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  return (server.address() as AddressInfo).port
}

export async function unusedPort() {
  const listener = createServer()
  const port = await bind(listener)
  await new Promise<void>((resolve) => listener.close(() => resolve()))
  return port
}

async function body(request: IncomingMessage) {
  let data = ''
  for await (const chunk of request) data += chunk.toString()
  return data
}

function json(response: ServerResponse, data: unknown) {
  response.writeHead(200, { 'Content-Type': 'application/json' })
  response.end(JSON.stringify(data))
}

export async function fixtures() {
  const key = await generateKeyPair('RS256')
  const jwk = { ...await exportJWK(key.publicKey), kid: 'fixture-rsa', use: 'sig', alg: 'RS256' }
  const codes = new Map<string, { nonce: string; challenge: string; redirect: string }>()
  const tokens = new Set<string>()
  const messages: Record<string, unknown>[] = []
  const failures: unknown[] = []
  const state = {
    role: false, userInfoMismatch: false, misleadingIDTokenRole: false, invalidUserInfoRoles: false,
    tokenAuth: 'post' as 'basic' | 'post', userInfoRequests: 0, messages, failures,
    vmCores: 2, vmMemory: 1024, vmConfigUnavailable: false,
  }
  let origin = ''

  const server = createServer((request, response) => {
    void route(request, response).catch((error: unknown) => {
      failures.push(error)
      response.writeHead(500).end()
    })
  })
  origin = 'http://127.0.0.1:' + await bind(server)

  async function route(request: IncomingMessage, response: ServerResponse) {
    const url = new URL(request.url ?? '/', origin)
    switch (url.pathname) {
      case '/.well-known/openid-configuration':
        return json(response, {
          issuer: origin,
          jwks_uri: origin + '/jwks',
          authorization_endpoint: origin + '/authorize',
          token_endpoint: origin + '/token',
          userinfo_endpoint: origin + '/userinfo',
          id_token_signing_alg_values_supported: ['RS256'],
        })
      case '/jwks':
        return json(response, { keys: [jwk] })
      case '/authorize': {
        const nonce = url.searchParams.get('nonce')
        const challenge = url.searchParams.get('code_challenge')
        const redirect = url.searchParams.get('redirect_uri')
        assert(nonce && challenge && redirect)
        assert.equal(url.searchParams.get('code_challenge_method'), 'S256')
        const code = randomUUID()
        codes.set(code, { nonce, challenge, redirect })
        const callback = new URL(redirect)
        assert.equal(callback.hostname, '127.0.0.1')
        callback.searchParams.set('code', code)
        callback.searchParams.set('state', url.searchParams.get('state') ?? '')
        return response.writeHead(302, { Location: callback.href }).end()
      }
      case '/token': {
        const form = new URLSearchParams(await body(request))
        const code = form.get('code') ?? ''
        const pending = codes.get(code)
        codes.delete(code)
        assert(pending)
        if (state.tokenAuth === 'basic') {
          const expected = 'Basic ' + Buffer.from('fixture-client:fixture-client-secret').toString('base64')
          assert.equal(request.headers.authorization, expected)
        } else {
          assert.equal(form.get('client_id'), 'fixture-client')
          assert.equal(form.get('client_secret'), 'fixture-client-secret')
        }
        assert.equal(form.get('redirect_uri'), pending.redirect)
        assert.equal(createHash('sha256').update(form.get('code_verifier') ?? '').digest('base64url'), pending.challenge)
        const idRoles = state.role || state.misleadingIDTokenRole ? ['fixture-admin'] : ['fixture-viewer']
        const idToken = await new SignJWT({ nonce: pending.nonce, name: '検証用 管理者', roles: idRoles })
          .setProtectedHeader({ alg: 'RS256', kid: jwk.kid }).setIssuer(origin).setAudience('fixture-client')
          .setSubject('fixture-oidc-subject').setIssuedAt().setExpirationTime('5m').sign(key.privateKey)
        const token = randomUUID()
        tokens.add(token)
        return json(response, { token_type: 'Bearer', access_token: token, expires_in: 300, id_token: idToken })
      }
      case '/userinfo':
        state.userInfoRequests++
        assert(tokens.has((request.headers.authorization ?? '').replace('Bearer ', '')))
        return json(response, { name: '検証用 管理者', sub: state.userInfoMismatch ? 'different-subject' : 'fixture-oidc-subject',
          roles: state.invalidUserInfoRoles ? 'fixture-admin' : state.role ? ['fixture-admin'] : ['fixture-viewer'] })
      case '/api2/json/access/permissions':
        assert.equal(request.headers.authorization, 'PVEAPIToken=fixture-token')
        return json(response, { data: { '/': { 'Sys.Audit': 1, 'VM.Audit': 1, 'Pool.Audit': 1 } } })
      case '/api2/json/cluster/status':
        return json(response, { data: [
          { type: 'cluster', name: 'fixture', 'cluster-id': 'fixture-cluster', nodes: 2, quorate: 1 },
          { type: 'node', name: 'pve-a', online: 1 }, { type: 'node', name: 'pve-b', online: 1 },
        ] })
      case '/api2/json/pools':
        return json(response, { data: [{ poolid: 'personal/alice' }, { poolid: 'shared' }] })
      case '/api2/json/cluster/resources':
        return json(response, { data: [
          { type: 'qemu', vmid: 101, node: 'pve-a', pool: 'personal/alice', status: 'stopped' },
          { type: 'qemu', vmid: 102, node: 'pve-b', pool: 'personal/alice', status: 'stopped' },
          { type: 'lxc', vmid: 103, node: 'pve-a', pool: 'personal/alice', status: 'running' },
        ] })
      case '/api2/json/nodes/pve-a/qemu/101/config':
        assert.equal(url.searchParams.get('current'), '1')
        if (state.vmConfigUnavailable) return response.writeHead(503).end()
        return json(response, { data: { digest: 'fixture', name: 'fixture-stopped', cores: state.vmCores, memory: state.vmMemory } })
      case '/api2/json/nodes/pve-b/qemu/102/config':
        assert.equal(url.searchParams.get('current'), '1')
        return json(response, { data: { digest: 'fixture', name: 'fixture-template', cores: 4, memory: 'current=2048', template: 1 } })
      case '/api/v10/webhooks/999/fixture':
        assert.equal(url.searchParams.get('wait'), 'true')
        messages.push(JSON.parse(await body(request)))
        return json(response, { id: '123456789012345679' })
      default:
        return response.writeHead(404).end()
    }
  }

  return { origin, state, close: () => new Promise<void>((resolve) => server.close(() => resolve())) }
}
