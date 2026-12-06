import { Tabs } from "@base-ui/react/tabs";
import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  ArrowLeft,
  Box,
  Cpu,
  HardDrive,
  Monitor,
  Network,
  Play,
  Plus,
  Server,
} from "lucide-react";
import { useState } from "react";
import { catalogQuery, metricsQuery, vmQuery } from "./api";
import { StorageSelect } from "./fleet";
import {
  actionLabel,
  bytes,
  date,
  formNumber,
  formText,
  GiB,
  MiB,
} from "./format";
import { Operations } from "./history";
import type {
  Catalog,
  Detail,
  Disk,
  FirewallRule,
  NIC,
  NodeInfo,
} from "./types";
import {
  Badge,
  Blank,
  ErrorMessage,
  Field,
  Loading,
  OperationDialog,
  Panel,
} from "./ui";

function PowerActions({ vm }: { vm: Detail }) {
  const actions =
    vm.power === "stopped"
      ? ["start", "delete"]
      : vm.power === "paused"
        ? ["resume", "stop"]
        : vm.power === "running"
          ? ["shutdown", "reboot", "suspend", "stop"]
          : [];
  const descriptions: Record<string, string> = {
    delete: "この VM と所属するディスクが削除されます。",
    stop: "ゲスト OS を終了せずに電源を切ります。保存していないデータが失われる可能性があります。",
    reboot: "ゲスト OS を再起動します。",
    shutdown: "ゲスト OS に通常のシャットダウンを要求します。",
    suspend: "ゲスト OS の実行を一時停止します。",
  };
  return (
    <div className="toolbar power-actions">
      {vm.capabilities.console && (
        <Link
          to="/vms/$id/console"
          params={{ id: String(vm.id) }}
          className="button primary"
        >
          <Monitor size={16} />
          コンソール
        </Link>
      )}
      {actions.map((action) => (
        <OperationDialog
          key={action}
          action={action}
          vmId={vm.id}
          label={
            action === "start" ? (
              <>
                <Play size={15} />
                起動
              </>
            ) : (
              actionLabel[action]
            )
          }
          description={descriptions[action]}
          danger={action === "stop" || action === "delete"}
          disabled={vm.busy}
        />
      ))}
    </div>
  );
}

function Overview({ vm }: { vm: Detail }) {
  const metrics = useQuery(metricsQuery(vm.id));
  const status = vm.status;
  const cpu = (status.cpu * 100).toFixed(1) + "%";
  const graph =
    metrics.data?.filter((point) => point.cpu !== null).slice(-60) ?? [];
  return (
    <div className="stack">
      <div className="resource-grid">
        <div className="resource-card">
          <div className="resource-label">
            <span className="tile-icon">
              <Cpu size={17} />
            </span>
            <h2>CPU 使用率</h2>
          </div>
          <strong className="metric">{cpu}</strong>
          <span className="muted">{vm.allocation.vcpu} vCPU 割り当て</span>
        </div>
        <div className="resource-card">
          <div className="resource-label">
            <span className="tile-icon">
              <Box size={17} />
            </span>
            <h2>メモリ使用量</h2>
          </div>
          <strong className="metric">{bytes(status.mem)}</strong>
          <span className="muted">
            {bytes(vm.allocation.memoryMiB * MiB)} 割り当て
          </span>
        </div>
        <div className="resource-card">
          <div className="resource-label">
            <span className="tile-icon">
              <HardDrive size={17} />
            </span>
            <h2>ディスク I/O</h2>
          </div>
          <strong className="metric">
            {bytes(status.diskread + status.diskwrite)}
          </strong>
          <span className="muted">
            読込 {bytes(status.diskread)} / 書込 {bytes(status.diskwrite)}
          </span>
        </div>
        <div className="resource-card">
          <div className="resource-label">
            <span className="tile-icon">
              <Network size={17} />
            </span>
            <h2>ネットワーク</h2>
          </div>
          <strong className="metric">
            {bytes(status.netin + status.netout)}
          </strong>
          <span className="muted">
            受信 {bytes(status.netin)} / 送信 {bytes(status.netout)}
          </span>
        </div>
      </div>
      <Panel
        title="CPU 使用率の推移"
        action={<span className="muted">直近 1 時間</span>}
      >
        {graph.length ? (
          <div className="chart-wrap">
            <div className="chart-axis">
              <span>100%</span>
              <span>50%</span>
              <span>0%</span>
            </div>
            <div
              className="chart"
              role="img"
              aria-label={"過去 1 時間の CPU 使用率。直近 " + cpu}
            >
              {graph.map((point) => (
                <span
                  key={point.time}
                  title={
                    date(point.time) +
                    " " +
                    ((point.cpu ?? 0) * 100).toFixed(1) +
                    "%"
                  }
                  style={{
                    height:
                      Math.min(100, Math.max(1, (point.cpu ?? 0) * 100)) + "%",
                  }}
                />
              ))}
            </div>
          </div>
        ) : metrics.isError ? (
          <ErrorMessage error={metrics.error} />
        ) : (
          <Blank>
            {metrics.isPending
              ? "使用状況を読み込み中"
              : "使用状況の記録がありません"}
          </Blank>
        )}
      </Panel>
      <Panel title="割り当て">
        <dl className="details-grid padded">
          <div>
            <dt>vCPU</dt>
            <dd>{vm.allocation.vcpu}</dd>
          </div>
          <div>
            <dt>メモリ</dt>
            <dd>{bytes(vm.allocation.memoryMiB * MiB)}</dd>
          </div>
          <div>
            <dt>仮想ディスク</dt>
            <dd>{bytes(vm.allocation.diskBytes)}</dd>
          </div>
          <div>
            <dt>起動後の経過</dt>
            <dd>{Math.floor(status.uptime / 60)} 分</dd>
          </div>
        </dl>
      </Panel>
    </div>
  );
}

