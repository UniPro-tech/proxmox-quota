import { useState } from 'react'
import { number, stamp, useAPI } from '../lib/client'
import { limits } from '../lib/types'
import type { DeliveryAttempt, Page, Settings } from '../lib/types'

const statusLabels: Record<string, { label: string; tone: string }> = {
  sent: { label: '送信成功', tone: 'green' }, sending: { label: '送信中', tone: 'neutral' },
  retry: { label: '送信失敗・再試行', tone: 'amber' }, failed: { label: '送信失敗', tone: 'red' },
  unknown: { label: '送信結果不明', tone: 'amber' }, blocked: { label: 'Webhook 拒否', tone: 'red' },
}

const deliveryKindLabels: Record<DeliveryAttempt['kind'], string> = {
  initial: '初回通知', reminder: '継続通知', resolution: '解消通知',
}

export function DeliveryHistory({ revision, settings }: { revision: number; settings?: Settings }) {
  const [page, setPage] = useState(1)
  const { data, error, loading } = useAPI<Page<DeliveryAttempt>>('notifications?page=' + page, revision)

  return (
    <>
      {settings?.webhookError && <p className="notice error" role="alert">{settings.webhookError}</p>}
      {settings?.webhookPauseUntil && new Date(settings.webhookPauseUntil).getTime() > Date.now() &&
        <p className="notice">レート制限による配信保留 {stamp(settings.webhookPauseUntil)} まで</p>}
      {loading && !data && <p className="notice" role="status">送信履歴を読み込み中…</p>}
      {error && <p className="notice error" role="alert">{error}</p>}
      {data && (data.items.length === 0 ? <p className="empty">送信履歴はありません。</p> :
        <div className="table-wrap" role="region" aria-label="Discord 送信履歴" tabIndex={0}>
          <table>
            <thead>
              <tr>
                <th scope="col">開始時刻</th>
                <th scope="col">Pool / 所有者</th>
                <th scope="col">種別</th>
                <th scope="col">結果</th>
              </tr>
            </thead>
            <tbody>{data.items.map((attempt) => {
              const status = statusLabels[attempt.status]
              return (
                <tr key={attempt.id}>
                  <td className="timestamp">{stamp(attempt.startedAt)}</td>
                  <th scope="row" className="id-cell">
                    {attempt.poolId}<span className="secondary">{attempt.proxmoxUser}</span>
                  </th>
                  <td className="delivery-kind">{deliveryKindLabels[attempt.kind]}</td>
                  <td>
                    <span className={`badge ${status?.tone ?? 'neutral'}`}>{status?.label ?? attempt.status}</span>
                    {attempt.reason && <span className="secondary">{attempt.reason}</span>}
                    <details className="row-details">
                      <summary>詳細</summary>
                      <ul className="detail-list">
                        <li>通知 #{attempt.deliveryId} · 試行 {attempt.attempt}</li>
                        {attempt.finishedAt && <li>終了 {stamp(attempt.finishedAt)}</li>}
                        {attempt.messageId && <li>メッセージ ID {attempt.messageId}</li>}
                        {attempt.retryAt && <li>試行時の再試行予定 {stamp(attempt.retryAt)}</li>}
                        {attempt.exceeded.map((metric) => {
                          const field = limits.find((item) => item.key === metric.resource)
                          return (
                            <li key={metric.resource}>
                              {field?.label} {number.format(metric.usage)} / {number.format(metric.limit)} {field?.unit}
                            </li>
                          )
                        })}
                        <li>集計 {stamp(attempt.collectedAt)}</li>
                      </ul>
                    </details>
                  </td>
                </tr>
              )
            })}</tbody>
          </table>
        </div>)}
      {(page > 1 || data?.hasMore) && (
        <div className="pagination" aria-label="ページ移動">
          <button type="button" disabled={page === 1} onClick={() => setPage(page - 1)}>前へ</button>
          <span>{page} ページ</span>
          <button type="button" disabled={!data?.hasMore} onClick={() => setPage(page + 1)}>次へ</button>
        </div>
      )}
    </>
  )
}
