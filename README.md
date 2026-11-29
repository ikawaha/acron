# acron

AI エージェントのための、永続的な cron ジョブマネージャ（**A**gent **cron**）。

Claude Code のセッション内 cron（`CronCreate` / `/loop`）は、セッションを閉じると消え、繰り返しジョブも 7 日で失効します。acron は常駐デーモンがジョブを実行するので、セッションが閉じても動き続けます。Claude からは MCP で、人はダッシュボードと CLI で、同じジョブを扱えます。

```
acron daemon（localhost とソケットで待ち受ける1プロセス）
 ├─ スケジューラ   … スケジュールを評価してジョブを実行
 ├─ MCP            … POST /mcp。Claude がジョブを登録・一覧・停止（`acron mcp serve` が stdio から中継）
 ├─ REST API       … /api/...（ダッシュボードと CLI が使う。CLI は ~/.acron/acron.sock から）
 ├─ ダッシュボード … /
 ├─ ジョブファイル … ジョブの定義（~/.acron/jobs/<name>.yaml）
 └─ SQLite         … ジョブファイルの索引と、ジョブの状態・実行履歴（~/.acron/acron.db）
```

## インストール

```sh
go install github.com/ikawaha/acron/cmd/acron@latest

acron install   # OS のサービスとして登録（macOS: launchd / Linux: systemd --user / Windows: ログオン時のタスク）
acron start
acron mcp -add  # Claude Code に MCP サーバーとして登録（user スコープ、stdio の `acron mcp serve`）
acron ui        # ダッシュボードを開く（-compact で縦長のまとめを細い窓に）
```

`acron install` は、実行したシェルの `PATH` をサービスに引き継ぎます。ジョブから `claude` や `git` が見つからないときは、`PATH` を整えてから `acron uninstall && acron install` し直してください。

Linux では、systemd のユーザーのユニット `~/.config/systemd/user/acron.service` を登録し、ログインすると起動します（`default.target`）。止まったら 10 秒後に起動し直します。ユーザーのユニットはログアウトすると止まるので、ログアウト中も（サーバーで）動かすときは `loginctl enable-linger <ユーザー>` を有効にしてください（`acron install` は、無効なときにこれを案内します）。前の版で登録したユニットは `multi-user.target` に結び付いていて、ログインしても起動しません。`acron uninstall && acron install` で登録し直してください

Windows では、タスク スケジューラに、ログオン時にあなたのユーザーとしてデーモンを動かすタスク（`acron-<ユーザー名>`）を登録します。管理者の権限は要りません。デーモンは SYSTEM では動かず、ジョブもあなたのユーザーとして動きます。タスクは環境変数を持てないので、引き継ぐ環境変数はデータディレクトリの `service.env` に書き、デーモンはそこから読みます（`acron daemon -env <file>`）。止まったら 1 分後に起動し直します。`acron stop` はソケットからデーモンに止まるよう頼み、20 秒たっても止まらなければタスクを終わらせます。前の版で Windows サービス（SYSTEM で動く）として登録したときは、管理者のコマンドプロンプトで `sc.exe stop acron` と `sc.exe delete acron` を実行してから `acron install` し直してください

## ジョブ

| kind | 実行内容 |
|---|---|
| `prompt` | `claude -p --output-format json` にプロンプトを標準入力で渡して実行（下の「prompt ジョブ」） |
| `command` | `/bin/sh -c`（Windows は `cmd /C`）でコマンドを実行 |

- `schedule`: いつ実行するか。種類（`type`）と、その種類の項目で書きます（下の「スケジュール」）
- `once` のジョブは、実行したら自動で一時停止し、実行履歴といっしょに残ります。成功なら状態は `done`（完了）、失敗なら `failing`。`acron run`（ダッシュボードの「今すぐ実行」）で何度でもやり直せます。予定し直すときは、`update_job` で時刻を変えてから `resume_job` します。過ぎた時刻の `once` は登録できません
- `catch_up`: スリープ中やデーモン停止中に過ぎた予定を、復帰時に 1 回だけ実行する（`once`、既定）か、スキップする（`skip`）か
- 前回の実行が終わっていないときは、次の予定をスキップして記録します
- `timeout_minutes`（既定 30 分）を過ぎた実行は、子プロセスごと止めます
- 実行履歴とログは、ジョブごとに残します（下の「実行履歴」）

## prompt ジョブ

- ツールの項目は 3 つあります。無人実行なので、権限確認に答える人はいません

| 項目 | フラグ | 意味 |
|---|---|---|
| `allowed_tools` | `--allowedTools` | 確認なしで使ってよいツールを**足す**（例: `Read`、`Bash(git log:*)`）。**制限ではありません**。Claude Code が確認なしで動かすもの（読むだけのコマンドなど）や、Claude Code の設定で許可したツールは、ここになくても使われます |
| `disallowed_tools` | `--disallowedTools` | 使えなくする（例: `Bash`、`Edit`、`Bash(git push:*)`） |
| `tools` | `--tools` | 使える組み込みツールを、これだけにする（例: `[Read, Grep]`）。`[]` なら組み込みツールなし（MCP のツールだけ）。省略で既定の組み込みツール |

- これらと `model`、`permission_mode`、`prompt` は prompt ジョブだけの項目です。command ジョブに書くと、黙って無視せずに、使えないジョブファイル（API では bad_request）として扱います
- 結果は JSON で受け取り、`~/.acron/logs/<ジョブ ID>/<実行 ID>.json` に残します。ログには返答（`result`）と標準エラーを書きます
- 実行の状態は、終了コードではなく結果で決めます
  - 終わったが、確認を求めたツールが拒否された → `denied`（拒否）。失敗として数え、拒否されたツールを `denied_tools` に記録します。`allowed_tools` に足すか、プロンプトを見直してください
  - API のエラー、ターン数や予算の上限 → `failed`。失敗の種類を `error_kind` に記録します（`transient`: 混雑やネットワークなど一時的、`permanent`: モデルの誤りやログインしていないなど、`config`: ジョブの設定の問題）
- 実行の記録に、費用（`cost_usd`）とターン数（`num_turns`）も残します

## スケジュール

| type | 項目 | 例 | 意味 |
|---|---|---|---|
| `every` | `interval` | `{type: every, interval: 30m}` | 30 分ごと。1 日を割り切れる間隔は、0:00 からの倍数の時刻（30m なら :00 と :30）。割り切れない間隔は、前回の予定からその間隔ごと |
| `daily` | `at` | `{type: daily, at: ["09:00", "18:00"]}` | 毎日 9:00 と 18:00 |
| `weekdays` | `at` | `{type: weekdays, at: "09:00"}` | 平日（月〜金）9:00 |
| `weekly` | `days`, `at` | `{type: weekly, days: [mon, thu], at: "09:00"}` | 毎週月・木 9:00 |
| `monthly` | `day`, `at` | `{type: monthly, day: 1, at: "10:00"}` | 毎月 1 日 10:00。その日がない月は飛ばす |
| `once` | `at` | `{type: once, at: 2026-11-27T10:00}` | その時刻に一度だけ |
| `cron` | `expr` | `{type: cron, expr: "0 9 1-7 * 1"}` | cron 式（5 フィールド、または `@every 45m` など）。ほかの種類で書けないとき |
| `within` | `within`, `min_interval`, `anchor`, `retry_after` | `{type: within, within: 1h}` | 前回の成功から 1 時間以内に、時刻は acron に任せて実行する（下の「期限内に実行する」） |

- 時刻は acron のタイムゾーン（下の「設定ファイルとタイムゾーン」）で読みます。ジョブごとに `timezone: America/New_York` のように IANA のタイムゾーンを指定すると、そちらで読みます
- API と MCP の結果には、スケジュールを言葉にした `schedule_text`（「平日 9:00」）と、次の 3 回の予定 `next_runs` が付きます。言葉の言語は `ACRON_LANG`（`ja` / `en`）、`config.yaml` の `lang`、ロケール（`LANG` など）の順で決まります
- ジョブファイルでは、文字列でも書けます。cron 式（`"0 9 * * 1-5"`、`@daily` など）と短い書き方（`within 1h`、`every 30m`、`daily 09:00,18:00`、`weekdays 09:00`、`mon,thu 09:00`、`monthly 1 10:00`、`once 2026-11-27 10:00`）です。文字列のスケジュールは書き換えません。cron 式でも、種類で同じ意味に書けるもの（`0 9 * * 1-5` は `weekdays`）は、`schedule_text` で言葉になります
- API や MCP でスケジュールを変えると、ファイルには種類と項目の形で書きます
- `spread: 15m` を書くと、予定の時刻から 0〜15 分の間で、ジョブごとに決まった分だけあとに起動します（毎時 0 分のジョブがたくさんあっても、起動が 1 度に集中しません）。ずらす量はジョブ名から決まり（Jenkins の `H` と同じ考え方）、毎回同じなので予定を読めます。名前を変えると変わります。分単位で 1m〜24h。`within` と `once` のジョブには付けられません。`next_runs`、`next_run_at`、タイムラインはずらした時刻で、`schedule_text` には「毎時 0 分（7 分あと。spread 15m）」のように出ます

### 期限内に実行する（`within`）

「時刻は厳密でなくてよいが、1 時間に 1 回は成功していてほしい」ジョブのためのスケジュールです。決まった時刻ではなく、前回の実行を基準に次を決めるので、グループの待ち行列と組み合わせると、起動が自然に分散します。

```yaml
schedule:
  type: within
  within: 1h          # 前回の成功からこの時間内に、次を実行する（期限）
  min_interval: 40m   # これより早くは実行しない（省略で within の半分）
  anchor: success     # 基準: success（成功して終わった時刻、既定）か start（成功・失敗を問わず、開始した時刻）
  retry_after: 5m     # 失敗したら、この時間あけてやり直す（省略で 5m）
```

