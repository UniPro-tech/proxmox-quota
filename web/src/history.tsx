import { useQuery } from '@tanstack/react-query'
import { History } from 'lucide-react'
import { useState } from 'react'
import { operationsQuery } from './api'
import { actionLabel, date } from './format'
import { Badge, Blank, Button, ErrorMessage, Loading, Panel } from './ui'

export function Operations({ vmId }: { vmId?: number }) {
  const [pages, setPages] = useState<number[]>([])
  const query = useQuery(operationsQuery(vmId, pages.at(-1)))
  return <Panel title="操作履歴">
    <ErrorMessage error={query.error} />
    {query.isPending ? <Loading /> : query.data?.length ? <div className="table-scroll"><table>
      <thead><tr><th>受付日時</th><th>操作</th><th>操作者</th><th>状態</th><th>処理結果</th></tr></thead>
      <tbody>{query.data.map(op => <tr key={op.id}>
        <td>{date(op.createdAt)}</td>
        <td><strong>{actionLabel[op.action] ?? op.action}</strong>{!vmId && op.vmId && <small className="cell-note">VMID {op.vmId}</small>}</td>
        <td>{op.actor}</td><td><Badge type="operation" state={op.state} /></td>
        <td>{op.message || '—'}{op.upid && <code className="upid" title={op.upid}>{op.upid}</code>}</td>
      </tr>)}</tbody>
    </table></div> : <Blank><History size={24} />操作履歴はありません</Blank>}
    {(pages.length > 0 || query.data?.length === 75) && <div className="padded toolbar">
      <Button className="button secondary" disabled={!pages.length} onClick={() => setPages(p => p.slice(0, -1))}>新しい履歴</Button>
      <Button className="button secondary" disabled={query.data?.length !== 75}
        onClick={() => { const last = query.data?.at(-1); if (last) setPages(p => [...p, last.id]) }}>古い履歴</Button>
    </div>}
  </Panel>
}

export function HistoryPage() {
  return <><div className="page-head"><div><h1>操作履歴</h1><p>Proxmox VE のタスクと処理結果</p></div></div><Operations /></>
}
