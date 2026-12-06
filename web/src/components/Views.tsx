import { useState } from 'react'
import type { FormEvent } from 'react'
import { api, number, stamp, useAPI } from '../lib/client'
import { limits } from '../lib/types'
import type { DeliveryAttempt, Page, Settings, VM } from '../lib/types'

function Pagination({ page, hasMore, setPage }: { page: number; hasMore: boolean; setPage: (n: number) => void }) {
  return (
    <div className="pagination" aria-label="ページ移動">
      <button type="button" disabled={page <= 1} onClick={() => setPage(page - 1)}>前へ</button>
      <span>{page} ページ</span>
      <button type="button" disabled={!hasMore} onClick={() => setPage(page + 1)}>次へ</button>
    </div>
  )
}

export function VMInventory({ revision }: { revision: number }) {
  const [query, setQuery] = useState('')
  const [page, setPage] = useState(1)
  const params = new URLSearchParams({ q: query, page: String(page) })
  const { data, error, loading } = useAPI<Page<VM>>('vms?' + params, revision)

  function filter(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const fields = new FormData(event.currentTarget)
    setQuery(String(fields.get('query') ?? '').trim())
    setPage(1)
  }

  return (
    <div className="panel">
      <div className="panel-heading">
        <h2>VM 一覧</h2>
        <form className="search" onSubmit={filter}>
          <input type="search" name="query" aria-label="VMID、名前、ノード、Pool で検索" placeholder="VMID、名前、ノード、Pool" maxLength={255} />
          <button type="submit">検索</button>
        </form>
      </div>
      {loading && <p className="notice" role="status">VM 一覧を読み込み中…</p>}
      {error && <p className="notice error" role="alert">{error}</p>}
      {data && (data.items.length === 0 ? <p className="empty">表示できる VM がありません。</p> :
        <div className="table-wrap"><table>
          <thead><tr><th scope="col">VMID</th><th scope="col">名前</th><th scope="col">ノード</th><th scope="col">所属 Pool</th>
            <th scope="col">状態</th><th scope="col">CPU (vCPU)</th><th scope="col">メモリ (MiB)</th></tr></thead>
          <tbody>{data.items.map((vm) => (
            <tr key={vm.id}>
              <th scope="row">{vm.id}</th><td>{vm.name || '—'}</td><td>{vm.node}</td><td>{vm.poolId || '未所属'}</td>
              <td>{vm.template ? 'テンプレート'
                : vm.status === 'running' ? '稼働中' : vm.status === 'stopped' ? '停止中' : (vm.status === 'unknown' ? '不明' : vm.status || '不明')}</td>
              <td>{number.format(vm.cpu)}</td><td>{number.format(vm.memoryMiB)}</td>
            </tr>
          ))}</tbody>
        </table></div>)}
      <Pagination page={page} hasMore={data?.hasMore ?? false} setPage={setPage} />
    </div>
  )
}

const statusLabels: Record<string, { label: string; tone: string }> = {
  sent: { label: '送信成功', tone: 'green' }, sending: { label: '送信中', tone: 'neutral' },
  retry: { label: '送信失敗・再試行', tone: 'amber' }, failed: { label: '送信失敗', tone: 'red' },
  unknown: { label: '送信結果不明', tone: 'amber' }, blocked: { label: 'Webhook 拒否', tone: 'red' },
}

const deliveryKindLabels: Record<DeliveryAttempt['kind'], string> = {
  initial: '初回通知', reminder: '継続通知', resolution: '解消通知',
}