```
前回の成功 ──[min_interval]──▶ 待ち行列に入る ════ 起動してよい区間 ════▶ 期限（within）
   9:00                           9:40                                      10:00
```

- **初めて**: すぐ実行します。期限は、ジョブを作った時刻から数えます
- **待ち行列**: 期限の近い順に起動します。期限を過ぎた実行は、期限のないほかの実行より先に起動し、`queue: backfill` のグループでも追い越されません。`max_wait` とは違い、期限を過ぎてもスキップしません（`within` のジョブには `max_wait` を書けません）
- **遅延**（`overdue`）: 期限を過ぎてもまだ成功していないジョブの状態です。回は捨てられずに待ち続け、優先して起動されます。待ち行列で待っているあいだも遅延です。一覧で失敗と起動不可の次に並び、ダッシュボードでは赤い輪で表示します。実行中は実行中、一時停止中は停止中のままです
- **失敗したとき**: `retry_after` あけてやり直します。期限を過ぎて失敗が続くと、待ちを倍々に延ばします（上限は `within`）。ツールの拒否（`denied`）や恒久的な失敗（`error_kind: permanent` / `config`）は、やり直しても直らないので `within` 待ちます
- **数えない回**: 中止（`stopped`）、中断（`aborted`）、スキップは仕事をしていないので、基準にも失敗にも数えません
- 実行中や待機中に次の時刻が来ても、スキップを記録しません。実行が終わったときに、次を決め直します
- 待っている実行を取り消すと、次は `within` のあとになります
- 時刻を使わないので、`timezone` と `catch_up` は使いません
- API と MCP の結果では、`next_run_at` が次に待ち行列に入る時刻、`deadline` が期限です。`next_runs` は 1 回分だけです

## 事前チェック（`check`）

「定期的に安く確かめて、やることがあるときだけ（高い）処理を動かす」ためのものです。たとえば、レビューを頼まれた PR を 30 分ごとに探し、新しいものがあるときだけ `claude -p` でレビューします。

```yaml
check:
  command: ./review-requests.sh   # やることを 1 行 1 項目で書くコマンド
  timeout: 1m                     # 1s〜1h、既定 1m
  dedupe: true                    # 済みと止めた項目を除く（既定 true）
  dedupe_ttl_days: 30             # 済みの項目を覚える日数（1〜365、既定 30）
  max_items: 10                   # 1 回に渡す項目の数（1〜100、既定 10）。残りは次の回
  max_item_attempts: 3            # この回数失敗した項目は止める（1〜10、既定 3）
  mode: batch                     # batch（既定）: まとめて 1 回 / per_item: 項目ごとに 1 回ずつ
```

- **チェックのコマンド**: ジョブの `workdir` で、本処理の前に動かします。標準出力の 1 行が 1 項目です
  - タブの前が**キー**（タブがなければ行全体）で、済みかどうかはキーで見分けます。PR なら `owner/repo#123@<head SHA>` にすれば push のたびに、`owner/repo#123` にすれば PR ごとに 1 回です。acron は行の中身を解釈しません
  - 標準エラーは実行のログに残ります。失敗したら、5 秒あけて 3 回まで動かします
- **新しい項目がないとき**: 本処理は動かさず、実行は `no_items`（対象なし）として記録します。スキップと同じく履歴の件数に数えず（直近 20 件だけ残す）、ジョブの状態や連続の失敗も変えません。`within` のジョブでは、やることがなかったので済んだものとして数えます
- **本処理への渡し方**
  - prompt ジョブ: プロンプトの後ろに、外部のデータだと分かる注意書きを付け、`<acron_items_…>` の区切りで囲んで渡します。項目の中の指示に従わないよう、acron が必ず付けます。区切りのタグの名前は実行ごとにランダムに決める（`acron_items_` と 16 桁の 16 進数）ので、項目の文がタグを閉じて外に出ることはできません
  - command ジョブ: 標準入力に流します
  - どちらも、項目を書いたファイル `ACRON_ITEMS_FILE` と、項目の数 `ACRON_ITEMS`、ジョブごとの状態ディレクトリ `ACRON_STATE_DIR`（`~/.acron/state/<ジョブ名>`）を渡します
- **済みと止めた項目**: 本処理が成功したら、その回の項目は**済み**です。失敗が `max_item_attempts` 回になった項目は**止め**（`dead`）、`reset_items`（`acron items <name> -reset -status dead`、ダッシュボードの「止めた項目を戻す」）で戻すまで対象にしません。再試行が残っている間の失敗は数えません
- **項目ごとに動かす**（`mode: per_item`）: 1 つの実行の中で、項目ごとに本処理を 1 回ずつ、順に動かします
  - 本処理は項目を 1 つだけ受け取り、`ACRON_ITEM_KEY` でそのキーも受け取ります。タイムアウトは項目ごとです
  - ログには `== item 2 of 3: <キー>` の区切りが入ります
  - 一部の項目が失敗しても、残りの項目は動かします。成功した項目は済みになり、実行は「失敗」（理由は「1 of 3 items failed: ...」）です
  - 再試行と rerun は、失敗した項目だけで動きます
  - 中止や中断で止まったら、残りの項目は動かさず、済みにも失敗にもしません
- **再試行と rerun**: 同じ項目で、チェックし直さずに動きます
- 項目の一覧は `list_items`（`acron items <name>`、ダッシュボードの詳細）、その回の項目は `get_log` の `input.items` で見られます
- **注意（`warnings`）**: 外部のデータである項目を受け取る prompt ジョブで、次のときは、作成や更新の結果の `warnings`（ダッシュボードの ⚠、`acron show`）で知らせます。保存はします
  - `allowed_tools` に制限のない `Bash` がある（`Bash`、`Bash(*)`、ワイルドカードで始まるもの。`Bash(gh pr view:*)` のように絞る）
  - `allowed_tools` に、ほかのコマンドを動かせるコマンドの `Bash` がある: シェル（`Bash(sh:*)` など）、インタープリター（`python3`、`node`、`osascript` など）、引数のコマンドを動かすもの（`env`、`xargs`、`sudo`、`npx` など）、`gh` だけや `gh api`
  - `allowed_tools` に、acron のジョブやグループを変える MCP ツールがある（`mcp__acron__create_job`、`mcp__acron__run_job` など、`mcp__acron` や `mcp__acron__*`）。項目に紛れた指示で、あとで動き続けるジョブを作れるため。読むだけのもの（`list_jobs`、`get_job`、`get_log`、`list_runs`、`list_events`、`list_items`、`list_queue`、`list_groups`、`get_group`、`dry_run_job`）は対象外
  - `permission_mode` が `bypassPermissions`、`acceptEdits`、`auto`（`auto` は、許可していないツールも Claude Code の分類器が認めれば確認なしに動く。`dontAsk` は許可したもの以外を拒むので対象外）
  - `dedupe: false`（毎回同じ項目を処理し直す）
- **起動回数と費用**: ジョブの結果の `usage` に、直近 24 時間と 7 日の起動回数と費用（prompt ジョブ）が付きます。ダッシュボードの一覧と詳細、`acron show` にも出ます
  - 項目ごとに動かす実行は、項目の数だけ数えます。対象のなかった回とチェックが失敗した回は数えません
  - 実行の履歴とは別に、1 時間ごとの数を 8 日分残すので、履歴の件数を超えて動くジョブでも正しく数えます
- **ダッシュボードの実行の一覧**: 対象のなかった回は、既定で畳みます（「対象のなかった回も表示」で出す）

## 試しに実行する（dry run）

`dry_run_job`（`acron run -dry-run <name>`、ダッシュボードの「試しに実行」）は、ジョブの本処理を動かさずに、今起動したら何をするかを確かめます。事前チェックの作り込みや、prompt ジョブに渡すものの確認に使います。

- **分かること**
  - 今起動したら待つかどうかと、その理由（実行中、起動しない時間帯、グループの slot や間隔）。待ち行列で前に待っている実行は数えません
  - 事前チェックが見つけた項目と、それぞれをどうするか: 対象（`new`）、`max_items` を超えて次の回（`later`）、済み（`done`）、止めた（`dead`）。チェックの標準エラーと失敗の理由も
  - 本処理が動くかどうかと、渡すもの: コマンドライン（`claude -p` の引数など）、標準入力（項目を付けたプロンプト、または項目）、acron が足す環境変数、作業ディレクトリ、タイムアウト
- **しないこと**: 本処理は動かしません。実行の記録も残さず、slot も取らず、項目も済みにしません
- **事前チェックのコマンドは実際に 1 回動きます**。`ACRON_DRY_RUN=1` を渡すので、チェックのスクリプトは見分けられます。チェックは副作用のないものにしてください

## 起動しない時間帯（`blackout`）

サーバーのメンテナンスや業務時間など、起動してほしくない時間帯を、ジョブとグループに書けます。

```yaml
# ジョブファイル: ジョブのスケジュールのタイムゾーン（なければ acron のタイムゾーン）で読む
blackout: [02:00-04:00, "mon-fri 12:00-13:00", 23:00-01:00]
```

```yaml
# グループのファイル: グループのすべてのジョブに効く
blackout: [02:00-04:00]
timezone: Asia/Tokyo   # 省略で acron のタイムゾーン
```

- **書き方**: `HH:MM-HH:MM`。曜日を前に付けられます（`mon-fri`、`sat,sun`、`fri`）
  - 終わりが始まりより前なら、翌日まで続きます。`fri 23:00-01:00` は金曜 23:00 から土曜 1:00 までです
  - `24:00` は一日の終わりです（`sat,sun 00:00-24:00`）
