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
- データディレクトリの `token` と、`acron ui` のログイン、ソケット（同じマシンの CLI）は、今までどおりすべてできます（`write`）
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
  - `read` の人のダッシュボードには、操作のボタン（今すぐ実行、一時停止、編集、削除、まとめての操作など）を出しません。API でも断ります。ヘッダーに、今の人と権限（「操作できます」「見るだけ」）を出します。ログアウトは ALB 側です
  - ブラウザーからの変更の要求には、ダッシュボードのヘッダー（`X-Acron-Request`）と、`server.url` のオリジンが要ります
  - 人の入り口（ALB の OIDC あり）と、API キーのクライアントの入り口（ALB の認証なし。acron がキーを確かめる）は、ALB のルールやホスト名で分けてください。身元もキーもない要求は断ります
- **操作の記録（監査）**: 書き換えと実行の操作を、誰が（ALB の人のメールアドレス、API キーの名前、トークン、`acron ui` のログイン、このマシンの CLI）、何を（`run_job`、`pause_job`、`create_key` などの名前）、どれに（`job:<name>`、`group:<name>`、`key:<name>`）、いつ、どう終わったか（HTTP の状態。権限がなく断られた 403 も）で記録します。見るだけの操作は記録しません。直近 10000 件を残し、`acron audit [-job name | -group name] [-n 50]`、ジョブの詳細の「操作の記録」（直近 10 件）、`GET /audit?target=job:<name>&limit=50` で見られます。デーモンのログ（と OTel のログ）にも `audit` の行で書きます。server モードでなくても記録します

## ヘルスチェック

デーモンが動いていても、スケジューラが止まっていればジョブは起動しません。それに気づけるよう、スケジューラの様子を見張ります。

- スケジューラは、ジョブと待ち行列を判定するたびに（30 秒ごとと、起こされたとき）その時刻を覚えます。最後の判定から 2 分以上たっていれば、止まっているとみなします。マシンがスリープしていた時間は数えません（スリープ中はスケジューラの時計も止まるため）
- `GET /api/status` の `scheduler_checked_at` が最後の判定の時刻です。止まっていれば `warnings` に `scheduler_stalled` が入り、ダッシュボードの上に赤い枠、`acron status` に警告が出ます。`acron restart` で再起動してください
- `GET /healthz`（TCP とソケット）は、トークンなしで読めます。正常なら 200 で `ok`、だめなら 503 で理由の一語（`scheduler_stalled`、`database_unavailable`）だけを返します。ジョブの名前などは返しません
- `acron status` の終了コードは、正常なら 0、デーモンにつながらなければ 1、デーモンは答えるが動いていない（スケジューラが止まっている、状態を答えられない）なら 2 です。たとえば、別の cron から `acron status >/dev/null || 知らせる` で見張れます
- 止まったときに自分で再起動すること（watchdog）はしません
