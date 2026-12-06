import { createFileRoute } from '@tanstack/react-router'
import { createServerFn } from '@tanstack/react-start'
import { getRequest, setResponseHeader } from '@tanstack/react-start/server'
import { useState } from 'react'
import { Monitor } from '../components/Monitor'
import { administrator } from '../lib/auth.server'
import { config } from '../lib/config.server'

const viewer = createServerFn({ method: 'GET' }).handler(async () => {
  setResponseHeader('Cache-Control', 'no-store')
  const configured = config().provider !== null
  try {
    const actor = await administrator(getRequest().headers)
    return { configured, actor: actor ? { name: actor.name, expiresAt: new Date(actor.deadline).toISOString() } : null,
      unavailable: false }
  } catch {
    return { configured, actor: null, unavailable: true }
  }
})

export const Route = createFileRoute('/')({
  validateSearch: (search: Record<string, unknown>) => ({
    loginError: search.loginError === true || search.loginError === 'true' || typeof search.error === 'string' ? true : undefined,
  }),
  loader: () => viewer(),
  component: Home,
})

function Home() {
  const { configured, actor, unavailable } = Route.useLoaderData()
  const { loginError } = Route.useSearch()
  return actor ? <Monitor actor={actor} /> : <Login configured={configured} authError={loginError ?? false} unavailable={unavailable} />
}

function Login({ configured, authError, unavailable }: { configured: boolean; authError: boolean; unavailable: boolean }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function login() {
    setBusy(true)
    setError('')
    try {
      const response = await fetch('/api/auth/sign-in/social', { method: 'POST' })
      const data = await response.json()
      if (!response.ok || typeof data.url !== 'string') throw new Error()
      window.location.assign(data.url)
    } catch {
      setError('UniQUE に接続できませんでした。接続情報を確認してください。')
      setBusy(false)
    }
  }

  return (
    <main className="login-page">
      <article className="login-card">
        <div className="brand"><span className="brand-mark" aria-hidden="true">PQ</span> Proxmox Quota</div>
        <h1>リソース監視</h1>
        <p>個人 Pool の割当量と上限を確認できます。</p>
        {!configured && <p className="notice" role="status">UniQUE OIDC の接続情報を設定するとログインできます。</p>}
        {unavailable && <p className="notice error" role="alert">認証データベースに接続できません。</p>}
        {(error || authError) && <p className="notice error" role="alert">
          {error || 'UniQUE の認証または管理者ロールの確認に失敗しました。'}
        </p>}
        <button type="button" className="primary" onClick={login} disabled={!configured || unavailable || busy}>
          {busy ? 'UniQUE に接続中…' : 'UniQUE でログイン'}
        </button>
      </article>
    </main>
  )
}
