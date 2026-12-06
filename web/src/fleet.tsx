import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  ArrowLeft,
  ArrowUpRight,
  CircuitBoard,
  Cpu,
  HardDrive,
  Plus,
  Search,
  Server,
} from "lucide-react";
import { useState } from "react";
import type { FormEvent } from "react";
import { catalogQuery, meQuery, vmsQuery } from "./api";
import { bytes, formNumber, formText, MiB } from "./format";
import type { NodeInfo, Quota } from "./types";
import {
  Badge,
  Blank,
  Button,
  ErrorMessage,
  Field,
  Loading,
  Panel,
  useOperation,
} from "./ui";

const resourceCards = [
  {
    key: "vms",
    label: "VM 台数",
    icon: Server,
    format: (value: number) => value + " 台",
  },
  {
    key: "vcpu",
    label: "vCPU",
    icon: Cpu,
    format: (value: number) => value + " コア",
  },
  {
    key: "memoryMiB",
    label: "メモリ",
    icon: CircuitBoard,
    format: (value: number) => bytes(value * MiB),
  },
  { key: "diskBytes", label: "仮想ディスク", icon: HardDrive, format: bytes },
] as const;

function AllocationCards({ quota }: { quota: Quota }) {
  return (
    <div className="resource-grid">
      {resourceCards.map(({ key, label, icon: Icon, format }) => {
        const limit = quota.limit[key];
        const used = quota.used[key];
        const reserved = quota.reserved[key];
        const percent = limit
          ? Math.min(100, (100 * (used + reserved)) / limit)
          : used + reserved
            ? 100
            : 0;
        return (
          <section className="resource-card" key={key}>
            <div className="resource-label">
              <span className="tile-icon">
                <Icon size={17} />
              </span>
              <h2>{label}</h2>
            </div>
            <div className="resource-number">
              <strong>{format(used)}</strong>
              <span>/ {format(limit)}</span>
            </div>
            <div
              className="meter"
              aria-label={label + "の割り当て率"}
              role="meter"
              aria-valuemin={0}
              aria-valuemax={100}
              aria-valuenow={percent}
            >
              <span
                style={{ width: percent + "%" }}
                data-over={used + reserved > limit}
              />
            </div>
            <div className="resource-caption">
              <span>残り {format(quota.remaining[key])}</span>
              {reserved > 0 && <span>予約 {format(reserved)}</span>}
            </div>
          </section>
        );
      })}
    </div>
  );
}

