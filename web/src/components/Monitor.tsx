import { useEffect, useState } from "react";
import { api, stamp, useAPI } from "../lib/client";
import type {
  Collection,
  CollectionRequest,
  DashboardData,
} from "../lib/types";
import { PoolView } from "./PoolView";
import { DeliveryHistory, NotificationSettings, VMInventory } from "./Views";

const views = [
  { id: "pools", label: "個人 Pool" },
  { id: "vms", label: "VM 一覧" },
  { id: "notifications", label: "送信履歴" },
  { id: "settings", label: "通知設定" },
] as const;
type View = (typeof views)[number]["id"];

const collectingLabels = {
  ok: "取得正常",
  error: "取得失敗",
  not_configured: "Proxmox 未接続",
  waiting: "初回取得待ち",
  confirming: "削除確認中",
};

function CollectionStatus({ collection }: { collection: Collection }) {
  const { status, stale, lastSuccess, lastAttempt, error } = collection;
  return (
    <section className="collection" aria-label="Proxmox 収集状況">
      <div className="collection-badges">
        <span
          className={`badge ${status === "ok" ? "green" : status === "error" ? "red" : "amber"}`}
        >
          {collectingLabels[status]}
        </span>
        {stale && <span className="badge amber">古い情報</span>}
      </div>
      <dl>
        <div>
          <dt>最終成功</dt>
          <dd>{stamp(lastSuccess)}</dd>
        </div>
        <div>
          <dt>最終試行</dt>
          <dd>{stamp(lastAttempt)}</dd>
        </div>
      </dl>
      {error && <p className="collection-error">{error}</p>}
    </section>
  );
}

export function Monitor({
  actor,
}: {
  actor: { name: string; expiresAt: string };
}) {
  const [view, setView] = useState<View>("pools");
  const [revision, setRevision] = useState(0);
  const [dashboardTick, setDashboardTick] = useState(0);
  const [collectionRequest, setCollectionRequest] = useState<
    number | "submitting" | null
  >(null);
  const [collectionNotice, setCollectionNotice] = useState<{
    message: string;
    tone: "success" | "error" | "pending";
  } | null>(null);
  const [signOutError, setSignOutError] = useState(false);
  const refresh = () => setRevision((value) => value + 1);
  const { data, error, loading } = useAPI<DashboardData>(
    "dashboard",
    revision + dashboardTick,
  );
  const current = views.find((item) => item.id === view);

  useEffect(() => {
    const timer = window.setInterval(
      () => setDashboardTick((value) => value + 1),
      15000,
    );
    return () => window.clearInterval(timer);
  }, []);

  useEffect(() => {
    const expires = new Date(actor.expiresAt).getTime();
    const timer = window.setTimeout(
      () => window.location.replace("/"),
      Math.max(0, expires - Date.now()),
    );
    return () => window.clearTimeout(timer);
  }, [actor.expiresAt]);

  useEffect(() => {
    if (typeof collectionRequest !== "number") return;
    const controller = new AbortController();
    let timer: number | undefined;

    async function poll() {
      try {
        const result = await api<CollectionRequest>(
          `collection?id=${collectionRequest}`,
          { signal: controller.signal },
        );
        if (controller.signal.aborted) return;
        if (result.status === "pending") {
          timer = window.setTimeout(poll, 1500);
          return;
        }
        if (result.status === "ok") {
          setCollectionNotice({
            message: "Proxmox の VM と Pool を更新しました。",
            tone: "success",
          });
        } else if (result.status === "confirming") {
          setCollectionNotice({
            message: "削除候補の確認待ちです。",
            tone: "pending",
          });
        } else {
          setCollectionNotice({
            message: `再収集に失敗しました。${result.error}`,
            tone: "error",
          });
        }
        setCollectionRequest(null);
        setRevision((value) => value + 1);
      } catch (err) {
        if (controller.signal.aborted) return;
        setCollectionNotice({
          message:
            err instanceof Error
              ? err.message
              : "再収集の結果を確認できませんでした。",
          tone: "error",
        });
        setCollectionRequest(null);
      }
    }

    void poll();
    return () => {
      controller.abort();
      window.clearTimeout(timer);
    };
  }, [collectionRequest]);

  async function collect() {
    setCollectionRequest("submitting");
    setCollectionNotice(null);
    try {
      const request = await api<CollectionRequest>("collection", {
        method: "POST",
      });
      setCollectionRequest(request.id);
    } catch (err) {
      setCollectionNotice({
        message:
          err instanceof Error
            ? err.message
            : "再収集をリクエストできませんでした。",
        tone: "error",
      });
      setCollectionRequest(null);
    }
  }

  async function signOut() {
    try {
      const response = await fetch("/api/auth/sign-out", { method: "POST" });
      if (!response.ok) throw new Error();
      window.location.assign("/");
    } catch {
      setSignOutError(true);
    }
  }

  return (
    <div className="app">
      <header className="app-header">
        <div className="header-content">
          <div className="brand">
            <span className="brand-mark" aria-hidden="true">
              PQ
            </span>{" "}
            Proxmox Quota
          </div>
          <div className="profile">
            <div>
              <strong>{actor.name}</strong>
              <small>期限 {stamp(actor.expiresAt)}</small>
            </div>
            <button type="button" onClick={signOut}>
              ログアウト
            </button>
          </div>
        </div>
      </header>
      <main className="workspace">
        {signOutError && (
          <p className="notice error" role="alert">
            ログアウトできませんでした。通信状態を確認してください。
          </p>
        )}
        <div className="workspace-title">
          <div>
            <div className="context">Proxmox VE</div>
            <h1>リソース監視</h1>
          </div>
          <button
            type="button"
            onClick={collect}
            disabled={loading || collectionRequest !== null}
          >
            {collectionRequest !== null ? "Proxmox から取得中…" : "表示を更新"}
          </button>
        </div>
        {data && <CollectionStatus collection={data.collection} />}
        {collectionNotice && (
          <p
            className={`notice ${collectionNotice.tone}`}
            role={collectionNotice.tone === "error" ? "alert" : "status"}
          >
            {collectionNotice.message}
          </p>
        )}
        {error && (
          <p className="notice error" role="alert">
            {error} <a href="/">画面を開き直す</a>
          </p>
        )}
        {!data && loading && <p role="status">管理データを読み込み中…</p>}
        <nav className="section-tabs" aria-label="管理画面">
          {views.map((item) => (
            <button
              type="button"
              key={item.id}
              aria-current={view === item.id ? "page" : undefined}
              onClick={() => setView(item.id)}
            >
              {item.label}
            </button>
          ))}
        </nav>
        <section aria-labelledby="section-title">
          <h2 className="sr-only" id="section-title">
            {current?.label}
          </h2>
          {view === "pools" && data && (
            <PoolView dashboard={data} refresh={refresh} />
          )}
          {view === "vms" && <VMInventory revision={revision} />}
          {view === "notifications" && <DeliveryHistory revision={revision} />}
          {view === "settings" && data && (
            <NotificationSettings settings={data.settings} refresh={refresh} />
          )}
        </section>
      </main>
    </div>
  );
}
