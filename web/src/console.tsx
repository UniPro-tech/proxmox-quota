import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { ArrowLeft, Keyboard, Monitor, Plug, Unplug } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import type RFB from '@novnc/novnc'
import { api, vmQuery } from './api'
import { Button, ErrorMessage } from './ui'

type ConsoleGrant = { path: string; password: string }
type Status = 'starting' | 'connected' | 'closed' | 'idle'
const statusText: Record<Status, string> = { starting: '接続中', connected: '接続済み', closed: '切断済み', idle: '未接続' }

export function ConsolePage({ id }: { id: number }) {
  const detail = useQuery(vmQuery(id))
  const [attempt, setAttempt] = useState(1)
  const [status, setStatus] = useState<Status>('starting')
  const [error, setError] = useState<unknown>(null)
  const target = useRef<HTMLDivElement>(null)
  const rfb = useRef<RFB | null>(null)

  useEffect(() => {
    if (!attempt || !target.current) return
    const element = target.current
    const controller = new AbortController()
    let active: RFB | null = null
    // Load the RFB client before requesting the short-lived Proxmox grant.
    async function connect() {
      try {
        const { default: Client } = await import('@novnc/novnc')
        if (controller.signal.aborted) return
        const grant = await api<ConsoleGrant>('/api/vms/' + id + '/console', { method: 'POST', signal: controller.signal })
        if (controller.signal.aborted) return
        const address = new URL(grant.path, window.location.href)
        address.protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
        active = new Client(element, address.href, { credentials: { password: grant.password } })
        rfb.current = active
        active.scaleViewport = true
        active.addEventListener('connect', () => {
          if (!controller.signal.aborted) setStatus('connected')
        })
        active.addEventListener('disconnect', event => {
          if (controller.signal.aborted) return
          rfb.current = null
          setStatus('closed')
          if (!(event as CustomEvent<{ clean: boolean }>).detail.clean) {
            setError(new Error('コンソール接続が終了しました。VM の状態とアクセス権を確認してください。'))
          }
        })
      } catch (err) {
        if (!controller.signal.aborted) {
          setError(err)
          setStatus('closed')
        }
      }
    }
    void connect()
    return () => {
      controller.abort()
      active?.disconnect()
      rfb.current = null
    }
  }, [id, attempt])

  return <>
    <Link to="/vms/$id" params={{ id: String(id) }} className="back-link"><ArrowLeft size={16} />VM 詳細</Link>
    <div className="page-head">
      <div><h1>{detail.data?.name ?? 'VM ' + id} のコンソール</h1><p>画面をクリックして、キーボードとマウスを使います。</p></div>
    </div>
    <ErrorMessage error={error ?? detail.error} />
    <section className="console">
      <header className="console-bar">
        <div><Monitor size={17} /><strong>noVNC</strong><span role="status" className={'console-state ' + status}>{statusText[status]}</span></div>
        <div className="toolbar">
          {status === 'connected' ? <>
            <Button className="button secondary" onClick={() => rfb.current?.sendCtrlAltDel()}><Keyboard size={16} />Ctrl+Alt+Del</Button>
            <Button className="button secondary" onClick={() => { setAttempt(0); setStatus('idle') }}><Unplug size={16} />切断</Button>
          </> : <Button className="button secondary" disabled={status === 'starting'} onClick={() => {
            setError(null); setStatus('starting'); setAttempt(value => value + 1)
          }}><Plug size={16} />接続</Button>}
        </div>
      </header>
      <div className="console-frame">
        <div className="rfb-target" ref={target} aria-label="ゲスト画面" />
        {status !== 'connected' && <div className="console-placeholder"><Monitor size={31} />{statusText[status]}</div>}
      </div>
    </section>
  </>
}