export function VMList() {
  const me = useQuery(meQuery);
  const vms = useQuery(vmsQuery);
  const [search, setSearch] = useState("");
  const [power, setPower] = useState("");
  const admin = me.data?.role === "admin";
  const term = search.toLocaleLowerCase().trim();
  const visible = vms.data?.filter(
    (vm) =>
      (!power || vm.power === power) &&
      (!term ||
        [vm.name, vm.node, vm.id, ...(admin ? [vm.owner] : [])].some((value) =>
          String(value).toLocaleLowerCase().includes(term),
        )),
  );

  return (
    <>
      <div className="page-head">
        <div>
          <h1>仮想マシン</h1>
          <p>
            {admin
              ? "管理対象の VM と自分の割り当て"
              : "自分の VM とリソース割り当て"}
          </p>
        </div>
        <Link to="/vms/new" className="button primary">
          <Plus size={18} />
          VM を作成
        </Link>
      </div>
      {me.data && <AllocationCards quota={me.data.quota} />}
      <Panel
        title="VM 一覧"
        action={<span className="muted">{visible?.length ?? 0} 台</span>}
      >
        <div className="table-tools">
          <label className="search">
            <Search size={17} />
            <input
              aria-label="VM を検索"
              placeholder="名前、ID、ノードで検索"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
            />
          </label>
          <select
            aria-label="電源状態"
            value={power}
            onChange={(e) => setPower(e.target.value)}
          >
            <option value="">すべての状態</option>
            <option value="running">稼働中</option>
            <option value="stopped">停止中</option>
            <option value="paused">一時停止</option>
            <option value="pending">作成中</option>
          </select>
        </div>
        <ErrorMessage error={vms.error} />
        {vms.isPending ? (
          <Loading />
        ) : visible?.length ? (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>仮想マシン</th>
                  <th>状態</th>
                  <th>ノード</th>
                  {admin && <th>所有者</th>}
                  <th>vCPU</th>
                  <th>メモリ</th>
                  <th>ディスク</th>
                  <th aria-label="詳細" />
                </tr>
              </thead>
              <tbody>
                {visible.map((vm) => (
                  <tr key={vm.id}>
                    <td>
                      <Link
                        className="vm-link"
                        to="/vms/$id"
                        params={{ id: String(vm.id) }}
                      >
                        <span className="tile-icon small">
                          <Server size={16} />
                        </span>
                        <span>
                          <strong>{vm.name}</strong>
                          <small>VMID {vm.id}</small>
                        </span>
                      </Link>
                    </td>
                    <td>
                      <Badge state={vm.power} />
                      {vm.busy && vm.state !== "pending" && (
                        <small className="cell-note">操作中</small>
                      )}
                    </td>
                    <td>
                      <code>{vm.node}</code>
                    </td>
                    {admin && <td>{vm.owner}</td>}
                    <td>{vm.allocation.vcpu}</td>
                    <td>{bytes(vm.allocation.memoryMiB * MiB)}</td>
                    <td>{bytes(vm.allocation.diskBytes)}</td>
                    <td>
                      <Link
                        aria-label={vm.name + " の詳細"}
                        className="icon-button"
                        to="/vms/$id"
                        params={{ id: String(vm.id) }}
                      >
                        <ArrowUpRight size={16} />
                      </Link>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <Blank>
            <Server size={24} />
            <span>
              {term || power
                ? "条件に一致する VM がありません"
                : "管理対象の VM はありません"}
            </span>
          </Blank>
        )}
      </Panel>
    </>
  );
}

export function StorageSelect({
  node,
  exclude,
  label = "ストレージ",
}: {
  node: NodeInfo | undefined;
  exclude?: string;
  label?: string;
}) {
  const items =
    node?.storage.filter(
      (s) => s.content.includes("images") && s.id !== exclude,
    ) ?? [];
  return (
    <Field label={label}>
      <select name="storage" required key={node?.id}>
        {!items.length && (
          <option value="">利用できるストレージがありません</option>
        )}
        {items.map((s) => (
          <option key={s.id} value={s.id}>
            {s.id} ({s.type})
          </option>
        ))}
      </select>
    </Field>
  );
}

export function CreatePage() {
  const catalog = useQuery(catalogQuery);
  const [mode, setMode] = useState("create");
  const [nodeId, setNodeId] = useState("");
  const navigate = useNavigate();
  const mutation = useOperation(
    undefined,
    (op) => void navigate({ to: "/vms/$id", params: { id: String(op.vmId) } }),
  );
  const nodes = catalog.data?.nodes ?? [];
  const node = nodes.find((n) => n.id === nodeId) ?? nodes[0];
  const templates = nodes.flatMap((n) =>
    n.templates.map((t) => ({ ...t, node: n.id })),
  );
  const storageOK = node?.storage.some((s) => s.content.includes("images"));
  const canCreate =
    storageOK &&
    (mode === "create" ? !!node?.isos.length : templates.length > 0);

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!node) return;
    const form = new FormData(event.currentTarget);
    const base = {
      action: mode,
      name: formText(form, "name"),
      node: node.id,
      storage: formText(form, "storage"),
    };
    let data;
    if (mode === "template") {
      const [sourceNode, templateId] = formText(form, "template").split(":");
      data = { ...base, sourceNode, templateId: Number(templateId) };
    } else {
      data = {
        ...base,
        iso: formText(form, "iso"),
        network: formText(form, "network"),
        vcpu: formNumber(form, "vcpu"),
        memoryMiB: formNumber(form, "memoryMiB"),
        diskGiB: formNumber(form, "diskGiB"),
        softwareEmulation: node.kvmUnavailable || form.has("softwareEmulation"),
      };
    }
    mutation.mutate(data);
  }

  return (
    <>
      <Link className="back-link" to="/">
        <ArrowLeft size={16} />
        VM 一覧
      </Link>
      <div className="page-head">
        <div>
          <h1>VM を作成</h1>
          <p>インストールメディアまたはテンプレートを選択します。</p>
        </div>
      </div>
      {catalog.isPending ? (
        <Loading />
      ) : catalog.error ? (
        <ErrorMessage error={catalog.error} />
      ) : (
        <Panel title="作成設定">
          <form className="padded form-stack" onSubmit={submit}>
            <div className="form-grid">
              <Field label="作成方法">
                <select
                  value={mode}
                  onChange={(event) => setMode(event.target.value)}
                >
                  <option value="create">ISO から作成</option>
                  <option value="template">テンプレートから作成</option>
                </select>
              </Field>
              <Field label="VM 名">
                <input
                  name="name"
                  placeholder="例 lab-linux"
                  required
                  maxLength={63}
                  pattern="[a-zA-Z0-9][a-zA-Z0-9\-]*"
                />
              </Field>
              <Field label="ノード">
                <select
                  name="node"
                  required
                  value={node?.id ?? ""}
                  onChange={(event) => setNodeId(event.target.value)}
                >
                  {!nodes.length && (
                    <option value="">公開ノードがありません</option>
                  )}
                  {nodes.map((n) => (
                    <option key={n.id}>{n.id}</option>
                  ))}
                </select>
              </Field>
              <StorageSelect node={node} />
            </div>
            {mode === "template" ? (
              <Field label="テンプレート">
                <select name="template" required>
                  {!templates.length && (
                    <option value="">公開テンプレートがありません</option>
                  )}
                  {templates.map((t) => (
                    <option
                      key={t.node + ":" + t.id}
                      value={t.node + ":" + t.id}
                    >
                      {t.name} ({t.node} / {t.id})
                    </option>
                  ))}
                </select>
              </Field>
            ) : (
              <>
                <div className="form-grid">
                  <Field label="ISO イメージ">
                    <select name="iso" required key={node?.id}>
                      {!node?.isos.length && (
                        <option value="">公開 ISO がありません</option>
                      )}
                      {node?.isos.map((iso) => (
                        <option key={iso}>{iso}</option>
                      ))}
                    </select>
                  </Field>
                  <Field label="ネットワーク">
                    <select name="network" key={node?.id}>
                      <option value="">接続しない</option>
                      {node?.networks.map((net) => (
                        <option key={net}>{net}</option>
                      ))}
                    </select>
                  </Field>
                </div>
                <div className="form-grid three">
                  <Field label="vCPU">
                    <input
                      type="number"
                      name="vcpu"
                      min={1}
                      max={256}
                      defaultValue={2}
                      required
                    />
                  </Field>
                  <Field label="メモリ (MiB)">
                    <input
                      type="number"
                      name="memoryMiB"
                      min={128}
                      max={4194304}
                      defaultValue={2048}
                      required
                    />
                  </Field>
                  <Field label="ディスク (GiB)">
                    <input
                      type="number"
                      name="diskGiB"
                      min={1}
                      max={65536}
                      defaultValue={16}
                      required
                    />
                  </Field>
                </div>
                <label className="check">
                  <input
                    key={node?.id}
                    type="checkbox"
                    name="softwareEmulation"
                    defaultChecked={node?.kvmUnavailable}
                    disabled={node?.kvmUnavailable}
                  />
                  KVM を使わずソフトウェアで実行する
                </label>
                {node?.kvmUnavailable && (
                  <small>
                    このノードではソフトウェアエミュレーションで実行します。
                  </small>
                )}
              </>
            )}
            <ErrorMessage error={mutation.error} />
            <div className="form-actions">
              <Link className="button secondary" to="/">
                キャンセル
              </Link>
              <Button
                className="button primary"
                type="submit"
                disabled={!canCreate || mutation.isPending}
              >
                {mutation.isPending ? "受付中…" : "作成する"}
              </Button>
            </div>
          </form>
        </Panel>
      )}
    </>
  );
}
