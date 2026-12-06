import {
  QueryClient,
  QueryClientProvider,
  useMutation,
  useQuery,
} from "@tanstack/react-query";
import {
  createRootRoute,
  createRoute,
  createRouter,
  Link,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router";
import {
  ArrowRight,
  History,
  LayoutGrid,
  LogOut,
  Server,
  SlidersHorizontal,
} from "lucide-react";
import { useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import { APIError, logIn, logOut, meQuery, operationsQuery } from "./api";
import { AdminPage } from "./admin";
import { ConsolePage } from "./console";
import { CreatePage, VMList } from "./fleet";
import { HistoryPage } from "./history";
import { DetailPage } from "./vm";
import { Blank, Button, ErrorMessage, Loading } from "./ui";
import type { Operation } from "./types";
import "@fontsource-variable/noto-sans-jp";
import "./styles.css";

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      retry: (count, err) =>
        count < 1 && !(err instanceof APIError && err.status < 500),
    },
  },
});

function SessionContent() {
  const [client] = useState(
    () =>
      new QueryClient({
        defaultOptions: queryClient.getDefaultOptions(),
      }),
  );
  useEffect(() => {
    const finished = new Set<number>();
    const unsubscribe = client.getQueryCache().subscribe((event) => {
      if (
        event.type !== "updated" ||
        event.action.type !== "success" ||
        event.query.queryKey[0] !== "operations"
      )
        return;
      const operations = event.query.state.data as Operation[] | undefined;
      let refresh = false;
      for (const operation of operations ?? []) {
        if (
          !["succeeded", "failed"].includes(operation.state) ||
          finished.has(operation.id)
        )
          continue;
        finished.add(operation.id);
        refresh = true;
      }
      if (refresh) {
        for (const key of ["vm", "vms", "users", "me"])
          void client.invalidateQueries({ queryKey: [key] });
        void queryClient.invalidateQueries({ queryKey: meQuery.queryKey });
      }
    });
    return () => {
      unsubscribe();
      client.clear();
    };
  }, [client]);
  return (
    <QueryClientProvider client={client}>
      <OperationObserver />
      <Outlet />
    </QueryClientProvider>
  );
}

function OperationObserver() {
  useQuery(operationsQuery());
  return null;
}

function Brand() {
  return (
    <span className="brand">
      <span className="brand-mark">
        <Server size={21} />
      </span>
      <span>仮想基盤ポータル</span>
    </span>
  );
}

function Login({ denied }: { denied: boolean }) {
  const login = useMutation({
    mutationFn: logIn,
    onSuccess: (data) => window.location.assign(data.url),
  });
  const failed = new URLSearchParams(window.location.search).has("loginError");
  return (
    <main className="login">
      <div className="login-band">
        <Brand />
      </div>
      <section className="login-card">
        <div className="login-icon">
          <Server size={28} />
        </div>
        <h1>仮想基盤ポータル</h1>
        <p>UniQUE アカウントで仮想マシンにアクセス</p>
        {(denied || failed) && (
          <p className="notice error" role="alert">
            ログインまたはアクセス権の確認に失敗しました。
          </p>
        )}
        <ErrorMessage error={login.error} />
        <Button
          className="button primary login-button"
          disabled={login.isPending}
          onClick={() => login.mutate()}
        >
          {login.isPending ? "UniQUE に接続中…" : "UniQUE でログイン"}{" "}
          <ArrowRight size={17} />
        </Button>
      </section>
    </main>
  );
}

function Shell() {
  const me = useQuery(meQuery);
  const logout = useMutation({
    mutationFn: logOut,
    onSuccess: () => {
      queryClient.clear();
      window.location.assign("/");
    },
  });
  if (me.isPending)
    return (
      <main className="login">
        <Loading label="セッションを確認中" />
      </main>
    );
  if (me.error instanceof APIError && [401, 403].includes(me.error.status))
    return <Login denied={me.error.status === 403} />;
  if (!me.data || me.isError)
    return (
      <main className="login">
        <section className="login-card">
          <h1>接続を確認してください</h1>
          <ErrorMessage error={me.error} />
          <Button
            className="button secondary"
            onClick={() => void me.refetch()}
          >
            再試行
          </Button>
        </section>
      </main>
    );
  return (
    <div className="app">
      <aside className="sidebar">
        <Link to="/" className="brand-link">
          <Brand />
        </Link>
        <nav aria-label="メインナビゲーション">
          <Link to="/" activeOptions={{ exact: true }}>
            <LayoutGrid size={18} />
            仮想マシン
          </Link>
          <Link to="/history">
            <History size={18} />
            操作履歴
          </Link>
          {me.data.role === "admin" && (
            <Link to="/admin">
              <SlidersHorizontal size={18} />
              管理
            </Link>
          )}
        </nav>
        <div className="account">
          <div className="avatar" aria-hidden>
            {me.data.name.slice(0, 1).toUpperCase()}
          </div>
          <div className="account-text">
            <strong>{me.data.name}</strong>
            <span>{me.data.role === "admin" ? "管理者" : "一般ユーザー"}</span>
          </div>
          <Button
            className="icon-button"
            aria-label="ログアウト"
            title="ログアウト"
            disabled={logout.isPending}
            onClick={() => logout.mutate()}
          >
            <LogOut size={18} />
          </Button>
        </div>
      </aside>
      <main className="main">
        <header className="topbar">
          <span>管理ポータル</span>
          <span className="role">
            {me.data.role === "admin" ? "管理者" : "一般ユーザー"}
          </span>
        </header>
        <div className="content">
          <ErrorMessage error={logout.error} />
          <SessionContent key={`${me.data.id}:${me.data.role}`} />
        </div>
      </main>
    </div>
  );
}

const root = createRootRoute({
  component: Shell,
  notFoundComponent: () => (
    <Blank>
      ページが見つかりません <Link to="/">VM 一覧に戻る</Link>
    </Blank>
  ),
});
const list = createRoute({
  getParentRoute: () => root,
  path: "/",
  component: VMList,
});
const create = createRoute({
  getParentRoute: () => root,
  path: "/vms/new",
  component: CreatePage,
});
const detail = createRoute({
  getParentRoute: () => root,
  path: "/vms/$id",
  component: () => <DetailPage id={Number(detail.useParams().id)} />,
});
const consoleRoute = createRoute({
  getParentRoute: () => root,
  path: "/vms/$id/console",
  component: () => <ConsolePage id={Number(consoleRoute.useParams().id)} />,
});
const admin = createRoute({
  getParentRoute: () => root,
  path: "/admin",
  component: AdminPage,
});
const history = createRoute({
  getParentRoute: () => root,
  path: "/history",
  component: HistoryPage,
});
const router = createRouter({
  routeTree: root.addChildren([
    list,
    create,
    detail,
    consoleRoute,
    admin,
    history,
  ]),
  defaultPreload: "intent",
  scrollRestoration: true,
});

declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router;
  }
}

createRoot(document.getElementById("root")!).render(
  <QueryClientProvider client={queryClient}>
    <RouterProvider router={router} />
  </QueryClientProvider>,
);
