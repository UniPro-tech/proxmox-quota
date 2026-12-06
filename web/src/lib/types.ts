export type Resources = { cpu: number; memoryMiB: number; vms: number }
export type Time = string | null
export type Excess = { resource: keyof Resources; usage: number; limit: number }

export type Collection = {
  status: 'waiting' | 'ok' | 'error' | 'not_configured' | 'confirming'
  lastAttempt: Time
  lastSuccess: Time
  error: string
  stale: boolean
  intervalSeconds: number
}

export type CollectionRequest = {
  id: number
  status: 'pending' | Exclude<Collection['status'], 'waiting'>
  error: string
}

export type PoolConfig = {
  id: string
  proxmoxUser: string
  limit: Resources
}

export type Pool = PoolConfig & {
  usage: Resources | null
  collectedAt: Time
  present: boolean
  breachSince: Time
  exceeded: Excess[]
  nextReminder: Time
  nextAttempt: Time
  notificationStatus: string
}

export type Settings = {
  enabled: boolean
  reminderHours: number
  webhookConfigured: boolean
  webhookError: string
  webhookPauseUntil: Time
}

export type DashboardData = {
  collection: Collection
  pools: Pool[]
  availablePools: string[]
  settings: Settings
  provisioning?: {
    lastAttempt: Time
    error: string
    pending: number
    failures: { poolId: string; proxmoxUser: string; error: string }[] | null
  }
}

export type VM = {
  id: number
  uid?: string
  name: string
  node: string
  poolId: string
  status: string
  template: boolean
  cpu: number
  memoryMiB: number
}

export type DeliveryAttempt = {
  id: number
  deliveryId: number
  poolId: string
  proxmoxUser: string
  kind: 'initial' | 'reminder' | 'resolution'
  attempt: number
  status: string
  startedAt: string
  finishedAt: Time
  retryAt: Time
  reason: string
  messageId: string
  collectedAt: string
  exceeded: Excess[]
}

export type Page<T> = { items: T[]; hasMore: boolean }

export const limits = [
  { key: 'cpu', label: 'CPU', unit: 'vCPU' },
  { key: 'memoryMiB', label: 'メモリ', unit: 'MiB' },
  { key: 'vms', label: 'VM', unit: '台' },
] as const
