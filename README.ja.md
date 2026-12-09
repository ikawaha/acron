<h1 align="center"><picture><source media="(prefers-color-scheme: dark)" srcset="assets/logo/logo-dark.svg"><img src="internal/server/web/logo.svg" height="80" align="bottom" alt="acron: 鳥獣人物戯画の、笹の枝をかついで駆けるウサギ"></picture> acron</h1>

<p align="center">
  <strong>AI エージェントのための、止まらない cron（<b>A</b>gent <b>cron</b>）。<br>Claude に頼んだ定期タスクを、セッションを閉じても動かし続けます。</strong>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/go-%E2%89%A51.27-00ADD8" alt="Go ≥ 1.27">
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-AGPL--3.0-blue.svg" alt="License: AGPL-3.0"></a>
  <a href="https://goa.design"><img src="assets/badges/built-with-goa.svg" alt="Built with Goa"></a>
  <a href="https://goa.design/docs/2-goa-ai/"><img src="assets/badges/built-with-goa-ai.svg" alt="Built with Goa-AI"></a>
</p>

<p align="center">
  <a href="README.md">English</a> | 日本語
</p>

---

acron は、手元で常駐するジョブのスケジューラです。シェルのコマンドと、Claude へのプロンプト（`claude -p`）を、決めた時刻や間隔で実行します。Claude Code からは MCP で、人はダッシュボード・アプリ・CLI で、同じジョブを扱えます。

<p align="center">
  <img src="assets/screenshots/overview-ja.png" width="800" alt="acron のダッシュボードの概要: 状態ごとの数、要対応のジョブ、実行中のもの、グループの待ち行列、次の予定、最近のお知らせ">
</p>

## なぜ acron か

Claude Code のセッションの中の cron（`CronCreate` や `/loop`）は、セッションを閉じると消え、繰り返しのジョブも 7 日で切れます。OS の cron は残りますが、失敗に気づけず、重いジョブが重なり、Claude からは見えません。

- **閉じても動く**: 常駐のデーモンが実行するので、セッションを閉じても、マシンを再起動しても続きます。スリープ中に過ぎた予定は、復帰したときに 1 回だけ実行します
- **Claude が頼める**: 「毎朝 9 時に昨日のコミットをまとめて」と頼むと、Claude が MCP でジョブを作り、次の実行の時刻を教えてくれます。結果を見るのも、止めるのも Claude に頼めます
- **失敗に気づける**: 失敗の始まり・続き・回復を、OS の通知や Slack（通知のコマンド）で知らせます。ふだんより長く終わらない実行も知らせます
- **重ならない**: 同じサーバーを使うジョブをグループにまとめ、同時に動く数を抑えます。待っている実行は待ち行列に並び、なぜ待っているかが見えます

```mermaid
flowchart LR
  C["🤖 Claude Code"] -->|MCP| D
  B["🌐 ダッシュボード · 🖥️ アプリ"] --> D
  T["⌨️ CLI"] --> D
  subgraph D["acron daemon"]
    S["⏰ スケジューラ"]
    Q["🚦 グループと待ち行列"]
    J[("🗂️ SQLite: 状態と実行履歴")]
    S --> Q
  end
  F["📄 ジョブのファイル（YAML）"] <--> D
  Q --> X["⚙️ コマンド"]
  Q --> P["💬 claude -p"]
  D --> N["🔔 OS の通知 · Slack"]
  D -.-> O["📈 OpenTelemetry"]
```

## ダッシュボードとアプリ

ブラウザーのダッシュボード（`acron ui`）で、ジョブの一覧と詳細、実行の出力、待ち行列、タイムラインを見て、今すぐ実行・一時停止・編集ができます。

<p align="center">
  <img src="assets/screenshots/jobs-ja.png" width="800" alt="ジョブの一覧と、選んだジョブの詳細（スケジュール、次の予定、ふだんの実行時間、実行履歴）">
</p>

タイムラインは、ジョブの実行を時間の流れで描きます。どの時刻に重なっているか、どの実行が長かったか、次に何が動くかが分かります。

<p align="center">
  <img src="assets/screenshots/timeline-ja.png" width="800" alt="タイムライン: ジョブごとの行に、終わった実行の棒、待ち行列で待った区間、これからの予定">
</p>

macOS のアプリは、メニューバーに要対応の数を出し、縦長のまとめを細い窓で出します。画面の横に置いて眺められます。

<p align="center">
  <img src="assets/screenshots/compact-ja.png" width="320" alt="アプリのまとめの窓: 状態ごとの数、要対応、実行中、待ち行列、次の予定">
</p>

## 機能

