# 仮想基盤ポータル

Proxmox VE の QEMU/KVM 仮想マシンを管理する日本語の Web ポータルです。一般ユーザーは UniQUE でログインし、公開されたリソースと自分の上限の範囲で VM を操作できます。管理者は利用者の上限、公開リソース、管理対象 VM と操作履歴を確認できます。

Vite、React、TanStack Router、TanStack Query、Base UI で構成した画面を Go が配信します。ブラウザからは認証、API、noVNC を同じオリジンで利用します。Go は内部ネットワークで Node.js の Better Auth にセッションを照会し、Proxmox VE へ専用 API トークンで接続します。PostgreSQL に認証情報、VM の所有者、上限、予約、操作履歴を保存します。

## 起動

1. `.env` がなければ `cp .env.example .env` で作成します。UniQUE と Proxmox VE の設定を入力し、`POSTGRES_PASSWORD`、`BETTER_AUTH_SECRET`、`INTERNAL_API_KEY` に個別に生成した値を設定します。`openssl rand -hex 32` で URL に埋め込める値を生成できます。
2. `docker compose up --build -d --wait` を実行します。Docker Compose は `.env` を読み込み、Go は起動時に SQL マイグレーションを適用します。
3. `WEB_PUBLIC_ORIGIN` をブラウザで開きます。既定値は `http://localhost:3000` です。公開ポートを変更する場合は `WEB_PORT` と UniQUE に登録したコールバックもそろえます。
4. 管理者と一般ユーザーで一度ずつログインします。最初のログインで利用者が登録されます。管理者は **管理 → ユーザー** で上限を設定し、**管理 → 公開リソース** でノードと関連リソースを指定します。上限の初期値は各項目とも 0 です。

Compose はループバックに Go のポートだけを公開します。`portal_data` ボリュームに DB を保存します。旧アプリのテーブルや VM を引き継ぐ処理はありません。既存 VM は Proxmox VE に残り、ポータルで作成またはクローンした VM が管理対象になります。

[設定例](.env.example) · [Compose](compose.yaml) · [マイグレーション](backend/internal/portal/migrations)

### 旧アプリからの切り替え

新しいポータルを起動する前に、旧アプリの `compose.yaml` と `.env` を使って旧 Compose プロジェクトを停止します。`stop` で停止すると旧データベースのボリュームを保持できます。旧環境でプロジェクト名を指定していた場合は、同じ名前を `-p` で指定してください。

```sh
docker compose --env-file /path/to/old/.env -f /path/to/old/compose.yaml stop
```

停止後、このリポジトリの「起動」の手順を実行します。

## UniQUE

