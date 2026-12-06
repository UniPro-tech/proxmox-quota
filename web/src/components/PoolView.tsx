import { useRef, useState } from "react";
import type { FormEvent } from "react";
import { api, number, stamp } from "../lib/client";
import { limits } from "../lib/types";
import type { DashboardData, Pool, PoolConfig, Resources } from "../lib/types";

const deliveryLabels: Record<string, string> = {
  queued: "初回通知待ち",
  retry: "再試行待ち",
  sending: "送信中",
  sent: "送信済み",
  unknown: "送信結果不明",
  failed: "送信失敗",
};

function Quota({
  usage,
  limit,
  unit,
}: {
  usage: number | undefined;
  limit: number;
  unit: string;
}) {
  const over = usage !== undefined && usage > limit;
  const percent =
    usage === undefined
      ? 0
      : limit === 0
        ? usage > 0
          ? 100
          : 0
        : Math.min(100, (usage / limit) * 100);
  return (
    <div className={`quota ${over ? "quota-over" : ""}`}>
      <div>
        <strong>{usage === undefined ? "—" : number.format(usage)}</strong>{" "}
        <span>
          / {number.format(limit)} {unit}
        </span>
      </div>
      <div className="meter" aria-hidden="true">
        <span style={{ width: `${percent}%` }} />
      </div>
    </div>
  );
}