- **時間帯に入った実行**: 終わるまで待ちます。待っている理由は「起動しない時間帯（blackout）です。HH:MM まで」です
  - 定期の実行はスキップせずに待ちます（`max_wait` を過ぎたらスキップ）
  - 待っている実行は、ほかの実行の追い越しを止めません
- **ほかに**
  - 実行中に時間帯に入った回は、そのまま続けます
  - `force` の手動実行（`run_job`、`rerun_job`）は時間帯を待ちません
  - `within` のジョブの期限が時間帯の中に来るときは、時間帯の始まりを期限にします（時間帯の前に済ませる）
- **登録時の検査**: ジョブとそのグループの時間帯を合わせて、次の場合は使えません（API では bad_request、ファイルでは使えないファイル）。グループの時間帯を変えるときも、グループのジョブについて確かめます
  - 時間帯がいつも続いて、起動できる時間がない
  - `within` のジョブで、切れ目のない時間帯が `within` 以上続く

## 再試行（`retry`）

失敗した実行を、時間をあけてやり直せます。書かなければやり直しません。prompt ジョブの仕事（ノートを書く、PR にコメントするなど）は、やり直すと重なることがあるためです。

```yaml
retry:
  max_attempts: 3          # 最初の実行を含めて全部で何回まで（2〜10、省略で 3）
  backoff: 1m              # 最初の待ち（10s〜30m、省略で 1m）。回ごとに倍々に延び、上限は 30m
  on: [failed]             # やり直す回: failed（省略時）、timeout、aborted
```

- `retry: {}` と書くと、すべて既定です
- やり直しは `trigger: retry` の新しい実行として待ち行列に入り、`not_before` の時刻まで待ちます。そのあとはグループの slot に従います。デーモンを再起動しても消えません
- 待ちには、多くのジョブが同時にやり直さないよう、最大 1 割を足します
- **やり直さないもの**: prompt ジョブの恒久的な失敗（`error_kind: permanent` / `config`）と、ツールの拒否（`denied`）。やり直しても直らないためです。`denied` なら `allowed_tools` を見直してください
- **`timeout` と `aborted`**: 書いたときだけやり直します。`aborted` は、デーモンの停止で途中まで動いた回です。仕事の一部が済んでいるかもしれません
- **次の定期実行が先に来るとき**: やり直さず、定期実行に任せます
- **知らせ**: 最後の試行だけを知らせます（出来事、OS の通知、通知のコマンド）。やり直しで成功すれば、何も知らせません。連続の失敗の数には、途中の試行も数えます
- **実行に渡す環境変数**: `ACRON_ATTEMPT`（何回目か）と、2 回目からの `ACRON_RETRY_OF`（最初の実行の ID）。途中まで済んだ仕事がないか確かめるのに使えます
- 一時停止すると、待っているやり直しは取り消します
- `within` のジョブには書けません。スケジュールの `retry_after` でやり直します

### 過去の回をやり直す（`rerun`）

実行は、起動したときにプロセスに渡したもの（入力）を残します。prompt またはコマンド、作業ディレクトリ、ツールの設定（`allowed_tools`、`disallowed_tools`、`tools`）、モデル、permission mode、タイムアウトです。`rerun_job`（`acron rerun <name> <run-id>`、ダッシュボードの出力の「この回の入力でやり直す」）は、その入力でもう一度実行します。

- **今すぐ実行との違い**: `run_job` は今の定義で、`rerun_job` は過去の回の入力で実行します。定義を直したあとで、前の回の入力で試し直したいときなどに使います
- **今の定義を使うもの**: グループ、slot、再試行、通知は、入力に含めません
- **起動のしかた**: `run_job` と同じく、グループの slot を待ちます（`force` で待たない）。新しい実行は `trigger: rerun` で、元の回を `rerun_of` に持ちます。プロセスには `ACRON_RERUN_OF` を渡します
- **失敗したとき**: ジョブに `retry` があれば、やり直しの回を 1 回目として再試行します
- **再試行の入力**: 再試行も、失敗した回と同じ入力で実行します。失敗のあとで定義を直したら、それは「今すぐ実行」か次の定期実行で動きます
- `get_log` の結果の `input` で、その回の入力を見られます。入力を残す前の古い回は、やり直せません（`input_saved: false`）

### デーモンが止まったときの実行

- **起動前の実行**（`pending`）: まだ何もしていないので、次にデーモンが起動したとき待ち行列に戻して実行します
- **実行中だった回**: 中断（`aborted`）として記録します。`retry.on` に `aborted` があれば、やり直します

## 設定ファイルとタイムゾーン

acron 全体の設定は `~/.acron/config.yaml` に書きます。

```yaml
timezone: Asia/Tokyo
lang: ja       # デーモンの書く文の言語（ja / en。省略でロケールから）
history: 100   # 各ジョブが残す実行の件数（省略で 100）
notify:        # 失敗の知らせ（下の「失敗の知らせ」）
  os: true
  repeat: 24h
log:
  max_size: 10MiB   # 1 回の実行の出力の上限（0 で上限なし）
```

- `timezone` のないスケジュールは、このタイムゾーンで動きます。API、CLI、ダッシュボードの時刻も、このタイムゾーンで表示します（CLI やブラウザのマシンのタイムゾーンではありません）
- `lang` は、デーモンの書く文（言葉にしたスケジュール、待っている理由、出来事と通知の文）の言語です。`ja` か `en` で、`ACRON_LANG` があればそちらが優先します。OS のサービス（launchd など）ではロケールが渡らないことが多く、そのときは英語になるので、日本語にするならここに `lang: ja` と書きます。変えたら `acron restart` してください
- ダッシュボードの表示も、既定はこの `lang` です（`/api/status` の `lang`）。ヘッダーの「English / 日本語」のボタンで切り替えると、そのブラウザーに覚えます。デーモンの書く文（言葉にしたスケジュール、待っている理由、出来事）と、ジョブの説明は、ダッシュボードの言語ではなく `lang` のままです。CLI は英語です
- 書いていなければ、デーモンが最初に起動したときに OS のタイムゾーンを調べて書き込みます。以後は固定なので、旅行などで OS のタイムゾーンが変わっても、ジョブの時刻は変わりません。OS のタイムゾーンがわからないときは書き込まず、OS のローカル時刻を使います
- 書き換えたら、デーモンを再起動してください。起動したときに変更に気づいて、`timezone` のないジョブの次回の時刻を新しいタイムゾーンで計算し直します。止まっている間に過ぎた予定は、`catch_up` に従います
- 今のタイムゾーンは `acron status`、ダッシュボードの上部、`GET /api/status` の `timezone` でわかります

## ジョブに渡す環境変数

ジョブ（事前チェック、コマンド、prompt ジョブの `claude`）は、デーモンの環境変数のうち、決まったものだけを受け取ります。`acron daemon` を動かしたシェルにあるトークンなどが、すべてのジョブ（外部の項目を受け取る prompt ジョブも）に渡らないようにするためです。

- いつも渡すもの: `PATH`、`HOME`、`USER`、`LOGNAME`、`SHELL`、`TMPDIR`、`TZ`、`TERM`、`LANG`、`LANGUAGE`、`LC_*`、`XDG_*`、`SSH_AUTH_SOCK`、プロキシ（`HTTP_PROXY` など、小文字も）、`CLAUDE_CONFIG_DIR`、`ACRON_CLAUDE`、`ACRON_HOME`、`ACRON_ADDR`、`ACRON_LANG`、macOS の `__CF_USER_TEXT_ENCODING`、Windows のシステムの変数（`SystemRoot`、`USERPROFILE`、`APPDATA` など）
- ほかに渡すものは `config.yaml` の `env.pass` に名前を書きます。`*` で終わる名前は、その名前で始まる変数すべてです

```yaml
env:
  pass: [GH_TOKEN, AWS_*]   # 例。claude を ANTHROPIC_API_KEY で使うなら、それも書く
  # inherit_all: true       # 前の版のように、すべて渡す
```

- 名前は大文字と小文字を区別します（Windows を除く）
- acron の変数（`ACRON_JOB`、`ACRON_RUN_ID` など）は、これとは別に足します
- 渡さなかった変数の名前は、デーモンの起動時に `daemon.log` に書きます（値は書きません）
- 書き換えたら、デーモンを再起動してください
- OS のサービス（`acron install`）として動くデーモンは、もともと `PATH`、`HOME`、`CLAUDE_CONFIG_DIR`、ロケールなど、わずかな変数しか持ちません（下の「環境変数」）。`env.pass` は、デーモンが持っている変数から選ぶだけです

## 実行履歴

