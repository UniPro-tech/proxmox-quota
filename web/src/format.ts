export const GiB = 1024 ** 3
export const MiB = 1024 ** 2

const number = new Intl.NumberFormat('ja-JP', { maximumFractionDigits: 2 })
const timestamp = new Intl.DateTimeFormat('ja-JP', { dateStyle: 'short', timeStyle: 'short' })

export function bytes(value: number) {
  if (value < 1024) return number.format(value) + ' B'
  const i = Math.min(4, Math.floor(Math.log(value) / Math.log(1024)))
  return number.format(value / 1024 ** i) + ' ' + ['B', 'KiB', 'MiB', 'GiB', 'TiB'][i]
}

export function date(value: string | number) {
  return value ? timestamp.format(new Date(typeof value === 'number' ? value * 1000 : value)) : '—'
}

export function formText(form: FormData, key: string) {
  return String(form.get(key) ?? '').trim()
}
export function formNumber(form: FormData, key: string) {
  return Number(formText(form, key))
}

export const powerLabel: Record<string, string> = {
  running: '稼働中',
  stopped: '停止中',
  paused: '一時停止',
  pending: '作成中',
  unavailable: '確認できません',
}
export const stateLabel: Record<string, string> = {
  queued: '受付済み',
  dispatching: '送信中',
  running: '処理中',
  verifying: '結果を確認中',
  uncertain: '照合中',
  succeeded: '成功',
  failed: '失敗',
}
export const actionLabel: Record<string, string> = {
  create: 'ISO から作成', template: 'テンプレートから作成', restore: 'バックアップを復元',
  clone: 'クローン', start: '起動', shutdown: 'シャットダウン', reboot: '再起動', suspend: '一時停止',
  resume: '再開', stop: '強制停止', delete: 'VM を削除', compute: 'vCPU・メモリを変更',
  'disk-add': 'ディスクを追加', 'disk-grow': 'ディスクを拡張', 'disk-detach': 'ディスクを取り外す',
  'disk-remove': 'ディスクを完全削除', 'disk-attach': 'ディスクを再接続', 'nic-set': 'NIC を保存',
  'nic-remove': 'NIC を取り外す', 'iso-set': 'ISO を変更', boot: '起動順を保存', firmware: 'ファームウェアを変更',
  'cloud-init': 'Cloud-Init を保存', 'firewall-options': 'ファイアウォールを保存',
  'firewall-rule-add': 'ルールを追加', 'firewall-rule-edit': 'ルールを編集', 'firewall-rule-delete': 'ルールを削除',
  'snapshot-create': 'スナップショットを作成', 'snapshot-revert': 'スナップショットを復元',
  'snapshot-delete': 'スナップショットを削除', backup: 'バックアップを作成', 'move-node': 'ノードを移動',
  'move-disk': 'ディスクを移動', virtualization: '実行方式を変更', 'quota-update': '上限を変更', 'policy-update': '公開リソースを変更',
}
