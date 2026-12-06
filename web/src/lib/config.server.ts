import '@tanstack/react-start/server-only'
import { validPointer } from './policy'

type Provider = {
  issuer: string
  discoveryUrl: string
  clientId: string
  clientSecret: string
  tokenMethod: 'client_secret_basic' | 'client_secret_post'
  roleSource: 'id_token' | 'userinfo'
  rolePointer: string
  requiredRole: string
  scopes: string[]
  userInfoUrl: string
}

function oauthUrl(raw: string): URL {
  const url = new URL(raw)
  if (url.username || url.password || url.hash ||
      (url.protocol !== 'https:' && !(process.env.QUOTA_DEV_HTTP === '1' && url.protocol === 'http:'))) {
    throw new Error('UniQUE OIDC requires HTTPS URLs')
  }
  return url
}

function providerConfig(): Provider | null {
  const issuer = process.env.UNIQUE_OIDC_ISSUER ?? ''
  const clientId = process.env.UNIQUE_OIDC_CLIENT_ID ?? ''
  const clientSecret = process.env.UNIQUE_OIDC_CLIENT_SECRET ?? ''
  const tokenMethod = process.env.UNIQUE_OIDC_TOKEN_AUTH || 'client_secret_basic'
  const roleSource = process.env.UNIQUE_OIDC_ROLE_SOURCE || 'userinfo'
  const rolePointer = process.env.UNIQUE_OIDC_ROLE_POINTER || '/roles'
  const requiredRole = process.env.UNIQUE_OIDC_REQUIRED_ROLE ?? ''
  if (!issuer || !clientId || !clientSecret || !requiredRole || !validPointer(rolePointer) ||
      (tokenMethod !== 'client_secret_basic' && tokenMethod !== 'client_secret_post') ||
      (roleSource !== 'id_token' && roleSource !== 'userinfo')) {
    return null
  }
  const issuerURL = oauthUrl(issuer)
  if (issuerURL.search) throw new Error('UNIQUE_OIDC_ISSUER must not contain a query')
  const issuerBase = issuer.replace(/\/$/, '')
  const discoveryUrl = oauthUrl(process.env.UNIQUE_OIDC_DISCOVERY_URL || issuerBase + '/.well-known/openid-configuration').href
  const userInfoUrl = roleSource === 'userinfo'
    ? oauthUrl(process.env.UNIQUE_OIDC_USERINFO_URL || issuerBase + '/userinfo').href : ''
  const extra = (process.env.UNIQUE_OIDC_EXTRA_SCOPES ?? '').trim().split(/\s+/).filter(Boolean)
  return {
    issuer, discoveryUrl, clientId, clientSecret, tokenMethod,
    roleSource, rolePointer, requiredRole, userInfoUrl, scopes: [...new Set(['openid', ...extra])],
  }
}

function readConfig() {
  const publicURL = new URL(process.env.WEB_PUBLIC_ORIGIN ?? 'http://localhost:3000')
  const allowedHTTP = ['localhost', '127.0.0.1', '[::1]'].includes(publicURL.hostname)
  if (publicURL.origin === 'null' || publicURL.pathname !== '/' || publicURL.search || publicURL.hash ||
      publicURL.username || publicURL.password ||
      (publicURL.protocol !== 'https:' && !(publicURL.protocol === 'http:' && allowedHTTP))) {
    throw new Error('WEB_PUBLIC_ORIGIN must be an HTTPS origin or HTTP loopback')
  }

  const internal = new URL(process.env.INTERNAL_API_URL ?? 'http://quota-api:8080')
  if (!['http:', 'https:'].includes(internal.protocol) || internal.username || internal.password ||
      internal.pathname !== '/' || internal.search || internal.hash) {
    throw new Error('INTERNAL_API_URL must be an HTTP(S) origin')
  }
  const databaseURL = process.env.AUTH_DATABASE_URL ?? process.env.DATABASE_URL
  const authSecret = process.env.BETTER_AUTH_SECRET ?? ''
  const internalKey = process.env.INTERNAL_API_KEY ?? ''
  if (!databaseURL || authSecret.length < 32 || internalKey.length < 32) {
    throw new Error('AUTH_DATABASE_URL and distinct secrets of at least 32 characters are required')
  }
  if (authSecret === internalKey) throw new Error('Use separate Web session and internal API secrets')

  return {
    provider: providerConfig(), databaseURL, authSecret, internalKey,
    publicOrigin: publicURL.origin, internalOrigin: internal.origin,
  }
}

let cached: ReturnType<typeof readConfig> | undefined
export function config() {
  return cached ??= readConfig()
}
