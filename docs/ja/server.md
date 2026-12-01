# サーバーで動かす

チームのサーバーに acron を置き、TLS を終えるプロキシ（ALB など）の後ろで、複数の人やクライアントから使う形です。個人のマシンで使うときは何も変わりません。

```yaml
# ~/.acron/config.yaml
server:
  url: https://acron.example.internal   # 人とクライアントがつなぐ URL（プロキシの URL）
```

- `server.url` を書いたときだけ、`ACRON_ADDR` にループバック以外（`0.0.0.0:7319` など）を使えます。acron 自身は HTTP のままなので、TLS はプロキシで終え、acron のポートにはプロキシからだけつながるようにしてください（セキュリティグループなど）
- `server.url` のホストへの要求と、そのオリジンのダッシュボードからの操作を受け付けます。`https` なら、ダッシュボードの Cookie を HTTPS のときだけ送らせます（`Secure`）
- **API キー**: クライアント（監視のエージェント、CI など）には、ロールつきのキーを渡します。キーはデーモンのマシンで、ソケットから作ります

  ```sh
  acron token create -role read monitor   # 見るだけ。キーはこのときだけ表示されます
  acron token create -role write ci       # 作る・変える・実行もできる
  acron token ls                          # 名前、ロール、作った時刻、最後に使った時刻
  acron token rm monitor                  # 取り消す
  ```

  クライアントは `Authorization: Bearer <キー>` を付けて REST と MCP（`POST /mcp`）を呼びます。Claude Code なら `claude mcp add --transport http acron https://acron.example.internal/mcp --header "Authorization: Bearer <キー>"`。DB にはキーのハッシュだけを残します
- **ロール**: `read` は見るだけ（一覧、詳細、ログ、実行の履歴、待ち行列、タイムライン、出来事、グループ、状態、スケジュールのプレビュー。MCP は読むだけのツール）。`write` は作る・変える・消す・実行・やり直し・止める・一時停止・再開・項目のリセット・試しに実行（事前チェックを動かすため）もできます。`read` のキーで書き換えの要求を送ると 403 です
- ソケット（同じマシンの CLI と MCP の中継）と、`acron ui` のログインは、すべてできます（`write`）。データディレクトリの `token` はこのマシン専用で、TCP では受け付けません
- **人のログイン（AWS の ALB）**: ALB の OIDC の認証（Google Workspace など）でログインした人を、ALB が渡す署名つきの身元（`x-amzn-oidc-data` の JWT）で受け付けます。acron は、その署名（ALB の公開鍵。リージョンごとの URL から鍵の ID で取り、覚えておく）、署名した ALB（`server.alb.signer`）、有効期限を確かめ、JWT のメールアドレスを身元にします。ALB を通らずに偽のヘッダーを付けても入れません。ALB の OIDC には `email` のスコープを付けてください

  ```yaml
  server:
    url: https://acron.example.internal
    alb:
      region: ap-northeast-1
      signer: arn:aws:elasticloadbalancing:ap-northeast-1:123456789012:loadbalancer/app/acron/abc123
    users:
      write: [alice@example.com, bob@example.com]   # 操作もできる人
      read: ["*@example.com"]                        # 見るだけの人（*@ドメイン で、そのドメインの誰でも）
  ```

  - 権限は、`write` の一覧に合えば `write`、合わなければ `read` の一覧に合えば `read`、どちらでもなければ入れません（403）。一覧を変えたら `acron restart`
  - IdP がメールアドレスを確かめていない（JWT の `email_verified` が false）人は断ります（401）。権限はアドレス（と `*@ドメイン`）で決まるためです
  - `read` の人のダッシュボードには、操作のボタン（今すぐ実行、一時停止、編集、削除、まとめての操作など）を出しません。API でも断ります。ヘッダーに、今の人と権限（「操作できます」「見るだけ」）を出します。ログアウトは ALB 側です
  - ブラウザーからの変更の要求には、ダッシュボードのヘッダー（`X-Acron-Request`）と、`server.url` のオリジンが要ります
  - 人の入り口（ALB の OIDC あり）と、API キーのクライアントの入り口（ALB の認証なし。acron がキーを確かめる）は、ALB のルールやホスト名で分けてください。身元もキーもない要求は断ります
