import { useEffect, useState } from 'react'
import type { Time } from './types'

export async function api<T>(path: string, init?: RequestInit): Promise<T> {
  const response = await fetch('/api/admin/' + path, {
    ...init,
    cache: 'no-store',
    headers: init?.body ? { 'Content-Type': 'application/json' } : undefined,
  })
  if (!response.ok) {
    const payload = await response.json().catch(() => null)
    throw new Error(payload?.error ?? '管理 API への接続に失敗しました')
  }
  if (response.status === 204) return undefined as T
  return response.json()
}

export function useAPI<T>(path: string | null, revision: number) {
  const [state, setState] = useState<{ data?: T; error?: string; path?: string; revision?: number }>({})
  useEffect(() => {
    if (!path) return
    const controller = new AbortController()
    api<T>(path, { signal: controller.signal }).then(
      (data) => {
        if (!controller.signal.aborted) setState({ data, path, revision })
      },
      (err: unknown) => {
        if (!controller.signal.aborted) {
          const error = err instanceof Error ? err.message : 'データを取得できませんでした'
          setState((prior) => ({ data: prior.path === path ? prior.data : undefined, error, path, revision }))
        }
      },
    )
    return () => controller.abort()
  }, [path, revision])
  return { data: state.path === path ? state.data : undefined, error: state.path === path ? state.error : undefined,
    loading: path !== null && (state.path !== path || state.revision !== revision) }
}

const japanDate = new Intl.DateTimeFormat('ja-JP', {
  timeZone: 'Asia/Tokyo', year: 'numeric', month: '2-digit', day: '2-digit',
  hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23',
})
export const number = new Intl.NumberFormat('ja-JP')

export function stamp(value: Time) {
  return value ? japanDate.format(new Date(value)) + ' JST' : '—'
}
