import { queryOptions } from '@tanstack/react-query'
import type { Catalog, Detail, Operation, Point, Policy, User, VM } from './types'

export class APIError extends Error {
  constructor(readonly status: number, readonly code: string, message: string) {
    super(message)
  }
}

export async function api<T>(path: string, init?: RequestInit): Promise<T> {
  const headers = new Headers(init?.headers)
  if (init?.body) headers.set('Content-Type', 'application/json')
  const response = await fetch(path, { ...init, headers, credentials: 'same-origin' })
  const data = await response.json().catch(() => null)
  if (!response.ok || data === null) {
    throw new APIError(response.status, data?.code ?? 'request_failed', data?.error ?? 'サービスに接続できませんでした')
  }
  return data as T
}

export const meQuery = queryOptions({
  queryKey: ['me'],
  queryFn: ({ signal }) => api<User>('/api/me', { signal }),
  refetchInterval: 5000,
})
export const catalogQuery = queryOptions({
  queryKey: ['catalog'],
  queryFn: ({ signal }) => api<Catalog>('/api/catalog', { signal }),
  staleTime: 10_000,
})
export const vmsQuery = queryOptions({
  queryKey: ['vms'],
  queryFn: ({ signal }) => api<VM[]>('/api/vms', { signal }),
  refetchInterval: 4000,
})
export const vmQuery = (id: number) => queryOptions({
  queryKey: ['vm', id],
  queryFn: ({ signal }) => api<Detail>('/api/vms/' + id, { signal }),
  refetchInterval: query => query.state.data?.busy || query.state.data?.state === 'pending' ? 1800 : 6000,
})
export const operationsQuery = (vmId?: number, before?: number) => queryOptions({
  queryKey: ['operations', vmId, before],
  queryFn: ({ signal }) => {
    const query = new URLSearchParams()
    if (vmId) query.set('vmId', String(vmId))
    if (before) query.set('before', String(before))
    return api<Operation[]>('/api/operations?' + query, { signal })
  },
  refetchInterval: before ? false : 2500,
})
export const metricsQuery = (id: number) => queryOptions({
  queryKey: ['metrics', id],
  queryFn: ({ signal }) => api<Point[]>('/api/vms/' + id + '/metrics', { signal }),
  refetchInterval: 30_000,
})
export const usersQuery = queryOptions({
  queryKey: ['users'],
  queryFn: ({ signal }) => api<User[]>('/api/admin/users', { signal }),
})
export const policyQuery = queryOptions({
  queryKey: ['policy'],
  queryFn: ({ signal }) => api<Policy>('/api/admin/policy', { signal }),
})
export const adminCatalogQuery = queryOptions({
  queryKey: ['admin-catalog'],
  queryFn: ({ signal }) => api<Catalog>('/api/admin/catalog', { signal }),
})
export type OperationInput = Record<string, string | number | boolean | string[]>

export function postOperation(data: OperationInput, requestId: string, vmId?: number) {
  return api<Operation>(vmId ? '/api/vms/' + vmId + '/operations' : '/api/vms', {
    method: 'POST',
    headers: { 'Idempotency-Key': requestId },
    body: JSON.stringify(data),
  })
}

export function logIn() {
  return api<{ url: string }>('/api/auth/sign-in/social', { method: 'POST', body: '{}' })
}

export async function logOut() {
  const response = await fetch('/api/auth/sign-out', { method: 'POST' })
  if (!response.ok) throw new Error('ログアウトできませんでした')
}