export function DeliveryHistory({ revision }: { revision: number }) {
  const [page, setPage] = useState(1)
  const { data, error, loading } = useAPI<Page<DeliveryAttempt>>('notifications?page=' + page, revision)

  return (
    <div className="panel">
      <div className="panel-heading"><h2>Discord 送信履歴</h2></div>
      {loading && <p className="notice" role="status">送信履歴を読み込み中…</p>}
      {error && <p className="notice error" role="alert">{error}</p>}
      {data && (data.items.length === 0 ? <p className="empty">送信履歴はありません。</p> :
        <div className="table-wrap"><table>
          <thead><tr><th scope="col">開始 / 終了</th><th scope="col">Pool / 所有者</th><th scope="col">種別</th>
            <th scope="col">結果 / 理由</th><th scope="col">送信内容</th></tr></thead>
          <tbody>{data.items.map((attempt) => {
            const status = statusLabels[attempt.status]
            return (
              <tr key={attempt.id}>
                <td>{stamp(attempt.startedAt)}<span className="secondary">{stamp(attempt.finishedAt)}</span></td>
                <th scope="row">{attempt.poolId}<span className="secondary">{attempt.proxmoxUser}</span></th>
                <td>{deliveryKindLabels[attempt.kind]}
                  <span className="secondary">通知 #{attempt.deliveryId} · 試行 {attempt.attempt}</span></td>
                <td>
                  <span className={`badge ${status?.tone ?? 'neutral'}`}>{status?.label ?? attempt.status}</span>
                  {attempt.messageId && <span className="secondary">メッセージ {attempt.messageId}</span>}
                  {attempt.reason && <span className="secondary">{attempt.reason}</span>}
                  {attempt.retryAt && <span className="secondary">試行時の再試行予定 {stamp(attempt.retryAt)}</span>}
                </td>
                <td>
                  {attempt.exceeded.map((metric) => {
                    const field = limits.find((item) => item.key === metric.resource)
                    return <span className="secondary" key={metric.resource}>{field?.label} {number.format(metric.usage)} / {number.format(metric.limit)} {field?.unit}</span>
                  })}
                  <span className="secondary">集計 {stamp(attempt.collectedAt)}</span>
                </td>
              </tr>
            )
          })}</tbody>
        </table></div>)}
      <Pagination page={page} hasMore={data?.hasMore ?? false} setPage={setPage} />
    </div>
  )
}

export function NotificationSettings({ settings, refresh }: { settings: Settings; refresh: () => void }) {
  const [error, setError] = useState('')
  const [saved, setSaved] = useState(false)
  const [busy, setBusy] = useState(false)

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    setBusy(true)
    setSaved(false)
    setError('')
    const values = new FormData(event.currentTarget)
    try {
      await api('settings', { method: 'PUT', body: JSON.stringify({
        enabled: values.get('enabled') === 'on',
        reminderHours: Number(values.get('reminderHours')),
      }) })
      setSaved(true)
      refresh()
    } catch (err) {
      setError((err as Error).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="panel editor">
      <div className="panel-heading"><h2>Discord 通知設定</h2></div>
      <dl className="integration-status">
        <div><dt>Webhook</dt><dd>{settings.webhookConfigured ? '設定済み' : 'サーバーで設定が必要'}</dd></div>
      </dl>
      {settings.webhookError && <p className="notice error" role="alert">{settings.webhookError}</p>}
      {settings.webhookPauseUntil && new Date(settings.webhookPauseUntil).getTime() > Date.now() &&
        <p className="notice">レート制限による配信保留 {stamp(settings.webhookPauseUntil)} まで</p>}
      <form onSubmit={save} key={`${settings.enabled}-${settings.reminderHours}`}>
        <fieldset disabled={busy}>
          <div className="form-grid">
            <label className="check-label"><input type="checkbox" name="enabled" defaultChecked={settings.enabled}
              disabled={!settings.webhookConfigured && !settings.enabled} /> Discord 通知を有効にする</label>
            <label>継続通知の間隔 (時間)
              <input name="reminderHours" type="number" min="1" max="8760" step="1" required defaultValue={settings.reminderHours} />
            </label>
          </div>
          {error && <p className="notice error" role="alert">{error}</p>}
          {saved && <p className="notice success" role="status">通知設定を保存しました。</p>}
          <div className="actions"><button type="submit" className="primary">{busy ? '保存中…' : '保存'}</button></div>
        </fieldset>
      </form>
    </section>
  )
}
