# acron

AI エージェントのための、永続的な cron ジョブマネージャ（**A**gent **cron**）。

Claude Code のセッション内 cron（`CronCreate` / `/loop`）は、セッションを閉じると消え、繰り返しジョブも 7 日で失効します。acron は常駐デーモンがジョブを実行するので、セッションが閉じても動き続けます。Claude からは MCP で、人はダッシュボードと CLI で、同じジョブを扱えます。

```
acron daemon（localhost で待ち受ける1プロセス）
 ├─ スケジューラ   … cron 式を評価してジョブを実行
 ├─ MCP（HTTP）   … POST /mcp。Claude がジョブを登録・一覧・停止
 ├─ REST API       … /api/...（ダッシュボードと CLI が使う）
 ├─ ダッシュボード … /
 ├─ ジョブファイル … ジョブの定義（~/.acron/jobs/<name>.yaml）
 └─ SQLite         … ジョブファイルの索引と、ジョブの状態・実行履歴（~/.acron/acron.db）
```

## インストール

```sh
go install github.com/ikawaha/acron/cmd/acron@latest

acron install   # OS のサービスとして登録（macOS: launchd / Linux: systemd --user / Windows: サービス）
acron start
acron mcp -add  # Claude Code に MCP サーバーとして登録（user スコープ）
acron ui        # ダッシュボードを開く
```

`acron install` は、実行したシェルの `PATH` をサービスに引き継ぎます。ジョブから `claude` や `git` が見つからないときは、`PATH` を整えてから `acron uninstall && acron install` し直してください。

## ジョブ

| kind | 実行内容 |
|---|---|
| `prompt` | `claude -p` にプロンプトを標準入力で渡して実行。`allowed_tools` は `--allowedTools` になる（無人実行なので、権限確認に答える人はいない） |
| `command` | `/bin/sh -c`（Windows は `cmd /C`）でコマンドを実行 |

- `schedule`: 5 フィールドの cron 式（ローカル時刻）か、`@hourly` / `@daily` / `@every 30m` など。`@once 2026-11-27T10:00` は、その時刻（ローカル時刻）に一度だけ実行する
- `@once` のジョブは、実行したら自動で一時停止し、実行履歴といっしょに残ります。成功なら状態は `done`（完了）、失敗なら `failing`。`acron run`（ダッシュボードの「今すぐ実行」）で何度でもやり直せます。予定し直すときは、`update_job` で時刻を変えてから `resume_job` します。過ぎた時刻の `@once` は登録できません
- `catch_up`: スリープ中やデーモン停止中に過ぎた予定を、復帰時に 1 回だけ実行する（`once`、既定）か、スキップする（`skip`）か
- 前回の実行が終わっていないときは、次の予定をスキップして記録します
- `timeout_minutes`（既定 30 分）を過ぎた実行は、子プロセスごと止めます
- 実行履歴とログは、ジョブごとに直近 100 件を残します

## ジョブファイル

ジョブの定義は、ジョブごとの YAML ファイル（`~/.acron/jobs/<name>.yaml`）です。ファイル名がジョブ名になります。MCP・API・CLI で作ったジョブもファイルに書かれ、エディタで直接編集したり、git で管理したりできます。

```yaml
# ~/.acron/jobs/weekday-report.yaml
id: 12                    # acron が付ける。変えない（名前を変えても実行履歴を引き継ぐため）
description: 平日の朝にレポートを書く
kind: prompt              # prompt / command
schedule: "0 9 * * 1-5"
catch_up: once            # 省略時 once
timeout: 30m              # 省略時 30m。1m〜24h の分単位
workdir: /Users/me/src/project
model: sonnet
allowed_tools:
  - Read
  - Bash(git log:*)
prompt: |
  昨日のコミットをまとめて、docs/daily.md に追記する。
```