- **人のログイン（Google などの OIDC。ALB なしで）**: acron 自身が OpenID Connect の IdP（Google など）のクライアントになり、人をログインさせます。ALB は TLS を終えるだけでかまいません

  ```yaml
  server:
    url: https://acron.example.internal
    oidc:
      issuer: https://accounts.google.com
      client_id: 1234-abc.apps.googleusercontent.com
      client_secret_file: google-secret   # データディレクトリからの相対か絶対パス。ACRON_OIDC_CLIENT_SECRET でも可
      hosted_domain: example.com          # この Google Workspace のドメインの人だけ（必須）
    users:
      write: [alice@example.com]
      read: ["*@example.com"]
  ```

  - Google Cloud Console で OAuth のクライアント（ウェブアプリケーション）を作り、承認済みのリダイレクト URI に `https://<server.url のホスト>/login/oidc/callback` を書きます。同意画面のユーザーの種類を「内部」にすると、そのドメインの人だけがログインできます
  - ログインしていないダッシュボードに「Google でログイン」のボタンが出ます。acron は state（このブラウザーに結び付けた Cookie）、nonce、PKCE（S256）で IdP へ送り、戻ってきたコードを ID トークンに換えて、署名、発行元、宛先、期限、nonce、`email_verified` が true であること、`hd` が `hosted_domain` であることを確かめます
  - 権限は ALB の人と同じく `server.users` で決まり、要求のたびに一覧と照らします（一覧から外した人は、ログイン中でも次の要求から 403）。セッションは `acron ui` のログインと同じく 30 日（使うたびに延長）。ヘッダーの「ログアウト」で、そのブラウザーのセッションを終えます（IdP からはログアウトしません）
  - IdP の情報は最初のログインのときに読みます。読めなければ、そのログインは 502 になり、daemon はそのまま動きます
  - `server.alb` と一緒に書けます。ALB の身元（`x-amzn-oidc-data`）があればそれで、なければ acron のセッションで決めます
- **操作の記録（監査）**: 書き換えと実行の操作を、誰が（ALB の人のメールアドレス、API キーの名前、トークン、`acron ui` のログイン、このマシンの CLI）、何を（`run_job`、`pause_job`、`create_key` などの名前）、どれに（`job:<name>`、`group:<name>`、`key:<name>`）、いつ、どう終わったか（HTTP の状態。権限がなく断られた 403 も）で記録します。見るだけの操作は記録しません。直近 10000 件を残し、`acron audit [-job name | -group name] [-n 50]`、ジョブの詳細の「操作の記録」（直近 10 件）、`GET /audit?target=job:<name>&limit=50` で見られます。デーモンのログ（と OTel のログ）にも `audit` の行で書きます。server モードでなくても記録します

## 権限と出来ること

### だれが、どのロールか

| 主体 | つなぎ方 | ロール |
|---|---|---|
| このマシンの CLI、`acron mcp serve`（Claude Code などの MCP の中継） | ソケット（データディレクトリの `acron.sock`。daemon と同じ OS のユーザーだけ） | すべて（`write` と、下の「ソケットだけ」の操作） |
| `acron ui` でログインしたブラウザー | TCP、Cookie のセッション | `write` |
| ALB でログインした人 | TCP、ALB の OIDC（`x-amzn-oidc-data`） | `server.users` の `write` か `read`。どちらにもなければ 403 |
| Google などでログインした人（`server.oidc`） | TCP、acron のセッションの Cookie | `server.users` の `write` か `read`（要求のたびに照らす）。どちらにもなければ 403 |
| API キー | TCP、`Authorization: Bearer` | 作ったときの `-role`（`read` か `write`） |
| 身元のない要求 | TCP | 下の「だれでも」だけ |

### 出来ること

○ は出来る、— は断る（403）。

