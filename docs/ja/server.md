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
  - IdP がメールアドレスを確かめていない（JWT の `email_verified` が false）人は断ります（401）。権限はアドレス（と `*@ドメイン`）で決まるためです。同じ理由で、ASCII でない文字を含むアドレスも断ります（大文字と小文字は ASCII の範囲だけで同じとみなします。そうしないと、ケルビンの記号 U+212A が `k` と同じになり、別の人のアドレスが一覧に合ってしまいます）。`server.users` にも書けません
  - `read` の人のダッシュボードには、操作のボタン（今すぐ実行、一時停止、編集、削除、まとめての操作など）を出しません。API でも断ります。ヘッダーに、今の人と権限（「操作できます」「見るだけ」）を出します。ログアウトは ALB 側です
  - ブラウザーからの変更の要求には、ダッシュボードのヘッダー（`X-Acron-Request`）と、`server.url` のオリジンが要ります
  - 人の入り口（ALB の OIDC あり）と、API キーのクライアントの入り口（ALB の認証なし。acron がキーを確かめる）は、ALB のルールやホスト名で分けてください。身元もキーもない要求は断ります
  - `*@ドメイン` は、そのドメインのアドレスでログインできる人ならだれでも、という意味です。ALB の JWT には Google Workspace の `hd` がないので、acron はアカウントがどの組織のものかを確かめられません。だれがログインできるかは ALB の IdP の設定（Google の OAuth クライアントを「内部」にする、Cognito のユーザープールを絞るなど）で決まります。個人のアカウントでもそのドメインのアドレスを名乗れる IdP（だれでも登録できる Cognito など）では、`*@ドメイン` を使わず一人ずつ書いてください
- **人のログイン（Google などの OIDC。ALB なしで）**: acron 自身が OpenID Connect の IdP（Google など）のクライアントになり、人をログインさせます。ALB は TLS を終えるだけでかまいません

  ```yaml
  server:
    url: https://acron.example.internal
    oidc:
      issuer: https://accounts.google.com
      client_id: 1234-abc.apps.googleusercontent.com
      client_secret_file: google-secret   # データディレクトリからの相対か絶対パス。本人だけが読めること（chmod 600。macOS と Linux では、ほかの人も読めるファイルは起動時に断ります）。ACRON_OIDC_CLIENT_SECRET でも可
      hosted_domain: example.com          # この Google Workspace のドメインの人だけ（any_account とどちらかが必須）
    users:
      write: [alice@example.com]
      read: ["*@example.com"]
  ```

  - だれがログインできるかは、どちらかを必ず書いて選びます（どちらもない、両方ある設定では起動しません）
    - `hosted_domain: example.com`: その Google Workspace のドメインの人だけ（ID トークンの `hd` を確かめる）。`server.users` に `*@example.com` も書けます
    - `any_account: true`: Workspace に限らず、IdP のどのアカウントでも（個人の Gmail、Google 以外の IdP など）。入れるのは `server.users` に 1 人ずつ書いた人だけで、`*@ドメイン` は書けません（だれでもそのドメインのアドレスで Google アカウントを作れ、辞めた人のアカウントも残るため）
  - Google Cloud Console で OAuth のクライアント（ウェブアプリケーション）を作り、承認済みのリダイレクト URI に `https://<server.url のホスト>/login/oidc/callback` を書きます。同意画面のユーザーの種類を「内部」にすると、そのドメインの人だけがログインできます
  - ログインしていないダッシュボードに「Google でログイン」のボタンが出ます。acron は state（このブラウザーに結び付けた Cookie）、nonce、PKCE（S256）で IdP へ送り、戻ってきたコードを ID トークンに換えて、署名、発行元、宛先、期限、nonce、`email_verified` が true であること、`hosted_domain` のときは `hd` がそのドメインであることを確かめます
  - 権限は ALB の人と同じく `server.users` で決まり、要求のたびに一覧と照らします（一覧から外した人は、ログイン中でも次の要求から 403）。セッションは `acron ui` のログインと同じく 30 日（使うたびに延長）。ヘッダーの「ログアウト」で、そのブラウザーのセッションを終えます（IdP からはログアウトしません）
  - IdP の情報は最初のログインのときに読みます。読めなければ、そのログインは 502 になり、daemon はそのまま動きます
  - `server.alb` と一緒に書けます。ALB の身元（`x-amzn-oidc-data`）があればそれで、なければ acron のセッションで決めます