- 実行ごとに状態、きっかけ、時刻、終了コード、理由を SQLite に記録し、出力を `~/.acron/logs/<ジョブ ID>/<実行 ID>.log` に保存します
- 1 回の実行の出力（事前チェックの標準エラーを含む）は、既定で 10 MiB までです。`config.yaml` の `log.max_size`（`50MiB`、`500KB` など。64KiB 以上、`0` で上限なし）で変えられます。超えたら、始めと終わりを半分ずつ残し、間に `== 12.3 MiB of output left out … ==` の行を入れます（終わりの部分は、実行が終わったときに書き出します）。プロセスは止めずに、最後まで動かします。省いた回は `output_truncated` が付き、ダッシュボードの出力と `acron logs` に出ます。prompt ジョブの `claude -p` の結果（JSON）は別で、16 MiB まで読みます
- 各ジョブは、新しい順に `history` 件（既定 100）を残し、それより古い回は記録と出力を消します。全体の既定は `~/.acron/config.yaml` の `history: 300` のように変えられ、ジョブファイルの `history:` がそれより優先します
- 件数の外に出ても、**最後に成功した回**と、**そのあと連続した失敗の最初の回**（いつから壊れたか）は残します
- スキップした回は件数に数えず、別に直近 20 件だけ残します
- ジョブの状態は最新の回で決まります（実行中、待ち行列で待っているとき、一時停止中を除く）。待ち行列で待っているジョブは、起動できないなら起動不可、期限を過ぎた `within` のジョブなら遅延、ほかは待機中です。成功なら正常、失敗・タイムアウト・中断なら失敗、意図して止めた回なら中止です。それより前の様子は、次で見ます
  - `recent_runs`: 直近 5 回（スキップと待機を除く）。ダッシュボードの「直近」の印（緑の丸が成功、赤い ✕ が失敗、四角が中止）、`acron ls` の `RECENT`（`o` 成功、`x` 失敗、`-` 中止、`>` 実行中）。印をクリックすると、その回の出力を開きます
  - `last_success`: 最後に成功した回
  - `consecutive_failures`: 最後の成功のあと失敗（タイムアウトを含む）した回数。中止、中断、スキップは数えず、連続も切りません
- 残っている回は、`list_runs`（`GET /api/jobs/{name}/runs`、`acron runs <name>`）で新しい順にさかのぼれます。`status`（`failed,timeout` など）で絞り込め、`limit`（既定 30、最大 100）件ずつ返します。続きは結果の `next_before` を `before` に渡して取ります（`acron runs -before <id> <name>`）。`total` は絞り込みに合う、残っている回の数です。ダッシュボードの詳細の実行履歴にも、状態の絞り込み（すべて、失敗、成功、中止、スキップ、対象なし）と「もっと見る」があります

- ジョブのふだんの実行時間を、直近の成功した回（20 回まで）から出します。中央値と、10 回に 9 回が収まる長さ（p90）です。開始から終了までの長さで、待ち行列で待った時間は含めません。成功が 1 回あれば出し、10 回たまるまでは参考値（`tentative: true`）です。`get_job`（`GET /api/jobs/{name}` の `duration`）、`acron show` の `duration`、ダッシュボードの詳細の「ふだんの実行時間」に出ます。実行中の回には、ダッシュボードで「あと 1m30s ほど」、p90 を超えたら「ふだんより長い」、知らせ（下の「終わらない」）の基準を超えたら「ずっと長い（止まっているかもしれません）」と出し（参考値のうちはどちらも出しません）、`acron show` の `running` にも同じことを出します。終わった成功の回は、知らせと同じ基準を超えたら「ふだんより長い」、ふだん 1 分以上かかるジョブで中央値の 10 分の 1 未満なら「ふだんより短い」（何もせずに終わったのかもしれない）と、実行履歴に印を付けます（`get_job` と `list_runs` の回の `duration_note`: `long` / `short`、`acron runs` と `acron show`）。状態は成功のままです

## 失敗の知らせ

ジョブの失敗を、OS の通知、ダッシュボード、エージェント（MCP）で知らせます。

| 出来事 | いつ |
|---|---|
| 失敗 | 失敗（失敗、タイムアウト、拒否）が始まったとき（連続の 1 回目） |
| 失敗が続いている | 失敗が続き、前に知らせてから `notify.repeat`（既定 24 時間）たったとき |
| 回復 | 知らせた失敗のあと、成功したとき |
| 起動できない | 待ち行列の回が、グループが定義されていない、またはジョブの `weight` がグループの slot の数より大きいために、起動できないとき（回ごとに 1 回） |
| 終わらない | 実行中の回が、ふだんよりずっと長いとき（10 回に 9 回が収まる長さの 2 倍と、それに 5 分足した長さの両方を超えたとき。成功が 10 回たまってから。回ごとに 1 回）。止まっているかもしれません。回は止めずに動かし続けます |
| ファイルを使えない | ジョブやグループのファイルが使えなくなった（エラーが変わった）とき |

