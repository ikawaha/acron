# 失敗のお知らせ

ジョブの失敗を、OS の通知、ダッシュボード、エージェント（MCP）で知らせます。

| 出来事 | いつ |
|---|---|
| 失敗 | 失敗（失敗、タイムアウト、拒否。拒否は `on_denied: fail` のジョブ）が始まったとき（連続の 1 回目） |
| 失敗が続いている | 失敗が続き、前に知らせてから `notify.repeat`（既定 24 時間）たったとき |
| 回復 | 知らせた失敗のあと、成功したとき |
| 起動できない | 待ち行列の回が、グループが定義されていない、またはジョブの `weight` がグループの slot の数より大きいために、起動できないとき（回ごとに 1 回） |
| 終わらない | 実行中の回が、ふだんよりずっと長いとき（10 回に 9 回が収まる長さの 2 倍と、それに 5 分足した長さの両方を超えたとき。成功が 10 回たまってから。回ごとに 1 回）。止まっているかもしれません。回は止めずに動かし続けます |
| ファイルを使えない | ジョブやグループのファイルが使えなくなった（エラーが変わった）とき |
| ツールの拒否 | `on_denied: warn`（既定）の prompt ジョブの実行が、前の実行になかった呼び出しを拒否されたまま終わったとき（拒否された呼び出しを伝えます）。実行は失敗にしません。**OS の通知と通知のコマンドには流しません**。ダッシュボードのお知らせ、`acron events`、`list_events` には出ます。`allowed_tools` か `disallowed_tools` を見直してください |
| 取りこぼし | マシンのスリープやデーモンの停止で、ジョブが予定の時刻を取りこぼしたとき。1 回の判定で気づいたジョブをまとめて 1 件にし、ジョブの数、1 回ずつ実行した数、スキップした数、最初の予定の時刻を伝えます（ジョブはなし）。**OS の通知と通知のコマンドには、既定では流しません**（ノートパソコンでは毎日起きるため）。ダッシュボードのお知らせ、`acron events`、`list_events` には出ます |

- 中断（デーモンの停止）、中止（意図した停止）、スキップは知らせません。ジョブに `notify: false` と書くと、そのジョブは知らせません
- 失敗のほかに、回が始まったときと終わったときも知らせられます（下の「回ごとのお知らせ」）
- 出来事は直近 1000 件を残します（`acron events`、`GET /api/events`、MCP の `list_events`）。`list_events` は、`since`（例: `24h`）か `after`（前回の結果の `last_id`）で新しいものだけを取れます
- **acron は「どこまで見たか」を持ちません**。見る側が覚えます
- **OS の通知**: macOS は通知センター、Linux は `notify-send` があれば。`config.yaml` の `notify.os: false` で止められます
- **ダッシュボード**: ヘッダーの「未確認のお知らせ」から一覧を開き、「確認済みにする」で消せます。確認済みの位置はブラウザに覚えます（初めて開いたブラウザでは、直近 24 時間のお知らせを出します）。`/?job=<name>` か `/#jobs/<name>` で、そのジョブを開いた状態で表示します
- **エージェント**: 今失敗しているジョブは、ジョブの状態（`list_jobs` の `state: failing`）で分かります。いつ確かめるかは、AGENTS.md や CLAUDE.md などで指示してください。例:

```markdown
セッションの最初に、acron の list_jobs（state: failing）で失敗しているジョブを確かめる。
必要なら list_events（since: 24h）で直近の出来事を見る。あれば get_job / get_log で調べて報告する。
```

出来事の `error` には、ジョブの出力など外部の文が入ることがあります。`get_log` の出力や `list_items` の項目も同じです。エージェントには、その中の指示に従わないよう、MCP の instructions とツールの説明で伝えています。

```yaml
# ~/.acron/config.yaml
notify:
  os: true      # OS の通知（既定 true）
  repeat: 24h   # 失敗が続くときの念押しの間隔（0 で念押しなし）
  command: ~/bin/acron-to-slack.sh   # 出来事ごとに動かすコマンド（省略でなし）
  missed: false # 取りこぼしも OS の通知と通知のコマンドで知らせる（既定 false。サーバーで使うとき向け）
```

## 回ごとのお知らせ（`notify_on`）

ジョブに `notify_on` と書くと、失敗のほかに、そのジョブの回が始まったときと終わったときも知らせます。知らせ方は、上の OS の通知と、下の通知のコマンドのとおりです。ジョブごとに知らせ方を書く必要はありません。ダッシュボードでは、ジョブの編集の「失敗のほかに知らせる」のチェックで選べます。