UniQUE のクライアントに `${WEB_PUBLIC_ORIGIN}/api/auth/callback/unique` を Redirect URI として登録します。既定値は `http://localhost:3000/api/auth/callback/unique` です。公開運用では HTTPS のオリジンを登録します。必要な Scope は `openid` です。追加 Scope が必要な環境では `UNIQUE_OIDC_EXTRA_SCOPES` に空白区切りで指定します。 [UniQUE のアプリケーション管理](https://unique.uniproject.jp/dashboard/applications)

| 設定                                                  | 値                                                                                       |
| ----------------------------------------------------- | ---------------------------------------------------------------------------------------- |
| `UNIQUE_OIDC_ISSUER`                                  | Discovery と ID Token の `iss` に記載される issuer。末尾のスラッシュも含めて一致させます |
| `UNIQUE_OIDC_DISCOVERY_URL`                           | 省略時は issuer の `/.well-known/openid-configuration`                                   |
| `UNIQUE_OIDC_USERINFO_URL`                            | 省略時は Discovery の `userinfo_endpoint`。記載がない場合は issuer の `/userinfo`        |
| `UNIQUE_OIDC_CLIENT_ID` / `UNIQUE_OIDC_CLIENT_SECRET` | 登録したクライアントの値                                                                 |
| `UNIQUE_OIDC_TOKEN_AUTH`                              | 既定は `client_secret_basic`。登録に応じて `client_secret_post` を指定可能               |
| `UNIQUE_OIDC_ADMIN_ROLE` / `UNIQUE_OIDC_USER_ROLE`    | ロール管理に表示される異なるカスタム ID                                                  |
| `AUTH_SESSION_SECONDS`                                | Better Auth セッションの有効期間。既定は 28,800 秒                                       |

Better Auth の Generic OAuth が Authorization Code、PKCE、state、nonce、Discovery の JWKS を使用します。ポータルは検証済み ID Token と UserInfo の `sub` を照合し、`issuer` と `sub` の組で利用者を識別します。 [Better Auth Generic OAuth](https://better-auth.com/docs/plugins/generic-oauth)

UserInfo の `roles` は `[{ "custom_id": "設定した値" }]` と、UniQUE が返すカスタム ID の文字列配列 `["設定した値"]` に対応します。両方のカスタム ID を持つ利用者には管理者権限を付与します。該当ロールがない場合、`sub` が一致しない場合、UserInfo を確認できない場合はアクセスを拒否します。 [UniQUE のロール管理](https://unique.uniproject.jp/dashboard/roles) · [UserInfo 実装](https://github.com/UniPro-tech/UniQUE/blob/main/UniQUE-Auth/src/internal/router/userinfo.go#L88)

ロールの付与と取り消しは UniQUE で行います。Go は API リクエストごとに Better Auth と UserInfo に照会します。コンソールでも既定で 2 秒おきに再確認し、ログアウト、セッション失効、ロール取り消し、認可確認の失敗でアクセス権を失うと接続を閉じます。`CONSOLE_RECHECK_SECONDS` で 1〜10 秒の範囲を指定できます。

## Proxmox VE

ポータル専用のプールを事前に作成し、`PROXMOX_POOL` に設定します。専用ユーザーと権限分離を有効にした API トークンを作成し、`PROXMOX_TOKEN` に `USER@REALM!TOKENID=SECRET` 形式で設定します。タスク照合にはトークンの識別子を使うため、このトークンはポータル専用にしてください。権限分離を使うとトークンに付与した権限とユーザーの権限の共通部分が有効になります。 [Proxmox VE のユーザー管理](https://pve.proxmox.com/pve-docs/pveum.1.html)

| ACL のパス                                                           | 権限                                                                                                                                                                                                                                                        |
| -------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `/pool/<専用プール>`                                                 | 伝播ありで `VM.Allocate`、`VM.Audit`、`VM.PowerMgmt`、`VM.Console`、`VM.Config.CPU`、`VM.Config.Memory`、`VM.Config.Disk`、`VM.Config.CDROM`、`VM.Config.HWType`、`VM.Config.Network`、`VM.Config.Options`、`VM.Config.Cloudinit`、`VM.Clone`、`VM.Migrate` |
| `/vms/<公開テンプレートの VMID>`                                     | `VM.Audit`、`VM.Clone`。Proxmox の構成に応じてテンプレートのディスク参照に `VM.Config.Disk`                                                                                                                                                                 |
| `/storage/<VM 用ストレージ>`                                         | `Datastore.Audit`、`Datastore.AllocateSpace`                                                                                                                                                                                                                |
| `/storage/<ISO 用ストレージ>`                                        | `Datastore.Audit`                                                                                                                                                                                                                                           |
| `/sdn/zones/<zone>/<vnet>` または `/sdn/zones/localnetwork/<bridge>` | 接続を許可するネットワークに `SDN.Use`                                                                                                                                                                                                                      |
| `/nodes/<公開ノード>`                                                | KVM の対応状況を自動判定する場合は `Sys.Audit`                                                                                                                                                                                                              |

複製、移動などの権限は利用する機能に応じて付与します。各ストレージに適切なコンテンツ種別を設定し、ISO とテンプレートは先に Proxmox VE に用意します。Proxmox VE の API スキーマは稼働バージョンの API Viewer で確認できます。 [Proxmox VE API Viewer](https://pve.proxmox.com/pve-docs/api-viewer/) · [ストレージ](https://pve.proxmox.com/pve-docs/chapter-pvesm.html)

フルクローンの可否は Proxmox の機能応答で判定します。別ノードへのクローンは共有ストレージが利用できる場合に行えます。ノード移動の候補はクラスタの移行事前チェックと公開範囲から算出します。

ISO から VM を作成する場合、CPU の仮想化支援が公開されていないノードではソフトウェアエミュレーションが既定になります。停止中の VM は **ハードウェア → 実行方式を変更** で切り替えられます。 [Proxmox VE のノード状態 API](https://github.com/proxmox/pve-manager/blob/master/PVE/API2/Nodes.pm#L532)

### WebSocket とリバースプロキシ

Go が `vncproxy` と `vncwebsocket` に接続し、RFB のバイナリフレームをブラウザに中継します。`/ws/` は Go へ転送し、`Origin`、Cookie、HTTP/1.1 の WebSocket Upgrade を通してください。ブラウザの公開オリジンが HTTPS の場合は `wss://` で接続します。リバースプロキシのアイドルタイムアウトは 60 秒以上を目安にします。 [noVNC RFB API](https://novnc.com/noVNC/docs/API.html)

Nginx を使う場合の `server` 内の例です。TLS 終端で使うホスト名を `WEB_PUBLIC_ORIGIN` と一致させます。

```nginx
location /ws/ {
    proxy_pass http://127.0.0.1:3000;
    proxy_http_version 1.1;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_set_header Host $http_host;
    proxy_read_timeout 65s;
}
location / {
    proxy_pass http://127.0.0.1:3000;
    proxy_set_header Host $http_host;
}
```

接続開始用の短命チケットは Go プロセス内に保存されます。複数の Go レプリカを使う場合は、コンソール開始 API と WebSocket を同じレプリカに送るセッションアフィニティを設定します。

## 割り当てと操作履歴

- 停止中の VM、取り外し済みの仮想ディスク、保留中の構成変更も割り当てに含まれます。上限を下げても既存 VM は保持され、上限を超えている項目の追加割り当てが拒否されます。
- Go は所有者の行をロックし、使用済みと予約済みを合算して同じトランザクションで追加枠を予約します。変更リクエストには `Idempotency-Key` を付けます。同じ操作者、キー、入力の再送では同じ操作を返します。
- 公開リソースを使う操作は Proxmox VE への送信を決定する時点で、最新の公開範囲に対して確認します。
- ワーカーは UPID の終了状態と実際の VM 構成を確認して予約を確定または解放します。応答が失われた場合は、専用トークン・対象 VM・処理種類と送信前のタスク一覧を照合します。結果を確定できない操作は自動で再送せず、予約と対象 VM の操作ロックを保持します。

UPID が不明で「照合中」の操作を解消するには、管理者が Proxmox VE のタスクログと VM・ストレージを確認し、遅延中の送信や実行中の処理がないことを確認してください。空のタスク一覧だけでは十分ではありません。確認後、管理者セッションで `POST /api/admin/operations/{id}/resolve` に公開オリジンと `{"confirm":true,"note":"照合結果"}` を送ります。ポータルは実際の割当または VM とディスクの不存在を確認し、操作を失敗として記録して予約を解放します。照合できない場合は予約を保持します。

- ポータルは管理対象 VM のメモ欄に所有権を照合する識別子を保存します。対象 VM はポータル経由で管理し、Proxmox 側でメモ欄を編集する運用や、ポータル以外から同時に構成を変更する運用は避けてください。

## テスト

```sh
(cd web && npm ci && npm run typecheck && npm test && npm run build)
(cd auth && npm ci && npm test)
(cd backend && go test ./...)
```

ブラウザ統合テストは Playwright Chromium、Go、Node.js、検証用 PostgreSQL を使います。`npm run test:e2e` は最初にフロントエンドをビルドします。モック OIDC は署名済み ID Token と UserInfo を返し、モック Proxmox は所有権、UPID、失敗・応答喪失と RFB の画面・入力を再現します。テストは PostgreSQL に一時データベースを作成して終了時に削除します。

```sh
docker run --rm -d --name portal-test-postgres -e POSTGRES_PASSWORD=portal_test \
  -p 127.0.0.1:15432:5432 postgres:18-alpine
(cd web && npx playwright install chromium)
(cd web && TEST_DATABASE_URL=postgresql://postgres:portal_test@127.0.0.1:15432/postgres npm run test:e2e)
docker stop portal-test-postgres
```

## 検証記録

- モック UniQUE とモック Proxmox VE を使った Chromium 統合テストで、ロールと所有権、上限設定、VM 操作、UPID、同時作成、再送、作成失敗・応答喪失からの回復、noVNC の表示・入力、ログアウト・期限切れ・ロール取り消しによる切断を確認しました。実行方式の切り替えと、スナップショット・バックアップ・復元 API の提供終了も確認しました。
- Proxmox VE 9.3.1 で、ISO からの作成時の KVM 判定、ソフトウェアエミュレーションでの起動、停止後の実行方式の切り替え、vCPU・メモリの変更、強制停止、フルクローン、削除を確認しました。noVNC のゲスト画面、キーボードとマウスへの反応も確認しました。実機操作のポータル認証にはモック UniQUE を使用しました。
- 実機 UniQUE では Discovery、登録済みコールバック、`pve_member` アカウントのログインと一般ユーザーとしてのセッション発行を確認しました。実機での管理者ログイン・ロール変更、KVM ハードウェア支援、複数ノード間の実機移行、最小 ACL に絞ったトークンでの再検証は未実施です。