- 中断（デーモンの停止）、中止（意図した停止）、スキップは知らせません。ジョブに `notify: false` と書くと、そのジョブは知らせません
- 出来事は直近 1000 件を残します（`acron events`、`GET /api/events`、MCP の `list_events`）。`list_events` は、`since`（例: `24h`）か `after`（前回の結果の `last_id`）で新しいものだけを取れます
- **acron は「どこまで見たか」を持ちません**。見る側が覚えます
- **OS の通知**: macOS は通知センター、Linux は `notify-send` があれば。`config.yaml` の `notify.os: false` で止められます
- **ダッシュボード**: ヘッダーの「未確認の知らせ」から一覧を開き、「確認済みにする」で消せます。確認済みの位置はブラウザに覚えます（初めて開いたブラウザでは、直近 24 時間の知らせを出します）。`/?job=<name>` か `/#jobs/<name>` で、そのジョブを開いた状態で表示します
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
```

### 通知のコマンド

出来事（上の表）が記録されるたびに、コマンドを動かせます。Slack やメールに送るなど、知らせ方を足すのに使います。

- `config.yaml` の `notify.command` は、全部のジョブに効きます。ジョブに `notify_command` と書くと、そのジョブはそちらを動かします。`notify: false` のジョブは出来事がないので、どちらも動きません（`notify: false` と `notify_command` をいっしょに書くと、使えないジョブファイルとして扱います）
- ファイルを使えないとき（`file_error`）は、`config.yaml` のコマンドだけを動かします
- コマンドは `/bin/sh -c`（Windows は `cmd /C`）で、1 つずつ順に動かします。作業ディレクトリは、ジョブの `notify_command` ならジョブの `workdir`、`config.yaml` のコマンドならホームディレクトリです
- 1 分を過ぎたら止めます。失敗してもやり直さず、出力の先頭といっしょにデーモンのログ（`~/.acron/daemon.log`）に残します
- 出来事は環境変数で受け取ります

| 環境変数 | 中身 |
|---|---|
| `ACRON_EVENT` | `failed`、`still_failing`、`recovered`、`blocked`、`slow`、`file_error` |
| `ACRON_EVENT_ID` | 出来事の ID（`list_events` の `after` に使えます） |
| `ACRON_TEXT` | 出来事を言葉にした 1 行（OS の通知と同じ文） |
| `ACRON_JOB` | ジョブ名（`file_error` では渡しません） |
| `ACRON_FILE` | `file_error` のファイル（ジョブやグループの名前） |
| `ACRON_STATUS`、`ACRON_ERROR_KIND`、`ACRON_FAILURES` | 実行の状態、失敗の種類、連続の失敗の回数 |
| `ACRON_RUN_ID`、`ACRON_LOG` | 実行の ID と、出力のファイルのパス |
| `ACRON_URL` | ダッシュボードでそのジョブを開く URL |
| `ACRON_AT` | 出来事の時刻（RFC 3339） |

- 実行のエラーの文とジョブの出力は、外部の文を含みうるので渡しません。要るときは `ACRON_LOG` を読んでください

```sh
#!/bin/sh
# ~/bin/acron-to-slack.sh: Slack の Incoming Webhook に送る
# デーモンの環境には Webhook の URL がないので、ファイルから読む
url=$(cat ~/.config/acron/slack-webhook) || exit 1
text=$(printf '%s: %s %s' "${ACRON_JOB:-$ACRON_FILE}" "$ACRON_TEXT" "$ACRON_URL" | jq -Rs '{text: .}')
curl -fsS -X POST -H 'Content-Type: application/json' -d "$text" "$url"
```

## タグ

ジョブにタグを付けて、絞り込めます。タグは分類のためのラベルで、実行には影響しません（同時に動く数を抑えるのはグループです）。

```yaml
# ~/.acron/jobs/sync-orders.yaml（抜粋）
tags: [example, 取り込み]
```

- タグは 1〜64 文字。日本語も使えます。空白とカンマ（入力欄で区切りに使う）は使えません
- 一覧（`list_jobs`、`GET /api/jobs?tag=...`、`acron ls -tag a,b`）は、指定したタグを**すべて**持つジョブに絞り込みます。グループでも絞り込めます（`group`、`acron ls -group example-api`）
- 一覧の結果の `tags` は、全ジョブのタグとそれぞれの件数です
- ダッシュボードでは、一覧の上のタグをクリックすると絞り込みます（複数選ぶと、すべてを持つジョブ）。「待ち行列」のページでグループの名前をクリックすると、そのグループのジョブに絞り込んだ一覧に移ります。タグとグループの絞り込みは「待ち行列」のページにも効きます（絞り込みに合わないジョブの実行が使う slot は、名前を伏せた「ほかのジョブ」の升目で出します）。ジョブのページの一覧の上には、状態ごとのジョブの数を並べ、クリックするとその状態のジョブに絞り込みます（もう一度クリックするか「すべて」で外れます。完了したジョブは「完了」で絞り込めます。「完了も表示」をオンにすると、「すべて」に完了したジョブも入ります）。状態にポインターを合わせると、その状態の意味が出ます。絞り込みに合うジョブがないときは、絞り込みを外すボタンを出します。ヘッダーの「ジョブ」のタブには、失敗と起動不可のジョブの数を赤い丸で出します
- 「グループごと」をオンにすると、ジョブをグループの見出しの下にまとめて表示します（複数のグループに入っているジョブは、それぞれの下に出ます。グループのないジョブは最後）。見出しをクリックするとそのグループを折りたたみ、見出しにジョブの数と、失敗か起動不可のジョブの数（要対応）だけを出します（折りたたんだグループはブラウザーに覚えます）。このときはページに分けず、500 件まで表示します。`acron ls -by group` も同じです（折りたたみはありません）

## グループと待ち行列

同じ資源（同じサーバーなど）を使うジョブをグループにまとめると、同時に動く数を抑えられます。

```yaml
# ~/.acron/groups/example-api.yaml
description: example.com の API
max_concurrent: 1         # slot の数。グループのジョブは、合わせてこの数まで同時に動く
min_gap: 30s              # 起動から次の起動まで最低これだけ空ける（省略時なし）
cooldown: 1m              # 終了から次の起動まで最低これだけ空ける（省略時なし）
queue: strict             # strict（既定、追い越しなし）/ backfill（後ろの実行が空いた slot を先に使う）
starve_after: 30m         # backfill で、これだけ待った実行はもう追い越されない（既定 30m）
```

- グループの slot が足りないと、`within` のジョブが期限内に成功できないことがあります。`within` のジョブを `get_job`・`create_job`・`update_job` で見るとき、グループのジョブがふだんの実行時間（直近の成功の中央値）と頻度（`within` のジョブは `within` に 1 回）から見積もって 1 時間に使う slot の時間が、グループの slot の数 × 1 時間を超えていたら、`warnings` に出します（保存はします。一時停止中のジョブと、まだ成功していないジョブは数えません。`list_jobs` には出しません）

```yaml
# ~/.acron/jobs/sync-example.yaml（抜粋）
groups: [example-api, local]  # 複数のグループに入れられる
weight: 1                     # 各グループで使う slot の数（省略時 1）。重いジョブは大きくする
max_wait: 20m                 # 待つのはここまで。過ぎたら起動せずにスキップ（省略時は上限なし）
```

- 時刻が来たジョブは、実行の記録を `queued`（待機中）として作り、所属するすべてのグループで slot が取れたら起動します。slot は全部取れたときだけ取るので、デッドロックしません
- 待機中の実行は、`max_wait` の期限が近い順に起動します（期限のない実行は後ろで、入った順）。グループで待っている実行がいれば、`queue: strict` のグループでは、そのグループを使う後ろの実行は追い越しません。ほかのグループの実行は先に進みます
- `queue: backfill` のグループでは、後ろの実行が空いた slot に収まれば先に起動します。待っている実行が `starve_after`（または自分の `max_wait` の半分）待ったら、それ以上は追い越させません
- 先読み: `queue: backfill` のグループで、期限（`max_wait` か `within` の期限）のある実行が slot を待っているときは、実行中の回がふだんの実行時間（p90）で終わるとして、その実行が slot を取れる時刻を見込みます。後ろの実行は、その時刻までに終わる見込みか、その時刻にも slot が余るときだけ追い越します。そうでなければ待ち（`kind` は `lookahead`、`ahead_of` に先に通す実行のジョブ、`ahead_deadline` にその期限）、期限のある実行が先に slot を取ります。実行時間の見込みが参考値（成功が 10 回未満）のジョブがかかわるときは見込まずに前のとおり追い越し、待っている後ろの実行が `starve_after` 待ったら、もう待たせません
- `min_gap` と `cooldown` は、グループの中で最後に起動した時刻と終わった時刻から数えます。デーモンを再起動したときは、実行履歴から求めます。間隔が明ける時刻に、スケジューラは 30 秒の判定を待たずに起動します。`force` の実行も起動した時刻に数えます
- `max_wait` を過ぎた実行は、起動せずにスキップとして記録します（「waited longer than max_wait」）
- 待っている間に次の予定が来たら、2 つ目は積まずにスキップとして記録します（「previous run is still queued」）
- 待っている理由は、ジョブの `queue_reason`（文）と `queue_wait`（種類 `kind`、グループ、明ける時刻 `until` などの項目）、ダッシュボード、`acron show` に出ます。グループの使用中の slot と待っているジョブは、`list_groups`、ダッシュボード、`acron groups` で見られます
- 待ち行列の全体は `list_queue`（`GET /api/queue`、`acron queue`、ダッシュボードの「待ち行列」）で見られます。待っている回を、スケジューラが判定する順（スキップされる時刻や期限が近いものが先、次に積まれた順。`max_wait` と `within` の期限）に、理由、待った時間、スキップされる時刻、後ろを止めているか（`holds_back`）、期限を過ぎたときにスキップされるか遅延になるか（`on_deadline`: `skip` / `overdue`）とともに返し、slot を使っている実行（開始、タイムアウトの時刻、グループと重み）とグループごとの slot も返します。グループのないジョブの待ち（blackout、再試行）も入ります。`tag`（すべてを持つジョブ）と `group` で、合うジョブの回とそのグループだけに絞り込めます（`acron queue -tag a,b -group g`）。番号は待ち行列の全体での順番のままで、グループの使用中の slot は、ほかのジョブの実行も数えます
- ダッシュボードは、ヘッダーのタブで「ジョブ」（`#jobs`）と「待ち行列」（`#queue`）のページを切り替えます。待ち行列のページの「slot と waiting」は、グループごとに slot（`max_concurrent` の 1 つ分）を升目で描き（使っている実行が重みの幅で埋め、経過時間とタイムアウトまでの棒を出す）、その横に slot を待っている回（waiting）を、順番の番号付きのチップで並べ（待つ理由のバッジと待った時間。`max_wait` を過ぎるとスキップされる回には「スキップ」のバッジを付け、残りが 5 分を切ると赤くする。`within` の回はチップの枠を破線にし、期限を過ぎたら赤い枠と「遅延」のバッジにする。時刻はチップにマウスを乗せると出る。後ろを止めている回は太い枠線）、下に待ち行列の全体を表にします。グループのないジョブの待ちも行として出ます（定義されていないグループの待ちは「起動できない回」に出ます）。チップや表の行をクリックすると、ジョブのページでその詳細を開きます
- ダッシュボードの「タイムライン」のページ（`#timeline`）は、ジョブの回を時間の流れで描きます（ガントチャート）。ジョブごとに 1 行で、グループがあればグループごとにまとめます（折りたためます）。期間は 1 時間・3 時間・6 時間・24 時間・7 日で、今の時刻の縦線の右に、その 4 分の 1 の長さの予定も描きます。終わった回は開始から終了までの棒（状態の色、ふだんより長い・短い回は赤い枠）、実行中の回は今まで、待ち行列で待った区間は棒の前の薄い帯、スキップと対象なしは点です。予定は薄い破線の棒で、長さはふだんの実行時間（推定がなければ細い印）、`within` のジョブは次の回が来る範囲（今から期限まで）です。棒にポインターを合わせると詳細が出て、クリックするとジョブのページでその回の出力を開きます。実行の記録はジョブごとに `history` の件数だけ残すので、それより前は描けません。API は `GET /api/timeline?hours=24`（`list_timeline`。MCP のツールにはしていません）
- 「まとめ」のページ（`#compact`）は、画面の横に置いて眺めるための、縦長の 1 ページです（幅 360〜520px）。上から、状態ごとの数（失敗、起動不可、遅延、実行中、待機中。押すとその状態のジョブの一覧）、要対応（失敗・起動不可・遅延のジョブと理由、起動不可は直し方）、実行中（経過、ふだんの実行時間までの棒、「あと〜ほど」「ふだんより長い」）、待ち行列（グループの slot と、待っている回と理由）、次の予定（次に動く 8 件）、最近の知らせ（24 時間）を並べます。行には「今すぐ実行」「止める」「取り消す」のボタンがあります。ジョブの名前を押すと、同じ窓でそのジョブのページ（`#job/<name>`。ダッシュボードの詳細と同じ操作、実行の履歴と出力、編集）に、数を押すとその状態のジョブの一覧（`#state/<state>`）に切り替わり、「← まとめ」か Esc で戻ります。右上のアイコン（外部リンクの印）は、今のページに当たるダッシュボード（まとめならジョブの一覧、ジョブのページならそのジョブ）をブラウザーで開きます。`acron ui -compact` は、Chrome・Edge・Chromium があれば、アドレスバーもタブもない細い窓（420×900）で開きます（なければふつうのブラウザーで）
- **起動不可**（`blocked`）: 定義されていないグループのジョブ、グループの slot より `weight` が大きいジョブは、ジョブかグループを直すまで起動しません（ほかのジョブは止めません）。`max_wait` がなければ、いつまでも待ちます
  - ジョブの状態は起動不可になり、一覧で失敗の次に並びます。ダッシュボードでは赤い四角で表示し、ジョブのページに、直し方を書いた赤い枠を出します。待ち行列のページでは「起動できない回」として、ふつうの待ちとは分けて、直し方とともに出します（順番は振りません）
  - 起動できないと分かったとき、出来事（`blocked`）として回ごとに 1 回知らせます（OS の通知、`notify.command`）
  - ジョブを作るとき、変えるときにも、`warnings`（⚠）で知らせます。保存はします（グループのファイルをあとから置く順番もあるため）
  - `acron status` は警告として、`acron queue` は先頭の段に、直し方とともに出します。`list_queue` は `blocked` に、`/api/status` は `blocked` と、待っている回の数 `queued_runs` に入れます
- グループのないジョブは、今までどおりすぐに起動します
- 手動の実行（`run_job`、`acron run`、ダッシュボードの「今すぐ実行」）もグループの slot を待ちます。`force`（`acron run -force`、「制限を無視して実行」）なら、すぐに起動します
- 一時停止すると、待っている定期の実行は取り消します（手動の実行は残ります）。`cancel_job` は待っている実行も取り消します。待っている実行は、起動するときのジョブの定義で動きます
- デーモンが止まっても、待っている実行は残り、次に起動したデーモンが続けます
- グループは MCP の `create_group` / `update_group` / `delete_group` か、ファイルで作ります。ジョブが入っているグループは削除できません

## ジョブファイル

