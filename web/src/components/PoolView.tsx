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

  function openEditor(pool?: Pool) {
    setSaved("");
    setEditor({ id: ++nextEditorId.current, pool });
  }

  return (
    <>
      <div className="section-actions">
        {pools.length > 0 && <p className="table-note">割当量 / 上限</p>}
        <button
          className="primary"
          type="button"
          disabled={!reliable || !availablePools.length}
          onClick={() => openEditor()}
        >
          個人 Pool を登録
        </button>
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
        <details className="provisioning">
          <summary>
            自動登録
            {provisioning.pending > 0 && (
              <span>未完了 {number.format(provisioning.pending)} 件</span>
            )}
            {(provisioning.error || Boolean(provisioning.failures?.length)) && (
              <span className="badge red">エラー</span>
            )}
          </summary>
          <dl className="metadata">
            <div>
              <dt>最終試行</dt>
              <dd>{stamp(provisioning.lastAttempt)}</dd>
            </div>
          </dl>
          {provisioning.error && (
            <p className="notice error" role="alert">
              {provisioning.error}
            </p>
          )}
          {provisioning.failures?.length ? (
            <ul className="detail-list">
              {provisioning.failures.map((failure) => (
                <li key={failure.poolId}>
                  <strong>{failure.proxmoxUser}</strong>（{failure.poolId}）
                  {failure.error}
                </li>
              ))}
            </ul>
          ) : null}
        </details>
      )}
      {pools.length === 0 ? (
        <p className="empty">登録済みの個人 Pool はありません。</p>
      ) : (
        <div className="table-wrap" role="region" aria-label="個人 Pool 一覧" tabIndex={0}>
          <table>
            <thead>
              <tr>
                <th scope="col">Pool / 所有者</th>
                <th scope="col">状態</th>
                {limits.map(({ key, label, unit }) => (
                  <th key={key} scope="col">{label} ({unit})</th>
                ))}
                <th scope="col">操作</th>
              </tr>
            </thead>
            <tbody>
              {pools.map((p) => (
                <tr key={p.id}>
                  <th scope="row" className="id-cell">
                    {p.id}
                    <span className="secondary">{p.proxmoxUser}</span>
                  </th>
                  <td>
                    {!p.present ? (
                      <span className="badge amber">
                        {p.collectedAt ? "Pool を確認できません" : "初回収集待ち"}
                      </span>
                    ) : p.usage === null ? (
                      <span className="badge amber">計測待ち</span>
                    ) : (
                      <span className={`badge ${p.exceeded.length ? "red" : "green"}`}>
                        {p.exceeded.length ? "超過" : "正常"}
                        {reliable ? "" : "（最終判定）"}
                      </span>
                    )}
                    {p.collectedAt && p.collectedAt !== collection.lastSuccess && (
                      <span className="secondary">集計 {stamp(p.collectedAt)}</span>
                    )}
                    {p.breachSince && (
                      <details className="row-details">
                        <summary>{deliveryLabels[p.notificationStatus] ?? "通知予定"}</summary>
                        {p.nextReminder && (
                          <span className="secondary">継続通知 {stamp(p.nextReminder)}</span>
                        )}
                        {p.nextAttempt && (
                          <span className="secondary">
                            {p.notificationStatus === "retry" ? "再試行" : "初回"}{" "}
                            {stamp(p.nextAttempt)}
                          </span>
                        )}
                        {(!settings.enabled || !reliable || !p.present ||
                          settings.webhookError || !settings.webhookConfigured) && (
                          <span className="secondary">配信保留中</span>
                        )}
                      </details>
                    )}
                  </td>
                  {limits.map(({ key }) => {
                    const usage = p.usage?.[key];
                    const over = p.exceeded.some((metric) => metric.resource === key);
                    return (
                      <td key={key} className={over ? "quota quota-over" : "quota"}>
                        <strong>{usage === undefined ? "—" : number.format(usage)}</strong>{" "}
                        <span>/ {number.format(p.limit[key])}</span>
                      </td>
                    );
                  })}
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
    <section className="editor" aria-labelledby="pool-editor-title">
      <h2 id="pool-editor-title">
        {pool ? `${pool.id} の設定` : "個人 Pool を登録"}
      </h2>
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
