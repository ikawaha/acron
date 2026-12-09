# インストールと設定

## インストール

### 1 行で入れる（macOS・Linux）

```sh
curl -fsSL https://raw.githubusercontent.com/ikawaha/acron/main/install.sh | sh
curl -fsSL https://raw.githubusercontent.com/ikawaha/acron/main/install.sh | sh -s -- -no-app main   # 引数を渡すとき
```

`install.sh` は、次のことを順にします。もう一度動かせば、新しい版に入れ直します。

1. `go install github.com/ikawaha/acron/cmd/acron@<ref>` で acron を入れます。ref の既定は最新のリリース（ないあいだは main の最新）で、タグ、ブランチ、コミットを渡せます。Go が要ります（go.mod の 1.27 より古い Go でも 1.21 以降なら、Go が 1.27 を取ってきます）。リポジトリのチェックアウトで `./install.sh` と動かすと、そのチェックアウトを入れます
2. `acron install` で OS のサービスとして登録し、動いていなければ `acron start`、動いていれば `acron restart` します（動いている実行は見張り役の下で続きます）。macOS で Raycast があれば、`acron install` が拡張を読み込むかを尋ねます（[Raycast](raycast.md)）
3. `claude` があれば、Claude Code に登録するか（`acron mcp -add`）を尋ねます
4. macOS では、アプリ（[アプリ](app.md)）をビルドして `/Applications`（書けなければ `~/Applications`）に入れるかを尋ねます。前に入れたアプリは尋ねずに入れ替えます。Xcode Command Line Tools と git が要ります

問いは端末で尋ね（既定は「いいえ」）、端末がなければ尋ねずに、あとでするコマンドを案内します。

| 引数 | 意味 |
|---|---|
| `-mcp` / `-no-mcp` | 尋ねずに Claude Code に登録する / 尋ねない |
| `-app` / `-no-app` | 尋ねずにアプリを入れる / 尋ねない（前に入れたアプリも入れ替えない） |
| `-no-service` | acron のコマンドだけを入れる（サービスに登録しない。systemd のユーザーのないコンテナなど） |
| ref | 入れる版（タグ、ブランチ、コミット） |

Windows では、下の手順で入れてください。

### 手で入れる

```sh
go install github.com/ikawaha/acron/cmd/acron@latest

acron install   # OS のサービスとして登録（macOS: launchd / Linux: systemd --user / Windows: ログオン時のタスク）
acron start
acron mcp -add  # Claude Code に MCP サーバーとして登録（user スコープ、stdio の `acron mcp serve`）
acron ui        # ダッシュボードを開く（-compact で縦長のまとめを細い窓に）
```

macOS で Raycast があれば、`acron install` は Raycast に acron の拡張（まとめ）を読み込むかを尋ねます（[Raycast](raycast.md)）。

`acron mcp -add` が登録するのは、Claude Code が起動してデーモンにつなぐ中継（`acron mcp serve`）です。デーモンは起動しないので、先に `acron install` と `acron start` で動かしておきます。動いていないと、Claude Code の `/mcp` に「cannot reach the acron daemon」と出ます。

`acron install` は、実行したシェルの `PATH` をサービスに引き継ぎます。ジョブから `claude` や `git` が見つからないときは、`PATH` を整えてから `acron install && acron restart` してください（`install` は前の登録を書き換えます）。

macOS では、launchd のユーザーのエージェント `~/Library/LaunchAgents/acron.plist` を登録し、ログインすると起動します。止まったら 10 秒ほどで起動し直します。デーモンが自分のログ（`daemon.log`）を開く前に書いたものは、データディレクトリの `service.log` に残ります。ログインしていない環境（ssh だけなど）では、ユーザーのドメイン（`user/<uid>`）に登録します。