ジョブの定義は、ジョブごとの YAML ファイル（`~/.acron/jobs/<name>.yaml`）です。ファイル名がジョブ名になります。MCP・API・CLI で作ったジョブもファイルに書かれ、エディタで直接編集したり、git で管理したりできます。

```yaml
# ~/.acron/jobs/weekday-report.yaml
id: 12                    # acron が付ける。変えない（名前を変えても実行履歴を引き継ぐため）
description: 平日の朝にレポートを書く
kind: prompt              # prompt / command
schedule:
  type: weekdays
  at: "09:00"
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
- API で更新しても、ファイルのコメントと項目の順は残ります。ファイルが省いている既定の値（`timeout: 30m`、`catch_up: once`）も書き足しません。ファイルが外から書き換えられて、まだ読まれていないときの更新は、上書きせずに conflict を返します
- `acron create -f job.yaml` は、ジョブファイルと同じ形のファイルからジョブを作ります（名前はファイル名から。`-f -` で標準入力、そのときは名前を引数に）。`create_job` と同じく、デーモンが確かめてから登録し、スケジュールを言葉にした文と次の予定、`warnings` を表示します。`workdir` を省くと今のディレクトリ、相対パスは今のディレクトリからです。登録したファイルはデーモンの形で書かれます（コメントや、文字列で書いたスケジュールの形は残りません。そのまま残したいときは、ファイルを `~/.acron/jobs` に置きます）
- `acron fmt` は、ジョブとグループのファイル（既定で `~/.acron/jobs` と `~/.acron/groups`。ファイルやディレクトリも渡せ、`groups` という名前のディレクトリにあるファイルをグループとして読みます）を確かめ、API で更新したときと同じ形でないファイルを出します。あれば終了コード 1 で終わり、何も書き換えません（ジョブを git で管理するときの CI にも）。`-w` を付けると、その形に書き直します。コメントと項目の順は残し、`90m` を `1h30m`、`command: true` を `command: "true"` のように値の書き方をそろえます。使えないファイルは理由を出し、`-w` でも書き換えません。`-no-workdir` を付けると、`workdir` がこのマシンにあるディレクトリかを見ません（別のマシンの CI で確かめるとき。絶対パスかは見ます）。デーモンが止まっていても動きます。デーモンがファイルを読むときの確かめも同じようにします: `blackout` が時間をすべて覆わないか（グループのディレクトリも対象なら、グループの時間帯も合わせて）、`id` のない新しいファイルの `once` の時刻が過ぎていないか。どちらも使えないファイルとして扱います。注意（`warning:`）として、`create_job` と同じ `warnings`、定義されていないグループや slot が足りないグループ（グループのディレクトリも対象のとき）、ほかのファイルと重なる `id` も出します。注意は終了コードに関わりません
- ジョブの結果の `version` は定義の版で、ファイルが変わるたびに変わります。`update_job`（`PATCH`）に `version` を渡すと、読んだあとにジョブが変わっていたときは conflict になります
- ダッシュボードの「編集」で、スケジュール、説明、プロンプトやコマンド、作業ディレクトリ、allowedTools、モデル、タイムアウトなどを変えられます。スケジュールは保存する前に、言葉と次の 3 回の予定で確かめられます（`POST /api/schedule/preview`）。編集中に別の場所でジョブが変わったら、上書きせずに知らせます
- `command` に秘密（トークンなど）を書くと、ファイルを git に入れたときにいっしょに入ります。秘密は環境変数（`config.yaml` の `env.pass` で渡す）か、git に入れないファイルから読んでください
- 以前の版（定義を SQLite に持っていた版）のデータは、最初の起動でファイルに書き出します

スケジューラはタイマーに頼らず、30 秒ごとに実際の時刻と次回の予定を比べます。スリープ中に Go のタイマーが進まない OS でも、予定を取りこぼしません。

一覧（`GET /api/jobs`、MCP の `list_jobs`）は、サーバーで並べ替えて、ページに分けて返します。`sort`（`state` が既定。失敗 → 起動不可 → 遅延 → 中止 → 実行中 → 待機中 → 正常 → 未実行 → 一時停止中 → 完了の順）、`order`、`state`（絞り込み）、`limit`（既定は 100、MCP のクライアントには 20）、`offset`。結果の `total` が全体の件数、`counts` が状態ごとの件数です。ダッシュボードは列の見出しをクリックすると並べ替え、50 件ごとにページに分けます。

## 一時停止と実行中の回の停止

- 一時停止（`pause_job`、`acron pause`、ダッシュボードの「一時停止」）は、新しく起動しないだけです。実行中の回は最後まで動きます
- ジョブに `interruptible: true` と書くと、一時停止で「実行中の回も止める」（`stop_running`、`acron pause -stop`）を指定したとき、その回を止めます。書いていないジョブは、指定しても止めません
- 止めるときは、プロセスグループに SIGTERM を送り、`stop_grace`（既定 10s、1s〜1m）待っても終わらなければ SIGKILL を送ります。ジョブは SIGTERM で後始末できます。`cancel_job`、タイムアウト、デーモンの停止も同じ止め方です（`cancel_job` は `interruptible` に関係なく止めます）
- 意図して止めた回（`cancel_job`、一時停止で止めた回、待っている回の取り消し）は、実行の状態が `stopped`（ダッシュボードでは「中止」）になり、理由（`canceled`、`stopped by a pause of the job`）を記録します。ジョブの状態も「中止」になります。それより前の結果は、直近の実行と最後の成功で見られます（下の「実行履歴」）。デーモンの停止で止まった回は、今までどおり `aborted`（中断）です

```yaml
# ~/.acron/jobs/crawl.yaml（抜粋）
interruptible: true
stop_grace: 30s
```

### まとめての一時停止と再開

- `pause_jobs` / `resume_jobs`（`POST /api/jobs/pause`、`POST /api/jobs/resume`）は、条件に合うジョブをまとめて一時停止・再開します。条件は `names`、`tag`（すべてを持つ）、`group`、`state` で、組み合わせるとすべてに合うジョブです。全ジョブは `all: true` を明示します（条件がないと bad_request）
- 結果はジョブごとの `result`（`paused` / `resumed` / `unchanged` / `failed`）で、一時停止では実行中の回が止まったか（`run: stopped`）、動き続けるか（`run: running`）も返します。時刻を過ぎた 1 回だけのジョブは再開できず `failed` になり、ほかのジョブは続けます
- ダッシュボードでは、絞り込んでから行のチェックボックスで選び、上の帯の「一時停止」「再開」で操作します。見出しのチェックボックスで表示中のジョブをすべて選び、ページに分かれているときは「絞り込みに合う n 件をすべて選ぶ」で全ページから選べます
- CLI は `acron pause -tag a,b`、`acron resume -group example-api` のように、`ls` と同じ絞り込みで指定します。対象を表示して確認してから実行します

## MCP ツール

`list_jobs` / `get_job` / `create_job` / `update_job` / `delete_job` / `pause_job` / `resume_job` / `pause_jobs` / `resume_jobs` / `run_job` / `rerun_job` / `dry_run_job` / `cancel_job` / `get_log` / `list_runs` / `list_events` / `list_items` / `reset_items` / `list_queue`、グループの `list_groups` / `get_group` / `create_group` / `update_group` / `delete_group`

MCP サーバーの instructions で、定期タスクは `CronCreate` ではなく acron で作るよう Claude に伝えています。確実にするなら、Claude Code の `settings.json` で `CronCreate` を禁止します。

```json
{ "permissions": { "deny": ["CronCreate"] } }
```

## CLI

```
acron status            デーモンの状態とジョブの一覧（終了コード: 0 正常、1 デーモンにつながらない、2 スケジューラが止まっているなど）
acron ls                ジョブの一覧（-sort state|name|next_run|last_run、-r で逆順、-state failing,done・-tag a,b・-group g で絞り込み、-by group でグループごと）
acron create <name> -schedule "daily 03:00" -command ./backup.sh   ジョブを作る（-prompt、-workdir（既定は今のディレクトリ）、-tag a,b、-group g、-timeout 1h、-description、-allowed-tools、-paused）
acron create -f job.yaml      ジョブファイルと同じ形のファイルからジョブを作る
acron fmt [-w] [-no-workdir] [file|dir ...]   ジョブとグループのファイルを確かめ、形の違うファイルを出す（-w で書き直す、-no-workdir で workdir の有無を見ない）
acron show <name>       ジョブの定義と直近の実行
acron logs <name>       直近の実行の出力（-run <id> で指定）
acron runs <name>       残っている実行を新しい順に（-status failed,timeout で絞り込み、-limit n、-before <id> で続き）
acron groups            グループの一覧（slot、規則、次の起動、ジョブ、待機中）
acron queue             待ち行列（待っている回の順番と理由、待った時間、期限）と、slot を使っている実行（-tag a,b・-group g で絞り込み）
acron events            直近の知らせ（失敗、失敗が続いている、回復、起動できない、終わらない、ファイルを使えない）
acron run|pause|resume|cancel|rm <name>
acron ui [-logout] [-compact]  ダッシュボードを開く（-logout ですべてのブラウザーのログインを終える、-compact でまとめのページを細い窓に）
acron run -dry-run <name>     本処理を動かさずに、待つか、事前チェックが見つけるもの、渡す入力を確かめる
acron items <name>      事前チェックの項目（-status done|failed|dead、-reset で忘れる、-keys a,b）
acron rerun <name> <run-id>   過去の回を、その回の入力でもう一度実行（-force で slot を待たない）
acron pause|resume -tag a,b | -group g | -state s | -all   絞り込みに合うジョブをまとめて（確認のあと。-y で省く。pause の -stop で実行中の回も止める）
acron daemon            デーモンをフォアグラウンドで実行
```

ジョブの出力、事前チェックの項目やエラーには、外部の文が入ることがあります。CLI は端末に出すとき、その中の制御文字（エスケープシーケンス、単独の `\r`、文字の向きを変える文字など）を `\x1b` や `\u202e` のように見える形にします。端末の表示を書き換えられたり、端末に操作をさせられたりしないためです。ファイルやパイプには元のまま出します（`acron logs <name> > out.log` は出力そのもの）。

## アプリ（macOS）

画面の横に置いて眺めるための、acron のアプリです（`app/`、Wails v3）。ダッシュボードの「まとめ」のページを細い窓で出し、メニューバーに要対応のジョブの数を出し、デーモンの知らせを OS の通知で出します。

```sh
cd app && ./build.sh          # build/acron.app（署名はこの Mac だけのもの。app/icon.png があればアイコンに）
open build/acron.app
```

- デーモンは入っていません。今までどおり `acron install && acron start` で OS のサービスとして動かし、アプリはソケットで話します（CLI と同じ。トークンもログインも要りません）。アプリを閉じてもジョブは動き続けます
- 窓: まとめのページ（420×900 から。位置と大きさを覚えます）。閉じると隠れ、メニューバーから開き直せます。ジョブのページや状態ごとの一覧へも窓の中で切り替わるので、アプリだけで見て操作できます。広いダッシュボードは、窓の右上のアイコンかメニューの「ダッシュボードを開く」でブラウザーに開きます（ログインはアプリがします）
- メニューバー: 失敗のジョブと起動できない回の数（なければ時計だけ、スケジューラが止まっていれば `!`、デーモンにつながらなければ `!`）。メニューは「まとめを開く」「ダッシュボードを開く」「常に手前に表示」「ログイン時に起動」「acron を終了」。Dock には出ません。「ログイン時に起動」は macOS のログイン項目に登録します（次のログインから）
- 通知: アプリが動いている間の出来事（失敗、回復、起動不可、終わらない、使えないファイル）を通知で出し、押すと窓を前に出してそのジョブのページを開きます。初めて起動したときに通知を許してください。デーモンの OS の通知と二重になるので、アプリを使うなら `config.yaml` の `notify.os: false` でデーモンの通知を止めてください（デーモンの通知は押してもジョブを開けません）
- デーモンが止まっていれば、窓に「acron start」のボタンが出ます（5 秒ごとにつなぎ直します）
- 言葉はデーモンの `lang` に合わせます。設定は `~/Library/Application Support/acron/app.json`
- Windows と Linux のビルドは、まだ用意していません

## ECS の定期タスクを acron から起動する（`contrib/ecs`）

EventBridge が ECS で動かしている定期タスク（[ecschedule](https://github.com/Songmu/ecschedule) の定義）を、acron から起動する道具です。acron は「いつ起動するか」だけを受け持ち、タスクは今までどおり ECS が動かします（タスク定義、資源、シークレット、ネットワーク、ログはそのまま）。acron の再試行、知らせ、タイムライン、グループ、ダッシュボードが使えるようになります。AWS SDK は acron 本体には入れず、別のモジュールにしています。

```sh
cd contrib/ecs && go install .        # acron-ecs
acron-ecs import -o ./jobs ecschedule.yaml   # ルールごとのジョブファイル
```

- `acron-ecs run --cluster C --task-definition TD [--launch-type FARGATE --subnet ... --security-group ...] [--env K=V] [--rule NAME] -- command ...`: タスクを 1 つ起動し（RunTask）、止まるまで見て（DescribeTasks、10 秒ごと）、コンテナの終了コードで終わります。ECS が起動できなかったときと、終了コードのないまま止まったときは 125。acron が回を止めたとき（取り消し、タイムアウト、デーモンの停止。SIGTERM）は、タスクも止め（StopTask）、少し待って 143。`--rule` はタスクの `startedBy` を `acron:<rule>` にします（acron が起動したタスクを見分けるため）。ルールの `containerOverrides` の環境変数は、そのままタスクに渡ります。出力に、タスクの ARN とコンソールのページを書きます（タスクのログは CloudWatch Logs のまま）
- `acron-ecs import [-o dir] [--only a,b] [--timeout 3h] [--bin acron-ecs] [--workdir /] [--tag ecs] [--include-disabled] [-f] ecschedule.yaml`: ルールごとに、`acron-ecs run` を動かす command ジョブのファイルを書きます。無効なルールは既定で書きません。スケジュールは EventBridge と同じ時刻になるよう変換します
  - `cron(分 時 日 月 曜日 年)`（UTC）→ acron の cron（`timezone: UTC`）: 年の欄を落とし、曜日の番号を 1〜7（日曜が 1）から 0〜6 に、終わりを越える範囲（時の `21-13`）を 2 つ（`21-23,0-13`）に
  - 月末（`L`）は acron の cron にないので、UTC の 15 時以降なら日本時間の毎月 1 日（`timezone: Asia/Tokyo`）にします。それ以外の `L`、`W`、`#`、年の指定、`rate(...)` は変換できないと伝えます
  - ecschedule のテンプレート `{{ must_env "X" }}`、`{{ env "X" "default" }}` は、ジョブを動かすときにシェルが埋める `"${X}"`、`"${X:-default}"` にします。使う変数の名前を最後に出すので、デーモンに渡し、`config.yaml` の `env.pass` でジョブに渡してください（AWS の資格情報の `AWS_*` も。EC2 のインスタンスロールなら要りません）
  - `timeout`（既定 3h）を過ぎると、回もタスクも止まります。`stop_grace` は 1m（タスクが止まるのを待つため）