| 操作 | REST | MCP のツール | CLI | `read` | `write` |
|---|---|---|---|---|---|
| ジョブの一覧・状態の数 | `GET /api/jobs`、`GET /api/status` | `list_jobs` | `ls`、`status` | ○ | ○ |
| ジョブの詳細 | `GET /api/jobs/{name}` | `get_job` | `show` | ○ | ○ |
| 実行の出力 | `GET /api/jobs/{name}/log` | `get_log` | `logs` | ○ | ○ |
| 実行の履歴 | `GET /api/jobs/{name}/runs` | `list_runs` | `runs` | ○ | ○ |
| 事前チェックの項目 | `GET /api/jobs/{name}/items` | `list_items` | `items` | ○ | ○ |
| 出来事 | `GET /api/events` | `list_events` | `events` | ○ | ○ |
| 待ち行列 | `GET /api/queue` | `list_queue` | `queue` | ○ | ○ |
| グループの一覧・詳細 | `GET /api/groups`、`GET /api/groups/{name}` | `list_groups`、`get_group` | `groups` | ○ | ○ |
| タイムライン | `GET /api/timeline` | — | — | ○ | ○ |
| スケジュールのプレビュー | `POST /api/schedule/preview` | — | — | ○ | ○ |
| 操作の記録 | `GET /audit` | — | `audit` | ○ | ○ |
| ジョブを作る・変える・消す | `POST /api/jobs`、`PATCH`・`DELETE /api/jobs/{name}` | `create_job`、`update_job`、`delete_job` | `create`、`rm` | — | ○ |
| 一時停止・再開（1 つ、まとめて） | `POST /api/jobs/{name}/pause`・`resume`、`POST /api/jobs/pause`・`resume` | `pause_job`、`resume_job`、`pause_jobs`、`resume_jobs` | `pause`、`resume` | — | ○ |
| 今すぐ実行・やり直し・取り消し | `POST /api/jobs/{name}/run`、`…/runs/{run}/rerun`、`…/cancel` | `run_job`、`rerun_job`、`cancel_job` | `run`、`rerun`、`cancel` | — | ○ |
| 試しに実行（事前チェックのコマンドが動く） | `POST /api/jobs/{name}/dry-run` | `dry_run_job` | `run -dry-run` | — | ○ |
| 項目を戻す | `POST /api/jobs/{name}/items/reset` | `reset_items` | `items -reset` | — | ○ |
| グループを作る・変える・消す | `POST /api/groups`、`PATCH`・`DELETE /api/groups/{name}` | `create_group`、`update_group`、`delete_group` | — | — | ○ |

- MCP で `read` が呼べるのは、読むだけの 9 つのツール（`list_jobs`、`get_job`、`get_log`、`list_runs`、`list_events`、`list_items`、`list_queue`、`list_groups`、`get_group`）と、`tools/list` などのツールを呼ばない要求だけです。`dry_run_job` は事前チェックのコマンドを動かすので `write` です
- MCP の要求は、1 つの JSON-RPC のメッセージで、キーを小文字で 1 度ずつ書いたものだけを受け付けます。まとめた要求（バッチ）や、`method` と `Method` のように同じキーを 2 度書いた要求は、ロールにかかわらず 400 で断ります
- `read` でも、ジョブの定義（コマンド、プロンプト）と実行の出力は読めます。出力に秘密の値を書くジョブがあるなら、`read` を渡す相手に気をつけてください
- 断られた書き換えの要求（403）も、操作の記録に残ります

### ソケットだけ（このマシンの CLI）

| 操作 | ソケットの API | CLI |
|---|---|---|
| API キーを作る・一覧・取り消す | `POST`・`GET /local/keys`、`DELETE /local/keys/{name}` | `token create`、`token ls`、`token rm` |
| ダッシュボードのセッションをすべて終える | `DELETE /local/sessions` | `ui -logout` |
| ダッシュボードのログイン用のコード | `POST /local/login-code` | `ui` |
| daemon を止める（Windows） | `POST /local/shutdown` | `stop` |

### だれでも（身元なし）

ダッシュボードのページとスクリプト（`/`、`/app.js`、`/icon.svg`、`/logo.svg`）、ログイン（`/login`。ログイン用のコードが要ります。`/login/oidc` と `/login/oidc/callback` は IdP でのログイン）、ヘルスチェック（`/healthz`。`ok` か止まっている理由の一語だけ）、daemon の名前（`/instance`。`config.yaml` の `name` だけ）。ログアウト（`POST /logout`）はそのブラウザーのセッションを終えるだけです

## ヘルスチェック

デーモンが動いていても、スケジューラが止まっていればジョブは起動しません。それに気づけるよう、スケジューラの様子を見張ります。

- スケジューラは、ジョブと待ち行列を判定するたびに（30 秒ごとと、起こされたとき）その時刻を覚えます。最後の判定から 2 分以上たっていれば、止まっているとみなします。マシンがスリープしていた時間は数えません（スリープ中はスケジューラの時計も止まるため）
- `GET /api/status` の `scheduler_checked_at` が最後の判定の時刻です。止まっていれば `warnings` に `scheduler_stalled` が入り、ダッシュボードの上に赤い枠、`acron status` に警告が出ます。`acron restart` で再起動してください
- `GET /healthz`（TCP とソケット）は、トークンなしで読めます。正常なら 200 で `ok`、だめなら 503 で理由の一語（`scheduler_stalled`、`database_unavailable`）だけを返します。ジョブの名前などは返しません
- `acron status` の終了コードは、正常なら 0、デーモンにつながらなければ 1、デーモンは答えるが動いていない（スケジューラが止まっている、状態を答えられない）なら 2 です。たとえば、別の cron から `acron status >/dev/null || 知らせる` で見張れます
- 止まったときに自分で再起動すること（watchdog）はしません
