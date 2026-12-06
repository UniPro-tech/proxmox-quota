import { spawn, execFile } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { mkdtemp, rm } from 'node:fs/promises'
import { createServer } from 'node:net'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { setTimeout as delay } from 'node:timers/promises'
import { promisify } from 'node:util'
import pg from '../auth/node_modules/pg/esm/index.mjs'
import { oidcClient, oidcSecret } from './fixtures.mjs'

const root = fileURLToPath(new URL('..', import.meta.url))
const exec = promisify(execFile)

async function port() {
  const server = createServer()
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  const result = server.address().port
  await new Promise(resolve => server.close(resolve))
  return result
}

export async function waitFor(check, message, timeout = 20_000) {
  const deadline = Date.now() + timeout
  let last
  let remaining
  while ((remaining = deadline - Date.now()) > 0) {
    try {
      const result = await check(remaining)
      if (result) return result
    } catch (error) { last = error }
    await delay(Math.max(0, Math.min(160, deadline - Date.now())))
  }
  throw new Error(message + (last ? ' (' + last.message + ')' : ''))
}

export async function runtime(oidc, pve, options = {}) {
  if (!process.env.TEST_DATABASE_URL) throw new Error('Set TEST_DATABASE_URL to a disposable PostgreSQL server')
  const temp = await mkdtemp(join(tmpdir(), 'proxmox-webui-'))
  const admin = new pg.Pool({ connectionString: process.env.TEST_DATABASE_URL, connectionTimeoutMillis: 4000 })
  const name = 'portal_test_' + randomBytes(6).toString('hex')
  let created = false
  let logs = ''
  const children = []
  const authPort = await port()
  const webPort = options.port ?? await port()
  const origin = 'http://localhost:' + webPort
  const endpoint = 'http://127.0.0.1:' + authPort
  const key = randomBytes(32).toString('hex')
  let database

  function start(command, args, cwd, env) {
    const child = spawn(command, args, { cwd, env: { ...process.env, ...env }, stdio: ['ignore', 'pipe', 'pipe'] })
    child.on('error', err => { logs += err.message + '\n' })
    for (const stream of [child.stdout, child.stderr]) stream.on('data', chunk => { logs = (logs + chunk).slice(-16000) })
    children.push(child)
    return child
  }
  async function stop(child) {
    if (!child.pid || child.exitCode !== null || child.signalCode !== null) return
    child.kill('SIGTERM')
    await Promise.race([new Promise(resolve => child.once('exit', resolve)), delay(2500)])
    if (child.exitCode === null && child.signalCode === null) {
      child.kill('SIGKILL')
      await new Promise(resolve => child.once('exit', resolve))
    }
  }
  async function close() {
    const errors = []
    const steps = [
      async () => {
        for (const result of await Promise.allSettled(children.map(stop))) {
          if (result.status === 'rejected') errors.push(result.reason)
        }
      },
      async () => { if (created) await admin.query('DROP DATABASE ' + name + ' WITH (FORCE)') },
      () => admin.end(),
      () => rm(temp, { recursive: true, force: true }),
    ]
    for (const step of steps) {
      try {
        await step()
      } catch (error) {
        errors.push(error)
      }
    }
    if (errors.length) throw new AggregateError(errors, 'Portal test cleanup failed')
  }
  try {
    await admin.query('CREATE DATABASE ' + name)
    created = true
    const db = new URL(process.env.TEST_DATABASE_URL)
    db.pathname = '/' + name
    database = db.href
    const binary = join(temp, 'portal')
    await exec('go', ['build', '-o', binary, './cmd/portal'], { cwd: join(root, 'backend') })
    const authEnv = {
      AUTH_DATABASE_URL: database,
      AUTH_PORT: String(authPort), AUTH_HOST: '127.0.0.1',
      INTERNAL_API_KEY: key, BETTER_AUTH_SECRET: randomBytes(32).toString('hex'),
      WEB_PUBLIC_ORIGIN: origin,
      UNIQUE_OIDC_ISSUER: oidc.origin, UNIQUE_OIDC_DISCOVERY_URL: '', UNIQUE_OIDC_USERINFO_URL: '',
      UNIQUE_OIDC_CLIENT_ID: oidcClient, UNIQUE_OIDC_CLIENT_SECRET: oidcSecret,
      UNIQUE_OIDC_ADMIN_ROLE: 'administrator', UNIQUE_OIDC_USER_ROLE: 'member',
      UNIQUE_OIDC_EXTRA_SCOPES: '', UNIQUE_OIDC_TOKEN_AUTH: 'client_secret_basic',
      AUTH_SESSION_SECONDS: '600',
      ...options.authEnv,
    }
    const startAuth = () => start(process.execPath, ['server.mjs'], join(root, 'auth'), authEnv)
    let auth = startAuth()
    const portal = start(binary, [], join(root, 'backend'), {
      LISTEN_ADDR: '127.0.0.1:' + webPort, WEB_DIR: join(root, 'web', 'dist'),
      WEB_PUBLIC_ORIGIN: origin, AUTH_INTERNAL_URL: endpoint, INTERNAL_API_KEY: key,
      UNIQUE_OIDC_ISSUER: oidc.origin, DATABASE_URL: database, CONSOLE_RECHECK_SECONDS: '1',
      PROXMOX_URL: pve.origin, PROXMOX_TOKEN: pve.token, PROXMOX_POOL: pve.pool ?? 'fixture',
    })
    await waitFor(async remaining => {
      if (portal.exitCode !== null) throw new Error(logs)
      const signal = AbortSignal.timeout(remaining)
      const results = await Promise.all([fetch(origin + '/healthz', { signal }), fetch(endpoint + '/healthz', { signal })])
      return results.every(r => r.ok)
    }, 'portal startup', 7000)
    async function restartAuth() {
      await stop(auth)
      auth = startAuth()
      await waitFor(async remaining => (await fetch(endpoint + '/healthz', {
        signal: AbortSignal.timeout(remaining),
      })).ok, 'auth restart', 7000)
    }
    return { origin, database, close, restartAuth, logs: () => logs }
  } catch (error) {
    let cleanupError
    try {
      await close()
    } catch (failure) {
      cleanupError = failure
    }
    const startup = new Error(error.message + '\n' + logs, { cause: error })
    if (cleanupError) {
      const details = cleanupError.errors.map(error => error.message ?? String(error)).join('\n')
      throw new AggregateError([startup, ...cleanupError.errors],
        startup.message + '\n' + cleanupError.message + '\n' + details, { cause: error })
    }
    throw startup
  }
}