- **手元の Claude Code からサーバーの MCP を使う（OAuth）**: `server.oidc` を書くと、acron は自分の MCP の認可サーバーになります（MCP の仕様の OAuth 2.1）。手元の Claude Code に次のように登録すると、最初に使うときにブラウザーが開き、IdP（Google など）でログインして同意すると、その人の権限で MCP を使えます。API キーは要りません

  ```sh
  claude mcp add --transport http acron https://acron.example.internal/mcp
  ```

  ```yaml
  server:
    mcp:
      write: [alice@example.com]   # MCP 経由でも書き換えられる人（ほかの人は MCP では見るだけ）
      clients:                     # 文書（CIMD）で受け付けるクライアント。書かなければ Claude Code だけ。[] で使わない
        - https://claude.ai/oauth/claude-code-client-metadata
      registration: false          # だれでもできるクライアントの登録（動的な登録）。既定は false
  ```

  - クライアントの受け付け方は 2 つです
    - **文書（CIMD、Client ID Metadata Document）**: クライアントは、自分の情報（名前、戻り先）を置いた https の URL を `client_id` にして来ます。acron はその文書を取りに行って確かめ、覚えておきます（`Cache-Control` に従い 5 分〜24 時間）。登録の手順も表もありません。Claude Code は、acron が対応を知らせると（メタデータの `client_id_metadata_document_supported`）この方法で来ます。受け付けるのは `server.mcp.clients` に書いた URL だけで、ほかの URL は取りに行きません
      - **daemon から文書の URL（Claude Code なら `claude.ai`）へ https で出られる必要があります**。出られないと、ログインの途中で 503 になります。daemon は起動時に文書を取りに行き、取れなければログで知らせます
      - 取りに行くときは、リダイレクトに従わず、5 KB と 5 秒まで、プライベートやループバックなど特別な用途のアドレスにはつなぎません。HTTP のプロキシは使いません
      - 文書の `client_id` が URL と同じこと、名前と戻り先があること、秘密を持たないことを確かめます。戻り先はループバックのものだけを使います
      - 文書のクライアントの `client_id` は、そのプログラムのどのコピーにも共通で、同じマシンのほかのプログラムも名乗れます。そのため同意の画面は毎回出します。画面には、文書のホスト名（`claude.ai` など）を添えて名前を出します
    - **動的な登録（RFC 7591）**: `server.mcp.registration: true` のときだけ。文書を持たないクライアントのためのものです（MCP の仕様では非推奨）
  - **Claude Code 以外のクライアントをつなぐ**: 手元で動くクライアントなら、次の手順でつなげます
    1. クライアントが CIMD に対応しているか、その `client_id`（文書の URL）を、クライアントの文書などで調べます
    2. 文書を見て、acron が受け付ける条件を満たすかを確かめます（`curl -s <URL>`）

       | 条件 | 理由 |
       |---|---|
       | URL が https で、`/` 以外のパスがあり、クエリーとフラグメントがない | CIMD の決まり |
       | 文書の `client_id` が URL と同じ。`client_name` と `redirect_uris` がある | CIMD と MCP の必須 |
       | `client_secret` がなく、認証の方式が `none`（書いていなければ `none`） | acron は秘密を持たない公開クライアントだけを受け付ける |
       | `redirect_uris` にループバックの http（`http://localhost/...`、`http://127.0.0.1/...`、`http://[::1]/...`）がある。ポートは問わない | コードは、その人のマシンのプログラムにだけ届ける |
       | 5 KB 以下で、リダイレクトせずに 200 で返る | 取りに行くときの上限 |
       | daemon からその URL に https で出られる | 文書を取りに行くため |

    3. `server.mcp.clients` に足します。書くと既定（Claude Code）を置き換えるので、Claude Code も使うなら残してください

       ```yaml
       server:
         mcp:
           clients:
             - https://claude.ai/oauth/claude-code-client-metadata
             - https://example.com/oauth/client.json
       ```

    4. `acron restart` のあと、daemon のログに「cannot take the MCP client by its document」の警告が出ていないことを確かめます。出ていれば、理由（つながらない、文書の中身など）が書いてあります
    5. クライアントからつなぎます。同意の画面に「プログラム（<文書のホスト> の文書による名前）」と出るので、ホストがそのクライアントのものかを確かめてから許可してください
    6. つないだ後は `acron oauth ls` に、`client_id` の URL で出ます
  - CIMD に対応していないクライアントは、`server.mcp.registration: true` にして動的な登録でつなぎます。だれでも登録できる入り口が開くので（1 分に 20 件、1 つの送り元から 5 件まで。同意のない登録は 30 分で消します）、必要なときだけにしてください
  - 戻り先が https の、Web で動くクライアント（ブラウザーの中のサービスなど）は、CIMD でも動的な登録でもつなげません。acron がコードを渡すのは、その人のマシンのループバックだけです

  - MCP 経由の権限は、その人の権限（`server.users`）、トークンのスコープ（`acron:read`、`acron:write`）、`server.mcp` のいちばん小さいものです。`server.mcp` を書かなければ、MCP 経由はだれでも見るだけです（Claude が読んだ外部の文に紛れた指示で書き換える道具を呼ぶのを防ぐため）
  - `server.mcp` が効くのは、acron の OAuth のトークンで `/mcp` を使うときだけです。API キー、ALB の身元、ダッシュボードのセッションで `/mcp` を呼んだときは、それぞれの権限（キーの `-role`、`server.users`）のままです。同じ人が REST の API でも同じことができるので、権限が上がるわけではありません。MCP のクライアントに書き換えをさせたくないなら、`read` の API キーを渡すか、OAuth で使ってください
  - Claude Code は、メタデータで知らされたスコープを最初に全部求めます。acron が知らせるのは `acron:read` だけなので、最初は見るだけのトークンになります（`acron:write` は、求められれば出します）。書き換えられる人が書き換える道具を呼ぶと、acron は 403 `insufficient_scope` を返し、Claude Code が「`/mcp` で入り直す」と案内します。入り直すと、同意の画面で書き換えの許可を聞きます
  - 同意は、人とクライアントごとに覚え、次からは聞きません。ただし書き換えは、初めて許すときと、最後に許してから 7 日たったあとに聞き直します（同じマシンのほかのプログラムがブラウザーを開いても、黙って書き換えのトークンを取れないように）。同意の画面は、それを出したブラウザーのログインからしか送れません。同意は、許した人の名前で操作の記録に残ります（`grant_mcp_read` / `grant_mcp_write`、`client:<クライアント ID>`）。OAuth の入り口そのもの（登録、トークンなど）は記録しません。覚えた同意で画面を出さずにコードを出したときも `grant_mcp_reuse` で記録します（同じマシンのほかのプログラムがブラウザーを開いてコードを取ろうとしたことに気づけるように）。`acron oauth rm` での取り消しは `revoke_mcp` で記録します
  - クライアントの登録（動的な登録。`registration: true` のとき）は、戻り先がループバック（`localhost`、`127.0.0.1`、`[::1]`）の http のものだけを受け付けます。コードはその人のマシンのプログラムにだけ届きます。登録は 1 分に 20 まで、そのうち 1 つの送り元からは 5 まで（断った要求は数えません）。送り元は、前のプロキシが `X-Forwarded-For` の最後に足したアドレスです（ALB、nginx、Caddy はそうします。ヘッダーがなければ接続してきたアドレス。ポートが付いていれば除き、IPv6 は /64 ごと。アドレスとして読めない値は、まとめて 1 つの送り元）。プロキシが足さない構成では送り元を偽れるので、効くのは 1 分に 20 の上限だけです。だれも同意していないクライアントは 30 分で、ほかのクライアントは 30 日使われなければ消します（だれでも送れる登録で、使われているクライアントの枠を埋められないように）
  - トークン: 認可コードは 60 秒で 1 度だけ（PKCE の S256 が必須）。交換されていないコードは 1 人 10 まで（覚えた同意で繰り返し取っても、ほかの人のログインを止められないように）、アクセストークンは 1 時間で `/mcp` にだけ使えます。リフレッシュトークンは 30 日で、使うたびに入れ替わります（使い終えたものが再び来たら、その系列のトークンをすべて取り消します。その時に入れ替えの途中のものも出しません）。1 つの系列（1 回の認可から更新でつながるトークン）が持つのは、いつも最新のアクセストークンとリフレッシュトークンの 1 組だけです。更新すると前のアクセストークンも使えなくなります。使い終えたリフレッシュトークンは、値に入っている系列の ID で見分けます。1 人が持てる系列は 20 までで、超えたら更新がいちばん古いものから取り消します。`claude mcp logout` で取り消し（RFC 7009。`client_id` を付けた要求は、そのクライアントのトークンだけを取り消します）。消したクライアントのトークンも消します。acron はトークンのハッシュだけを保存します
  - `server.users` から外した人は、次の要求から 403 で、トークンの更新もできません。使おうとした系列はその場で取り消します。daemon の起動のときにも、`server.users` にいない人のトークンと同意を取り消すので、あとで戻しても前のトークンは使えません。ダッシュボードからのログアウトは、そのブラウザーのセッションを終えるだけで、MCP のトークンは取り消しません
  - 人とクライアントごとの認可（系列）を、daemon のマシンで一覧し、取り消せます:

    ```sh
    acron oauth ls                                  # 人、クライアント、スコープ、最後の更新、期限、系列の ID
    acron oauth rm -email alice@example.com         # その人の認可をすべて。同意も消すので、次は同意を聞き直します
    acron oauth rm -client acron_client_...         # そのクライアントの認可をすべて（同意も）
    acron oauth rm <系列の ID>                       # 1 つだけ（同意は残します）
    ```

    人やクライアントで取り消すと、出したばかりでまだ交換していないコードも捨てます。
  - 入り口: `/.well-known/oauth-protected-resource/mcp`（RFC 9728）、`/.well-known/oauth-authorization-server`（RFC 8414）、`/oauth/register`、`/oauth/authorize`、`/oauth/consent`、`/oauth/token`、`/oauth/revoke`。`/mcp` の 401 は `WWW-Authenticate` で認可サーバーの場所を知らせます