Linux では、systemd のユーザーのユニット `~/.config/systemd/user/acron.service` を登録し、ログインすると起動します（`default.target`）。止まったら 10 秒後に起動し直します。ユーザーのユニットはログアウトすると止まるので、ログアウト中も（サーバーで）動かすときは `loginctl enable-linger <ユーザー>` を有効にしてください（`acron install` は、無効なときにこれを案内します）。前の版で登録したユニットは `multi-user.target` に結び付いていて、ログインしても起動しません。`acron install && acron restart` で登録し直してください。ユニットには `KillMode=process` を書き、systemd がデーモンを止めても、実行の見張り役は止めません（デーモンを起動し直しても実行が続くように。[見張り役](jobs.md#見張り役acron-supervise)）。これのない前の版のユニットでは、デーモンがダッシュボードと `acron status` で知らせるので、`acron install && acron restart` で書き直してください。実行が残ったままデーモンが起動すると、journal に「Found left-over process … Ignoring.」と出ますが、害はありません

Windows では、タスク スケジューラに、ログオン時にあなたのユーザーとしてデーモンを動かすタスク（`acron-<ユーザー名>`）を登録します。管理者の権限は要りません。デーモンは SYSTEM では動かず、ジョブもあなたのユーザーとして動きます。タスクは環境変数を持てないので、引き継ぐ環境変数はデータディレクトリの `service.env` に書き、デーモンはそこから読みます（`acron daemon -env <file>`）。止まったら 1 分後に起動し直します。`acron stop` はソケットからデーモンに止まるよう頼み、20 秒たっても止まらなければタスクを終わらせます。前の版で Windows サービス（SYSTEM で動く）として登録したときは、管理者のコマンドプロンプトで `sc.exe stop acron` と `sc.exe delete acron` を実行してから `acron install` し直してください

## 設定ファイルとタイムゾーン

acron 全体の設定は `~/.acron/config.yaml` に書きます。

```yaml
name: staging  # この daemon の名前（省略可。ダッシュボードとテレメトリーで見分ける）
timezone: Asia/Tokyo
lang: ja       # デーモンの書く文の言語（ja / en。省略でロケールから）
history: 100   # 各ジョブが出力ごと残す実行の件数（省略で 100）
history_days: 7   # それより古い実行の記録を、出力なしで残す日数（省略で 7、0 で残さない）
notify:        # 失敗のお知らせ（notify.md）
  os: true
  repeat: 24h
log:
  max_size: 10MiB   # 1 回の実行の出力の上限（0 で上限なし）
supervise: true     # 実行を見張り役（acron supervise）の下で動かす（省略で true。jobs.md）
```

- `name` は、この daemon の名前です（64 文字まで、省略可）。1 台のマシンでいくつかの daemon を動かすとき（試し用のデーモンなど）に見分けるためのもので、ダッシュボードのヘッダーの「acron」の横とブラウザーのタブの題に出ます（名前がなければ、既定の 7319 以外のポートのときだけアドレスを出します）。ログインしていない画面にも、名前と、その daemon の開き方（`ACRON_HOME=<データディレクトリ> acron ui`）を出します。テレメトリーのインスタンス（`service.instance.id`）の既定にもなります（[テレメトリー](telemetry.md)）。変えたら `acron restart` してください
- `timezone` のないスケジュールは、このタイムゾーンで動きます。API、CLI、ダッシュボードの時刻も、このタイムゾーンで表示します（CLI やブラウザのマシンのタイムゾーンではありません）
- `lang` は、デーモンの書く文（言葉にしたスケジュール、待っている理由、出来事と通知の文）の言語です。`ja` か `en` で、`ACRON_LANG` があればそちらが優先します。OS のサービス（launchd など）ではロケールが渡らないことが多く、そのときは英語になるので、日本語にするならここに `lang: ja` と書きます。変えたら `acron restart` してください
- ダッシュボードの表示も、既定はこの `lang` です（`/api/status` の `lang`）。ヘッダーの「English / 日本語」のボタンで切り替えると、そのブラウザーに覚えます。デーモンの書く文（言葉にしたスケジュール、待っている理由、出来事）と、ジョブの説明は、ダッシュボードの言語ではなく `lang` のままです。CLI は英語です
- 書いていなければ、デーモンが最初に起動したときに OS のタイムゾーンを調べて書き込みます。以後は固定なので、旅行などで OS のタイムゾーンが変わっても、ジョブの時刻は変わりません。OS のタイムゾーンがわからないときは書き込まず、OS のローカル時刻を使います
- 書き換えたら、デーモンを再起動してください。起動したときに変更に気づいて、`timezone` のないジョブの次回の時刻を新しいタイムゾーンで計算し直します。止まっている間に過ぎた予定は、`catch_up` に従います
- 今のタイムゾーンは `acron status`、ダッシュボードの上部、`GET /api/status` の `timezone` でわかります

## 環境変数

| 変数 | 既定値 | 内容 |
|---|---|---|
| `ACRON_HOME` | `~/.acron` | データディレクトリ（DB、ログ、トークン、`daemon.log`） |
| `ACRON_ADDR` | `127.0.0.1:7319` | デーモンのアドレス |
| `ACRON_CLAUDE` | `PATH` 上の `claude` | prompt ジョブが使う claude CLI |
| `ACRON_LANG` | `config.yaml` の `lang`、なければロケール（`LANG` など）から。日本語以外は `en` | 言葉にしたスケジュール、待っている理由、出来事の文の言語（`ja` / `en`） |
| `CLAUDE_CONFIG_DIR` | （claude の既定、`~/.claude`） | prompt ジョブが使う Claude Code の設定ディレクトリ（アカウント、設定、MCP サーバー） |

`ACRON_CLAUDE`、`CLAUDE_CONFIG_DIR`、`ACRON_LANG`（とロケール）は、`acron install` を実行したシェルの値がサービスに引き継がれます。変えるときは、値を設定してから `acron install && acron restart` します。シェルのエイリアス（`alias claude=...`）はデーモンには効きません。