- **command ジョブと prompt ジョブ** — シェルのコマンド、または Claude へのプロンプト（`claude -p`。モデル、許すツール、権限のモードを指定）を実行します
- **いろいろなスケジュール** — 間隔、毎日、平日、毎週、毎月、一度だけ、cron 式。「1 時間に 1 回は成功していてほしい」ジョブには、時刻を acron に任せる `within`。毎時 0 分への集中を避ける `spread`、起動しない時間帯の `blackout`
- **事前チェック** — チェックのコマンドが新しい項目を見つけたときだけ実行します。済んだ項目は覚え、項目ごとの実行もできます
- **グループと待ち行列** — 同時に動く数、起動の間隔、追い越し（`backfill`）、ふだんの実行時間を使った先読み。待つ理由と順番が見えます
- **再試行とやり直し** — 失敗やタイムアウトの再試行、過去の実行を同じ入力でやり直す `rerun`、スリープやデーモンの停止で過ぎた予定の `catch_up`
- **お知らせ** — 失敗の始まり・続き・回復、起動できない実行、終わらない実行、使えないファイルを、OS の通知と通知のコマンド（Slack など）で
- **実行時間の推定** — 直近の成功から、ふだんの実行時間と「10 回に 9 回はこの時間で終わる」長さを出し、残り時間と「ふだんより長い」を示します
- **ジョブはファイル** — 1 ジョブ 1 YAML ファイル（`~/.acron/jobs/<name>.yaml`）。エディタで直しても、git で管理しても、acron が気づきます。API で変えても、コメントと項目の順は残ります
- **ダッシュボード・アプリ・CLI・MCP** — どれも同じデーモンにつながり、どこでの変更もすぐに反映されます。ダッシュボードは日本語と英語です
- **サーバーで動かす** — AWS の ALB の OIDC によるログイン、メールアドレスで決める権限（見るだけ / 操作できる）、ロールつきの API キー、誰が何をしたかの記録
- **OpenTelemetry** — 実行ごとのトレース、メトリクス、ログ。Grafana のダッシュボードの例も入っています
- **ECS の定期タスク** — EventBridge の代わりに acron が ECS のタスクを起動して終わりを待つ道具（`contrib/ecs`）
- **macOS・Linux・Windows** — launchd、systemd のユーザーのユニット、Windows のログオン時のタスクとして動きます。daemon が動くのはこの 3 つだけです（CLI とソケットで話すため）

## インストール

macOS と Linux では 1 行で入れられます。Go で acron をビルドして入れ、OS のサービスとして登録して起動し、Claude Code に登録するか（macOS ではアプリを入れるかも）を尋ねます。Raycast があれば、拡張を読み込むかも尋ねます。もう一度動かせば、新しい版に入れ直します（動いている実行は止まりません）:

```sh
curl -fsSL https://raw.githubusercontent.com/ikawaha/acron/main/install.sh | sh
```

手で入れるときは、Go 1.27 以降が要ります:

```sh
go install github.com/ikawaha/acron/cmd/acron@latest
```

OS のサービスとして登録して起動し、Claude Code に登録します:

```sh
acron install   # macOS: launchd / Linux: systemd --user / Windows: ログオン時のタスク
acron start
acron mcp -add  # Claude Code に MCP サーバーとして登録
acron ui        # ダッシュボードを開く
```

`acron mcp -add` が登録するのは、Claude Code が起動してデーモンにつなぐ中継です。先にデーモンを起動しておかないと、Claude Code から acron につながりません。Codex や Cursor など、ほかの MCP のクライアントからも使えます。登録の仕方は [MCP ツール](docs/ja/mcp.md#claude-code-以外のクライアント) にあります。

くわしくは [インストールと設定](docs/ja/install.md) にあります。macOS のアプリは [アプリ](docs/ja/app.md)、Raycast の拡張は [Raycast](docs/ja/raycast.md) を見てください。

## はじめかた

Claude Code に頼みます:

```text
> 平日の朝 9 時に、昨日のコミットをまとめて docs/daily.md に追記して
```

Claude が prompt ジョブを作り、スケジュール（「平日 9:00」）と次の 3 回の時刻を教えてくれます。CLI でも作れます:

```sh
acron create backup -schedule "daily 03:00" -command "./scripts/backup.sh" -workdir ~/src/app
acron ls
acron run backup      # 今すぐ実行
acron logs backup     # 出力を見る
```

## ドキュメント

[ドキュメント](docs/ja/README.md)（日本語）に、機能の細かな説明があります。たとえば:

- [ジョブ](docs/ja/jobs.md)（ジョブのファイル、prompt ジョブ、再試行、実行履歴）
- [スケジュール](docs/ja/schedules.md)と[事前チェック](docs/ja/check.md)
- [グループと待ち行列](docs/ja/groups.md)
- [失敗のお知らせ](docs/ja/notify.md)
- [MCP ツール](docs/ja/mcp.md)と[CLI](docs/ja/cli.md)
- [サーバーで動かす](docs/ja/server.md)と[セキュリティ](docs/ja/security.md)

## ライセンス

[AGPL-3.0-only](LICENSE)（それ以降の版は含みません）。ただし `raycast/` の Raycast の拡張は [MIT](raycast/LICENSE) です

---

<sub>アイコンは、高山寺の「鳥獣人物戯画」甲巻の、笹の枝をかついで駆けるウサギです。東京国立博物館所蔵の模本（前田貫業模、明治 19 年）の画像から線をなぞってベクターにしました。出典: <a href="https://colbase.nich.go.jp/collection_items/tnm/A-12483">ColBase</a>。</sub>