- **手元の CLI からサーバーの acron を使う（OAuth、`acron login`）**: `server.oidc` を書いたサーバーには、手元の `acron` から、ブラウザーでログインした人として REST の API を使えます。API キーを配る必要はありません

  ```sh
  acron login https://acron.example.internal          # ブラウザーが開くので、IdP でログインして許可する（-read で見るだけ）
  ACRON_SERVER=https://acron.example.internal acron ls   # 以後、ACRON_SERVER を付けたコマンドはサーバーへ
  acron logout https://acron.example.internal         # トークンを取り消して忘れる
  ```

  - クライアントは acron に組み込みの `acron_cli` です（登録は要りません）。戻り先は手元のループバックだけで、PKCE を使います。どの acron でも同じ ID なので、同意の画面を毎回出します
  - トークンの宛先は REST の API（`<server.url>/api`）です。REST の API（`/api/...`、`/audit`、`/whoami`）でだけ受け付け、`/mcp` では使えません。MCP のトークンも REST の API では使えません
  - 権限は `server.users` とスコープ（既定 `acron:write`、`-read` で `acron:read`）の小さい方です。`server.mcp` は効きません（Claude の判断で動く MCP のための上限です）
  - トークンは、ユーザーの設定のディレクトリ（macOS は `~/Library/Application Support/acron/servers/`、Linux は `~/.config/acron/servers/`）に、本人だけが読めるファイル（0600）で置きます。ディレクトリは保存のたびに 0700 にし直します。ファイルに書いたトークンの入り口が、そのサーバーの下でなければ読みません。アクセストークンが切れていれば、コマンドが送る前に更新します。同時に動くコマンドは 1 つずつ更新します（リフレッシュトークンを 2 度使うと、使い回しとして取り消されるため）
  - `ACRON_SERVER` が効くのはジョブのコマンド（`ls`、`show`、`run`、`pause`、`logs`、`audit` など）だけです。ソケットだけのコマンド（`token`、`oauth`、`ui`、`stop`、`mcp serve` など）は、今までどおりこのマシンの daemon に送ります
  - 取り消しは、サーバーで `acron oauth ls` / `acron oauth rm`（`FOR` が `api`）でもできます。ほかの人の手元のトークンも取り消せます
  - **構成ごと**: OAuth（MCP も REST も）は `server.oidc` を書いたときだけ有効です。ALB は関係しません

    | 構成 | 設定 | ダッシュボード | 手元の Claude Code（MCP のつなぎ方） | 手元の CLI（つなぎ方） |
    |---|---|---|---|---|
    | ALB だけ | `server.alb` | ALB のログイン | SSH 越しの stdio（`ssh <サーバー> acron mcp serve` を登録）か、API キーの HTTP（`/mcp`） | SSH でサーバーに入って使う |
    | ALB なし（nginx などが TLS を終える） | `server.oidc` | acron の OIDC | OAuth の HTTP（`/mcp`） | OAuth の HTTP（`acron login`） |
    | 両方 | `server.alb` と `server.oidc` | ALB のログイン | OAuth の HTTP（`/mcp`） | OAuth の HTTP（`acron login`） |

    - どの構成でも Claude Code は acron の MCP を使います。違うのは、つなぎ方と身元です。SSH 越しの stdio は、サーバーに SSH で入れる人（daemon と同じ OS のユーザー）として、すべての操作ができます。API キーの HTTP は、キーのロールで動きます。OAuth の HTTP は、ブラウザーでログインしたその人として動きます
    - ALB のログインはブラウザーを IdP に回して Cookie を作る仕組みなので、Claude Code や CLI は通れません。人として使う OAuth には `server.oidc` が要ります
    - API キーは REST の API を直接（curl などで）呼ぶのには使えますが、CLI の `ACRON_SERVER` が使うのは `acron login` のトークンだけです

    - ALB だけなら、OAuth の設定は要りません（OAuth の入り口は 404）
    - 両方のときは、ALB のルールで、`/oauth/*`、`/.well-known/*`、`Authorization: Bearer` の付いた `/mcp`・`/api/*`・`/audit`・`/whoami` を、ALB の認証を通さずに acron へ送ってください。ALB のログインはブラウザーでしか通れないためです
    - ALB なしの例（nginx）。acron は TLS を話さないので、TLS を終えるプロキシが要ります。`Host` はそのまま渡し（nginx の既定では `proxy_pass` の先のホストに変わります）、`X-Forwarded-For` は `$proxy_add_x_forwarded_for` で最後に接続元を足してください。acron は `server.url` のホストで要求を照らし、登録の上限を `X-Forwarded-For` の最後の値で数えます

      ```nginx
      server {
        listen 443 ssl;
        server_name acron.example.internal;
        ssl_certificate     /etc/ssl/acron.example.internal.crt;
        ssl_certificate_key /etc/ssl/acron.example.internal.key;

        location / {
          proxy_pass http://127.0.0.1:7319;
          proxy_set_header Host $host;
          proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        }
      }
      ```
