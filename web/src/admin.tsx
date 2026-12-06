import { Dialog } from '@base-ui/react/dialog'
import { Tabs } from '@base-ui/react/tabs'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Settings2, Users } from 'lucide-react'
import { useState } from 'react'
import type { FormEvent } from 'react'
import { adminCatalogQuery, api, meQuery, policyQuery, usersQuery } from './api'
import { bytes, date, formNumber, GiB, MiB } from './format'
import { Operations } from './history'
import type { Allocation, Catalog, Policy, Resource, User } from './types'
import { Blank, Button, ErrorMessage, Field, Loading, Modal, Panel } from './ui'

function QuotaEditor({ account }: { account: User }) {
  const [open, setOpen] = useState(false)
  const cache = useQueryClient()
  const limit = account.quota.limit
  const mutation = useMutation({
    mutationFn: (data: Allocation) => api('/api/admin/users/' + account.id + '/quota', { method: 'PUT', body: JSON.stringify(data) }),
    onSuccess: () => {
      void cache.invalidateQueries({ queryKey: ['users'] })
      void cache.invalidateQueries({ queryKey: ['me'] })
      void cache.invalidateQueries({ queryKey: ['operations'] })
      setOpen(false)
    },
  })
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = new FormData(event.currentTarget)
    mutation.mutate({ vms: formNumber(form, 'vms'), vcpu: formNumber(form, 'vcpu'),
      memoryMiB: formNumber(form, 'memoryMiB'), diskBytes: Math.round(formNumber(form, 'diskGiB') * GiB) })
  }
  return <Modal open={open} onChange={value => { if (!mutation.isPending) { setOpen(value); mutation.reset() } }}
    label={<><Settings2 size={15} />上限を設定</>} title={account.name + ' の上限'} description="停止中の VM と取り外し済みディスクも割り当てに含まれます。">
    <form onSubmit={submit}>
      <div className="form-grid">
        <Field label="VM 台数"><input name="vms" type="number" min={0} defaultValue={limit.vms} required /></Field>
        <Field label="合計 vCPU"><input name="vcpu" type="number" min={0} defaultValue={limit.vcpu} required /></Field>
        <Field label="合計メモリ (MiB)"><input name="memoryMiB" type="number" min={0} defaultValue={limit.memoryMiB} required /></Field>
        <Field label="合計ディスク (GiB)"><input name="diskGiB" type="number" min={0} step="any" defaultValue={limit.diskBytes / GiB} required /></Field>
      </div>
      <ErrorMessage error={mutation.error} />
      <div className="dialog-actions"><Dialog.Close className="button secondary">キャンセル</Dialog.Close>
        <Button type="submit" className="button primary" disabled={mutation.isPending}>上限を保存</Button></div>
    </form>
  </Modal>
}

function UserTable() {
  const query = useQuery(usersQuery)
  return <Panel title="ユーザーとリソース上限">
    <ErrorMessage error={query.error} />
    {query.isPending ? <Loading /> : query.data?.length ? <div className="table-scroll"><table>
      <thead><tr><th>ユーザー</th><th>最終確認ロール</th><th>VM 台数</th><th>vCPU</th><th>メモリ</th><th>ディスク</th><th aria-label="上限の編集" /></tr></thead>
      <tbody>{query.data.map(user => {
        const { used, limit, reserved } = user.quota
        return <tr key={user.id}>
          <td><strong>{user.name}</strong><small className="cell-note identity" title={user.issuer + ' / ' + user.subject}>{user.subject}</small></td>
          <td>{user.role === 'admin' ? '管理者' : '一般ユーザー'}<small className="cell-note">{date(user.lastSeen)}</small></td>
          <td>{used.vms} / {limit.vms}{reserved.vms > 0 && <small className="cell-note">予約 {reserved.vms}</small>}</td>
          <td>{used.vcpu} / {limit.vcpu}{reserved.vcpu > 0 && <small className="cell-note">予約 {reserved.vcpu}</small>}</td>
          <td>{bytes(used.memoryMiB * MiB)} / {bytes(limit.memoryMiB * MiB)}{reserved.memoryMiB > 0 && <small className="cell-note">予約 {bytes(reserved.memoryMiB * MiB)}</small>}</td>
          <td>{bytes(used.diskBytes)} / {bytes(limit.diskBytes)}{reserved.diskBytes > 0 && <small className="cell-note">予約 {bytes(reserved.diskBytes)}</small>}</td>
          <td><QuotaEditor account={user} /></td>
        </tr>
      })}</tbody>
    </table></div> : <Blank><Users size={24} />ユーザーが見つかりません</Blank>}
  </Panel>
}

const resourceName = { node: 'ノード', storage: 'ストレージ', network: 'ネットワーク', iso: 'ISO', template: 'テンプレート' }
const resourceKey = (r: Resource) => JSON.stringify([r.kind, r.node, r.id])