export function PoolView({
  dashboard,
  refresh,
}: {
  dashboard: DashboardData;
  refresh: () => void;
}) {
  const { pools, availablePools, collection, settings, provisioning } =
    dashboard;
  const [editor, setEditor] = useState<{ id: number; pool?: Pool } | null>(
    null,
  );
  const nextEditorId = useRef(0);
  const [saved, setSaved] = useState("");
  const reliable = collection.status === "ok" && !collection.stale;
  const active = pools.filter(
    (p) => p.present && p.usage && p.exceeded.length > 0,
  ).length;

  function openEditor(pool?: Pool) {
    setSaved("");
    setEditor({ id: ++nextEditorId.current, pool });
  }

  return (
    <>
      <div className="stats">
        <div className="stat">
          <span>登録済みの個人 Pool</span>
          <strong>{number.format(pools.length)}</strong>
        </div>
        <div className="stat">
          <span>{reliable ? "上限超過" : "上限超過（最終判定）"}</span>
          <strong className={active ? "danger-text" : ""}>
            {number.format(active)}
          </strong>
        </div>
      </div>
      {editor && (
        <PoolEditor
          key={editor.id}
          pool={editor.pool}
          availablePools={availablePools}
          cancel={() => setEditor(null)}
          done={(message) => {
            setEditor((current) => (current === editor ? null : current));
            setSaved(message);
            refresh();
          }}
        />
      )}
      {saved && (
        <p className="notice success" role="status">
          {saved}
        </p>
      )}
      {provisioning && (
        <section
          className="panel editor"
          aria-labelledby="pool-provisioning-title"
        >
          <div className="panel-heading">
            <h2 id="pool-provisioning-title">個人 Pool の自動登録</h2>
          </div>
          <dl className="integration-status">
            <div>
              <dt>最終試行</dt>
              <dd>{stamp(provisioning.lastAttempt)}</dd>
            </div>
            <div>
              <dt>未完了</dt>
              <dd>{number.format(provisioning.pending)} 件</dd>
            </div>
          </dl>
          {provisioning.error && (
            <p className="notice error" role="alert">
              {provisioning.error}
            </p>
          )}
          {provisioning.failures?.length ? (
            <ul>
              {provisioning.failures.map((failure) => (
                <li key={failure.poolId}>
                  <strong>{failure.proxmoxUser}</strong>（{failure.poolId}）
                  {failure.error}
                </li>
              ))}
            </ul>
          ) : null}
        </section>
      )}
      <div className="panel">
        <div className="panel-heading">
          <div>
            <h2>個人 Pool</h2>
            <p>数値は割当量 / 上限です。</p>
          </div>
          <button
            className="primary"
            type="button"
            disabled={!reliable || !availablePools.length}
            onClick={() => openEditor()}
          >
            個人 Pool を登録
          </button>
        </div>
        {pools.length === 0 && (
          <p className="empty">
            {reliable && availablePools.length
              ? "監視する Pool と所有者を登録してください。"
              : "Proxmox の正常収集後、取得できた Pool を登録できます。"}
          </p>
        )}
        {pools.length > 0 && (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th scope="col">Pool / 所有者</th>
                  <th scope="col">状態</th>
                  {limits.map((metric) => (
                    <th key={metric.key} scope="col">
                      {metric.label}
                    </th>
                  ))}
                  <th scope="col">通知予定</th>
                  <th scope="col">操作</th>
                </tr>
              </thead>
              <tbody>
                {pools.map((p) => (
                  <tr key={p.id}>
                    <th scope="row">
                      <strong>{p.id}</strong>
                      <span className="secondary">{p.proxmoxUser}</span>
                    </th>
                    <td>
                      {!p.present ? (
                        <span className="badge amber">
                          {p.collectedAt
                            ? "Pool を確認できません"
                            : "初回収集待ち"}
                        </span>
                      ) : p.usage === null ? (
                        <span className="badge amber">計測待ち</span>
                      ) : (
                        <span
                          className={`badge ${p.exceeded.length ? "red" : "green"}`}
                        >
                          {p.exceeded.length ? "超過" : "正常"}
                          {reliable ? "" : "（最終判定）"}
                        </span>
                      )}
                      <span className="secondary">{stamp(p.collectedAt)}</span>
                    </td>
                    {limits.map((metric) => (
                      <td key={metric.key}>
                        <Quota
                          usage={p.usage?.[metric.key]}
                          limit={p.limit[metric.key]}
                          unit={metric.unit}
                        />
                      </td>
                    ))}
                    <td>
                      {p.breachSince ? (
                        <>
                          <span>
                            {deliveryLabels[p.notificationStatus] ?? "—"}
                          </span>
                          <span className="secondary">
                            継続通知 {stamp(p.nextReminder)}
                          </span>
                          {p.nextAttempt && (
                            <span className="secondary">
                              {p.notificationStatus === "retry"
                                ? "再試行"
                                : "初回"}{" "}
                              {stamp(p.nextAttempt)}
                            </span>
                          )}
                          {(!settings.enabled ||
                            !reliable ||
                            !p.present ||
                            settings.webhookError ||
                            !settings.webhookConfigured) && (
                            <span className="secondary">配信保留中</span>
                          )}
                        </>
                      ) : (
                        "—"
                      )}
                    </td>
                    <td>
                      <button
                        type="button"
                        aria-label={p.id + " を編集"}
                        onClick={() => openEditor(p)}
                      >
                        編集
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </>
  );
}

function PoolEditor({
  pool,
  availablePools,
  cancel,
  done,
}: {
  pool?: Pool;
  availablePools: string[];
  cancel: () => void;
  done: (message: string) => void;
}) {
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [removing, setRemoving] = useState(false);

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const limit = Object.fromEntries(
      limits.map(({ key }) => [key, Number(fields.get(key))]),
    ) as Resources;
    const payload: PoolConfig = {
      id: pool?.id ?? String(fields.get("id") ?? ""),
      proxmoxUser: String(fields.get("proxmoxUser") ?? "").trim(),
      limit,
    };
    setBusy(true);
    setError("");
    try {
      await api("pools", {
        method: pool ? "PUT" : "POST",
        body: JSON.stringify(payload),
      });
      done(pool ? "Pool 設定を保存しました。" : "個人 Pool を登録しました。");
    } catch (err) {
      setError((err as Error).message);
      setBusy(false);
    }
  }

  async function remove() {
    if (!pool) return;
    setBusy(true);
    setError("");
    try {
      await api("pools", {
        method: "DELETE",
        body: JSON.stringify({ id: pool.id }),
      });
      done("監視登録を解除しました。");
    } catch (err) {
      setError((err as Error).message);
      setBusy(false);
    }
  }

  return (
    <section className="panel editor" aria-labelledby="pool-editor-title">
      <div className="panel-heading">
        <h2 id="pool-editor-title">
          {pool ? `${pool.id} の設定` : "個人 Pool を登録"}
        </h2>
      </div>
      <form onSubmit={save}>
        <fieldset disabled={busy}>
          <div className="form-grid">
            {!pool && (
              <div className="select-field">
                <label htmlFor="pool-id">Pool</label>
                <select id="pool-id" name="id" required defaultValue="">
                  <option value="" disabled>
                    Proxmox の Pool を選択
                  </option>
                  {availablePools.map((id) => (
                    <option key={id}>{id}</option>
                  ))}
                </select>
              </div>
            )}
            <label>
              Proxmox ユーザー
              <input
                name="proxmoxUser"
                maxLength={255}
                placeholder="user@realm"
                defaultValue={pool?.proxmoxUser}
                required
              />
            </label>
            {limits.map(({ key, label, unit }) => (
              <label key={key}>
                {label} 上限 ({unit})
                <input
                  name={key}
                  type="number"
                  min="0"
                  max={Number.MAX_SAFE_INTEGER}
                  step="1"
                  defaultValue={pool?.limit[key]}
                  required
                />
              </label>
            ))}
          </div>
          {error && (
            <p className="notice error" role="alert">
              {error}
            </p>
          )}
          <div className="actions">
            <button type="submit" className="primary">
              {busy ? "処理中…" : "保存"}
            </button>
            <button type="button" onClick={cancel}>
              キャンセル
            </button>
            {pool && !removing && (
              <button
                className="danger"
                type="button"
                onClick={() => setRemoving(true)}
              >
                監視登録を解除
              </button>
            )}
            {removing && (
              <button className="danger" type="button" onClick={remove}>
                {pool?.id} の監視を解除する
              </button>
            )}
          </div>
        </fieldset>
      </form>
    </section>
  );
}