function DiskRow({
  vm,
  disk,
  node,
}: {
  vm: Detail;
  disk: Disk;
  node?: NodeInfo;
}) {
  const { slot, kind } = disk;
  const busy = vm.busy;
  const canMove =
    disk.movable &&
    node?.storage.some(
      (s) => s.id !== disk.storage && s.content.includes("images"),
    );
  const storageOK = !!node?.storage.some(
    (s) => s.id === disk.storage && s.content.includes("images"),
  );
  const kinds = {
    disk: "仮想ディスク",
    unused: "取り外し済み",
    iso: "CD/DVD",
    firmware: "ファームウェア",
    "cloud-init": "Cloud-Init",
  };
  return (
    <tr>
      <td>
        <code>{slot}</code>
      </td>
      <td>{kinds[kind]}</td>
      <td className="volume-id">{disk.volume || "—"}</td>
      <td>{disk.bytes ? bytes(disk.bytes) : "—"}</td>
      <td>
        <div className="toolbar">
          {kind === "disk" && (
            <OperationDialog
              vmId={vm.id}
              action="disk-grow"
              label="拡張"
              disabled={busy || !storageOK}
              values={(f) => ({ slot, diskGiB: formNumber(f, "diskGiB") })}
            >
              <Field label="拡張後の容量 (GiB)">
                <input
                  name="diskGiB"
                  type="number"
                  required
                  min={Math.floor(disk.bytes / GiB) + 1}
                  defaultValue={Math.floor(disk.bytes / GiB) + 1}
                  max={65536}
                />
              </Field>
            </OperationDialog>
          )}
          {canMove && ["disk", "firmware", "unused"].includes(kind) && (
            <OperationDialog
              vmId={vm.id}
              action="move-disk"
              label="移動"
              danger
              disabled={busy}
              description="ディスクをコピーし、成功後に元のストレージから削除します。"
              values={(f) => ({ slot, storage: formText(f, "storage") })}
            >
              <StorageSelect node={node} exclude={disk.storage} />
            </OperationDialog>
          )}
          {["disk", "firmware"].includes(kind) && (
            <OperationDialog
              vmId={vm.id}
              action="disk-detach"
              label="取り外す"
              danger
              disabled={busy}
              description="ディスクを VM から取り外します。データと容量の割り当ては保持されます。"
              values={() => ({ slot })}
            />
          )}
          {kind === "unused" && (
            <>
              <OperationDialog
                vmId={vm.id}
                action="disk-attach"
                label="再接続"
                disabled={busy || !storageOK}
                values={() => ({ slot })}
              />
              <OperationDialog
                vmId={vm.id}
                action="disk-remove"
                label="完全削除"
                danger
                disabled={busy}
                description="取り外し済みディスクのデータが消去されます。"
                values={() => ({ slot })}
              />
            </>
          )}
          {kind === "iso" && (
            <>
              <IsoDialog vm={vm} node={node} slot={slot} />
              {disk.volume !== "none" && (
                <OperationDialog
                  vmId={vm.id}
                  action="iso-set"
                  title="ISO を取り外す"
                  label="ISO を取り外す"
                  disabled={busy}
                  values={() => ({ slot, iso: "" })}
                />
              )}
            </>
          )}
        </div>
      </td>
    </tr>
  );
}