- **操作の記録（監査）**: 書き換えと実行の操作を、誰が（ALB の人のメールアドレス、API キーの名前、トークン、`acron ui` のログイン、このマシンの CLI）、何を（`run_job`、`pause_job`、`create_key` などの名前）、どれに（`job:<name>`、`group:<name>`、`key:<name>`）、いつ、どう終わったか（HTTP の状態。権限がなく断られた 403 も。MCP の道具も、REST の API と同じ状態で）で記録します。見るだけの操作と、形が正しくなく操作まで届かなかった要求（入力の検査で断られた 400 など）は記録しません（入力の検査などで断った書き換えの要求と、どの操作にも当たらないパスへの書き換えの要求は、だれが・どのパスに・どの状態で送ったかを、daemon のログに警告「a request refused before an operation」として書きます）。直近 10000 件を残し、`acron audit [-job name | -group name] [-n 50]`、ジョブの詳細の「操作の記録」（直近 10 件）、`GET /audit?target=job:<name>&limit=50`、MCP の `list_audit` で見られます。デーモンのログ（と OTel のログ）にも `audit` の行で書きます。server モードでなくても記録します

## 権限と出来ること

### だれが、どのロールか

| 主体 | つなぎ方 | ロール |
|---|---|---|
| このマシンの CLI、`acron mcp serve`（Claude Code などの MCP の中継） | ソケット（データディレクトリの `acron.sock`。daemon と同じ OS のユーザーだけ） | すべて（`write` と、下の「ソケットだけ」の操作） |
| `acron ui` でログインしたブラウザー | TCP、Cookie のセッション | `write` |
| ALB でログインした人 | TCP、ALB の OIDC（`x-amzn-oidc-data`） | `server.users` の `write` か `read`。どちらにもなければ 403 |
| Google などでログインした人（`server.oidc`） | TCP、acron のセッションの Cookie | `server.users` の `write` か `read`（要求のたびに照らす）。どちらにもなければ 403 |
| API キー | TCP、`Authorization: Bearer` | 作ったときの `-role`（`read` か `write`） |
| 手元の CLI（`acron login`）を通した人 | TCP の REST の API、acron の OAuth のアクセストークン（REST 用） | `server.users` とトークンのスコープの小さいもの |
| MCP のクライアント（Claude Code など）を通した人 | TCP の `/mcp`、acron の OAuth のアクセストークン | `server.users`、トークンのスコープ、`server.mcp` のいちばん小さいもの（`server.mcp` が効くのはこの身元だけ） |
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
| 失敗したツールの呼び出し | `GET /api/tool-errors` | `list_tool_errors` | `tool-errors` | ○ | ○ |
| 出来事 | `GET /api/events` | `list_events` | `events` | ○ | ○ |
| 待ち行列 | `GET /api/queue` | `list_queue` | `queue` | ○ | ○ |
| グループの一覧・詳細 | `GET /api/groups`、`GET /api/groups/{name}` | `list_groups`、`get_group` | `groups` | ○ | ○ |
| タイムライン | `GET /api/timeline` | — | — | ○ | ○ |
| スケジュールのプレビュー | `POST /api/schedule/preview` | — | — | ○ | ○ |
| 操作の記録 | `GET /audit` | `list_audit` | `audit` | ○ | ○ |
| ジョブを作る・変える・消す | `POST /api/jobs`、`PATCH`・`DELETE /api/jobs/{name}` | `create_job`、`update_job`、`delete_job` | `create`、`rm` | — | ○ |
| 一時停止・再開（1 つ、まとめて） | `POST /api/jobs/{name}/pause`・`resume`、`POST /api/jobs/pause`・`resume` | `pause_job`、`resume_job`、`pause_jobs`、`resume_jobs` | `pause`、`resume` | — | ○ |
| 失敗を対応済みにする・取り消す | `POST`・`DELETE /api/jobs/{name}/acknowledge` | —（ツールにしない） | `ack`、`ack -undo` | — | ○ |
| 今すぐ実行・やり直し・取り消し | `POST /api/jobs/{name}/run`、`…/runs/{run}/rerun`、`…/cancel` | `run_job`、`rerun_job`、`cancel_job` | `run`、`rerun`、`cancel` | — | ○ |
| 試しに実行（事前チェックのコマンドが動く） | `POST /api/jobs/{name}/dry-run` | `dry_run_job` | `run -dry-run` | — | ○ |
| 項目を戻す | `POST /api/jobs/{name}/items/reset` | `reset_items` | `items -reset` | — | ○ |
| グループを作る・変える・消す | `POST /api/groups`、`PATCH`・`DELETE /api/groups/{name}` | `create_group`、`update_group`、`delete_group` | — | — | ○ |