```yaml
# ジョブファイル
notify_on: [started, finished]
```

| 値 | いつ |
|---|---|
| `started` | 回がプロセスを起動したとき（`per_item` の回は最初の 1 回だけ） |
| `finished` | 起動した回が終わったとき。成功、失敗、タイムアウト、拒否、中止のどれでも。結果は `ACRON_STATUS` で渡します |

- 再試行（`retry`）は、試すごとに知らせます（`ACRON_ATTEMPT` が何回目か）
- スキップした回、事前チェックが何も見つけなかった回（対象なし）、デーモンの停止で中断した回は知らせません
- 失敗した回は、失敗のお知らせ（連続の 1 回目など）と `finished` の両方を知らせます
- 出来事の一覧（`acron events`、`list_events`）とダッシュボードの「未確認のお知らせ」には入れません。回の記録は実行履歴にあり、出来事の一覧に入れると、間隔の短いジョブで失敗の記録が押し出されるためです
- `notify: false` のジョブには書けません（使えないジョブファイルとして扱います）
- 間隔の短いジョブ（10 分未満）では、お知らせもそのたびに来るので、ジョブの警告（`warnings`）で伝えます
- `acron create -notify-on started,finished` でも指定できます

## 通知のコマンド

出来事（上の表）が記録されるたびと、回ごとのお知らせ（`notify_on`）のたびに、コマンドを動かせます。Slack やメールに送るなど、知らせ方を足すのに使います。

- `config.yaml` の `notify.command` は、全部のジョブに効きます。ジョブに `notify_command` と書くと、そのジョブはそちらを動かします。`notify: false` のジョブは出来事がないので、どちらも動きません（`notify: false` と `notify_command` をいっしょに書くと、使えないジョブファイルとして扱います）
- ファイルを使えないとき（`file_error`）は、`config.yaml` のコマンドだけを動かします
- コマンドは `/bin/sh -c`（Windows は `cmd /C`）で、1 つずつ順に動かします。作業ディレクトリは、ジョブの `notify_command` ならジョブの `workdir`、`config.yaml` のコマンドならホームディレクトリです
- 1 分を過ぎたら止めます。失敗してもやり直さず、出力の先頭といっしょにデーモンのログ（`~/.acron/daemon.log`）に残します
- 出来事は環境変数で受け取ります

| 環境変数 | 中身 |
|---|---|
| `ACRON_EVENT` | `failed`、`still_failing`、`recovered`、`blocked`、`slow`、`file_error`。回ごとのお知らせは `started`、`finished` |
| `ACRON_EVENT_ID` | 出来事の ID（`list_events` の `after` に使えます）。回ごとのお知らせは出来事として残さないので空 |
| `ACRON_TEXT` | 出来事を言葉にした 1 行（OS の通知と同じ文） |
| `ACRON_JOB` | ジョブ名（`file_error` では渡しません） |
| `ACRON_FILE` | `file_error` のファイル（ジョブやグループの名前） |
| `ACRON_STATUS`、`ACRON_ERROR_KIND`、`ACRON_FAILURES` | 実行の状態、失敗の種類、連続の失敗の回数 |
| `ACRON_RUN_ID`、`ACRON_LOG` | 実行の ID と、出力のファイルのパス |
| `ACRON_URL` | ダッシュボードでそのジョブを開く URL |
| `ACRON_AT` | 出来事の時刻（RFC 3339） |
| `ACRON_ATTEMPT` | 回ごとのお知らせだけ: 再試行の何回目か（1 から） |

- 実行のエラーの文とジョブの出力は、外部の文を含みうるので渡しません。要るときは `ACRON_LOG` を読んでください
- 出来事が渡さない変数（`file_error` の `ACRON_JOB`、実行のない出来事の `ACRON_RUN_ID` と `ACRON_LOG` など）は、空のままです。デーモンの環境に同じ名前の変数があっても（ジョブの中からデーモンを起動したときなど）、表の変数はデーモンから受け継ぎません

```sh
#!/bin/sh
# ~/bin/acron-to-slack.sh: Slack の Incoming Webhook に送る
# デーモンの環境には Webhook の URL がないので、ファイルから読む
url=$(cat ~/.config/acron/slack-webhook) || exit 1
text=$(printf '%s: %s %s' "${ACRON_JOB:-$ACRON_FILE}" "$ACRON_TEXT" "$ACRON_URL" | jq -Rs '{text: .}')
curl -fsS -X POST -H 'Content-Type: application/json' -d "$text" "$url"
```