- デーモンはファイルの変更を監視し、すぐに読み直します（見落としに備えて 1 分ごとにも読みます）
- `id` のないファイルを置くと、新しいジョブとして登録し、`id` を書き足します。ほかのファイルと `id` が重なったら（ファイルをコピーしたとき）、新しい `id` を付けます
- ファイル名を変えると、同じジョブ（同じ `id`）として名前が変わります
- 読めないファイル（YAML の誤り、不正なスケジュール、存在しない `workdir` など）は使いません。以前に読めたジョブは、最後に読めた定義のまま動き続けます。エラーはダッシュボード、`acron ls`、`acron show` に表示されます
- ファイルを消すと、ジョブは動かなくなります。実行履歴は残り、同じ `id` のファイルを戻せば引き継ぎます。`acron rm`（`delete_job`）は、ファイルと実行履歴をいっしょに消します
- 一時停止（`pause` / `resume`）と次回の予定、実行履歴は、ファイルではなく SQLite に持ちます
- API で更新しても、ファイルのコメントと項目の順は残ります。ファイルが外から書き換えられて、まだ読まれていないときの更新は、上書きせずに conflict を返します
- `command` に秘密（トークンなど）を書くと、ファイルを git に入れたときにいっしょに入ります。秘密は環境変数か、git に入れないファイルから読んでください
- 以前の版（定義を SQLite に持っていた版）のデータは、最初の起動でファイルに書き出します

スケジューラはタイマーに頼らず、30 秒ごとに実際の時刻と次回の予定を比べます。スリープ中に Go のタイマーが進まない OS でも、予定を取りこぼしません。

一覧（`GET /api/jobs`、MCP の `list_jobs`）は、サーバーで並べ替えて、ページに分けて返します。`sort`（`state` が既定。失敗 → 実行中 → 正常 → 未実行 → 停止中 → 完了の順）、`order`、`state`（絞り込み）、`limit`（既定は 100、MCP のクライアントには 20）、`offset`。結果の `total` が全体の件数、`counts` が状態ごとの件数です。ダッシュボードは列の見出しをクリックすると並べ替え、50 件ごとにページに分けます。

## MCP ツール

`list_jobs` / `get_job` / `create_job` / `update_job` / `delete_job` / `pause_job` / `resume_job` / `run_job` / `cancel_job` / `get_log`

MCP サーバーの instructions で、定期タスクは `CronCreate` ではなく acron で作るよう Claude に伝えています。確実にするなら、Claude Code の `settings.json` で `CronCreate` を禁止します。

```json
{ "permissions": { "deny": ["CronCreate"] } }
```

## CLI

```
acron status            デーモンの状態とジョブの一覧
acron ls                ジョブの一覧（-sort state|name|next_run|last_run、-r で逆順、-state failing,done で絞り込み）
acron show <name>       ジョブの定義と直近の実行
acron logs <name>       直近の実行の出力（-run <id> で指定）
acron run|pause|resume|cancel|rm <name>
acron daemon            デーモンをフォアグラウンドで実行
```

## セキュリティ

- 待ち受けは既定で `127.0.0.1:7319`（`ACRON_ADDR` で変更）
- すべての API と MCP にトークン（`~/.acron/token`、0600）が必要。`Authorization: Bearer <token>` で送る
- ダッシュボードは `acron ui` が開く `/login?token=...` で HttpOnly・SameSite=Strict の Cookie を受け取る。Cookie で認証した変更系のリクエストには `X-Acron-Request` ヘッダーが必要
- `Host` ヘッダーが localhost 以外のリクエストは拒否する（DNS リバインディング対策）

ジョブはユーザーの権限で任意のコマンドを実行できます。Claude Code の権限設定で `create_job` / `update_job` / `run_job` を毎回確認するようにしておくと安心です。

## 環境変数

| 変数 | 既定値 | 内容 |
|---|---|---|
| `ACRON_HOME` | `~/.acron` | データディレクトリ（DB、ログ、トークン、`daemon.log`） |
| `ACRON_ADDR` | `127.0.0.1:7319` | デーモンのアドレス |
| `ACRON_CLAUDE` | `PATH` 上の `claude` | prompt ジョブが使う claude CLI |
| `CLAUDE_CONFIG_DIR` | （claude の既定、`~/.claude`） | prompt ジョブが使う Claude Code の設定ディレクトリ（アカウント、設定、MCP サーバー） |

`ACRON_CLAUDE` と `CLAUDE_CONFIG_DIR` は、`acron install` を実行したシェルの値がサービスに引き継がれます。変えるときは、値を設定してから `acron uninstall && acron install && acron start` し直します。シェルのエイリアス（`alias claude=...`）はデーモンには効きません。

## 開発

設計は `design/`（Goa + Goa-AI）。変更したら生成し直します。`gen/` は手で編集しません。

```sh
go run goa.design/goa/v3/cmd/goa gen github.com/ikawaha/acron/design
go test ./...
```