- MCP で `read` が呼べるのは、読むだけの 11 のツール（`list_jobs`、`get_job`、`get_log`、`list_runs`、`list_tool_errors`、`list_events`、`list_audit`、`list_items`、`list_queue`、`list_groups`、`get_group`）と、`tools/list` などのツールを呼ばない要求だけです。`dry_run_job` は事前チェックのコマンドを動かすので `write` です
- MCP の要求は、1 つの JSON-RPC のメッセージで、キーを小文字で 1 度ずつ書いたものだけを受け付けます。まとめた要求（バッチ）や、`method` と `Method` のように同じキーを 2 度書いた要求は、ロールにかかわらず 400 で断ります
- `read` でも、ジョブの定義（コマンド、プロンプト）と実行の出力は読めます。出力に秘密の値を書くジョブがあるなら、`read` を渡す相手に気をつけてください
- 断られた書き換えの要求（403）も、操作の記録に残ります

### ソケットだけ（このマシンの CLI）

| 操作 | ソケットの API | CLI |
|---|---|---|
| API キーを作る・一覧・取り消す | `POST`・`GET /local/keys`、`DELETE /local/keys/{name}` | `token create`、`token ls`、`token rm` |
| MCP のクライアントの認可（OAuth）を一覧・取り消す | `GET /local/oauth`、`DELETE /local/oauth?email=&client=&family=` | `oauth ls`、`oauth rm` |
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
- server モード（`server.url`）では、`GET /healthz` だけはどの `Host` でも読めます。ALB などのロードバランサーのヘルスチェックは、`Host` に `server.url` のホストではなくターゲットのアドレス（`10.0.1.23:7319` など）を入れるためです。ターゲットグループのヘルスチェックは `GET /healthz`、成功のコードは 200 にしてください。ほかのパスは、今までどおり `Host` が違えば 403 です
- `acron status` の終了コードは、正常なら 0、デーモンにつながらなければ 1、デーモンは答えるが動いていない（スケジューラが止まっている、状態を答えられない）なら 2 です。たとえば、別の cron から `acron status >/dev/null || 知らせる` で見張れます
- 止まったときに自分で再起動すること（watchdog）はしません