function IsoDialog({
  vm,
  node,
  slot = "",
}: {
  vm: Detail;
  node?: NodeInfo;
  slot?: string;
}) {
  return (
    <OperationDialog
      vmId={vm.id}
      action="iso-set"
      label={slot ? "ISO を変更" : "ISO を装着"}
      disabled={vm.busy || !node?.isos.length}
      values={(f) => ({ slot, iso: formText(f, "iso") })}
    >
      <Field label="ISO イメージ">
        <select name="iso" required>
          {node?.isos.map((iso) => (
            <option key={iso}>{iso}</option>
          ))}
        </select>
      </Field>
    </OperationDialog>
  );
}

function NicDialog({
  vm,
  node,
  nic,
}: {
  vm: Detail;
  node?: NodeInfo;
  nic?: NIC;
}) {
  return (
    <OperationDialog
      vmId={vm.id}
      action="nic-set"
      title={nic ? "NIC を編集" : "NIC を追加"}
      label={
        nic ? (
          "編集"
        ) : (
          <>
            <Plus size={15} />
            NIC を追加
          </>
        )
      }
      disabled={vm.busy || !node?.networks.length}
      values={(f) => ({
        slot: nic?.slot ?? "",
        network: formText(f, "network"),
        model: formText(f, "model"),
        enabled: f.has("enabled"),
      })}
    >
      <div className="form-grid">
        <Field label="ネットワーク">
          <select name="network" required defaultValue={nic?.bridge}>
            {node?.networks.map((net) => (
              <option key={net}>{net}</option>
            ))}
          </select>
        </Field>
        <Field label="モデル">
          <select name="model" required defaultValue={nic?.model ?? "virtio"}>
            {["virtio", "e1000", "e1000e", "rtl8139", "vmxnet3"].map(
              (model) => (
                <option key={model}>{model}</option>
              ),
            )}
          </select>
        </Field>
      </div>
      <label className="check">
        <input
          type="checkbox"
          name="enabled"
          defaultChecked={nic?.firewall ?? true}
        />
        この NIC でファイアウォールを使用
      </label>
    </OperationDialog>
  );
}

