# ECS の定期タスクを acron から起動する（`contrib/ecs`）

EventBridge が ECS で動かしている定期タスク（[ecschedule](https://github.com/Songmu/ecschedule) の定義）を、acron から起動する道具です。acron は「いつ起動するか」だけを受け持ち、タスクは今までどおり ECS が動かします（タスク定義、資源、シークレット、ネットワーク、ログはそのまま）。acron の再試行、お知らせ、タイムライン、グループ、ダッシュボードが使えるようになります。AWS SDK は acron 本体には入れず、別のモジュールにしています。

```sh
cd contrib/ecs && go install .        # acron-ecs
acron-ecs import -o ./jobs ecschedule.yaml   # ルールごとのジョブファイル
```

- `acron-ecs run --cluster C --task-definition TD [--launch-type FARGATE --subnet ... --security-group ...] [--env K=V] [--rule NAME] -- command ...`: タスクを 1 つ起動し（RunTask）、止まるまで見て（DescribeTasks、10 秒ごと）、コンテナの終了コードで終わります。ECS が起動できなかったときと、終了コードのないまま止まったときは 125。acron が実行を止めたとき（取り消し、タイムアウト、デーモンの停止。SIGTERM）は、タスクも止め（StopTask）、少し待って 143。`--rule` はタスクの `startedBy` を `acron:<rule>` にします（acron が起動したタスクを見分けるため）。ルールの `containerOverrides` の環境変数は、そのままタスクに渡ります。出力に、タスクの ARN とコンソールのページを書きます（タスクのログは CloudWatch Logs のまま）
- `acron-ecs import [-o dir] [--only a,b] [--timeout 3h] [--bin acron-ecs] [--workdir /] [--tag ecs] [--include-disabled] [-f] ecschedule.yaml`: ルールごとに、`acron-ecs run` を動かす command ジョブのファイルを書きます。無効なルールは既定で書きません。スケジュールは EventBridge と同じ時刻になるよう変換します
  - `cron(分 時 日 月 曜日 年)`（UTC）→ acron の cron（`timezone: UTC`）: 年の欄を落とし、曜日の番号を 1〜7（日曜が 1）から 0〜6 に、終わりを越える範囲（時の `21-13`）を 2 つ（`21-23,0-13`。片側が 1 つの値なら `23-11` → `23,0-11`）に
  - 月末（`L`）は acron の cron にないので、UTC の 15 時以降なら日本時間の毎月 1 日（`timezone: Asia/Tokyo`）にします。それ以外の `L`、`W`、`#`、年の指定、`rate(...)` は変換できないと伝えます
  - ecschedule のテンプレート `{{ must_env "X" }}`、`{{ env "X" "default" }}` は、ジョブを動かすときにシェルが埋める `"${X}"`、`"${X:-default}"` にします。使う変数の名前を最後に出すので、デーモンに渡し、`config.yaml` の `env.pass` でジョブに渡してください（AWS の資格情報の `AWS_*` も。EC2 のインスタンスロールなら要りません）
  - `timeout`（既定 3h）を過ぎると、実行もタスクも止まります。`stop_grace` は 1m（タスクが止まるのを待つため）
- 同じルールを EventBridge と acron の両方で有効にすると、二重に起動します。移すルールは EventBridge で `disabled: true` にしてください
- EventBridge と違い、前の実行が動いている間に次の時刻が来ると、acron は次の実行をスキップします（重ねて起動しない）
