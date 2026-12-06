# Proxmox Quota

Proxmox VE 9.3.1 のマルチノードクラスタで、個人 Resource Pool ごとの CPU・メモリ・VM 台数を監視します。管理者は割当量と上限を確認し、超過時には所有者の Proxmox ユーザー名を添えて共通 Discord チャンネルに通知します。VM の作成・操作・Pool 移動は本家 Web UI と Proxmox ACL で行います。

## 構成

```text
ブラウザー → TanStack Start Web → Go 内部 API → PostgreSQL
                 ↓                     ↓
             UniQUE OIDC           Proxmox / Discord Webhook
```

Web は React 19.3、TypeScript 5.9、Vite 8.4、TanStack Start 1.170、Better Auth 1.7.29 を使用します。Go の DB ドライバーは pgx 5.13、DB は PostgreSQL 18.7 です。Go が業務データと Better Auth のマイグレーションを起動時に適用します。 [TanStack Start の Node 配置](https://tanstack.com/start/latest/docs/framework/react/guide/hosting#nodejs--docker) · [Better Auth PostgreSQL](https://better-auth.com/docs/adapters/postgresql) · [Better Auth v1.7.29](https://github.com/better-auth/better-auth/tree/v1.7.29) · [pgx v5.13.0](https://pkg.go.dev/github.com/jackc/pgx/v5@v5.13.0)

## Docker で起動

1. `cp .env.example .env` を実行し、`POSTGRES_PASSWORD`、`BETTER_AUTH_SECRET`、`INTERNAL_API_KEY` に個別の値を設定します。各値は `openssl rand -hex 32` で生成できます。Compose は DB パスワードを接続 URL に埋め込むため、16 進文字列を使います。
2. `docker compose up --build --wait` を実行します。
3. [http://localhost:3000](http://localhost:3000) を開きます。Web のみループバックに公開されます。OIDC 設定が空の場合はログイン画面に未設定と表示されます。
4. 下記の接続設定を追加後に `docker compose up -d --wait` で反映します。正常収集後、「個人 Pool を登録」で既存 Pool、所有者の `user@realm` と上限を入力できます。Discord を使う場合は `.env` に Webhook URL を設定します。

`docker compose logs -f quota-api web` で起動・収集状況を確認できます。Proxmox の CA を追加する場合はローカルの Compose オーバーライドで `quota-api` に PEM を読み取り専用でマウントし、`PROXMOX_CA_FILE` にコンテナ内のパスを設定します。ポートを変更する場合は `WEB_PORT` と `WEB_PUBLIC_ORIGIN` を合わせます。

Go の起動時に `UNIQUE_OIDC_ISSUER must be an HTTPS URL` が出る場合は、Discovery の `issuer` を `https://` から含めて設定します。Web と Go の内部通信に使う `INTERNAL_API_KEY` と、`BETTER_AUTH_SECRET` は個別に生成します。設定を直したら `docker compose up -d --wait` で反映できます。

Linux で Docker ビルド時の依存取得が DNS エラーになる場合は Docker の DNS/プロキシを確認します。ホスト側にのみ名前解決がある開発機では、ローカルの Compose オーバーライドで Web と Go の `build.network` を `host` にしてビルドできます。稼働時は Compose の内部ネットワークを使用します。 [Compose の起動順とヘルスチェック](https://docs.docker.com/compose/how-tos/startup-order/)

Web のホットリロードには Node.js 24 を使います。`web` で `npm ci` 後に `npm run dev -- --port 3000` を実行します。この場合はコンテナの Web を停止し、開発用の Go API と PostgreSQL に到達できる `INTERNAL_API_URL` と `AUTH_DATABASE_URL` を設定してください。ループバックに公開した検証用 DB と `go -C backend run ./cmd/quota` を組み合わせることもできます。Go 1.26.11 の Docker ビルドを同梱しています。

## 外部接続の設定

Compose 用の各設定項目の用途・書式・既定値を `.env.example` のコメントで確認できます。Proxmox の URL・トークン、UniQUE OIDC の発行者・クライアント・ロール、Discord の Webhook URL は導入先で確認してください。 [Compose の設定例](.env.example) · [Kubernetes の設定例](deploy/kubernetes)

### Proxmox

| 設定                  | 内容                                                       |
| --------------------- | ---------------------------------------------------------- |
| `PROXMOX_URL`         | Proxmox の HTTPS オリジン。API パスは Go が付加            |
| `PROXMOX_TOKEN`       | `user@realm!tokenid=<secret>`。Go が `PVEAPIToken=` を付加 |
| `PROXMOX_CA_FILE`     | 必要な場合にクラスタ CA の PEM ファイルを指定              |
| `COLLECT_INTERVAL`    | 正常時の収集開始間隔。初期値 `15m`                         |
| `COLLECT_TIMEOUT`     | 1 回の収集の上限時間。初期値 `5m`。HTTP 1 回は最長 10 秒   |
| `COLLECT_PARALLELISM` | QEMU 設定取得の同時接続数。初期値 `8`、範囲 1〜64          |
| `STALE_AFTER`         | 最終成功から古い情報とみなすまでの時間。初期値 `45m`       |

Proxmox の管理画面で「データセンター → 権限 → ロール → 作成」を開き、`Sys.Audit`、`VM.Audit`、`Pool.Audit` の監視ロールを作成します。「データセンター → 権限 → 追加 → API Token Permission」で、`PROXMOX_TOKEN` の `=` より前にあるトークン ID と監視ロールを選び、パスを `/` にして「伝播」を有効にします。監視専用ユーザーにも同じパスから監視ロールを伝播させます。権限分離されたトークンの有効権限は、ユーザーとトークンの権限の共通部分です。 [Proxmox VE 9.3.1 の配布資料](https://download.proxmox.com/debian/pve/dists/trixie/pve-no-subscription/binary-amd64/pve-docs_9.3.1_all.deb) · [Proxmox VE API トークン](https://pve.proxmox.com/wiki/Proxmox_VE_API#API_Tokens)

`Proxmox permission Sys.Audit missing at /` が表示された場合は、Proxmox ノードで `pveum user token permissions <user@realm> <tokenid>` を実行して、トークンに `/` から伝播する権限を確認できます。`/vms` や `/pool` 以下で参照が除外されていないことも確認してください。変更は次回の定期収集で反映され、成功すると画面の「最終成功」が更新されます。

Proxmox VE 9.3.1 の単独ノードも収集できます。Proxmox が `/cluster/status` のローカルノードに返す `cluster-id` を接続先の識別子に使います。 [Proxmox VE 9.3.1 のクラスタ API 実装](https://download.proxmox.com/debian/pve/dists/trixie/pve-no-subscription/binary-amd64/pve-manager_9.3.1_all.deb)

VM を操作するユーザーの ACL は運用側で設定します。作成先の Pool または新 VM のパスに `VM.Allocate`、クローン元に `VM.Clone`、保存先に `Datastore.AllocateSpace` が基本です。ISO の参照、ブリッジや SDN の `SDN.Use`、作成時の追加設定にも該当する権限を設定します。所属移動では移動元・移動先 Pool の `Pool.Allocate` と、対象 VM の `VM.Allocate` または `Permissions.Modify` が必要です。使う作成・クローン経路と ACL は非管理者アカウントで確認してください。 [pve-manager 9.3.1 の Pool API 実装](https://download.proxmox.com/debian/pve/dists/trixie/pve-no-subscription/binary-amd64/pve-manager_9.3.1_all.deb) · [qemu-server 9.2.24 の QEMU API 実装](https://download.proxmox.com/debian/pve/dists/trixie/pve-no-subscription/binary-amd64/qemu-server_9.2.24_amd64.deb)

#### 個人 Pool の自動登録

Proxmox に接続し、`PROXMOX_POOL_PROVISION_REALM` を指定すると自動登録が有効になります。設定例では `pve` のユーザーを `personal` 配下に登録し、初期上限を 4 vCPU、8192 MiB、10 台にしています。監視のみで使う場合は Realm と作成専用トークンの設定を空欄にします。

有効化後の最初の正常収集で、指定した Realm の有効な既存アカウントを取り込み、以後の正常収集で新しいアカウントを検出します。`root@pam`、監視用・自動作成用トークンの所有者、除外指定したアカウントを対象外にします。個人 Pool を作成し、その Pool のパスに本人のロールを伝播付きで付与してから監視登録します。既に監視登録されている所有者はその登録を使います。

| 設定                             | 内容                                                          |
| -------------------------------- | ------------------------------------------------------------- |
| `PROXMOX_POOL_PROVISION_REALM`   | 取り込む Realm の ID                                          |
| `PROXMOX_POOL_PROVISION_PARENT`  | 親 Pool の ID。既定値は `personal`。親 Pool が無ければ作成    |
| `PROXMOX_POOL_PROVISION_ROLES`   | 所有者に付ける既存の Proxmox ロール名。複数はカンマ区切り     |
| `PROXMOX_POOL_PROVISION_LIMITS`  | 自動登録時の上限。CPU、メモリ MiB、VM 台数の順にカンマ区切り  |
| `PROXMOX_POOL_PROVISION_TOKEN`   | 作成・ACL 付与用のトークンを分ける場合に指定。省略時は `PROXMOX_TOKEN` を兼用 |
| `PROXMOX_POOL_PROVISION_EXCLUDE` | 追加で除外する `user@realm`。複数はカンマ区切り               |

自動作成と ACL 付与に使うトークンとその所有者に、親 Pool の `/pool/personal` などのパスで `Pool.Allocate` と `Permissions.Modify` が伝播するロールを付けます。トークンを兼用する場合は、同じ `PROXMOX_TOKEN` に監視の権限も付けます。本人が本家 UI で Pool を選択するには `Pool.Audit` も必要です。本人のロールには、許可したい VM 操作と Pool の参照に応じて `PVEVMAdmin,PVEPoolUser` などを指定できます。ストレージやネットワークの ACL は利用する対象に付けます。 [Proxmox の権限管理](https://pve.proxmox.com/pve-docs/chapter-pveum.html#pveum_permission_management)

構成を保存し、Compose では `docker compose up -d --wait quota-api` で反映します。管理画面の「個人 Pool」の「自動登録」で、最終試行、未完了件数、直近のエラーを確認できます。新しい Pool は次の収集で割当量が表示されます。

作成予定と Pool の識別用コメントを PostgreSQL に記録します。同じ DB を使う Pod は収集のロックを使って順に処理し、ACL 付与や監視登録が失敗した場合は次の正常収集で同じ Pool から再開します。別のコメントを持つ同名 Pool がある場合はエラーを表示します。作成済みの監視登録を解除した所有者は、自動登録済みとして記録されます。

### UniQUE OIDC と管理者セッション

UniQUE の「アプリケーション管理」で、対象クライアントの「Redirect URIs」に `${WEB_PUBLIC_ORIGIN}/api/auth/callback/unique` を登録します。Docker の既定の URL で開く場合は `http://localhost:3000/api/auth/callback/unique` です。本番の公開オリジンは HTTPS を使い、Go と Web に同じ `UNIQUE_OIDC_ISSUER` を設定してください。 [UniQUE のアプリケーション管理](https://unique.uniproject.jp/dashboard/applications)

UniQUE の「ロール管理」で使うロールの「カスタムID」を確認します。ロール詳細の「紐づいたユーザー」で自分への割り当てを確認できます。ロール管理の権限がない場合は、UniQUE 管理者に割り当て済みロールのカスタムIDを確認してください。ロールを `.env` の `UNIQUE_OIDC_REQUIRED_ROLE` に設定し、Docker では `docker compose up -d --wait web` で反映します。この設定が空の間はログインボタンが無効になります。 [UniQUE のロール管理](https://unique.uniproject.jp/dashboard/roles)

| 設定                                                  | 内容                                                                                      |
| ----------------------------------------------------- | ----------------------------------------------------------------------------------------- |
| `UNIQUE_OIDC_ISSUER`                                  | 確認済みの issuer。末尾のスラッシュも含め ID Token の `iss` と一致                        |
| `UNIQUE_OIDC_DISCOVERY_URL`                           | 省略時は issuer の OIDC Discovery URL。異なる場合は実 URL を設定                          |
| `UNIQUE_OIDC_CLIENT_ID` / `UNIQUE_OIDC_CLIENT_SECRET` | 登録済みの Web クライアント                                                               |
| `UNIQUE_OIDC_TOKEN_AUTH`                              | 既定値は `client_secret_basic`。登録に合わせて `client_secret_post` を指定可能            |
| `UNIQUE_OIDC_ROLE_SOURCE`                             | 既定値は `userinfo`。構成に応じて `id_token` も指定可能                                   |
| `UNIQUE_OIDC_ROLE_POINTER`                            | ロールの JSON Pointer。UniQUE の `roles` 配列を参照する `/roles` が既定値                 |
| `UNIQUE_OIDC_REQUIRED_ROLE`                           | 管理画面を許可するロールの `custom_id`。UniQUE 開発用シードの管理者は `admin`             |
| `UNIQUE_OIDC_EXTRA_SCOPES`                            | 必要な追加スコープを空白区切りで指定。`openid` は常に要求                                 |
| `UNIQUE_OIDC_USERINFO_URL`                            | 既定値は issuer に `/userinfo` を付けた URL。異なる場合は Discovery と照合した URL を指定 |

Better Auth が Authorization Code、PKCE、state、nonce、Discovery の JWKS による ID Token 検証を行います。既定ではログインごとに OIDC アクセストークンを使って UniQUE の UserInfo を取得します。検証済み ID Token の `sub` と応答の `sub` を照合し、UniQUE がその時点で返した `roles` 配列に指定の `custom_id` がある場合にセッションを発行します。取得に失敗した場合やロールが存在しない場合はログインを拒否します。UniQUE は UserInfo のロール取得に追加のスコープを要求しません。 [UniQUE の UserInfo 実装](https://github.com/UniPro-tech/UniQUE/blob/d250751fd3c3c486f8c371d2c13c86449938434b/UniQUE-Auth/src/internal/router/userinfo.go#L91) · [OIDC Discovery](https://github.com/UniPro-tech/UniQUE/blob/d250751fd3c3c486f8c371d2c13c86449938434b/UniQUE-Auth/src/internal/router/metadata.go#L44) · [開発用ロールのシード](https://github.com/UniPro-tech/UniQUE/blob/d250751fd3c3c486f8c371d2c13c86449938434b/UniQUE-DB/manual/3_seed.sql#L65)

認証アカウントの照合は issuer と `sub` に基づきます。UniQUE のロール変更は次のログインで反映され、既存セッションはログインから最長 8 時間で期限が切れます。セッション更新は無効化し、Web の内部 API でも作成時刻からの期限を確認します。 [Better Auth Generic OAuth](https://better-auth.com/docs/plugins/generic-oauth) · [Better Auth セッション管理](https://better-auth.com/docs/concepts/session-management)

ログイン時に記録した issuer が現在の設定と異なる場合や、記録のない旧セッションでは再ログインが必要です。

内部 API のリクエストは Web サーバーが共有鍵で署名します。Go は Web の呼び出し元、検証済み OIDC の issuer と `sub`、セッション ID、有効期限、操作・URL・本文の一致を確認します。設定変更には一意のリクエスト ID を使い、同じ署名付き変更の再適用を防ぎます。`quota_admin_audit` に変更の時刻と操作者を保存します。ブラウザーの管理者 ID やロールヘッダーは認可に使いません。

### Discord

`DISCORD_WEBHOOK_URL` に共通チャンネルの Webhook URL を設定すると配信が有効になります。`DISCORD_REMINDER_HOURS` で継続通知の間隔を指定し、空欄なら DB に保存済みの値を使います。新規 DB の間隔は 72 時間です。URL を保持したまま配信を止める場合は `DISCORD_ENABLED=false` を追加します。Compose では `docker compose up -d --wait quota-api` で設定を反映します。Kubernetes では Go 用 Secret を更新して Go Pod を再起動します。

通知の本文に所有者の Proxmox ユーザー名（`user@realm`）、Pool、集計時刻を記載します。初回と継続通知には超過項目の割当量と上限も載せます。`allowed_mentions` の `parse` は空配列にして、メンションを抑止します。 [Discord Execute Webhook](https://docs.discord.com/developers/resources/webhook#execute-webhook) · [Allowed Mentions](https://docs.discord.com/developers/resources/message#allowed-mentions-object)

## 集計と通知の運用

- 管理画面の「表示を更新」を押すと、定期収集の時刻を待たずに Proxmox の VM と Pool を再収集します。結果が保存されると個人 Pool の割当量が更新されます。複数の操作が重なる場合は同じ再収集の結果を待ちます。
- クラスタ全体の `/cluster/resources?type=vm` から VMID、ノード、所属 Pool を取得します。QEMU の `/nodes/{node}/qemu/{vmid}/config?current=1` から適用済みの設定を取得します。CPU は割当上限の `cores × sockets` を vCPU で計上します。ホットプラグで現時点に接続された `vcpus` による減算は行いません。メモリは `memory` プロパティの `current` を MiB で計上します。省略時は Proxmox の既定値である 1 コア、1 ソケット、512 MiB を適用します。 [Proxmox VE 9.3.1 の API 定義と qm.conf マニュアル](https://download.proxmox.com/debian/pve/dists/trixie/pve-no-subscription/binary-amd64/pve-docs_9.3.1_all.deb)
- 登録済みの個人 Pool に所属する QEMU VM を集計します。停止中の VM とテンプレートも数えます。Pool 移動後は現在の所属で集計します。上限を一項目でも厳密に超えれば超過です。
- 収集開始と終了のクラスタ状態、Pool、VM の所属・配置を照合します。VMID は同じクラスタで一意に扱い、異なるノード・所属の報告が競合する場合は収集をやり直します。前回保存した VM が一覧から消えたときは、参照権限と 2 回続けて安定した収集で欠落を確認してから除外します。途中で失敗すると確認をやり直します。
- クォーラム不足、オフラインノード、部分取得失敗、収集中の構成変化があれば、クラスタ全体で直前の確定値を保持し、通知を保留します。最後に成功した時刻と最後に試した時刻は別に表示します。正常時は QEMU VM につき 1 回の設定取得と少数のクラスタ API 呼び出しで 1 周します。約 500 台での実測をもとに周期・並列数と 1 時間以内の反映を確認してください。
- 超過開始時に初回予定を保存します。成功後に継続通知を予定します。上限内への復帰を確認したときは、未送信・再試行中の超過通知を取り消し、解消通知を 1 件保存します。次に超過したときは新しい初回通知を作成します。
- 未送信と判断できる接続失敗と HTTP 429 は、通知ごとに 1 分から最長 1 時間までの指数バックオフで再試行します。Discord 指定の待ち時間が長い場合はそちらを優先します。401/403/404 で拒否された Webhook については URL の変更まで配信を保留します。 [Discord のレート制限](https://docs.discord.com/developers/topics/rate-limits)
- `wait=true` と応答のメッセージ ID で送信を確認します。接続後のタイムアウト、サーバーエラー、送信中の障害などで到達が確定できない試行は「送信結果不明」と記録します。同じ試行の再送は抑え、超過が続けば通常の間隔で次回通知を行います。履歴の「詳細」には試行時の再試行予定が表示されます。超過中の現在の予定は Pool 一覧の状態欄から確認できます。

### 複数 Pod と再起動

収集と Discord 配信にそれぞれ PostgreSQL のセッションレベル advisory lock を使います。直接接続した PostgreSQL セッションを処理中に保持し、処理結果もそのセッションで書き込みます。収集期限と通知の送信予定は PostgreSQL に保存するため、別 Pod が直後に同じ仕事を取得することを防ぎます。判定・設定更新・送信予定の取得は短いトランザクションで更新します。

配信の試行を PostgreSQL に確定してから Discord へ送ります。送信中にリーダーが失われた場合、次のリーダーは以前の試行を「送信結果不明」として回収します。HTTPS の送信と PostgreSQL の更新には共通トランザクションがないため、到達したか不明の通知は履歴で調査できます。確定済みの成功を通常の再起動で重複送信することはありません。単一の書き込み可能 PostgreSQL を共有し、時刻同期を前提とします。古いバックアップへの復元後は、保存時点より新しい送信を Discord 側の記録と照合してください。 [PostgreSQL 18 advisory lock](https://www.postgresql.org/docs/18/functions-admin.html#FUNCTIONS-ADVISORY-LOCKS)

## Kubernetes

`deploy/kubernetes` は Web と Go の Deployment、各 Service、PostgreSQL StatefulSet と PVC、Go と DB の受信通信を制限する NetworkPolicy を含みます。Go と DB は内部 Service です。Web は Ingress/Gateway で公開でき、Ingress の設定例は [ingress.example.yaml](deploy/kubernetes/ingress.example.yaml) にあります。

1. `backend` と `web` の Dockerfile でイメージを作り、クラスタから取得できるレジストリに登録します。
2. `kubectl apply -f deploy/kubernetes/namespace.yaml` を実行します。`deploy/kubernetes/*.env.example` を Git 管理外の `deploy/kubernetes/secrets/` にコピーし、`.example` を外した名前で実値を設定します。Proxmox、UniQUE、Discord の設定名と自動登録の初期値は `.env.example` と共通です。`api.env` の `DATABASE_URL` と `web.env` の `AUTH_DATABASE_URL` に `postgres.env` と同じ DB パスワードを反映します。Go と Web では `INTERNAL_API_KEY` と `UNIQUE_OIDC_ISSUER` をそろえ、`WEB_PUBLIC_ORIGIN` には公開する HTTPS オリジンを指定します。
3. 各ファイルを `KEY=value` 形式で保存し、Secret を作成または更新します。 [kubectl create secret generic](https://kubernetes.io/docs/reference/kubectl/generated/kubectl_create/kubectl_create_secret_generic/)

   ```bash
   for service in postgres api web; do
     kubectl -n proxmox-quota create secret generic "quota-${service}-env" \
       --from-env-file="deploy/kubernetes/secrets/${service}.env" --dry-run=client -o yaml \
       | kubectl -n proxmox-quota apply -f -
   done
   ```

4. PostgreSQL の永続ボリュームにはクラスタの既定 StorageClass を使います。必要に応じて StatefulSet の `volumeClaimTemplates` に `storageClassName` を設定し、容量と PVC/PV の保持方針を確認します。CA を追加する場合は ConfigMap `quota-api-ca` に PEM を登録し、`api.env` に `PROXMOX_CA_FILE=/run/quota/ca/<ファイル名>` を追加します。
5. `deploy/overlay/kustomization.yaml` に次の設定を書き、`newName` と `newTag` を登録済みのイメージに合わせます。 [Kustomize でイメージを指定する方法](https://kubernetes.io/docs/tasks/manage-kubernetes-objects/kustomization/#customizing)

   ```yaml
   apiVersion: kustomize.config.k8s.io/v1beta1
   kind: Kustomization
   resources:
     - ../kubernetes
   images:
     - name: proxmox-quota-api
       newName: registry.example.invalid/proxmox-quota-api
       newTag: v1
     - name: proxmox-quota-web
       newName: registry.example.invalid/proxmox-quota-web
       newTag: v1
   ```

   `kubectl apply -k deploy/overlay` で適用し、`kubectl -n proxmox-quota get pods,pvc,svc` で確認します。Go は起動時の一時的な DB 接続エラーを最長 30 秒間再試行します。Ingress/Gateway に公開ホストと TLS を設定し、`quota-web:3000` に転送します。
6. NetworkPolicy 対応の CNI で、Go Service には Web Pod、DB には Web/Go Pod が到達できることを確認します。配置例では内部通信にクラスタネットワークを使用します。内部通信の暗号化が必要な環境ではサービスメッシュ等で mTLS を設定し、PostgreSQL の TLS 設定に対応する DSN を使います。

`api.env` や `web.env` の変更時は Secret を更新し、`kubectl -n proxmox-quota rollout restart deployment/quota-api deployment/quota-web` で Pod に反映します。

PostgreSQL は 1 Pod です。Pod の再作成後も PVC を使用します。DB 自体の高可用性が必要な場合は、採用する PostgreSQL 運用方式で単一の書き込み先と復旧手順を決めてください。既存ボリューム作成後の `POSTGRES_PASSWORD` 更新は PostgreSQL のロール側でも行います。DB 権限を分ける場合は、マイグレーション実行後に Web 用 DB ロールへ `user`、`session`、`account`、`verification` の読み書き権限を付与し、`AUTH_DATABASE_URL` にそのロールを設定します。 [Kubernetes StatefulSet](https://kubernetes.io/docs/concepts/workloads/controllers/statefulset/) · [NetworkPolicy](https://kubernetes.io/docs/concepts/services-networking/network-policies/) · [PostgreSQL 18 コンテナのデータディレクトリ](https://hub.docker.com/_/postgres)

### バックアップと復元

定期バックアップは PostgreSQL 18 の `pg_dump` で取得し、アクセス制限・暗号化・保持期間を設定した導入先の外部ストレージに退避します。DB に管理者セッション情報とユーザーの対応情報が含まれます。Secret と CA は組織のシークレット保管手順で別に復旧できるようにします。

```bash
umask 077
kubectl -n proxmox-quota exec quota-postgres-0 -- \
  pg_dump -U quota -d quota --format=custom > quota.dump
kubectl -n proxmox-quota exec -i quota-postgres-0 -- pg_restore --list < quota.dump
```

復元作業では公開を止め、Web と Go の Deployment を停止してから復旧用の空 DB に取り込みます。次は StatefulSet 内の `quota_restored` に復元する例です。既存の DB は保持します。

```bash
kubectl -n proxmox-quota scale deployment quota-web quota-api --replicas=0
kubectl -n proxmox-quota exec quota-postgres-0 -- \
  createdb -U quota -T template0 quota_restored
kubectl -n proxmox-quota exec -i quota-postgres-0 -- \
  pg_restore -U quota --dbname=quota_restored --single-transaction --exit-on-error --no-owner --no-acl < quota.dump
```

件数と履歴を確認し、Go の `DATABASE_URL` と Web の `AUTH_DATABASE_URL` を復元先に向けます。`api.env` に `DISCORD_ENABLED=false` を追加してから Secret を更新し、稼働時のレプリカ数に戻します。収集が正常になってから配信先・履歴・現在の超過状態を確認し、`DISCORD_ENABLED=false` を外して Go の Secret を更新し Pod を再起動すると配信が再開します。セッションを一括で失効させたい場合は、再開前に復元先の `session` テーブルをクリアします。 [PostgreSQL 18 pg_dump](https://www.postgresql.org/docs/18/app-pgdump.html) · [PostgreSQL 18 pg_restore](https://www.postgresql.org/docs/18/app-pgrestore.html)

## テスト

```bash
go -C backend build ./...
go -C backend test -race ./...
cd web
npm ci
npm run build
npm run typecheck
npm test
```

実 DB を使うテストには、スキーマを作成できる検証専用 PostgreSQL の URL を `TEST_DATABASE_URL` に設定します。テストは毎回専用スキーマを作成し、終了時にそのスキーマだけを削除します。Chromium による E2E テストはテスト専用に起動した Go バイナリを使います。

```bash
# リポジトリのルートで TEST_DATABASE_URL を export してから実行
go -C backend test -race -count=1 ./...
quota_bin_dir=$(mktemp -d)
go -C backend build -o "$quota_bin_dir/quota" ./cmd/quota
cd web
npm ci
npx playwright install chromium
npm run build
QUOTA_TEST_BINARY="$quota_bin_dir/quota" npm test
```

`web/tests` のループバック fixture で OIDC のロール拒否と期限、Proxmox 収集、所有者名を含む Discord 通知と管理画面の履歴を検証します。Go のテストでは停止 VM・テンプレート・LXC・適用待ち・移動・削除確認・取得失敗・上限ちょうど・通知の再試行・再起動後の状態保持・署名と排他制御を検証します。実接続前に、実クラスタの参照 ACL、約 500 台での API 負荷と反映時間、実際のノード間移動、UniQUE の最新ロールの取得と照合、Discord チャンネルへの配信、配置先の PVC とバックアップ先を確認してください。