function PolicyEditor({ policy, catalog }: { policy: Policy; catalog: Catalog }) {
  const cache = useQueryClient()
  const [selected, setSelected] = useState(() => new Map(policy.entries.map(r => [resourceKey(r), r])))
  const mutation = useMutation({
    mutationFn: () => api('/api/admin/policy', {
      method: 'PUT', body: JSON.stringify({ revision: policy.revision, entries: [...selected.values()] }),
    }),
    onSuccess: () => {
      for (const key of ['catalog', 'operations', 'vm']) void cache.invalidateQueries({ queryKey: [key] })
      return cache.invalidateQueries({ queryKey: ['policy'] })
    },
  })
  function toggle(item: Resource, checked: boolean) {
    const key = resourceKey(item)
    setSelected(old => {
      const next = new Map(old)
      if (checked) {
        next.set(key, item)
      } else {
        next.delete(key)
        if (item.kind === 'node') {
          for (const [k, r] of next) if (r.node === item.node) next.delete(k)
        }
      }
      return next
    })
  }
  const activeNodes = new Set(catalog.nodes.map(n => n.id))
  const offline = policy.entries.filter(r => r.kind === 'node' && !activeNodes.has(r.node))
  return <Panel title="一般ユーザーへの公開範囲" action={<span className="muted">Proxmox VE {catalog.version}</span>}>
    <form className="padded form-stack" onSubmit={event => { event.preventDefault(); mutation.mutate() }}>
      {catalog.nodes.map(node => {
        const root: Resource = { kind: 'node', node: node.id, id: node.id }
        const published = selected.has(resourceKey(root))
        const groups = [
          { kind: 'storage' as const, items: node.storage.map(s => ({ id: s.id, name: s.id + ' · ' + s.content.join(', ') })) },
          { kind: 'network' as const, items: node.networks.map(id => ({ id, name: id })) },
          { kind: 'iso' as const, items: node.isos.map(id => ({ id, name: id })) },
          { kind: 'template' as const, items: node.templates.map(t => ({ id: String(t.id), name: t.name + ' (' + t.id + ')' })) },
        ]
        return <section className="policy-node" key={node.id}>
          <label className="check policy-node-name"><input type="checkbox" checked={published} disabled={mutation.isPending} onChange={e => toggle(root, e.target.checked)} />
            <strong>{node.id}</strong><span className="muted">ノードを公開</span></label>
          <div className="policy-grid">{groups.map(group => {
            const available = new Set(group.items.map(item => item.id))
            const items = [...group.items, ...policy.entries.filter(r => r.node === node.id && r.kind === group.kind && !available.has(r.id))
              .map(r => ({ id: r.id, name: r.id + ' (利用不可)' }))]
            return <fieldset key={group.kind} disabled={!published || mutation.isPending}>
              <legend>{resourceName[group.kind]}</legend>
              {items.length ? items.map(item => {
                const r: Resource = { kind: group.kind, id: item.id, node: node.id }
                return <label className="check" key={item.id}><input type="checkbox" checked={selected.has(resourceKey(r))}
                  onChange={e => toggle(r, e.target.checked)} /><span>{item.name}</span></label>
              }) : <span className="muted">なし</span>}
            </fieldset>
          })}</div>
        </section>
      })}
      {offline.map(r => <label key={r.id} className="check"><input type="checkbox" checked={selected.has(resourceKey(r))} disabled={mutation.isPending} onChange={e => toggle(r, e.target.checked)} />{r.id} (オフライン)</label>)}
      {!catalog.nodes.length && !offline.length && <Blank>利用できるノードがありません</Blank>}
      <ErrorMessage error={mutation.error} />
      <div className="form-actions"><Button type="submit" className="button primary" disabled={mutation.isPending}>公開範囲を保存</Button></div>
    </form>
  </Panel>
}

function PolicyPanel() {
  const policy = useQuery(policyQuery)
  const catalog = useQuery(adminCatalogQuery)
  if (policy.isPending || catalog.isPending) return <Loading />
  if (!policy.data || !catalog.data) return <ErrorMessage error={policy.error ?? catalog.error} />
  return <PolicyEditor key={policy.data.revision} policy={policy.data} catalog={catalog.data} />
}

export function AdminPage() {
  const me = useQuery(meQuery)
  if (me.data?.role !== 'admin') return <Blank>管理者権限が必要です</Blank>
  return <>
    <div className="page-head"><div><h1>管理</h1><p>利用者の上限、公開範囲、管理対象の操作履歴</p></div></div>
    <Tabs.Root defaultValue="users">
      <Tabs.List className="tabs" aria-label="管理メニュー">
        <Tabs.Tab value="users">ユーザー</Tabs.Tab><Tabs.Tab value="policy">公開リソース</Tabs.Tab><Tabs.Tab value="history">操作履歴</Tabs.Tab>
      </Tabs.List>
      <Tabs.Panel value="users"><UserTable /></Tabs.Panel>
      <Tabs.Panel value="policy"><PolicyPanel /></Tabs.Panel>
      <Tabs.Panel value="history"><Operations /></Tabs.Panel>
    </Tabs.Root>
  </>
}
