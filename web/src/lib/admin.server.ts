import '@tanstack/react-start/server-only'
import { createHash, createHmac, randomUUID } from 'node:crypto'
import { administrator } from './auth.server'
import { config } from './config.server'

const methods: Record<string, string[]> = {
  dashboard: ['GET'],
  collection: ['GET', 'POST'],
  vms: ['GET'],
  notifications: ['GET'],
  pools: ['POST', 'PUT', 'DELETE'],
  settings: ['PUT'],
}
const responseHeaders = { 'Cache-Control': 'no-store' }

function reject(status: number, error: string) {
  return Response.json({ error }, { status, headers: responseHeaders })
}

async function requestBody(request: Request): Promise<Buffer | null> {
  if (!request.body) return Buffer.alloc(0)
  const reader = request.body.getReader()
  const chunks: Uint8Array[] = []
  let size = 0
  while (true) {
    const chunk = await reader.read()
    if (chunk.done) return Buffer.concat(chunks)
    size += chunk.value.byteLength
    if (size > 8192) {
      await reader.cancel()
      return null
    }
    chunks.push(chunk.value)
  }
}

export async function forwardAdmin(request: Request, route: string) {
  if (!Object.hasOwn(methods, route) || !methods[route]?.includes(request.method)) {
    return reject(404, '管理 API が見つかりません')
  }
  const env = config()
  const write = request.method !== 'GET'
  if (write && request.headers.get('origin') !== env.publicOrigin) {
    return reject(403, '操作の送信元を確認できません')
  }

  try {
    const actor = await administrator(request.headers)
    if (!actor) return reject(401, 'UniQUE で管理者としてログインしてください')

    const target = new URL('/v1/' + route + new URL(request.url).search, env.internalOrigin)
    const body = write ? await requestBody(request) : Buffer.alloc(0)
    if (!body) return reject(413, 'リクエストが大きすぎます')
    const issuedAt = Math.floor(Date.now() / 1000)
    const expires = Math.min(issuedAt + 30, Math.floor(actor.deadline / 1000))
    if (expires <= issuedAt) return reject(401, 'セッションの有効期限が切れました')

    const claims = Buffer.from(JSON.stringify({
      issuer: actor.issuer,
      subject: actor.subject,
      sessionId: actor.sessionId,
      requestId: randomUUID(),
      caller: 'quota-web',
      aud: 'quota-api',
      scope: 'administrator',
      method: request.method,
      path: target.pathname + target.search,
      bodyHash: createHash('sha256').update(body).digest('hex'),
      iat: issuedAt,
      exp: expires,
    })).toString('base64url')
    const mac = createHmac('sha256', env.internalKey).update('quota-internal-v1.' + claims).digest('base64url')
    const response = await fetch(target, {
      method: request.method,
      body: write ? new Uint8Array(body) : undefined,
      headers: { 'X-Quota-Assertion': claims + '.' + mac, 'Content-Type': 'application/json' },
      signal: AbortSignal.timeout(12000),
      redirect: 'error',
    })
    const headers = new Headers(responseHeaders)
    const contentType = response.headers.get('Content-Type')
    if (contentType) headers.set('Content-Type', contentType)
    return new Response(response.body, { status: response.status, headers })
  } catch {
    return reject(502, '認証サービスまたは内部 API に接続できませんでした')
  }
}