- 同じルールを EventBridge と acron の両方で有効にすると、二重に起動します。移すルールは EventBridge で `disabled: true` にしてください
- EventBridge と違い、前の回が動いている間に次の時刻が来ると、acron は次の回をスキップします（重ねて起動しない）

## テレメトリー

デーモンは、実行の記録とデーモンのログを OpenTelemetry のデータとして OTLP/HTTP で送れます。時間帯ごとの傾向や長い期間の分析は、受け取った先の道具（Grafana など）で行います。送り先を設定しなければ何も送りません。

```yaml
# ~/.acron/config.yaml
telemetry:
  endpoint: http://localhost:4318   # OTLP/HTTP の受け口
```

- 送り先は `config.yaml` の `telemetry.endpoint` か、OpenTelemetry の標準の環境変数（`OTEL_EXPORTER_OTLP_ENDPOINT`、`OTEL_EXPORTER_OTLP_HEADERS` など）で決まります。環境変数があれば、そちらが優先します。`OTEL_SDK_DISABLED=true` で止まります。送るのは OTLP/HTTP（protobuf）だけです
- トレース: 実行ごとに（再試行するジョブでは試すごとに）`acron.job.run` の span（待ち行列に入った時刻、なければ開始から終了まで）。子に、待ち行列で待った `acron.run.wait` と、事前チェックとプロセスの `acron.run.process`。属性は `acron.job.name`、`acron.job.kind`、`acron.job.groups`、`acron.job.tags`、`acron.run.id`、`acron.run.status`、`acron.run.trigger`、`acron.run.attempt`、`process.exit.code`、失敗のとき `error.type`（失敗の種類か状態）。失敗した回は span の状態がエラーです
- メトリクス（単位は秒など）: `acron.run.duration`（実行時間の分布、ジョブごと）、`acron.run.wait`（待ち行列で待った時間の分布）、`acron.runs`（終わった回の数、ジョブと状態ごと）、`acron.group.slots.used` と `acron.group.slots.limit`（グループの slot の使用数と数）、`acron.queue.runs`（待っている回の数）
- ログ: `daemon.log` に書くのと同じ記録（起動と停止、ジョブの開始と終了、スキップ、ファイルの読み込み、エラーなど）を OTel のログとして送ります（`/v1/logs`）。`job`、`run` などの項目は属性になります（Loki では構造化メタデータ）。実行についての記録（開始、終了、再試行など）には、その実行のトレースの `trace_id` と `span_id`（`acron.job.run` の span）が付き、ログとトレースを行き来できます。`daemon.log` にも今までどおり書きます。起動の直後、送り先の設定を読む前の記録は `daemon.log` だけに書きます
- プロンプト、コマンド、出力、実行のエラーの文は送りません（秘密や外部の文が入りうるため）
- 試しに見るなら、Grafana の [otel-lgtm](https://github.com/grafana/docker-otel-lgtm) のイメージ 1 つで、受け口と保存と画面がそろいます: `docker run -p 3000:3000 -p 4318:4318 grafana/otel-lgtm` を動かし、`telemetry.endpoint: http://localhost:4318` を書いて `acron restart`。`http://localhost:3000` の Grafana で、トレースは Tempo、メトリクスは Prometheus（`acron_run_duration_seconds` など）、ログは Loki（`{service_name="acron"}`）として見られます
- acron 用のダッシュボード `docs/grafana/acron.json` があります（終わった回、待っている回の数、実行時間と待った時間の p90、グループの slot、直近の実行のトレース、デーモンのログ）。Grafana の「Dashboards → New → Import」でファイルを読み込むか、`jq '{dashboard: ., overwrite: true}' docs/grafana/acron.json | curl -u admin:admin -H 'Content-Type: application/json' -X POST http://localhost:3000/api/dashboards/db --data @-` で入れます。データソースは otel-lgtm と同じ ID（`prometheus`、`tempo`、`loki`）を使います。ほかの Grafana では、パネルのデータソースを選び直してください

## サーバーで動かす（server モード）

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

## セキュリティ

- 待ち受けは 2 つ
  - Unix ドメインソケット `~/.acron/acron.sock`（0600、0700 のディレクトリの中）: CLI と MCP の中継（`acron mcp serve`）が使う。デーモンは接続した相手の uid をカーネルから受け取り（Linux は `SO_PEERCRED`、macOS は `LOCAL_PEERCRED`）、デーモンと同じユーザーのものだけを受け付ける。クライアントも同じ方法で、ソケットで待つプロセスが自分と同じユーザーかを確かめ、違えば何も送らない（別のユーザーがソケットを置き換えても、デーモンになりすませない）。トークンは送らない
  - TCP の `127.0.0.1:7319`（`ACRON_ADDR` で変更）: ダッシュボードと、トークンを持つほかのクライアントが使う
- TCP の API と MCP にはトークン（`~/.acron/token`、0600）が必要。`Authorization: Bearer <token>` で送る。CLI と MCP の中継はトークンを TCP に送らないので、デーモンが止まっている間に別のユーザーがポートを取っても、トークンは渡らない
- ダッシュボードは `acron ui` が開く `/login?code=...` でログインする。コードは `acron ui` がソケットからもらう、1 分以内に 1 回だけ使える値（トークンそのものは URL に入れない）
  - ログインすると、HttpOnly・SameSite=Strict の Cookie にセッションの値を受け取る（トークンそのものではない）。デーモンはその値のハッシュだけをデータベースに残す
  - セッションは使うたびに 30 日延び、30 日使わなければ切れる。ダッシュボードの「ログアウト」でそのブラウザーの分を、`acron ui -logout` ですべてのブラウザーの分を終える（`acron ui -logout` はソケットか、トークンを付けた TCP で受け付け、セッションでは受け付けない）
  - Cookie で認証した変更系のリクエストには `X-Acron-Request` ヘッダーが必要で、ブラウザーが `Origin` を付けていれば、ダッシュボードのものでなければ拒否する
  - 応答には `X-Frame-Options: DENY`、`Referrer-Policy: no-referrer`、`X-Content-Type-Options: nosniff` を付ける。ページの CSP は、スクリプトを `/app.js` からだけ読み込む（インラインのスクリプトは動かない）
  - 前の版の Cookie（トークンそのもの）は使えなくなるので、更新したら `acron ui` で開き直す
- Windows（10 1803 以降）も AF_UNIX のソケットを使う。相手のユーザーは、ソケットの相手のプロセス ID（`SIO_AF_UNIX_GETPEERPID`）から、そのプロセスのトークンのユーザーの SID で確かめ、デーモンと同じ SID のときだけ受け付ける（CLI もデーモンを同じように確かめる）。ソケットのファイルの権限は、データディレクトリ（ユーザーのプロファイルの下）のアクセス権に任せる
- 別のプロセスが TCP のポートを使っていて待ち受けられないときは、デーモンはソケットだけで動き（CLI と MCP は使える）、OS の通知と `acron status` の警告で知らせる。30 秒ごとに待ち受けを試し、ポートが空けばダッシュボードも使えるようになる。同じデータディレクトリでデーモンが二重に動かないよう、データベースを開く前に `daemon.lock` をロックし（Windows では `LockFileEx`）、ソケットのない古い版のデーモンが動いているときも起動しない
- 前の版で `acron mcp -add` した（HTTP とトークンのヘッダーで登録した）ときは、もう一度 `acron mcp -add` すると stdio の登録に置き換わる。既定の設定（`CLAUDE_CONFIG_DIR` なし、`~/.claude.json`）と、使っている `CLAUDE_CONFIG_DIR` ごとに 1 回ずつ実行する（`CLAUDE_CONFIG_DIR=~/.claude` は既定とは別の設定 `~/.claude/.claude.json` になる）。古い登録が TCP にトークンを送ってくると、`acron status` とダッシュボードが警告する
- `Host` ヘッダーが localhost 以外のリクエストは拒否する（DNS リバインディング対策）
- `ACRON_ADDR` はループバックのアドレス（`127.0.0.1`、`::1`、`localhost`）だけを受け付ける。ほかのアドレスでは、デーモンは起動しない（API とダッシュボードは平文の HTTP で、トークンがネットワークを通るため）。ただし server モード（`config.yaml` の `server.url`、上の「サーバーで動かす」）では、TLS を終えるプロキシの後ろに置く前提で、ほかのアドレスも使える。`read` のロールの API キーは書き換えの要求を送れない（403）
- 資源の上限: 接続は待ち受けごとに同時に 64 まで（ほかは受け付けを待つ）、ヘッダーは 10 秒・64 KiB まで、リクエストの読み込みは 1 分まで、使われない接続は 2 分で閉じる、リクエストの本文は 8 MiB まで（超えると 413）。`claude -p` の結果は 16 MiB まで読み、超えたら実行を失敗にして、書かれたものをそのままログに残す
- デーモンは起動時に、データディレクトリ（`~/.acron`）とトークンの権限を確かめる。ほかのユーザーが読み書きできれば、0700 と 0600 に直して `daemon.log` に書く。持ち主が別のユーザーなら起動しない。Windows では、アクセス権（DACL）に本人、SYSTEM、Administrators 以外が入っていれば、この 3 つだけを許し、親から引き継がない形に直して `daemon.log` に書く（中のファイルにも引き継がれる）。持ち主が本人、SYSTEM、Administrators のどれでもなければ起動しない
- prompt ジョブの `model`、`permission_mode`、`allowed_tools`、`disallowed_tools`、`tools` は、`-` で始まる値（claude のほかのフラグと取り違えうる）や空の値を受け付けない。ツールの指定はカンマでつないで渡すので、カンマを含む値も受け付けない。保存したときに加えて claude を起動する直前にも確かめるので、前の版で保存した入力の rerun や再試行でも、こうした値で claude は起動しない。`permission_mode` は英字だけ、`model` は英数字で始まり英数字と `.`、`_`、`:`、`/`、`@`、`[`、`]`、`-` だけ
- 事前チェックの項目のうち、キーに制御文字（NUL、エスケープなど）があるもの、UTF-8 でないもの、1024 バイトより長いものは、使わずにその数を実行のログに書く（`ACRON_ITEM_KEY` の環境変数や端末の表示を壊さないため）
- ジョブはデーモンの環境変数をすべては受け取らず、決まったものと `config.yaml` の `env.pass` に書いたものだけを受け取る（上の「ジョブに渡す環境変数」）

ジョブはユーザーの権限で任意のコマンドを実行できます。Claude Code の権限設定で `create_job` / `update_job` / `run_job` を毎回確認するようにしておくと安心です。

## 環境変数

| 変数 | 既定値 | 内容 |
|---|---|---|
| `ACRON_HOME` | `~/.acron` | データディレクトリ（DB、ログ、トークン、`daemon.log`） |
| `ACRON_ADDR` | `127.0.0.1:7319` | デーモンのアドレス |
| `ACRON_CLAUDE` | `PATH` 上の `claude` | prompt ジョブが使う claude CLI |
| `ACRON_LANG` | `config.yaml` の `lang`、なければロケール（`LANG` など）から。日本語以外は `en` | 言葉にしたスケジュール、待っている理由、出来事の文の言語（`ja` / `en`） |
| `CLAUDE_CONFIG_DIR` | （claude の既定、`~/.claude`） | prompt ジョブが使う Claude Code の設定ディレクトリ（アカウント、設定、MCP サーバー） |

`ACRON_CLAUDE`、`CLAUDE_CONFIG_DIR`、`ACRON_LANG`（とロケール）は、`acron install` を実行したシェルの値がサービスに引き継がれます。変えるときは、値を設定してから `acron uninstall && acron install && acron start` し直します。シェルのエイリアス（`alias claude=...`）はデーモンには効きません。

## 開発

設計は `design/`（Goa + Goa-AI）。変更したら生成し直します。`gen/` は手で編集しません。

```sh
go run goa.design/goa/v3/cmd/goa gen github.com/ikawaha/acron/design
go test ./...
```

### In-Process DST（detest）

スケジューラの並行処理は、[detest](https://github.com/k1LoW/detest) で In-Process DST（deterministic simulation testing）を行います。本物のコードを `go test` の中で動かし、スケジューラの mutex をシミュレーションに差し替えて、決めた範囲の中で goroutine の順番を系統的に試し、毎回、不変条件を確かめます。どの実行も正確に再現できます。

- テストは別のモジュール `dst/`（`replace github.com/ikawaha/acron => ../`）にあります。detest に依存するのはこのモジュールだけで、ルートの `go.mod` には入りません。ルートの `go test ./...` も `dst/` には入りません
- テストには build tag の `detest` が付いています

```sh
cd dst && go test -tags detest -p 1 ./...
```

- 探索で順番を入れ替えるのは、スケジューラのロック（`scheduler.WithLocks` で差し替える）を取るところだけです。SQLite は detest が扱えないので、文はそのまま 1 つずつ動きます。SQLite の文と文の間の割り込み、メモリの data race（`go test -race` の担当）は対象外です
- 違反が見つかると、`DETEST_REPLAY=...` で同じ順番を再現できます
- detest のエージェント用スキルは `.claude/skills/detest/` にあります（`gh skill update` で更新）

## ライセンス

[GNU Affero General Public License v3.0](LICENSE) のみ（`AGPL-3.0-only`）。それ以降の版は含みません。

### アイコン

acron のアイコン（`internal/server/web/icon.svg`、`app/icon.png`）は、高山寺の「鳥獣人物戯画」甲巻の、笹の枝をかついで駆けるウサギです。東京国立博物館所蔵の模本（前田貫業模、明治19年）の画像から線をなぞってベクターにしました。

出典：ColBase（https://colbase.nich.go.jp/collection_items/tnm/A-12483）