function Hardware({ vm, node }: { vm: Detail; node?: NodeInfo }) {
  return (
    <div className="stack">
      <Panel
        title="vCPU とメモリ"
        action={
          <OperationDialog
            vmId={vm.id}
            action="compute"
            label="構成を変更"
            disabled={vm.busy}
            values={(f) => ({
              vcpu: formNumber(f, "vcpu"),
              memoryMiB: formNumber(f, "memoryMiB"),
            })}
          >
            <div className="form-grid">
              <Field label="vCPU">
                <input
                  name="vcpu"
                  type="number"
                  min={1}
                  max={256}
                  defaultValue={vm.desired.vcpu}
                  required
                />
              </Field>
              <Field label="メモリ (MiB)">
                <input
                  name="memoryMiB"
                  type="number"
                  min={128}
                  max={4194304}
                  defaultValue={vm.desired.memoryMiB}
                  required
                />
              </Field>
            </div>
          </OperationDialog>
        }
      >
        <dl className="details-grid padded">
          <div>
            <dt>vCPU</dt>
            <dd>{vm.desired.vcpu}</dd>
          </div>
          <div>
            <dt>メモリ</dt>
            <dd>{bytes(vm.desired.memoryMiB * MiB)}</dd>
          </div>
        </dl>
      </Panel>
      <Panel title="実行方式">
        <div className="setting-row">
          <strong>
            {vm.softwareEmulation ? "ソフトウェアエミュレーション" : "KVM"}
          </strong>
          <OperationDialog
            vmId={vm.id}
            action="virtualization"
            disabled={vm.busy || vm.power !== "stopped"}
            values={(f) => ({
              softwareEmulation: formText(f, "executionMode") === "software",
            })}
          >
            <Field label="実行方式">
              <select
                name="executionMode"
                defaultValue={
                  vm.softwareEmulation || node?.kvmUnavailable
                    ? "software"
                    : "kvm"
                }
              >
                <option value="kvm" disabled={node?.kvmUnavailable}>
                  KVM
                </option>
                <option value="software">ソフトウェアエミュレーション</option>
              </select>
            </Field>
          </OperationDialog>
        </div>
      </Panel>
      <Panel
        title="ドライブ"
        action={
          <div className="toolbar">
            <OperationDialog
              vmId={vm.id}
              action="disk-add"
              label={
                <>
                  <Plus size={15} />
                  ディスクを追加
                </>
              }
              disabled={
                vm.busy ||
                !node?.storage.some((st) => st.content.includes("images"))
              }
              values={(f) => ({
                storage: formText(f, "storage"),
                diskGiB: formNumber(f, "diskGiB"),
              })}
            >
              <StorageSelect node={node} />
              <Field label="ディスク容量 (GiB)">
                <input
                  name="diskGiB"
                  type="number"
                  min={1}
                  max={65536}
                  defaultValue={8}
                  required
                />
              </Field>
            </OperationDialog>
            <IsoDialog vm={vm} node={node} />
          </div>
        }
      >
        {vm.disks.length ? (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>スロット</th>
                  <th>種類</th>
                  <th>ボリューム</th>
                  <th>容量</th>
                  <th aria-label="ディスク操作" />
                </tr>
              </thead>
              <tbody>
                {vm.disks.map((disk) => (
                  <DiskRow key={disk.slot} vm={vm} disk={disk} node={node} />
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <Blank>ドライブはありません</Blank>
        )}
      </Panel>
      <Panel title="ネットワーク" action={<NicDialog vm={vm} node={node} />}>
        {vm.nics.length ? (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>NIC</th>
                  <th>ネットワーク</th>
                  <th>モデル</th>
                  <th>MAC</th>
                  <th aria-label="NIC 操作" />
                </tr>
              </thead>
              <tbody>
                {vm.nics.map((nic) => (
                  <tr key={nic.slot}>
                    <td>
                      <code>{nic.slot}</code>
                    </td>
                    <td>{nic.bridge}</td>
                    <td>{nic.model}</td>
                    <td>
                      <code>{nic.mac}</code>
                    </td>
                    <td>
                      <div className="toolbar">
                        <NicDialog vm={vm} node={node} nic={nic} />
                        <OperationDialog
                          vmId={vm.id}
                          action="nic-remove"
                          label="取り外す"
                          disabled={vm.busy}
                          values={() => ({ slot: nic.slot })}
                        />
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <Blank>NIC はありません</Blank>
        )}
      </Panel>
    </div>
  );
}

function FirmwareFields({ vm, node }: { vm: Detail; node?: NodeInfo }) {
  const [bios, setBios] = useState(vm.bios);
  const hasEfi = vm.disks.some((disk) => disk.slot === "efidisk0");
  return (
    <>
      <Field label="ファームウェア">
        <select
          name="bios"
          value={bios}
          onChange={(e) => setBios(e.target.value)}
        >
          <option value="seabios">SeaBIOS</option>
          <option value="ovmf">OVMF (UEFI)</option>
        </select>
      </Field>
      {bios === "ovmf" && !hasEfi && (
        <StorageSelect node={node} label="EFI ディスクのストレージ" />
      )}
    </>
  );
}

function FirewallFields({ rule }: { rule?: FirewallRule }) {
  return (
    <div className="form-stack">
      <div className="form-grid">
        <Field label="方向">
          <select name="direction" defaultValue={rule?.type ?? "in"}>
            <option value="in">受信</option>
            <option value="out">送信</option>
          </select>
        </Field>
        <Field label="アクション">
          <select name="ruleAction" defaultValue={rule?.action ?? "ACCEPT"}>
            {["ACCEPT", "DROP", "REJECT"].map((value) => (
              <option key={value}>{value}</option>
            ))}
          </select>
        </Field>
        <Field label="プロトコル">
          <select name="protocol" defaultValue={rule?.proto ?? ""}>
            <option value="">すべて</option>
            <option value="tcp">TCP</option>
            <option value="udp">UDP</option>
          </select>
        </Field>
        <Field label="宛先ポート">
          <input
            type="number"
            name="port"
            min={1}
            max={65535}
            defaultValue={rule?.dport || undefined}
          />
        </Field>
      </div>
      <Field label="相手先 IP または CIDR">
        <input
          name="address"
          defaultValue={rule?.source || rule?.dest}
          placeholder="例 192.0.2.0/24"
        />
      </Field>
      <label className="check">
        <input
          type="checkbox"
          name="enabled"
          defaultChecked={rule?.enable ?? true}
        />
        ルールを有効にする
      </label>
    </div>
  );
}

function FirewallRuleDialog({ vm, rule }: { vm: Detail; rule?: FirewallRule }) {
  return (
    <OperationDialog
      vmId={vm.id}
      action={rule ? "firewall-rule-edit" : "firewall-rule-add"}
      label={rule ? "編集" : "ルールを追加"}
      disabled={vm.busy || (rule !== undefined && !rule.editable)}
      values={(f) => ({
        position: rule?.pos ?? 0,
        digest: rule?.digest ?? "",
        direction: formText(f, "direction"),
        ruleAction: formText(f, "ruleAction"),
        protocol: formText(f, "protocol"),
        port: formNumber(f, "port"),
        address: formText(f, "address"),
        enabled: f.has("enabled"),
      })}
    >
      <FirewallFields rule={rule} />
    </OperationDialog>
  );
}

function Settings({ vm, node }: { vm: Detail; node?: NodeInfo }) {
  const bootSlots = [
    ...vm.disks
      .filter((d) => d.kind === "disk" || d.kind === "iso")
      .map((d) => d.slot),
    ...vm.nics.map((n) => n.slot),
  ];
  return (
    <div className="stack">
      <Panel title="起動設定">
        <div className="setting-row">
          <div>
            <strong>起動順</strong>
            <span>{vm.boot.join(" → ") || "Proxmox の既定値"}</span>
          </div>
          <OperationDialog
            vmId={vm.id}
            action="boot"
            label="起動順を変更"
            disabled={vm.busy || !bootSlots.length}
            values={(f) => ({
              boot: formText(f, "boot")
                .split(/[\s,;]+/)
                .filter(Boolean),
            })}
          >
            <Field
              label="起動順 (カンマ区切り)"
              hint={"使用できるデバイス " + bootSlots.join(", ")}
            >
              <input name="boot" required defaultValue={vm.boot.join(", ")} />
            </Field>
          </OperationDialog>
        </div>
        <div className="setting-row">
          <div>
            <strong>BIOS / UEFI</strong>
            <span>{vm.bios === "ovmf" ? "OVMF (UEFI)" : "SeaBIOS"}</span>
          </div>
          <OperationDialog
            vmId={vm.id}
            action="firmware"
            label="変更"
            danger
            disabled={vm.busy || vm.power !== "stopped"}
            description="ファームウェアを変更すると、既存のゲスト OS が起動できなくなる場合があります。"
            values={(f) => ({
              bios: formText(f, "bios"),
              storage: formText(f, "storage"),
            })}
          >
            <FirmwareFields vm={vm} node={node} />
          </OperationDialog>
        </div>
      </Panel>
      <Panel title="Cloud-Init">
        <div className="setting-row">
          <div>
            <strong>
              {vm.cloud.drive ? "ドライブ " + vm.cloud.drive : "ドライブ未設定"}
            </strong>
            <span>
              {[vm.cloud.username, vm.cloud.ip].filter(Boolean).join(" / ")}
            </span>
          </div>
          <OperationDialog
            vmId={vm.id}
            action="cloud-init"
            label="Cloud-Init を編集"
            disabled={
              vm.busy ||
              (!vm.cloud.drive &&
                !node?.storage.some((s) => s.content.includes("images")))
            }
            values={(f) => ({
              username: formText(f, "username"),
              sshKeys: formText(f, "sshKeys"),
              ip: formText(f, "ip"),
              gateway: formText(f, "gateway"),
              dns: formText(f, "dns"),
              storage: formText(f, "storage"),
            })}
          >
            <div className="form-stack">
              {!vm.cloud.drive && <StorageSelect node={node} />}
              <Field label="ユーザー名">
                <input name="username" defaultValue={vm.cloud.username} />
              </Field>
              <Field label="SSH 公開鍵">
                <textarea
                  name="sshKeys"
                  rows={3}
                  defaultValue={vm.cloud.sshKeys}
                />
              </Field>
              <div className="form-grid">
                <Field label="net0 の IPv4 / CIDR または dhcp">
                  <input name="ip" defaultValue={vm.cloud.ip} />
                </Field>
                <Field label="ゲートウェイ">
                  <input name="gateway" defaultValue={vm.cloud.gateway} />
                </Field>
              </div>
              <Field label="DNS サーバー">
                <input name="dns" defaultValue={vm.cloud.dns} />
              </Field>
            </div>
          </OperationDialog>
        </div>
      </Panel>
      {vm.capabilities.firewall && (
        <Panel
          title="VM ファイアウォール"
          action={<FirewallRuleDialog vm={vm} />}
        >
          <div className="setting-row">
            <div>
              <strong>{vm.firewall.enabled ? "有効" : "無効"}</strong>
              <span>
                受信 {vm.firewall.policyIn} / 送信 {vm.firewall.policyOut}
              </span>
            </div>
            <OperationDialog
              vmId={vm.id}
              action="firewall-options"
              label="既定ポリシーを編集"
              disabled={vm.busy}
              description="変更によりゲストへの通信が遮断される場合があります。"
              values={(f) => ({
                enabled: f.has("enabled"),
                policyIn: formText(f, "policyIn"),
                policyOut: formText(f, "policyOut"),
              })}
            >
              <div className="form-grid">
                <Field label="受信ポリシー">
                  <select name="policyIn" defaultValue={vm.firewall.policyIn}>
                    {["ACCEPT", "DROP", "REJECT"].map((p) => (
                      <option key={p}>{p}</option>
                    ))}
                  </select>
                </Field>
                <Field label="送信ポリシー">
                  <select name="policyOut" defaultValue={vm.firewall.policyOut}>
                    {["ACCEPT", "DROP", "REJECT"].map((p) => (
                      <option key={p}>{p}</option>
                    ))}
                  </select>
                </Field>
              </div>
              <label className="check">
                <input
                  type="checkbox"
                  name="enabled"
                  defaultChecked={vm.firewall.enabled}
                />
                VM ファイアウォールを有効にする
              </label>
            </OperationDialog>
          </div>
          {vm.firewall.rules.length ? (
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>方向</th>
                    <th>動作</th>
                    <th>相手先</th>
                    <th>プロトコル / ポート</th>
                    <th aria-label="ファイアウォール操作" />
                  </tr>
                </thead>
                <tbody>
                  {vm.firewall.rules.map((rule) => (
                    <tr key={rule.pos + ":" + rule.digest}>
                      <td>{rule.type === "in" ? "受信" : "送信"}</td>
                      <td>
                        {rule.action}
                        {!rule.enable && (
                          <small className="cell-note">無効</small>
                        )}
                      </td>
                      <td>{rule.source || rule.dest || "すべて"}</td>
                      <td>
                        {[rule.proto, rule.dport].filter(Boolean).join(" / ") ||
                          "すべて"}
                      </td>
                      <td>
                        <div className="toolbar">
                          <FirewallRuleDialog vm={vm} rule={rule} />
                          <OperationDialog
                            vmId={vm.id}
                            action="firewall-rule-delete"
                            label="削除"
                            danger
                            disabled={vm.busy || !rule.digest}
                            description="ファイアウォールルールを削除します。"
                            values={() => ({
                              position: rule.pos,
                              digest: rule.digest,
                            })}
                          />
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <Blank>ルールはありません</Blank>
          )}
        </Panel>
      )}
    </div>
  );
}

function CloneAndMove({ vm, catalog }: { vm: Detail; catalog?: Catalog }) {
  const caps = vm.capabilities;
  const node = catalog?.nodes.find((n) => n.id === vm.node);
  const navigate = useNavigate();
  if (!caps.clone && !caps.migration.length)
    return <Blank>クローンとノード移動を利用できません</Blank>;
  return (
    <div className="stack">
      {caps.clone && (
        <Panel title="クローン">
          <div className="setting-row">
            <div>
              <strong>フルクローン</strong>
              <span>所有者の割り当てを使用して独立した VM を作成します。</span>
            </div>
            <OperationDialog
              vmId={vm.id}
              action="clone"
              label="クローン"
              disabled={
                vm.busy ||
                !node?.storage.some((st) => st.content.includes("images"))
              }
              values={(f) => ({
                name: formText(f, "name"),
                node: vm.node,
                storage: formText(f, "storage"),
              })}
              onAccepted={(op) =>
                void navigate({
                  to: "/vms/$id",
                  params: { id: String(op.vmId) },
                })
              }
            >
              <Field label="クローン名">
                <input
                  name="name"
                  required
                  maxLength={63}
                  pattern="[a-zA-Z0-9][a-zA-Z0-9\-]*"
                />
              </Field>
              <StorageSelect node={node} />
            </OperationDialog>
          </div>
        </Panel>
      )}
      {caps.migration.length > 0 && (
        <Panel title="ノード間の移動">
          <div className="setting-row">
            <div>
              <strong>現在のノード</strong>
              <span>{vm.node}</span>
            </div>
            <OperationDialog
              vmId={vm.id}
              action="move-node"
              label="ノードを移動"
              danger
              disabled={vm.busy}
              description="プロセッサーとストレージの構成によっては、移動に時間がかかる場合があります。"
              values={(f) => ({ node: formText(f, "node") })}
            >
              <Field label="移動先ノード">
                <select name="node" required>
                  {caps.migration.map((n) => (
                    <option key={n}>{n}</option>
                  ))}
                </select>
              </Field>
            </OperationDialog>
          </div>
        </Panel>
      )}
    </div>
  );
}

export function DetailPage({ id }: { id: number }) {
  const detail = useQuery({
    ...vmQuery(id),
    enabled: Number.isSafeInteger(id) && id > 0,
  });
  const catalog = useQuery(catalogQuery);
  const vm = detail.data;
  if (!Number.isSafeInteger(id) || id <= 0)
    return <Blank>VM が見つかりません</Blank>;
  if (detail.isPending) return <Loading />;
  if (!vm)
    return (
      <>
        <Link className="back-link" to="/">
          <ArrowLeft size={16} />
          VM 一覧
        </Link>
        <ErrorMessage error={detail.error} />
      </>
    );

  return (
    <>
      <Link className="back-link" to="/">
        <ArrowLeft size={16} />
        VM 一覧
      </Link>
      <div className="page-head vm-head">
        <div className="vm-heading">
          <span className="tile-icon large">
            <Server size={24} />
          </span>
          <div>
            <div className="title-line">
              <h1>{vm.name}</h1>
              <Badge state={vm.power} />
            </div>
            <p>
              VMID {vm.id} <span>·</span> {vm.node} <span>·</span> {vm.owner}
            </p>
          </div>
        </div>
        <PowerActions key={vm.id} vm={vm} />
      </div>
      <ErrorMessage error={detail.error} />
      {vm.busy && (
        <p className="notice" role="status">
          操作を処理中です。進捗は操作履歴に表示されます。
        </p>
      )}
      {vm.pending && (
        <p className="notice" role="status">
          保留中の構成変更があります。再起動時に反映されます。
        </p>
      )}
      {vm.state === "pending" || vm.power === "unavailable" ? (
        <Operations vmId={id} />
      ) : (
        <Tabs.Root defaultValue="overview" key={id}>
          <Tabs.List className="tabs" aria-label="VM メニュー">
            <Tabs.Tab value="overview">概要</Tabs.Tab>
            <Tabs.Tab value="hardware">ハードウェア</Tabs.Tab>
            <Tabs.Tab value="settings">設定</Tabs.Tab>
            <Tabs.Tab value="movement">クローンと移動</Tabs.Tab>
            <Tabs.Tab value="history">操作履歴</Tabs.Tab>
          </Tabs.List>
          <Tabs.Panel value="overview">
            <Overview vm={vm} />
          </Tabs.Panel>
          <Tabs.Panel value="hardware">
            <Hardware
              vm={vm}
              node={catalog.data?.nodes.find((n) => n.id === vm.node)}
            />
          </Tabs.Panel>
          <Tabs.Panel value="settings">
            <Settings
              vm={vm}
              node={catalog.data?.nodes.find((n) => n.id === vm.node)}
            />
          </Tabs.Panel>
          <Tabs.Panel value="movement">
            <CloneAndMove vm={vm} catalog={catalog.data} />
          </Tabs.Panel>
          <Tabs.Panel value="history">
            <Operations vmId={id} />
          </Tabs.Panel>
        </Tabs.Root>
      )}
    </>
  );
}
